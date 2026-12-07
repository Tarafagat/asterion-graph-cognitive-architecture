package evolution

import (
	"errors"
	"testing"
)

func obs(success bool, score, latency, cost float64) Observation {
	return Observation{Succeeded: success, Score: score, LatencyMS: latency, CostUSD: cost}
}

func version(name, digest string) Version {
	return Version{Name: name, Artifact: Artifact{Kind: "intelligence", ID: "brain", Digest: digest}}
}

func newProposal(t *testing.T, engine *Engine) Proposal {
	t.Helper()
	p, err := engine.Propose(Proposal{
		Intelligence: "brain",
		Hypothesis:   "el candidato mejora la selección sin degradar latencia",
		Base:         version("v1", "sha-base"),
		Candidate:    version("v2", "sha-candidate"),
		Risk:         RiskLow,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEvaluateApprovePromoteAndRollback(t *testing.T) {
	engine := NewEngine(Policy{
		MinSamples: 3, MinSuccessDelta: 0.1, MinScoreDelta: 0.05,
		MaxLatencyRegressionPct: 20, MaxCostRegressionPct: 20,
		MaxRisk: RiskMedium, RequireHumanApproval: true,
	}, NewMemoryStore())
	p := newProposal(t, engine)
	if _, err := engine.RecordExperiment(p.ID,
		[]Observation{obs(true, 0.6, 100, 0.01), obs(true, 0.6, 100, 0.01), obs(false, 0.3, 100, 0.01)},
		[]Observation{obs(true, 0.9, 110, 0.01), obs(true, 0.9, 110, 0.01), obs(true, 0.9, 110, 0.01)},
	); err != nil {
		t.Fatal(err)
	}
	ev, err := engine.Evaluate(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ev.Passed {
		t.Fatalf("se esperaba evaluación aprobada, motivos: %v", ev.Reasons)
	}
	if _, err := engine.Promote(p.ID, "ops", "sin aprobación"); !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("se esperaba ErrApprovalRequired, obtuve %v", err)
	}
	if _, err := engine.Approve(p.ID, Approval{Approved: true, Actor: "israel", Rationale: "revisado"}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.SetActive("brain", "v1", "system", "versión base activa"); err != nil {
		t.Fatal(err)
	}
	promotion, err := engine.Promote(p.ID, "israel", "promover v2")
	if err != nil {
		t.Fatal(err)
	}
	if promotion.ActiveVersion != "v2" || promotion.PreviousVersion != "v1" {
		t.Fatalf("promoción inesperada: %+v", promotion)
	}
	if active, err := engine.Active("brain"); err != nil || active != "v2" {
		t.Fatalf("activa=%q err=%v", active, err)
	}
	if _, err := engine.Rollback("brain", "v1", "israel", "revertir regresión"); err != nil {
		t.Fatal(err)
	}
	if active, err := engine.Active("brain"); err != nil || active != "v1" {
		t.Fatalf("rollback activa=%q err=%v", active, err)
	}
	history := engine.History("brain")
	if len(history) != 3 || history[1].Version != "v2" || history[2].Version != "v1" {
		t.Fatalf("historial inesperado: %+v", history)
	}
	events := engine.Events()
	if len(events) != 6 { // proposed, experimented, evaluated, approved, promoted, rolled_back
		t.Fatalf("eventos de auditoría inesperados: %+v", events)
	}
}

func TestRegressionRejectsPromotion(t *testing.T) {
	engine := NewEngine(Policy{
		MinSamples: 2, MinSuccessDelta: 0, MinScoreDelta: 0,
		MaxLatencyRegressionPct: 10, MaxCostRegressionPct: 50, MaxRisk: RiskHigh,
	}, NewMemoryStore())
	p := newProposal(t, engine)
	if _, err := engine.RecordExperiment(p.ID,
		[]Observation{obs(true, 0.8, 100, 0.01), obs(true, 0.8, 100, 0.01)},
		[]Observation{obs(true, 0.8, 200, 0.01), obs(true, 0.8, 200, 0.01)},
	); err != nil {
		t.Fatal(err)
	}
	ev, err := engine.Evaluate(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Passed {
		t.Fatal("la regresión de latencia no puede pasar")
	}
	if _, err := engine.Promote(p.ID, "ops", "intento"); !errors.Is(err, ErrPolicyRejected) {
		t.Fatalf("se esperaba ErrPolicyRejected, obtuve %v", err)
	}
}

func TestInsufficientEvidence(t *testing.T) {
	engine := NewEngine(Policy{MinSamples: 5}, NewMemoryStore())
	p := newProposal(t, engine)
	if _, err := engine.RecordExperiment(p.ID,
		[]Observation{obs(true, 0.8, 100, 0.01)},
		[]Observation{obs(true, 0.9, 100, 0.01)},
	); err != nil {
		t.Fatal(err)
	}
	ev, err := engine.Evaluate(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Passed || len(ev.Reasons) == 0 {
		t.Fatalf("muestra insuficiente debió rechazar: %+v", ev)
	}
}

func TestProposalValidationAndVersionConflict(t *testing.T) {
	engine := NewEngine(Policy{}, NewMemoryStore())
	if _, err := engine.Propose(Proposal{
		Intelligence: "brain", Hypothesis: "x",
		Base: version("v1", "same"), Candidate: version("v1", "same"),
	}); !errors.Is(err, ErrInvalidProposal) {
		t.Fatalf("se esperaba inválida, obtuve %v", err)
	}
	store := NewMemoryStore()
	if err := store.Save(version("v1", "a")); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(version("v1", "b")); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("se esperaba conflicto, obtuve %v", err)
	}
}
