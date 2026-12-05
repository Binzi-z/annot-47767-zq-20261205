package power

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Step is one emitted change in a migration plan, together with the load
// vectors of the affected circuits and sessions after the step.
type Step struct {
	Index            int               `json:"index"`
	Op               string            `json:"op"` // "disconnect" | "connect" | "warmup"
	DeviceID         string            `json:"device_id"`
	Batch            string            `json:"batch,omitempty"`
	Stage            string            `json:"stage,omitempty"`
	FromCircuit      string            `json:"from_circuit,omitempty"`
	FromPhase        string            `json:"from_phase,omitempty"`
	ToCircuit        string            `json:"to_circuit,omitempty"`
	ToPhase          string            `json:"to_phase,omitempty"`
	WarmupDuration   int               `json:"warmup_duration,omitempty"`
	AffectedSessions []string          `json:"affected_sessions"`
	CircuitVectors   map[string]Vector `json:"circuit_vectors"`
	SessionVectors   map[string]Vector `json:"session_vectors"`
}

// Metrics is the lexicographic optimisation key of a plan/order.
type Metrics struct {
	// ContinuousStopped is the number of distinct continuous-run devices that
	// are powered off (stopped) during the migration. Primary objective.
	ContinuousStopped int `json:"continuous_stopped"`
	// Reconnects is the number of connect/attach operations (改接). Secondary.
	Reconnects int `json:"reconnects"`
	// Disconnects is the number of disconnect operations (断接).
	Disconnects int `json:"disconnects"`
	// WarmupHolds is the number of emitted warm-up hold steps.
	WarmupHolds int `json:"warmup_holds"`
	// TotalSteps includes topology actions and warm-up holds.
	TotalSteps int `json:"total_steps"`
	// WorstSpread is the maximum per-circuit phase spread (最坏的相间差) over
	// the frozen start and every migration stage. Tertiary objective.
	WorstSpread int `json:"worst_spread"`
	// WorstSpreadAt identifies the stage/circuit attaining WorstSpread.
	WorstSpreadAt string `json:"worst_spread_at,omitempty"`
}

// Key returns the lexicographic objective tuple
// (continuous stopped, reconnects, worst phase spread).
func (m Metrics) Key() [3]int {
	return [3]int{m.ContinuousStopped, m.Reconnects, m.WorstSpread}
}

// Order is one fully enumerated legal operation order (a candidate plan).
type Order struct {
	Signature string  `json:"signature"`
	Metrics   Metrics `json:"metrics"`
	Steps     []Step  `json:"steps"`
}

// Plan is the confirmed/previewed cross-venue migration plan.
type Plan struct {
	ID                  string            `json:"id,omitempty"`
	Name                string            `json:"name"`
	Steps               []Step            `json:"steps"`
	Metrics             Metrics           `json:"metrics"`
	FinalCircuitVectors map[string]Vector `json:"final_circuit_vectors"`
	FinalSessionVectors map[string]Vector `json:"final_session_vectors"`
	// EnumeratedOrders is how many legal complete orders the enumerator found.
	EnumeratedOrders int `json:"enumerated_orders"`
	// OptimalOrderCount is how many orders share the optimal objective key.
	OptimalOrderCount int `json:"optimal_order_count"`
	// OrderSignatures lists every legal order signature (reviewable enumeration).
	OrderSignatures []string `json:"order_signatures,omitempty"`
	Confirmed       bool     `json:"confirmed"`
}

// SolveOptions controls the search.
type SolveOptions struct {
	// CollectAll enumerates every legal complete order (small example / oracle).
	CollectAll bool
	MaxOrders  int
	MaxNodes   int
}

// DefaultSolveOptions returns sensible limits.
func DefaultSolveOptions() SolveOptions {
	return SolveOptions{CollectAll: false, MaxOrders: 200000, MaxNodes: 2_000_000}
}

// ConflictError signals that no legal migration exists; Report is reviewable.
type ConflictError struct {
	Report *ConflictReport
}

