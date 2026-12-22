import Cores.Workflow.SignOffEvent
import Cores.Workflow.Faults.SignOffMutants

/-!
# Planted fault: a sign-off that moves its task while a hold holds the acceptance

`signOffMovesHeld` judges the sign-off without the holds and moves with the sign-off pass that reads no hold
(`Faults.SignOffMutants.pastHold`); it keeps the copy's head check of the commit the owner read (`signOffHeadJudged`)
and writes that commit into the acceptance's row, so the hold is the one thing it drops. Main refuses a sign-off while
an issue beneath is still in the workflow (SIGNOFF_CHILD_IN_WORKFLOW, `workflow/engine.go:3951-3958`), changing
nothing. `differs` shows the fault moves task `a` of `heldAccepting` out of its acceptance and emits no refusal, at
`h1`, the head its acceptance passes; `refutes` shows its step fails the refusal statement
(`SignOffEvent.SignOffRefusal`); `copy_meets` is the control.
-/

namespace Workflow.Faults.SignOffMovesHeld

open SignOffRules SignOffEvent

/-- The judgement with no hold read. -/
def judgedPastHold (s : State) (task : String) : String × String × Nat :=
  if issueStanding s == AwaitingChildren then
    (waitingOnChildren, signOffWaitingWords s.issue (waitOwner s) s.openChildren, 0)
  else
    match signOffTaskOf s task with
    | .error (code, words) => (code, words, 0)
    | .ok ti =>
      if (s.tasks.getD ti default).wait == WaitJoin then
        ("SIGNOFF_JOIN_WAITING", signOffJoinWaitingWords (s.tasks.getD ti default).id s.issue, ti)
      else ("", "", ti)

/-- The sign-off that reads no hold, then the copy's head check of the commit the owner read. -/
def signOffMovesHeld (s : State) (at_ : Core.Time) (task commit : String) : State × List Effect :=
  let j := signOffHeadJudged s commit (judgedPastHold s task)
  if j.1 != "" then refuse { s, effects := [], «at» := at_ } 409 j.1 j.2.1
  else
    let t := s.tasks.getD j.2.2 default
    let st := Faults.SignOffMutants.pastHold
      { s := { s with rows := putRow s.rows (signedOffRow s t at_ commit) }, effects := [], «at» := at_ }
    (st.s, st.effects)

def stepMovesHeld (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSignOff then signOffMovesHeld s e.«at» e.signOffTask e.signOffCommit else step s e

/-- Task `a` at its acceptance, not yet signed off, with an issue beneath `L-7` still in the workflow. -/
def heldAccepting : State := { beneathState with rows := [reviewRow] }

theorem differs :
    (step heldAccepting (NewSignOff 300 "" "h1")).2.map (·.refuse.code) = [signOffChildInWorkflow] ∧
    ((step heldAccepting (NewSignOff 300 "" "h1")).1.tasks.getD 0 default).«at» = 3 ∧
    ((stepMovesHeld heldAccepting (NewSignOff 300 "" "h1")).1.tasks.getD 0 default).state = TaskHeldForChildren ∧
    (stepMovesHeld heldAccepting (NewSignOff 300 "" "h1")).2.all (·.kind != EffectRefuse) = true := by
  decide +kernel

theorem refutes : ¬ SignOffRefusal stepMovesHeld := by
  intro h
  have hr := h heldAccepting (NewSignOff 300 "" "h1") _ _ rfl (by decide) (refused_of_judged (by decide +kernel))
  have hd := differs.2.2.2
  rw [hr] at hd
  exact absurd hd (by decide +kernel)

theorem copy_meets : SignOffRefusal step := signOff_refusal

/-- info: 'Workflow.Faults.SignOffMovesHeld.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.SignOffMovesHeld.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffMovesHeld.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.SignOffMovesHeld
