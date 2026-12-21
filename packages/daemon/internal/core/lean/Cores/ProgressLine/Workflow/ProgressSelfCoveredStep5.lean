import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep4

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the report's contracts, its kept rows and its taken prefix (INFRA-6532)

The report event's contracts the walk reads, each kept by the Go at daemon-cutover 1f57adef (`ReportOK`); the rows a
report keeps (`attestationOf`): at its task's own place, of an attester waiting for nothing (`kept_rowOK`), and, where
the task implements and its attestation reads its place, its own row of the run's entry (`attestationOf_kept`,
`attestationsKept_own`); and what rule 17 writes before it moves a task (`takenSt`, `taken_facts`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The report event's contracts -/

/-- `ReportFresh`'s reading of the task `t` of the state (`ProgressSelfCovered.lean:316-322`, the same text). -/
def ReportFreshAt (s : State) (r : Report) (t : Task) : Prop :=
  t.id = scopeTask s r → t.state = TaskRunning → (stepAt t t.«at»).1.role = r.role →
    (entryRun s.runs t.id t.«at» r.role).2 = true ∧
      ((evidenceOf s.evidence t.id t.id t.«at»).2 = true →
        (evidenceOf s.evidence t.id t.id t.«at»).1.attempt < t.joinAttempt ∨
          (evidenceOf s.evidence t.id t.id t.«at»).1.attempt = t.joinAttempt ∧
            (evidenceOf s.evidence t.id t.id t.«at»).1.entry ≤ (entryRun s.runs t.id t.«at» r.role).1.entry)

/-- **Event contract (a report), kept by the Go** (`ProgressSelfCovered.lean:327-337`, the same text): a report of a run
whose role is the role of its task's current step names that step's run, no older than the task's own evidence at
that place (`api/handoff.go:393-411`, `claimServes` `:772-798`, the fact `:576-579`; `corerun/workflowcore/load.go:524-545`;
`core/workflow/step.go:434`; `load.go:566-596`; `core/workflow/attest.go:617`; `record/plan.go:1736-1741`). -/
def ReportFresh (s : State) (r : Report) : Prop :=
  r.serving ≠ 0 → ∀ t ∈ s.tasks, ReportFreshAt s r t

/-- **Event contract (the report's step), kept by the Go** (ProgressProof's decision for INFRA-6532, `HeadsInv`'s text):
where the report is of the phase its task stands at, running at a step, its role is that step's. The completion route
names the task of the claim's run (`api/handoff.go:577` `Task: position.task`, the position read by
`api/handoff_position.go:290-336`) and applies a completion of the phase the task stands at only for that step's role
(`api/handoff.go:349` `position.stepRole`, `:401` `claimServes`). -/
def ReportOfStep (s : State) (r : Report) : Prop :=
  let T := s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default
  T.state = TaskRunning → (stepAt T T.«at»).2 = true → reportedPhase s r (standing T) = standing T →
    (stepAt T T.«at»).1.role = r.role

/-- **Event contract (a report that serves no run names its task), kept by the Go.** A completion whose claim serves
no run (`serving = 0`) names the task of the plan its position completes (`api/handoff.go:577` `Task: position.task`;
`api/handoff_position.go:19-23, 40-52`: the completing task of the plan), so the core answers it `HANDOFF_NO_RUN`
(`core/workflow/step.go:93-96`, `servesNoRun`, `core/workflow/merger.go:33-41`). The position's task is `""` only for an
issue with no plan rows (`handoff_position.go:50-52`), whose loaded state holds one task of id `""`
(`Stepping.lean:283-284`, `scopeTask`'s first case), which `taskIndex` finds. -/
def ReportServing (s : State) (r : Report) : Prop :=
  r.serving = 0 → (taskIndex s.tasks r.task).2 = true

/-- **Event contract (the report's read inputs in key order), kept by the Go.** The read a completion proves its
attestation with carries its inputs in strictly ascending key order: the runner builds them from the read's map of heads
(`corerun/workflowcore/report.go:28-30`, `inputsOf` `:35-43`: one input per key of the map, sorted by key). -/
def ReadSorted (r : Report) : Prop := InputsSorted r.read.inputs

/-- The report event's contracts the walk reads. -/
structure ReportOK (s : State) (r : Report) : Prop where
  fresh : ReportFresh s r
  ofStep : ReportOfStep s r
  serving : ReportServing s r
  read : ReadSorted r

/-! ## Refusals -/

theorem ksR_refuse {a st : Stepping} {status : Int64} {code words : String} (h : KS a st) :
    KSR a (refuse st status code words) := by sorry

theorem ksR_refuseSpent {a st : Stepping} {r : Report} {code words : String} (h : KS a st) :
    KSR a (refuseSpent st r code words) := by sorry

/-! ## The rows a report keeps -/

/-- A member of `if c then [] else X` is a member of `X`, where `c` fails (`ProgressPassHead.lean:604`). -/
theorem mem_ite_nil {α : Type} {c : Prop} [Decidable c] {a : α} {X : List α} (h : a ∈ (if c then [] else X)) :
    ¬ c ∧ a ∈ X := by sorry

/-- The check of every expected input `attestationOf` makes before it keeps rows (`Attest.lean:492-495`; as
`ProgressPassHead.lean:572`'s): it stops with a refusal that keeps no row, or runs to its end. -/
theorem oldHeadLoop {l : List Input}
    {f : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hf : ∀ x u, (∃ v : List Attestation × String × String, v.1 = [] ∧ f x u = pure (.done (some v, ()))) ∨
      f x u = pure (.yield (none, ()))) :
    ∀ v, (Id.run (forIn l (none, ()) f)).1 = some v → v.1 = [] := by sorry

/-- Every row `attestationsKept` builds is of the task's own place, its attester the task (`Attest.lean:415-416`). -/
theorem attestationsKept_rows (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    ∀ a ∈ attestationsKept s t row entry r, a.attester = t.id ∧ a.position = t.«at» := by sorry

/-- **Every row a report keeps is of its task's own place, its attester the task, and the task waits for nothing**
(`Attest.lean:482-483`): each early return of `attestationOf` keeps no row. -/
theorem attestationOf_rows (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    ∀ a ∈ (attestationOf s t row entry r current late).1, a.attester = t.id ∧ a.position = t.«at» ∧ t.wait = "" := by sorry

/-- A row a report keeps is one the walk may put: its attester is the report's task, which waits for nothing and has
not passed, so the task's own place is not behind it. -/
theorem kept_rowOK {s : State} {t : Task} {row : Row} {entry : Run} {r : Report} {current late : Bool}
    (hN : (s.tasks.map (·.id)).Nodup) (ht : t ∈ s.tasks) (hnp : t.state ≠ TaskPassed) :
    ∀ a ∈ (attestationOf s t row entry r current late).1, RowOK s.tasks s.attests a := by sorry

/-- `attestationOf`'s check of every expected input stops only with its own refusal (`Attest.lean:492-495`). -/
theorem oldHeadLoop_code {l : List Input}
    {f : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hf : ∀ x u, (∃ v : List Attestation × String × String, v.2.1 ≠ "" ∧ f x u = pure (.done (some v, ()))) ∨
      f x u = pure (.yield (none, ()))) :
    ∀ v, (Id.run (forIn l (none, ()) f)).1 = some v → v.2.1 ≠ "" := by sorry

/-- One test of `attestationOf` past which a refusal-free report goes on: where the test holds, its answer refuses. -/
theorem peelI {c : Prop} [Decidable c] {x y : List Attestation × String × String}
    {Q : List Attestation × String × String → Prop} (hx : c → x.2.1 ≠ "") (k : ¬ c → y.2.1 = "" → Q y) :
    (if c then x else y).2.1 = "" → Q (if c then x else y) := by sorry

/-- **A current report that `attestationOf` refuses nothing keeps `attestationsKept`'s rows**, where the plan attests,
the task stands at a step place, the report is no late review and the step attests some input
(`Attest.lean:460-496`); the expected inputs were ready. -/
theorem attestationOf_kept {s : State} {t : Task} {row : Row} {entry : Run} {r : Report} {late : Bool}
    (ha : s.attests = true) (hsp : isStepPlace t t.«at» = true) (hl : late = false)
    (hin : attestedInputs s t t.«at» ≠ []) (hc : (attestationOf s t row entry r true late).2.1 = "") :
    (attestationOf s t row entry r true late).1 = attestationsKept s t row entry r ∧
      (completionInputs s t t.«at»).2 = true := by sorry

/-- A failure of no input, with no failing verdict, names no task (`Attest.lean:380-397`). -/
theorem attestationReport_pass (task : String) (inputs failed : List String) :
    (attestationReport task inputs failed false).1 = [] := by sorry

/-- **The row a passing completion of a task that implements keeps at its own attesting place**: its own id is the one
input its step attests (`attested_of_att`), and with no failing verdict and no reviewer it is a pass
(`Attest.lean:402-417`). -/
theorem attestationsKept_own {s : State} {t : Task} {row : Row} {entry : Run} {r : Report}
    (hin : attestedInputs s t t.«at» = [t.id]) (hv : r.verdict ≠ VerdictFail) (hr : r.role ≠ Reviewer) :
    attestationsKept s t row entry r =
      [{ task := t.id, attester := t.id, position := t.«at», entry := entry.entry, attempt := t.joinAttempt,
         sourceHead := headOf (completionInputs s t t.«at»).1 t.id, readHead := r.commit, verdict := VerdictPass,
         report := r.record }] := by sorry

end SelfCovStep

end Workflow

end ProgressLine