func (e *ConflictError) Error() string {
	if e.Report != nil && e.Report.Summary != "" {
		return e.Report.Summary
	}
	return "no legal migration exists"
}

// SolvePlan finds the lexicographically optimal migration plan. A domain
// infeasibility is returned as *ConflictError; malformed input as a plain error.
func SolvePlan(sc *Scenario, opts ...SolveOptions) (*Plan, error) {
	opt := DefaultSolveOptions()
	if len(opts) > 0 {
		opt = opts[0]
	}
	idx, err := sc.BuildIndex()
	if err != nil {
		return nil, err
	}
	if err := validateDeps(sc, idx); err != nil {
		return nil, err
	}
	routes := BuildRoutes(sc, idx)
	eng := newEngine(sc, idx, routes, opt)
	eng.run()
	if eng.best == nil {
		report := Diagnose(sc, idx, routes, eng)
		return nil, &ConflictError{Report: report}
	}
	return eng.bestPlan(), nil
}

// EnumerateOrders exhaustively lists every legal complete order. It is the
// independent enumeration entry point used by the small example and its tests.
func EnumerateOrders(sc *Scenario) ([]*Order, *ConflictReport, error) {
	idx, err := sc.BuildIndex()
	if err != nil {
		return nil, nil, err
	}
	if err := validateDeps(sc, idx); err != nil {
		return nil, nil, err
	}
	routes := BuildRoutes(sc, idx)
	opt := DefaultSolveOptions()
	opt.CollectAll = true
	opt.MaxNodes = 5_000_000
	eng := newEngine(sc, idx, routes, opt)
	eng.run()
	if len(eng.orders) == 0 {
		return nil, Diagnose(sc, idx, routes, eng), nil
	}
	sortOrders(eng.orders)
	return eng.orders, nil, nil
}

// sortOrders sorts by objective key then signature.
func sortOrders(orders []*Order) {
	sort.SliceStable(orders, func(i, j int) bool {
		c := compareMetrics(orders[i].Metrics, orders[j].Metrics)
		if c != 0 {
			return c < 0
		}
		return orders[i].Signature < orders[j].Signature
	})
}

func compareMetrics(a, b Metrics) int {
	ka, kb := a.Key(), b.Key()
	for i := 0; i < 3; i++ {
		if ka[i] != kb[i] {
			return ka[i] - kb[i]
		}
	}
	return 0
}

// ---- engine ----

type topoRec struct {
	action  Action
	vecs    map[string]Vector
	sess    map[string]Vector
	worst   int
	worstAt string
}

type engine struct {
	sc      *Scenario
	idx     *Index
	routes  []Route
	mutable []int // indices into routes with at least one action

	depWait map[string][]string // device Then -> devices First that must finish first

	// batchRank maps a Batch id to its position in Scenario.BatchOrder. When set,
	// a device may not move until every device in earlier batches has completed.
	batchRank map[string]int
	devBatch  map[string]string

	opt SolveOptions

	orders []*Order
	best   *Order
	nodes  int
	capped bool

	// dominance: prog-key -> smallest accumulated worst seen at that state
	dom map[string]int

	// finished is set when a best-search has found a plan attaining the frozen
	// state's spread lower bound (provably optimal) and may stop immediately.
	finished   bool
	lowerBound int

	// diagnosis data
	rejections []Rejection
}

func newEngine(sc *Scenario, idx *Index, routes []Route, opt SolveOptions) *engine {
	e := &engine{
		sc: sc, idx: idx, routes: routes, opt: opt,
		depWait:   map[string][]string{},
		batchRank: map[string]int{},
		devBatch:  map[string]string{},
		dom:       map[string]int{},
	}
	for i, b := range sc.BatchOrder {
		e.batchRank[b] = i
	}
	for id, d := range idx.Devices {
		e.devBatch[id] = d.Batch
	}
	for i := range routes {
		if len(routes[i].Actions) > 0 {
			e.mutable = append(e.mutable, i)
		}
	}
	for _, dp := range sc.OrderDependencies {
		e.depWait[dp.Then] = append(e.depWait[dp.Then], dp.First)
	}
	return e
}

