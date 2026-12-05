// Package power implements the cross-venue distribution migration planner.
//
// It models two certified distribution orders (each safe on its own) and the
// staged switch-over that moves a site from the frozen old-booth wiring to the
// confirmed new-booth wiring. Every intermediate simultaneous energised group
// must respect each circuit's per-phase capacity and phase-spread limit.
package power

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Phase index. The venue is a standard three-phase A/B/C system.
const (
	PhaseA = 0
	PhaseB = 1
	PhaseC = 2
)

// PhaseNames is the canonical phase order.
var PhaseNames = [3]string{"A", "B", "C"}

// ParsePhase parses a single-phase label ("A"/"B"/"C"). The special labels
// "ABC" and "3" denote a balanced three-phase device.
func ParsePhase(s string) (int, bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "A", "L1":
		return PhaseA, true
	case "B", "L2":
		return PhaseB, true
	case "C", "L3":
		return PhaseC, true
	default:
		return -1, false
	}
}

// IsThreePhaseLabel reports whether a phase label denotes a 3Φ connection.
func IsThreePhaseLabel(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "ABC", "3", "3P", "THREE":
		return true
	default:
		return false
	}
}

// Vector is a per-phase load vector [A,B,C] in the same unit as circuit capacity.
type Vector [3]int

// String renders the vector as [A B C].
func (v Vector) String() string {
	return fmt.Sprintf("[%d %d %d]", v[PhaseA], v[PhaseB], v[PhaseC])
}

// Add returns v+o.
func (v Vector) Add(o Vector) Vector {
	return Vector{v[0] + o[0], v[1] + o[1], v[2] + o[2]}
}

// Sub returns v-o.
func (v Vector) Sub(o Vector) Vector {
	return Vector{v[0] - o[0], v[1] - o[1], v[2] - o[2]}
}

// MaxPhase returns the largest phase load.
func (v Vector) Max() int { return max3(v[0], v[1], v[2]) }

// MinPhase returns the smallest phase load.
func (v Vector) Min() int { return min3(v[0], v[1], v[2]) }

// Spread is the worst pairwise phase difference (max-min), i.e. the 相间差.
func (v Vector) Spread() int { return v.Max() - v.Min() }

// Total is the sum across phases.
func (v Vector) Total() int { return v[0] + v[1] + v[2] }

func max3(a, b, c int) int {
	m := a
	if b > m {
		m = b
	}
	if c > m {
		m = c
	}
	return m
}

func min3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

// Circuit is a distribution circuit with a per-phase capacity.
type Circuit struct {
	ID        string `json:"id"`
	Cap       Vector `json:"cap"`                  // per-phase capacity (A,B,C)
	SpreadMax int    `json:"spread_max,omitempty"` // optional per-circuit 相间差上限; 0 => use scenario limit
	SessionID string `json:"session_id,omitempty"` // owning 场次 (reporting only)
}

// Capacity returns the effective per-phase capacity vector.
func (c Circuit) Capacity() Vector { return c.Cap }

// DeviceKind distinguishes single-phase and three-phase equipment.
type DeviceKind string

const (
	KindSingle DeviceKind = "single"
	KindThree  DeviceKind = "three"
)

// Preheat is a mandatory short warm-up stint on a shared/backup circuit.
// Duration is measured in plan hold-ticks (emitted as a warmup step).
type Preheat struct {
	Circuit  string `json:"circuit"`
	Duration int    `json:"duration"`
}

// Device is a piece of exhibition equipment.
type Device struct {
	ID         string     `json:"id"`
	Load       int        `json:"load"`  // single: load on Phase; three: per-phase load (balanced)
	Phase      string     `json:"phase"` // "A"/"B"/"C" for 1Φ; "ABC" for 3Φ
	Kind       DeviceKind `json:"kind,omitempty"`
	Continuous bool       `json:"continuous"`      // needs uninterrupted/continuous operation
	Batch      string     `json:"batch,omitempty"` // "old" / "new" or batch id
	SessionID  string     `json:"session_id,omitempty"`
	Preheat    *Preheat   `json:"preheat,omitempty"`
}

// KindOrDerive returns the explicit kind or derives it from Phase.
func (d Device) KindOrDerive() DeviceKind {
	if d.Kind != "" {
		return d.Kind
	}
	if IsThreePhaseLabel(d.Phase) {
		return KindThree
	}
	return KindSingle
}

// ContributionAt returns the load vector contributed when connected at the
// given phase label. For a 1Φ device Load lands on that phase; for a 3Φ device
// Load is the per-phase contribution on all three phases.
func (d Device) ContributionAt(phase string) Vector {
	if d.KindOrDerive() == KindThree || IsThreePhaseLabel(phase) || IsThreePhaseLabel(d.Phase) {
		return Vector{d.Load, d.Load, d.Load}
	}
	p, ok := ParsePhase(phase)
	if !ok {
		return Vector{}
	}
	var v Vector
	v[p] = d.Load
	return v
}

