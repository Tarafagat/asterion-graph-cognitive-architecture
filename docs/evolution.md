# AGCA Evolution

AGCA Evolution es el plano de control para cambios de una Intelligence. Está
separado de dos cosas que **no** debe mezclar:

- el **runtime de ejecución** (`runtime/`, `tool/`, `neuron/`), que ejecuta
  acciones;
- el **gate de políticas y seguridad** (`AGCA.policy`, roles, contratos), que
  autoriza o niega una acción.

Evolution no ejecuta modelos, tools, shell ni SQL. Recibe evidencia ya
producida, decide si una versión candidata es promovible y mueve un puntero de
versión. El runtime sigue consultando la política y el contrato en el momento
de actuar.

## Ciclo de vida

```
proposed -> experimenting -> evaluated -> approved -> promoted
                         \-> rejected
promoted -> rolled_back (activa una versión anterior)
```

Una propuesta no puede saltar de `proposed` a `promoted`. Cada transición deja
un `Event` append-only.

## Qué gestiona

| Responsabilidad | Tipo |
|---|---|
| Propuesta de cambio con hipótesis y riesgo | `Proposal` |
| Evidencia comparativa base vs candidato | `Experiment` |
| Métricas deterministas (éxito, score, p95, costo) | `Metrics` / `Evaluation` |
| Umbrales de mejora y guardrails de regresión | `Policy` |
| Aprobación humana explícita | `Approval` |
| Versiones inmutables y activación | `Version` / `VersionStore` |
| Promoción y reversión auditadas | `Promotion` / `Rollback` |
| Rastro completo | `Event` |

## Ejemplo

```go
engine := evolution.NewEngine(evolution.Policy{
    MinSamples:              20,
    MinSuccessDelta:         0.03,
    MinScoreDelta:           0.02,
    MaxLatencyRegressionPct: 15,
    MaxCostRegressionPct:    10,
    MaxRisk:                 evolution.RiskMedium,
    RequireHumanApproval:    true,
}, evolution.NewMemoryStore())

p, err := engine.Propose(evolution.Proposal{
    Intelligence: "CompanyBrain",
    Hypothesis:   "el nuevo router reduce errores de selección",
    Base:         evolution.Version{Name: "brain-v1", Artifact: base},
    Candidate:    evolution.Version{Name: "brain-v2", Artifact: candidate},
    Risk:         evolution.RiskLow,
})

_, err = engine.RecordExperiment(p.ID, baselineObs, candidateObs)
ev, err := engine.Evaluate(p.ID)
if !ev.Passed {
    // ev.Reasons explica exactamente qué umbral falló.
}

_, err = engine.Approve(p.ID, evolution.Approval{
    Approved: true, Actor: "israel", Rationale: "revisado con evidencia",
})
promotion, err := engine.Promote(p.ID, "israel", "rollout gradual")
```

Una reversión no borra la versión promovida; activa otra conocida y deja
registro:

```go
_, err = engine.Rollback("CompanyBrain", "brain-v1", "israel", "regresión en producción")
```

## Límites explícitos

- **No es AGI.** Es una base de investigación para cambios controlados; no
  implica mejora indefinida ni conciencia.
- **No hay auto-promoción.** Si `RequireHumanApproval` está activo, una
  evaluación aprobada todavía necesita `Approve`.
- **No hay evaluación inventada.** La muestra mínima y los guardrails son
  obligatorios; una propuesta sin evidencia queda rechazada.
- **No hay ejecución.** El paquete no importa el runtime; una versión
  promovida es un puntero, no una orden de ejecutar.
- **No hay olvido.** El historial de activaciones se conserva para
  rollback y auditoría.

## Integración pendiente (deliberada)

- Persistencia de propuestas/experimentos/versiones más allá de la sesión
  (`VersionStore` ya es una interfaz).
- Comandos `asterion graph evolution ...` en `asterion-core`.
- DSL `AGCA.evolution(...)` y validación en `asterion-language`.
- Recolección automática de observaciones desde `Experience`; hoy el
  experimento se registra explícitamente.
- Evaluación estadística más fuerte (intervalos de confianza, múltiples
  contextos) antes de considerar una promoción automática.