// baseConns is the frozen energised state.
func (e *engine) baseConns() map[string]Conn {
	conns := map[string]Conn{}
	for id, w := range e.idx.Frozen {
		conns[id] = w.Conn()
	}
	return conns
}

func (e *engine) sessionKey(d Device) string {
	if d.SessionID != "" {
		return d.SessionID
	}
	if d.Batch != "" {
		return d.Batch
	}
	return "_unassigned"
}

func (e *engine) run() {
	prog := make([]int, len(e.mutable))
	conns := e.baseConns()
	vecs := e.sc.VectorFromConns(e.idx, conns)
	sess := e.sc.SessionVectors(e.idx, conns)
	worst, at := e.stateWorst(vecs, "frozen")
	// Every plan contains the frozen start stage, so its worst spread is a hard
	// lower bound on the plan's tertiary objective.
	e.lowerBound = worst
	e.dfs(prog, conns, nil, vecs, sess, nil, worst, at)
}

func (e *engine) stateWorst(vecs map[string]Vector, where string) (int, string) {
	w := 0
	at := ""
	for _, c := range e.sc.Circuits {
		sp := vecs[c.ID].Spread()
		if sp > w {
			w = sp
			at = fmt.Sprintf("%s:%s", where, c.ID)
		}
	}
	return w, at
}

func progKey(prog []int) string {
	parts := make([]string, len(prog))
	for i, p := range prog {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ",")
}

// routeDone reports whether device id has completed its action chain.
func (e *engine) routeDone(deviceID string, prog []int) bool {
	for mi, ri := range e.mutable {
		if e.routes[ri].Device.ID == deviceID {
			return prog[mi] == len(e.routes[ri].Actions)
		}
	}
	return true // no actions => already at rest
}

func (e *engine) depsSatisfied(deviceID string, prog []int) bool {
	for _, first := range e.depWait[deviceID] {
		if !e.routeDone(first, prog) {
			return false
		}
	}
	// Batch barrier: if the device's batch has an ordered rank, every device in
	// an earlier batch must have fully completed its migration chain.
	if rank, ok := e.batchRank[e.devBatch[deviceID]]; ok {
		for b, r := range e.batchRank {
			if r >= rank {
				continue
			}
			for id, batch := range e.devBatch {
				if batch != b {
					continue
				}
				if !e.routeDone(id, prog) {
					return false
				}
			}
		}
	}
	return true
}

func (e *engine) dfs(prog []int, conns map[string]Conn, recs []topoRec,
	curVecs map[string]Vector, curSess map[string]Vector, pathKeys []string,
	worst int, worstAt string) {

	e.nodes++
	if e.nodes > e.opt.MaxNodes {
		e.capped = true
		return
	}
	if e.finished {
		return
	}

	// Goal: every mutable route exhausted.
	goal := true
	for mi, ri := range e.mutable {
		if prog[mi] < len(e.routes[ri].Actions) {
			goal = false
			break
		}
	}
	if goal {
		o := e.materialize(recs, pathKeys, worst, worstAt)
		e.consider(o)
		return
	}

	key := progKey(prog)
	if !e.opt.CollectAll {
		if prev, ok := e.dom[key]; ok && prev <= worst {
			return // dominated: same progress reached with no smaller bottleneck
		}
		e.dom[key] = worst
	}

	// Collect candidate moves (one next action per unfinished route).
	type cand struct {
		mi    int
		act   Action
		order int
	}
	var cands []cand
	for mi, ri := range e.mutable {
		r := e.routes[ri]
		if prog[mi] >= len(r.Actions) {
			continue
		}
		act := r.Actions[prog[mi]]
		if !e.depsSatisfied(r.Device.ID, prog) {
			continue
		}
		cands = append(cands, cand{mi: mi, act: act})
	}
	// Deterministic, load-reducing-first ordering: off actions before on, then key.
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].act.Kind != cands[j].act.Kind {
			return cands[i].act.Kind == ActOff // ActOff ("off") before ActOn ("on")
		}
		return cands[i].act.Key() < cands[j].act.Key()
	})

	for _, cd := range cands {
		nextConns := cloneConns(conns)
		if cd.act.Kind == ActOff {
			delete(nextConns, cd.act.DeviceID)
		} else {
			nextConns[cd.act.DeviceID] = cd.act.Pos
		}
		nextVecs := e.sc.VectorFromConns(e.idx, nextConns)
		viol := e.sc.CheckVectors(nextVecs)
		if len(viol) > 0 {
			e.recordRejection(cd.act, nextVecs, viol, conns)
			continue
		}
		nextSess := e.sc.SessionVectors(e.idx, nextConns)
		stWorst, stAt := e.stateWorst(nextVecs, cd.act.Key())
		nw, nAt := worst, worstAt
		if stWorst > worst {
			nw, nAt = stWorst, stAt
		}

		nextProg := append([]int(nil), prog...)
		nextProg[cd.mi]++
		rec := topoRec{
			action:  cd.act,
			vecs:    nextVecs,
			sess:    nextSess,
			worst:   nw,
			worstAt: nAt,
		}
		e.dfs(nextProg, nextConns, append(append([]topoRec(nil), recs...), rec),
			nextVecs, nextSess, append(append([]string(nil), pathKeys...), cd.act.Key()), nw, nAt)
		if e.capped || e.finished {
			return
		}
	}
}

