import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.ReleaseDebtFrame
import Engine.Proofs.R9A.ReleasePendingMarker

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem finishTimedFrame {s t : TimedFleet.State} {p episode}
    (step : TimedFleet.Step s p (.finishRelease episode) t) :
    s.fleet.release = .active episode ∧
      t = { s with fleet := { s.fleet with release := .ready episode }, releaseActor := none } := by
  cases step
  cases ‹Fleet.Step _ _ _ _›
  exact ⟨by assumption, rfl⟩

private theorem configuredFinishPreservesDrain (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n episode : Nat)
    (finish : Seen r n (.finishRelease episode)) : (r.state (n+1)).native.drain = (r.state n).native.drain := by
  obtain ⟨_, capture⟩ := configuredFinishCapturesRelease r cfg n episode finish
  rw [capture]
  simp only [RuleRunner.NativeState.captureFleet, (r.configurationIsImmutable n).trans cfg,
    Option.isSome_some, ite_true]
  exact NativeDrain.afterFleetUnchanged (by rintro _ ⟨kind, _⟩; cases kind <;> exact ⟨rfl, rfl⟩)

private theorem finishRecordedArchitect {s : RuleRunner.State} {f : TimedFleet.State} {limits episode key}
    (cfg : s.native.limits = some limits) (active : (fleet s).release = .active episode)
    (owed : ArchitectOwed s key) : (s.native.captureFleet s.fleet (.finishRelease episode) f).releaseDebt.architect episode key := by
  simp only [RuleRunner.NativeState.captureFleet, cfg, Option.isSome_some, ite_true]
  change (match s.native.limits with
    | none => s.native.releaseDebt.architect episode key
    | some _ => episode = episode ∧ (fleet s).release = .active episode ∧ ArchitectOwed s key)
  rw [cfg]
  exact ⟨rfl, active, owed⟩

private theorem finishRecordedWorker {s : RuleRunner.State} {f : TimedFleet.State} {limits episode key id}
    (cfg : s.native.limits = some limits) (active : (fleet s).release = .active episode)
    (owed : WorkerOwed s key id) : (s.native.captureFleet s.fleet (.finishRelease episode) f).releaseDebt.worker episode key id := by
  simp only [RuleRunner.NativeState.captureFleet, cfg, Option.isSome_some, ite_true]
  change (match s.native.limits with
    | none => s.native.releaseDebt.worker episode key id
    | some _ => episode = episode ∧ (fleet s).release = .active episode ∧ WorkerOwed s key id)
  rw [cfg]
  exact ⟨rfl, active, owed⟩

/-- Reopening samples the same current obligations as the preceding active
cut. The timed finish changes the gate and its actor, not those owners. -/
theorem finishSnapshotsReleaseDebt (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n episode : Nat)
    (finish : Seen r n (.finishRelease episode)) :
    (∀ key, ArchitectOwed (r.state (n+1)) key → (r.state (n+1)).native.releaseDebt.architect episode key) ∧
      (∀ key id, WorkerOwed (r.state (n+1)) key id → (r.state (n+1)).native.releaseDebt.worker episode key id) := by
  obtain ⟨actual, capture⟩ := configuredFinishCapturesRelease r cfg n episode finish
  obtain ⟨active, after⟩ := finishTimedFrame actual
  have control := configuredFinishPreservesDrain r cfg n episode finish
  have configured := (r.configurationIsImmutable n).trans cfg
  constructor
  · intro key owed
    have before : ArchitectOwed (r.state n) key := by
      unfold ArchitectOwed at owed ⊢
      change (r.state (n+1)).fleet.fleet.admission.wanted key ∧
        ¬ LiveOrReplacing (r.state (n+1)).fleet.fleet.engine.world key ∧
        RuleRunner.nativeDeciderOwns (r.state (n+1)).native.drain (timed (r.state (n+1))) key at owed
      rw [after, control] at owed
      exact owed
    rw [capture]
    exact finishRecordedArchitect configured active before
  · intro key id owed
    have before : WorkerOwed (r.state n) key id := by
      unfold WorkerOwed at owed ⊢
      change (timed (r.state (n+1))).current key ∧ (timed (r.state (n+1))).fleet.hasAdmittedSlot key ∧
        (timed (r.state (n+1))).fleet.engine.world.daemon.attempts id = none ∧
        RuleRunner.nativeDeciderOwns (r.state (n+1)).native.drain (timed (r.state (n+1))) key ∧
        RuleRunner.currentWorkerAuthorization (r.state (n+1)).native.drain (timed (r.state (n+1))) key id at owed
      rw [after, control] at owed
      exact owed
    rw [capture]
    exact finishRecordedWorker configured active before

