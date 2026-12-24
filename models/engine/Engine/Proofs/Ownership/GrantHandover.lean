import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

def Concludes (s : RuleRunner.State) (e : RuleRunner.Event) (issue generation : Nat) : Prop :=
  (∃ epoch target, e = .drain (.finishSwitch issue epoch target) ∧ generation = epoch) ∨
  (∃ epoch, e = .drain (.abortSwitch issue epoch) ∧ generation = epoch + 1) ∨
  (s.modeIssue = some issue ∧
    ((∃ epoch target, e = .mode (.finishSwitch epoch target) ∧ generation = epoch) ∨
     (∃ epoch, e = .mode (.abortSwitch epoch) ∧ generation = epoch + 1)))

structure Conclusion (s t : RuleRunner.State) (p : Part) (e : RuleRunner.Event)
    (i generation : Nat) (mode : OpaqueModeDrain.Mode) : Prop where
  owner : p = .dispatch
  label : Concludes s e i generation
  ordered : (s.native.drain.ledger s.fleet i).epoch ≤ generation
  cover : s.native.drain.coveredAtSwitch s.fleet i generation
  rows : t.native.drain.rows = (s.native.drain.handoverGrants s.fleet i mode generation).rows
  reflection : ∃ x, (world t).dispatch.issues i = some x ∧ x.modeEpoch = generation ∧ NativeDrain.issueMode x = mode
  slots : (fleet t).occupied = (fleet s).occupied ∧ (world t).daemon.slots = (world s).daemon.slots
  durable : (fleet t).grants = (fleet s).grants ∧ (fleet t).grantReplies = (fleet s).grantReplies
  installed : (t.native.drain.ledger t.fleet i).phase = .active mode ∧
    (t.native.drain.ledger t.fleet i).epoch = generation ∧
    (t.native.drain.ledger t.fleet i).process ≠ .crashed ∧ t.native.pendingInput = s.native.pendingInput

private theorem certifiedHandover (r : Runner Original) (n issue generation id : Nat) (mode : OpaqueModeDrain.Mode)
    (exit : Conclusion (r.state n) (r.state (n+1)) (r.owner n) (r.event n) issue generation mode)
    (eligible : (r.state n).native.drain.canHandoverGrant (timed (r.state n)) issue generation id) :
    GrantHandoverAt r n issue id (((r.state n).native.drain.ledger (timed (r.state n)) issue).epoch - 1) generation := by
  let s := r.state n
  let t := r.state (n+1)
  let old := (s.native.drain.ledger s.fleet issue).epoch - 1
  have wrote := NativeDrain.State.handoverGrantExactly mode eligible
  obtain ⟨held, hasRow, noReceipt, noDisposition, newAddress⟩ := eligible
  have strict : old < generation := by
    have order := exit.ordered
    change (s.native.drain.ledger s.fleet issue).epoch ≤ generation at order
    have differs : old ≠ generation := by
      intro equal
      have same : s.native.drain.oldGrantAddr s.fleet issue id = (.admissionGrant generation, id) := by
        unfold NativeDrain.State.oldGrantAddr
        rw [show (s.native.drain.ledger s.fleet issue).epoch - 1 = generation from equal]
      exact hasRow (same.symm ▸ newAddress)
    change (s.native.drain.ledger s.fleet issue).epoch - 1 ≠ generation at differs
    omega
  have reply : (fleet t).grantReplies id = none := by
    rw [exit.durable.2]
    obtain ⟨_, _, _, _, _, _, pending, _⟩ := held
    exact pending
  obtain ⟨x, found, epoch, exactMode⟩ := exit.reflection
  refine ⟨exit.owner, exit.label, held, exit.slots.1, exit.slots.2, congrFun exit.durable.1 id,
    reply, strict, ?_, noReceipt, noDisposition, ?_, newAddress, x, found, epoch, ?_⟩
  · cases h : (s.native.drain.rows issue).effects (s.native.drain.oldGrantAddr s.fleet issue id) with
    | none => exact (hasRow h).elim
    | some effect => exact congrArg Option.isSome h
  · change (t.native.drain.rows issue).dispositions (s.native.drain.oldGrantAddr s.fleet issue id) = _
    rw [exit.rows]
    exact wrote.2.1
  · change (t.native.drain.rows issue).effects (.admissionGrant generation, id) = _
    rw [exit.rows, exactMode]
    exact wrote.1

