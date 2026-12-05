package power

import (
	"fmt"
	"sort"
)

// ActionKind is one primitive switch-over operation.
type ActionKind string

const (
	// ActOff disconnects / powers a device down from its current connection.
	ActOff ActionKind = "off"
	// ActOn connects / powers a device up at a position (backup preheat or target).
	ActOn ActionKind = "on"
)

// Action is one ordered primitive in a device's migration chain.
type Action struct {
	Kind           ActionKind `json:"kind"`
	DeviceID       string     `json:"device_id"`
	Pos            Conn       `json:"pos"`
	Warmup         bool       `json:"warmup,omitempty"`
	WarmupDuration int        `json:"warmup_duration,omitempty"`
	Stage          string     `json:"stage,omitempty"`
}

// Key is a stable identity used for deterministic tie-breaking and signatures.
func (a Action) Key() string {
	return fmt.Sprintf("%s:%s:%s/%s", a.DeviceID, a.Kind, a.Pos.CircuitID, a.Pos.Phase)
}

// Route is the fixed per-device migration chain derived from the frozen and
// target wiring plus the mandatory preheat requirement.
type Route struct {
	Device      Device
	Start       *Conn // frozen position; nil => device starts off (new batch)
	End         *Conn // target position; nil => device is retired / ends off
	Actions     []Action
	HasMovement bool
}

// BuildRoutes derives the per-device action chains.
//
// Chain rules (from the brief):
//   - a device may only change circuit after being powered off (off -> on);
//   - a device with a preheat requirement must first be connected to the
//     shared/backup circuit, dwell there (warmup step), then be powered off
//     before its final target connection;
//   - a device whose frozen and target wiring are identical stays energised and
//     produces no actions.
func BuildRoutes(sc *Scenario, idx *Index) []Route {
	ids := make([]string, 0, len(idx.Devices))
	for id := range idx.Devices {
		ids = append(ids, id)
	}
	// Stable order for deterministic construction.
	sort.Strings(ids)

	routes := make([]Route, 0, len(ids))
	for _, id := range ids {
		d := idx.Devices[id]
		r := Route{Device: d}
		if f, ok := idx.Frozen[id]; ok {
			c := f.Conn()
			r.Start = &c
		}
		if t, ok := idx.Target[id]; ok {
			c := t.Conn()
			r.End = &c
		}

		same := r.Start != nil && r.End != nil &&
			r.Start.CircuitID == r.End.CircuitID && r.Start.Phase == r.End.Phase
		if same {
			r.HasMovement = false
			routes = append(routes, r)
			continue
		}
		r.HasMovement = true

		if r.Start != nil {
			r.Actions = append(r.Actions, Action{
				Kind: ActOff, DeviceID: id, Pos: *r.Start, Stage: "disconnect-frozen",
			})
		}
		if d.Preheat != nil {
			bp := Conn{DeviceID: id, CircuitID: d.Preheat.Circuit, Phase: d.DefaultPhase()}
			r.Actions = append(r.Actions, Action{
				Kind: ActOn, DeviceID: id, Pos: bp, Warmup: true,
				WarmupDuration: d.Preheat.Duration, Stage: "preheat-backup",
			})
			r.Actions = append(r.Actions, Action{
				Kind: ActOff, DeviceID: id, Pos: bp, Stage: "leave-backup",
			})
		}
		if r.End != nil {
			r.Actions = append(r.Actions, Action{
				Kind: ActOn, DeviceID: id, Pos: *r.End, Stage: "connect-target",
			})
		}
		routes = append(routes, r)
	}
	return routes
}

// OrderDep is a sequencing dependency: device First must fully finish its route
// before device Then may execute any action (a batch / hand-over gate).
type OrderDep struct {
	First string `json:"first"`
	Then  string `json:"then"`
	Kind  string `json:"kind,omitempty"` // optional label
}

// validateDeps checks dependency endpoints exist.
func validateDeps(sc *Scenario, idx *Index) error {
	for _, dp := range sc.OrderDependencies {
		if _, ok := idx.Devices[dp.First]; !ok {
			return fmt.Errorf("order dependency first device %q unknown", dp.First)
		}
		if _, ok := idx.Devices[dp.Then]; !ok {
			return fmt.Errorf("order dependency then device %q unknown", dp.Then)
		}
	}
	return nil
}
