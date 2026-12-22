import Cores.Workflow.DoneKeptStep

/-!
# DoneEarly: on a plan that does not attest, a task made done before its last step, refuted by 7a(3)

7a(3) (`DoneKept.UnattestedDonePastLast`): on a plan that does not attest, a task is made done only past its last step.
The plant is `Workflow.step` except at one input, where it answers the copy's output with the task made done where it
stands: `early` is a plan that does not attest, its one task `a` at its implementation step, place 1 of 2 (a tester's
step follows), and `a`'s implementer completes. The copy moves `a` on to its tester's step, running (`copy_moves`);
the plant makes `a` done at place 1, which is not past its line (`fires`). `control` is the copy meeting the statement
over every event (`unattested_done_past_last`).
-/

namespace Workflow.Faults.DoneEarly

open Workflow DoneKept

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", type := TypeTesting }

/-- A plan that does not attest; `a` runs at its implementation step, place 1 of 2. -/
def early : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean", task := "a" },
    tasks := [{ (default : Task) with id := "a", line := [implStep, testStep], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }] }

/-- `a`'s implementer completes at `h2`. -/
def implDone : Event := NewReport 200
  { (default : Report) with
    key := "impl-1", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", body := "{}", record := "rec", version := 1, session := "s" }

theorem early_nodup : (early.tasks.map (·.id)).Nodup := by decide

theorem early_finalMergeLines : FinalMergeLines early := by
  intro t ht
  simp [early] at ht
  subst t
  refine ⟨by decide, ?_⟩
  intro k hk hm
  have hkt : k < 2 := hk
  have hk' : k = 0 ∨ k = 1 := by omega
  rcases hk' with rfl | rfl <;> exact absurd hm (by decide)

/-- The control: the copy meets the statement over every event. -/
theorem control : UnattestedDonePastLast step := unattested_done_past_last

/-- The copy's own answer moves `a` on to its tester's step, running. -/
theorem copy_moves :
    ((step early implDone).1.tasks.getD 0 default).«at» = 2 ∧
    ((step early implDone).1.tasks.getD 0 default).state = TaskRunning := by
  decide +kernel

/-- The plant's answer at `early`: the copy's, with `a` made done where it stands. -/
def earlyOut : State × List Effect :=
  let o := step early implDone
  ({ o.1 with tasks := o.1.tasks.set 0 { early.tasks.getD 0 default with state := TaskDone } }, o.2)

def doneEarly (s : State) (e : Event) : State × List Effect :=
  if s = early ∧ e = implDone then earlyOut else step s e

theorem at_early : doneEarly early implDone = earlyOut := by
  simp only [doneEarly, and_self, ↓reduceIte]

/-- The plant fires: on a plan that does not attest, `a`, running in the input, is done at place 1 of 2. -/
theorem fires :
    early.attests = false ∧ (earlyOut.1.tasks.getD 0 default) ∈ earlyOut.1.tasks ∧
    (earlyOut.1.tasks.getD 0 default).state = TaskDone ∧
    (∀ U ∈ early.tasks, U.id = (earlyOut.1.tasks.getD 0 default).id → U.state ≠ TaskDone) ∧
    ¬ PastLast (earlyOut.1.tasks.getD 0 default) := by
  decide +kernel

theorem refuted : ¬ UnattestedDonePastLast doneEarly := by
  intro h
  obtain ⟨ha, hmem, hd, hU, hn⟩ := fires
  exact hn (h early implDone early_nodup early_finalMergeLines ha _ (by rw [at_early]; exact hmem) hd hU)

/-- info: 'Workflow.Faults.DoneEarly.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.DoneEarly.copy_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_moves
/-- info: 'Workflow.Faults.DoneEarly.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.DoneEarly.refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refuted

end Workflow.Faults.DoneEarly
