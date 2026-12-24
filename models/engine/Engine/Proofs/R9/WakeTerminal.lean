import Engine.Proofs.R9.WakeLiveReader
import Engine.Proofs.R9.TerminalOriginFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The same pending envelope was authorized at its actual submission.
Authorization to commit is rechecked at Dispatch's actual answer cut. -/
theorem pendingTerminalCountsAtWake (r : Runner Original) (boot : Boots r) (terminal : r9C r)
    (n : Nat) (key : EscalationKey) (current : (timed (r.state n)).current key)
    (id : Nat) (req : TerminalRequest) (belongs : req.key = key)
    (pending : (fleet (r.state n)).finalRequests id = some req)
    (unanswered : (fleet (r.state n)).finalReplies id = none) : WakePendingTerminal r n key := by
  obtain ⟨author, earlier, submission, written⟩ := terminalRequestHasActualOrigin r boot n id req pending
  obtain ⟨original, _, authorized, exactWrite⟩ := terminalSubmissionOrigin r author id submission
  have same := Option.some.inj (exactWrite.symm.trans written)
  subst original
  obtain ⟨answer, later, selected, present, empty, committed, refused⟩ := terminal.2 n id req pending unanswered
  refine ⟨current, id, req, pending, belongs, unanswered, ⟨author, earlier, submission, authorized, written⟩,
    answer, later, selected, present, empty, ?_⟩
  by_cases ready : req.ready (world (r.state answer))
  · exact Or.inl ⟨ready, committed ready⟩
  · obtain ⟨reply, correlated, next⟩ := refused ready
    exact Or.inr ⟨ready, reply, belongs ▸ correlated, fun still => belongs ▸ next (belongs.symm ▸ still)⟩

/-- An exact wake that leaves a live reader establishes one of the actual
reader, idle-choice or terminal arms of the approved successor contract. -/
theorem exactWakeWithLiveReaderProgress (r : Runner Original) (boot : Boots r) (terminal : r9C r)
    (n m : Nat) (key : EscalationKey) (ask : Nat) (wake : ExactNativeWake r n m key ask) (later : n ≤ m)
    (limits : Limits) (configured : (r.state m).native.limits = some limits) (reader : SessionId)
    (live : (world (r.state (m + 1))).currentArchitect key reader) :
    (∃ attempt id, (world (r.state (m + 1))).currentArchitect key attempt ∧ DutyOpen (r.state (m + 1)) key id) ∨
    (∃ attempt owed since, (world (r.state (m + 1))).currentArchitect key attempt ∧
      (r.state m).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state m)).dispatch.decided owed ≠ none ∧ (r.state (m + 1)).native.choice.candidate key since) ∨
    WakePendingTerminal r (m + 1) key := by
  rcases exactWakeLiveReader r n m key ask wake later limits configured reader live with h | h | h
  · obtain ⟨id, openDuty⟩ := h
    exact Or.inl ⟨reader, id, live, openDuty⟩
  · obtain ⟨owed, since, source, decided, choice⟩ := h
    exact Or.inr (Or.inl ⟨reader, owed, since, live, source, decided, choice⟩)
  · obtain ⟨id, req, pending, belongs, unanswered⟩ := h
    have dispatch := (selectedWakeKeepsDebtAndReader r m key.issue wake.1).2.1
    have before : (timed (r.state m)).current key := by
      obtain ⟨_, _, _, _, _, current⟩ := wake.2.1
      exact current
    obtain ⟨row, found, same, active⟩ := before
    have after : (timed (r.state (m + 1))).current key := by
      refine ⟨row, ?_, same, active⟩
      change (world (r.state (m + 1))).dispatch.issues key.issue = some row
      rw [dispatch]
      exact found
    exact Or.inr (Or.inr (pendingTerminalCountsAtWake r boot terminal (m + 1) key after id req belongs pending unanswered))

#print axioms pendingTerminalCountsAtWake
#print axioms exactWakeWithLiveReaderProgress

end Engine.V7.Contracts.Proofs.R9
