// Package evolution implementa el subsistema AGCA Evolution: el plano de
// control que gestiona PROPUESTAS de cambio de una Intelligence, EXPERIMENTOS
// comparativos, EVALUACIÓN de evidencia, VERSIONADO, PROMOCIÓN y REVERSIÓN.
//
// Límites de diseño, deliberados:
//
//   - No ejecuta nada. No importa runtime, tool, neuron, red ni shell. Un
//     experimento recibe observaciones ya producidas por el sistema real.
//   - No reemplaza las políticas de seguridad. Una promoción solo mueve un
//     puntero de versión; el runtime y el gate de políticas siguen siendo la
//     única frontera de ejecución.
//   - No aprende solo. Exige evidencia comparable, muestra mínima y, si la
//     política lo pide, aprobación humana explícita.
//   - No borra el pasado. Cada versión y cada activación queda registrada para
//     poder revertir sin reconstruir historia.
//
// La separación es la garantía: si el mismo componente que propone, evalúa y
// promueve también pudiera ejecutar, no habría control real sobre la evolución.
package evolution

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

var (
	ErrNotFound           = errors.New("evolution: no encontrado")
	ErrInvalidState       = errors.New("evolution: transición de estado inválida")
	ErrPolicyRejected     = errors.New("evolution: la política rechazó la propuesta")
	ErrApprovalRequired   = errors.New("evolution: se requiere aprobación humana")
	ErrVersionConflict    = errors.New("evolution: la versión ya existe con otro contenido")
	ErrInvalidProposal    = errors.New("evolution: propuesta inválida")
	ErrExperimentRequired = errors.New("evolution: falta el experimento")
)

// Risk expresa el impacto máximo esperado de una propuesta.
type Risk string

const (
	RiskLow    Risk = "low"
	RiskMedium Risk = "medium"
	RiskHigh   Risk = "high"
)

func (r Risk) valid() bool {
	return r == RiskLow || r == RiskMedium || r == RiskHigh
}

func (r Risk) rank() int {
	switch r {
	case RiskLow:
		return 0
	case RiskMedium:
		return 1
	case RiskHigh:
		return 2
	default:
		return 3
	}
}

// Status es el ciclo de vida de una propuesta. Es explícito para que ninguna
// promoción pueda ocurrir por accidente.
type Status string

const (
	StatusProposed      Status = "proposed"
	StatusExperimenting Status = "experimenting"
	StatusEvaluated     Status = "evaluated"
	StatusRejected      Status = "rejected"
	StatusApproved      Status = "approved"
	StatusPromoted      Status = "promoted"
)

