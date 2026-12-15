import Cores.Delivery.C5Triggers
import Cores.Delivery.Witnesses

namespace Delivery.Faults.ShownWrongAttempt

open Delivery Delivery.Witness

def stepF : StepFn := fun l s e =>
  step l s { e with noticeShown := { e.noticeShown with attempt := e.noticeShown.attempt - 1 } }

def shown : Event := { (default : Event) with
  kind := EventNoticeShown
  noticeShown := ⟨worker, 1, "N1", 2⟩ }

def carried : Effect :=
  { noticeCarriedEffect ⟨"N1", worker, 1, Core.deliveryNoticeSubject worker "N1", 1⟩ with id := 1 }

set_option maxRecDepth 100000 in
theorem refutes : ¬ CarriedMatchesAttempt stepF := by
  intro h
  have hcase := h defaults duplicateNoticeState.s shown carried
  revert hcase
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid : ¬ ∃ x ∈ (step defaults duplicateNoticeState.s shown).2, x.kind = EffectNoticeCarried := by
  decide +kernel

/-- info: 'Delivery.Faults.ShownWrongAttempt.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.ShownWrongAttempt.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.ShownWrongAttempt