private theorem preDispositionStayed (s : NativeDrain.State) (f : TimedFleet.State) (i generation : Nat)
    (mode : OpaqueModeDrain.Mode) (addr : NativeDrain.Addr) (d : OpaqueModeDrain.Disposition)
    (old : (s.rows i).dispositions addr = some d) :
    ((s.handoverGrants f i mode generation).rows i).dispositions addr = some d := by
  classical
  have excluded : ¬ (addr = s.oldGrantAddr f i addr.2 ∧ s.canHandoverGrant f i generation addr.2) := by
    rintro ⟨same, allowed⟩
    rw [same, allowed.2.2.2.1] at old
    cases old
  simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, excluded, old]

private theorem exactConclusionCoverage (r : Runner Original) (n issue generation : Nat) (mode : OpaqueModeDrain.Mode)
    (exit : Conclusion (r.state n) (r.state (n+1)) (r.owner n) (r.event n) issue generation mode)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (known : ((r.state n).native.drain.rows issue).effects addr = some effect)
    (address : NativeDrain.address effect = addr) :
    (∃ d, ((r.state n).native.drain.rows issue).dispositions addr = some d ∧
      ((r.state (n+1)).native.drain.rows issue).dispositions addr = some d) ∨
    ∃ old, addr = (.admissionGrant old, effect.id) ∧ GrantHandoverAt r n issue effect.id old generation := by
  rcases exit.cover.2.1 addr effect known with ⟨d, disposed⟩ | ⟨id, same, handed⟩
  · exact Or.inl ⟨d, disposed, by rw [exit.rows]; exact preDispositionStayed _ _ _ _ _ _ _ disposed⟩
  · have exactId : effect.id = id := congrArg Prod.snd (address.trans same)
    subst id
    exact Or.inr ⟨_, same, certifiedHandover r n issue generation effect.id mode exit handed⟩

private theorem nativeReflection (f : TimedFleet.State) (issue : Nat) (x : Issue)
    (mode : OpaqueModeDrain.Mode) (generation : Nat) :
    ∃ y, (NativeDrain.world (NativeDrain.reflect f issue x mode generation)).dispatch.issues issue = some y ∧
      y.modeEpoch = generation ∧ NativeDrain.issueMode y = mode := by
  let y : Issue := { x with stepless := decide (mode = .a2), modeEpoch := generation }
  refine ⟨y, by simp [NativeDrain.reflect, NativeDrain.world, put, y], rfl, ?_⟩
  cases mode <;> rfl

private theorem nativeFinishConclusion {s t : RuleRunner.State} {p issue epoch target}
    (edge : RuleRunner.Step Original s p (.drain (.finishSwitch issue epoch target)) t) :
    Conclusion s t p (.drain (.finishSwitch issue epoch target)) issue epoch target := by
  cases edge
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  expose_names
  refine ⟨rfl, Or.inl ⟨_, _, rfl, rfl⟩, Nat.le_of_eq (by assumption), by assumption,
    rfl, nativeReflection _ _ _ _ _, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩, ?_⟩
  simp [NativeDrain.State.setControl, NativeDrain.State.ledger, put]

private theorem nativeAbortConclusion {s t : RuleRunner.State} {p issue epoch}
    (edge : RuleRunner.Step Original s p (.drain (.abortSwitch issue epoch)) t) :
    ∃ restored, Conclusion s t p (.drain (.abortSwitch issue epoch)) issue (epoch+1) restored := by
  cases edge
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  expose_names
  refine ⟨_, rfl, Or.inr (Or.inl ⟨_, rfl, rfl⟩),
    Nat.le_trans (Nat.le_of_eq (by assumption)) (Nat.le_succ _), by assumption,
    rfl, nativeReflection _ _ _ _ _, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩, ?_⟩
  simp [NativeDrain.State.setControl, NativeDrain.State.ledger, put]