// Artifact es una versión inmutable y content-addressed de algo que AGCA
// puede promover: una Intelligence, un grafo, un conjunto de prompts o una
// política declarada. El contenido vive fuera de este paquete; acá solo se
// referencia por digest.
type Artifact struct {
	Kind     string            `json:"kind"`
	ID       string            `json:"id"`
	Digest   string            `json:"digest"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// Version es un Artefacto con nombre estable y su padre lógico. El nombre es
// el identificador que el runtime puede activar; el digest es la garantía de
// que el contenido no cambió.
type Version struct {
	Name      string    `json:"name"`
	Artifact  Artifact  `json:"artifact"`
	Parent    string    `json:"parent,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Proposal representa una hipótesis de mejora: una versión candidata frente
// a una versión base. No implica que el cambio sea bueno; la evaluación lo
// decide.
type Proposal struct {
	ID           string    `json:"id"`
	Intelligence string    `json:"intelligence"`
	Hypothesis   string    `json:"hypothesis"`
	Base         Version   `json:"base"`
	Candidate    Version   `json:"candidate"`
	Risk         Risk      `json:"risk"`
	Status       Status    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
}

// Observation es una corrida individual ya ejecutada por el sistema real.
// Succeeded y Score son obligatorios para comparar; LatencyMS y CostUSD son
// guardrails. No se infiere nada que no esté en la evidencia.
type Observation struct {
	Succeeded bool    `json:"succeeded"`
	Score     float64 `json:"score"`
	LatencyMS float64 `json:"latency_ms"`
	CostUSD   float64 `json:"cost_usd"`
}

// Experiment es la evidencia recolectada para una propuesta. Baseline y
// Candidate deben representar la misma tarea/contexto; la comparación no
// corrige sesgos de muestra.
type Experiment struct {
	ID         string        `json:"id"`
	ProposalID string        `json:"proposal_id"`
	Baseline   []Observation `json:"baseline"`
	Candidate  []Observation `json:"candidate"`
	StartedAt  time.Time     `json:"started_at"`
}

// Metrics resume un conjunto de observaciones.
type Metrics struct {
	Samples     int     `json:"samples"`
	SuccessRate float64 `json:"success_rate"`
	MeanScore   float64 `json:"mean_score"`
	LatencyP95  float64 `json:"latency_p95_ms"`
	MeanCostUSD float64 `json:"mean_cost_usd"`
}

// Delta es la diferencia candidata - base. LatencyPct y CostPct son
// regresiones porcentuales (positivas = peor).
type Delta struct {
	SuccessRate float64 `json:"success_rate"`
	MeanScore   float64 `json:"mean_score"`
	LatencyPct  float64 `json:"latency_pct"`
	CostPct     float64 `json:"cost_pct"`
}

// Evaluation es el veredicto determinista sobre un experimento. No es una
// opinión del modelo: son umbrales de política aplicados a métricas.
type Evaluation struct {
	ID           string    `json:"id"`
	ProposalID   string    `json:"proposal_id"`
	ExperimentID string    `json:"experiment_id"`
	Passed       bool      `json:"passed"`
	Baseline     Metrics   `json:"baseline"`
	Candidate    Metrics   `json:"candidate"`
	Delta        Delta     `json:"delta"`
	Reasons      []string  `json:"reasons,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// Policy fija las condiciones mínimas para promover. Cero significa "sin
// margen" en los deltas y "sin regresión" en los porcentajes; NewEngine
// aplica defaults conservadores cuando un campo queda en cero.
type Policy struct {
	MinSamples              int     `json:"min_samples"`
	MinSuccessDelta         float64 `json:"min_success_delta"`
	MinScoreDelta           float64 `json:"min_score_delta"`
	MaxLatencyRegressionPct float64 `json:"max_latency_regression_pct"`
	MaxCostRegressionPct    float64 `json:"max_cost_regression_pct"`
	MaxRisk                 Risk    `json:"max_risk"`
	RequireHumanApproval    bool    `json:"require_human_approval"`
}

// Approval es la aprobación humana explícita. No es un booleano anónimo:
// exige actor y justificación para la auditoría.
type Approval struct {
	Approved  bool      `json:"approved"`
	Actor     string    `json:"actor"`
	Rationale string    `json:"rationale"`
	At        time.Time `json:"at"`
}

// Promotion registra el cambio de versión activa y la versión anterior, que
// es exactamente lo que necesita una reversión.
type Promotion struct {
	ProposalID      string    `json:"proposal_id"`
	Intelligence    string    `json:"intelligence"`
	PreviousVersion string    `json:"previous_version,omitempty"`
	ActiveVersion   string    `json:"active_version"`
	At              time.Time `json:"at"`
}

// Event es el rastro append-only del plano de evolución.
type Event struct {
	Kind         string    `json:"kind"`
	ProposalID   string    `json:"proposal_id,omitempty"`
	Intelligence string    `json:"intelligence,omitempty"`
	Version      string    `json:"version,omitempty"`
	Actor        string    `json:"actor,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	At           time.Time `json:"at"`
}

// Activation es una entrada del historial de versiones activas.
type Activation struct {
	Version   string    `json:"version"`
	Previous  string    `json:"previous,omitempty"`
	Actor     string    `json:"actor"`
	Rationale string    `json:"rationale,omitempty"`
	At        time.Time `json:"at"`
}

// VersionStore es la frontera de persistencia. La implementación en memoria
// alcanza para tests y para una sesión; una implementación en archivo/DB puede
// reemplazarla sin tocar la lógica de evaluación.
type VersionStore interface {
	Save(Version) error
	Get(name string) (Version, error)
	SetActive(intelligence, version, actor, rationale string) (previous string, err error)
	Active(intelligence string) (string, error)
	History(intelligence string) []Activation
}

// MemoryStore es un VersionStore seguro para concurrencia.
type MemoryStore struct {
	mu       sync.RWMutex
	versions map[string]Version
	active   map[string]string
	history  map[string][]Activation
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		versions: make(map[string]Version),
		active:   make(map[string]string),
		history:  make(map[string][]Activation),
	}
}

