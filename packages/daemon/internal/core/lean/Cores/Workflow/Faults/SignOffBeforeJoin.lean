import Cores.Workflow.Faults.SignOffRefused

/-!
# SignOffBeforeJoin: the sign-off of a task that still waits for the join of its needs moves it

ClassifyJoinWait (origin/infra-6532/classify-join-wait 949fac16, `local/classify-join-wait.md`): with the Go of LEGION's
rule of 06:55:33Z (infra-6532/signoff-joined-head-go a83289d2) on #10082 6f689188, on a plan that does not attest, the
owner's sign-off of an acceptance-first task X that still waits for the join of its needs is taken and moves X out of
its join wait into merging, its joined head "": the join's row then finishes without acting, and the merger and the
retro start on a branch that never took X's need's work. LEGION ruled at 11:10:53Z: the sign-off is refused while the
task waits for the join of its needs.

- `signOffBefore`: the plant, a83289d2's sign-off: no refusal, the copy's move (`moveOn`) whatever the task waits for.
- `joinWaiting`: X needs `a`, its one step the owner's acceptance; on a plan that does not attest it stands at its
  acceptance, running, waiting for its first join (attempt 1), with no joined head.
- `plant_moves`: the plant moves X to its merge, its wait left behind and its joined head "".
  `copy_refuses`: the copy's sign-off refuses with the reason and leaves X waiting for its join at its acceptance.
- `refutes`: `SignOffRule` refuses the plant.
- `control`: once X's join landed (on a plan that attests, its joined head `jx`), the plant and the copy are the same
  sign-off, taken, and the copy's pass leaves `jx` as X's passed head, the merge's gate holding X for its attestation.
-/

namespace Workflow.Faults.SignOffBeforeJoin

open Workflow Workflow.SignOffJoined Workflow.Faults.SignOffRefused

/-- a83289d2's sign-off: no refusal at a task that waits for the join of its needs; the copy's move. -/
def signOffBefore (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : SignOffAnswer :=
  { refusal := none, st := moveOn x j c n w }

/-- X needs `a` and implements nothing; its one step is the owner's acceptance, then its merge. -/
def taskX (wait joined : String) : Task :=
  { (default : Task) with id := "x", line := [acceptStep, mergeStep], «at» := 1, state := TaskRunning,
                          needs := ["a"], wait, joinAttempt := 1, joinedHead := joined }

/-- X at its acceptance waiting for its first join, on a plan that does not attest. -/
def joinWaiting : Stepping :=
  { s := { (default : State) with issue := "L-208", generation := 1, owner := "L-1/architect", attests := false,
                                  tasks := [taskA, taskX WaitJoin ""] },
    effects := [], «at» := 300 }

/-- The plant moves X out of its join wait to its merge, with no joined head. -/
theorem plant_moves :
    (signOffBefore joinWaiting 1 default default default).refusal = none ∧
      ((signOffBefore joinWaiting 1 default default default).st.s.tasks.getD 1 default).«at» = 2 ∧
      ((signOffBefore joinWaiting 1 default default default).st.s.tasks.getD 1 default).wait = "" ∧
      ((signOffBefore joinWaiting 1 default default default).st.s.tasks.getD 1 default).joinedHead = "" := by
  refine ⟨rfl, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The copy refuses the sign-off with the reason, and X waits for its join at its acceptance. -/
theorem copy_refuses :
    (signOff joinWaiting 1 default default default).refusal = some (signOffJoinWaiting, joinWaitReason) ∧
      ((signOff joinWaiting 1 default default default).st.s.tasks.getD 1 default).«at» = 1 ∧
      ((signOff joinWaiting 1 default default default).st.s.tasks.getD 1 default).wait = WaitJoin := by
  obtain ⟨h1, h2⟩ := join_wait_refused joinWaiting 1 default default default (by decide +kernel)
  refine ⟨h1, ?_, ?_⟩ <;> rw [h2] <;> decide +kernel

/-- The rule refuses the plant: at X waiting for its join it asks the refusal, and the plant refuses nothing. -/
theorem refutes : ¬ SignOffRule signOffBefore := by
  intro h
  have h1 := (h.1 joinWaiting 1 default default default (by decide +kernel)).1
  have h0 : (signOffBefore joinWaiting 1 default default default).refusal = none := rfl
  rw [h0] at h1
  cases h1

/-- X once its join landed: on a plan that attests, no wait, its joined head `jx`, the sign-off's row naming no
commit. -/
def joined : Stepping :=
  { s := { (default : State) with issue := "L-208", generation := 1, owner := "L-1/architect", attests := true,
                                  tasks := [taskA, taskX "" "jx"],
                                  rows := [{ (default : Row) with task := "x", place := 1, role := Architect,
                                                                  completed := 300 }] },
    effects := [], «at» := 300 }

/-- **Control**: after the join the plant and the copy are the same sign-off, taken; the copy's pass leaves `jx` as X's
passed head, and the merge's gate holds X for its attestation. -/
theorem control :
    (∀ c n w, signOff joined 1 c n w = signOffBefore joined 1 c n w) ∧
      (signOff joined 1 default default default).refusal = none ∧
      ((passAttested joined 1).2.s.tasks.getD 1 default).passedHead = "jx" ∧
      (passAttested joined 1).1 = true := by
  refine ⟨fun c n w => ?_, ?_, ?_, ?_⟩
  · unfold signOff signOffBefore
    rw [if_neg (by decide +kernel)]
  · unfold signOff
    rw [if_neg (by decide +kernel)]
  · decide +kernel
  · decide +kernel

/-- info: 'Workflow.Faults.SignOffBeforeJoin.plant_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_moves
/-- info: 'Workflow.Faults.SignOffBeforeJoin.copy_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_refuses
/-- info: 'Workflow.Faults.SignOffBeforeJoin.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffBeforeJoin.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.SignOffBeforeJoin