private theorem attachedReflection {s : RuleRunner.State} {issue : Nat} {next : OpaqueModeDrain.State}
    {target : OpaqueModeDrain.Mode}
    (before : RuleRunner.observeMode s.fleet issue s.mode) (active : next.phase = .active target) :
    ∃ y, (NativeDrain.world (RuleRunner.reflectMode s.fleet issue next)).dispatch.issues issue = some y ∧
      y.modeEpoch = next.epoch ∧ NativeDrain.issueMode y = target := by
  obtain ⟨x, known, _, _⟩ := before
  let y : Issue := { x with stepless := RuleRunner.modeIsA2 next, modeEpoch := next.epoch }
  refine ⟨y, ?_, rfl, ?_⟩
  · change put (world s).dispatch.issues issue ((world s).dispatch.issues issue |>.map _) issue = _
    simp [put, known, y]
  · unfold y RuleRunner.modeIsA2
    rw [active]
    cases target <;> rfl

private theorem attachedFinishConclusion {s t : RuleRunner.State} {p i epoch target limits}
    (edge : RuleRunner.Step Original s p (.mode (.finishSwitch epoch target)) t)
    (attached : s.modeIssue = some i) (configured : s.native.limits = some limits) :
    Conclusion s t p (.mode (.finishSwitch epoch target)) i epoch target := by
  cases edge
  expose_names
  have equal : issue = i := Option.some.inj (bound.symm.trans attached)
  subst issue
  cases move
  expose_names
  have gate : s.native.drain.permitsAttached s.fleet i .original (.finishSwitch epoch target) ∧
      s.attachedControlAgrees i := by
    simpa [RuleRunner.Rules.permitsAttachedMode, configured, NativeDrain.mirrorsControl] using drain
  have covered := gate.1.resolve_right (by intro mutant; cases mutant.1)
  have stamp : (s.native.drain.ledger s.fleet i).epoch = epoch := gate.2.2.1.trans current.symm
  refine ⟨rfl, Or.inr (Or.inr ⟨attached, Or.inl ⟨_, _, rfl, rfl⟩⟩), Nat.le_of_eq stamp,
    covered, ?_, ?_, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩, ?_⟩
  · simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.switchAttachedGrants,
      NativeDrain.State.followAttached, NativeDrain.mirrorsControl, NativeDrain.State.setControl, ← current]
  · rw [current]
    exact attachedReflection observes rfl
  · simpa [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
      NativeDrain.mirrorsControl, NativeDrain.State.setControl, NativeDrain.State.ledger, put, ← current,
      OpaqueModeDrain.State.available] using live

private theorem attachedAbortConclusion {s t : RuleRunner.State} {p i epoch limits}
    (edge : RuleRunner.Step Original s p (.mode (.abortSwitch epoch)) t)
    (attached : s.modeIssue = some i) (configured : s.native.limits = some limits) :
    ∃ restored, Conclusion s t p (.mode (.abortSwitch epoch)) i (epoch+1) restored := by
  cases edge
  expose_names
  have equal : issue = i := Option.some.inj (bound.symm.trans attached)
  subst issue
  cases move
  expose_names
  have gate : s.native.drain.permitsAttached s.fleet i .original (.abortSwitch epoch) ∧
      s.attachedControlAgrees i := by
    simpa [RuleRunner.Rules.permitsAttachedMode, configured, NativeDrain.mirrorsControl] using drain
  have stamp : (s.native.drain.ledger s.fleet i).epoch = epoch := gate.2.2.1.trans current.symm
  refine ⟨old, rfl, Or.inr (Or.inr ⟨attached, Or.inr ⟨_, rfl, rfl⟩⟩),
    Nat.le_trans (Nat.le_of_eq stamp) (Nat.le_succ _), gate.1, ?_, ?_, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩, ?_⟩
  · simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.switchAttachedGrants,
      NativeDrain.State.followAttached, NativeDrain.mirrorsControl, NativeDrain.State.setControl, ← current]
  · rw [current]
    exact attachedReflection observes rfl
  · simpa [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
      NativeDrain.mirrorsControl, NativeDrain.State.setControl, NativeDrain.State.ledger, put, ← current,
      OpaqueModeDrain.State.available] using live

