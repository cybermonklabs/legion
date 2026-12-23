import Engine.Proofs.R9.WakeDischarge

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev label (issue : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait issue)))

/-- On the live-reader branch, the actual wake leaves an open duty, an idle
choice backed by the same handled answer, or an exact terminal envelope
already pending. This is a poststate classification, not a change to WakeProgress. -/
theorem exactWakeLiveReader (r : Runner Original) (n m : Nat) (key : EscalationKey) (ask : Nat)
    (wake : ExactNativeWake r n m key ask) (later : n ≤ m) (limits : Limits)
    (configured : (r.state m).native.limits = some limits) (reader : SessionId)
    (live : (world (r.state (m + 1))).currentArchitect key reader) :
    (∃ duty, DutyOpen (r.state (m + 1)) key duty) ∨
    (∃ owed since, (r.state m).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state m)).dispatch.decided owed ≠ none ∧ (r.state (m + 1)).native.choice.candidate key since) ∨
    (∃ id req, (fleet (r.state (m + 1))).finalRequests id = some req ∧ req.key = key ∧
      (fleet (r.state (m + 1))).finalReplies id = none) := by
  obtain ⟨seen, registered, _, cleared, held, _, owed, debt, keyOfDebt, history⟩ := wake
  by_cases openDuty : ∃ duty, DutyOpen (r.state (m + 1)) key duty
  · exact Or.inl openDuty
  by_cases pending : ∃ id req, (fleet (r.state (m + 1))).finalRequests id = some req ∧
      req.key = key ∧ (fleet (r.state (m + 1))).finalReplies id = none
  · exact Or.inr (Or.inr pending)
  apply Or.inr
  apply Or.inl
  have atPre := history m later (Nat.le_succ m)
  have atPost := history (m + 1) (Nat.le_trans later (Nat.le_succ m)) (Nat.le_refl _)
  have dispatch := (selectedWakeKeepsDebtAndReader r m key.issue seen).2.1
  have decided : (world (r.state m)).dispatch.decided owed ≠ none := by
    intro absent
    have nextAbsent : (world (r.state (m + 1))).dispatch.decided owed = none := by rw [dispatch]; exact absent
    exact openDuty ⟨.work owed, debt, atPost.2, keyOfDebt, nextAbsent⟩
  have wasCurrent : (timed (r.state m)).current key := by
    obtain ⟨_, _, _, _, _, current⟩ := registered
    exact current
  have remains : (timed (r.state (m + 1))).current key := by
    obtain ⟨row, found, exactKey, active⟩ := wasCurrent
    exact ⟨row, by change (world (r.state (m + 1))).dispatch.issues key.issue = some row
                   rw [dispatch]; exact found, exactKey, active⟩
  have idle : NativeChoice.idleScope (timed (r.state (m + 1))) key := by
    refine ⟨remains, held, ?_, ?_, ?_⟩
    · intro _ _ actual _
      change (world (r.state (m + 1))).daemon.personWaits key.issue = some _ at actual
      rw [cleared] at actual
      cases actual
    · intro id req sent belongs missing
      exact pending ⟨id, req, sent, belongs, missing⟩
    · intro duty debt
      cases duty with
      | work id => exact openDuty ⟨.work id, debt⟩
      | refusal id => exact openDuty ⟨.refusal id, debt⟩
      | parent id => exact openDuty ⟨.parent id, debt⟩
  obtain ⟨since, candidate⟩ := selectedWakeCapturesIdleChoice r m key ask seen limits configured registered
    ⟨idle, reader, live⟩
  exact ⟨owed, since, atPre.1, decided, candidate⟩

#print axioms exactWakeLiveReader

/-- If the wake leaves no running or pending architect, the same occupied
reservation and native owner still owe a new architect. -/
theorem exactWakeOwesArchitect (r : Runner Original) (n m : Nat) (key : EscalationKey) (ask : Nat)
    (wake : ExactNativeWake r n m key ask) (limits : Limits)
    (configured : (r.state m).native.limits = some limits)
    (noArchitect : ¬ LiveOrReplacing (world (r.state (m + 1))) key) :
    ArchitectOwed (r.state (m + 1)) key := by
  obtain ⟨seen, waiting, _, cleared, held, _⟩ := wake
  have owns := selectedWakeKeepsOwnership r m key ask seen limits configured waiting
  have dispatch := (selectedWakeKeepsDebtAndReader r m key.issue seen).2.1
  obtain ⟨_, _, _, _, _, current⟩ := waiting
  obtain ⟨row, known, belongs, active⟩ := current
  have found : (world (r.state (m + 1))).dispatch.issues key.issue = some row := by
    rw [dispatch]
    exact known
  have noWait : ¬ (world (r.state (m + 1))).openPersonWait key := by
    rintro ⟨_, _, registered, _⟩
    rw [cleared] at registered
    cases registered
  obtain ⟨res, reserved, exactKey, admitted⟩ := held
  exact ⟨⟨row, res, reserved, exactKey, found, belongs.symm, active, noWait, admitted⟩, noArchitect, owns⟩

#print axioms exactWakeOwesArchitect

/-- An exact terminal envelope pending at the wake successor calls the
existing terminal service for that request ID, not a later terminal request
for the same issue. Refusal retains its typed next duty if the run remains. -/
theorem terminalEnvelopeAtWakeSettles (r : Runner Original) (terminal : r9C r) (m id : Nat)
    (req : TerminalRequest) (pending : (fleet (r.state (m + 1))).finalRequests id = some req)
    (unanswered : (fleet (r.state (m + 1))).finalReplies id = none) :
    ∃ k > m, Seen r k (.base (.terminal (.answer id))) ∧
      (fleet (r.state k)).finalRequests id = some req ∧ (fleet (r.state k)).finalReplies id = none ∧
      ((fleet (r.state (k + 1))).finalReplies id = some .committed ∧ TerminalEffect req (world (r.state (k + 1))) ∨
       (fleet (r.state (k + 1))).finalReplies id = some .refused ∧
        (fleet (r.state (k + 1))).refusalActs id = some req.key.issue ∧
        ((timed (r.state (k + 1))).current req.key →
          ∃ duty, (timed (r.state (k + 1))).refusalDuties (.terminal id) = some duty ∧ duty.key = req.key)) := by
  obtain ⟨k, later, taken, reqAt, openAt, onCommit, onRefuse⟩ := terminal.2 (m + 1) id req pending unanswered
  refine ⟨k, later, taken, reqAt, openAt, ?_⟩
  by_cases ready : req.ready (world (r.state k))
  · exact Or.inl (onCommit ready)
  · exact Or.inr (onRefuse ready)

#print axioms terminalEnvelopeAtWakeSettles

end Engine.V7.Contracts.Proofs.R9