func (e *engine) consider(o *Order) {
	if e.opt.CollectAll {
		if e.opt.MaxOrders > 0 && len(e.orders) >= e.opt.MaxOrders {
			e.capped = true
			return
		}
		e.orders = append(e.orders, o)
	}
	if e.best == nil || compareMetrics(o.Metrics, e.best.Metrics) < 0 ||
		(compareMetrics(o.Metrics, e.best.Metrics) == 0 && o.Signature < e.best.Signature) {
		e.best = o
	}
	// Best-search early exit: the plan attains the frozen-state spread lower
	// bound, and the first two objective components are fixed by the routes,
	// so no other order can rank higher.
	if !e.opt.CollectAll && o.Metrics.WorstSpread <= e.lowerBound {
		e.finished = true
	}
}

func cloneConns(in map[string]Conn) map[string]Conn {
	out := make(map[string]Conn, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// materialize turns the recorded topology path into emitted Steps (with warmup
// holds inserted) and computes metrics.
func (e *engine) materialize(recs []topoRec, pathKeys []string, worst int, worstAt string) *Order {
	var steps []Step
	continuousStopped := 0
	for _, r := range e.routes {
		if r.Device.Continuous && r.Start != nil && r.HasMovement {
			continuousStopped++
		}
	}
	disconnects, reconnects, warmups := 0, 0, 0
	outIdx := 0
	for _, r := range recs {
		a := r.action
		if a.Kind == ActOff {
			disconnects++
		} else {
			reconnects++
			if a.Warmup {
				warmups++
			}
		}
		key := e.sessionKey(e.idx.Devices[a.DeviceID])
		affected := []string{key}
		outIdx++
		st := Step{
			Index:            outIdx,
			Op:               opLabel(a.Kind),
			DeviceID:         a.DeviceID,
			Batch:            e.idx.Devices[a.DeviceID].Batch,
			Stage:            a.Stage,
			AffectedSessions: affected,
			CircuitVectors:   cloneVectors(r.vecs),
			SessionVectors:   cloneSessionVectors(r.sess),
		}
		if a.Kind == ActOff {
			st.FromCircuit = a.Pos.CircuitID
			st.FromPhase = a.Pos.Phase
		} else {
			st.ToCircuit = a.Pos.CircuitID
			st.ToPhase = a.Pos.Phase
			if a.Warmup {
				st.WarmupDuration = a.WarmupDuration
			}
		}
		steps = append(steps, st)

		// Insert the mandatory warm-up hold right after the backup connect.
		if a.Kind == ActOn && a.Warmup {
			outIdx++
			steps = append(steps, Step{
				Index:            outIdx,
				Op:               "warmup",
				DeviceID:         a.DeviceID,
				Batch:            e.idx.Devices[a.DeviceID].Batch,
				Stage:            "warmup-hold",
				WarmupDuration:   a.WarmupDuration,
				ToCircuit:        a.Pos.CircuitID,
				ToPhase:          a.Pos.Phase,
				AffectedSessions: []string{key},
				CircuitVectors:   cloneVectors(r.vecs),
				SessionVectors:   cloneSessionVectors(r.sess),
			})
		}
	}
	m := Metrics{
		ContinuousStopped: continuousStopped,
		Disconnects:       disconnects,
		Reconnects:        reconnects,
		WarmupHolds:       warmups,
		TotalSteps:        len(steps),
		WorstSpread:       worst,
		WorstSpreadAt:     worstAt,
	}
	sig := strings.Join(pathKeys, "\x1f")
	return &Order{Signature: sig, Metrics: m, Steps: steps}
}

// finalVectors returns the post-plan circuit/session vectors, falling back to
// the frozen state for a plan with no steps (nothing to migrate).
func (e *engine) finalVectors(o *Order) (map[string]Vector, map[string]Vector) {
	if len(o.Steps) > 0 {
		last := o.Steps[len(o.Steps)-1]
		return cloneVectors(last.CircuitVectors), cloneSessionVectors(last.SessionVectors)
	}
	conns := e.baseConns()
	return e.sc.VectorFromConns(e.idx, conns), e.sc.SessionVectors(e.idx, conns)
}

func (e *engine) bestPlan() *Plan {
	o := e.best
	fv, fs := e.finalVectors(o)
	return &Plan{
		Name:                e.sc.Name,
		Steps:               o.Steps,
		Metrics:             o.Metrics,
		FinalCircuitVectors: fv,
		FinalSessionVectors: fs,
		EnumeratedOrders:    0,
		OptimalOrderCount:   1,
		Confirmed:           false,
	}
}

// PlanFromEnumeration ranks every enumerated order and builds the returned plan,
// including the full signature list and optimal-order count.
func PlanFromEnumeration(sc *Scenario, orders []*Order) *Plan {
	if len(orders) == 0 {
		return nil
	}
	sortOrders(orders)
	best := orders[0]
	bestKey := best.Metrics.Key()
	optCount := 0
	sigs := make([]string, 0, len(orders))
	for _, o := range orders {
		if o.Metrics.Key() == bestKey {
			optCount++
		}
		sigs = append(sigs, o.Signature)
	}
	sort.Strings(sigs)
	fv, fs := finalVectorsFromSteps(sc, best)
	return &Plan{
		Name:                sc.Name,
		Steps:               best.Steps,
		Metrics:             best.Metrics,
		FinalCircuitVectors: fv,
		FinalSessionVectors: fs,
		EnumeratedOrders:    len(orders),
		OptimalOrderCount:   optCount,
		OrderSignatures:     sigs,
		Confirmed:           false,
	}
}

// finalVectorsFromSteps extracts the last step vectors, or recomputes the frozen
// vectors when the plan has no steps.
func finalVectorsFromSteps(sc *Scenario, o *Order) (map[string]Vector, map[string]Vector) {
	if len(o.Steps) > 0 {
		last := o.Steps[len(o.Steps)-1]
		return cloneVectors(last.CircuitVectors), cloneSessionVectors(last.SessionVectors)
	}
	idx, err := sc.BuildIndex()
	if err != nil {
		return map[string]Vector{}, map[string]Vector{}
	}
	conns := map[string]Conn{}
	for id, w := range idx.Frozen {
		conns[id] = w.Conn()
	}
	return sc.VectorFromConns(idx, conns), sc.SessionVectors(idx, conns)
}

func opLabel(k ActionKind) string {
	if k == ActOff {
		return "disconnect"
	}
	return "connect"
}

func cloneVectors(in map[string]Vector) map[string]Vector {
	out := make(map[string]Vector, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneSessionVectors(in map[string]Vector) map[string]Vector {
	return cloneVectors(in)
}
