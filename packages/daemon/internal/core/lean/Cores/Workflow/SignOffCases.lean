import Cores.Workflow.SignOffRules

/-!
# The owner's sign-off: table cases (INFRA-6532 S4)

Kernel-checked runs of a whole `Settle` (`step s (NewSettle t)`) for the rule of [SignOffRules.lean](SignOffRules.lean),
the cases the Go note gives LEGION's Slices worker. Each fixture is task `a` of `L-7` on the default steps' line
(implementer 1, reviewer 2, the owner's acceptance 3, retro 4, merge 5), standing at its acceptance, on a plan that does
not attest, unless the case says otherwise.

- `moves_on`: signed off, the task moves to its retro, which is owed with the reviewer's report (the accepted step's),
  and the acceptance's run ends passed; the owner is told nothing.
- `beneath_refuses`, `resting_refuses`, `open_child_refuses`: each of the three holds on the acceptance refuses the
  sign-off: the `Settle` changes nothing.
- `repeat_changes_nothing`: a second `Settle` after the move changes nothing: the sign-off of place 3 is no longer read.
- `unsigned_stays`: with no sign-off, nothing moves.
- `lingering_stays`: in a tree that lingers, nothing moves.
- `last_step_done`: an acceptance that is the last place of a line with no retro and no merge leaves the task done.
- `held_stays`: a task held at its acceptance is left.
- `acceptance_first_moves`: an acceptance that is the task's first step moves the task on, with no report.
- `join_waiting_refused`: a sign-off while the task's join waits is refused SIGNOFF_JOIN_WAITING before the holds and
  before the head check.
- `attesting_held`: on an attesting plan the pass moves the task as every move on moves it; on the default steps' line
  the move reads the merge's gate, which nothing opens, so the task waits for its attestation at its acceptance.
- `attesting_moves`: on an attesting plan whose line holds no merge, the pass moves the task on to its retro.
- `attesting_moves_silently`: on an attesting plan, the attestation settle moves the task signed off at its acceptance
  and tells no phase-finished notice of the sign-off (LEGION, 2026-12-16).
-/

namespace Workflow

namespace SignOffCases

open SignOffRules

/-- The handoff the retro is owed with: the reviewer's report at place 2, under the review word. -/
def reviewHandoff : Handoff :=
  { word := "review", version := 1, role := Reviewer, session := "s-r", head := "h1", verdict := "",
    summary := "approved", body := "{\"head\":\"h1\"}" }

/-- Signed off, task `a` moves on to its retro (place 4), owed to the implementer with the reviewer's report at entry 1;
the acceptance's run (place 3) ends passed; no notice is told. -/
theorem moves_on :
    let out := step signedState (NewSettle 300)
    (out.1.tasks.getD 0 default).«at» = 4 ∧ (out.1.tasks.getD 0 default).state = TaskRunning ∧
    out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (out.2.getD 0 default).owe.place = 4 ∧ (out.2.getD 0 default).owe.role = Implementer ∧
    (out.2.getD 0 default).owe.claim = "i" ∧ (out.2.getD 0 default).owe.entry = 1 ∧
    (out.2.getD 0 default).owe.report = reviewHandoff ∧
    (out.2.getD 2 default).step.place = 3 ∧ (out.2.getD 2 default).step.role = Architect ∧
    (out.2.getD 2 default).step.result = ResultPassed := by
  decide +kernel

/-- An issue beneath `L-7` still in the workflow refuses the sign-off: nothing changes. -/
theorem beneath_refuses : step beneathState (NewSettle 300) = (beneathState, []) := by decide +kernel

/-- A root resting on `L-7`'s approval refuses the sign-off: nothing changes. -/
theorem resting_refuses : step restingState (NewSettle 300) = (restingState, []) := by decide +kernel

/-- An open Dispatch child refuses the sign-off: nothing changes. -/
theorem open_child_refuses : step openChildState (NewSettle 300) = (openChildState, []) := by decide +kernel

