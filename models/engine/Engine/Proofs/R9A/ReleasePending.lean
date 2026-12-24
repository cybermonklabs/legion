import Engine.Proofs.R9A.SentExitSettlement
import Engine.Proofs.Ownership.Release

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- While the release is active, a still-owed unsent ticket survives the
whole composed edge, including transport and replay. -/
theorem activeReleasePreservesOwedStart (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (n episode id : Nat) (ticket : StartClock)
    (active : (fleet (r.state n)).release = .active episode) (pending : PendingStart (r.state n) id ticket)
    (owed : ¬ StartNoLongerOwed r (project r input) n id ticket.key) :
    PendingStart (r.state (n+1)) id ticket := by
  have closed : ¬ (fleet (r.state n)).startsOpen := by
    rintro ⟨_, ready⟩
    cases active.symm.trans ready
  have noSend := ((Ownership.releaseSafe r).2 n episode active).1
  rcases pendingOrExactExit r n id ticket ⟨pending.1, pending.2.2⟩ with next | exits
  · refine ⟨next.1, ?_, next.2⟩
    cases sent : (timed (r.state (n+1))).sent id with
    | none => rfl
    | some token =>
      cases token
      obtain ⟨m, earlier, _, launch⟩ := startSendOrigin r boot (n+1) id ticket sent next.1
      by_cases same : m = n
      · subst m
        exact (noSend ⟨id, launch.1⟩).elim
      · have previous := sentBitPersists r (m+1) id launch.2.1 n (by omega)
        cases pending.2.1.symm.trans previous
  · obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    obtain ⟨settled, _⟩ := unsentPendingExactExitSettles r input boot causal configured n id ticket pending exits
    rcases settled with launch | ⟨invalid, _⟩ | ⟨opened, _⟩
    · exact (noSend ⟨id, launch.1⟩).elim
    · exact (owed invalid).elim
    · exact (closed opened).elim

#print axioms activeReleasePreservesOwedStart

end Engine.V7.Contracts.Proofs.R9A
