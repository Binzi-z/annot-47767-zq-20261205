package acceptance_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"example.invalid/annot-47767/internal/power"
)

// TestPreviewConfirmFlowInProcess covers the 录入 -> 预览 -> 确认 workflow over
// in-process requests, including the confirmed-plan store and the wrapper form.
func TestPreviewConfirmFlowInProcess(t *testing.T) {
	seed := loadRealSeed(t)
	sc := power.SmallScenario(seed)
	h := newTestServer(t)

	// Preview a bare scenario document.
	code, body := postJSON(t, h, "/api/v1/plan/preview", sc)
	if code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", code, body)
	}
	preview := decode[power.Plan](t, body)
	if preview.Confirmed {
		t.Error("preview must not be confirmed")
	}
	if traces := planTrace(&preview); !equalStrings(traces, canonicalP) {
		t.Fatalf("preview trace mismatch:\n got=%v\nwant=%v", traces, canonicalP)
	}
	if preview.Metrics.ContinuousStopped != 1 || preview.Metrics.Reconnects != 3 ||
		preview.Metrics.WorstSpread != 8 || preview.Metrics.TotalSteps != 8 {
		t.Fatalf("preview metrics unexpected: %+v", preview.Metrics)
	}

	// Preview also accepts the {"scenario": {...}} wrapper.
	code, body = postJSON(t, h, "/api/v1/plan/preview", map[string]any{"scenario": sc})
	if code != http.StatusOK {
		t.Fatalf("wrapped preview status=%d body=%s", code, body)
	}

	// Confirm persists the plan.
	code, body = postJSON(t, h, "/api/v1/plan/confirm", sc)
	if code != http.StatusCreated {
		t.Fatalf("confirm status=%d body=%s", code, body)
	}
	confirmed := decode[power.Plan](t, body)
	if !confirmed.Confirmed || confirmed.ID == "" {
		t.Fatalf("confirmed plan missing id/flag: %+v", confirmed)
	}
	if traces := planTrace(&confirmed); !equalStrings(traces, canonicalP) {
		t.Fatalf("confirmed trace mismatch")
	}

	// Fetch it back through the in-process GET route.
	code, body = doInProcess(t, h, http.MethodGet, "/api/v1/plans/"+confirmed.ID, nil)
	if code != http.StatusOK {
		t.Fatalf("get plan status=%d body=%s", code, body)
	}
	got := decode[power.Plan](t, body)
	if got.ID != confirmed.ID || !got.Confirmed || len(got.Steps) != len(confirmed.Steps) {
		t.Fatalf("fetched plan mismatch: id=%s confirmed=%v steps=%d", got.ID, got.Confirmed, len(got.Steps))
	}

	// Unknown id -> 404.
	if code, _ := doInProcess(t, h, http.MethodGet, "/api/v1/plans/plan-does-not-exist", nil); code != http.StatusNotFound {
		t.Fatalf("unknown plan status=%d want 404", code)
	}
}

// TestExampleSmallEndpoint checks the bundled-embed small example endpoint.
func TestExampleSmallEndpoint(t *testing.T) {
	h := newTestServer(t)
	code, body := doInProcess(t, h, http.MethodPost, "/api/v1/examples/small", nil)
	if code != http.StatusOK {
		t.Fatalf("small example status=%d body=%s", code, body)
	}
	resp := decode[smallResp](t, body)
	if resp.Plan == nil || resp.Plan.EnumeratedOrders != 10 {
		t.Fatalf("small example enumeration = %+v", resp.Plan)
	}
	if traces := planTrace(resp.Plan); !equalStrings(traces, canonicalP) {
		t.Fatalf("embedded small example trace mismatch")
	}
}

