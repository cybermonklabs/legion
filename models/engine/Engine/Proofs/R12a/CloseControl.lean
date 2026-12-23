import Engine.Proofs.R12a.CloseInputs
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.R9C

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet ReadyClose
/-- A handled refusal cannot satisfy R9C by pointing at a later reply
once the exact request's durable reply slot is already filled. -/
theorem forcedRefusalViolatesR9C {r : Runner { fleet := .refusesReadyClose }} {n : Nat}
    (submitted : (fleet (r.state n)).finalRequests 2 = some request)
    (unanswered : (fleet (r.state n)).finalReplies 2 = none)
    (ready : request.ready (world (r.state n)))
    (refused : (fleet (r.state (n + 1))).finalReplies 2 = some .refused)
    (durable : ∀ m > n, (fleet (r.state m)).finalReplies 2 ≠ none) :
    ¬ r9C r := by
  intro cert
  obtain ⟨m, after, _, _, stillPending, commits, _⟩ := cert.2 n 2 request submitted unanswered
  have same : m = n := by
    by_cases later : n < m
    · exact (durable m later stillPending).elim
    · omega
  subst m
  have conflict := refused.symm.trans (commits ready).1
  cases conflict

#print axioms forcedRefusalViolatesR9C

theorem originalForcedRefusalProperty : CertifiedOriginal Temporal (fun r _ => r9C r) := by
  intro r input boot causal fair
  exact R9.certifiedR9C r input boot causal ⟨fair.2.1, fair.2.2.1⟩

private theorem postAnswerState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (after : 15 ≤ n) :
    (closeRun merge bad).state n = answered merge bad ∨
    (closeRun merge bad).state n = closeAfterService merge bad ∨
      ∃ clock, (closeRun merge bad).state n = closeQuiet merge bad clock := by
  by_cases early : n ≤ 21
  · left
    rw [(closePrefixRead merge bad n (by omega)).1]
    have sample : n = (n - 15) + 15 := by omega
    rw [sample]
    simp [closeServicePrefix, closeTapeState, closeTapePick, show ¬ (n - 15) + 15 ≤ 8 by omega,
      show (n - 15) + 15 ≤ 21 by omega]
  · right
    by_cases service : n = 22
    · left
      subst n
      rfl
    · right
      refine ⟨quietStart bad + (n - 23), ?_⟩
      have sample : 23 + (n - 23) = n := by omega
      rw [← sample]
      simp [closeRun, closeTail]

private theorem closeDoesNotDecide (merge : OpaqueMerge.State) (bad : Bool) :
    FinalClose (closeRun merge bad) 14 root := by
  intro n later id decision _ recorded
  obtain still | still | ⟨clock, still⟩ := postAnswerState merge bad (n + 1) (by omega)
  all_goals rw [still] at recorded; cases bad <;> cases recorded

private theorem refusalPersists (merge : OpaqueMerge.State) (n : Nat) (later : 14 < n) :
    (fleet ((closeRun merge true).state n)).finalReplies 2 ≠ none := by
  obtain still | still | ⟨clock, still⟩ := postAnswerState merge true n later
  all_goals rw [still]; intro empty; cases empty

private theorem refusalNeverCloses (merge : OpaqueMerge.State) (n : Nat) (later : 14 ≤ n) :
    ¬ TerminalEffect request (world ((closeRun merge true).state n)) := by
  rintro ⟨x, found, closed, _⟩
  have row : (world ((closeRun merge true).state n)).dispatch.issues 0 = some verifiedRow := by
    by_cases earliest : n = 14
    · subst n
      rfl
    · obtain still | still | ⟨clock, still⟩ := postAnswerState merge true n (by omega)
      all_goals rw [still]; rfl
  have same : verifiedRow = x := Option.some.inj (row.symm.trans found)
  subst x
  cases closed

