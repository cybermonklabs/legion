import Cores.Workflow.Fact

/-!
# The runs the core reads: the contracts M3's report path rests on (INFRA-6532)

M3 (`Progress.NextMove.report`) counts an owed report only where the core's report step takes some completion that its
run can send (`Progress.ReportOpen`, LEGION 2026-12-20 11:08:59Z). That completion carries the run's own claim and entry
(`Progress.RunSends`), so the core takes it only where the run is the one the core reads at the task's step: its worker
(rule 7), its entry (rule 8), and the phase its claim's run gives (rule 9). The copy's invariant did not say so. LEGION
took the six contracts below on 2026-12-20 (12:01:17Z: the two write premises and the bound M3; 12:05:09Z: the report
premise, `RunRolesAtSteps`, `EntriesApart` and `GenerationAbove`), each backed by the Go cited at it, with an
assumption-ledger row and a Go test that fails where it is broken:

- `StartRunApart` (`Fact.lean`, a premise of `EngineWrite.startRun`, `CloseAct.startRun` and `AvailAct.startRun`): the
  start opens no second run of its task, place and role in the generation.
- `OweRunOpen` (`Progress.EventOK`'s delivered and report clauses): the owe a delivery or a report reads has its own
  entry's run open.
- `RunRolesAtSteps`, `EntriesApart`, `GenerationAbove`, `OpenRunCurrent` (`Progress.Contract`): the loader's, kept by
  every core event.
-/

namespace Workflow
namespace Progress

/-- An open run of the owe `w`'s own entry at its task and place, in the issue's generation. Go starts the run of an
owed task in the transaction that applies its owe (`corerun/workflowcore/carry.go:166-202`, `record.StartRun`), before
its delivery (`daemon/outbox.go:5026-5038`, a later transaction) and before its worker can report. -/
def OweRunOpen (s : State) (w : Owed) : Prop :=
  ∃ o ∈ s.openRuns, o.task = w.task ∧ o.place = w.place ∧ o.generation = s.generation ∧ o.entry = w.entry

instance (s : State) (w : Owed) : Decidable (OweRunOpen s w) := by unfold OweRunOpen; infer_instance

/-- I1. An open run of the issue's generation is of the role of its task's step at its place, and only a step that
accepts is the architect's. Go opens a run only at the step its task stands at, of that step's role (`insertRun`'s
callers take the step from `standingStep`, `workflow/steps.go:112-117`; the run's role is `step_run_role`,
`record/step_starts.go:618`), and a step's phase is its role's (`plan.RunsAs`, `plan/plan.go:554-561`). -/
def RunRolesAtSteps (s : State) : Prop :=
  ∀ o ∈ s.openRuns, o.generation = s.generation → ∀ t ∈ s.tasks, t.id = o.task → (stepAt t o.place).2 = true →
    o.role = (stepAt t o.place).1.role ∧ (o.role = Architect → (stepAt t o.place).1.phase = Accepting)

instance (s : State) : Decidable (RunRolesAtSteps s) := by unfold RunRolesAtSteps; infer_instance

/-- I2. Two runs of one role with one positive entry are one run. Go raises a role's entry one above every entry the
record holds for it (`workflow/effects_handoffs.go:275-280`, `record.RoleEntryRun`), so no two runs of a role share a
positive entry. -/
def EntriesApart (s : State) : Prop :=
  ∀ u ∈ s.runs, ∀ v ∈ s.runs, u.role = v.role → u.entry = v.entry → 0 < u.entry → u = v

instance (s : State) : Decidable (EntriesApart s) := by unfold EntriesApart; infer_instance

/-- I3. The issue's generation is above 0. Go reads a claim's serving generation 0 as serving no run
(`supervise/machine.go:3837-3840`, `ServingAt`), and a completion that serves no run takes the no-run path
(`api/handoff.go:786-795`). -/
def GenerationAbove (s : State) : Prop := 0 < s.generation

instance (s : State) : Decidable (GenerationAbove s) := by unfold GenerationAbove; infer_instance

/-- An open run of the issue's generation at the place its task stands idle at, where no start of that task and place
is owed and the step does not accept, is of a positive entry and is the run the core reads there (`entryRun`): of its
entry and its claim. Go holds one open run per place (the unique index `step_starts_open_run`,
`store/migrations/20261207052831_step_runs.up.sql:578`; `insertRun`, `record/step_starts.go:581-630`, refuses a second),
and the loader reads the open runs and the latest run of each place from the same rows
(`corerun/workflowcore/load.go:489-533`, `settle_inputs.go:29-47`), so the open run of a place is its latest. -/
def OpenRunCurrent (s : State) : Prop :=
  ∀ o ∈ s.openRuns, o.generation = s.generation → ∀ t ∈ s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
    ¬ StartOwed s t → phaseAt t ≠ Accepting →
      0 < o.entry ∧ ∃ u, entryRun s.runs o.task o.place o.role = (u, true) ∧ u.entry = o.entry ∧ u.claim = o.claim

end Progress
end Workflow
