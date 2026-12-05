package power

import (
	"fmt"
	"sort"
	"strings"
)

// StepKey is a stable identity for a step independent of its emitted index.
func StepKey(s Step) string {
	switch s.Op {
	case "warmup":
		return fmt.Sprintf("%s:warmup:%s/%s:d%d", s.DeviceID, s.ToCircuit, s.ToPhase, s.WarmupDuration)
	case "disconnect":
		return fmt.Sprintf("%s:off:%s/%s", s.DeviceID, s.FromCircuit, s.FromPhase)
	default: // connect
		return fmt.Sprintf("%s:on:%s/%s", s.DeviceID, s.ToCircuit, s.ToPhase)
	}
}

// StepFieldDiff records changed scalar/vector fields for the same step key.
type StepFieldDiff struct {
	Key      string      `json:"key"`
	DeviceID string      `json:"device_id"`
	Field    string      `json:"field"`
	Before   interface{} `json:"before"`
	After    interface{} `json:"after"`
}

// CircuitImpact summarises how one circuit's load trajectory changed.
type CircuitImpact struct {
	CircuitID             string   `json:"circuit_id"`
	TrajectoryChanged     bool     `json:"trajectory_changed"`
	FinalEqual            bool     `json:"final_equal"`
	PeakSpreadBefore      int      `json:"peak_spread_before"`
	PeakSpreadAfter       int      `json:"peak_spread_after"`
	PeakPhaseBefore       Vector   `json:"peak_vector_before"`
	PeakPhaseAfter        Vector   `json:"peak_vector_after"`
	DistinctVectorsBefore []Vector `json:"distinct_vectors_before,omitempty"`
	DistinctVectorsAfter  []Vector `json:"distinct_vectors_after,omitempty"`
}

// MetricDelta is after-minus-before for the objective components.
type MetricDelta struct {
	ContinuousStopped int `json:"continuous_stopped"`
	Reconnects        int `json:"reconnects"`
	WorstSpread       int `json:"worst_spread"`
	TotalSteps        int `json:"total_steps"`
}

// ImpactReport is the checked blast radius of a one-device preheat mutation
// against the full migration plans.
type ImpactReport struct {
	MutatedDeviceID   string                   `json:"mutated_device_id"`
	MutationBefore    *Preheat                 `json:"mutation_before"`
	MutationAfter     *Preheat                 `json:"mutation_after"`
	MetricsBefore     Metrics                  `json:"metrics_before"`
	MetricsAfter      Metrics                  `json:"metrics_after"`
	MetricDelta       MetricDelta              `json:"metric_delta"`
	SignatureBefore   []string                 `json:"signature_before"`
	SignatureAfter    []string                 `json:"signature_after"`
	OrderingChanged   bool                     `json:"ordering_changed"`
	AddedStepKeys     []string                 `json:"added_step_keys"`
	RemovedStepKeys   []string                 `json:"removed_step_keys"`
	ModifiedFields    []StepFieldDiff          `json:"modified_fields"`
	AffectedDevices   []string                 `json:"affected_devices"`
	AffectedCircuits  []string                 `json:"affected_circuits"`
	AffectedSessions  []string                 `json:"affected_sessions"`
	FinalVectorsEqual bool                     `json:"final_vectors_equal"`
	CircuitImpact     map[string]CircuitImpact `json:"circuit_impact"`
	Summary           string                   `json:"summary"`
}

