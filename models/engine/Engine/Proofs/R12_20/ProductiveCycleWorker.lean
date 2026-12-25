import Engine.Proofs.R12_20.ProductiveCycleDecision

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

set_option maxHeartbeats 2000000

private theorem cycleWorkRecorded (faulty : Bool) (c p : Nat) (hp : 3 ≤ p) :
    (NativeDrain.world (fleetAt faulty c p)).dispatch.work 2 (request c) = some (work c) := by
  change workAt c p 2 (request c) = _
  simp [workAt, hp, holderWork, holderKey, put]

theorem cycleHolderCurrent (faulty : Bool) (c p : Nat) : (fleetAt faulty c p).current holderKey :=
  ⟨activeIssue, rfl, rfl, Or.inl rfl⟩

theorem cycleHolderNative {m faulty c p}
    (h : NativeShape faulty c p (tailState m faulty c p).native) :
    RuleRunner.nativeDeciderOwns (tailState m faulty c p).native.drain (fleetAt faulty c p) holderKey := by
  rcases cycleActiveAt h 4 .start with ⟨_, phase, epoch, _, _⟩
  exact ⟨activeIssue, rfl, rfl, rfl, phase, epoch⟩

theorem cycleWorkerStep {m faulty c}
    (h : NativeShape faulty c 5 (tailState m faulty c 5).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 5) .daemon (.fleet (workerLabel c)) (tailState m faulty c 6) := by
  let f := fleetAt faulty c 5
  have held : f.fleet.hasAdmittedSlot holderKey :=
    ⟨holderSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  have recorded := cycleWorkRecorded faulty c 5 (by decide)
  have timed : TimedFleet.Step f .daemon (workerLabel c) (fleetAt faulty c 6) :=
    .worker _ holderKey (worker c) _ (.engine _ _ _ _ (.workerIntent _ holderKey (worker c) activeIssue
      (request c) (work c) rfl rfl (Or.inl rfl) (List.mem_cons_self ..) recorded rfl rfl (cycleAttemptFresh c))
      trivial ⟨⟨0, rfl⟩, held⟩) (cycleStartFresh c) (cycleResultFresh c)
  have source : RuleRunner.currentWorkerAuthorization (tailState m faulty c 5).native.drain f holderKey (worker c) := by
    refine ⟨request c, work c, recorded, rfl, rfl, activeIssue, owed c, decision c, rfl, ?_, rfl, rfl, rfl, rfl,
      ?_, ?_, ?_⟩
    · change decisionsAt c 5 (owed c) = _
      simp [decisionsAt, put]
    · change decidedAt c 5 (owed c) = _
      simp [decidedAt, put]
    · change ((tailState m faulty c 5).native.drain.rows 2).effects (.workDecision, owed c) = some (decisionStamp c)
      simpa using h.decisionEffect c
    · change ((tailState m faulty c 5).native.drain.rows 2).receipts (.workDecision, owed c) = some 0
      simpa using h.decisionReceipt c
  refine .fleet _ (.native timed) (by intro _ h; cases h) rfl trivial (cycleKeeps faulty _ id) ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    exact ⟨cycleNormal h, trivial, (rulesOf faulty).permitsEpochZero f holderKey rfl,
      Or.inl (cycleHolderNative h), Or.inl source⟩
  · refine cycleDrain h ?_ ?_
    · intro i a effect wrote
      rw [cycleStartCapture] at wrote
      split at wrote
      · rename_i atAddr
        obtain ⟨rfl, rfl⟩ := atAddr
        have eq := Option.some.inj wrote
        subst effect
        exact ⟨rfl, by simpa using h.startEffect c, activeIssue, rfl, cycleActiveAt h _ _⟩
      · cases wrote
    · rintro _ ⟨kind, _⟩ wrote
      cases kind <;> cases wrote

private theorem cyclePending (faulty : Bool) (c p : Nat) (lo : 6 ≤ p) (hi : p < 8) :
    (fleetAt faulty c p).pending (worker c) (workerTicket c) := by
  have notEnded : ¬ 8 ≤ p := by omega
  change startsAt c p (worker c) = some (workerTicket c) ∧
    resultsAt c p (worker c) = none ∧ attemptsAt c p (worker c) = some pendingWorker
  simp [startsAt, resultsAt, attemptsAt, lo, notEnded, put, cycleResultFresh]

theorem cycleSendStep {m faulty c}
    (h : NativeShape faulty c 6 (tailState m faulty c 6).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 6) .daemon (.fleet (sendLabel c)) (tailState m faulty c 7) := by
  let f := fleetAt faulty c 6
  have pending := cyclePending faulty c 6 (by decide) (by decide)
  have timed : TimedFleet.Step f .daemon (sendLabel c) (fleetAt faulty c 7) :=
    .send _ _ (workerTicket c) _ pending (.engine _ _ _ _
      (.engine _ _ _ _ (.sendStart _ (worker c) pendingWorker activeIssue pending.2.2 rfl rfl rfl) rfl)
      trivial ⟨0, rfl⟩)
  have stamped : ((tailState m faulty c 6).native.drain.rows 2).effects (.start, worker c) = some (startStamp c) := by
    simpa using h.startEffect c
  refine .fleet _ (.native timed) (by intro _ h; cases h) rfl (Or.inl rfl) (cycleKeeps faulty _ id) ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    refine ⟨cycleNormal h, trivial, ?_⟩
    intro a seen
    have eq := Option.some.inj (pending.2.2.symm.trans seen)
    subst a
    exact ⟨Or.inl (cycleHolderCurrent faulty c 6), (rulesOf faulty).permitsEpochZero f holderKey rfl⟩
  · refine cycleDrain h ?_ ?_
    · intro i a effect wrote
      rw [cycleGrantCapture, stamped] at wrote
      split at wrote
      · rename_i atAddr
        obtain ⟨rfl, rfl⟩ := atAddr
        have eq : grantStamp c = effect := Option.some.inj wrote
        subst effect
        exact ⟨rfl, by simpa using h.grantEffect c, activeIssue, rfl, cycleActiveAt h _ _⟩
      · cases wrote
    · intro i a wrote
      rw [cycleSendCapture] at wrote
      obtain ⟨rfl, rfl⟩ := of_decide_eq_true wrote
      exact ⟨startStamp c, activeIssue, stamped, rfl, cycleActiveAt h _ _, by simpa using h.startReceipt c, rfl⟩

theorem cycleRefuseStep {m faulty c}
    (h : NativeShape faulty c 7 (tailState m faulty c 7).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 7) .daemon (.fleet (refuseLabel c)) (tailState m faulty c 8) := by
  have pending := cyclePending faulty c 7 (by decide) (by decide)
  have sent : (fleetAt faulty c 7).sent (worker c) = some () := by simp [fleetAt, sentAt, put]
  have timed : TimedFleet.Step (fleetAt faulty c 7) .daemon (refuseLabel c) (fleetAt faulty c 8) :=
    .runtimeRefused _ _ (workerTicket c) pending sent
  refine .fleet _ (.native timed) (by intro _ h; cases h) rfl trivial (cycleKeeps faulty _ id) ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    exact ⟨cycleNormal h, RuleRunner.State.noProtectedReady (h.unsaved _)⟩
  · refine cycleDrain h ?_ ?_
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote

#print axioms cycleWorkRecorded
#print axioms cycleHolderCurrent
#print axioms cycleHolderNative
#print axioms cycleWorkerStep
#print axioms cyclePending
#print axioms cycleSendStep
#print axioms cycleRefuseStep

end Engine.V7.Proofs.R12_20.Productive
