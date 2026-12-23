import Engine.Proofs.R9BSilent.FrozenWorkers
import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def CancellationSource (f g : TimedFleet.State) (record : NativeDrain.WorkerCancellation) : Prop :=
  (NativeDrain.world f).daemon.nudged record.source.obligation = record.source.nudge ∧
  ∀ id, record.successor = some id → (NativeDrain.world g).dispatch.obligations id = some record.source.clock

private theorem nativeCancellationSource {d d' : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (move : NativeDrain.Step d f p e d' g) (id : Nat) (record : NativeDrain.WorkerCancellation)
    (different : d.workerCancellations id ≠ some record) (present : d'.workerCancellations id = some record) :
    CancellationSource f g record ∧
      ∃ issue, e = .cancelWorkerReservation issue id record.source record.successor ∧
        record.fence = (d.ledger f issue).epoch ∧ record.source.clock.key.issue = issue ∧ NativeDrain.InDrain d f issue := by
  cases move <;> try exact (different present).elim
  case cancelWorkerReservation =>
    expose_names
    by_cases same : id = attempt
    · subst id
      have exactRecord : (⟨source, _, successor⟩ : NativeDrain.WorkerCancellation) = record :=
        Option.some.inj (by simpa [put] using present)
      subst record
      obtain ⟨draining, _, issueEq, _, _, _, _, _, _, _, _, _, sameKey, _, nudged, _⟩ := allowed
      refine ⟨⟨nudged, fun owed matching => ?_⟩, _, rfl, rfl, (congrArg EscalationKey.issue sameKey).trans issueEq, draining⟩
      change successor = some owed at matching
      rw [matching]
      simp [NativeDrain.writeWorkerRedecision, NativeDrain.writeObligation, NativeDrain.world, put]
    · exact (different (by simpa [put, same] using present)).elim

private theorem capturedCancellationFrame (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet f e g).drain.workerCancellations = s.drain.workerCancellations := by
  change (if s.limits.isSome then s.drain.afterFleet f e g else s.drain).workerCancellations = _
  split <;> rfl

private theorem reflectedCancellationFrame (s : RuleRunner.NativeState) (f : TimedFleet.State) (issue : Nat)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    (s.afterAttachedMode f issue next event).drain.workerCancellations = s.drain.workerCancellations := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> cases event <;> try rfl
    all_goals unfold NativeDrain.State.switchAttachedGrants; cases next.phase <;> rfl
  · rfl

private theorem sourceOfCancellationStep {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (id : Nat) (record : NativeDrain.WorkerCancellation)
    (different : s.native.drain.workerCancellations id ≠ some record)
    (present : t.native.drain.workerCancellations id = some record) :
    CancellationSource s.fleet t.fleet record ∧
      ∃ issue, e = .drain (.cancelWorkerReservation issue id record.source record.successor) ∧
        record.fence = (s.native.drain.ledger s.fleet issue).epoch ∧ record.source.clock.key.issue = issue ∧
        NativeDrain.InDrain s.native.drain s.fleet issue := by
  cases step <;> try exact (different present).elim
  case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
    exact (different ((congrFun (capturedCancellationFrame _ _ _ _) id).symm.trans present)).elim
  case mode => exact (different ((congrFun (reflectedCancellationFrame _ _ _ _ _) id).symm.trans present)).elim
  case gap =>
    unfold RuleRunner.NativeState.captureGap at present
    split at present
    · exact (different present).elim
    · cases ‹GapControls.Event› <;> first | exact (different present).elim |
        exact (different ((congrFun (capturedCancellationFrame _ _ _ _) id).symm.trans present)).elim
  case drain =>
    obtain ⟨source, issue, label, epoch, scope, draining⟩ := nativeCancellationSource
      ‹NativeDrain.Step _ _ _ _ _ _› id record different present
    exact ⟨source, issue, congrArg RuleRunner.Event.drain label, epoch, scope, draining⟩
  case ingress => cases ‹RuleRunner.Ingress› <;> exact (different present).elim
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd at present; split at present <;> exact (different present).elim

/-- A durable pre-ticket cancellation has an earlier real source sample.
The exact successor created there still carries the same obligation clock. -/
theorem workerCancellationKeepsSourceSample (r : Runner Original) (boot : Boots r)
    (n attempt : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record) :
    ∃ m < n, (world (r.state m)).daemon.nudged record.source.obligation = record.source.nudge ∧
      ∀ id, record.successor = some id → (world (r.state n)).dispatch.obligations id = some record.source.clock := by
  induction n with
  | zero =>
    obtain ⟨_,_,_,_,_, blank⟩ := boot
    rw [blank] at saved
    cases saved
  | succ n prior =>
    by_cases old : (r.state n).native.drain.workerCancellations attempt = some record
    · obtain ⟨m, earlier, nudged, successor⟩ := prior old
      exact ⟨m, Nat.lt_trans earlier (Nat.lt_succ_self _), nudged, fun id same =>
        (R9.recordedWakeRowsPersist r n (n+1) (Nat.le_succ _)).2.2 id _ (successor id same)⟩
    · cases sender : r.senderEvent n with
      | some action => exact (old (((r.senderMoveAt n action).mp sender).2.1 ▸ saved)).elim
      | none =>
        have valid := r.valid n
        rw [sender] at valid
        have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
          by simpa only [Runner.policy, ite_self] using valid.1
        exact ⟨n, Nat.lt_succ_self _, (sourceOfCancellationStep edge attempt record old saved).1⟩

#print axioms workerCancellationKeepsSourceSample

/-- The cancellation that owns an inherited stamp is a real selected drain
edge. Its exact successor row is seeded at that edge, before any CAS installs it. -/
theorem inheritedWorkerNudgeSeedOrigin (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (n attempt owed stamp : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record)
    (successor : record.successor = some owed) (nudged : record.source.nudge = some stamp) :
    ∃ m < n, let issue := record.source.clock.key.issue
      r.event m = .drain (.cancelWorkerReservation issue attempt record.source (some owed)) ∧
      record.fence = ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch ∧
      NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) issue ∧
      (world (r.state (m+1))).dispatch.obligations owed = some record.source.clock ∧
      (r.state (m+1)).native.dutyDrain.workerNudges (issue, owed) =
        some ⟨attempt, record.source, record.fence, none⟩ := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank] at saved
    cases saved
  | succ n prior =>
    by_cases old : (r.state n).native.drain.workerCancellations attempt = some record
    · obtain ⟨m, earlier, proof⟩ := prior old
      exact ⟨m, Nat.lt_trans earlier (Nat.lt_succ_self _), proof⟩
    · have actual := r.valid n
      cases sender : r.senderEvent n with
      | some action => exact (old (((r.senderMoveAt n action).mp sender).2.1 ▸ saved)).elim
      | none =>
        rw [sender] at actual
        have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
          by simpa only [Runner.policy, ite_self] using actual.1
        obtain ⟨origin, issue, label, epoch, scope, draining⟩ := sourceOfCancellationStep edge attempt record old saved
        subst issue
        rw [successor] at label
        refine ⟨n, Nat.lt_succ_self _, label, epoch, draining, origin.2 owed successor, ?_⟩
        have selected := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
        have pinned : r.policy n = Original := by simp [Runner.policy]
        rw [pinned] at selected
        have seed {s t : RuleRunner.State} {p query}
            (move : RuleRunner.Step Original s p (.drain (.cancelWorkerReservation query attempt record.source (some owed))) t)
            (config : s.native.limits = some limits)
            (exactEpoch : record.fence = (s.native.drain.ledger s.fleet query).epoch) :
            t.native.dutyDrain.workerNudges (query, owed) = some ⟨attempt, record.source, record.fence, none⟩ := by
          cases move
          expose_names
          have scope : query = issue := Option.some.inj identified
          subst issue
          simp [RuleRunner.Rules.afterNativeDutyDrain, config, NativeDutyDrain.State.seedWorkerNudge,
            NativeDutyDrain.State.inherit, nudged, exactEpoch, put]
        exact seed selected (configured n) epoch

#print axioms inheritedWorkerNudgeSeedOrigin

end Engine.V7.Contracts.Proofs.R9BSilent
