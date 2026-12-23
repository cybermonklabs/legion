import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A modeled issue attachment, if set, does not move during a run. -/
theorem modeAttachmentFixed {rules : Rules} (r : Runner rules) (n : Nat) :
    (r.state n).modeIssue = (r.state 0).modeIssue := by
  induction n with
  | zero => rfl
  | succ k prior =>
    have valid := r.valid k
    cases tagged : r.senderEvent k with
    | none =>
      rw [tagged] at valid
      exact valid.1.preservesModeAttachment.1.trans prior
    | some action =>
      have unchanged := ((r.senderMoveAt k action).mp tagged).2.1
      exact (congrArg RuleRunner.State.modeIssue unchanged).trans prior

private def Mirror (s : RuleRunner.State) (i : IssueId) : Prop :=
  (s.native.drain.control i = none ∧ (∃ old, s.mode.phase = .active old) ∧ s.mode.process = .running) ∨
  s.native.drain.control i = some ⟨s.mode.phase, s.mode.epoch, s.mode.process⟩

private theorem mirrorOfSame {s t : RuleRunner.State} {i : IssueId}
    (control : t.native.drain.control i = s.native.drain.control i)
    (phase : t.mode.phase = s.mode.phase) (epoch : t.mode.epoch = s.mode.epoch)
    (process : t.mode.process = s.mode.process) (source : Mirror s i) : Mirror t i := by
  unfold Mirror at *
  rw [control, phase, epoch, process]
  exact source

private theorem fleetControlUnchanged (s : RuleRunner.State) (t : TimedFleet.State) (e : TimedFleet.Event) :
    (s.native.captureFleet s.fleet e t).drain.control = s.native.drain.control := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapControlUnchanged (s : RuleRunner.State) (t : TimedFleet.State) (e : GapControls.Event) :
    (s.native.captureGap s.fleet e t).drain.control = s.native.drain.control := by
  unfold RuleRunner.NativeState.captureGap
  cases s.native.limits with
  | none => rfl
  | some _ =>
    cases e <;> first | rfl | exact fleetControlUnchanged s t _

private theorem nativeControlUnchanged {s t : NativeDrain.State} {f g p e owner i}
    (move : NativeDrain.Step s f p e t g) (scope : e.cutoverIssue = some owner)
    (route : e.writesControl = false ∨ i ≠ owner) : t.control i = s.control i := by
  rcases route with perEffect | other
  · cases move <;> first | rfl | cases perEffect
  · cases move <;> cases scope <;> first | rfl |
      simp [NativeDrain.State.setControl, put, other, NativeDrain.State.freezeWorkers,
        NativeDrain.State.handoverGrantsKeepsControl]

private theorem opaqueUnmirrored {v s t p e} (move : OpaqueModeDrain.Step v s p e t)
    (notPhase : NativeDrain.mirrorsControl e = false) :
    t.phase = s.phase ∧ t.epoch = s.epoch ∧ t.process = s.process := by
  cases move <;> first | exact ⟨rfl, rfl, rfl⟩ | cases notPhase

