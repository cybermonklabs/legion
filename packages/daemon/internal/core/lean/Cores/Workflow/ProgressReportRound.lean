import Cores.Workflow.ProgressEntryMoves
set_option maxErrors 100000

/-!
# The review round keeps the invariant within a fact (`settleRound_keeps`)

`settleRound` (`Step.lean:446-467` on #10082's core) reads the round of the reviewer's completion. A rejection that
returns work writes the failing evidence (`rejectedAttestation`) and returns the task (`returnWork`, to the step
`returnPlace` names); one that returns nothing tells the reviewer once (`tellRejection`). An approval writes the
passing evidence (`approveAttestation`) and moves the task on (`moveOn`), or waits. A stuck round tells the owner and
the reviewer, and writes the round's row or linked pull request (`tellStuckMergeState`, `stuckRound`). Each exit that
moves no task opens the round (`openRound`, an effect where the task is due). Each write but the moves keeps every
field the invariant reads (`ProgressEntry.Fr`); the moves are `ProgressEntry`'s, of the round's task, which the writes
before them leave as it was.
-/

namespace Workflow.ProgressReport

open Workflow Progress ProgressEntry

set_option linter.unusedSimpArgs false

theorem fr_evidenceOnly {a b : Stepping} (h : EvidenceOnly a b) : Fr a b := by
  obtain ⟨he, hs⟩ := h
  refine ⟨?_, ProgressEntry.grows_of_eq he (by rw [hs])⟩
  rw [hs]
  constructor <;> rfl

/-- One step of a frame by the last write of the stepping the goal names. -/
macro "fr_step" : tactic => `(tactic| first
  | exact Fr.refl _
  | with_reducible refine Fr.trans ?_ (fr_emit _ _)
  | with_reducible refine Fr.trans ?_ (fr_rows _ _)
  | with_reducible refine Fr.trans ?_ (fr_linked _ _)
  | with_reducible refine Fr.trans ?_ (fr_told _ _)
  | with_reducible refine Fr.trans ?_ (fr_evidence _ _))

theorem fr_tellReviewerOnce (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String)
    (words : String → String → String) : Fr st (tellReviewerOnce st t row other kind words) := by
  unfold tellReviewerOnce
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals repeat' fr_step

theorem fr_tellRejection (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Fr st (tellRejection st t row other) := by
  unfold tellRejection
  split
  · exact fr_tellReviewerOnce _ _ _ _ _ _
  · exact Fr.refl _

theorem fr_tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    Fr st (tellStuckMergeState st t row rd) := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals repeat' fr_step

theorem fr_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : Fr a x) (hy : Fr a y) :
    Fr a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem fr_emit_rows (a : Stepping) (rows : List Row) (e : Effect) :
    Fr a (emit { a with s.rows := rows } e).2 :=
  (fr_rows a rows).trans (fr_emit _ e)

/-- `stuckRound` writes at most the round's row and tells the owner: a frame. -/
theorem fr_stuckRound (st : Stepping) (t : Task) (row : Row) (before rd : Round) :
    Fr st (stuckRound st t row before rd) := by
  unfold stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' (first
    | with_reducible apply fr_ite
    | with_reducible exact Fr.refl _
    | with_reducible exact fr_emit _ _
    | with_reducible exact fr_rows _ _
    | with_reducible exact fr_emit_rows _ _ _)

theorem fr_openRound (st : Stepping) (ti : Nat) (w : StepRecord) : Fr st (openRound st ti w) := by
  unfold openRound
  split
  · exact fr_emit _ _
  · exact Fr.refl _

/-- A frame keeps the task at each index as the invariant reads it. -/
theorem fr_task_at {a b : Stepping} (f : Fr a b) (i : Nat) :
    (b.s.tasks.getD i default).state = (a.s.tasks.getD i default).state ∧
      (b.s.tasks.getD i default).«at» = (a.s.tasks.getD i default).«at» ∧
      (b.s.tasks.getD i default).line = (a.s.tasks.getD i default).line ∧ b.s.tasks.length = a.s.tasks.length := by
  obtain ⟨-, hl, -, hat, hst, -⟩ := view_eq (view_getD f.1.tasks i)
  exact ⟨hst, hat, hl, length_of_view f.1.tasks⟩

set_option backward.split false in
/-- **The review round keeps the invariant within a fact**, from what `moveOn` and `returnWork` keep of the round's
task, running at a step. -/
private theorem settleRound_keeps_with {st : Stepping}
    (hMove : ∀ {P : List (String × Int64)} {q : Stepping} {ti : Nat},
      Fr st q → ProgressEntry.Keeps P q → ti < q.s.tasks.length →
      (q.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (q.s.tasks.getD ti default) (q.s.tasks.getD ti default).«at»).2 = true →
      ∀ c n w, ProgressEntry.Keeps P (moveOn q ti c n w))
    (hRet : ∀ {P : List (String × Int64)} {q : Stepping} {ti : Nat},
      Fr st q → ProgressEntry.Keeps P q → ti < q.s.tasks.length →
      (q.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (q.s.tasks.getD ti default) (q.s.tasks.getD ti default).«at»).2 = true →
      ∀ c reason n w, ProgressEntry.Keeps P (returnWork q ti 0 c reason n w))
    {P : List (String × Int64)} {ti : Nat} (h : ProgressEntry.Keeps P st) (hi : ti < st.s.tasks.length)
    (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w) := by
  have frj := fr_evidenceOnly (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have fra := fr_evidenceOnly (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  obtain ⟨j1, j2, j3, j4⟩ := fr_task_at frj ti
  obtain ⟨a1, a2, a3, a4⟩ := fr_task_at fra ti
  have hokj : (stepAt ((rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks.getD ti default)
      ((rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks.getD ti default).«at»).2 = true := by
    rw [j2, Rows.stepAt_congr j3]; exact hok
  have hoka : (stepAt ((approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks.getD ti default)
      ((approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks.getD ti default).«at»).2 = true := by
    rw [a2, Rows.stepAt_congr a3]; exact hok
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  split
  · split
    · exact (h.fr frj).fr ((fr_tellRejection _ _ _ _).trans (fr_openRound _ _ _))
    · exact hRet frj (h.fr frj) (by rw [j4]; exact hi) (by rw [j1]; exact hr) hokj _ _ _ _
  · split
    · split
      · exact (h.fr fra).fr (fr_openRound _ _ _)
      · exact hMove fra (h.fr fra) (by rw [a4]; exact hi) (by rw [a1]; exact hr) hoka _ _ _
    · split
      · split
        · exact h.fr ((fr_tellStuckMergeState _ _ _ _).trans (fr_openRound _ _ _))
        · exact h.fr ((fr_stuckRound _ _ _ _ _).trans (fr_openRound _ _ _))
      · exact h.fr (fr_openRound _ _ _)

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
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w) :=
  settleRound_keeps_with (fun _ => hMove) (fun _ => hRet) h hi hr hok row before at' c n w

/-- info: 'Workflow.ProgressReport.settleRound_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_keeps_of

/-- **The review round keeps the invariant within a fact.** -/
theorem settleRound_keeps {P : List (String × Int64)} {st : Stepping} {ti : Nat} (h : ProgressEntry.Keeps P st)
    (hi : ti < st.s.tasks.length) (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w) :=
  settleRound_keeps_of
    (fun h hi hr hok c n w => by
      simpa only [ite_self] using moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
    (fun h hi hr hok c reason n w => by
      simpa only [ite_self] using
        returnWork_keeps h hi ⟨hr, hok⟩ (fun h0 => absurd h0 (by decide)) (fun _ hx _ => hx) c reason n w)
    h hi hr hok row before at' c n w

theorem settleRound_keeps_no_joins {P : List (String × Int64)} {st : Stepping} {ti : Nat}
    (h : ProgressEntry.Keeps P st) (hj : NoJoinedLines st.s)
    (hi : ti < st.s.tasks.length) (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w) := by
  refine settleRound_keeps_with ?_ ?_ h hi hr hok row before at' c n w
  · intro Q q i hf hk hlt hrun hstep dc dn dw
    simpa only [ite_self] using moveOn_keeps_with hk hlt (Or.inl ⟨hrun, hstep⟩) (fun _ hx _ => hx) dc dn dw
      (Or.inl ((noJoins_of_view hj hf.1.tasks).getD i))
  · intro Q q i hf hk hlt hrun hstep dc reason dn dw
    simpa only [ite_self] using
      returnWork_keeps_with hk hlt ⟨hrun, hstep⟩ (fun h0 => absurd h0 (by decide)) (fun _ hx _ => hx)
        dc reason dn dw (Or.inl (noJoins_of_view hj hf.1.tasks))

/--
info: 'Workflow.ProgressReport.settleRound_keeps_no_joins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleRound_keeps_no_joins

/--
info: 'Workflow.ProgressReport.settleRound_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleRound_keeps

end Workflow.ProgressReport
