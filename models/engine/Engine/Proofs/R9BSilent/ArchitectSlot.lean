import Engine.Proofs.R9.WakeRegistrationOrigin
import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.LaunchFrame
import Engine.Proofs.Outbox.IssueBasis
import Engine.Proofs.R9.WakeCurrentFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem currentArchitectStartOrigin (r : Runner Original) (boot : Boots r)
    (n id : Nat) (key : EscalationKey)
    (reader : (world (r.state n)).currentArchitect key id) : ∃ start < n, Seen r start (.start key id) := by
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
  exact ⟨atStart, prior, launched⟩

/-- Same-key entitlement refers to a run that was active at the reader's
actual launch. A terminal change cannot keep that old run key. -/
theorem nativeSilentReaderHasCurrentRun (r : Runner Original) (boot : Boots r)
    (n id : Nat) (key : EscalationKey) (reader : NativeSilentArchitect (r.state n) key id) :
    (timed (r.state n)).current key := by
  obtain ⟨atStart, lower, launched⟩ := currentArchitectStartOrigin r boot n id key reader.1
  obtain ⟨_, wanted, _⟩ := R9A.architectLaunchWrites r atStart id key launched
  obtain ⟨row, _, _, _, seen, sameRun, active, _, _⟩ := wanted
  have initial : (timed (r.state atStart)).current key := ⟨row, seen, sameRun.symm, active⟩
  have frame : ∀ offset, (timed (r.state (atStart + offset))).current key ∨
      ∃ row, (world (r.state (atStart + offset))).dispatch.issues key.issue = some row ∧
        key.epoch < row.row.basis.epoch := by
    intro offset
    induction offset with
    | zero => exact Or.inl initial
    | succ k prior =>
      rcases prior with before | ⟨other, found, earlier⟩
      · exact R9.currentOrLaterRunEpoch r (atStart+k) key before
      · obtain ⟨next, seen, orders⟩ := Outbox.issueRunEpochAdvances r (atStart+k) key.issue other found
          (atStart+k+1) (Nat.le_succ _)
        exact Or.inr ⟨next, seen, Nat.lt_of_lt_of_le earlier orders⟩
  obtain ⟨offset, atOffset⟩ := Nat.exists_eq_add_of_le (Nat.le_of_lt lower)
  have outcome := frame offset
  rw [← atOffset] at outcome
  rcases outcome with current | ⟨stale, visible, older⟩
  · exact current
  · obtain ⟨owned, durable, same, _, _, _⟩ := reader.2.1
    have eq := Option.some.inj (visible.symm.trans durable)
    subst stale
    exact (Nat.ne_of_lt older (congrArg EscalationKey.epoch same)).elim

/-- A current architect's actual start came from an admitted reservation.
An active continuation of the same run cannot discard that reservation. -/
theorem currentArchitectHasAdmittedSlot (r : Runner Original) (boot : Boots r)
    (n id : Nat) (key : EscalationKey) (active : (timed (r.state n)).current key)
    (reader : (world (r.state n)).currentArchitect key id) : (fleet (r.state n)).hasAdmittedSlot key := by
  obtain ⟨atStart, prior, launched⟩ := currentArchitectStartOrigin r boot n id key reader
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
#print axioms nativeSilentReaderHasCurrentRun

end Engine.V7.Contracts.Proofs.R9BSilent
