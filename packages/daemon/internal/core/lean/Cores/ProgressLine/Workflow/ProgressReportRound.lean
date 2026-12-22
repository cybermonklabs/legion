import Cores.ProgressLine.Workflow.ProgressEntryMoves

namespace ProgressLine
open _root_.Workflow

/-!
# The review round keeps the invariant within a fact (`settleRound_keeps`)

`settleRound` (`Step.lean:438-459`) reads the round of the reviewer's completion. A rejection that returns work writes
the failing evidence (`rejectedAttestation`) and returns the task (`returnWork`, to the step `returnPlace` names); one
that returns nothing tells the reviewer once (`tellRejection`). An approval writes the passing evidence
(`approveAttestation`) and moves the task on (`moveOn`), or waits. A stuck round tells the owner and the reviewer, and
writes the round's row or linked pull request (`tellStuckMergeState`, `stuckRound`). Each exit that moves no task opens
the round (`openRound`, an effect where the task is due). Each write but the moves keeps every field the invariant reads
(`ProgressEntry.Fr`); the moves are `ProgressEntry`'s, of the round's task, which the writes before them leave as it
was.
-/

namespace Workflow.ProgressReport

open Workflow Progress ProgressEntry

set_option linter.unusedSimpArgs false

theorem fr_evidenceOnly {a b : Stepping} (h : EvidenceOnly a b) : Fr a b := by sorry

/-- One step of a frame by the last write of the stepping the goal names. -/
macro "fr_step" : tactic => `(tactic| first
  | exact Fr.refl _
  | with_reducible refine Fr.trans ?_ (fr_emit _ _)
  | with_reducible refine Fr.trans ?_ (fr_rows _ _)
  | with_reducible refine Fr.trans ?_ (fr_linked _ _)
  | with_reducible refine Fr.trans ?_ (fr_told _ _)
  | with_reducible refine Fr.trans ?_ (fr_evidence _ _))

theorem fr_tellReviewerOnce (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String)
    (words : String → String → String) : Fr st (tellReviewerOnce st t row other kind words) := by sorry

theorem fr_tellRejection (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Fr st (tellRejection st t row other) := by sorry

theorem fr_tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    Fr st (tellStuckMergeState st t row rd) := by sorry

theorem fr_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : Fr a x) (hy : Fr a y) :
    Fr a (if c then x else y) := by sorry

theorem fr_emit_rows (a : Stepping) (rows : List Row) (e : Effect) :
    Fr a (emit { a with s.rows := rows } e).2 := by sorry

/-- `stuckRound` writes at most the round's row and tells the owner: a frame. -/
theorem fr_stuckRound (st : Stepping) (t : Task) (row : Row) (before rd : Round) :
    Fr st (stuckRound st t row before rd) := by sorry

theorem fr_openRound (st : Stepping) (ti : Nat) (w : StepRecord) : Fr st (openRound st ti w) := by sorry

/-- A frame keeps the task at each index as the invariant reads it. -/
theorem fr_task_at {a b : Stepping} (f : Fr a b) (i : Nat) :
    (b.s.tasks.getD i default).state = (a.s.tasks.getD i default).state ∧
      (b.s.tasks.getD i default).«at» = (a.s.tasks.getD i default).«at» ∧
      (b.s.tasks.getD i default).line = (a.s.tasks.getD i default).line ∧ b.s.tasks.length = a.s.tasks.length := by sorry

set_option backward.split false in
/-- **The review round keeps the invariant within a fact**, from what `moveOn` and `returnWork` keep of the round's
task, running at a step. -/
theorem settleRound_keeps_of
    (hMove : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      ∀ c n w, ProgressEntry.Keeps P (moveOn st ti c n w))
    (hRet : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      ∀ c reason n w, ProgressEntry.Keeps P (returnWork st ti 0 c reason n w))
    {P : List (String × Int64)} {st : Stepping} {ti : Nat} (h : ProgressEntry.Keeps P st) (hi : ti < st.s.tasks.length)
    (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w) := by sorry

/-- **The review round keeps the invariant within a fact.** -/
theorem settleRound_keeps {P : List (String × Int64)} {st : Stepping} {ti : Nat} (h : ProgressEntry.Keeps P st)
    (hi : ti < st.s.tasks.length) (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w) := by sorry

end Workflow.ProgressReport

end ProgressLine
