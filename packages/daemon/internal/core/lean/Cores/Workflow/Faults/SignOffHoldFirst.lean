import Cores.Workflow.SignOffEvent

/-!
# Planted fault: the sign-off's hold read before its task

`judgedHoldFirst` is `signOffJudged` with the hold read before the task: after the wait it reads the first hold on the
acceptance, then the task, then the task's wait for its join. Go reads the task first (`signOffJudged`,
`core/workflow/signoff.go`: `signOffTaskOf`, then the join, then `acceptanceHoldOf`), so a sign-off outside the
acceptance under an open child is refused SIGNOFF_OUTSIDE_ACCEPTING; this fault refuses it SIGNOFF_CHILD_OPEN. The
fault keeps the copy's head check after its judgement (`signOffHeadJudged`), so it differs from the copy in the order
of the holds alone. `differs` shows the two on `outsideHeld`; `refutes` shows the fault's step fails the refusal
statement (`SignOffEvent.SignOffRefusal`); `copy_meets` is the control.
-/

namespace Workflow.Faults.SignOffHoldFirst

open SignOffRules SignOffEvent

/-- The judgement with the hold read before the task. -/
def judgedHoldFirst (s : State) (task : String) : String × String × Nat :=
  if issueStanding s == AwaitingChildren then
    (waitingOnChildren, signOffWaitingWords s.issue (waitOwner s) s.openChildren, 0)
  else if (acceptanceHoldOf s).2.2 then
    ((acceptanceHoldOf s).1,
      signOffHoldWords (acceptanceHoldOf s).1 s.issue (acceptanceHoldOf s).2.1 (heldAcceptanceBack (s.tasks.getD 0 default)),
      0)
  else
    match signOffTaskOf s task with
    | .error (code, words) => (code, words, 0)
    | .ok ti =>
      if (s.tasks.getD ti default).wait == WaitJoin then
        ("SIGNOFF_JOIN_WAITING", signOffJoinWaitingWords (s.tasks.getD ti default).id s.issue, ti)
      else ("", "", ti)

/-- The copy's sign-off with that judgement, then the copy's head check of the commit the owner read. -/
def signOffHoldFirst (s : State) (at_ : Core.Time) (task commit : String) : State × List Effect :=
  let j := signOffHeadJudged s commit (judgedHoldFirst s task)
  if j.1 != "" then refuse { s, effects := [], «at» := at_ } 409 j.1 j.2.1
  else
    let t := s.tasks.getD j.2.2 default
    let st := settleAttestations
      { s := { s with rows := putRow s.rows (signedOffRow s t at_ commit) }, effects := [], «at» := at_ }
    (st.s, st.effects)

/-- The copy's step with that sign-off. -/
def stepHoldFirst (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSignOff then signOffHoldFirst s e.«at» e.signOffTask e.signOffCommit else step s e

/-- Task `a` stands at its reviewer's step (place 2), outside its acceptance, under an open Dispatch child. -/
def outsideHeld : State := { openChildState with
  tasks := [{ (default : Task) with id := "a", «at» := 2, state := TaskRunning, line := defaultLine }], rows := [reviewRow] }

/-- The sign-off names `h1`, the head `reviewRow` reports, so neither answer is a head refusal. -/
theorem differs :
    (step outsideHeld (NewSignOff 300 "" "h1")).2.map (·.refuse.code) = ["SIGNOFF_OUTSIDE_ACCEPTING"] ∧
    (stepHoldFirst outsideHeld (NewSignOff 300 "" "h1")).2.map (·.refuse.code) = [signOffChildOpen] := by
  decide +kernel

theorem refutes : ¬ SignOffRefusal stepHoldFirst := by
  intro h
  have hr := h outsideHeld (NewSignOff 300 "" "h1") _ _ rfl (by decide) (refused_of_judged (by decide +kernel))
  have hd := differs.2
  rw [hr] at hd
  exact absurd hd (by decide +kernel)

theorem copy_meets : SignOffRefusal step := signOff_refusal

/-- info: 'Workflow.Faults.SignOffHoldFirst.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.SignOffHoldFirst.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffHoldFirst.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.SignOffHoldFirst