private theorem stepMirror {rules : Rules} {s t : RuleRunner.State} {p e i limits}
    (move : RuleRunner.Step rules s p e t) (configured : s.native.limits = some limits)
    (attached : s.modeIssue = some i) (source : Mirror s i) : Mirror t i := by
  have routeFor (event : NativeDrain.Event) (owner : IssueId)
      (equality : e = .drain event) (owned : event.cutoverIssue = some owner) :
      event.writesControl = false ∨ i ≠ owner := by
    cases phase : event.writesControl with
    | false => exact Or.inl rfl
    | true =>
      rw [equality] at move
      have separate := move.configuredNativeControlUnattached configured owned phase
      exact Or.inr fun same => separate (same ▸ attached)
  cases move <;> try exact mirrorOfSame rfl rfl rfl rfl source
  case fleet => exact mirrorOfSame (congrFun (fleetControlUnchanged _ _ _) _) rfl rfl rfl source
  case admission => exact mirrorOfSame (congrFun (fleetControlUnchanged _ _ _) _) rfl rfl rfl source
  case parent => exact mirrorOfSame (congrFun (fleetControlUnchanged _ _ _) _) rfl rfl rfl source
  case gap => exact mirrorOfSame (congrFun (gapControlUnchanged _ _ _) _) rfl rfl rfl source
  case ingress =>
    expose_names
    cases event <;> exact mirrorOfSame rfl rfl rfl rfl source
  case acceptReady => exact mirrorOfSame (congrFun (fleetControlUnchanged _ _ _) _) rfl rfl rfl source
  case recoverReady => exact mirrorOfSame (congrFun (fleetControlUnchanged _ _ _) _) rfl rfl rfl source
  case eligibility => exact mirrorOfSame (congrFun (fleetControlUnchanged _ _ _) _) rfl rfl rfl source
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact mirrorOfSame rfl rfl rfl rfl source
  case drain =>
    expose_names
    exact mirrorOfSame (nativeControlUnchanged move identified (routeFor _ _ rfl identified)) rfl rfl rfl source
  case mode =>
    expose_names
    have equal := Option.some.inj (bound.symm.trans attached)
    subst i
    cases phase : NativeDrain.mirrorsControl e with
    | false =>
      obtain ⟨phaseEq, epochEq, processEq⟩ := opaqueUnmirrored move phase
      refine mirrorOfSame ?_ phaseEq epochEq processEq source
      simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached, phase,
        NativeDrain.State.switchAttachedGrantsKeepsControl]
    | true =>
      apply Or.inr
      simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
        phase, NativeDrain.State.setControl, put]

/-- A configured boot and coherent dispatch routing keep a fixed attachment's
two mode controls aligned whenever the attached issue exists. -/
theorem bootedAttachmentCoherent {rules : Rules} (r : Runner rules) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (m i : Nat) (attached : (r.state m).modeIssue = some i)
    (visible : RuleRunner.observeMode (r.state m).fleet i (r.state m).mode) :
    (r.state m).attachedControlAgrees i := by
  have anchor : (r.state 0).modeIssue = some i := (modeAttachmentFixed r m).symm.trans attached
  have mirror (n : Nat) : Mirror (r.state n) i := by
    induction n with
    | zero =>
      obtain ⟨old, initial⟩ := boot.2.1
      have native := boot.2.2.2.2.2
      left
      exact ⟨by rw [native], ⟨old, by rw [initial]; rfl⟩, by rw [initial]; rfl⟩
    | succ k prior =>
      have valid := r.valid k
      cases tagged : r.senderEvent k with
      | none =>
        rw [tagged] at valid
        exact stepMirror valid.1 ((r.configurationIsImmutable k).trans configured)
          ((modeAttachmentFixed r k).trans anchor) prior
      | some act =>
        have same := ((r.senderMoveAt k act).mp tagged).2.1
        rw [same]
        exact prior
  rcases mirror m with ⟨absent, ⟨old, active⟩, live⟩ | tracked
  · obtain ⟨x, found, epoch, stepless⟩ := visible
    have mode : NativeDrain.issueMode x = old := by
      unfold NativeDrain.issueMode RuleRunner.modeIsA2 at *
      rw [active] at stepless
      rw [stepless]
      cases old <;> rfl
    simp [RuleRunner.State.attachedControlAgrees, NativeDrain.State.ledger, absent, NativeDrain.world,
      found, epoch, mode, active, live]
  · simp [RuleRunner.State.attachedControlAgrees, NativeDrain.State.ledger, tracked]

private theorem reflectObservedKeepsFleet {f : TimedFleet.State} {i : IssueId} {m : OpaqueModeDrain.State}
    (visible : RuleRunner.observeMode f i m) : RuleRunner.reflectMode f i m = f := by
  obtain ⟨x, found, epoch, mode⟩ := visible
  let rows := f.fleet.engine.world.dispatch.issues
  let sameFields := fun y : Issue => { y with modeEpoch := m.epoch, stepless := RuleRunner.modeIsA2 m }
  have unchangedRow : sameFields x = x := by
    unfold sameFields
    rw [← epoch, ← mode]
  have unchangedTable : put rows i ((rows i).map sameFields) = rows := by
    change rows i = some x at found
    rw [found, Option.map_some, unchangedRow]
    funext j
    by_cases same : j = i
    · subst j
      simp [put, found]
    · simp [put, same]
  change { f with fleet := { f.fleet with engine := { f.fleet.engine with world := {
    f.fleet.engine.world with dispatch := { f.fleet.engine.world.dispatch with
      issues := put rows i ((rows i).map sameFields) } } } } } = f
  rw [unchangedTable]

