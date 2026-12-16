import Cores.Workflow.Witnesses.DoneInputs

/-!
# A failure that records no failed input leaves its task where it stands

Clause 24 of `valid_report_advances` (`EmptyFailedAttest → StaysAttest … failedReturnedEnd`) and the copy
(`returnAttested`, `failed.length == 0 → (true, st)`; Go's `attest.go` `returnAttested`, `len(failed) == 0`) answer
the failure of a task that implements nothing, at a step that attests inputs, where no failed input of the run's entry
and join attempt is on record: the run ends failed, returning nowhere, and the task stays at its place, running, with no
wait and nothing owed. The settle that follows rejoins it only where its join is no longer current.

These runs record what the copy does from there; they state no rule. `base` is W2's state (`Witnesses/DoneInputs`)
with each input's evidence from attempt 2 of `t`'s join, a later attempt than the failing run's, so `putAttestation`
keeps it and the failure records no failed input; the report's read makes `t`'s join current.

- `stays_with_done_inputs`: both inputs done. After the failure every `Settle`, the `SettleStart` of `t`'s place and a
  `Restart` change nothing and emit nothing, so no later event of these kinds moves `t`, returns it, runs its step
  again or makes it done.
- `moves_when_an_input_passes_at_a_new_head`: `c` back at work after the failure (as a return by another attester
  leaves it): a `Settle` changes nothing; once `c` passes again at a new head, the next `Settle` rejoins `t` at its
  tester, waiting for its join. Where `c` passes again at its old head, the `Settle` makes `c` done and leaves `t`
  where it stands.
-/

namespace Workflow.Witnesses.EmptyFailedStays

open Workflow Workflow.Witnesses.DoneInputs

/-- The pass of `input` by `t` at attempt 2 of its join, read at `t1`. -/
def laterPass (input head : String) : Attestation :=
  { (default : Attestation) with
    task := input, attester := "t", position := 1, entry := 1, attempt := 2,
    verdict := VerdictPass, sourceHead := head, readHead := "t1" }

/-- W2's state, `c` in `state`, with the later evidence of both inputs. -/
def base (state : TaskState) : State :=
  { integrationOverDone state with evidence := [laterPass "a" "a1", laterPass "c" "c1"] }

/-- `s` with task `id` changed by `f`. -/
def setTask (s : State) (id : String) (f : Task → Task) : State :=
  { s with tasks := s.tasks.map fun t => if t.id == id then f t else t }

/-- After the failure, both inputs done. -/
def afterDone : State := (step (base TaskDone) tEvent).1

/-- `t`'s failure with both inputs done is clause 24's case; it ends the run returning nowhere and leaves `t` at its
place, running, with no wait and nothing owed; then a `Settle`, the `SettleStart` of `t`'s place and a `Restart` each
return the same state and no effect. -/
theorem stays_with_done_inputs :
    Valid (base TaskDone) tReport ∧ ¬ LateReviewed (base TaskDone) tReport ∧ FailedAttest (base TaskDone) 200 tReport ∧
    EmptyFailedAttest (base TaskDone) 200 tReport ∧
    (step (base TaskDone) tEvent).2.map (·.kind) = [EffectEndStep] ∧
    ((step (base TaskDone) tEvent).2.getD 0 default).step.returnedTo = 0 ∧
    (taskIn afterDone "t").«at» = 1 ∧ (taskIn afterDone "t").state = TaskRunning ∧ (taskIn afterDone "t").wait = "" ∧
    afterDone.owed = [] ∧
    step afterDone (NewSettle 300) = (afterDone, []) ∧
    step afterDone (NewSettleStart 400 "t" 1) = (afterDone, []) ∧
    step afterDone (NewRestart 500) = (afterDone, []) := by
  decide +kernel

/-- After the failure, `c` passed and not done, then back at work at its implementation place. -/
def cAtWork : State :=
  setTask (step (base TaskPassed) tEvent).1 "c" fun c => { c with state := TaskRunning, «at» := 1, pass := 1 }

/-- `c` passed again at the new head `c2`. -/
def cNewHead : State :=
  setTask cAtWork "c" fun c =>
    { c with state := TaskPassed, passedHead := "c2", joinedHead := "c2", joinedInputs := [{ key := "head:c", head := "c2" }] }

/-- `c` passed again at its old head `c1`. -/
def cOldHead : State := setTask cAtWork "c" fun c => { c with state := TaskPassed }

/-- While `c` works a `Settle` changes nothing; once `c` passes at a new head the `Settle` rejoins `t`; once it passes at
its old head the `Settle` makes `c` done and leaves `t` where it stands. -/
theorem moves_when_an_input_passes_at_a_new_head :
    EmptyFailedAttest (base TaskPassed) 200 tReport ∧
    step cAtWork (NewSettle 300) = (cAtWork, []) ∧
    (taskIn (step cNewHead (NewSettle 400)).1 "t").wait = WaitJoin ∧
    (taskIn (step cNewHead (NewSettle 400)).1 "t").joinAttempt = 2 ∧
    (step cNewHead (NewSettle 400)).2.map (·.kind) = [EffectJoin] ∧
    (taskIn (step cOldHead (NewSettle 400)).1 "c").state = TaskDone ∧
    taskIn (step cOldHead (NewSettle 400)).1 "t" = taskIn cOldHead "t" ∧
    (step cOldHead (NewSettle 400)).2 = [] := by
  decide +kernel

/--
info: 'Workflow.Witnesses.EmptyFailedStays.stays_with_done_inputs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stays_with_done_inputs
/--
info: 'Workflow.Witnesses.EmptyFailedStays.moves_when_an_input_passes_at_a_new_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms moves_when_an_input_passes_at_a_new_head

end Workflow.Witnesses.EmptyFailedStays