/-- After the move, a second `Settle` changes nothing: the task stands at its retro, and the sign-off of place 3, still
in the record, is no longer read. -/
theorem repeat_changes_nothing :
    let out := (step signedState (NewSettle 300)).1
    step out (NewSettle 400) = (out, []) := by
  decide +kernel

/-- With no sign-off, the acceptance's row holds no completion: nothing moves. -/
def unsignedState : State := { signedState with rows := [reviewRow] }

theorem unsigned_stays : step unsignedState (NewSettle 300) = (unsignedState, []) := by decide +kernel

/-- In a tree that lingers, nothing moves. -/
def lingeringState : State := { signedState with lingers := true }

theorem lingering_stays : step lingeringState (NewSettle 300) = (lingeringState, []) := by decide +kernel

/-- A line whose last place is the owner's acceptance, with no retro and no merge. -/
def lastState : State := { signedState with
  tasks := [{ (default : Task) with id := "a", «at» := 3, state := TaskRunning, line := defaultLine.take 3 }] }

/-- Signed off at the last place of its line, the task is done there, and only the acceptance's run ends. -/
theorem last_step_done :
    let out := step lastState (NewSettle 300)
    (out.1.tasks.getD 0 default).«at» = 3 ∧ (out.1.tasks.getD 0 default).state = TaskDone ∧
    out.2.map (·.kind) = [EffectEndStep] ∧ (out.2.getD 0 default).step.result = ResultPassed := by
  decide +kernel

/-- Task `a` held at its acceptance. -/
def heldState : State := { signedState with
  tasks := [{ (default : Task) with id := "a", «at» := 3, state := TaskHeld, line := defaultLine }] }

theorem held_stays : step heldState (NewSettle 300) = (heldState, []) := by decide +kernel