func (m *MemoryStore) Save(v Version) error {
	if v.Name == "" {
		return fmt.Errorf("%w: versión sin nombre", ErrInvalidProposal)
	}
	if v.Artifact.Digest == "" {
		return fmt.Errorf("%w: versión %q sin digest", ErrInvalidProposal, v.Name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.versions[v.Name]; ok {
		if existing.Artifact.Digest != v.Artifact.Digest {
			return fmt.Errorf("%w: %q", ErrVersionConflict, v.Name)
		}
		return nil
	}
	m.versions[v.Name] = v
	return nil
}

func (m *MemoryStore) Get(name string) (Version, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.versions[name]
	if !ok {
		return Version{}, fmt.Errorf("%w: versión %q", ErrNotFound, name)
	}
	return v, nil
}

func (m *MemoryStore) SetActive(intelligence, version, actor, rationale string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.versions[version]; !ok {
		return "", fmt.Errorf("%w: versión %q", ErrNotFound, version)
	}
	previous := m.active[intelligence]
	m.active[intelligence] = version
	m.history[intelligence] = append(m.history[intelligence], Activation{
		Version: version, Previous: previous, Actor: actor, Rationale: rationale, At: time.Now().UTC(),
	})
	return previous, nil
}

func (m *MemoryStore) Active(intelligence string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.active[intelligence]
	if !ok {
		return "", fmt.Errorf("%w: inteligencia %q sin versión activa", ErrNotFound, intelligence)
	}
	return v, nil
}

func (m *MemoryStore) History(intelligence string) []Activation {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]Activation(nil), m.history[intelligence]...)
}

// Engine coordina el plano de evolución. No tiene acceso a ejecución: solo a
// propuestas, métricas, versiones y eventos.
type Engine struct {
	mu          sync.Mutex
	policy      Policy
	store       VersionStore
	proposals   map[string]Proposal
	experiments map[string]Experiment
	evaluations map[string]Evaluation
	events      []Event
	seq         uint64
}

// NewEngine crea el subsistema. store nil usa MemoryStore.
func NewEngine(policy Policy, store VersionStore) *Engine {
	if store == nil {
		store = NewMemoryStore()
	}
	if policy.MinSamples <= 0 {
		policy.MinSamples = 5
	}
	if policy.MaxLatencyRegressionPct == 0 {
		policy.MaxLatencyRegressionPct = 25
	}
	if policy.MaxCostRegressionPct == 0 {
		policy.MaxCostRegressionPct = 25
	}
	if policy.MaxRisk == "" {
		policy.MaxRisk = RiskMedium
	}
	return &Engine{
		policy:      policy,
		store:       store,
		proposals:   make(map[string]Proposal),
		experiments: make(map[string]Experiment),
		evaluations: make(map[string]Evaluation),
	}
}

