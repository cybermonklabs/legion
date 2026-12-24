import Engine.Proofs.R9.PersonWake
import Engine.Proofs.R9.WakeSelected
import Engine.Proofs.R9.WaitAnswerFrame
import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.R9.OutboxMode
import Engine.Proofs.R9.QuietReplay

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeEvent (issue : IssueId) : TimedFleet.Event :=
  .base (.engine (.engine (.wakePersonWait issue)))

/-- A registration cannot stay forever once its exact admitted wake has
joint availability. Fairness schedules a genuine wake of that ask. Quiet
cuts are derived from actual urgent handling, not an additional premise. -/
theorem jointlyAvailableWakeEndsRegistration (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (n : Nat) (key : EscalationKey) (ask : Nat)
    (answered : (world (r.state n)).dispatch.personAnswers ask = some ())
    (slot : (fleet (r.state n)).hasAdmittedSlot key)
    (available : JointWakeAvailability r n key ask) :
    WakeResponsibilityEnds r n key ask ∨ ∃ m ≥ n, ¬ RegisteredWait (r.state m) key ask := by
  by_cases exits : WakeResponsibilityEnds r n key ask
  · exact Or.inl exits
  · apply Or.inr
    apply Classical.byContradiction
    intro noEnd
    have wait (m : Nat) (later : n ≤ m) : RegisteredWait (r.state m) key ask := by
      apply Classical.byContradiction
      intro missing
      exact noEnd ⟨m, later, missing⟩
    have initial : (r.state 0).native.limits = some input.limits := by
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
      exact configured
    have configured (m : Nat) := (r.configurationIsImmutable m).trans initial
    have answers := configuredAnswerPersists r n ask input.limits configured answered
    obtain ⟨res, inSlots, belongs, admitted⟩ := slot
    have mode := bootedOutboxMode r boot (.grant res.id res) n
      (Outbox.heldReservationHasCanonicalGrant r boot n res inSlots)
    have reservation (m : Nat) (later : n ≤ m) : res ∈ (fleet (r.state m)).occupied ∧
        (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state m)).grantReplies res.id = some (.committed grant)) := by
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
      clear later
      induction k with
      | zero => exact ⟨inSlots, admitted⟩
      | succ k ih =>
        have since : n ≤ n + k := Nat.le_add_right ..
        obtain ⟨_, _, _, _, _, current⟩ := wait (n + k) since
        exact currentAdmittedReservationStays r boot (n + k) key res current belongs ih.1 ih.2
    have same (m : Nat) (later : n ≤ m) : SameWakeRegistration r n m key ask res :=
      ⟨belongs, fun j lo _ => ⟨wait j lo, (reservation j lo).1⟩⟩
    have runnable (k : Nat) (later : n ≤ k) : ∃ m ≥ k, WakeRunnable r n m key ask := by
      obtain ⟨m, enough, quiet⟩ := nextQuietSample r input.limits k configured
      have past := Nat.le_trans later enough
      have heldAt := reservation m past
      refine ⟨m, enough, past, ⟨res, same m past⟩, answers m past,
        ⟨res, heldAt.1, belongs, heldAt.2⟩, quiet, ?_⟩
      exact fun j since _ handoff => exits ⟨j, since, Or.inr handoff⟩
    obtain ⟨m, later, _, selected⟩ := daemon.1 (wakeEvent key.issue) trivial n (by
      intro k lower
      obtain ⟨m, after, run, owns, connected⟩ := available n (Nat.le_refl _) runnable k lower
      obtain ⟨past, _, responded, heldAt, quiet, _⟩ := run
      obtain ⟨event, output, label, edge, priority, _⟩ := wakeEnabledAtRegisteredWait (r.state m) key ask
        (wait m past) responded heldAt owns quiet (modeFramePersists r n mode m past) connected
      have pinned : r.policy m = Original := by simp [Runner.policy]
      exact ⟨m, after, event, output, label, pinned.symm ▸ edge, pinned.symm ▸ priority⟩)
    obtain ⟨_, _, _, _, before, _⟩ := wait m later
    obtain ⟨_, _, cleared, _, _⟩ := selectedWakeFrame r m key.issue ask selected before
    obtain ⟨_, _, _, _, stillWaiting, _⟩ := wait (m + 1) (Nat.le_trans later (Nat.le_succ m))
    rw [cleared] at stillWaiting
    cases stillWaiting

