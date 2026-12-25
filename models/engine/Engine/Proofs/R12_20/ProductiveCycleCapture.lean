import Engine.Proofs.R12_20.ProductiveDefs

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

set_option maxHeartbeats 1000000

theorem cycleDecisionFresh (c : Nat) : decisionsBase c (owed c) = none := by
  simp [decisionsBase, owed]

theorem cycleUndecided (c : Nat) : decidedBase c (owed c) = none := by
  simp [decidedBase, owed]

theorem cycleNoEarlierWorker (c : Nat) : ¬ priorWorker c (worker c) := by
  simp [priorWorker, worker]

theorem cycleWorkerOther (c : Nat) : worker c ≠ 3 ∧ worker c ≠ 4 := by
  change (10 + c : Nat) ≠ 3 ∧ (10 + c : Nat) ≠ 4
  omega

theorem cycleStartFresh (c : Nat) : startsBase c (worker c) = none := by
  simp [startsBase, cycleWorkerOther c, cycleNoEarlierWorker c]

theorem cycleResultFresh (c : Nat) : resultsBase c (worker c) = none := by
  simp [resultsBase, cycleWorkerOther c, cycleNoEarlierWorker c]

theorem cycleAttemptFresh (c : Nat) : attemptsBase c (worker c) = none := by
  simp [attemptsBase, cycleWorkerOther c, cycleNoEarlierWorker c]

theorem cycleAuthorCapture (n : RuleRunner.NativeState) (faulty : Bool) (c i : Nat)
    (a : NativeDrain.Addr) :
    NativeDrain.captureQueue n.drain (fleetAt faulty c 0) (fleetAt faulty c 1) (decideLabel c) i a =
      if i = 2 ∧ a = (.workDecision, owed c) then some (decisionStamp c) else none := by
  rcases a with ⟨kind, id⟩
  cases kind <;> try (change none = _; simp)
  by_cases hd : id = owed c
  · subst id
    by_cases hi : i = 2
    · subst i
      change (if decide (owed c = owed c ∧ decisionsBase c (owed c) = none) &&
          (put (decisionsBase c) (owed c) (some (decision c)) (owed c)).any
            (fun d => decide (d.key.issue = 2)) then _ else _) = _
      simp [cycleDecisionFresh, put]
      refine ⟨rfl, activeIssue, rfl, ?_⟩
      change (⟨owed c, .workDecision, .a2,
        ((put (decisionsBase c) (owed c) (some (decision c)) (owed c)).map AuthoredDecision.modeEpoch).getD 0⟩ :
        OpaqueModeDrain.Effect) = decisionStamp c
      rw [show put (decisionsBase c) (owed c) (some (decision c)) (owed c) = some (decision c) by simp [put]]
      rfl
    · change (if decide (owed c = owed c ∧ decisionsBase c (owed c) = none) &&
          (put (decisionsBase c) (owed c) (some (decision c)) (owed c)).any
            (fun d => decide (d.key.issue = i)) then _ else _) = _
      simp [cycleDecisionFresh, put, decision, holderKey, hi, Ne.symm hi]
  · change (if decide (owed c = id ∧ decisionsBase c id = none) && _ then _ else _) = _
    simp [hd, Ne.symm hd]

theorem cycleAnswerCapture (faulty : Bool) (c i : Nat) (a : NativeDrain.Addr) :
    NativeDrain.captureCommit (fleetAt faulty c 2) (fleetAt faulty c 3) (answerLabel c) i a =
      decide (i = 2 ∧ a = (.workDecision, owed c)) := by
  rcases a with ⟨kind, id⟩
  have found : (fleetAt faulty c 2).fleet.workRequests (transport c) = some (commitDuty c) := by
    simp [fleetAt, requestsAt, put]
  cases kind <;> try (change false = _; simp)
  case reportAcceptance => simp [NativeDrain.captureCommit, answerLabel, found, commitDuty]
  case workDecision =>
    simp only [NativeDrain.captureCommit, answerLabel, found, commitDuty]
    by_cases hd : id = owed c
    · subst id
      by_cases hi : i = 2
      · subst i
        change decide (_ ∧ _ ∧ put (decisionsBase c) _ _ _ = _ ∧ decidedBase c (owed c) = none ∧
          put (decidedBase c) _ _ _ = _) = _
        simp [put, cycleUndecided, decision, holderKey]
      · simp [hi, Ne.symm hi, decision, holderKey]
    · simp [hd, Ne.symm hd]

