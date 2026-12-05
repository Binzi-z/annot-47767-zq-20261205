package power

// Violation describes one failed safety check at a migration stage.
type Violation struct {
	Kind      string `json:"kind"` // "capacity" | "spread"
	CircuitID string `json:"circuit_id"`
	Phase     string `json:"phase,omitempty"` // for capacity
	Load      int    `json:"load"`
	Limit     int    `json:"limit"`
	Excess    int    `json:"excess"`
	Vector    Vector `json:"vector"`
}

// circuitLimit returns the spread limit in effect for a circuit.
func (s *Scenario) spreadLimit(c Circuit) int {
	if c.SpreadMax > 0 {
		return c.SpreadMax
	}
	return s.Limits.PhaseSpreadMax
}

// CheckVectors evaluates every circuit vector against per-phase capacity and
// the phase-spread limit. It returns all violations (empty => safe).
func (s *Scenario) CheckVectors(vectors map[string]Vector) []Violation {
	var out []Violation
	for _, c := range s.Circuits {
		v := vectors[c.ID]
		capv := c.Cap
		for p := 0; p < 3; p++ {
			if v[p] > capv[p] {
				out = append(out, Violation{
					Kind: "capacity", CircuitID: c.ID, Phase: PhaseNames[p],
					Load: v[p], Limit: capv[p], Excess: v[p] - capv[p], Vector: v,
				})
			}
		}
		if lim := s.spreadLimit(c); lim > 0 {
			if sp := v.Spread(); sp > lim {
				out = append(out, Violation{
					Kind: "spread", CircuitID: c.ID,
					Load: sp, Limit: lim, Excess: sp - lim, Vector: v,
				})
			}
		}
	}
	return out
}

// VectorFromConns builds the per-circuit load vector for a set of energised
// connections, using the scenario device ratings.
func (s *Scenario) VectorFromConns(idx *Index, conns map[string]Conn) map[string]Vector {
	vecs := map[string]Vector{}
	for _, c := range s.Circuits {
		vecs[c.ID] = Vector{}
	}
	for deviceID, cn := range conns {
		d, ok := idx.Devices[deviceID]
		if !ok {
			continue
		}
		v := d.ContributionAt(cn.Phase)
		vecs[cn.CircuitID] = vecs[cn.CircuitID].Add(v)
	}
	return vecs
}

// SessionVectors aggregates a session/batch phase vector. Devices are attributed
// to a session via Device.SessionID (falling back to Device.Batch).
func (s *Scenario) SessionVectors(idx *Index, conns map[string]Conn) map[string]Vector {
	out := map[string]Vector{}
	for _, sess := range s.Sessions {
		out[sess.ID] = Vector{}
	}
	for deviceID, cn := range conns {
		d, ok := idx.Devices[deviceID]
		if !ok {
			continue
		}
		key := d.SessionID
		if key == "" {
			key = d.Batch
		}
		if key == "" {
			key = "_unassigned"
		}
		out[key] = out[key].Add(d.ContributionAt(cn.Phase))
	}
	return out
}
