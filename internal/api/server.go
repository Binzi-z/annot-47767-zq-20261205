// Package api exposes the power migration planner over an in-process HTTP API.
//
// The server is a plain net/http handler tree, so acceptance tests can drive it
// with httptest.NewRecorder + Handler().ServeHTTP (fully in-process requests,
// no socket) or with httptest.NewServer for loopback requests.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"sync"

	"example.invalid/annot-47767/internal/power"
)

// Server holds the HTTP handler tree and the in-memory confirmed-plan store.
type Server struct {
	mux *http.ServeMux

	mu    sync.Mutex
	plans map[string]*power.Plan
	seq   int
}

// NewServer constructs a server with all routes registered.
func NewServer() *Server {
	s := &Server{
		mux:   http.NewServeMux(),
		plans: map[string]*power.Plan{},
	}
	s.routes()
	return s
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)

	// Core workflow: ingest a full scenario, preview the optimal plan, confirm.
	s.mux.HandleFunc("POST /api/v1/plan/preview", s.handlePreview)
	s.mux.HandleFunc("POST /api/v1/plan/confirm", s.handleConfirm)
	s.mux.HandleFunc("GET /api/v1/plans/{id}", s.handleGetPlan)

	// Compact seed ingestion (task/migration-overlap.json tuple format).
	s.mux.HandleFunc("POST /api/v1/ingest/overlap", s.handleIngestOverlap)

	// Worked examples used by the acceptance suite.
	s.mux.HandleFunc("POST /api/v1/examples/small", s.handleExampleSmall)
	s.mux.HandleFunc("POST /api/v1/examples/large", s.handleExampleLarge)
	s.mux.HandleFunc("POST /api/v1/examples/large/impact", s.handleExampleLargeImpact)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok", "service": "annot-47767-power-migration",
	})
}

// planRequest is the optional wrapper form {"scenario": {...}}; the bare
// Scenario document is accepted as well.
type planRequest struct {
	Scenario *power.Scenario `json:"scenario"`
}

// decodeScenarioBytes supports both bare scenario and wrapped forms.
func decodeScenarioBytes(data []byte) (*power.Scenario, error) {
	var wrapped planRequest
	if err := json.Unmarshal(data, &wrapped); err == nil && wrapped.Scenario != nil {
		return wrapped.Scenario, nil
	}
	var sc power.Scenario
	if err := json.Unmarshal(data, &sc); err != nil {
		return nil, err
	}
	return &sc, nil
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	sc, err := readScenario(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid scenario: "+err.Error())
		return
	}
	plan, err := power.SolvePlan(sc)
	if err != nil {
		s.writeSolveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleConfirm(w http.ResponseWriter, r *http.Request) {
	sc, err := readScenario(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid scenario: "+err.Error())
		return
	}
	plan, err := power.SolvePlan(sc)
	if err != nil {
		s.writeSolveError(w, err)
		return
	}
	s.mu.Lock()
	s.seq++
	id := "plan-" + itoa(s.seq)
	plan.ID = id
	plan.Confirmed = true
	s.plans[id] = plan
	s.mu.Unlock()
	writeJSON(w, http.StatusCreated, plan)
}

func (s *Server) handleGetPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	plan, ok := s.plans[id]
	s.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "confirmed plan not found: "+id)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// smallExampleResponse is returned by the small enumeration endpoints.
type smallExampleResponse struct {
	Scenario *power.Scenario       `json:"scenario"`
	Plan     *power.Plan           `json:"plan"`
	Orders   []*power.Order        `json:"orders"`
	Conflict *power.ConflictReport `json:"conflict,omitempty"`
}

func (s *Server) handleExampleSmall(w http.ResponseWriter, r *http.Request) {
	sc, err := power.EmbeddedSmallScenario()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "embedded seed: "+err.Error())
		return
	}
	s.writeSmallEnumeration(w, sc)
}

func (s *Server) handleIngestOverlap(w http.ResponseWriter, r *http.Request) {
	data, err := readAll(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	seed, err := power.ParseOverlapSeed(data)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid overlap seed: "+err.Error())
		return
	}
	sc := power.SmallScenario(seed)
	s.writeSmallEnumeration(w, sc)
}

func (s *Server) writeSmallEnumeration(w http.ResponseWriter, sc *power.Scenario) {
	orders, conflict, err := power.EnumerateOrders(sc)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if conflict != nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "migration_conflict", "conflict": conflict,
		})
		return
	}
	plan := power.PlanFromEnumeration(sc, orders)
	writeJSON(w, http.StatusOK, smallExampleResponse{
		Scenario: sc, Plan: plan, Orders: orders,
	})
}

func (s *Server) handleExampleLarge(w http.ResponseWriter, r *http.Request) {
	sc := power.LargeScenario()
	plan, err := power.SolvePlan(sc)
	if err != nil {
		s.writeSolveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scenario": sc, "plan": plan})
}

func (s *Server) handleExampleLargeImpact(w http.ResponseWriter, r *http.Request) {
	bundle, err := power.BuildLargeImpact()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, bundle)
}

// writeSolveError maps domain conflicts to 409 and everything else to 400.
func (s *Server) writeSolveError(w http.ResponseWriter, err error) {
	var ce *power.ConflictError
	if errors.As(err, &ce) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    "migration_conflict",
			"message":  ce.Error(),
			"conflict": ce.Report,
		})
		return
	}
	writeError(w, http.StatusBadRequest, err.Error())
}

func readScenario(r *http.Request) (*power.Scenario, error) {
	data, err := readAll(r)
	if err != nil {
		return nil, err
	}
	return decodeScenarioBytes(data)
}

func readAll(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("empty request body")
	}
	return data, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		log.Printf("api: encode response: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
