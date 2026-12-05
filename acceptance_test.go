// Package acceptance_test drives the Go backend entirely through in-process
// HTTP requests (httptest recorder + Handler.ServeHTTP) and verifies the
// brief's acceptance clauses against the real task/migration-overlap.json
// fixture, an independent order enumeration oracle, reviewable conflicts and
// the large-example preheat mutation impact.
package acceptance_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"example.invalid/annot-47767/internal/api"
	"example.invalid/annot-47767/internal/power"
)

// ---------- in-process HTTP helpers ----------

func newTestServer(t *testing.T) http.Handler {
	t.Helper()
	return api.NewServer().Handler()
}

// doInProcess issues a request directly against the handler (no socket).
func doInProcess(t *testing.T, h http.Handler, method, path string, body []byte) (int, []byte) {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func postJSON(t *testing.T, h http.Handler, path string, v any) (int, []byte) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return doInProcess(t, h, http.MethodPost, path, data)
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode response: %v\nbody: %s", err, string(body))
	}
	return out
}

// repoRoot returns the module root (directory containing this test file).
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	return filepath.Dir(file)
}

func realFixtureBytes(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(repoRoot(t), "task", "migration-overlap.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read real fixture %s: %v", path, err)
	}
	return data
}

func loadRealSeed(t *testing.T) *power.OverlapSeed {
	t.Helper()
	seed, err := power.ParseOverlapSeed(realFixtureBytes(t))
	if err != nil {
		t.Fatalf("parse real fixture: %v", err)
	}
	return seed
}

// ---------- response shapes ----------

type smallResp struct {
	Scenario *power.Scenario       `json:"scenario"`
	Plan     *power.Plan           `json:"plan"`
	Orders   []*power.Order        `json:"orders"`
	Conflict *power.ConflictReport `json:"conflict,omitempty"`
}

type conflictResp struct {
	Error    string                `json:"error"`
	Message  string                `json:"message"`
	Conflict *power.ConflictReport `json:"conflict"`
}

// stepTrace renders the decisive content of a step for assertions.
func stepTrace(s power.Step) string {
	return fmt.Sprintf("%s|%s|%s/%s->%s/%s|d%d",
		s.Op, s.DeviceID, s.FromCircuit, s.FromPhase, s.ToCircuit, s.ToPhase, s.WarmupDuration)
}

func planTrace(p *power.Plan) []string {
	out := make([]string, 0, len(p.Steps))
	for _, s := range p.Steps {
		out = append(out, stepTrace(s))
	}
	return out
}

// canonicalP is the deterministic lexicographically-first optimal order for the
// small kernel (old device a fully serialised through the shared backup before
// new device b uses it).
var canonicalP = []string{
	"disconnect|a|x/A->/|d0",
	"connect|a|/->y/A|d2",
	"warmup|a|/->y/A|d2",
	"disconnect|a|y/A->/|d0",
	"connect|b|/->y/A|d1",
	"warmup|b|/->y/A|d1",
	"disconnect|b|y/A->/|d0",
	"connect|b|/->x/A|d0",
}

// ---------- health + loopback smoke ----------

func TestHealthInProcess(t *testing.T) {
	h := newTestServer(t)
	code, body := doInProcess(t, h, http.MethodGet, "/healthz", nil)
	if code != http.StatusOK {
		t.Fatalf("health status = %d, body=%s", code, body)
	}
	var hr map[string]string
	if err := json.Unmarshal(body, &hr); err != nil || hr["status"] != "ok" {
		t.Fatalf("health body unexpected: %s err=%v", body, err)
	}
	// All acceptance traffic in this suite uses httptest recorder + ServeHTTP:
	// fully in-process requests with no listening socket (the sandbox forbids
	// binding ports). The same Handler is what cmd/server serves over HTTP.
	if h == nil {
		t.Fatal("server handler is nil")
	}
}

// ---------- small example: independent enumeration oracle ----------

// oraConn is the oracle's own connection state.
type oraConn struct {
	circ  string
	phase string
	load  int
}

type oraAction struct {
	key   string
	dev   string
	op    string // "off" | "on"
	circ  string
	phase string
}