private theorem attachedBootFrame {rules : Rules} {s t : RuleRunner.State} {limits : Limits}
    {i : IssueId} {p : Part} (step : RuleRunner.Step rules s p (.mode .boot) t)
    (attached : s.modeIssue = some i) (configured : s.native.limits = some limits) :
    t.fleet = s.fleet ∧ t.native.pendingInput = s.native.pendingInput ∧
      t.native.drain.rows = s.native.drain.rows ∧ (t.native.drain.ledger t.fleet i).process = .recovered := by
  cases step
  expose_names
  have both := Option.some.inj (bound.symm.trans attached)
  subst i
  cases move
  have stillObserved : RuleRunner.observeMode s.fleet issue { s.mode with process := .recovered } := by
    obtain ⟨x, found, epoch, mode⟩ := observes
    exact ⟨x, found, epoch, mode⟩
  refine ⟨reflectObservedKeepsFleet stillObserved, rfl, ?_, ?_⟩
  · simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
      NativeDrain.mirrorsControl, NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrants]
  · simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
      NativeDrain.mirrorsControl, NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrants,
      NativeDrain.State.ledger, put]

/-- This service schedules the configured attached route for the same issue;
its actual boot changes the process state, not the pending terminal payload. -/
theorem fairAttachedBoot (r : Runner Original) (i n : Nat) (limits : Limits)
    (attached : (r.state 0).modeIssue = some i)
    (fair : Services r .dispatch (· = .mode .boot))
    (configured : ∀ m, (r.state m).native.limits = some limits)
    (opportunities : ∀ k ≥ n, ∃ m ≥ k,
      ((r.state m).native.drain.ledger (timed (r.state m)) i).process = .crashed ∧
      (r.state m).attachedControlAgrees i ∧ (r.state m).keepsMode (r.state m).fleet ∧
      (r.state m).native.pendingInput = none) :
    ∃ m ≥ n, r.event m = .mode .boot ∧ (r.state (m + 1)).fleet = (r.state m).fleet ∧
      (r.state (m + 1)).native.pendingInput = (r.state m).native.pendingInput ∧
      (r.state (m + 1)).native.drain.rows = (r.state m).native.drain.rows ∧
      ((r.state (m + 1)).native.drain.ledger (timed (r.state (m + 1))) i).process = .recovered := by
  have sameIssue (m : Nat) : (r.state m).modeIssue = some i := (modeAttachmentFixed r m).trans attached
  obtain ⟨m, later, owned, taken⟩ := fair n (fun k after => by
    obtain ⟨m, past, down, aligned, mode, quiet⟩ := opportunities k after
    let s := r.state m
    have crashed : s.mode.process = .crashed := aligned.2.2.symm.trans down
    have agrees : (r.policy m).permitsAttachedMode s i .boot := by
      unfold RuleRunner.Rules.permitsAttachedMode
      change (match (r.state m).native.limits with
        | none => True
        | some _ => s.native.drain.permitsAttached s.fleet i (r.policy m).mode .boot ∧
            (NativeDrain.mirrorsControl .boot = true → s.attachedControlAgrees i))
      rw [configured m]
      exact ⟨trivial, fun _ => aligned⟩
    have normal : (r.policy m).allowsNormal s.native := by simp [s, RuleRunner.Rules.allowsNormal, quiet]
    have pinned : r.policy m = Original := by simp [Runner.policy]
    have urgency : RuleRunner.NativeUrgency.permits (r.policy m) s (.mode .boot) := by
      rw [pinned] at normal ⊢
      exact Or.inr (Or.inl normal)
    exact ⟨m, past, .mode .boot, _, rfl,
      .mode s (.boot s.mode crashed) (sameIssue m) (mode _ (sameIssue m)) agrees, urgency⟩)
  have boot := r.nativeStepAt m _ taken (by intro a bad; cases bad)
  rw [owned] at boot
  exact ⟨m, later, taken, attachedBootFrame boot (sameIssue m) (configured m)⟩

#print axioms modeAttachmentFixed
#print axioms fairAttachedBoot

end Engine.V7.Contracts.Proofs.R9