private def SameDebt (before after : RuleRunner.NativeState) : Prop :=
  after.releaseDebt.architect = before.releaseDebt.architect ∧ after.releaseDebt.worker = before.releaseDebt.worker

private theorem captureSameDebt (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (noFinish : ∀ ep, e ≠ .finishRelease ep) : SameDebt s (s.captureFleet f e t) := by
  cases s
  expose_names
  cases limits <;> cases e <;> first | exact ⟨rfl, rfl⟩ | exact (noFinish _ rfl).elim

private theorem gapSameDebt (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : GapControls.Event)
    (noFinish : ∀ ep, e ≠ .fleet (.finishRelease ep)) : SameDebt s (s.captureGap f e t) := by
  unfold RuleRunner.NativeState.captureGap
  split
  · exact ⟨rfl, rfl⟩
  · cases e <;> first | exact ⟨rfl, rfl⟩ | exact captureSameDebt _ _ _ _ (fun ep bad => noFinish ep (congrArg GapControls.Event.fleet bad))

private theorem nativeKeepsDebtSnapshot {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (noFinish : ∀ ep, timedEvent e ≠ some (.finishRelease ep)) : SameDebt s.native t.native := by
  cases move <;> try exact ⟨rfl, rfl⟩
  case fleet => exact captureSameDebt _ _ _ _ (fun ep bad => noFinish ep (congrArg some bad))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact captureSameDebt _ _ _ _ (fun ep bad => noFinish ep (congrArg some bad))
    | exact ⟨rfl, rfl⟩
    | contradiction
  case parent => exact captureSameDebt _ _ _ _ (fun ep bad => noFinish ep (congrArg some bad))
  case gap => exact gapSameDebt _ _ _ _ (fun ep bad => noFinish ep (congrArg (timedEvent ∘ RuleRunner.Event.gap) bad))
  case ingress => cases ‹RuleRunner.Ingress› <;> exact ⟨rfl, rfl⟩
  case acceptReady =>
    expose_names
    exact captureSameDebt s.native s.fleet (NativeTiming.acceptReady s.fleet id ticket next) (.connected id) (by intro _ bad; cases bad)
  case recoverReady =>
    expose_names
    exact captureSameDebt s.native s.fleet (NativeTiming.acceptReady s.fleet id frame.ticket next) (.connected id) (by intro _ bad; cases bad)
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact ⟨rfl, rfl⟩
  case eligibility =>
    expose_names
    exact captureSameDebt s.native s.fleet next verdict.event (fun ep bad => noFinish ep (congrArg some bad))

/-- Within one ready interval, only the issued IDs can change; its
architect and worker snapshot stays on the actual finish cut. -/
theorem releaseDebtSnapshotInReadyInterval (r : Runner Original) (begin last episode : Nat) (after : begin ≤ last)
    (within : ∀ k, begin ≤ k → k ≤ last → (fleet (r.state k)).release = .ready episode) :
    SameDebt (r.state begin).native (r.state last).native := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  have stable (j : Nat) (bound : j ≤ d) : SameDebt (r.state begin).native (r.state (begin+j)).native := by
    induction j with
    | zero => exact ⟨rfl, rfl⟩
    | succ j prior =>
      have old := prior (by omega)
      have step : SameDebt (r.state (begin+j)).native (r.state (begin+j+1)).native := by
        cases tag : r.senderEvent (begin+j) with
        | some action => rw [((r.senderMoveAt (begin+j) action).mp tag).2.1]; exact ⟨rfl, rfl⟩
        | none =>
          have raw := r.valid (begin+j)
          rw [tag] at raw
          apply nativeKeepsDebtSnapshot (by simpa only [Runner.policy, ite_self] using raw.1)
          intro ep finish
          have active := (finishReleaseReopens r (begin+j) ep finish).1
          cases (within (begin+j) (by omega) (by omega)).symm.trans active
      rw [← Nat.add_assoc]
      exact ⟨step.1.trans old.1, step.2.trans old.2⟩
  exact stable d (Nat.le_refl _)

private theorem captureIssuesArchitect {s : RuleRunner.State} {t : TimedFleet.State} {limits ep key id}
    (cfg : s.native.limits = some limits) (ready : (fleet s).release = .ready ep)
    (owed : s.native.releaseDebt.architect ep key) :
    (s.native.captureFleet s.fleet (.start key id) t).releaseDebt.issued id := by
  simp only [RuleRunner.NativeState.captureFleet, cfg, Option.isSome_some, ite_true]
  change (match s.native.limits with
    | none => s.native.releaseDebt.issued id
    | some _ => s.native.releaseDebt.issued id ∨ id = id ∧ ∃ gap,
        (fleet s).release = .ready gap ∧ s.native.releaseDebt.architect gap key)
  rw [cfg]
  exact Or.inr ⟨rfl, ep, ready, owed⟩

private theorem captureIssuesWorker {s : RuleRunner.State} {t : TimedFleet.State} {limits ep key id}
    (cfg : s.native.limits = some limits) (ready : (fleet s).release = .ready ep)
    (owed : s.native.releaseDebt.worker ep key id) :
    (s.native.captureFleet s.fleet (.worker key id) t).releaseDebt.issued id := by
  simp only [RuleRunner.NativeState.captureFleet, cfg, Option.isSome_some, ite_true]
  change (match s.native.limits with
    | none => s.native.releaseDebt.issued id
    | some _ => s.native.releaseDebt.issued id ∨ id = id ∧ ∃ gap,
        (fleet s).release = .ready gap ∧ s.native.releaseDebt.worker gap key id)
  rw [cfg]
  exact Or.inr ⟨rfl, ep, ready, owed⟩

private theorem workerRoute {e : RuleRunner.Event} {key : EscalationKey} {id : Nat}
    (seen : timedEvent e = some (.worker key id)) : e = .fleet (.worker key id) ∨ e = .gap (.fleet (.worker key id)) := by
  cases e <;> try contradiction
  case fleet event => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap event =>
    cases event <;> try contradiction
    exact Or.inr (congrArg (fun step => RuleRunner.Event.gap (.fleet step)) (Option.some.inj seen))
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases seen
    | _ => cases seen
  case acceptReady => cases seen
  case recoverReady => cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem nativeLaunchCapture {s t : RuleRunner.State} {p e a limits}
    (move : RuleRunner.Step Original s p e t) (cfg : s.native.limits = some limits)
    (route : e = .fleet a ∨ e = .gap (.fleet a)) : t.native = s.native.captureFleet s.fleet a t.fleet := by
  rcases route with rfl | rfl
  · cases move <;> first | rfl | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  · cases move
    case gap => simp only [RuleRunner.NativeState.captureGap, cfg]
    case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

/-- A real authoring edge for an entry in the sampled release debt marks
that specific start ID against queue expiry. -/
theorem releaseDebtIssuesExactTicket (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n ep id : Nat) (ticket : StartClock)
    (ready : (fleet (r.state n)).release = .ready ep) (written : StartWritten r n id ticket)
    (debt : (ticket.role = .architect → (r.state n).native.releaseDebt.architect ep ticket.key) ∧
      (ticket.role = .worker → (r.state n).native.releaseDebt.worker ep ticket.key id)) :
    (r.state (n+1)).native.releaseDebt.issued id := by
  have label := startWrittenHasLabel r n id ticket written
  have raw := r.nativeStepAt n (r.event n) rfl (by
    intro action wrong
    rw [wrong] at label
    rcases label with bad | bad <;> cases bad)
  have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
    by simpa only [Runner.policy, ite_self] using raw
  have configured := (r.configurationIsImmutable n).trans cfg
  rcases label with architect | worker
  · have actual := architectLabelWritesExactTicket r n id ticket.key architect
    have role := congrArg StartClock.role (startWrittenUnique r n n id ticket _ written actual).2
    rw [nativeLaunchCapture move configured (architectStartRoute architect)]
    exact captureIssuesArchitect configured ready (debt.1 role)
  · have actual := workerLabelWritesExactTicket r n id ticket.key worker
    have role := congrArg StartClock.role (startWrittenUnique r n n id ticket _ written actual).2
    rw [nativeLaunchCapture move configured (workerRoute worker)]
    exact captureIssuesWorker configured ready (debt.2 role)

#print axioms finishSnapshotsReleaseDebt
#print axioms releaseDebtSnapshotInReadyInterval
#print axioms releaseDebtIssuesExactTicket

end Engine.V7.Contracts.Proofs.R9A