/-- An acceptance with no step before it: the line starts at the acceptance. -/
def firstState : State := { signedState with
  tasks := [{ (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := defaultLine.drop 2 }],
  rows := [{ signOffRow with place := 1 }] }

/-- An acceptance that is the task's first step accepts no step's report (`TestASignOffOfAnAcceptanceFirstTaskMovesIt
OnWithNoReport`, step_signoff_test.go): the sign-off moves the task on to its retro (place 2), tells no notice, and the
start it owes carries no report and the accepted place 0. -/
theorem acceptance_first_moves :
    let out := step firstState (NewSettle 300)
    (out.1.tasks.getD 0 default).«at» = 2 ∧ out.2.all (·.kind != EffectNotice) = true ∧
    out.2.any (fun f => f.kind == EffectOweTask && f.owe.task == "a" && decide (f.owe.report = default) &&
      f.owe.accepted == 0) = true := by
  decide +kernel

/-- Task `a` at its acceptance, its step waiting for the join of its needs, with an issue beneath `L-7` still in the
workflow and no sign-off yet. -/
def joinWaitingState : State := { beneathState with
  tasks := [{ (default : Task) with id := "a", «at» := 3, state := TaskRunning, wait := WaitJoin, line := defaultLine }],
  rows := signedState.rows.take 1 }

/-- A sign-off while the join waits is refused SIGNOFF_JOIN_WAITING before the hold of the issue beneath and before the
head check, so a sign-off naming the stale commit `stale` is refused for the join alone, changing nothing but the
effect counter (`TestASignOffWhileTheJoinWaitsIsRefused`, step_signoff_test.go); its control: the same task with no
wait and no issue beneath is signed off, naming `h1`, the head its acceptance passes (`reviewRow`'s commit). -/
theorem join_waiting_refused :
    let out := step joinWaitingState (NewSignOff 300 "a" "stale")
    out.2.map (·.refuse.code) = ["SIGNOFF_JOIN_WAITING"] ∧ out.1.tasks = joinWaitingState.tasks ∧
      out.1.rows = joinWaitingState.rows ∧
      (step { joinWaitingState with
          tasks := joinWaitingState.tasks.map ({ · with wait := "" }), beneath := [] } (NewSignOff 300 "a" "h1")).2.all
        (·.kind != EffectRefuse) = true := by
  decide +kernel

/-- On an attesting plan the pass moves the task signed off as every move on moves it (the review of
cybermonklabs/legion#11047, M1): on the default steps' line the acceptance is its last step and the line merges, so
the move reads the merge's gate, which nothing opens; the task waits for its attestation at its acceptance, and its
acceptance's run ends passed. -/
theorem attesting_held :
    let out := settleSignOffs attestingAt
    (out.s.tasks.getD 0 default).«at» = 3 ∧ (out.s.tasks.getD 0 default).wait = WaitAttestation ∧
    out.effects.any (fun f => f.kind == EffectEndStep && f.step.place == 3 && f.step.result == ResultPassed) =
      true := by
  decide +kernel

/-- An attesting plan whose line holds no merge (implementer, reviewer, the acceptance, retro): `a` signed off at its
acceptance with no wait. -/
def attestingNoMerge : State := { attestingState with
  tasks := [{ (default : Task) with id := "a", «at» := 3, state := TaskRunning, line := defaultLine.take 4 }] }

/-- With no merge's gate to read, the pass moves the task on to its retro and tells no phase-finished notice. -/
theorem attesting_moves :
    let out := settleSignOffs { s := attestingNoMerge, effects := [], «at» := 300 }
    (out.s.tasks.getD 0 default).«at» = 4 ∧ out.effects.all (·.kind != EffectNotice) = true := by
  decide +kernel

/-- An attesting plan: `a` waits for attestation at its acceptance, signed off, on a line with no merge (implementer,
reviewer, the acceptance, retro), so no merge gate holds its move. -/
def attestingSigned : State := { signedState with
  attests := true,
  tasks := [{ (default : Task) with
              id := "a", «at» := 3, state := TaskRunning, wait := WaitAttestation, line := defaultLine.take 4 }] }

/-- On an attesting plan, the attestation settle moves the task signed off at its acceptance to its retro, its
acceptance's run ended passed, and tells no phase-finished notice of the sign-off (`noticeFor`, engine.go:4802-4803;
LEGION, 2026-12-16). -/
theorem attesting_moves_silently :
    let out := step attestingSigned (NewSettle 300)
    (out.1.tasks.getD 0 default).«at» = 4 ∧ out.2.all (·.kind != EffectNotice) = true ∧
    out.2.any (fun f => f.kind == EffectEndStep && f.step.place == 3 && f.step.result == ResultPassed) = true := by
  decide +kernel

/-- info: 'Workflow.SignOffCases.moves_on' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves_on
/-- info: 'Workflow.SignOffCases.beneath_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms beneath_refuses
/-- info: 'Workflow.SignOffCases.resting_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resting_refuses
/-- info: 'Workflow.SignOffCases.open_child_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_child_refuses
/-- info: 'Workflow.SignOffCases.repeat_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repeat_changes_nothing
/-- info: 'Workflow.SignOffCases.unsigned_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unsigned_stays
/-- info: 'Workflow.SignOffCases.lingering_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lingering_stays
/-- info: 'Workflow.SignOffCases.last_step_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms last_step_done
/-- info: 'Workflow.SignOffCases.held_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_stays
/-- info: 'Workflow.SignOffCases.acceptance_first_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acceptance_first_moves
/-- info: 'Workflow.SignOffCases.join_waiting_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_waiting_refused
/-- info: 'Workflow.SignOffCases.attesting_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_held
/-- info: 'Workflow.SignOffCases.attesting_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_moves
/-- info: 'Workflow.SignOffCases.attesting_moves_silently' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_moves_silently

end SignOffCases

end Workflow