// TestConflictCapacityViaHTTP asserts a hard capacity conflict is returned as
// 409 with reproducible load/limit/excess numbers.
func TestConflictCapacityViaHTTP(t *testing.T) {
	sc := &power.Scenario{
		Name:   "conflict-capacity",
		Limits: power.Limits{PhaseSpreadMax: 100},
		Sessions: []power.Session{
			{ID: "old", Name: "old"}, {ID: "new", Name: "new"},
		},
		Circuits: []power.Circuit{
			{ID: "src", Cap: power.Vector{25, 25, 25}}, // frozen placement is safe
			{ID: "dst", Cap: power.Vector{5, 5, 5}},    // mandatory target cannot hold device alone
		},
		Devices: []power.Device{
			{ID: "big", Load: 20, Phase: "A", Kind: power.KindSingle, Continuous: true, SessionID: "old"},
		},
		Frozen: []power.WiringEntry{{DeviceID: "big", CircuitID: "src", Phase: "A", Locked: true, SessionID: "old"}},
		Target: []power.WiringEntry{{DeviceID: "big", CircuitID: "dst", Phase: "A", Locked: true, SessionID: "new"}},
	}
	h := newTestServer(t)
	code, body := postJSON(t, h, "/api/v1/plan/preview", sc)
	if code != http.StatusConflict {
		t.Fatalf("expected 409, got %d body=%s", code, body)
	}
	cr := decode[conflictResp](t, body)
	if cr.Conflict == nil {
		t.Fatalf("409 without conflict report: %s", body)
	}
	found := false
	for _, v := range cr.Conflict.Capacity {
		if v.CircuitID == "dst" && v.Phase == "A" && v.Load == 20 && v.Limit == 5 && v.Excess == 15 {
			found = true
		}
	}
	if !found {
		t.Errorf("capacity report missing reproducible dst violation (20>5 excess15): %+v", cr.Conflict.Capacity)
	}
	if len(cr.Conflict.RequiredPlacementIssues) == 0 {
		t.Errorf("expected required-placement root cause, report=%+v", cr.Conflict)
	}
	if !strings.Contains(cr.Conflict.Summary, "dst") {
		t.Errorf("summary should name the circuit, got: %s", cr.Conflict.Summary)
	}
}

// TestConflictDependencyCycleViaHTTP asserts a circular sequencing dependency
// is reported as a reviewable cycle with edges.
func TestConflictDependencyCycleViaHTTP(t *testing.T) {
	sc := &power.Scenario{
		Name:   "conflict-dependency-cycle",
		Limits: power.Limits{PhaseSpreadMax: 100},
		Sessions: []power.Session{
			{ID: "old"}, {ID: "new"},
		},
		Circuits: []power.Circuit{
			{ID: "c1", Cap: power.Vector{6, 6, 6}},
			{ID: "c2", Cap: power.Vector{6, 6, 6}},
		},
		Devices: []power.Device{
			{ID: "p", Load: 6, Phase: "A", Kind: power.KindSingle, SessionID: "old"},
			{ID: "q", Load: 6, Phase: "A", Kind: power.KindSingle, SessionID: "new"},
		},
		Frozen: []power.WiringEntry{
			{DeviceID: "p", CircuitID: "c1", Phase: "A"},
			{DeviceID: "q", CircuitID: "c2", Phase: "A"},
		},
		Target: []power.WiringEntry{
			{DeviceID: "p", CircuitID: "c2", Phase: "A"},
			{DeviceID: "q", CircuitID: "c1", Phase: "A"},
		},
		// p waits for q and q waits for p: no first legal move.
		OrderDependencies: []power.OrderDep{
			{First: "q", Then: "p", Kind: "handover"},
			{First: "p", Then: "q", Kind: "handover"},
		},
	}
	h := newTestServer(t)
	code, body := postJSON(t, h, "/api/v1/plan/preview", sc)
	if code != http.StatusConflict {
		t.Fatalf("expected 409, got %d body=%s", code, body)
	}
	cr := decode[conflictResp](t, body)
	if cr.Conflict == nil || len(cr.Conflict.Cycles) == 0 {
		t.Fatalf("expected dependency cycle report, body=%s", body)
	}
	cyc := cr.Conflict.Cycles[0]
	joined := stringsJoin(cyc.Cycle, "->")
	if !containsStr(cyc.Cycle, "p") || !containsStr(cyc.Cycle, "q") {
		t.Errorf("cycle %v must involve p and q", cyc.Cycle)
	}
	hasOrderEdge := false
	for _, e := range cr.Conflict.Edges {
		if e.Kind == "order" {
			hasOrderEdge = true
		}
	}
	if !hasOrderEdge {
		t.Errorf("expected order dependency edges, got %+v", cr.Conflict.Edges)
	}
	if !strings.Contains(cr.Conflict.Summary, "cycle") {
		t.Errorf("summary should mention cycle: %s", cr.Conflict.Summary)
	}
	t.Logf("reviewable conflict: %s; cycle=%s; edges=%d", cr.Conflict.Summary, joined, len(cr.Conflict.Edges))
}

