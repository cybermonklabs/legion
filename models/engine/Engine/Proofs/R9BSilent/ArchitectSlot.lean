import Engine.Proofs.R9.WakeRegistrationOrigin
import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.LaunchFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A current architect's actual start came from an admitted reservation.
An active continuation of the same run cannot discard that reservation. -/
theorem currentArchitectHasAdmittedSlot (r : Runner Original) (boot : Boots r)
    (n id : Nat) (key : EscalationKey) (active : (timed (r.state n)).current key)
    (reader : (world (r.state n)).currentArchitect key id) : (fleet (r.state n)).hasAdmittedSlot key := by
  obtain ⟨ticket, known, sameKey, role⟩ := R9A.attemptTicketMatches r boot n id _ reader.2
  obtain ⟨atStart, prior, wrote⟩ := R9A.startTicketOrigin r boot n id ticket known
  have launched : Seen r atStart (.start key id) := by
    rcases R9A.startWrittenHasLabel r atStart id ticket wrote with architect | worker
    · change ticket.key = key at sameKey
      rwa [sameKey] at architect
    · obtain ⟨new, _⟩ := R9A.workerLaunchWrites r atStart id ticket.key worker
      have persists := R9A.startTicketPersists r (atStart + 1) id _ new n (Nat.succ_le_of_lt prior)
      have found := Option.some.inj (known.symm.trans persists)
      have wrong : ticket.role = .worker := congrArg StartClock.role found
      exact (by cases role.symm.trans wrong)
  obtain ⟨_, wanted, _⟩ := R9A.architectLaunchWrites r atStart id key launched
  obtain ⟨row, res, held, belongs, issue, sameRun, wasActive, _, admitted⟩ := wanted
  have currentAtStart : (timed (r.state atStart)).current key := ⟨row, issue, sameRun.symm, wasActive⟩
  have window := R9.sameCurrentAcross r atStart n key currentAtStart active
  have stays : ∀ k, atStart + k ≤ n →
      res ∈ (fleet (r.state (atStart + k))).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (atStart + k))).grantReplies res.id = some (.committed grant)) := by
    intro k
    induction k with
    | zero => exact fun _ => ⟨held, admitted⟩
    | succ k ih =>
      intro bound
      have earlier : atStart + k ≤ n := by omega
      have before := ih earlier
      exact R9.currentAdmittedReservationStays r boot (atStart + k) key res
        (window (atStart + k) (Nat.le_add_right ..) earlier) belongs before.1 before.2
  obtain ⟨k, index⟩ := Nat.exists_eq_add_of_le (Nat.le_of_lt prior)
  have later := stays k (by omega)
  rw [index]
  exact ⟨res, later.1, belongs, later.2⟩

#print axioms currentArchitectHasAdmittedSlot

end Engine.V7.Contracts.Proofs.R9BSilent
