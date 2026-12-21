import Cores.Workflow.Proofs
import Cores.Workflow.C5Starts

/-!
# W-D4 (the acceptance worker's review, `infra-6532/accept-core` e1dda6a7): two more moves that forget another task's
held start, past the last place and into a terminal child wait

The worker's `Cores/AcceptCore/Workflow/AwaitMoveForgets.lean`, copied with its fixtures. In both cases task `a` waits
at reviewing for its reviewer, whom task `b` holds, under a held start (episode 1), and `b`'s reviewer's row approves
the pull request's head; `b`'s reviewer's valid passing report moves `b` on as the copy does, and the planted step
then empties `AgentWaiters`, emitting no moot. The worker proved each satisfied `ValidReportAdvances` and every
statement of `Transport.AllC5` as they stood.

1. `doneForgets`: `b`'s line is its reviewer's step alone, so the move makes `b` done.
2. `retroForgets`: `b`'s line is its reviewer's step then its retro, and an issue beneath the issue still has work,
   so the move saves `b`'s retro start on the issue's child wait.

CLOSED: `HeldStartsKept` (`C5Starts.lean`) refuses both (`refutes_done`, `refutes_retro`). `done_facts`,
`retro_facts`, `done_held_start_lost` and `retro_held_start_lost` are the worker's controls: the copy keeps `a`'s held
start, which later starts at its work point, and after the planted step the same work point does nothing.
-/

namespace AccWf.AwaitMoveForgetsClosed

open Workflow Workflow.Witness

def rb : Report := { reviewer with key := "Reviewer-b", task := "b" }
def e0 : Event := NewReport 300 rb

/-- The work point of `a`'s held start, after `b`'s report. -/
def startPointA : Event := NewWorkPoint 400 "start" "L-7/a/4/reviewer/agent-wait" 1

/-- `busy` after `a`'s tester's pass, with `b`'s reviewer's row approving the head. -/
def approvedAfter (busy : State) : State :=
  { (step busy (NewReport 200 (tester VerdictPass))).1 with
    rows := (step busy (NewReport 200 (tester VerdictPass))).1.rows ++
      [{ (default : Row) with task := "b", place := 1, role := Reviewer, decision := approved }] }

/-! ## 1. Past the last place -/

def sDone : State := approvedAfter busyReview

def doneForgets (s : State) (e : Event) : State × List Effect :=
  if s = sDone ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

/-- The worker's control: the report is valid and passes on a plan that does not attest and spends its key; `b` is
done; the copy keeps `a`'s held start. -/
theorem done_facts : Valid sDone rb ∧ Passing sDone 300 rb ∧ sDone.attests = false ∧
    (step sDone e0).1.applied ≠ sDone.applied ∧ sDone.agentWaiters.map (·.task) = ["a"] ∧
    (step sDone e0).1.agentWaiters = sDone.agentWaiters ∧ ((step sDone e0).1.tasks.getD 1 default).state = TaskDone ∧
    (step sDone e0).2.all (·.kind != EffectMoot) = true := by
  decide +kernel

theorem done_held_start_lost :
    (step (step sDone e0).1 startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (step sDone e0).1 startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (doneForgets sDone e0).1 startPointA = ((doneForgets sDone e0).1, []) := by
  decide +kernel

/-- CLOSED: `doneForgets` drops `a`'s held start, and none of its effects closes or moots that start. -/
theorem refutes_done : ¬ HeldStartsKept doneForgets :=
  not_heldStartsKept_of_empties (s := sDone) (e := e0) (by simp only [doneForgets, and_self, ↓reduceIte])
    (by unfold EndsStart; decide +kernel) (by decide +kernel) (by decide +kernel)

/-! ## 2. Into a terminal child wait -/

def busyRetro : State :=
  { at_ 3 with
    beneath := ["L-9"],
    tasks := (at_ 3).tasks ++
      [{ (default : Task) with
          id := "b", «at» := 1, state := TaskRunning,
          line := [stepOf Reviewing Reviewer "v", stepOf Retro Implementer "j"] }] }

def sRetro : State := approvedAfter busyRetro

def retroForgets (s : State) (e : Event) : State × List Effect :=
  if s = sRetro ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

/-- The worker's control: the report is valid and passes on a plan that does not attest and spends its key; `b`
waits for its children at its retro (place 2); the copy keeps `a`'s held start. -/
theorem retro_facts : Valid sRetro rb ∧ Passing sRetro 300 rb ∧ sRetro.attests = false ∧
    (step sRetro e0).1.applied ≠ sRetro.applied ∧ sRetro.agentWaiters.map (·.task) = ["a"] ∧
    (step sRetro e0).1.agentWaiters = sRetro.agentWaiters ∧
    ((step sRetro e0).1.tasks.getD 1 default).state = TaskAwaitingChildren ∧
    ((step sRetro e0).1.tasks.getD 1 default).«at» = 2 ∧
    (step sRetro e0).1.childrenWait.owner = "b" ∧
    (step sRetro e0).1.childrenWait.start = Retro ∧
    (step sRetro e0).1.childrenWait.children = ["L-9"] ∧
    (step sRetro e0).2.any (fun f => f.kind == EffectAwaitChildren && f.owe.task == "b" && f.owe.place == 2) = true ∧
    (step sRetro e0).2.all (·.kind != EffectMoot) = true := by
  decide +kernel

theorem retro_held_start_lost :
    (step (step sRetro e0).1 startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (step sRetro e0).1 startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (retroForgets sRetro e0).1 startPointA = ((retroForgets sRetro e0).1, []) := by
  decide +kernel

/-- CLOSED: `retroForgets` drops `a`'s held start, and none of its effects closes or moots that start. -/
theorem refutes_retro : ¬ HeldStartsKept retroForgets :=
  not_heldStartsKept_of_empties (s := sRetro) (e := e0) (by simp only [retroForgets, and_self, ↓reduceIte])
    (by unfold EndsStart; decide +kernel) (by decide +kernel) (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'AccWf.AwaitMoveForgetsClosed.done_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_facts
/--
info: 'AccWf.AwaitMoveForgetsClosed.done_held_start_lost' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms done_held_start_lost
/-- info: 'AccWf.AwaitMoveForgetsClosed.refutes_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_done
/-- info: 'AccWf.AwaitMoveForgetsClosed.retro_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_facts
/--
info: 'AccWf.AwaitMoveForgetsClosed.retro_held_start_lost' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms retro_held_start_lost
/-- info: 'AccWf.AwaitMoveForgetsClosed.refutes_retro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_retro

end AccWf.AwaitMoveForgetsClosed