// AnalyzeImpact compares a baseline plan with the plan after mutating one
// device's preheat requirement.
func AnalyzeImpact(beforeSc, afterSc *Scenario, before, after *Plan) *ImpactReport {
	rep := &ImpactReport{
		MetricsBefore: before.Metrics,
		MetricsAfter:  after.Metrics,
		CircuitImpact: map[string]CircuitImpact{},
	}
	rep.MetricDelta = MetricDelta{
		ContinuousStopped: after.Metrics.ContinuousStopped - before.Metrics.ContinuousStopped,
		Reconnects:        after.Metrics.Reconnects - before.Metrics.Reconnects,
		WorstSpread:       after.Metrics.WorstSpread - before.Metrics.WorstSpread,
		TotalSteps:        after.Metrics.TotalSteps - before.Metrics.TotalSteps,
	}

	// Identify the mutated device by comparing preheat specs.
	rep.MutatedDeviceID, rep.MutationBefore, rep.MutationAfter = findPreheatMutation(beforeSc, afterSc)

	bMap := map[string]Step{}
	aMap := map[string]Step{}
	for _, s := range before.Steps {
		bMap[StepKey(s)] = s
		rep.SignatureBefore = append(rep.SignatureBefore, StepKey(s))
	}
	for _, s := range after.Steps {
		aMap[StepKey(s)] = s
		rep.SignatureAfter = append(rep.SignatureAfter, StepKey(s))
	}
	rep.OrderingChanged = !equalStringSlices(rep.SignatureBefore, rep.SignatureAfter)

	affectedDev := map[string]bool{}
	affectedCirc := map[string]bool{}
	addDev := func(id string) {
		if id != "" {
			affectedDev[id] = true
		}
	}
	addCirc := func(id string) {
		if id != "" {
			affectedCirc[id] = true
		}
	}

	for k, bs := range bMap {
		as, ok := aMap[k]
		if !ok {
			rep.RemovedStepKeys = append(rep.RemovedStepKeys, k)
			addDev(bs.DeviceID)
			addCirc(bs.FromCircuit)
			addCirc(bs.ToCircuit)
			continue
		}
		// Same key: compare meaningful fields (ignore emitted Index).
		if bs.WarmupDuration != as.WarmupDuration {
			rep.ModifiedFields = append(rep.ModifiedFields, StepFieldDiff{
				Key: k, DeviceID: bs.DeviceID, Field: "warmup_duration",
				Before: bs.WarmupDuration, After: as.WarmupDuration,
			})
			addDev(bs.DeviceID)
		}
		if !vectorsEqualMap(bs.CircuitVectors, as.CircuitVectors) {
			rep.ModifiedFields = append(rep.ModifiedFields, StepFieldDiff{
				Key: k, DeviceID: bs.DeviceID, Field: "circuit_vectors",
				Before: bs.CircuitVectors, After: as.CircuitVectors,
			})
			addDev(bs.DeviceID)
			for c := range bs.CircuitVectors {
				if bs.CircuitVectors[c] != as.CircuitVectors[c] {
					addCirc(c)
				}
			}
		}
	}
	for k, as := range aMap {
		if _, ok := bMap[k]; !ok {
			rep.AddedStepKeys = append(rep.AddedStepKeys, k)
			addDev(as.DeviceID)
			addCirc(as.FromCircuit)
			addCirc(as.ToCircuit)
		}
	}
	sort.Strings(rep.AddedStepKeys)
	sort.Strings(rep.RemovedStepKeys)
	sort.Slice(rep.ModifiedFields, func(i, j int) bool {
		if rep.ModifiedFields[i].Key != rep.ModifiedFields[j].Key {
			return rep.ModifiedFields[i].Key < rep.ModifiedFields[j].Key
		}
		return rep.ModifiedFields[i].Field < rep.ModifiedFields[j].Field
	})

	// Final vectors equality (endpoints unchanged by a preheat-only mutation).
	rep.FinalVectorsEqual = vectorsEqualMap(before.FinalCircuitVectors, after.FinalCircuitVectors) &&
		vectorsEqualMap(before.FinalSessionVectors, after.FinalSessionVectors)

	// Per-circuit trajectory comparison over the full step histories.
	circuitIDs := map[string]bool{}
	for _, c := range beforeSc.Circuits {
		circuitIDs[c.ID] = true
	}
	for id := range circuitIDs {
		ci := CircuitImpact{CircuitID: id, FinalEqual: before.FinalCircuitVectors[id] == after.FinalCircuitVectors[id]}
		tb := circuitTrajectory(before.Steps, id)
		ta := circuitTrajectory(after.Steps, id)
		ci.TrajectoryChanged = !equalVectorSlice(tb, ta)
		ci.PeakSpreadBefore, ci.PeakPhaseBefore = peakSpread(tb)
		ci.PeakSpreadAfter, ci.PeakPhaseAfter = peakSpread(ta)
		ci.DistinctVectorsBefore = distinctVectors(tb)
		ci.DistinctVectorsAfter = distinctVectors(ta)
		rep.CircuitImpact[id] = ci
		if ci.TrajectoryChanged {
			addCirc(id)
		}
	}

	rep.AffectedDevices = sortedKeys(affectedDev)
	rep.AffectedCircuits = sortedKeys(affectedCirc)
	sess := map[string]bool{}
	devIndex := map[string]Device{}
	for _, d := range beforeSc.Devices {
		devIndex[d.ID] = d
	}
	for _, id := range rep.AffectedDevices {
		if d, ok := devIndex[id]; ok {
			k := d.SessionID
			if k == "" {
				k = d.Batch
			}
			if k != "" {
				sess[k] = true
			}
		}
	}
	rep.AffectedSessions = sortedKeys(sess)

	rep.Summary = fmt.Sprintf(
		"preheat mutation on %s (%s -> %s): %d added / %d removed / %d modified step keys; "+
			"affected devices %v; affected circuits %v; sessions %v; final wiring unchanged=%v; worst spread %d->%d",
		rep.MutatedDeviceID, preheatString(rep.MutationBefore), preheatString(rep.MutationAfter),
		len(rep.AddedStepKeys), len(rep.RemovedStepKeys), len(rep.ModifiedFields),
		rep.AffectedDevices, rep.AffectedCircuits, rep.AffectedSessions,
		rep.FinalVectorsEqual, before.Metrics.WorstSpread, after.Metrics.WorstSpread)
	return rep
}

