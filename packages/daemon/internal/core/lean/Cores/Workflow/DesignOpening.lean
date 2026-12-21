namespace Workflow

set_option warningAsError true

/-- The exact copy of `workflow.DesignOpening`, returning `(open, firstOpen)`. -/
def designOpening (priorOpen workStarted approvalRequired approvedForFirstOpening : Bool) :
    Bool × Bool :=
  let firstOpen := (!priorOpen && workStarted) && (!approvalRequired || approvedForFirstOpening)
  (priorOpen || firstOpen, firstOpen)

theorem design_opening_transition (prior started required approved : Bool) :
    let (opened, first) := designOpening prior started required approved
    opened = (prior || first) ∧ (first = true ↔ prior = false ∧ opened = true) := by
  cases prior <;> cases started <;> cases required <;> cases approved <;> decide

theorem design_opening_stays_open (started required approved : Bool) :
    (designOpening true started required approved).1 = true := rfl

theorem design_opening_requires_start (prior started required approved : Bool) :
    (designOpening prior started required approved).2 = true → started = true := by
  cases prior <;> cases started <;> cases required <;> cases approved <;> decide

theorem design_opening_requires_approval (prior started approved : Bool) :
    (designOpening prior started true approved).2 = true → approved = true := by
  cases prior <;> cases started <;> cases approved <;> decide

structure DesignOpeningCall where
  workStarted : Bool
  approvalRequired : Bool
  approvedForFirstOpening : Bool

def DesignOpeningCall.ready (call : DesignOpeningCall) : Bool :=
  call.workStarted && (!call.approvalRequired || call.approvedForFirstOpening)

/-- Feed each call's open mark into the next call. -/
def designOpenAfter (prior : Bool) : List DesignOpeningCall → Bool
  | [] => prior
  | call :: rest => designOpenAfter
      (designOpening prior call.workStarted call.approvalRequired call.approvedForFirstOpening).1 rest

private theorem design_opening_open_step (prior : Bool) (call : DesignOpeningCall) :
    (designOpening prior call.workStarted call.approvalRequired call.approvedForFirstOpening).1 =
      (prior || call.ready) := by
  cases prior <;> rfl

theorem design_opening_standing (prior : Bool) (calls : List DesignOpeningCall) :
    designOpenAfter prior calls = (prior || calls.any DesignOpeningCall.ready) := by
  induction calls generalizing prior with
  | nil => cases prior <;> rfl
  | cons call rest ih =>
    change designOpenAfter
        (designOpening prior call.workStarted call.approvalRequired call.approvedForFirstOpening).1 rest =
      (prior || (call.ready || rest.any DesignOpeningCall.ready))
    rw [ih, design_opening_open_step]
    cases prior <;> rfl

/-- For every position in a trace starting closed, this call opens the mark exactly when it is
ready and no earlier call was ready. The result does not need the inputs to stay true once set. -/
theorem design_opening_first_ready (earlier : List DesignOpeningCall) (call : DesignOpeningCall) :
    (designOpening (designOpenAfter false earlier) call.workStarted call.approvalRequired
      call.approvedForFirstOpening).2 = (!(earlier.any DesignOpeningCall.ready) && call.ready) := by
  rw [design_opening_standing] <;> cases earlier.any DesignOpeningCall.ready <;> rfl

/-- Either order leaves the first call closed and opens on the second call, when both facts hold. -/
theorem design_opening_either_order :
    designOpening false true true false = (false, false) ∧
    designOpening false false true true = (false, false) ∧
    designOpening (designOpenAfter false [⟨true, true, false⟩]) true true true = (true, true) ∧
    designOpening (designOpenAfter false [⟨false, true, true⟩]) true true true = (true, true) :=
  ⟨rfl, rfl, rfl, rfl⟩

namespace DesignOpeningFaults

def draftCloses (prior started required approved : Bool) : Bool × Bool :=
  let first := (designOpening prior started required approved).2
  (first, first)

def ignoresApproval (prior started _required _approved : Bool) : Bool × Bool :=
  let first := !prior && started
  (prior || first, first)

def ignoresStart (prior _started required approved : Bool) : Bool × Bool :=
  let first := !prior && (!required || approved)
  (prior || first, first)

theorem draft_closes_refutes :
    ¬ ∀ started required approved, (draftCloses true started required approved).1 = true := by
  intro h
  exact Bool.noConfusion (h false true false)

theorem ignores_approval_refutes :
    ¬ ∀ prior started approved, (ignoresApproval prior started true approved).2 = true →
      approved = true := by
  intro h
  exact Bool.noConfusion (h false true false rfl)

theorem ignores_start_refutes :
    ¬ ∀ prior started required approved, (ignoresStart prior started required approved).2 = true →
      started = true := by
  intro h
  exact Bool.noConfusion (h false false true true rfl)

end DesignOpeningFaults

/-- info: 'Workflow.design_opening_transition' does not depend on any axioms -/
#guard_msgs in #print axioms design_opening_transition
/-- info: 'Workflow.design_opening_stays_open' does not depend on any axioms -/
#guard_msgs in #print axioms design_opening_stays_open
/-- info: 'Workflow.design_opening_requires_start' does not depend on any axioms -/
#guard_msgs in #print axioms design_opening_requires_start
/-- info: 'Workflow.design_opening_requires_approval' does not depend on any axioms -/
#guard_msgs in #print axioms design_opening_requires_approval
/-- info: 'Workflow.design_opening_standing' does not depend on any axioms -/
#guard_msgs in #print axioms design_opening_standing
/-- info: 'Workflow.design_opening_first_ready' does not depend on any axioms -/
#guard_msgs in #print axioms design_opening_first_ready
/-- info: 'Workflow.design_opening_either_order' does not depend on any axioms -/
#guard_msgs in #print axioms design_opening_either_order
/-- info: 'Workflow.DesignOpeningFaults.draft_closes_refutes' does not depend on any axioms -/
#guard_msgs in #print axioms DesignOpeningFaults.draft_closes_refutes
/-- info: 'Workflow.DesignOpeningFaults.ignores_approval_refutes' does not depend on any axioms -/
#guard_msgs in #print axioms DesignOpeningFaults.ignores_approval_refutes
/-- info: 'Workflow.DesignOpeningFaults.ignores_start_refutes' does not depend on any axioms -/
#guard_msgs in #print axioms DesignOpeningFaults.ignores_start_refutes

end Workflow