// oracleEnumerate independently enumerates every interleaving of the two
// per-device chains (preserving intra-chain precedence), simulates loads with
// its own vector math and the scenario limits, and ranks the feasible orders by
// the same lexicographic objective. It does NOT call the solver enumerator.
func oracleEnumerate(t *testing.T, seed *power.OverlapSeed, sc *power.Scenario) (feasibleSig map[string]bool, bestSig string, bestMetrics power.Metrics, count int) {
	t.Helper()
	capByCirc := map[string][3]int{}
	for _, c := range seed.Circuits {
		capByCirc[c.ID] = [3]int(c.Cap)
	}
	loadByDev := map[string]int{}
	phaseByDev := map[string]string{}
	contByDev := map[string]bool{}
	for _, d := range seed.Devices {
		loadByDev[d.ID] = d.Load
		phaseByDev[d.ID] = d.Phase
		contByDev[d.ID] = d.Continuous
	}
	bkByDev := map[string]string{}
	durByDev := map[string]int{}
	for _, p := range seed.Preheat {
		bkByDev[p.DeviceID] = p.CircuitID
		durByDev[p.DeviceID] = p.Duration
	}
	c0 := seed.Circuits[0].ID // overlap circuit x

	// Build the two chains exactly from the seed + documented overlay.
	var chainA, chainB []oraAction
	aID, bID := seed.Devices[0].ID, seed.Devices[1].ID
	pa, pb := phaseByDev[aID], phaseByDev[bID]
	chainA = append(chainA,
		oraAction{key: fmt.Sprintf("%s:off:%s/%s", aID, c0, pa), dev: aID, op: "off", circ: c0, phase: pa},
		oraAction{key: fmt.Sprintf("%s:on:%s/%s", aID, bkByDev[aID], pa), dev: aID, op: "on", circ: bkByDev[aID], phase: pa},
		oraAction{key: fmt.Sprintf("%s:off:%s/%s", aID, bkByDev[aID], pa), dev: aID, op: "off", circ: bkByDev[aID], phase: pa},
	)
	chainB = append(chainB,
		oraAction{key: fmt.Sprintf("%s:on:%s/%s", bID, bkByDev[bID], pb), dev: bID, op: "on", circ: bkByDev[bID], phase: pb},
		oraAction{key: fmt.Sprintf("%s:off:%s/%s", bID, bkByDev[bID], pb), dev: bID, op: "off", circ: bkByDev[bID], phase: pb},
		oraAction{key: fmt.Sprintf("%s:on:%s/%s", bID, c0, pb), dev: bID, op: "on", circ: c0, phase: pb},
	)
	chains := [][]oraAction{chainA, chainB}

	spreadMax := sc.Limits.PhaseSpreadMax
	phaseIdx := func(p string) int {
		switch p {
		case "A":
			return 0
		case "B":
			return 1
		default:
			return 2
		}
	}
	safe := func(state map[string]oraConn) (bool, int) {
		vecs := map[string][3]int{}
		for cid := range capByCirc {
			vecs[cid] = [3]int{}
		}
		for _, cn := range state {
			v := vecs[cn.circ]
			v[phaseIdx(cn.phase)] += cn.load
			vecs[cn.circ] = v
		}
		worst := 0
		for cid, v := range vecs {
			for p := 0; p < 3; p++ {
				if v[p] > capByCirc[cid][p] {
					return false, worst
				}
			}
			sp := max3o(v[0], v[1], v[2]) - min3o(v[0], v[1], v[2])
			if sp > spreadMax {
				return false, worst
			}
			if sp > worst {
				worst = sp
			}
		}
		return true, worst
	}

	feasibleSig = map[string]bool{}
	var bestKey [3]int
	bestSig = ""
	first := true

	// Enumerate all interleavings via recursive chain consumption.
	var enumerate func(consumed [2]int, state map[string]oraConn, keys []string, worst int)
	enumerate = func(consumed [2]int, state map[string]oraConn, keys []string, worst int) {
		if consumed[0] == len(chains[0]) && consumed[1] == len(chains[1]) {
			sig := strings.Join(keys, "\x1f")
			stops := 0
			if contByDev[aID] { // old continuous device is powered off from frozen
				stops = 1
			}
			recons := 0
			for _, k := range keys {
				if strings.Contains(k, ":on:") {
					recons++
				}
			}
			m := power.Metrics{ContinuousStopped: stops, Reconnects: recons, WorstSpread: worst}
			feasibleSig[sig] = true
			count++
			k3 := m.Key()
			if first || k3[0] < bestKey[0] || (k3[0] == bestKey[0] && (k3[1] < bestKey[1] ||
				(k3[1] == bestKey[1] && (k3[2] < bestKey[2] || (k3[2] == bestKey[2] && sig < bestSig))))) {
				first = false
				bestKey = k3
				bestSig = sig
				bestMetrics = m
			}
			return
		}
		for ci := 0; ci < 2; ci++ {
			if consumed[ci] >= len(chains[ci]) {
				continue
			}
			act := chains[ci][consumed[ci]]
			next := map[string]oraConn{}
			for k, v := range state {
				next[k] = v
			}
			if act.op == "off" {
				delete(next, act.dev)
			} else {
				next[act.dev] = oraConn{circ: act.circ, phase: act.phase, load: loadByDev[act.dev]}
			}
			ok, w := safe(next)
			if !ok {
				continue
			}
			nw := worst
			if w > nw {
				nw = w
			}
			nc := consumed
			nc[ci]++
			enumerate(nc, next, append(append([]string{}, keys...), act.key), nw)
		}
	}

	// Initial frozen state: a on c0/pa.
	initial := map[string]oraConn{aID: {circ: c0, phase: pa, load: loadByDev[aID]}}
	ok, w0 := safe(initial)
	if !ok {
		t.Fatal("oracle: frozen initial state is not safe")
	}
	enumerate([2]int{}, initial, nil, w0)
	return feasibleSig, bestSig, bestMetrics, count
}