// Propose registra una hipótesis. El candidato debe ser diferente de la base
// por digest; no se aceptan nombres iguales con contenidos distintos.
func (e *Engine) Propose(p Proposal) (Proposal, error) {
	if p.Intelligence == "" {
		return Proposal{}, fmt.Errorf("%w: falta intelligence", ErrInvalidProposal)
	}
	if p.Hypothesis == "" {
		return Proposal{}, fmt.Errorf("%w: falta hypothesis", ErrInvalidProposal)
	}
	if p.Base.Name == "" || p.Candidate.Name == "" {
		return Proposal{}, fmt.Errorf("%w: base y candidato deben tener nombre", ErrInvalidProposal)
	}
	if p.Base.Artifact.Digest == "" || p.Candidate.Artifact.Digest == "" {
		return Proposal{}, fmt.Errorf("%w: base y candidato deben tener digest", ErrInvalidProposal)
	}
	if p.Base.Artifact.Digest == p.Candidate.Artifact.Digest {
		return Proposal{}, fmt.Errorf("%w: el candidato no cambia el contenido", ErrInvalidProposal)
	}
	if p.Risk == "" {
		p.Risk = RiskLow
	}
	if !p.Risk.valid() {
		return Proposal{}, fmt.Errorf("%w: riesgo %q", ErrInvalidProposal, p.Risk)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now().UTC()
	p.ID = e.nextIDLocked("prop")
	p.Status = StatusProposed
	p.CreatedAt = now
	if err := e.store.Save(p.Base); err != nil {
		return Proposal{}, err
	}
	if err := e.store.Save(p.Candidate); err != nil {
		return Proposal{}, err
	}
	e.proposals[p.ID] = p
	e.appendEventLocked(Event{Kind: "proposed", ProposalID: p.ID, Intelligence: p.Intelligence, Version: p.Candidate.Name, Detail: p.Hypothesis, At: now})
	return p, nil
}

// RecordExperiment asocia observaciones ya obtenidas. El experimento no
// ejecuta; la muestra se valida recién en Evaluate.
func (e *Engine) RecordExperiment(proposalID string, baseline, candidate []Observation) (Experiment, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.proposals[proposalID]
	if !ok {
		return Experiment{}, fmt.Errorf("%w: propuesta %q", ErrNotFound, proposalID)
	}
	if p.Status != StatusProposed && p.Status != StatusExperimenting {
		return Experiment{}, fmt.Errorf("%w: %s no admite experimentos", ErrInvalidState, p.Status)
	}
	if len(baseline) == 0 || len(candidate) == 0 {
		return Experiment{}, fmt.Errorf("%w: baseline y candidato necesitan observaciones", ErrExperimentRequired)
	}
	for _, existing := range e.experiments {
		if existing.ProposalID == proposalID {
			return Experiment{}, fmt.Errorf("%w: la propuesta ya tiene un experimento", ErrInvalidState)
		}
	}
	exp := Experiment{
		ID:         e.nextIDLocked("exp"),
		ProposalID: proposalID,
		Baseline:   append([]Observation(nil), baseline...),
		Candidate:  append([]Observation(nil), candidate...),
		StartedAt:  time.Now().UTC(),
	}
	p.Status = StatusExperimenting
	e.proposals[proposalID] = p
	e.experiments[exp.ID] = exp
	e.appendEventLocked(Event{Kind: "experimented", ProposalID: proposalID, Intelligence: p.Intelligence, At: exp.StartedAt})
	return exp, nil
}

// Evaluate aplica la política y devuelve un veredicto reproducible. Si falla
// alguna condición, la propuesta queda rejected y no puede promoverse.
func (e *Engine) Evaluate(proposalID string) (Evaluation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.proposals[proposalID]
	if !ok {
		return Evaluation{}, fmt.Errorf("%w: propuesta %q", ErrNotFound, proposalID)
	}
	if p.Status != StatusExperimenting {
		return Evaluation{}, fmt.Errorf("%w: %s no está lista para evaluar", ErrInvalidState, p.Status)
	}
	var exp Experiment
	found := false
	for _, candidate := range e.experiments {
		if candidate.ProposalID == proposalID {
			exp = candidate
			found = true
			break
		}
	}
	if !found {
		return Evaluation{}, ErrExperimentRequired
	}
	baseline := summarize(exp.Baseline)
	candidate := summarize(exp.Candidate)
	delta := compare(baseline, candidate)
	reasons := []string{}
	if len(exp.Baseline) < e.policy.MinSamples {
		reasons = append(reasons, fmt.Sprintf("muestra base insuficiente: %d < %d", len(exp.Baseline), e.policy.MinSamples))
	}
	if len(exp.Candidate) < e.policy.MinSamples {
		reasons = append(reasons, fmt.Sprintf("muestra candidata insuficiente: %d < %d", len(exp.Candidate), e.policy.MinSamples))
	}
	if delta.SuccessRate < e.policy.MinSuccessDelta {
		reasons = append(reasons, fmt.Sprintf("mejora de éxito insuficiente: %.4f < %.4f", delta.SuccessRate, e.policy.MinSuccessDelta))
	}
	if delta.MeanScore < e.policy.MinScoreDelta {
		reasons = append(reasons, fmt.Sprintf("mejora de score insuficiente: %.4f < %.4f", delta.MeanScore, e.policy.MinScoreDelta))
	}
	if delta.LatencyPct > e.policy.MaxLatencyRegressionPct {
		reasons = append(reasons, fmt.Sprintf("regresión de latencia: %.2f%% > %.2f%%", delta.LatencyPct, e.policy.MaxLatencyRegressionPct))
	}
	if delta.CostPct > e.policy.MaxCostRegressionPct {
		reasons = append(reasons, fmt.Sprintf("regresión de costo: %.2f%% > %.2f%%", delta.CostPct, e.policy.MaxCostRegressionPct))
	}
	if p.Risk.rank() > e.policy.MaxRisk.rank() {
		reasons = append(reasons, fmt.Sprintf("riesgo %s supera el máximo %s", p.Risk, e.policy.MaxRisk))
	}
	now := time.Now().UTC()
	ev := Evaluation{
		ID:           e.nextIDLocked("eval"),
		ProposalID:   proposalID,
		ExperimentID: exp.ID,
		Passed:       len(reasons) == 0,
		Baseline:     baseline,
		Candidate:    candidate,
		Delta:        delta,
		Reasons:      reasons,
		CreatedAt:    now,
	}
	e.evaluations[ev.ID] = ev
	if ev.Passed {
		p.Status = StatusEvaluated
		e.appendEventLocked(Event{Kind: "evaluated", ProposalID: proposalID, Intelligence: p.Intelligence, Detail: "passed", At: now})
	} else {
		p.Status = StatusRejected
		e.appendEventLocked(Event{Kind: "rejected", ProposalID: proposalID, Intelligence: p.Intelligence, Detail: stringsJoin(reasons, "; "), At: now})
	}
	e.proposals[proposalID] = p
	return ev, nil
}

// Approve registra la aprobación humana. Solo se permite sobre una evaluación
// que pasó; la política decide si es obligatoria para promover.
func (e *Engine) Approve(proposalID string, approval Approval) (Proposal, error) {
	if !approval.Approved {
		return Proposal{}, fmt.Errorf("%w: aprobación no concedida", ErrPolicyRejected)
	}
	if approval.Actor == "" {
		return Proposal{}, fmt.Errorf("%w: aprobación sin actor", ErrInvalidProposal)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.proposals[proposalID]
	if !ok {
		return Proposal{}, fmt.Errorf("%w: propuesta %q", ErrNotFound, proposalID)
	}
	if p.Status != StatusEvaluated {
		return Proposal{}, fmt.Errorf("%w: %s no está evaluada como aprobable", ErrInvalidState, p.Status)
	}
	p.Status = StatusApproved
	e.proposals[proposalID] = p
	at := approval.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	e.appendEventLocked(Event{Kind: "approved", ProposalID: proposalID, Intelligence: p.Intelligence, Actor: approval.Actor, Detail: approval.Rationale, At: at})
	return p, nil
}

// Promote activa la versión candidata solo si la política y la evaluación lo
// permiten. La versión anterior queda en el historial para Rollback.
func (e *Engine) Promote(proposalID, actor, rationale string) (Promotion, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.proposals[proposalID]
	if !ok {
		return Promotion{}, fmt.Errorf("%w: propuesta %q", ErrNotFound, proposalID)
	}
	if p.Status == StatusRejected {
		return Promotion{}, fmt.Errorf("%w: la propuesta fue rechazada", ErrPolicyRejected)
	}
	if e.policy.RequireHumanApproval && p.Status != StatusApproved {
		return Promotion{}, ErrApprovalRequired
	}
	if p.Status != StatusEvaluated && p.Status != StatusApproved {
		return Promotion{}, fmt.Errorf("%w: %s no está lista para promover", ErrInvalidState, p.Status)
	}
	if actor == "" {
		return Promotion{}, fmt.Errorf("%w: promoción sin actor", ErrInvalidProposal)
	}
	previous, err := e.store.SetActive(p.Intelligence, p.Candidate.Name, actor, rationale)
	if err != nil {
		return Promotion{}, err
	}
	now := time.Now().UTC()
	p.Status = StatusPromoted
	e.proposals[proposalID] = p
	promotion := Promotion{
		ProposalID:      proposalID,
		Intelligence:    p.Intelligence,
		PreviousVersion: previous,
		ActiveVersion:   p.Candidate.Name,
		At:              now,
	}
	e.appendEventLocked(Event{Kind: "promoted", ProposalID: proposalID, Intelligence: p.Intelligence, Version: p.Candidate.Name, Actor: actor, Detail: rationale, At: now})
	return promotion, nil
}

// Rollback vuelve a una versión conocida. Es una operación auditada, no un
// borrado: la historia de activaciones se conserva.
func (e *Engine) Rollback(intelligence, targetVersion, actor, rationale string) (Promotion, error) {
	if intelligence == "" || targetVersion == "" || actor == "" {
		return Promotion{}, fmt.Errorf("%w: rollback incompleto", ErrInvalidProposal)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	previous, err := e.store.SetActive(intelligence, targetVersion, actor, rationale)
	if err != nil {
		return Promotion{}, err
	}
	now := time.Now().UTC()
	promotion := Promotion{
		Intelligence: intelligence, PreviousVersion: previous,
		ActiveVersion: targetVersion, At: now,
	}
	e.appendEventLocked(Event{Kind: "rolled_back", Intelligence: intelligence, Version: targetVersion, Actor: actor, Detail: rationale, At: now})
	return promotion, nil
}

func (e *Engine) Proposal(id string) (Proposal, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.proposals[id]
	if !ok {
		return Proposal{}, fmt.Errorf("%w: propuesta %q", ErrNotFound, id)
	}
	return p, nil
}

func (e *Engine) Evaluation(id string) (Evaluation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ev, ok := e.evaluations[id]
	if !ok {
		return Evaluation{}, fmt.Errorf("%w: evaluación %q", ErrNotFound, id)
	}
	return ev, nil
}

func (e *Engine) Events() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Event(nil), e.events...)
}

func (e *Engine) Active(intelligence string) (string, error) {
	return e.store.Active(intelligence)
}

func (e *Engine) History(intelligence string) []Activation {
	return e.store.History(intelligence)
}

func (e *Engine) nextIDLocked(prefix string) string {
	e.seq++
	return fmt.Sprintf("%s-%06d", prefix, e.seq)
}

func (e *Engine) appendEventLocked(ev Event) {
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	e.events = append(e.events, ev)
}

func summarize(rows []Observation) Metrics {
	m := Metrics{Samples: len(rows)}
	if len(rows) == 0 {
		return m
	}
	latencies := make([]float64, 0, len(rows))
	for _, row := range rows {
		if row.Succeeded {
			m.SuccessRate++
		}
		m.MeanScore += row.Score
		m.MeanCostUSD += row.CostUSD
		latencies = append(latencies, row.LatencyMS)
	}
	m.SuccessRate /= float64(len(rows))
	m.MeanScore /= float64(len(rows))
	m.MeanCostUSD /= float64(len(rows))
	sort.Float64s(latencies)
	// P95 inclusivo: el índice no puede salir del slice.
	idx := int(math.Ceil(0.95*float64(len(latencies)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(latencies) {
		idx = len(latencies) - 1
	}
	m.LatencyP95 = latencies[idx]
	return m
}

func compare(base, candidate Metrics) Delta {
	return Delta{
		SuccessRate: candidate.SuccessRate - base.SuccessRate,
		MeanScore:   candidate.MeanScore - base.MeanScore,
		LatencyPct:  percentChange(base.LatencyP95, candidate.LatencyP95),
		CostPct:     percentChange(base.MeanCostUSD, candidate.MeanCostUSD),
	}
}

func percentChange(before, after float64) float64 {
	if before == 0 {
		if after == 0 {
			return 0
		}
		return 100
	}
	return (after - before) / before * 100
}

func stringsJoin(values []string, sep string) string {
	out := ""
	for i, v := range values {
		if i > 0 {
			out += sep
		}
		out += v
	}
	return out
}