// TestLargeImpactViaHTTP runs the full large example over an in-process request
// and checks the one-device preheat mutation's blast radius against the whole
// baseline plan.
func TestLargeImpactViaHTTP(t *testing.T) {
	h := newTestServer(t)
	start := time.Now()
	code, body := doInProcess(t, h, http.MethodPost, "/api/v1/examples/large/impact", nil)
	elapsed := time.Since(start)
	if code != http.StatusOK {
		t.Fatalf("large impact status=%d body=%s", code, body)
	}
	if elapsed > 15*time.Second {
		t.Fatalf("large impact endpoint took %s (>15s); planner too slow", elapsed)
	}
	bundle := decode[power.LargeImpactBundle](t, body)

	bm, mm := bundle.BaselinePlan.Metrics, bundle.MutatedPlan.Metrics
	if bm.TotalSteps != 33 || bm.ContinuousStopped != 5 || bm.Reconnects != 14 ||
		bm.WorstSpread != 8 || bm.Disconnects != 14 || bm.WarmupHolds != 5 {
		t.Errorf("baseline large metrics unexpected: %+v", bm)
	}
	if mm.TotalSteps != 33 || mm.WorstSpread != 8 {
		t.Errorf("mutated large metrics unexpected: %+v", mm)
	}

	im := bundle.Impact
	if im.MutatedDeviceID != "N7" {
		t.Errorf("mutated device = %q want N7", im.MutatedDeviceID)
	}
	if im.MutationBefore == nil || im.MutationBefore.Circuit != "bk2" || im.MutationBefore.Duration != 3 {
		t.Errorf("mutation before = %+v want bk2@3", im.MutationBefore)
	}
	if im.MutationAfter == nil || im.MutationAfter.Circuit != "bk1" || im.MutationAfter.Duration != 5 {
		t.Errorf("mutation after = %+v want bk1@5", im.MutationAfter)
	}

	wantAdded := []string{
		"N7:off:bk1/A",
		"N7:on:bk1/A",
		"N7:warmup:bk1/A:d5",
	}
	wantRemoved := []string{
		"N7:off:bk2/A",
		"N7:on:bk2/A",
		"N7:warmup:bk2/A:d3",
	}
	if !equalStrings(im.AddedStepKeys, wantAdded) {
		t.Errorf("added keys=%v want %v", im.AddedStepKeys, wantAdded)
	}
	if !equalStrings(im.RemovedStepKeys, wantRemoved) {
		t.Errorf("removed keys=%v want %v", im.RemovedStepKeys, wantRemoved)
	}
	if !equalStrings(im.AffectedDevices, []string{"N7"}) {
		t.Errorf("affected devices=%v want [N7]", im.AffectedDevices)
	}
	if !equalStrings(im.AffectedCircuits, []string{"bk1", "bk2"}) {
		t.Errorf("affected circuits=%v want [bk1 bk2]", im.AffectedCircuits)
	}
	if !equalStrings(im.AffectedSessions, []string{"new"}) {
		t.Errorf("affected sessions=%v want [new]", im.AffectedSessions)
	}
	if !im.FinalVectorsEqual {
		t.Error("preheat-only mutation must leave final wiring/vectors unchanged")
	}
	if !im.OrderingChanged {
		t.Error("mutation should change the plan signature")
	}
	// Only the two backup circuits' trajectories change; main circuits untouched.
	for cid, ci := range im.CircuitImpact {
		switch cid {
		case "bk1":
			if !ci.TrajectoryChanged || ci.PeakSpreadBefore != 7 || ci.PeakSpreadAfter != 8 {
				t.Errorf("bk1 impact unexpected: %+v", ci)
			}
		case "bk2":
			if !ci.TrajectoryChanged || ci.PeakSpreadBefore != 8 || ci.PeakSpreadAfter != 4 {
				t.Errorf("bk2 impact unexpected: %+v", ci)
			}
		default:
			if ci.TrajectoryChanged {
				t.Errorf("circuit %s trajectory unexpectedly changed", cid)
			}
		}
	}

	// The full baseline plan must contain the balanced 3Φ device N5 on c3/ABC
	// contributing [3,3,3] at its connect step.
	found3 := false
	for _, s := range bundle.BaselinePlan.Steps {
		if s.DeviceID == "N5" && s.Op == "connect" && s.ToPhase == "ABC" &&
			s.CircuitVectors["c3"] == (power.Vector{3, 3, 3}) {
			// N5 is installed after all old c3 devices (O5/O6) are disconnected,
			// so its balanced 3Φ contribution is exactly [3,3,3] at that step.
			found3 = true
		}
	}
	if !found3 {
		t.Error("baseline plan missing balanced 3Φ step N5 c3=[3,3,3]")
	}

	// Batch barrier (BatchOrder ["old","new"]): every old-batch step must come
	// before every new-batch step in both the baseline and mutated plans.
	assertBatchBarrier(t, bundle.BaselinePlan, "old", "new")
	assertBatchBarrier(t, bundle.MutatedPlan, "old", "new")

	// Cross-check the HTTP bundle against a fresh in-process solver run.
	fresh, err := power.BuildLargeImpact()
	if err != nil {
		t.Fatal(err)
	}
	if !equalStrings(fresh.Impact.AffectedDevices, im.AffectedDevices) ||
		!equalStrings(fresh.Impact.AffectedCircuits, im.AffectedCircuits) {
		t.Errorf("HTTP impact disagrees with direct solver run: %s", fresh.Impact.Summary)
	}
	t.Logf("large impact verified in %s: %s", elapsed, im.Summary)
}