#print axioms closeDoesNotDecide
#print axioms refusalPersists
#print axioms refusalNeverCloses
private theorem closeSuffixSample (merge : OpaqueMerge.State) (bad : Bool) (m : Nat) (after : 23 ≤ m) :
    (closeRun merge bad).state m = closeQuiet merge bad (quietStart bad + (m - 23)) ∧
      (closeRun merge bad).sender m = settledSender bad 21 := by
  have same : 23 + (m - 23) = m := by omega
  have atState : (closeRun merge bad).state (23 + (m - 23)) =
      closeQuiet merge bad (quietStart bad + (m - 23)) :=
    (closeServicePrefix merge bad).joinStateAtTail (closeTail merge bad) rfl (by cases bad <;> rfl) rfl (m - 23)
  have atSender : (closeRun merge bad).sender (23 + (m - 23)) = settledSender bad 21 :=
    (closeServicePrefix merge bad).joinSenderAtTail (closeTail merge bad) rfl (by cases bad <;> rfl) rfl (m - 23)
  exact ⟨(congrArg (closeRun merge bad).state same.symm).trans atState,
    (congrArg (closeRun merge bad).sender same.symm).trans atSender⟩

private theorem closeTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (closeRun merge bad) := by
  let r := closeRun merge bad
  have stateAt (m : Nat) (late : 23 ≤ m) := (closeSuffixSample merge bad m late).1
  have policyAt (m : Nat) : r.policy m = rules bad := by
    simp [r, Runner.policy, closeRun, FairContinuation.Prefix.join]
  apply FairContinuation.temporalOfServices (attachment := R9.modeAttachmentFixed r)
  · intro part selects need first recurring
    obtain ⟨m, late, e, next, selected, step, priority⟩ :=
      recurring (max first 23) (Nat.le_max_left _ _)
    have after : 23 ≤ m := by omega
    rw [policyAt m, stateAt m after] at step priority
    exact (closeNoNativeOffer merge bad (quietStart bad + (m - 23)) need ⟨e, next, selected, step, priority⟩).elim
  · intro selects need first recurring
    obtain ⟨m, late, e, next, selected, step, _⟩ := recurring (max first 23) (Nat.le_max_left _ _)
    have after : 23 ≤ m := by omega
    rw [policyAt m, stateAt m after] at step
    rw [stateAt m after] at selected
    exact (closeNoScope merge bad (quietStart bad + (m - 23)) need selected step).elim
  · intro part action need first recurring
    obtain ⟨m, late, next, step, _⟩ := recurring (max first 23) (Nat.le_max_left _ _)
    obtain ⟨s, sender⟩ := closeSuffixSample merge bad m (by omega)
    rw [s, sender] at step
    exact (closeNoSender step).elim
  · intro duty attempt first recurring
    obtain ⟨m, late, ⟨next, f, train, step, _⟩, _⟩ := recurring (max first 23) (Nat.le_max_left _ _)
    rw [stateAt m (by omega)] at step
    exact (closeNoDuty step).elim
  · intro n deadline
    let m := 23 + max n deadline
    refine ⟨m, by dsimp [m]; omega, ?_⟩
    rw [stateAt m (by dsimp [m]; omega)]
    change deadline ≤ quietStart bad + (m - 23)
    dsimp [m]
    omega
  · intro n episode active _
    by_cases after : 23 ≤ n
    · rw [stateAt n after] at active
      cases bad <;> cases active
    · rw [(closePrefixRead merge bad n (by omega)).1] at active
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
      all_goals first | omega | (cases bad <;> cases active)

private theorem onlyCloseFault : SingleFault { fleet := .refusesReadyClose } := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro p listed
  simp only [List.mem_cons, List.not_mem_nil, or_false] at listed
  rcases listed with same | same | same | same | same | same | same | same |
    same | same | same | same | same | same | same <;>
    subst p <;> exact fun h => h rfl

private theorem sameCloseStates (merge : OpaqueMerge.State) (m : Nat) (before : m ≤ 14) :
    (closeRun merge false).state m = (closeRun merge true).state m ∧
    (closeRun merge false).sender m = (closeRun merge true).sender m := by
  obtain ⟨stateA, senderA⟩ := closePrefixRead merge false m (by omega)
  obtain ⟨stateB, senderB⟩ := closePrefixRead merge true m (by omega)
  have early : m ≤ 21 := by omega
  rw [stateA, senderA, stateB, senderB]
  simp only [closeServicePrefix, early, ite_true]
  exact ⟨closeTapeStateBeforeAnswer merge m before,
    (settledSenderBeforeReply false m (by omega)).trans (settledSenderBeforeReply true m (by omega)).symm⟩

