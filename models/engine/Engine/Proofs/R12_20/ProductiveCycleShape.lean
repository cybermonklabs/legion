import Engine.Proofs.R12_20.ProductiveCycleBase
import Engine.Proofs.R12_20.ProductiveCycleCapture
import Engine.Proofs.R12_20.ProductiveCycleFleet

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

set_option maxHeartbeats 2000000

private theorem captureShape {faulty : Bool} {c p q : Nat} {n : RuleRunner.NativeState}
    (h : NativeShape faulty c p n) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (workers : n.captureWorkerEnd f t e = n.workers)
    (reads : (n.duties.captureFleet f t e).reads = readsSpec faulty c)
    (failures : (n.duties.captureFleet f t e).failures = failuresSpec c q)
    (consumed : (n.duties.captureFleet f t e).consumedFailures = consumedSpec c q)
    (sources : (n.duties.captureFleet f t e).sources = sourcesSpec c q)
    (sequence : (n.duties.captureFleet f t e).nextSequence = sequenceSpec c q)
    (decisions : ∀ j, ((n.drain.afterFleet f e t).rows 2).effects (.workDecision, owed j) =
      if j < c ∨ (j = c ∧ 1 ≤ q) then some (decisionStamp j) else none)
    (answers : ∀ j, ((n.drain.afterFleet f e t).rows 2).receipts (.workDecision, owed j) =
      if j < c ∨ (j = c ∧ 3 ≤ q) then some 0 else none)
    (starts : ∀ j, ((n.drain.afterFleet f e t).rows 2).effects (.start, worker j) =
      if j < c ∨ (j = c ∧ 6 ≤ q) then some (startStamp j) else none)
    (sends : ∀ j, ((n.drain.afterFleet f e t).rows 2).receipts (.start, worker j) =
      if j < c ∨ (j = c ∧ 7 ≤ q) then some 0 else none)
    (grants : ∀ j, ((n.drain.afterFleet f e t).rows 2).effects (.executionGrant, worker j) =
      if j < c ∨ (j = c ∧ 7 ≤ q) then some (grantStamp j) else none)
    (holder : ((n.drain.afterFleet f e t).rows 2).effects (.start, 4) = some ⟨4, .start, .a2, 0⟩) :
    NativeShape faulty c q (n.captureFleet f e t) := by
  refine ⟨h.limits, h.unbuffered, h.unsaved, ?_, ?_, ?_, workers.trans h.workers,
    h.workerSources, h.finalization, h.dutyDrain, h.releaseEnds, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet,
    h.limits, h.pendingRelease]
  all_goals first | exact h.uncontrolled | exact h.undisposed | exact h.uncancelled | rfl | assumption

private theorem updateFailureShape {faulty : Bool} {c : Nat} {n : RuleRunner.NativeState}
    (h : NativeShape faulty c 7 n) :
    n.duties.captureFleet (fleetAt faulty c 7) (fleetAt faulty c 8) (refuseLabel c) =
      { n.duties with failures := put n.duties.failures (worker c) (some ⟨holderKey, c⟩)
                      nextSequence := c + 1 } := by
  have fresh : n.duties.failures (worker c) = none := by
    rw [h.failures]
    simp [failuresSpec, cycleNoEarlierWorker]
  simp [refuseLabel, NativeDuties.State.captureFleet, NativeDuties.State.captureFailedWorker,
    cycleFailureCapture, NativeDuties.State.recordWorkerFailure, fresh, h.sequence, sequenceSpec]

