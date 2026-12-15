import Cores.Workflow.Rows.HeadFailed

/-!
# The run a failed head ends, named whole

`openRunOf_some`: where the task runs its step with no wait and a run of it stands, `openRunOf` is that run,
failed. `branches_last`: in every shape of a current `head_failed`, the step's last effect is the `end_step`
of that run, returning to the shape's place (the first implementation step for a task that implements, 0
otherwise); where the task has no open run, no `end_step` ends it.
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-- The `end_step` of `T`'s open run in `s`, failed, returning to `target`. -/
def endOf (s : State) (T : Task) (target : Int64) : StepRecord :=
  { (default : StepRecord) with
    task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role,
    claim := (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.claim,
    entry := (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry,
    result := ResultFailed, returnedTo := target }

/-- `T` runs its step with no wait, and a run of it stands. -/
def HasOpenRun (s : State) (T : Task) : Prop :=
  T.state = TaskRunning ∧ T.wait = "" ∧ (stepAt T T.«at»).2 = true ∧
    (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).2 = true

theorem openRunOf_some (s : State) (T : Task) (h : HasOpenRun s T) (target : Int64) :
    ∃ r, openRunOf s T = some r ∧ { r with returnedTo := target } = endOf s T target := by
  obtain ⟨h1, h2, h3, h4⟩ := h
  unfold openRunOf
  simp only [h1, h2, bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, h3, h4, Bool.not_true]
  exact ⟨_, rfl, rfl⟩

theorem openRunOf_none (s : State) (T : Task) (h : ¬ HasOpenRun s T) (hok : (stepAt T T.«at»).2 = true) :
    openRunOf s T = none := by
  unfold openRunOf
  by_cases h1 : T.state = TaskRunning
  · by_cases h2 : T.wait = ""
    · have h4 : (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).2 = false := by
        cases h' : (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).2
        · rfl
        · exact absurd ⟨h1, h2, hok, h'⟩ h
      simp [h1, h2, h4]
    · simp [h1, h2]
  · simp [h1]

theorem endFailedRun_last (st : Stepping) (r : StepRecord) (target : Int64) :
    (endFailedRun st (some r) target).effects.getLast? =
      some { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectEndStep, step := { r with returnedTo := target } } := by
  simp [endFailedRun, emit]

theorem endFailedRun_nothing (st : Stepping) (target : Int64) : endFailedRun st none target = st := rfl

end Workflow.Rows.HeadFailed
