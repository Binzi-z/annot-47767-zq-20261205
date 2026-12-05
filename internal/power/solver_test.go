package power

import (
	"strings"
	"testing"
)

func TestVectorArithmeticAndSpread(t *testing.T) {
	v := Vector{8, 0, 4}
	if v.Spread() != 8 || v.Max() != 8 || v.Min() != 0 || v.Total() != 12 {
		t.Fatalf("vector stats wrong: %+v", v)
	}
	if got := v.Add(Vector{0, 4, 0}); got != (Vector{8, 4, 4}) {
		t.Fatalf("add wrong: %v", got)
	}
	if got := v.Sub(Vector{8, 0, 4}); got != (Vector{0, 0, 0}) {
		t.Fatalf("sub wrong: %v", got)
	}
}

func TestLexicographicObjectiveRanking(t *testing.T) {
	// The brief's order: (1) fewest continuous stops, (2) fewest reconnections,
	// (3) smallest worst phase spread.
	candidates := []*Order{
		{Signature: "C", Metrics: Metrics{ContinuousStopped: 2, Reconnects: 2, WorstSpread: 3}},
		{Signature: "A", Metrics: Metrics{ContinuousStopped: 1, Reconnects: 5, WorstSpread: 9}},
		{Signature: "B", Metrics: Metrics{ContinuousStopped: 1, Reconnects: 2, WorstSpread: 9}},
		{Signature: "D", Metrics: Metrics{ContinuousStopped: 1, Reconnects: 2, WorstSpread: 4}},
		{Signature: "E", Metrics: Metrics{ContinuousStopped: 1, Reconnects: 2, WorstSpread: 4}},
	}
	sortOrders(candidates)
	got := []string{candidates[0].Signature, candidates[1].Signature, candidates[2].Signature,
		candidates[3].Signature, candidates[4].Signature}
	// D and E tie on the full key -> signature ascending (D < E); then B (spread9);
	// then A (more reconnects); then C (more continuous stops).
	want := []string{"D", "E", "B", "A", "C"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ranking = %v want %v", got, want)
	}
}

func TestParseEmbeddedSeed(t *testing.T) {
	seed, err := ParseOverlapSeed(embeddedOverlapSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(seed.Circuits) != 2 || seed.Circuits[0].ID != "x" || seed.Circuits[0].Cap != (Vector{12, 12, 12}) {
		t.Fatalf("circuits parsed wrong: %+v", seed.Circuits)
	}
	if len(seed.Devices) != 2 || seed.Devices[0].ID != "a" || !seed.Devices[0].Continuous ||
		seed.Devices[1].ID != "b" || seed.Devices[1].Load != 7 {
		t.Fatalf("devices parsed wrong: %+v", seed.Devices)
	}
	if len(seed.Preheat) != 2 || seed.Preheat[0].DeviceID != "a" ||
		seed.Preheat[0].CircuitID != "y" || seed.Preheat[0].Duration != 2 {
		t.Fatalf("preheat parsed wrong: %+v", seed.Preheat)
	}
}

func TestSmallScenarioEnumerationAndOptimum(t *testing.T) {
	seed, err := ParseOverlapSeed(embeddedOverlapSeed)
	if err != nil {
		t.Fatal(err)
	}
	sc := SmallScenario(seed)
	orders, conflict, err := EnumerateOrders(sc)
	if err != nil {
		t.Fatal(err)
	}
	if conflict != nil {
		t.Fatalf("unexpected conflict: %s", conflict.Summary)
	}
	if len(orders) != 10 {
		t.Fatalf("orders=%d want 10", len(orders))
	}
	plan := PlanFromEnumeration(sc, orders)
	if plan.EnumeratedOrders != 10 || plan.OptimalOrderCount != 10 {
		t.Fatalf("counts enum=%d opt=%d", plan.EnumeratedOrders, plan.OptimalOrderCount)
	}
	if plan.Metrics.Key() != ([3]int{1, 3, 8}) {
		t.Fatalf("optimal key=%v want [1 3 8]", plan.Metrics.Key())
	}
	// The lex-first signature is the fully serialised a-first chain.
	first := strings.Split(plan.OrderSignatures[0], "\x1f")
	wantFirst := []string{
		"a:off:x/A", "a:on:y/A", "a:off:y/A",
		"b:on:y/A", "b:off:y/A", "b:on:x/A",
	}
	if strings.Join(first, "|") != strings.Join(wantFirst, "|") {
		t.Fatalf("canonical signature = %v want %v", first, wantFirst)
	}
	// Every emitted step must satisfy the safety limits (defence in depth).
	for _, s := range plan.Steps {
		if v := sc.CheckVectors(s.CircuitVectors); len(v) > 0 {
			t.Fatalf("step %d violates constraints: %+v", s.Index, v)
		}
	}
}

func TestConflictReportForCyclicDeps(t *testing.T) {
	sc := &Scenario{
		Name:   "cycle",
		Limits: Limits{PhaseSpreadMax: 100},
		Circuits: []Circuit{
			{ID: "c1", Cap: Vector{6, 6, 6}},
			{ID: "c2", Cap: Vector{6, 6, 6}},
		},
		Devices: []Device{
			{ID: "p", Load: 6, Phase: "A"},
			{ID: "q", Load: 6, Phase: "A"},
		},
		Frozen: []WiringEntry{
			{DeviceID: "p", CircuitID: "c1", Phase: "A"},
			{DeviceID: "q", CircuitID: "c2", Phase: "A"},
		},
		Target: []WiringEntry{
			{DeviceID: "p", CircuitID: "c2", Phase: "A"},
			{DeviceID: "q", CircuitID: "c1", Phase: "A"},
		},
		OrderDependencies: []OrderDep{
			{First: "q", Then: "p"}, {First: "p", Then: "q"},
		},
	}
	_, err := SolvePlan(sc)
	var ce *ConflictError
	if !asConflict(err, &ce) {
		t.Fatalf("expected ConflictError, got %v", err)
	}
	if len(ce.Report.Cycles) == 0 {
		t.Fatalf("expected cycle in report: %+v", ce.Report)
	}
}

func asConflict(err error, target **ConflictError) bool {
	for err != nil {
		if c, ok := err.(*ConflictError); ok {
			*target = c
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