private theorem sessionShape {faulty : Bool} {c : Nat} {n : RuleRunner.NativeState}
    (h : NativeShape faulty c 8 n) : NativeShape faulty c 9 (phaseNative faulty c 8 n) := by
  refine ⟨h.limits, h.unbuffered, h.unsaved, h.uncontrolled, h.undisposed, h.uncancelled, h.workers,
    h.workerSources, h.finalization, h.dutyDrain, h.releaseEnds, h.pendingRelease, h.reads,
    (by change n.duties.failures = _; rw [h.failures]; funext id; simp [failuresSpec]),
    ?_, ?_, h.sequence, ?_, ?_, ?_, ?_, ?_,
    h.holderStart⟩
  · change put n.duties.consumedFailures (worker c) (some (owed (c + 1))) = _
    rw [h.consumed]
    funext id
    by_cases hi : id = worker c
    · subst id
      have sub : worker c - 10 = c := by change (10 + c : Nat) - 10 = c; omega
      simp [put, consumedSpec, sub]
    · simp [put, consumedSpec, hi]
  · change put n.duties.sources (owed (c + 1)) (some (.session (worker c) c, holderKey)) = _
    rw [h.sources]
    funext o
    have addr : owed (c + 1) = 21 + c := by unfold owed; omega
    by_cases ho : o = 21 + c
    · subst o
      have sub : 21 + c - 21 = c := by omega
      simp [put, sourcesSpec, addr, sub]
    · simp [put, sourcesSpec, addr, ho]
  all_goals rw [show (phaseNative faulty c 8 n).drain = n.drain from rfl]
  all_goals intro j
  all_goals first
    | simpa using h.decisionEffect j
    | simpa using h.decisionReceipt j
    | simpa using h.startEffect j
    | simpa using h.startReceipt j
    | simpa using h.grantEffect j

private theorem ignoredShape {c : Nat} {n : RuleRunner.NativeState}
    (h : NativeShape false c 4 n) : NativeShape false c 5 (phaseNative false c 4 n) := by
  refine ⟨h.limits, h.unbuffered, h.unsaved, h.uncontrolled, h.undisposed, h.uncancelled, h.workers,
    h.workerSources, h.finalization, h.dutyDrain, h.releaseEnds, h.pendingRelease,
    h.reads, (by change n.duties.failures = _; rw [h.failures]; funext id; simp [failuresSpec]),
    (by change n.duties.consumedFailures = _; rw [h.consumed]; funext id; simp [consumedSpec]),
    (by change n.duties.sources = _; rw [h.sources]; funext o; simp [sourcesSpec]), h.sequence,
    ?_, ?_, ?_, ?_, ?_, h.holderStart⟩
  all_goals rw [show (phaseNative false c 4 n).drain = n.drain from rfl]
  all_goals intro j
  all_goals first
    | simpa using h.decisionEffect j
    | simpa using h.decisionReceipt j
    | simpa using h.startEffect j
    | simpa using h.startReceipt j
    | simpa using h.grantEffect j

private theorem phaseShape {faulty : Bool} {c p : Nat} {n : RuleRunner.NativeState}
    (hp : p < 9) (h : NativeShape faulty c p n) : NativeShape faulty c (p + 1) (phaseNative faulty c p n) := by
  rcases p with _ | _ | _ | _ | _ | _ | _ | _ | _ | p
  all_goals try omega
  all_goals try exact sessionShape h
  all_goals try (change NativeShape faulty c 5 _; cases faulty; exact ignoredShape h)
  all_goals apply captureShape h
  all_goals try (change n.captureWorkerEnd _ _ _ = _; simp [RuleRunner.NativeState.captureWorkerEnd, h.limits])
  all_goals try rw [updateFailureShape h]
  all_goals first
    | exact h.reads
    | (change n.duties.failures = _; rw [h.failures]; funext id; simp [failuresSpec]; done)
    | (change n.duties.consumedFailures = _; rw [h.consumed]; funext id; simp [consumedSpec]; done)
    | (change n.duties.sources = _; rw [h.sources]; funext o; simp [sourcesSpec]; done)
    | exact h.sequence
    | rfl
    | skip
  all_goals try (
    change put n.duties.failures (worker c) _ = _
    rw [h.failures]
    funext id
    by_cases hi : id = worker c
    · subst id
      have sub : worker c - 10 = c := by change (10 + c : Nat) - 10 = c; omega
      simp [put, failuresSpec, sub]
    · simp [put, failuresSpec, hi])
  all_goals try (
    change ((n.drain.afterFleet _ _ _).rows 2).effects (.start, 4) = _
    simp only [NativeDrain.State.afterFleet]
    first
    | rw [cycleStartCapture]
      simp [Ne.symm (cycleWorkerOther c).2, h.holderStart]
    | exact h.holderStart)
  all_goals intro j
  all_goals first
    | (change (n.drain.rows 2).effects (.workDecision, owed j) = _; rw [h.decisionEffect] <;> simp; done)
    | (change (n.drain.rows 2).receipts (.workDecision, owed j) = _; rw [h.decisionReceipt] <;> simp; done)
    | (change (n.drain.rows 2).effects (.start, worker j) = _; rw [h.startEffect] <;> simp; done)
    | (change (n.drain.rows 2).receipts (.start, worker j) = _; rw [h.startReceipt] <;> simp; done)
    | (change (n.drain.rows 2).effects (.executionGrant, worker j) = _; rw [h.grantEffect] <;> simp; done)
    | skip
  all_goals simp only [NativeDrain.State.afterFleet]
  all_goals first
    | rw [cycleAuthorCapture]
    | rw [cycleAnswerCapture]
    | rw [cycleStartCapture]
    | rw [cycleGrantCapture]
    | rw [cycleSendCapture]
  all_goals by_cases hj : j = c
  all_goals try simp only [h.decisionEffect, h.startEffect, h.decisionReceipt, h.startReceipt, h.grantEffect]
  all_goals simp [hj, owed, worker, startStamp, decisionStamp, grantStamp]

