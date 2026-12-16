import Cores.Workflow.SignOffRules

/-!
# The owner's sign-off on a plan that does not attest: table cases (INFRA-6532 S4)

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
- `held_stays`, `no_step_before_stays`: a task held at its acceptance, and an acceptance with no step before it, are
  left.
- `attesting_left`: on an attesting plan this pass moves nothing; a task there with no wait stays (today's engine path).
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

theorem no_step_before_stays : step firstState (NewSettle 300) = (firstState, []) := by decide +kernel

/-- On an attesting plan this pass moves nothing; the task, signed off with no wait, stays where it stands. -/
def attestingState : State := { signedState with attests := true }

theorem attesting_left :
    (settleSignOffs { s := attestingState, effects := [], «at» := 300 }).s = attestingState ∧
    (settleSignOffs { s := attestingState, effects := [], «at» := 300 }).effects = [] ∧
    ((step attestingState (NewSettle 300)).1.tasks.getD 0 default).«at» = 3 := by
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
/-- info: 'Workflow.SignOffCases.no_step_before_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_step_before_stays
/-- info: 'Workflow.SignOffCases.attesting_left' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_left
/-- info: 'Workflow.SignOffCases.attesting_moves_silently' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_moves_silently

end SignOffCases

end Workflow