func findPreheatMutation(beforeSc, afterSc *Scenario) (string, *Preheat, *Preheat) {
	b := map[string]*Preheat{}
	for i := range beforeSc.Devices {
		d := beforeSc.Devices[i]
		b[d.ID] = d.Preheat
	}
	for i := range afterSc.Devices {
		d := afterSc.Devices[i]
		bp := b[d.ID]
		ap := d.Preheat
		if !preheatEqual(bp, ap) {
			var bcopy, acopy Preheat
			if bp != nil {
				bcopy = *bp
			}
			if ap != nil {
				acopy = *ap
			}
			return d.ID, &bcopy, &acopy
		}
	}
	return "", nil, nil
}

func preheatEqual(a, b *Preheat) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Circuit == b.Circuit && a.Duration == b.Duration
}

func preheatString(p *Preheat) string {
	if p == nil {
		return "<none>"
	}
	return fmt.Sprintf("%s@%d", p.Circuit, p.Duration)
}

// circuitTrajectory returns the per-step load vector of one circuit across the
// emitted plan (each step carries a full circuit-vector snapshot).
func circuitTrajectory(steps []Step, circuitID string) []Vector {
	var out []Vector
	for _, s := range steps {
		if v, ok := s.CircuitVectors[circuitID]; ok {
			out = append(out, v)
		}
	}
	return out
}

func peakSpread(vs []Vector) (int, Vector) {
	best := 0
	var bv Vector
	for _, v := range vs {
		if sp := v.Spread(); sp > best {
			best = sp
			bv = v
		}
	}
	return best, bv
}

func distinctVectors(vs []Vector) []Vector {
	seen := map[Vector]bool{}
	var out []Vector
	for _, v := range vs {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func vectorsEqualMap(a, b map[string]Vector) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func equalStringSlices(a, b []string) bool {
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

func equalVectorSlice(a, b []Vector) bool {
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

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// FormatSignature renders a signature with readable separators (for logs).
func FormatSignature(sig string) string {
	return strings.ReplaceAll(sig, "\x1f", " | ")
}
