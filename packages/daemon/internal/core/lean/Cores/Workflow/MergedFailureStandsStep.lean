import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.DoneOnly

/-!
# MergedFailureStandsStep: R7's taking of a failure of work on main, over every report (INFRA-6532)

`MergedNeverBack.MergedFailureStands` over the copy's `step`: a current report the copy takes, not a late review,
whose failure names only tasks whose work is on main, stands, records one defect of each, and the step's task goes on as
after a pass. With `MergedNeverBackStep.step_none_sent_back` it gives `step_merged_never_back`.

The report's own move: the failure names only work on main (`MergedFailed`: `reportedFailureNames` is what
`recordMergedDefects` reads, `names_reported`), so `report` records the defects and moves the task on from there
(`merged_goes_on`, `Proofs.clause_merged`'s case).
-/

namespace Workflow
namespace MergedFailureStandsStep

open MergedNeverBack

/-! ## The failure `report` reads -/

/-- `namedFailed` reads of the completion only its verdict, role, failed tasks and decision. -/
theorem namedFailed_fields (X : State) (T : Task) {a b : Row} (h1 : a.verdict = b.verdict) (h2 : a.role = b.role)
    (h3 : a.failedTasks = b.failedTasks) (h4 : a.decision.state = b.decision.state) :
    namedFailed X T a = namedFailed X T b := by
  unfold namedFailed rowSendsBack
  rw [h1, h2, h3, h4]

/-- `namedFailed` reads of the state only whether it attests and the tasks' shapes. -/
theorem namedFailed_state {X Y : State} (ha : X.attests = Y.attests)
    (hsh : X.tasks.map DoneOnly.shape = Y.tasks.map DoneOnly.shape) (T : Task) (row : Row) :
    namedFailed X T row = namedFailed Y T row := by
  unfold namedFailed
  rw [DoneOnly.attestedInputs_shape ha hsh rfl]

/-- `onMainFailure` reads of the state only each task's id and whether its work is on main. -/
theorem onMainFailure_state {X Y : State} (hids : X.tasks.map (·.id) = Y.tasks.map (·.id))
    (hm : X.tasks.map onMain = Y.tasks.map onMain) (ids : List String) :
    onMainFailure X ids = onMainFailure Y ids := by
  unfold onMainFailure
  congr 1
  apply List.all_congr rfl
  intro id _
  unfold taskOf
  rw [SettleAttest.taskIndex_ids hids id]
  rw [show X.tasks.getD (taskIndex Y.tasks id).1 default = X.tasks.getD (taskIndex Y.tasks id).1 default from rfl]
  have e1 : onMain (X.tasks.getD (taskIndex Y.tasks id).1 default) =
      (X.tasks.map onMain).getD (taskIndex Y.tasks id).1 (onMain default) := by
    rw [List.getD_map]
  have e2 : onMain (Y.tasks.getD (taskIndex Y.tasks id).1 default) =
      (Y.tasks.map onMain).getD (taskIndex Y.tasks id).1 (onMain default) := by
    rw [List.getD_map]
  rw [e1, e2, hm]

/-- A write at one index of a value `f` reads as the old one's keeps the list's image under `f`. -/
theorem map_set_same {α β : Type} [Inhabited α] (f : α → β) :
    ∀ (l : List α) (i : Nat) (x : α), f x = f (l.getD i default) → (l.set i x).map f = l.map f
  | [], _, _, _ => rfl
  | a :: l, 0, x, h => by
    simp only [List.set_cons_zero, List.map_cons, List.getD_cons_zero] at h ⊢
    rw [h]
  | a :: l, i + 1, x, h => by
    simp only [List.set_cons_succ, List.map_cons, List.getD_cons_succ] at h ⊢
    rw [map_set_same f l i x h]

section
variable {s : State} {t : Core.Time} {r : Report}

/-- The read joins only the reporting task's joined head and inputs. -/
theorem joinedTasks_map {β : Type} (f : Task → β)
    (hf : ∀ u : Task, ∀ h : String, ∀ ins : List Input, f { u with joinedHead := h, joinedInputs := ins } = f u) :
    (joinedTasks s r).map f = s.tasks.map f := by
  unfold joinedTasks
  split
  · rfl
  · exact map_set_same f _ _ _ (hf _ _ _)

/-- The state a failing report's failure is read on keeps what `namedFailed` and `onMainFailure` read. -/
theorem takenSt_reads (hc : Case.current s r = true) (hst : (Case.stands s r == StepPhase) = false ∨ s.attests = true) :
    (takenSt s t r).s.attests = s.attests ∧ (takenSt s t r).s.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape ∧
    (takenSt s t r).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
    (takenSt s t r).s.tasks.map onMain = s.tasks.map onMain := by
  cases ha : s.attests
  · have hst' : (Case.stands s r == StepPhase) = false := by
      rcases hst with h | h
      · exact h
      · rw [ha] at h; exact absurd h (by decide)
    rw [takenSt_off ha hst']
    exact ⟨ha, rfl, rfl, rfl⟩
  · obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
    rw [hE]
    refine ⟨ha, joinedTasks_map _ (fun _ _ _ => rfl), joinedTasks_map _ (fun _ _ _ => rfl),
      joinedTasks_map _ (fun _ _ _ => rfl)⟩

theorem stepTaken_reads (hc : Case.current s r = true) :
    (stepTaken s t r).s.attests = s.attests ∧ (stepTaken s t r).s.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape ∧
    (stepTaken s t r).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
    (stepTaken s t r).s.tasks.map onMain = s.tasks.map onMain := by
  cases ha : s.attests
  · rw [stepTaken_off ha hc]
    exact ⟨ha, rfl, rfl, rfl⟩
  · have h := takenSt_reads (t := t) hc (Or.inr ha)
    unfold stepTaken
    split
    · exact h
    · exact h

/-- What `recordMergedDefects` answers: whether the failure it reads names only work on main. -/
theorem recordMergedDefects_fst (st : Stepping) (T : Task) (row : Row) (r : Report) :
    (recordMergedDefects st T row r).1 = onMainFailure st.s (namedFailed st.s T row) := by
  unfold recordMergedDefects
  dsimp only
  split <;> rfl

theorem completedRow_namedFields :
    (completedRow s t r).verdict = (reportedFailureRow s r).verdict ∧
    (completedRow s t r).role = (reportedFailureRow s r).role ∧
    (completedRow s t r).failedTasks = (reportedFailureRow s r).failedTasks ∧
    (completedRow s t r).decision.state = (reportedFailureRow s r).decision.state := by
  unfold completedRow ratedRow reportedFailureRow
  split <;> (dsimp only; split <;> exact ⟨rfl, rfl, rfl, rfl⟩)

end

end MergedFailureStandsStep
end Workflow