// TestThreePhaseIngestAndValidation exercises 三相设备录入 and input validation.
func TestThreePhaseIngestAndValidation(t *testing.T) {
	sc := &power.Scenario{
		Name:   "three-phase-ingest",
		Limits: power.Limits{PhaseSpreadMax: 20},
		Circuits: []power.Circuit{
			{ID: "m", Cap: power.Vector{20, 20, 20}},
		},
		Sessions: []power.Session{{ID: "s"}},
		Devices: []power.Device{
			{ID: "tp", Load: 4, Phase: "ABC", Kind: power.KindThree, Continuous: true, SessionID: "s"},
			{ID: "sp", Load: 5, Phase: "B", Kind: power.KindSingle, SessionID: "s"},
		},
		Frozen: []power.WiringEntry{
			{DeviceID: "tp", CircuitID: "m", Phase: "ABC"},
			{DeviceID: "sp", CircuitID: "m", Phase: "B"}, // m frozen [4,9,4]
		},
		Target: []power.WiringEntry{
			{DeviceID: "tp", CircuitID: "m", Phase: "ABC"}, // unchanged -> stays
			{DeviceID: "sp", CircuitID: "m", Phase: "C"},   // re-phase B->C (one reroute)
		},
	}
	h := newTestServer(t)
	code, body := postJSON(t, h, "/api/v1/plan/preview", sc)
	if code != http.StatusOK {
		t.Fatalf("3PH preview status=%d body=%s", code, body)
	}
	plan := decode[power.Plan](t, body)
	if plan.Metrics.Reconnects != 1 { // only sp re-phases
		t.Errorf("reconnects=%d want 1 (tp unchanged)", plan.Metrics.Reconnects)
	}
	// The sp move: off m/B then on m/C; final m = tp [4,4,4] + sp C5 = [4,4,9].
	if got := plan.FinalCircuitVectors["m"]; got != (power.Vector{4, 4, 9}) {
		t.Errorf("final m vector=%v want [4 4 9]", got)
	}

	// Invalid: a single-phase device wired on ABC must be rejected (400).
	bad := *sc
	bad.Devices = []power.Device{
		{ID: "sp", Load: 5, Phase: "A", Kind: power.KindSingle},
	}
	bad.Frozen = nil
	bad.Target = []power.WiringEntry{{DeviceID: "sp", CircuitID: "m", Phase: "ABC"}}
	code, body = postJSON(t, h, "/api/v1/plan/preview", &bad)
	if code != http.StatusBadRequest {
		t.Errorf("invalid phase wiring status=%d want 400 body=%s", code, body)
	}

	// Unknown circuit reference -> 400.
	bad2 := *sc
	bad2.Target = []power.WiringEntry{{DeviceID: "sp", CircuitID: "nope", Phase: "C"}}
	code, _ = postJSON(t, h, "/api/v1/plan/preview", &bad2)
	if code != http.StatusBadRequest {
		t.Errorf("unknown circuit status=%d want 400", code)
	}
}

func stringsJoin(xs []string, sep string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += sep
		}
		out += x
	}
	return out
}

// assertBatchBarrier verifies all steps of batch first precede all steps of
// batch second in the emitted step order.
func assertBatchBarrier(t *testing.T, p *power.Plan, first, second string) {
	t.Helper()
	lastFirst, firstSecond := -1, len(p.Steps)
	sawFirst, sawSecond := false, false
	for i, s := range p.Steps {
		switch s.Batch {
		case first:
			lastFirst = i
			sawFirst = true
		case second:
			firstSecond = minInt(firstSecond, i)
			sawSecond = true
		}
	}
	if !sawFirst || !sawSecond {
		t.Fatalf("batch barrier: plan missing batches %q/%q (saw %v/%v)", first, second, sawFirst, sawSecond)
	}
	if lastFirst >= firstSecond {
		t.Errorf("batch barrier violated in plan %q: last %s step index %d >= first %s step index %d",
			p.Name, first, lastFirst, second, firstSecond)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