private def ExactAddresses (s : NativeDrain.State) : Prop :=
  ∀ i address effect, (s.rows i).effects address = some effect → NativeDrain.address effect = address

private theorem capturesExactAddresses {s : NativeDrain.State} {f t : TimedFleet.State} {e : TimedFleet.Event}
    (known : ExactAddresses s)
    (queue : ∀ i addr effect, NativeDrain.captureQueue s f t e i addr = some effect →
      NativeDrain.address effect = addr) :
    ExactAddresses (s.afterFleet f e t) := by
  intro i addr effect wrote
  change (NativeDrain.captureQueue s f t e i addr).orElse (fun _ => (s.rows i).effects addr) = some effect at wrote
  cases captured : NativeDrain.captureQueue s f t e i addr with
  | none => exact known i addr effect (by simpa [captured] using wrote)
  | some entry =>
    exact queue i addr effect (captured.trans (show some entry = some effect by simpa [captured, Option.orElse] using wrote))

private theorem handsExactAddresses (s : NativeDrain.State) (f : TimedFleet.State)
    (issue generation : Nat) (mode : OpaqueModeDrain.Mode) (old : ExactAddresses s) :
    ExactAddresses (s.handoverGrants f issue mode generation) := by
  classical
  intro i ⟨kind, id⟩ effect wrote
  by_cases owns : i = issue
  · subst i
    by_cases allowed : kind = .admissionGrant generation ∧ s.canHandoverGrant f issue generation id
    · have exactRow : (⟨id, .admissionGrant generation, mode, generation⟩ : OpaqueModeDrain.Effect) = effect :=
        Option.some.inj (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, allowed] using wrote)
      subst effect
      exact congrArg (fun k : OpaqueModeDrain.Kind => (k, id)) allowed.1.symm
    · exact old issue (kind, id) effect
        (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, allowed] using wrote)
  · exact old i (kind, id) effect (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, owns] using wrote)

private theorem setRowsExactAddresses (s : NativeDrain.State) (i : Nat) (row : NativeDrain.Rows)
    (effects : row.effects = (s.rows i).effects) (old : ExactAddresses s) :
    ExactAddresses (s.setRows i row) := by
  intro j addr effect wrote
  by_cases same : j = i
  · subst j
    exact old i addr effect (by simpa [NativeDrain.State.setRows, effects] using wrote)
  · exact old j addr effect (by simpa [NativeDrain.State.setRows, same] using wrote)

private theorem nativeExactAddresses {s next : NativeDrain.State} {f t p e}
    (move : NativeDrain.Step s f p e next t) (old : ExactAddresses s) : ExactAddresses next := by
  cases move <;> first
  | exact old
  | exact handsExactAddresses _ _ _ _ _ old
  | exact setRowsExactAddresses _ _ _ rfl old
  | (expose_names; exact capturesExactAddresses old (fun i addr effect q => (capture.queue i addr effect q).1))

private theorem attachedExactAddresses (s : RuleRunner.NativeState) (f : TimedFleet.State) (i : IssueId)
    (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) (old : ExactAddresses s.drain) :
    ExactAddresses (s.afterAttachedMode f i mode e).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    suffices rows : ExactAddresses (s.drain.switchAttachedGrants f i mode e) by split <;> exact rows
    cases e <;> simp only [NativeDrain.State.switchAttachedGrants] <;>
      try exact old <;> try exact handsExactAddresses _ _ _ _ _ old
    case finishSwitch => exact handsExactAddresses s.drain f i mode.epoch _ old
    case abortSwitch =>
      cases mode.phase <;>
        first | exact old | exact handsExactAddresses s.drain f i mode.epoch _ old
  · exact old

