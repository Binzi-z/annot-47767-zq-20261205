package power

import (
	"fmt"
	"sort"
	"strings"
)

// Rejection records one candidate action that was refused by a safety check.
type Rejection struct {
	DeviceID   string      `json:"device_id"`
	ActionKey  string      `json:"action_key"`
	Stage      string      `json:"stage"`
	CircuitID  string      `json:"circuit_id"`
	Violations []Violation `json:"violations"`
	// Occupants are the devices already energised on the target circuit when
	// the action was attempted (the capacity blockers).
	Occupants []Conn `json:"occupants"`
}

// DependencyEdge is a reviewable wait-for edge: From cannot proceed until To
// has moved/finished.
type DependencyEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"` // "capacity" | "order"
	Detail string `json:"detail"`
}

// DependencyConflict is a detected ordering cycle.
type DependencyConflict struct {
	Cycle  []string         `json:"cycle"`
	Edges  []DependencyEdge `json:"edges"`
	Reason string           `json:"reason"`
}

// ConflictReport is the reviewable explanation for an infeasible migration.
type ConflictReport struct {
	Summary string `json:"summary"`
	// NodesExplored is how many search states were expanded.
	NodesExplored int  `json:"nodes_explored"`
	Capped        bool `json:"capped"`
	// Capacity collects every capacity/spread violation found at endpoints,
	// at required placements, and during the exhaustive search.
	Capacity []Violation `json:"capacity"`
	// RequiredPlacementIssues are violations that no ordering can remove
	// (a mandatory backup/target placement exceeds the circuit alone).
	RequiredPlacementIssues []Violation          `json:"required_placement_issues"`
	Rejections              []Rejection          `json:"rejections"`
	Edges                   []DependencyEdge     `json:"edges"`
	Cycles                  []DependencyConflict `json:"cycles"`
}

const maxRejections = 200
const maxCycles = 8

func (e *engine) recordRejection(act Action, vecs map[string]Vector, viol []Violation, currentConns map[string]Conn) {
	if len(e.rejections) >= maxRejections {
		return
	}
	var occupants []Conn
	if act.Kind == ActOn {
		for _, cn := range currentConns {
			if cn.CircuitID == act.Pos.CircuitID {
				occupants = append(occupants, cn)
			}
		}
		sort.Slice(occupants, func(i, j int) bool { return occupants[i].DeviceID < occupants[j].DeviceID })
	}
	e.rejections = append(e.rejections, Rejection{
		DeviceID:   act.DeviceID,
		ActionKey:  act.Key(),
		Stage:      act.Stage,
		CircuitID:  act.Pos.CircuitID,
		Violations: append([]Violation(nil), viol...),
		Occupants:  occupants,
	})
}

