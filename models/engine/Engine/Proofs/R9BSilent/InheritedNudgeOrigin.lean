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
    CancellationSource f g record := by
  cases move <;> try exact (different present).elim
  case cancelWorkerReservation =>
    expose_names
    by_cases same : id = attempt
    · subst id
      have exactRecord : (⟨source, _, successor⟩ : NativeDrain.WorkerCancellation) = record :=
        Option.some.inj (by simpa [put] using present)
      subst record
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, nudged, _⟩ := allowed
      refine ⟨nudged, fun owed matching => ?_⟩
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
    (present : t.native.drain.workerCancellations id = some record) : CancellationSource s.fleet t.fleet record := by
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
  case drain => exact nativeCancellationSource (by assumption) id record different present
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
        exact ⟨n, Nat.lt_succ_self _, sourceOfCancellationStep edge attempt record old saved⟩

#print axioms workerCancellationKeepsSourceSample

end Engine.V7.Contracts.Proofs.R9BSilent