/-- The actual wake closes the already accepted episode, not a later reuse
of the same numeric ask. The original answer debt remains recorded. -/
theorem exactWakeAtSelected (r : Runner Original) (n m : Nat) (key : EscalationKey) (ask : Nat)
    (past : n ≤ m) (seen : Seen r m (wakeEvent key.issue))
    (responded : (world (r.state m)).dispatch.personAnswers ask = some ())
    (res : Admission.Reservation) (episode : SameWakeRegistration r n m key ask res)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state m)).grantReplies res.id = some (.committed grant))
    (owed : Nat) (record : OwedRecord) (sameRun : record.key = key)
    (debt : ∀ j, n ≤ j → j ≤ m → (r.state j).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state j)).dispatch.obligations owed = some record) : ExactNativeWake r n m key ask := by
  have ⟨waiting, inSlots⟩ := episode.2 m past (Nat.le_refl _)
  have ⟨_, _, _, _, registered, _⟩ := waiting
  obtain ⟨_, _, cleared, occupied, replies⟩ := selectedWakeFrame r m key.issue ask seen registered
  have kept : res ∈ (fleet (r.state (m + 1))).occupied := occupied.symm ▸ inSlots
  refine ⟨seen, waiting, responded, cleared, ⟨res, kept, episode.1, replies.symm ▸ admitted⟩,
    ⟨res, episode, kept⟩, owed, record, sameRun, ?_⟩
  intro j lo hi
  by_cases before : j ≤ m
  · exact debt j lo before
  · have atEnd : j = m + 1 := by omega
    subst j
    have original := debt m past (Nat.le_refl _)
    obtain ⟨sources, dispatch, _, _, _⟩ := selectedWakeKeepsDebtAndReader r m key.issue seen
    exact ⟨by rw [sources]; exact original.1, by rw [dispatch]; exact original.2⟩

/-- The first disappearance bounds a continuous episode. In particular,
a later re-registration with the same ID cannot serve as this witness. -/
theorem firstRegistrationEnd (r : Runner Original) (n keyCut : Nat) (key : EscalationKey) (ask : Nat)
    (started : RegisteredWait (r.state n) key ask) (since : n ≤ keyCut)
    (absent : ¬ RegisteredWait (r.state keyCut) key ask) :
    ∃ m ≥ n, (∀ j, n ≤ j → j ≤ m → RegisteredWait (r.state j) key ask) ∧
      ¬ RegisteredWait (r.state (m + 1)) key ask := by
  let ended := ∃ m ≥ n, (∀ j, n ≤ j → j ≤ m → RegisteredWait (r.state j) key ask) ∧
    ¬ RegisteredWait (r.state (m + 1)) key ask
  have splitAt (offset : Nat) :
      (∀ j, n ≤ j → j ≤ n + offset → RegisteredWait (r.state j) key ask) ∨ ended := by
    induction offset with
    | zero =>
      refine Or.inl fun j lower upper => ?_
      have same : j = n := by omega
      subst j
      exact started
    | succ k ih =>
      rcases ih with kept | done
      · by_cases current : RegisteredWait (r.state (n + k + 1)) key ask
        · refine Or.inl fun j lower upper => ?_
          by_cases earlier : j ≤ n + k
          · exact kept j lower earlier
          · have edge : j = n + k + 1 := by omega
            subst j
            exact current
        · exact Or.inr ⟨n + k, Nat.le_add_right .., kept, current⟩
      · exact Or.inr done
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le since
  exact (splitAt offset).resolve_left (fun all => absent (all _ since (Nat.le_refl _)))

#print axioms firstRegistrationEnd
#print axioms jointlyAvailableWakeEndsRegistration
#print axioms exactWakeAtSelected

end Engine.V7.Contracts.Proofs.R9