// Diagnose builds a reviewable conflict report after the search failed to reach
// the target. It combines endpoint/placement capacity checks with the wait-for
// dependency graph (capacity contention + explicit ordering gates) and cycles.
func Diagnose(sc *Scenario, idx *Index, routes []Route, eng *engine) *ConflictReport {
	rep := &ConflictReport{}
	if eng != nil {
		rep.NodesExplored = eng.nodes
		rep.Capped = eng.capped
		rep.Rejections = append([]Rejection(nil), eng.rejections...)
	}

	capSeen := map[string]bool{}
	addCap := func(v Violation) {
		k := fmt.Sprintf("%s|%s|%s|%d|%d", v.Kind, v.CircuitID, v.Phase, v.Load, v.Limit)
		if capSeen[k] {
			return
		}
		capSeen[k] = true
		rep.Capacity = append(rep.Capacity, v)
	}

	// 1) Frozen and target endpoints must themselves be safe (the two certified
	//    orders are supposed to be individually safe; a violation here is a
	//    data/capacity conflict independent of sequencing).
	frozenConns := map[string]Conn{}
	for id, w := range idx.Frozen {
		frozenConns[id] = w.Conn()
	}
	targetConns := map[string]Conn{}
	for id, w := range idx.Target {
		targetConns[id] = w.Conn()
	}
	for _, ep := range []struct {
		name  string
		conns map[string]Conn
	}{{"frozen", frozenConns}, {"target", targetConns}} {
		vecs := sc.VectorFromConns(idx, ep.conns)
		for _, v := range sc.CheckVectors(vecs) {
			addCap(v)
		}
		_ = ep.name
	}

	// 2) Mandatory placements that are infeasible even when the circuit is empty
	//    cannot be fixed by any disconnect/reconnect order.
	for _, r := range routes {
		for _, a := range r.Actions {
			if a.Kind != ActOn {
				continue
			}
			d := r.Device
			v := d.ContributionAt(a.Pos.Phase)
			only := map[string]Vector{}
			for _, c := range sc.Circuits {
				only[c.ID] = Vector{}
			}
			only[a.Pos.CircuitID] = v
			for _, viol := range sc.CheckVectors(only) {
				rep.RequiredPlacementIssues = append(rep.RequiredPlacementIssues, viol)
				addCap(viol)
			}
		}
	}

	// 3) Wait-for edges from capacity rejections.
	edgeSeen := map[string]bool{}
	addEdge := func(fe DependencyEdge) {
		k := fe.From + "->" + fe.To + "|" + fe.Kind
		if edgeSeen[k] {
			return
		}
		edgeSeen[k] = true
		rep.Edges = append(rep.Edges, fe)
	}
	for _, rj := range rep.Rejections {
		for _, occ := range rj.Occupants {
			detail := fmt.Sprintf("%s wants %s but circuit %s is occupied by %s",
				rj.DeviceID, rj.ActionKey, rj.CircuitID, occ.DeviceID)
			for _, v := range rj.Violations {
				detail += fmt.Sprintf("; %s %s load=%d limit=%d excess=%d",
					v.Kind, v.CircuitID, v.Load, v.Limit, v.Excess)
			}
			addEdge(DependencyEdge{From: rj.DeviceID, To: occ.DeviceID, Kind: "capacity", Detail: detail})
		}
	}
	// Explicit sequencing gates: Then waits for First.
	for _, dp := range sc.OrderDependencies {
		addEdge(DependencyEdge{
			From: dp.Then, To: dp.First, Kind: "order",
			Detail: fmt.Sprintf("device %s may not move until %s completes its migration", dp.Then, dp.First),
		})
	}

	// 4) Cycle detection over the wait-for graph.
	rep.Cycles = findCycles(rep.Edges)

	// 5) Human-readable, reproducible summary.
	var b strings.Builder
	if len(rep.Cycles) > 0 {
		c := rep.Cycles[0]
		b.WriteString("no legal migration: sequencing dependency cycle ")
		b.WriteString(strings.Join(c.Cycle, " -> "))
		if len(rep.Capacity) > 0 {
			b.WriteString(fmt.Sprintf("; %d capacity/spread violation(s) (see capacity)", len(rep.Capacity)))
		}
	} else if len(rep.RequiredPlacementIssues) > 0 {
		v := rep.RequiredPlacementIssues[0]
		b.WriteString(fmt.Sprintf("no legal migration: mandatory placement of device on circuit %s (%s) exceeds limit: load=%d limit=%d excess=%d",
			v.CircuitID, phaseOrSpread(v), v.Load, v.Limit, v.Excess))
	} else if len(rep.Capacity) > 0 {
		v := rep.Capacity[0]
		b.WriteString(fmt.Sprintf("no legal migration: circuit %s %s exceeds limit: load=%d limit=%d excess=%d; %d blocking dependency edge(s)",
			v.CircuitID, v.Phase, v.Load, v.Limit, v.Excess, len(rep.Edges)))
	} else if rep.Capped {
		b.WriteString("no legal migration found within search budget; increase MaxNodes or simplify the scenario")
	} else {
		b.WriteString("no legal migration exists under the stated rules")
	}
	rep.Summary = b.String()
	return rep
}

func phaseOrSpread(v Violation) string {
	if v.Kind == "spread" {
		return "phase-spread"
	}
	return "phase " + v.Phase
}

// findCycles enumerates simple cycles in the wait-for graph (bounded).
func findCycles(edges []DependencyEdge) []DependencyConflict {
	adj := map[string][]DependencyEdge{}
	nodes := map[string]bool{}
	for _, e := range edges {
		adj[e.From] = append(adj[e.From], e)
		nodes[e.From] = true
		nodes[e.To] = true
	}
	var cycles []DependencyConflict
	seenCycle := map[string]bool{}

	var dfs func(start, cur string, path []string, edgePath []DependencyEdge, visited map[string]bool)
	dfs = func(start, cur string, path []string, edgePath []DependencyEdge, visited map[string]bool) {
		if len(cycles) >= maxCycles {
			return
		}
		for _, e := range adj[cur] {
			nxt := e.To
			if nxt == start && len(path) >= 1 {
				cycNodes := append(append([]string{}, path...), start)
				key := cycleKey(cycNodes)
				if !seenCycle[key] {
					seenCycle[key] = true
					cycEdges := append([]DependencyEdge{}, edgePath...)
					cycEdges = append(cycEdges, e)
					cycles = append(cycles, DependencyConflict{
						Cycle:  cycNodes,
						Edges:  cycEdges,
						Reason: "circular wait: each device waits for another to vacate/complete, so no first move is legal",
					})
				}
				continue
			}
			if visited[nxt] {
				continue
			}
			visited[nxt] = true
			dfs(start, nxt, append(path, nxt), append(edgePath, e), visited)
			delete(visited, nxt)
		}
	}

	// Deterministic node order.
	var starts []string
	for n := range nodes {
		starts = append(starts, n)
	}
	sort.Strings(starts)
	for _, s := range starts {
		vis := map[string]bool{s: true}
		dfs(s, s, []string{s}, nil, vis)
		if len(cycles) >= maxCycles {
			break
		}
	}
	return cycles
}

// cycleKey returns a canonical rotation of a cycle (without repeated closure).
func cycleKey(cycle []string) string {
	// cycle includes the closing repeat at the end; drop it for rotation.
	body := cycle
	if len(body) > 1 && body[0] == body[len(body)-1] {
		body = body[:len(body)-1]
	}
	if len(body) == 0 {
		return ""
	}
	best := strings.Join(body, "|")
	n := len(body)
	for r := 1; r < n; r++ {
		rot := append(append([]string{}, body[r:]...), body[:r]...)
		k := strings.Join(rot, "|")
		if k < best {
			best = k
		}
	}
	return best
}