private theorem nextCycleShape {faulty : Bool} {c : Nat} {n : RuleRunner.NativeState}
    (h : NativeShape faulty c 9 n) : NativeShape faulty (c + 1) 0 (phaseNative faulty c 9 n) := by
  refine ⟨h.limits, h.unbuffered, h.unsaved, h.uncontrolled, h.undisposed, h.uncancelled, h.workers,
    h.workerSources, h.finalization, h.dutyDrain, h.releaseEnds, h.pendingRelease, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    h.holderStart⟩
  · change (readWork n.duties c).reads = _
    unfold readWork
    rw [h.reads]
    funext key
    rcases key with ⟨kind, id⟩
    cases kind with
    | work o =>
      have eqBound : (id = 4 ∧ 20 ≤ o ∧ o ≤ 20 + (c + 1)) ↔
          (o = owed (c + 1) ∧ id = 4) ∨ (id = 4 ∧ 20 ≤ o ∧ o ≤ 20 + c) := by
        by_cases hi : id = 4
        · simp [hi, owedAtNext]
        · simp [hi]
      by_cases ho : o = owed (c + 1) ∧ id = 4
      · obtain ⟨rfl, rfl⟩ := ho
        simp [put, readsSpec, owed]
      · simp [put, readsSpec, eqBound, ho]
    | refusal a => simp [put, readsSpec]
    | parent d => simp [put, readsSpec]
  · change n.duties.failures = _
    rw [h.failures]
    funext id
    have bound : priorWorker (c + 1) id ↔ priorWorker c id ∨ id = worker c :=
      (priorWorkerNext c id).trans or_comm
    simp [failuresSpec, bound]
  · change n.duties.consumedFailures = _
    rw [h.consumed]
    funext id
    have bound : priorWorker (c + 1) id ↔ priorWorker c id ∨ id = worker c :=
      (priorWorkerNext c id).trans or_comm
    simp [consumedSpec, bound]
  · change n.duties.sources = _
    rw [h.sources]
    funext o
    have bound : o < 21 + (c + 1) ↔ o < 21 + c ∨ o = 21 + c := by omega
    simp [sourcesSpec, bound]
  · exact h.sequence
  all_goals rw [show (phaseNative faulty c 9 n).drain = n.drain from rfl]
  all_goals intro j
  all_goals have bound : j < c + 1 ↔ j < c ∨ j = c := by omega
  all_goals first
    | simpa [bound] using h.decisionEffect j
    | simpa [bound] using h.decisionReceipt j
    | simpa [bound] using h.startEffect j
    | simpa [bound] using h.startReceipt j
    | simpa [bound] using h.grantEffect j

private theorem phaseRunShape {faulty : Bool} {c : Nat} {n : RuleRunner.NativeState}
    (h : NativeShape faulty c 0 n) (p : Nat) (hp : p < 10) :
    NativeShape faulty c p (phaseRun faulty c p n) := by
  induction p with
  | zero => exact h
  | succ p ih => exact phaseShape (by omega) (ih (by omega))

theorem nativeShape (m : OpaqueMerge.State) (faulty : Bool) (c p : Nat) (hp : p < 10) :
    NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p) := by
  apply phaseRunShape _ p hp
  induction c with
  | zero => exact cycleBase m faulty
  | succ c ih => exact nextCycleShape (phaseRunShape ih 9 (by decide))

#print axioms captureShape
#print axioms updateFailureShape
#print axioms sessionShape
#print axioms ignoredShape
#print axioms phaseShape
#print axioms nextCycleShape
#print axioms phaseRunShape
#print axioms nativeShape

end Engine.V7.Proofs.R12_20.Productive