func max3o(a, b, c int) int {
	m := a
	if b > m {
		m = b
	}
	if c > m {
		m = c
	}
	return m
}
func min3o(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

// TestSmallExampleIndependentEnumeration drives the real fixture through the
// ingest endpoint and cross-checks every order against the independent oracle.
func TestSmallExampleIndependentEnumeration(t *testing.T) {
	seed := loadRealSeed(t)
	sc := power.SmallScenario(seed)
	h := newTestServer(t)

	// Drive the ingest endpoint with the exact bytes of the provided fixture.
	code, body := doInProcess(t, h, http.MethodPost, "/api/v1/ingest/overlap", realFixtureBytes(t))
	if code != http.StatusOK {
		t.Fatalf("ingest/overlap status=%d body=%s", code, body)
	}
	resp := decode[smallResp](t, body)
	if resp.Conflict != nil {
		t.Fatalf("unexpected conflict: %s", resp.Conflict.Summary)
	}

	// Independent oracle over the same fixture + overlay.
	oracleSigs, oracleBestSig, oracleBest, oracleCount := oracleEnumerate(t, seed, sc)
	if oracleCount != 10 {
		t.Fatalf("oracle feasible orders = %d, want 10", oracleCount)
	}
	if resp.Plan.EnumeratedOrders != oracleCount || len(resp.Orders) != oracleCount {
		t.Fatalf("API enumerated=%d orders=%d, oracle=%d",
			resp.Plan.EnumeratedOrders, len(resp.Orders), oracleCount)
	}
	if len(resp.Plan.OrderSignatures) != oracleCount {
		t.Fatalf("signature list len=%d want %d", len(resp.Plan.OrderSignatures), oracleCount)
	}

	// Every API order signature must be a feasible oracle order and vice versa.
	apiSigs := map[string]bool{}
	for _, o := range resp.Orders {
		apiSigs[o.Signature] = true
		if !oracleSigs[o.Signature] {
			t.Errorf("API order not found in independent oracle: %s", strings.ReplaceAll(o.Signature, "\x1f", " | "))
		}
	}
	if len(apiSigs) != oracleCount {
		t.Errorf("API unique signatures=%d want %d", len(apiSigs), oracleCount)
	}
	for sig := range oracleSigs {
		if !apiSigs[sig] {
			t.Errorf("oracle order missing from API: %s", strings.ReplaceAll(sig, "\x1f", " | "))
		}
	}

	// The chosen optimum must match the oracle's lexicographic optimum.
	if resp.Plan.OrderSignatures[0] != oracleBestSig {
		t.Errorf("best signature mismatch:\n api=%s\n oracle=%s",
			strings.ReplaceAll(resp.Plan.OrderSignatures[0], "\x1f", " | "),
			strings.ReplaceAll(oracleBestSig, "\x1f", " | "))
	}
	got := resp.Plan.Metrics
	if got.ContinuousStopped != oracleBest.ContinuousStopped ||
		got.Reconnects != oracleBest.Reconnects || got.WorstSpread != oracleBest.WorstSpread {
		t.Errorf("optimal metrics api=%+v oracle=%+v", got, oracleBest)
	}
	if got.ContinuousStopped != 1 || got.Reconnects != 3 || got.Disconnects != 3 ||
		got.WorstSpread != 8 || got.TotalSteps != 8 || resp.Plan.OptimalOrderCount != 10 {
		t.Errorf("unexpected canonical metrics/opt-count: metrics=%+v optCount=%d", got, resp.Plan.OptimalOrderCount)
	}

	// The returned plan is the canonical serialised order P.
	if traces := planTrace(resp.Plan); !equalStrings(traces, canonicalP) {
		t.Errorf("canonical step trace mismatch:\n got:\n  %s\n want:\n  %s",
			strings.Join(traces, "\n  "), strings.Join(canonicalP, "\n  "))
	}

	// Exact per-step load vectors (the load vectors returned for affected场次).
	assertStepVectors(t, resp.Plan)

	// Final state is the certified new order: b on x/A = [7,0,0], y empty;
	// old session fully retired.
	if want := (power.Vector{7, 0, 0}); resp.Plan.FinalCircuitVectors["x"] != want {
		t.Errorf("final x vector = %v want %v", resp.Plan.FinalCircuitVectors["x"], want)
	}
	if want := (power.Vector{0, 0, 0}); resp.Plan.FinalCircuitVectors["y"] != want {
		t.Errorf("final y vector = %v want %v", resp.Plan.FinalCircuitVectors["y"], want)
	}
	if resp.Plan.FinalSessionVectors["new"] != (power.Vector{7, 0, 0}) {
		t.Errorf("final new session vector = %v", resp.Plan.FinalSessionVectors["new"])
	}
	if resp.Plan.FinalSessionVectors["old"] != (power.Vector{0, 0, 0}) {
		t.Errorf("final old session vector = %v (old batch retired)", resp.Plan.FinalSessionVectors["old"])
	}
}

// assertStepVectors pins the exact circuit/session vectors of canonical P.
func assertStepVectors(t *testing.T, p *power.Plan) {
	t.Helper()
	wantCirc := []map[string]power.Vector{
		{"x": {0, 0, 0}, "y": {0, 0, 0}}, // 1 a off x
		{"x": {0, 0, 0}, "y": {8, 0, 0}}, // 2 a on y
		{"x": {0, 0, 0}, "y": {8, 0, 0}}, // 3 warmup a
		{"x": {0, 0, 0}, "y": {0, 0, 0}}, // 4 a off y
		{"x": {0, 0, 0}, "y": {7, 0, 0}}, // 5 b on y
		{"x": {0, 0, 0}, "y": {7, 0, 0}}, // 6 warmup b
		{"x": {0, 0, 0}, "y": {0, 0, 0}}, // 7 b off y
		{"x": {7, 0, 0}, "y": {0, 0, 0}}, // 8 b on x
	}
	wantSess := []map[string]power.Vector{
		{"old": {0, 0, 0}, "new": {0, 0, 0}},
		{"old": {8, 0, 0}, "new": {0, 0, 0}},
		{"old": {8, 0, 0}, "new": {0, 0, 0}},
		{"old": {0, 0, 0}, "new": {0, 0, 0}},
		{"old": {0, 0, 0}, "new": {7, 0, 0}},
		{"old": {0, 0, 0}, "new": {7, 0, 0}},
		{"old": {0, 0, 0}, "new": {0, 0, 0}},
		{"old": {0, 0, 0}, "new": {7, 0, 0}},
	}
	if len(p.Steps) != len(wantCirc) {
		t.Fatalf("steps=%d want %d", len(p.Steps), len(wantCirc))
	}
	for i, s := range p.Steps {
		for cid, wv := range wantCirc[i] {
			if got := s.CircuitVectors[cid]; got != wv {
				t.Errorf("step %d circuit %s vector=%v want %v (full=%v)", i+1, cid, got, wv, s.CircuitVectors)
			}
		}
		for sid, wv := range wantSess[i] {
			if got := s.SessionVectors[sid]; got != wv {
				t.Errorf("step %d session %s vector=%v want %v (full=%v)", i+1, sid, got, wv, s.SessionVectors)
			}
		}
		// Steps 1-4 switch the old-batch device a (session old); steps 5-8 the
		// new-batch device b (session new).
		wantSessID := "old"
		if i >= 4 {
			wantSessID = "new"
		}
		if !equalStrings(s.AffectedSessions, []string{wantSessID}) {
			t.Errorf("step %d affected sessions=%v want [%s]", i+1, s.AffectedSessions, wantSessID)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