// DefaultPhase is the phase label the device uses when no connection phase is
// given (its rated phase).
func (d Device) DefaultPhase() string {
	if d.KindOrDerive() == KindThree {
		return "ABC"
	}
	if _, ok := ParsePhase(d.Phase); ok {
		return strings.ToUpper(strings.TrimSpace(d.Phase))
	}
	return "A"
}

// Session is a 场次 (show/venue slot) with its own certified distribution order.
type Session struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Kind string `json:"kind,omitempty"` // "old" (frozen) or "new" (target)
}

// WiringEntry is one locked/approved device-to-circuit connection.
// Phase is "A"/"B"/"C" or "ABC". A nil-ish entry with empty DeviceID is not used.
type WiringEntry struct {
	DeviceID  string `json:"device_id"`
	CircuitID string `json:"circuit_id"`
	Phase     string `json:"phase"`
	Locked    bool   `json:"locked,omitempty"` // certified/locked plan entry
	SessionID string `json:"session_id,omitempty"`
}

// Conn is a resolved connection (device on a circuit at a phase).
type Conn struct {
	DeviceID  string
	CircuitID string
	Phase     string
}

func (w WiringEntry) Conn() Conn {
	return Conn{DeviceID: w.DeviceID, CircuitID: w.CircuitID, Phase: w.Phase}
}

// Limits holds global migration safety limits.
type Limits struct {
	// PhaseSpreadMax is the maximum allowed max-min phase load on any circuit
	// at any stage. 0 means no spread limit (per-phase capacity still applies).
	PhaseSpreadMax int `json:"phase_spread_max"`
}

// Scenario is the full input document for a cross-venue migration.
type Scenario struct {
	Name       string        `json:"name"`
	Phases     []string      `json:"phases,omitempty"`
	Circuits   []Circuit     `json:"circuits"`
	Devices    []Device      `json:"devices"`
	Sessions   []Session     `json:"sessions,omitempty"`
	Frozen     []WiringEntry `json:"frozen"` // current frozen/locked wiring (start state)
	Target     []WiringEntry `json:"target"` // certified new order (end state); device absent => retired/off
	Limits     Limits        `json:"limits"`
	BatchOrder []string      `json:"batch_order,omitempty"` // optional batch precedence (e.g. ["old","new"])
	// OrderDependencies are explicit sequencing gates: First must complete
	// before Then may move (batch hand-over rules / reviewable dependency conflicts).
	OrderDependencies []OrderDep `json:"order_dependencies,omitempty"`
}

// Index maps entities by id.
type Index struct {
	Circuits map[string]Circuit
	Devices  map[string]Device
	Sessions map[string]Session
	Frozen   map[string]WiringEntry // device -> entry
	Target   map[string]WiringEntry
}

// BuildIndex validates and indexes the scenario. It returns a descriptive error
// for dangling references or duplicate ids.
func (s *Scenario) BuildIndex() (*Index, error) {
	idx := &Index{
		Circuits: map[string]Circuit{},
		Devices:  map[string]Device{},
		Sessions: map[string]Session{},
		Frozen:   map[string]WiringEntry{},
		Target:   map[string]WiringEntry{},
	}
	for _, c := range s.Circuits {
		if c.ID == "" {
			return nil, fmt.Errorf("circuit with empty id")
		}
		if _, dup := idx.Circuits[c.ID]; dup {
			return nil, fmt.Errorf("duplicate circuit id %q", c.ID)
		}
		if c.Cap[PhaseA] < 0 || c.Cap[PhaseB] < 0 || c.Cap[PhaseC] < 0 {
			return nil, fmt.Errorf("circuit %q has negative capacity %v", c.ID, c.Cap)
		}
		idx.Circuits[c.ID] = c
	}
	for _, d := range s.Devices {
		if d.ID == "" {
			return nil, fmt.Errorf("device with empty id")
		}
		if _, dup := idx.Devices[d.ID]; dup {
			return nil, fmt.Errorf("duplicate device id %q", d.ID)
		}
		if d.Load < 0 {
			return nil, fmt.Errorf("device %q has negative load %d", d.ID, d.Load)
		}
		if d.Preheat != nil {
			if _, ok := idx.Circuits[d.Preheat.Circuit]; !ok {
				return nil, fmt.Errorf("device %q preheat references unknown circuit %q", d.ID, d.Preheat.Circuit)
			}
			if d.Preheat.Duration < 0 {
				return nil, fmt.Errorf("device %q preheat duration must be >= 0", d.ID)
			}
		}
		idx.Devices[d.ID] = d
	}
	for _, sess := range s.Sessions {
		idx.Sessions[sess.ID] = sess
	}
	checkEntries := func(entries []WiringEntry, where string) error {
		seen := map[string]bool{}
		for _, w := range entries {
			if w.DeviceID == "" {
				continue
			}
			d, ok := idx.Devices[w.DeviceID]
			if !ok {
				return fmt.Errorf("%s references unknown device %q", where, w.DeviceID)
			}
			if _, ok := idx.Circuits[w.CircuitID]; !ok {
				return fmt.Errorf("%s device %q references unknown circuit %q", where, w.DeviceID, w.CircuitID)
			}
			if !IsThreePhaseLabel(w.Phase) {
				if _, ok := ParsePhase(w.Phase); !ok {
					return fmt.Errorf("%s device %q has bad phase %q", where, w.DeviceID, w.Phase)
				}
			}
			// A 3Φ device must be wired on ABC; a 1Φ device on a single phase.
			if d.KindOrDerive() == KindThree && !IsThreePhaseLabel(w.Phase) {
				return fmt.Errorf("%s three-phase device %q must connect on ABC, got %q", where, w.DeviceID, w.Phase)
			}
			if d.KindOrDerive() == KindSingle && IsThreePhaseLabel(w.Phase) {
				return fmt.Errorf("%s single-phase device %q cannot connect on %q", where, w.DeviceID, w.Phase)
			}
			if seen[w.DeviceID] {
				return fmt.Errorf("%s has duplicate wiring for device %q", where, w.DeviceID)
			}
			seen[w.DeviceID] = true
		}
		return nil
	}
	if err := checkEntries(s.Frozen, "frozen"); err != nil {
		return nil, err
	}
	if err := checkEntries(s.Target, "target"); err != nil {
		return nil, err
	}
	for _, w := range s.Frozen {
		if w.DeviceID != "" {
			idx.Frozen[w.DeviceID] = w
		}
	}
	for _, w := range s.Target {
		if w.DeviceID != "" {
			idx.Target[w.DeviceID] = w
		}
	}
	return idx, nil
}

