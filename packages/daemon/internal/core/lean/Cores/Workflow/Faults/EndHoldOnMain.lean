import Cores.Workflow.HeldCompletion
import Cores.Workflow.MergedFailureStandsStep

/-!
# EndHoldOnMain: the hold's end as a refusal of a task on main, and a guarantee that excepts it

d9287261's `endHold` refused and entered again a held task whose own pull request a person merged to main at another
head than the held commit (CutoverCopy's conflict): the task, on main, stays at its place with its count of returns
raised. The other answer to the conflict keeps that step and weakens `MergedNeverBack` to except a hold's end. LEGION
ruled at 2026-12-18 20:12Z that `MergedNeverBack` stands unweakened and such a hold ends as work on main.

`endsOnMain` is `Workflow.step` except at `HeldCompletion.Cases.onMainHeld` and #42's merge to main at `h7`, where it
answers as d9287261's step did (`PullRequestRules.refused`). `ExceptEndHold` is `MergedNeverBack` excepting a pull
request event answered so. `excepting_admits` shows the weakened guarantee holds of the plant over every state and
event; `refutes` shows `MergedNeverBack` itself does not: the plant sends back a task whose work is on main (its count of
returns raised, `NoneSentBack`).

`controls`: the copy's answer at the same state and event sends back nothing and moves `a` on, and the state meets the
rows' contract, so the instrument reads the state it should.
-/

namespace Workflow.Faults.EndHoldOnMain

open Workflow Workflow.Witness Workflow.MergedNeverBack HeldCompletion HeldCompletion.Cases

/-- #42's merge to main at `h7`. -/
def event : Event := merged "h7" false

/-- d9287261's answer at `onMainHeld` and `event`: the hold's end as a refusal. -/
def refusedOut : State × List Effect :=
  PullRequestRules.refused onMainHeld 300 event.pullRequest 0 (onMainHeld.tasks.getD 0 default)
    (PullRequestRules.implementerRow onMainHeld (onMainHeld.tasks.getD 0 default))

def endsOnMain (s : State) (e : Event) : State × List Effect :=
  if s = onMainHeld ∧ e = event then refusedOut else step s e

theorem endsOnMain_at : endsOnMain onMainHeld event = refusedOut := by
  simp only [endsOnMain, and_self, ↓reduceIte]

/-- `MergedNeverBack` excepting a pull request event answered with a hold's end as a refusal. -/
def ExceptEndHold (f : State → Event → State × List Effect) : Prop :=
  ∀ s e, Rows.Contract s →
    MergedNeverBack s e (f s e) ∨
      ∃ (t : Core.Time) (p : PullRequestEvent) (ti : Nat), e = NewPullRequest t p ∧
        f s e = PullRequestRules.refused s t p ti (s.tasks.getD ti default)
          (PullRequestRules.implementerRow s (s.tasks.getD ti default))

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance

instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance

/-- The facts: `onMainHeld` meets the rows' contract, and the plant's answer there sends back task `a`, which is on main
(its count of returns raised). -/
theorem facts : Rows.Contract onMainHeld ∧ ¬ NoneSentBack onMainHeld refusedOut := by
  decide +kernel

/-- The weakened guarantee holds of the plant: at the conflict it answers with a hold's end as a refusal, elsewhere as
the copy, which meets `MergedNeverBack`. -/
theorem excepting_admits : ExceptEndHold endsOnMain := by
  intro s e hc
  by_cases h : s = onMainHeld ∧ e = event
  · obtain ⟨rfl, rfl⟩ := h
    exact Or.inr ⟨300, event.pullRequest, 0, rfl, endsOnMain_at⟩
  · left
    have he : endsOnMain s e = step s e := by simp only [endsOnMain, h, ↓reduceIte]
    rw [he]
    exact step_merged_never_back s e hc

/-- `MergedNeverBack`, unweakened, refutes the plant. -/
theorem refutes : ¬ StepMergedNeverBack endsOnMain := by
  intro h
  obtain ⟨hc, hno⟩ := facts
  have h1 := (h onMainHeld event hc).1
  rw [endsOnMain_at] at h1
  exact hno h1

/-- The controls: the copy's answer at `onMainHeld` and `event` sends back nothing and moves `a` on to place 3, its count
of returns kept. -/
theorem controls :
    NoneSentBack onMainHeld (step onMainHeld event) ∧
      (step onMainHeld event).1.tasks.map (fun u => (u.«at», u.pass)) =
        onMainHeld.tasks.map (fun u => (u.«at» + 1, u.pass)) := by
  decide +kernel

/-- info: 'Workflow.Faults.EndHoldOnMain.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.EndHoldOnMain.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.EndHoldOnMain.excepting_admits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms excepting_admits
/-- info: 'Workflow.Faults.EndHoldOnMain.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.EndHoldOnMain
