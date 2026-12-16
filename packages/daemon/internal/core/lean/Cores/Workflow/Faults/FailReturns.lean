import Cores.Workflow.SettleAttest

/-!
# FailReturns: a wrong fail, refuted by clause 8 of `valid_report_advances`

doc.go "To return": a fail returns its task to the place the report names, else to the first implementing step before
it, else to its own place, where its step runs again. The planted step below is `Workflow.step` except on one valid
failed report of a plan that does not attest, where it takes the copy's output and changes one task field:

- `returnsHere`: the tester's fail at `at_ 3` runs the test again, where the rule returns the task to its
  implementation at place 2 (`returns_here_refuted`).

`return_facts` is the control: the copy's own step does what the rule says on the same report.
-/

namespace Workflow.Faults.FailReturns

open Workflow Workflow.Witness SettleAttest

/-- `Workflow.step`, but on `(s0, e0)` the copy's output with its task at index 0 changed by `f`. -/
def plant (s0 : State) (e0 : Event) (f : Task → Task) (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then
    ({ (step s e).1 with tasks := (step s e).1.tasks.set 0 (f ((step s e).1.tasks.getD 0 default)) }, (step s e).2)
  else step s e

theorem plant_at {s0 : State} {e0 : Event} {f : Task → Task} :
    plant s0 e0 f s0 e0 =
      ({ (step s0 e0).1 with tasks := (step s0 e0).1.tasks.set 0 (f ((step s0 e0).1.tasks.getD 0 default)) },
        (step s0 e0).2) := by
  simp only [plant, and_self, ↓reduceIte]

/-! ## The work run again where an implementing step stands before it -/

def e2 : Event := NewReport 200 (tester VerdictFail)

def returnsHere : State → Event → State × List Effect := plant (at_ 3) e2 fun t => { t with «at» := 3 }

theorem return_facts :
    Valid (at_ 3) (tester VerdictFail) ∧ Failed (at_ 3) 200 (tester VerdictFail) ∧ (at_ 3).attests = false ∧
    Case.index (at_ 3) (tester VerdictFail) = 0 ∧ 0 < (taken0 (at_ 3) 200 (tester VerdictFail)).s.tasks.length ∧
    target (at_ 3) (tester VerdictFail) = 2 ∧
    ((step (at_ 3) e2).1.tasks.getD 0 default).«at» = 2 := by
  decide +kernel

theorem returns_here_refuted : ¬ ValidReportAdvances returnsHere := by
  intro h
  obtain ⟨hv, hf, ha, hidx, hlen, htarget, -⟩ := return_facts
  have hc := h.at (at_ 3) 200 (tester VerdictFail)
  unfold ValidReportAdvancesAt at hc
  rw [show returnsHere (at_ 3) (NewReport 200 (tester VerdictFail)) = _ from plant_at] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, c8, -⟩ := hc
  obtain ⟨-, hE⟩ := (c8 hv hf).1 ha
  unfold Returns Enters EntersFrom at hE
  rw [hidx] at hE
  have hat := entry_task_at hE hlen
  simp only [SettleFrame.getD_set_self (show 0 < (step (at_ 3) e2).1.tasks.length by decide +kernel)] at hat
  change (3 : Int64) = target (at_ 3) (tester VerdictFail) at hat
  rw [htarget] at hat
  exact absurd hat (by decide)

/-- info: 'Workflow.Faults.FailReturns.return_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_facts
/-- info: 'Workflow.Faults.FailReturns.returns_here_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returns_here_refuted

end Workflow.Faults.FailReturns