theorem cycleStartCapture (n : RuleRunner.NativeState) (faulty : Bool) (c i : Nat)
    (a : NativeDrain.Addr) :
    NativeDrain.captureQueue n.drain (fleetAt faulty c 5) (fleetAt faulty c 6) (workerLabel c) i a =
      if i = 2 ∧ a = (.start, worker c) then some (startStamp c) else none := by
  rcases a with ⟨kind, id⟩
  cases kind <;> try (change none = _; simp)
  by_cases hd : id = worker c
  · subst id
    by_cases hi : i = 2
    · subst i
      change (if decide (worker c = worker c ∧ 2 = 2 ∧ startsBase c (worker c) = none) &&
        (put (startsBase c) (worker c) (some (workerTicket c)) (worker c)).any
          (fun t => decide (t.key = holderKey)) then _ else _) = _
      simp [cycleStartFresh, put, workerTicket, startStamp, NativeDrain.issueMode]
      exact ⟨activeIssue, rfl, rfl, rfl⟩
    · change (if decide (worker c = worker c ∧ 2 = i ∧ startsBase c (worker c) = none) && _
        then _ else _) = _
      simp [hi, Ne.symm hi]
  · change (if decide (worker c = id ∧ 2 = i ∧ startsBase c id = none) && _ then _ else _) = _
    simp [hd, Ne.symm hd]

theorem cycleGrantCapture (n : RuleRunner.NativeState) (faulty : Bool) (c i : Nat)
    (a : NativeDrain.Addr) :
    NativeDrain.captureQueue n.drain (fleetAt faulty c 6) (fleetAt faulty c 7) (sendLabel c) i a =
      if i = 2 ∧ a = (.executionGrant, worker c) then
        ((n.drain.rows 2).effects (.start, worker c)).map (fun stamp => { stamp with kind := .executionGrant })
      else none := by
  rcases a with ⟨kind, id⟩
  cases kind <;> try (change none = _; simp)
  by_cases hd : id = worker c
  · subst id
    have pending : (NativeDrain.world (fleetAt faulty c 6)).daemon.attempts (worker c) = some pendingWorker := by
      simp [NativeDrain.world, fleetAt, attemptsAt, put]
    have sent : (fleetAt faulty c 7).sent (worker c) = some () := by simp [fleetAt, sentAt, put]
    by_cases hi : i = 2
    · subst i
      cases h : (n.drain.rows 2).effects (.start, worker c) <;>
        simp [NativeDrain.captureQueue, sendLabel, pending, sent, pendingWorker, holderKey, h]
    · cases h : (n.drain.rows i).effects (.start, worker c) <;>
        simp [NativeDrain.captureQueue, sendLabel, pending, pendingWorker, holderKey, h, hi, Ne.symm hi]
  · simp [NativeDrain.captureQueue, sendLabel, hd]

theorem cycleSendCapture (faulty : Bool) (c i : Nat) (a : NativeDrain.Addr) :
    NativeDrain.captureCommit (fleetAt faulty c 6) (fleetAt faulty c 7) (sendLabel c) i a =
      decide (i = 2 ∧ a = (.start, worker c)) := by
  rcases a with ⟨kind, id⟩
  cases kind <;> try (change false = _; simp)
  by_cases hd : id = worker c
  · subst id
    have pending : (NativeDrain.world (fleetAt faulty c 6)).daemon.attempts (worker c) = some pendingWorker := by
      simp [NativeDrain.world, fleetAt, attemptsAt, put]
    have sent : (fleetAt faulty c 7).sent (worker c) = some () := by simp [fleetAt, sentAt, put]
    have outbox : (NativeDrain.world (fleetAt faulty c 7)).daemon.runtimeOutbox (worker c) = some holderKey := by
      simp [NativeDrain.world, fleetAt, outboxAt, put]
    simp [NativeDrain.captureCommit, sendLabel, pending, sent, pendingWorker, holderKey, outbox, eq_comm]
  · simp [NativeDrain.captureCommit, sendLabel, hd, Ne.symm hd]

theorem cycleFailureCapture (faulty : Bool) (c : Nat) :
    NativeDuties.failedWorker (fleetAt faulty c 7) (fleetAt faulty c 8) .runtimeRefusal (worker c) = some holderKey := by
  simp [NativeDuties.failedWorker, NativeDuties.FailureEdge.sent, NativeDuties.FailureEdge.receipt,
    NativeDuties.FailureEdge.cause, fleetAt, startsAt, attemptsAt, resultsAt, sentAt, failuresAt,
    nowAt, put, workerTicket, endedWorker, pendingWorker, cycleResultFresh]

#print axioms cycleDecisionFresh
#print axioms cycleUndecided
#print axioms cycleNoEarlierWorker
#print axioms cycleWorkerOther
#print axioms cycleStartFresh
#print axioms cycleResultFresh
#print axioms cycleAttemptFresh
#print axioms cycleAuthorCapture
#print axioms cycleAnswerCapture
#print axioms cycleStartCapture
#print axioms cycleGrantCapture
#print axioms cycleSendCapture
#print axioms cycleFailureCapture

end Engine.V7.Proofs.R12_20.Productive