private theorem sameCloseLabels (merge : OpaqueMerge.State) (m : Nat) (before : m < 14) :
    (closeRun merge false).owner m = (closeRun merge true).owner m ∧
    (closeRun merge false).event m = (closeRun merge true).event m ∧
    (closeRun merge false).senderEvent m = (closeRun merge true).senderEvent m := by
  rcases m with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | m
  all_goals first | omega | exact ⟨rfl, rfl, rfl⟩

private theorem closeReadyCut (merge : OpaqueMerge.State) (bad : Bool) :
    (fleet ((closeRun merge bad).state 14)).finalRequests 2 = some request ∧
    (fleet ((closeRun merge bad).state 14)).finalReplies 2 = none ∧
    request.ready (world ((closeRun merge bad).state 14)) ∧ FinalClose (closeRun merge bad) 14 root :=
  ⟨rfl, rfl, isReady merge, closeDoesNotDecide merge bad⟩

private theorem closeCommitsReadyRequest (merge : OpaqueMerge.State) :
    ∃ m ≥ 14, (fleet ((closeRun merge false).state (m + 1))).finalReplies 2 = some .committed ∧
      TerminalEffect request (world ((closeRun merge false).state (m + 1))) :=
  ⟨14, Nat.le_refl _, rfl, (configuredReadyCloseFork merge).2.2.2.2.1⟩

private theorem closeRefusesReadyRequest (merge : OpaqueMerge.State) :
    Seen (closeRun merge true) 14 (.base (.terminal (.answer 2))) ∧
    (fleet ((closeRun merge true).state (14 + 1))).finalReplies 2 = some .refused ∧
    ∀ m ≥ 14, ¬ TerminalEffect request (world ((closeRun merge true).state m)) :=
  ⟨rfl, rfl, refusalNeverCloses merge⟩

private theorem closeOriginalRun (merge : OpaqueMerge.State) : r9C (closeRun merge false) :=
  originalForcedRefusalProperty (closeRun merge false) (closeInput false) (closeBoot merge false)
    (closeCausal merge false) (closeTemporal merge false)

private theorem closeFaultyRun (merge : OpaqueMerge.State) : ¬ r9C (closeRun merge true) := by
  obtain ⟨submitted, unanswered, ready, _⟩ := closeReadyCut merge true
  exact forcedRefusalViolatesR9C submitted unanswered ready (closeRefusesReadyRequest merge).2.1
    (refusalPersists merge)

private theorem exactForcedCloseWith (merge : OpaqueMerge.State) : r12_03_forceRefusal := by
  unfold r12_03_forceRefusal ExactControl
  exact ⟨onlyCloseFault, originalForcedRefusalProperty,
    closeRun merge false, closeRun merge true, closeInput false, closeInput true, 14, (2, request),
    closeBoot merge false, closeBoot merge true, closeCausal merge false, closeCausal merge true, rfl,
    (closeMatching merge).1, (closeMatching merge).2, sameCloseStates merge, sameCloseLabels merge,
    closeTemporal merge false, closeTemporal merge true, ⟨trivial, closeReadyCut merge false⟩,
    ⟨trivial, closeReadyCut merge true⟩, closeCommitsReadyRequest merge, closeRefusesReadyRequest merge,
    closeOriginalRun merge, closeFaultyRun merge⟩

/-- The close has identical authored setup and sender arrivals. Only the
refusal arm receives a refusal duty; the successful answer never owes it. -/
theorem exactForcedClose : r12_03_forceRefusal :=
  exactForcedCloseWith (OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩)

#print axioms exactForcedClose

#print axioms configuredReadyCloseFork
#print axioms originalForcedRefusalProperty


end Engine.V7.Contracts.Proofs.R12a