private theorem fleetExactAddresses {rules : Rules} {s : RuleRunner.State} {t : TimedFleet.State} {e}
    (guard : rules.permitsDrainFleet s e t) (old : ExactAddresses s.native.drain) :
    ExactAddresses (s.native.captureFleet s.fleet e t).drain := by
  cases config : s.native.limits with
  | none => simpa [RuleRunner.NativeState.captureFleet, config] using old
  | some limits =>
    have exactGuard : s.native.drain.permitsFleet s.fleet e t rules.mode := by
      simpa only [RuleRunner.Rules.permitsDrainFleet, config] using guard
    simpa [RuleRunner.NativeState.captureFleet, config] using
      (capturesExactAddresses old (fun i addr effect q => (exactGuard.2.1 i addr effect q).1))

private theorem gapExactAddresses {rules : Rules} {s : RuleRunner.State} {t : TimedFleet.State} {e}
    (guard : rules.permitsDrainGap s e t) (old : ExactAddresses s.native.drain) :
    ExactAddresses (s.native.captureGap s.fleet e t).drain := by
  cases e with
  | fleet event =>
    cases configured : s.native.limits with
    | none => simpa only [RuleRunner.NativeState.captureGap, configured] using old
    | some limits =>
      have ready : rules.permitsDrainFleet s event t := by
        simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, configured] using guard
      simpa only [RuleRunner.NativeState.captureGap, configured] using fleetExactAddresses ready old
  | _ =>
    cases configured : s.native.limits <;>
      simpa [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, configured] using old

private theorem stepExactAddresses {rules : Rules} {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step rules s p e t) (old : ExactAddresses s.native.drain) :
    ExactAddresses t.native.drain := by
  cases move <;> first
  | exact old
  | exact fleetExactAddresses (by assumption) old
  | exact gapExactAddresses (by assumption) old
  | exact nativeExactAddresses (by assumption) old
  | exact attachedExactAddresses _ _ _ _ _ old
  | (cases ‹RuleRunner.Ingress› <;> exact old)
  | (unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact old)

theorem effectRowHasExactAddress (r : Runner Original) (boot : Boots r) (n issue : Nat)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (found : ((r.state n).native.drain.rows issue).effects addr = some effect) :
    NativeDrain.address effect = addr := by
  have all : ∀ k, ExactAddresses (r.state k).native.drain := by
    intro k
    induction k with
    | zero =>
      rw [boot.2.2.2.2.2]
      intro _ _ _ impossible
      cases impossible
    | succ k ih =>
      cases tag : r.senderEvent k with
      | some a => rw [((r.senderMoveAt k a).mp tag).2.1]; exact ih
      | none =>
        have valid := r.valid k
        rw [tag] at valid
        exact stepExactAddresses valid.1 ih
  exact all n issue addr effect found

#print axioms effectRowHasExactAddress

theorem certifiedConclusionAt (r : Runner Original) (n i generation : Nat)
    (configured : (r.state n).native.limits = some limits) (selected : Concludes (r.state n) (r.event n) i generation) :
    ∃ mode, Conclusion (r.state n) (r.state (n+1)) (r.owner n) (r.event n) i generation mode := by
  have original : r.policy n = Original := by simp [Runner.policy]
  rcases selected with ⟨epoch, target, label, rfl⟩ | ⟨epoch, label, rfl⟩ |
    ⟨attached, ⟨epoch, target, label, rfl⟩ | ⟨epoch, label, rfl⟩⟩
  · have step := r.nativeStepAt n _ label (by intro a impossible; cases impossible)
    rw [original] at step
    rw [label]
    exact ⟨target, nativeFinishConclusion step⟩
  · have step := r.nativeStepAt n _ label (by intro a impossible; cases impossible)
    rw [original] at step
    rw [label]
    exact nativeAbortConclusion step
  · have step := r.nativeStepAt n _ label (by intro a impossible; cases impossible)
    rw [original] at step
    rw [label]
    exact ⟨target, attachedFinishConclusion step attached configured⟩
  · have step := r.nativeStepAt n _ label (by intro a impossible; cases impossible)
    rw [original] at step
    rw [label]
    exact attachedAbortConclusion step attached configured

#print axioms certifiedConclusionAt

