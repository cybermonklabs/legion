import Cores.ProgressLine.Workflow.ProgressReportRound
import Cores.ProgressLine.Workflow.ProgressReportTaken
import Cores.ProgressLine.Workflow.ProgressReportFrame
import Cores.ProgressLine.Workflow.ProgressAttestPass
import Cores.ProgressLine.Workflow.C5

namespace ProgressLine
open _root_.Workflow

/-!
# A report keeps the invariant within a fact (`reportKeeps`)

`report` (`Step.lean:561-727`) refuses, repeats, owes a run's entry again, or takes the report. A refusal and a repeat
write only the applied keys and add a refusal (`refuse`, `refuseSpent`). A report behind its role's entry owes that
entry again where the entry's task runs free at its place (LEGION 2026-12-16 16:31Z): the owe is of a run of the
record (`entry_spec`), so it keeps `OwesApart` (`RunsApart`) and `EntriesBelow`. A taken report writes its row, its key,
the time, its evidence, its task's joined head and inputs, the merger's receipt and tells, and closes the owed tasks
of its run (`C5Reach.Pre`), each of whose task has its run open (`EventOK`'s report clause); then it moves its task
where its task runs at a step and the report is of its current run (`Moves`, `Current`), and settles the attestations
(`ProgressAttestPass`).
-/

namespace Workflow.ProgressReport

open Workflow Progress ProgressEntry C5Reach

set_option linter.unusedSimpArgs false

variable {P : List (String × Int64)}

/-! ## The writes that keep every field the invariant reads -/

theorem same_emit (st : Stepping) (f : Effect) : ProgressEntry.Same st.s (emit st f).2.s := by sorry

theorem keeps_emit {st : Stepping} (h : ProgressEntry.Keeps P st) (f : Effect) :
    ProgressEntry.Keeps P (emit st f).2 := by sorry

theorem keeps_spend {st : Stepping} (h : ProgressEntry.Keeps P st) (r : Report) :
    ProgressEntry.Keeps P (spend st r) := by sorry

theorem keeps_rows {st : Stepping} (h : ProgressEntry.Keeps P st) (rows : List Row) :
    ProgressEntry.Keeps P { st with s.rows := rows } := by sorry

theorem keeps_mergerOwed {st : Stepping} (h : ProgressEntry.Keeps P st) (b : Bool) :
    ProgressEntry.Keeps P { st with s.mergerOwed := b } := by sorry

theorem keeps_mergerCompleted {st : Stepping} (h : ProgressEntry.Keeps P st) (r : Report) (entry : Run) :
    ProgressEntry.Keeps P (mergerCompleted st r entry) := by sorry

theorem keeps_tellPullRequestAtAnotherHead {st : Stepping} (h : ProgressEntry.Keeps P st) (T : Task)
    (commit : String) (pr : PullRequest) : ProgressEntry.Keeps P (tellPullRequestAtAnotherHead st T commit pr) := by sorry

/-- `tellLateReview` only adds tells. -/
theorem keeps_tellLateReview {st : Stepping} (h : ProgressEntry.Keeps P st) (ti : Nat) (entry : Int64) (c : Handoff)
    (row : Row) :
    ProgressEntry.Keeps P (tellLateReview st ti entry c row) := by sorry

/-- Keeping a report's attestations writes the evidence, and of the task at `ti` only its joined head and inputs. -/
theorem keeps_keepAttestations {st : Stepping} (h : ProgressEntry.Keeps P st) (ti : Nat) (r : Report)
    (kept : List Attestation) :
    ProgressEntry.Keeps P (keepAttestations st ti r kept) := by sorry

/-! ## The refusals -/

theorem invAt_refuse {st : Stepping} (h : ProgressEntry.Keeps P st) {status : Int64} {code words : String}
    (hp : IdsPositive (refuse st status code words).2) : InvAt P (refuse st status code words).1 := by sorry

theorem invAt_refuseSpent {st : Stepping} (h : ProgressEntry.Keeps P st) {r : Report} {code words : String}
    (hp : IdsPositive (refuseSpent st r code words).2) : InvAt P (refuseSpent st r code words).1 := by sorry

theorem invAt_refShape {s : State} {t : Core.Time} {r : Report} {out : State × List Effect} (h : InvAt P s)
    (hs : RefShape s t r out) (hp : IdsPositive out.2) : InvAt P out.1 := by sorry

/-! ## The run a report behind its entry owes again -/

/-- `Contract`'s run coherence (`RunsApart`). -/
theorem contract_runsApart {s : State} (h : Contract s) : RunsApart s := by sorry

theorem runsApart_of {s : State} (h : InvAt P s) : RunsApart s := by sorry

theorem int64_le_max_left {a b c : Int64} (h : a ≤ b) : a ≤ max b c := by sorry

/-! ## What a report asks of the functions it calls -/

/-- The lemmas a report reads of the functions it calls that move its task (`ProgressEntry`), each as it reads it:
the facts it has of the task it moves; and the settle of the attestations (`ProgressAttestPass`). -/
structure Parts : Prop where
  moveOn : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
    ProgressEntry.Keeps P st → ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    ProgressEntry.Keeps P (moveOn st ti c n w)
  returnWork : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (n : Notice) (w : StepRecord), ProgressEntry.Keeps P st → ti < st.s.tasks.length →
    (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (0 < rt → (stepAt (st.s.tasks.getD ti default) rt).2 = true) →
    ProgressEntry.Keeps P (returnWork st ti rt c reason n w)
  settleRound : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (row : Row) (before : Round)
    (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord), ProgressEntry.Keeps P st →
    ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w)
  settle : ∀ (P : List (String × Int64)) (st : Stepping), ProgressEntry.Keeps P st →
    ProgressEntry.Keeps P (settleAttestations st)

/-- A report behind its role's entry keeps the invariant: a refusal, after an owe of a run of the record again. -/
theorem invAt_behind {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hb : StaleEntryBehind s r) {w : String}
    (hp : IdsPositive (refuse (if runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place then
          if owes s.owed r.claim (Case.entry s r) then
            (emit { s, effects := [], «at» := t } { (default : Effect) with
              kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
          else owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)
        else { s, effects := [], «at» := t }) 409 "HANDOFF_STALE_ENTRY" w).2) :
    InvAt P (refuse (if runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place then
          if owes s.owed r.claim (Case.entry s r) then
            (emit { s, effects := [], «at» := t } { (default : Effect) with
              kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
          else owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)
        else { s, effects := [], «at» := t }) 409 "HANDOFF_STALE_ENTRY" w).1 := by sorry

/-! ## A taken report -/

/-- The task at an index of a stepping rule 17 reaches before a move stands as the input's at that index. -/
theorem kept_getD {s : State} {st : Stepping} (h : C5Reach.Kept s st) (i : Nat) :
    (st.s.tasks.getD i default).«at» = (s.tasks.getD i default).«at» ∧
      (st.s.tasks.getD i default).line = (s.tasks.getD i default).line ∧
      (st.s.tasks.getD i default).state = (s.tasks.getD i default).state := by sorry

/-- The report's own task, in a stepping rule 17 reaches before a move, where it runs at a step. -/
theorem moved_task {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Taken s r) (hM : Moves s r)
    (hp : Pre s t r st) :
    Case.index s r < st.s.tasks.length ∧ (st.s.tasks.getD (Case.index s r) default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD (Case.index s r) default) (st.s.tasks.getD (Case.index s r) default).«at»).2 = true ∧
      (st.s.tasks.getD (Case.index s r) default).«at» = (Case.task s r).«at» := by sorry

/-- What rule 17 does before a move keeps the invariant: it closes only owed tasks of the reporting role, whose run is
open (`EventOK`). -/
theorem pre_keeps {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → ∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) {st : Stepping} (hp : Pre s t r st) : ProgressEntry.Keeps P st := by sorry

/-- **A report keeps the invariant within a fact.** -/
theorem report_invAt (parts : Parts) {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → ∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) (hp : IdsPositive (report s t r).2) : InvAt P (report s t r).1 := by sorry

/-- `EventOK`'s report clause: each owed task of the reporting role has its run open. -/
theorem eventOK_report {s : State} {e : Event} (h : EventOK s e) (hk : e.kind = EventReport) :
    ∀ o ∈ s.owed, o.role = e.report.role →
      ∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧ x.generation = s.generation := by sorry

/-- **`reportKeeps` from the lemmas of the functions a report calls.** -/
theorem reportKeeps_of (parts : Parts) : EventKeeps step EventReport := by sorry

/-- The lemmas a report reads of the functions it calls (`ProgressEntryMoves`, `ProgressReportRound`,
`ProgressAttestPass`). -/
theorem parts : Parts := by sorry

/-- **A report keeps the invariant within a fact** (INFRA-6532): `EventKeeps step EventReport`. -/
theorem reportKeeps : EventKeeps step EventReport := by sorry

end Workflow.ProgressReport


end ProgressLine
