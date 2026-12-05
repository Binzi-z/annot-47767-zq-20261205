package power

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed testdata/migration-overlap.json
var embeddedOverlapSeed []byte

// EmbeddedOverlapSeed returns the compact small-example fixture bundled with
// the package (a byte-identical copy of task/migration-overlap.json).
func EmbeddedOverlapSeed() []byte { return embeddedOverlapSeed }

// EmbeddedSmallScenario parses the bundled seed and builds the small hand-over
// scenario.
func EmbeddedSmallScenario() (*Scenario, error) {
	seed, err := ParseOverlapSeed(embeddedOverlapSeed)
	if err != nil {
		return nil, err
	}
	return SmallScenario(seed), nil
}

// SmallScenario turns the compact migration-overlap seed into the full
// two-场次 cross-venue hand-over kernel.
//
// Overlay (the two certified orders that are individually safe but overlap on
// the same phase/circuit during migration):
//
//	old 场次 "old" (旧展台, frozen current state):
//	    first seed device (a, continuous, load 8 on its phase) -> first circuit
//	    (x, per-phase 12) at the device phase.                x/A = 8  safe
//	new 场次 "new" (新展台, certified target order):
//	    second seed device (b, load 7) -> the SAME first circuit x at its phase.
//	                                                            x/A = 7  safe alone
//
// Naive overlap (a and b together on x/A) = 15 > cap 12 and spread 15 > the
// spread limit 8. Both devices carry the seed's mandatory preheat on the shared
// backup circuit (y, cap 9): a dwell 2, b dwell 1. The migration retires the
// old device (ends off) and installs the new one through the shared backup, so
// the backup must be serialised. This is the small example used to independently
// enumerate disconnect/reconnect orders, shared-backup use and the frozen start.
func SmallScenario(seed *OverlapSeed) *Scenario {
	sc := &Scenario{
		Name:   "small-migration-overlap",
		Phases: []string{"A", "B", "C"},
		Limits: Limits{PhaseSpreadMax: 8},
		Sessions: []Session{
			{ID: "old", Name: "旧展台·第一场(冻结配电单)", Kind: "old"},
			{ID: "new", Name: "新展台·第二场(核准配电单)", Kind: "new"},
		},
	}
	for _, c := range seed.Circuits {
		sc.Circuits = append(sc.Circuits, Circuit{ID: c.ID, Cap: c.Cap})
	}
	preheatByDev := map[string]*Preheat{}
	for _, p := range seed.Preheat {
		pp := p
		preheatByDev[p.DeviceID] = &Preheat{Circuit: pp.CircuitID, Duration: pp.Duration}
	}
	for i, d := range seed.Devices {
		batch := "new"
		sess := "new"
		if i == 0 {
			batch, sess = "old", "old"
		}
		sc.Devices = append(sc.Devices, Device{
			ID: d.ID, Load: d.Load, Phase: d.Phase,
			Kind: KindSingle, Continuous: d.Continuous,
			Batch: batch, SessionID: sess, Preheat: preheatByDev[d.ID],
		})
	}
	if len(seed.Devices) >= 1 && len(seed.Circuits) >= 1 {
		oldDev := seed.Devices[0]
		sc.Frozen = append(sc.Frozen, WiringEntry{
			DeviceID: oldDev.ID, CircuitID: seed.Circuits[0].ID,
			Phase: oldDev.Phase, Locked: true, SessionID: "old",
		})
	}
	if len(seed.Devices) >= 2 && len(seed.Circuits) >= 1 {
		newDev := seed.Devices[1]
		sc.Target = append(sc.Target, WiringEntry{
			DeviceID: newDev.ID, CircuitID: seed.Circuits[0].ID,
			Phase: newDev.Phase, Locked: true, SessionID: "new",
		})
	}
	return sc
}

