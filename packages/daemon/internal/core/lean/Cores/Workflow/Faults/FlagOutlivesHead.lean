import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.Witnesses.RevokeInputs

/-!
# FlagOutlivesHead: the loader's ancestry fact outlives the passed head it was read at

ProgressProof's control_flag_outlives_head (INFRA-6532): the loader computes `passedHeadOnMain` from the task's
current passed head (WF-OM1: that head is an ancestor of the head of the issue's base branch), and at 23d2b9bc only the
loader wrote it: no step cleared it when `passAttested` recorded a new passed head. A task passed again at a new head
then still read as on main, so R7's refusal and every `onMain` reader held work that is not on main.

`outlives` is the copy at 23d2b9bc where the fact is concerned: the copy's `step` with each task's fact put back as
the input held it, since no step of 23d2b9bc wrote it. The state is `Witnesses/RevokeInputs`' `doneOut` with `a`'s fact
true: `a`, returned to its implementation step at place 1, its passed head `a1`, which a person merged to main outside
`a`'s own pull request. `a`'s implementer passes at `a2` (`aPass`). The rule refuted is `FlagAtLoadedHead` over every
event (`FlagRule`), which the copy meets (`step_flag_at_loaded_head`).

`controls`, at the same state: the copy drops the fact at `a2`; where the implementer passes at `a1` again
(`aPassSame`), the copy keeps the fact, so it falls with the head and not with each pass, and the plant agrees with the
copy there.
-/

namespace Workflow.Faults.FlagOutlivesHead

open Workflow Workflow.MergedNeverBack Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs

/-- The rule: over every event, the ancestry fact holds only at the passed head it was read at. -/
def FlagRule (f : State → Event → State × List Effect) : Prop :=
  ∀ s e, Rows.Contract s → FlagAtLoadedHead s (f s e).1

/-- The copy keeps it. -/
theorem copy_rule : FlagRule step := step_flag_at_loaded_head

/-- The copy at 23d2b9bc where the fact is concerned: no step writes it. -/
def outlives (s : State) (e : Event) : State × List Effect :=
  let o := step s e
  ({ o.1 with tasks := o.1.tasks.mapIdx fun i t =>
      { t with passedHeadOnMain := (s.tasks.getD i default).passedHeadOnMain } }, o.2)

/-- `a` back at its implementation step with passed head `a1`, which a person merged to main outside its own pull
request. -/
def flagged : State :=
  { passedAgainIn with
    tasks := passedAgainIn.tasks.map fun t => if t.id == "a" then { t with passedHeadOnMain := true } else t }

/-- `a`'s implementer passes again at `a1`. -/
def aPassSame : Report := { aPass with key := "a-pass-same", commit := "a1", body := "{\"head\":\"a1\"}" }

def flaggedAtSameHead : State := loadReportHead flagged aPassSame.task aPassSame.commit

theorem flagged_contract : Rows.Contract flagged := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- The plant fires: `a` runs on main by its fact at `a1`, its implementer passes at `a2`, and the plant still holds the
fact, now of `a2`. -/
theorem fires :
    (flagged.tasks.getD 0 default).id = "a" ∧ (flagged.tasks.getD 0 default).state = TaskRunning ∧
    onMain (flagged.tasks.getD 0 default) = true ∧ (flagged.tasks.getD 0 default).passedHead = "a1" ∧
    ((outlives flagged (NewReport 400 aPass)).1.tasks.getD 0 default).passedHeadOnMain = true ∧
    ((outlives flagged (NewReport 400 aPass)).1.tasks.getD 0 default).passedHead = "a2" := by
  decide +kernel

/-- The controls: the copy passes `a` at `a2` and drops the fact; passed again at `a1`, the copy keeps it, and the
plant answers as the copy does. -/
theorem controls :
    ((step flagged (NewReport 400 aPass)).1.tasks.getD 0 default).state = TaskPassed ∧
    ((step flagged (NewReport 400 aPass)).1.tasks.getD 0 default).passedHead = "a2" ∧
    ((step flagged (NewReport 400 aPass)).1.tasks.getD 0 default).passedHeadOnMain = false ∧
    ((step flaggedAtSameHead (NewReport 400 aPassSame)).1.tasks.getD 0 default).state = TaskPassed ∧
    ((step flaggedAtSameHead (NewReport 400 aPassSame)).1.tasks.getD 0 default).passedHead = "a1" ∧
    ((step flaggedAtSameHead (NewReport 400 aPassSame)).1.tasks.getD 0 default).passedHeadOnMain = true ∧
    (outlives flaggedAtSameHead (NewReport 400 aPassSame)).1.tasks =
      (step flaggedAtSameHead (NewReport 400 aPassSame)).1.tasks := by
  decide +kernel

/-- The fact outliving its head breaks the rule. -/
theorem refutes : ¬ FlagRule outlives := by
  intro h
  obtain ⟨-, -, -, h1, h2, h3⟩ := fires
  have := (h flagged (NewReport 400 aPass) flagged_contract 0 h2).2
  rw [h3, h1] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.FlagOutlivesHead.copy_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_rule
/-- info: 'Workflow.Faults.FlagOutlivesHead.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.FlagOutlivesHead.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.FlagOutlivesHead.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.FlagOutlivesHead
