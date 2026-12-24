import Engine.Proofs.R9BDrain.FinalAbort
import Engine.Proofs.R9BDrain.ReaderIdle
import Engine.Proofs.R9.WorkerNudgeFrame
import Engine.Proofs.R9ADelivery.FirstFence

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- The last restored generation cannot stay forever with its stale reader.
Find the first actual departure and prove that its successor exposes the
same open work and admitted native start responsibility. -/
theorem finalRestorationExposesOwedArchitect (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (daemon : DaemonService r) (limits : Limits) (config : ∀ k, (r.state k).native.limits = some limits)
    (abort reader stamp generation id : Nat) (owed : OwedRecord) (res : Admission.Reservation) (ticket : StartClock)
    (initial : CutoverRunAt (r.state (abort+1)) owed.key generation res)
    (owned : RuleRunner.nativeDeciderOwns (r.state (abort+1)).native.drain (timed (r.state (abort+1))) owed.key)
    (era : ((r.state (abort+1)).native.drain.ledger (timed (r.state (abort+1))) owed.key.issue).epoch = generation)
    (paid : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (abort+1))).grantReplies res.id = some (.committed grant))
    (read : (world (r.state (abort+1))).currentArchitect owed.key reader)
    (known : (timed (r.state (abort+1))).starts reader = some ticket)
    (ticketKey : ticket.key = owed.key) (ticketRole : ticket.role = .architect)
    (queued : ((r.state (abort+1)).native.drain.rows owed.key.issue).effects (.start, reader) = some ⟨reader, .start, .a2, stamp⟩)
    (stale : stamp < generation)
    (quietWork : ∀ k > abort, (timed (r.state k)).current owed.key ∧
      (world (r.state k)).dispatch.obligations id = some owed ∧
      (world (r.state k)).dispatch.decided id = none ∧ ¬ (world (r.state k)).openPersonWait owed.key)
    (finalDrain : ∀ k > abort, ∀ target, ¬ IssueFenceAt r owed.key.issue generation k .a2 target) :
    ∃ j > abort,
      (∀ t, abort < t → t ≤ j → CutoverRunAt (r.state t) owed.key generation res ∧
        ((r.state t).native.drain.ledger (timed (r.state t)) owed.key.issue).epoch = generation) ∧
      DutyOpen (r.state j) owed.key (.work id) ∧ ArchitectOwed (r.state j) owed.key := by
  have active (k : Nat) (after : abort < k) := R9ADelivery.nativeOwnerThroughFenceFreeInterval r (config 0)
    (abort+1) k owed.key (by omega) owned (fun t a _ => (quietWork t (by omega)).1)
    (fun j a _ target fence => finalDrain j (by omega) target (by simpa only [era] using fence))
  have admission (k : Nat) (after : abort < k) :
      res ∈ (fleet (r.state k)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state k)).grantReplies res.id = some (.committed grant)) := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le (show abort+1 ≤ k by omega)
    clear after
    induction d with
    | zero => exact ⟨initial.2.1, paid⟩
    | succ d prior =>
      exact R9.currentAdmittedReservationStays r boot (abort+1+d) owed.key res
        (quietWork (abort+1+d) (by omega)).1 initial.2.2 prior.1 prior.2
  have loss : ∃ j > abort, ¬ (world (r.state j)).currentArchitect owed.key reader := by
    apply Classical.byContradiction
    intro never
    have still (j : Nat) (after : abort < j) : (world (r.state j)).currentArchitect owed.key reader :=
      Classical.byContradiction fun lost => never ⟨j, after, lost⟩
    obtain ⟨k, after, selected, _⟩ := finalAbortRetiresExactReader r daemon limits config abort reader stamp generation owed.key
      ticket ticketKey ticketRole stale (fun j later _ => ⟨(active j later).1, (active j later).2.trans era, still j later,
        R9A.startTicketPersists r (abort+1) reader ticket known j (by omega),
        R9.queuedEffectPersists r (abort+1) owed.key.issue (.start, reader) _ queued j (by omega)⟩)
    have step := r.nativeStepAt k _ selected (by intro _ no; cases no)
    have ended := (step.runningRetirementFrame (still k after).2 rfl).1
    have clash := Option.some.inj (ended.symm.trans (still (k+1) (by omega)).2)
    cases clash
  obtain ⟨bound, after, lost⟩ := loss
  obtain ⟨j, later, _, missing, first⟩ := R9BSilent.firstWitness
    (fun k => ¬ (world (r.state k)).currentArchitect owed.key reader) (abort+1) bound ⟨bound, after, Nat.le_refl _, lost⟩
  have beforeLoss : abort+1 < j := by
    apply Classical.byContradiction
    intro bad
    have same : j = abort+1 := by omega
    exact missing (same.symm ▸ read)
  have idle : ¬ LiveOrReplacing (world (r.state j)) owed.key := by
    have prior := Classical.byContradiction fun gone => first (j-1) (by omega) (by omega) gone
    have successor : (j-1)+1 = j := by omega
    exact successor ▸ readerLossMakesIdle r input boot limits (config 0) (j-1) reader owed.key prior (successor.symm ▸ missing)
  obtain ⟨run, stored, noDecision, noWait⟩ := quietWork j (by omega)
  obtain ⟨row, visible, same, running⟩ := run
  obtain ⟨held, commitment⟩ := admission j (by omega)
  refine ⟨j, by omega, ?_, ⟨owed, stored, rfl, noDecision⟩,
    ⟨⟨row, res, held, initial.2.2, visible, same.symm, running, noWait, commitment⟩, idle, (active j (by omega)).1⟩⟩
  intro t past _
  obtain ⟨owner, sameEpoch⟩ := active t past
  obtain ⟨row, found, keyed, _, _, stamp⟩ := owner
  exact ⟨⟨⟨row, found, keyed.symm, stamp.symm.trans (sameEpoch.trans era)⟩, (admission t past).1, initial.2.2⟩,
    sameEpoch.trans era⟩

#print axioms finalRestorationExposesOwedArchitect

end Engine.V7.Contracts.Proofs.R9BDrain