// LargeScenario builds the full-size two-batch migration used for the impact
// analysis. It scales the small kernel: 9 old-batch devices being retired and
// 9 new-batch devices being installed across 5 main circuits plus two shared
// preheat backups, including balanced three-phase devices and explicit
// sequencing gates. Every frozen/target plan is individually safe.
func LargeScenario() *Scenario {
	sc := &Scenario{
		Name:   "large-cross-venue-migration",
		Phases: []string{"A", "B", "C"},
		Limits: Limits{PhaseSpreadMax: 10},
		// Strict batch hand-over: the entire old batch (including its shared
		// backup warm-up stints) completes before any new-batch device moves.
		BatchOrder: []string{"old", "new"},
		Sessions: []Session{
			{ID: "old", Name: "旧展台批次(冻结)", Kind: "old"},
			{ID: "new", Name: "新展台批次(核准)", Kind: "new"},
		},
		Circuits: []Circuit{
			{ID: "c1", Cap: Vector{20, 20, 20}},
			{ID: "c2", Cap: Vector{16, 16, 16}},
			{ID: "c3", Cap: Vector{14, 14, 14}},
			{ID: "c4", Cap: Vector{12, 12, 12}},
			{ID: "c5", Cap: Vector{10, 10, 10}},
			{ID: "bk1", Cap: Vector{8, 8, 8}}, // tight shared preheat backup
			{ID: "bk2", Cap: Vector{9, 9, 9}}, // second shared preheat backup
		},
	}

	add := func(d Device) { sc.Devices = append(sc.Devices, d) }
	// ---- old batch: frozen live wiring (each vector safe) ----
	add(Device{ID: "O1", Load: 6, Phase: "A", Kind: KindSingle, Continuous: true, Batch: "old", SessionID: "old"})
	add(Device{ID: "O2", Load: 5, Phase: "B", Kind: KindSingle, Batch: "old", SessionID: "old"})
	add(Device{ID: "O3", Load: 4, Phase: "C", Kind: KindSingle, Continuous: true, Batch: "old", SessionID: "old",
		Preheat: &Preheat{Circuit: "bk2", Duration: 2}})
	add(Device{ID: "O4", Load: 8, Phase: "A", Kind: KindSingle, Batch: "old", SessionID: "old"})
	add(Device{ID: "O5", Load: 3, Phase: "ABC", Kind: KindThree, Continuous: true, Batch: "old", SessionID: "old"})
	add(Device{ID: "O6", Load: 4, Phase: "B", Kind: KindSingle, Batch: "old", SessionID: "old"})
	add(Device{ID: "O7", Load: 6, Phase: "A", Kind: KindSingle, Batch: "old", SessionID: "old",
		Preheat: &Preheat{Circuit: "bk1", Duration: 2}})
	add(Device{ID: "O8", Load: 5, Phase: "C", Kind: KindSingle, Continuous: true, Batch: "old", SessionID: "old",
		Preheat: &Preheat{Circuit: "bk1", Duration: 1}})
	add(Device{ID: "O9", Load: 7, Phase: "B", Kind: KindSingle, Continuous: true, Batch: "old", SessionID: "old"})

	sc.Frozen = []WiringEntry{
		{DeviceID: "O1", CircuitID: "c1", Phase: "A", Locked: true, SessionID: "old"},
		{DeviceID: "O2", CircuitID: "c1", Phase: "B", Locked: true, SessionID: "old"}, // c1 [6,5,0]
		{DeviceID: "O3", CircuitID: "c2", Phase: "C", Locked: true, SessionID: "old"},
		{DeviceID: "O4", CircuitID: "c2", Phase: "A", Locked: true, SessionID: "old"}, // c2 [8,0,4]
		{DeviceID: "O5", CircuitID: "c3", Phase: "ABC", Locked: true, SessionID: "old"},
		{DeviceID: "O6", CircuitID: "c3", Phase: "B", Locked: true, SessionID: "old"}, // c3 [3,7,3]
		{DeviceID: "O7", CircuitID: "c4", Phase: "A", Locked: true, SessionID: "old"},
		{DeviceID: "O8", CircuitID: "c4", Phase: "C", Locked: true, SessionID: "old"}, // c4 [6,0,5]
		{DeviceID: "O9", CircuitID: "c5", Phase: "B", Locked: true, SessionID: "old"}, // c5 [0,7,0]
	}

	// ---- new batch: certified target wiring (each vector safe alone) ----
	add(Device{ID: "N1", Load: 7, Phase: "A", Kind: KindSingle, Continuous: true, Batch: "new", SessionID: "new",
		Preheat: &Preheat{Circuit: "bk1", Duration: 1}})
	add(Device{ID: "N2", Load: 4, Phase: "B", Kind: KindSingle, Batch: "new", SessionID: "new"})
	add(Device{ID: "N3", Load: 6, Phase: "C", Kind: KindSingle, Continuous: true, Batch: "new", SessionID: "new"})
	add(Device{ID: "N4", Load: 5, Phase: "A", Kind: KindSingle, Batch: "new", SessionID: "new"})
	add(Device{ID: "N5", Load: 3, Phase: "ABC", Kind: KindThree, Continuous: true, Batch: "new", SessionID: "new"})
	add(Device{ID: "N6", Load: 3, Phase: "B", Kind: KindSingle, Batch: "new", SessionID: "new"})
	add(Device{ID: "N7", Load: 8, Phase: "A", Kind: KindSingle, Batch: "new", SessionID: "new",
		Preheat: &Preheat{Circuit: "bk2", Duration: 3}}) // <- the mutated device
	add(Device{ID: "N8", Load: 6, Phase: "B", Kind: KindSingle, Continuous: true, Batch: "new", SessionID: "new"})
	add(Device{ID: "N9", Load: 4, Phase: "C", Kind: KindSingle, Batch: "new", SessionID: "new"})

	sc.Target = []WiringEntry{
		{DeviceID: "N1", CircuitID: "c1", Phase: "A", Locked: true, SessionID: "new"},
		{DeviceID: "N2", CircuitID: "c1", Phase: "B", Locked: true, SessionID: "new"}, // c1 target [7,4,0]
		{DeviceID: "N3", CircuitID: "c2", Phase: "C", Locked: true, SessionID: "new"},
		{DeviceID: "N4", CircuitID: "c2", Phase: "A", Locked: true, SessionID: "new"}, // c2 target [5,0,6]
		{DeviceID: "N5", CircuitID: "c3", Phase: "ABC", Locked: true, SessionID: "new"},
		{DeviceID: "N6", CircuitID: "c3", Phase: "B", Locked: true, SessionID: "new"}, // c3 target [3,6,3]
		{DeviceID: "N7", CircuitID: "c4", Phase: "A", Locked: true, SessionID: "new"}, // c4 target [8,0,0]
		{DeviceID: "N8", CircuitID: "c5", Phase: "B", Locked: true, SessionID: "new"},
		{DeviceID: "N9", CircuitID: "c5", Phase: "C", Locked: true, SessionID: "new"}, // c5 target [0,6,4]
	}

	// Satisfiable batch gates: the continuous main old device O1 finishes its
	// teardown before the continuous new main N1 may start its migration.
	sc.OrderDependencies = []OrderDep{
		{First: "O1", Then: "N1", Kind: "batch-handover"},
	}
	return sc
}

