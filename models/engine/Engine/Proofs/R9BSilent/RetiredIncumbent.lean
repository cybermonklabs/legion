import Engine.Proofs.R9BSilent.AbortRetirement
import Engine.Proofs.R9ADelivery.AttemptVacancy
import Engine.Proofs.R9ADelivery.RegisteredWait

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A selected retirement of the old reader exposes the vacancy on the
same native run, as opposed to treating the old reader as a new start. -/
theorem retiredIncumbentOwesOrWaits (r : Runner Original) (boot : Boots r)
    (n attempt : Nat) (key : EscalationKey)
    (selected : r.event n = .retireOlder attempt)
    (reader : (world (r.state n)).currentArchitect key attempt)
    (present : (timed (r.state (n+1))).current key)
    (held : (fleet (r.state (n+1))).hasAdmittedSlot key)
    (owned : RuleRunner.nativeDeciderOwns (r.state (n+1)).native.drain (timed (r.state (n+1))) key) :
    ArchitectOwed (r.state (n+1)) key ∨
    ∃ ask, RegisteredWait (r.state (n+1)) key ask ∧ (world (r.state (n+1))).dispatch.personAnswers ask = none := by
  have ended : (world (r.state (n+1))).daemon.attempts attempt = some ⟨key, .architect, .ended⟩ := by
    have actual := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
    obtain ⟨_, old, _, recorded, _, _, _, written⟩ := actual.retireOlderEffect
    have equal := Option.some.inj (recorded.symm.trans reader.2)
    subst old
    change (r.state (n+1)).fleet.fleet.engine.world.daemon.attempts attempt = _
    rw [written]
    exact (NativeTiming.retireOlderExactly _ _ _).1
  have vacancy := R9ADelivery.exactArchitectEndLeavesVacancy r boot n key attempt reader ended
  exact R9ADelivery.vacantNativeIssueOwesOrWaits r boot (n+1) key present held owned vacancy

#print axioms retiredIncumbentOwesOrWaits

end Engine.V7.Contracts.Proofs.R9BSilent
