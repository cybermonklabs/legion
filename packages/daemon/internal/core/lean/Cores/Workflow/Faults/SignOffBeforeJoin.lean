import Cores.Workflow.SignOffEvent
import Cores.Workflow.Faults.SignOffRefused

/-!
# SignOffBeforeJoin: the sign-off of a task that still waits for the join of its needs is taken

ClassifyJoinWait (origin/infra-6532/classify-join-wait 949fac16, `local/classify-join-wait.md`): with the Go of LEGION's
rule of 06:55:33Z (infra-6532/signoff-joined-head-go a83289d2) on #10082 6f689188, on a plan that does not attest, the
owner's sign-off of an acceptance-first task X that still waits for the join of its needs is taken, and X leaves its
join wait on a branch that never took X's need's work. LEGION ruled at 11:10:53Z: the sign-off is refused while the
task waits for the join of its needs. The core holds that rule in its judgement (`signOffJudged`, Step.lean; Go's
`signOffJudged`, `core/workflow/signoff.go`): SIGNOFF_JOIN_WAITING after the task is found and before the holds, so no
sign-off mark is written.

- `judgedBefore`, `signOffBefore`, `stepBefore`: the plant, the core's sign-off with the join wait not read (a83289d2's
  sign-off): taken whatever the task waits for.
- `joinWaiting`: X needs `a`, its one step the owner's acceptance; on a plan that does not attest it stands at its
  acceptance, running, waiting for its first join (attempt 1), with no joined head.
- `plant_takes`: the plant takes the sign-off: no refusal, and the acceptance's row completes (the sign-off mark).
  `copy_refuses`: the copy refuses SIGNOFF_JOIN_WAITING and changes neither X nor the rows.
- `refutes`: the refusal statement (`SignOffEvent.SignOffRefusal`) refuses the plant.
- `control`: once X's join landed (on a plan that attests, its joined head `jx`), the plant and the copy are the same
  sign-off, taken; X's pass records `jx` as its passed head, and the attestation settle after the pass asks X's join
  again, since that record leaves its join no longer current (INFRA-6532 S4).
-/

namespace Workflow.Faults.SignOffBeforeJoin

open Workflow Workflow.SignOffEvent Workflow.Faults.SignOffRefused

/-- The core's judgement with the join wait not read. -/
def judgedBefore (s : State) (task : String) : String × String × Nat :=
  if issueStanding s == AwaitingChildren then
    (waitingOnChildren, signOffWaitingWords s.issue (waitOwner s) s.openChildren, 0)
  else
    match signOffTaskOf s task with
    | .error (code, words) => (code, words, 0)
    | .ok ti =>
      if (acceptanceHoldOf s).2.2 then
        ((acceptanceHoldOf s).1,
          signOffHoldWords (acceptanceHoldOf s).1 s.issue (acceptanceHoldOf s).2.1 (heldAcceptanceBack (s.tasks.getD ti default)),
          ti)
      else ("", "", ti)

/-- The core's sign-off with that judgement. -/
def signOffBefore (s : State) (at_ : Core.Time) (task : String) : State × List Effect :=
  let j := judgedBefore s task
  if j.1 != "" then refuse { s, effects := [], «at» := at_ } 409 j.1 j.2.1
  else
    let t := s.tasks.getD j.2.2 default
    let st := settleSignOffsToRest
      { s := { s with rows := putRow s.rows (signedOffRow s t at_) }, effects := [], «at» := at_ }
    (st.s, st.effects)

/-- The copy's step with that sign-off. -/
def stepBefore (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSignOff then signOffBefore s e.«at» e.signOffTask else step s e

/-- X needs `a` and implements nothing; its one step is the owner's acceptance, then its merge. -/
def taskX (wait joined : String) : Task :=
  { (default : Task) with id := "x", line := [acceptStep, mergeStep], «at» := 1, state := TaskRunning,
                          needs := ["a"], wait, joinAttempt := 1, joinedHead := joined }

/-- X at its acceptance waiting for its first join, on a plan that does not attest. -/
def joinWaiting : State :=
  { (default : State) with issue := "L-208", generation := 1, owner := "L-1/architect", attests := false,
                           tasks := [taskA, taskX WaitJoin ""] }

/-- The plant takes the sign-off while X waits for its join: no refusal, and X's acceptance row completes. -/
theorem plant_takes :
    (stepBefore joinWaiting (NewSignOff 300 "x")).2.all (·.kind != EffectRefuse) = true ∧
      (rowAt (stepBefore joinWaiting (NewSignOff 300 "x")).1.rows "x" 1 Architect).completed = 300 := by
  decide +kernel

/-- The copy refuses SIGNOFF_JOIN_WAITING and changes neither X nor the rows. -/
theorem copy_refuses :
    (step joinWaiting (NewSignOff 300 "x")).2.map (·.refuse.code) = ["SIGNOFF_JOIN_WAITING"] ∧
      (step joinWaiting (NewSignOff 300 "x")).1.tasks = joinWaiting.tasks ∧
      (step joinWaiting (NewSignOff 300 "x")).1.rows = joinWaiting.rows := by
  decide +kernel

/-- The refusal statement refuses the plant: at X waiting for its join it asks the refusal, and the plant refuses
nothing. -/
theorem refutes : ¬ SignOffRefusal stepBefore := by
  intro h
  have hr := h joinWaiting (NewSignOff 300 "x") _ _ rfl (by decide) (refused_of_judged (by decide +kernel))
  have hd := plant_takes.1
  rw [hr] at hd
  exact absurd hd (by decide +kernel)

/-- X once its join landed: on a plan that attests, no wait, its joined head `jx`. -/
def joined : State :=
  { (default : State) with issue := "L-208", generation := 1, owner := "L-1/architect", attests := true,
                           tasks := [taskA, taskX "" "jx"] }

/-- **Control**: after the join the plant and the copy are the same sign-off, taken; X's pass records `jx` as its
passed head, and the attestation settle after the pass joins X again at its first attesting place (INFRA-6532 S4): the
sign-off records the accepted step's head as X's joined head, which leaves its join no longer current, and the sign-offs
run to rest ask it again (`settleSignOffsToRest`, Go's at 812d36f2). -/
theorem control :
    stepBefore joined (NewSignOff 300 "x") = step joined (NewSignOff 300 "x") ∧
      (step joined (NewSignOff 300 "x")).2.all (·.kind != EffectRefuse) = true ∧
      ((step joined (NewSignOff 300 "x")).1.tasks.getD 1 default).passedHead = "jx" ∧
      ((step joined (NewSignOff 300 "x")).1.tasks.getD 1 default).wait = WaitJoin ∧
      ((step joined (NewSignOff 300 "x")).1.tasks.getD 1 default).pass = 1 := by
  decide +kernel

/-- info: 'Workflow.Faults.SignOffBeforeJoin.plant_takes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_takes
/-- info: 'Workflow.Faults.SignOffBeforeJoin.copy_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_refuses
/-- info: 'Workflow.Faults.SignOffBeforeJoin.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffBeforeJoin.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.SignOffBeforeJoin