theorem coveredDispositionAtConclusion (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n i generation : Nat) (configured : (r.state n).native.limits = some limits)
    (selected : Concludes (r.state n) (r.event n) i generation)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (queued : ((project r input).modeLedger n i).effects addr = some effect) :
    (∃ d, ((project r input).modeLedger n i).nativeDispositions addr = some d ∧
      ((project r input).modeLedger (n+1) i).nativeDispositions addr = some d) ∨
    ∃ old new, addr = (.admissionGrant old, effect.id) ∧ GrantHandoverAt r n i effect.id old new := by
  have still := ((r.configurationIsImmutable (n+1)).trans (r.configurationIsImmutable n).symm).trans configured
  have known : ((r.state n).native.drain.rows i).effects addr = some effect := by
    simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, configured] using queued
  obtain ⟨mode, exactEdge⟩ := certifiedConclusionAt r n i generation configured selected
  rcases exactConclusionCoverage r n i generation mode exactEdge addr effect known
    (effectRowHasExactAddress r boot n i addr effect known) with ⟨d, before, after⟩ | ⟨old, same, moved⟩
  · exact Or.inl ⟨d,
      by simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, configured] using before,
      by simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, still] using after⟩
  · exact Or.inr ⟨old, generation, same, moved⟩

#print axioms coveredDispositionAtConclusion

private theorem handoverWrite {s : NativeDrain.State} {f : TimedFleet.State} {owner generation issue}
    {mode : OpaqueModeDrain.Mode} {addr : NativeDrain.Addr} {new : Nat}
    (before : (s.rows issue).dispositions addr ≠ some (.grantHandedOver new))
    (after : ((s.handoverGrants f owner mode generation).rows issue).dispositions addr =
      some (.grantHandedOver new)) :
    issue = owner ∧ new = generation ∧ addr = s.oldGrantAddr f issue addr.2 ∧
      s.canHandoverGrant f issue new addr.2 := by
  classical
  by_cases atOwner : issue = owner
  · subst owner
    by_cases allowed : addr = s.oldGrantAddr f issue addr.2 ∧ s.canHandoverGrant f issue generation addr.2
    · have sameWrite : some (.grantHandedOver generation : OpaqueModeDrain.Disposition) =
          some (.grantHandedOver new) := by
        have stored := (NativeDrain.State.handoverGrantExactly mode allowed.2).2.1
        exact stored.symm.trans ((congrArg (fun a => ((s.handoverGrants f issue mode generation).rows issue).dispositions a)
          allowed.1).symm.trans after)
      have equal := OpaqueModeDrain.Disposition.grantHandedOver.inj (Option.some.inj sameWrite)
      subst new
      exact ⟨rfl, rfl, allowed.1, allowed.2⟩
    · exact (before (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, allowed] using after)).elim
  · have stable : (s.rows issue).dispositions addr = some (.grantHandedOver new) := by
      simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, atOwner] using after
    exact (before stable).elim

private def HandoverOrigin (s t : RuleRunner.State) (event : RuleRunner.Event) (issue : IssueId) : Prop :=
  ∀ addr new, (s.native.drain.rows issue).dispositions addr ≠ some (.grantHandedOver new) →
    (t.native.drain.rows issue).dispositions addr = some (.grantHandedOver new) →
    Concludes s event issue new ∧ addr = s.native.drain.oldGrantAddr s.fleet issue addr.2 ∧
      s.native.drain.canHandoverGrant s.fleet issue new addr.2

private theorem unchangedHandover {s t : RuleRunner.State} {e i}
    (same : (t.native.drain.rows i).dispositions = (s.native.drain.rows i).dispositions) :
    HandoverOrigin s t e i := by
  intro addr new different written
  rw [same] at written
  exact (different written).elim