// MutateLargePreheat returns a deep-copied large scenario with exactly one
// device's warm-up requirement changed: N7 moves its mandatory preheat from
// the quiet backup bk2 (duration 3) into the contended shared backup bk1
// (duration 5). Endpoints (frozen/target) are untouched, so the final wiring is
// unchanged while the intermediate ordering/load trajectory changes.
func MutateLargePreheat(sc *Scenario) *Scenario {
	out := cloneScenario(sc)
	for i := range out.Devices {
		if out.Devices[i].ID == "N7" {
			out.Devices[i].Preheat = &Preheat{Circuit: "bk1", Duration: 5}
		}
	}
	out.Name = "large-cross-venue-migration+N7-preheat-mutation"
	return out
}

// LargeImpactBundle is the full before/after comparison for the large example.
type LargeImpactBundle struct {
	BaselineScenario *Scenario     `json:"baseline_scenario"`
	MutatedScenario  *Scenario     `json:"mutated_scenario"`
	BaselinePlan     *Plan         `json:"baseline_plan"`
	MutatedPlan      *Plan         `json:"mutated_plan"`
	Impact           *ImpactReport `json:"impact"`
}

// BuildLargeImpact solves the baseline and the mutated large scenario and
// computes the impact scope against the full plans.
func BuildLargeImpact() (*LargeImpactBundle, error) {
	base := LargeScenario()
	basePlan, err := SolvePlan(base)
	if err != nil {
		return nil, fmt.Errorf("baseline large solve: %w", err)
	}
	mut := MutateLargePreheat(base)
	mutPlan, err := SolvePlan(mut)
	if err != nil {
		return nil, fmt.Errorf("mutated large solve: %w", err)
	}
	impact := AnalyzeImpact(base, mut, basePlan, mutPlan)
	return &LargeImpactBundle{
		BaselineScenario: base, MutatedScenario: mut,
		BaselinePlan: basePlan, MutatedPlan: mutPlan, Impact: impact,
	}, nil
}

// cloneScenario deep-copies a scenario (slices/maps) enough for mutation.
func cloneScenario(in *Scenario) *Scenario {
	b, err := json.Marshal(in)
	if err != nil {
		panic(err)
	}
	var out Scenario
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return &out
}