// OverlapSeed is the compact tuple format used by task/migration-overlap.json.
//
//	circuits: [id, capA, capB, capC]
//	devices:  [id, load, phase, continuous]
//	preheat:  [deviceID, backupCircuitID, duration]
type OverlapSeed struct {
	Circuits []SeedCircuit
	Devices  []SeedDevice
	Preheat  []SeedPreheat
	Phases   []string
}

// SeedCircuit is a compact circuit row.
type SeedCircuit struct {
	ID  string
	Cap Vector
}

// SeedDevice is a compact device row.
type SeedDevice struct {
	ID         string
	Load       int
	Phase      string
	Continuous bool
}

// SeedPreheat is a compact preheat row.
type SeedPreheat struct {
	DeviceID  string
	CircuitID string
	Duration  int
}

// ParseOverlapSeed decodes the compact migration-overlap.json document.
func ParseOverlapSeed(data []byte) (*OverlapSeed, error) {
	var raw struct {
		Circuits [][]json.RawMessage `json:"circuits"`
		Devices  [][]json.RawMessage `json:"devices"`
		Preheat  [][]json.RawMessage `json:"preheat"`
		Phases   []string            `json:"phases"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse overlap seed: %w", err)
	}
	seed := &OverlapSeed{Phases: raw.Phases}
	for i, row := range raw.Circuits {
		if len(row) != 4 {
			return nil, fmt.Errorf("circuit row %d must have 4 fields, got %d", i, len(row))
		}
		var id string
		if err := json.Unmarshal(row[0], &id); err != nil {
			return nil, fmt.Errorf("circuit row %d id: %w", i, err)
		}
		var cap Vector
		for p := 0; p < 3; p++ {
			if err := json.Unmarshal(row[1+p], &cap[p]); err != nil {
				return nil, fmt.Errorf("circuit %q cap phase %d: %w", id, p, err)
			}
		}
		seed.Circuits = append(seed.Circuits, SeedCircuit{ID: id, Cap: cap})
	}
	for i, row := range raw.Devices {
		if len(row) != 4 {
			return nil, fmt.Errorf("device row %d must have 4 fields, got %d", i, len(row))
		}
		var d SeedDevice
		if err := json.Unmarshal(row[0], &d.ID); err != nil {
			return nil, fmt.Errorf("device row %d id: %w", i, err)
		}
		if err := json.Unmarshal(row[1], &d.Load); err != nil {
			return nil, fmt.Errorf("device %q load: %w", d.ID, err)
		}
		if err := json.Unmarshal(row[2], &d.Phase); err != nil {
			return nil, fmt.Errorf("device %q phase: %w", d.ID, err)
		}
		if err := json.Unmarshal(row[3], &d.Continuous); err != nil {
			return nil, fmt.Errorf("device %q continuous: %w", d.ID, err)
		}
		seed.Devices = append(seed.Devices, d)
	}
	for i, row := range raw.Preheat {
		if len(row) != 3 {
			return nil, fmt.Errorf("preheat row %d must have 3 fields, got %d", i, len(row))
		}
		var p SeedPreheat
		if err := json.Unmarshal(row[0], &p.DeviceID); err != nil {
			return nil, fmt.Errorf("preheat row %d device: %w", i, err)
		}
		if err := json.Unmarshal(row[1], &p.CircuitID); err != nil {
			return nil, fmt.Errorf("preheat row %d circuit: %w", i, err)
		}
		if err := json.Unmarshal(row[2], &p.Duration); err != nil {
			return nil, fmt.Errorf("preheat row %d duration: %w", i, err)
		}
		seed.Preheat = append(seed.Preheat, p)
	}
	return seed, nil
}