private theorem capturedKeepsDispositions (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (event : TimedFleet.Event) (i : Nat) :
    ((s.captureFleet f event t).drain.rows i).dispositions = (s.drain.rows i).dispositions := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapKeepsDispositions (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (event : GapControls.Event) (i : Nat) :
    ((s.captureGap f event t).drain.rows i).dispositions = (s.drain.rows i).dispositions := by
  unfold RuleRunner.NativeState.captureGap
  split <;> first | rfl | (cases event <;> first | rfl | exact capturedKeepsDispositions _ _ _ _ _)

private theorem differentOrdinaryWrite {s : NativeDrain.State} {i issue : Nat} {old addr : NativeDrain.Addr}
    {d : OpaqueModeDrain.Disposition} {new : Nat}
    (ordinary : d ≠ .grantHandedOver new) :
    ((s.setRows i ((s.rows i).dispose old d)).rows issue).dispositions addr = some (.grantHandedOver new) →
    (s.rows issue).dispositions addr = some (.grantHandedOver new) := by
  intro wrote
  by_cases branch : issue = i
  · subst issue
    have updated : put (s.rows i).dispositions old (some d) addr = some (.grantHandedOver new) := by
      simpa [NativeDrain.State.setRows, NativeDrain.Rows.dispose] using wrote
    by_cases hit : addr = old
    · rw [put, ite_eq_left hit] at updated
      exact (ordinary (Option.some.inj updated)).elim
    · rwa [put, ite_eq_right hit] at updated
  · simpa [NativeDrain.State.setRows, branch] using wrote

private theorem fromNativeHandover {s t : NativeDrain.State} {f g p e} {issue : Nat} {addr new}
    (move : NativeDrain.Step s f p e t g)
    (fresh : (s.rows issue).dispositions addr ≠ some (.grantHandedOver new))
    (wrote : (t.rows issue).dispositions addr = some (.grantHandedOver new)) :
    ((∃ epoch target, e = .finishSwitch issue epoch target ∧ new = epoch) ∨
      (∃ epoch, e = .abortSwitch issue epoch ∧ new = epoch + 1)) ∧
      addr = s.oldGrantAddr f issue addr.2 ∧ s.canHandoverGrant f issue new addr.2 := by
  cases move <;> try exact (fresh wrote).elim
  case finishSwitch =>
    obtain ⟨rfl, rfl, exactAddr, eligible⟩ := handoverWrite fresh wrote
    exact ⟨Or.inl ⟨_, _, rfl, rfl⟩, exactAddr, eligible⟩
  case abortSwitch =>
    obtain ⟨rfl, rfl, exactAddr, eligible⟩ := handoverWrite fresh wrote
    exact ⟨Or.inr ⟨_, rfl, rfl⟩, exactAddr, eligible⟩
  case authorizeStartCancellation =>
    expose_names
    exact (fresh (by by_cases same : issue = i <;> simpa [NativeDrain.State.setRows, same] using wrote)).elim
  case transfer =>
    expose_names
    have ordinary : OpaqueModeDrain.Disposition.transferred (s.transferTime f (x.key i) effect).clock ≠
        .grantHandedOver new := by
      intro different
      cases different
    apply (fresh ?_).elim
    apply differentOrdinaryWrite (s := s) (i := i) (old := a) ordinary
    by_cases same : issue = i <;> simpa [NativeDrain.State.setRows, same] using wrote
  all_goals exact (fresh (differentOrdinaryWrite (by intro mismatch; cases mismatch) wrote)).elim

private theorem originalHandoverOrigin {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p e t) (issue : Nat) : HandoverOrigin s t e issue := by
  cases edge <;> try exact unchangedHandover rfl
  case mode =>
    expose_names
    intro addr new fresh wrote
    change ((s.native.afterAttachedMode s.fleet _ t e).drain.rows issue).dispositions addr = _ at wrote
    unfold RuleRunner.NativeState.afterAttachedMode NativeDrain.State.followAttached at wrote
    split at wrote
    · have back : ((s.native.drain.switchAttachedGrants s.fleet issue_1 t e).rows issue).dispositions addr =
          some (.grantHandedOver new) := by
        split at wrote <;> exact wrote
      cases move <;> try exact (fresh back).elim
      case finishSwitch =>
        obtain ⟨same, newEpoch, exactAddr, eligible⟩ := handoverWrite fresh back
        subst issue
        expose_names
        have stamped : new = epoch := newEpoch.trans current.symm
        exact ⟨Or.inr (Or.inr ⟨bound, Or.inl ⟨_, _, rfl, stamped⟩⟩), exactAddr, eligible⟩
      case abortSwitch =>
        obtain ⟨same, newEpoch, exactAddr, eligible⟩ := handoverWrite fresh back
        subst issue
        expose_names
        have stamped : new = epoch + 1 :=
          newEpoch.trans (congrArg (fun k : Nat => k + 1) current.symm)
        exact ⟨Or.inr (Or.inr ⟨bound, Or.inr ⟨_, rfl, stamped⟩⟩), exactAddr, eligible⟩
    · exact (fresh wrote).elim
  case drain =>
    intro addr generation fresh wrote
    obtain ⟨event, known, eligible⟩ := fromNativeHandover (by assumption) fresh wrote
    rcases event with ⟨epoch, target, label, exactGen⟩ | ⟨epoch, label, exactGen⟩
    · exact ⟨Or.inl ⟨epoch, target, congrArg RuleRunner.Event.drain label, exactGen⟩, known, eligible⟩
    · exact ⟨Or.inr (Or.inl ⟨epoch, congrArg RuleRunner.Event.drain label, exactGen⟩), known, eligible⟩
  case gap => exact unchangedHandover (gapKeepsDispositions _ _ _ _ _)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact unchangedHandover rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact unchangedHandover rfl
  all_goals exact unchangedHandover (capturedKeepsDispositions _ _ _ _ _)

theorem handoverDispositionSafety (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n i new : Nat) (configured : (r.state n).native.limits = some limits) (addr : NativeDrain.Addr)
    (present : ((project r input).modeLedger (n+1) i).nativeDispositions addr = some (.grantHandedOver new))
    (different : ((project r input).modeLedger n i).nativeDispositions addr ≠ some (.grantHandedOver new)) :
    ((project r input).modeLedger n i).nativeDispositions addr = none ∧
    ∃ effect, ((project r input).modeLedger n i).effects addr = some effect ∧
      ∃ old, addr = (.admissionGrant old, effect.id) ∧ GrantHandoverAt r n i effect.id old new := by
  have still := ((r.configurationIsImmutable (n+1)).trans (r.configurationIsImmutable n).symm).trans configured
  have prior : ((r.state n).native.drain.rows i).dispositions addr ≠ some (.grantHandedOver new) := by
    simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, configured] using different
  have next : ((r.state (n+1)).native.drain.rows i).dispositions addr = some (.grantHandedOver new) := by
    simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, still] using present
  have origin : HandoverOrigin (r.state n) (r.state (n+1)) (r.event n) i := by
    cases byTag : r.senderEvent n with
    | some a =>
      rw [((r.senderMoveAt n a).mp byTag).2.1]
      exact unchangedHandover rfl
    | none =>
      have edge := r.valid n
      rw [byTag] at edge
      exact originalHandoverOrigin (by simpa only [Runner.policy, ite_self] using edge.1) i
  obtain ⟨event, sameAddr, eligible⟩ := origin addr new prior next
  obtain ⟨mode, exit⟩ := certifiedConclusionAt r n i new configured event
  have moved := certifiedHandover r n i new addr.2 mode exit eligible
  have unset : ((r.state n).native.drain.rows i).dispositions addr = none := by
    rw [sameAddr]
    exact eligible.2.2.2.1
  have someRow : ((r.state n).native.drain.rows i).effects addr ≠ none := by
    rw [sameAddr]
    exact eligible.2.1
  cases known : ((r.state n).native.drain.rows i).effects addr with
  | none => exact (someRow known).elim
  | some effect =>
    have index : effect.id = addr.2 := congrArg Prod.snd (effectRowHasExactAddress r boot n i addr effect known)
    refine ⟨by simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, configured] using unset, effect,
      by simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, configured] using known,
      ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch - 1, ?_, ?_⟩
    · rw [index]
      exact sameAddr
    · rwa [index]

#print axioms handoverDispositionSafety

end Engine.V7.Contracts.Ownership
