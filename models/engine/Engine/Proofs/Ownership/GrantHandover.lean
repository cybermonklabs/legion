import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

def Concludes (s : RuleRunner.State) (e : RuleRunner.Event) (issue generation : Nat) : Prop :=
  (∃ epoch target, e = .drain (.finishSwitch issue epoch target) ∧ generation = epoch) ∨
  (∃ epoch, e = .drain (.abortSwitch issue epoch) ∧ generation = epoch + 1) ∨
  (s.modeIssue = some issue ∧
    ((∃ epoch target, e = .mode (.finishSwitch epoch target) ∧ generation = epoch) ∨
     (∃ epoch, e = .mode (.abortSwitch epoch) ∧ generation = epoch + 1)))

private structure Conclusion (s t : RuleRunner.State) (p : Part) (e : RuleRunner.Event)
    (i generation : Nat) (mode : OpaqueModeDrain.Mode) : Prop where
  owner : p = .dispatch
  label : Concludes s e i generation
  ordered : (s.native.drain.ledger s.fleet i).epoch ≤ generation
  cover : s.native.drain.coveredAtSwitch s.fleet i generation
  rows : t.native.drain.rows = (s.native.drain.handoverGrants s.fleet i mode generation).rows
  reflection : ∃ x, (world t).dispatch.issues i = some x ∧ x.modeEpoch = generation ∧ NativeDrain.issueMode x = mode
  slots : (fleet t).occupied = (fleet s).occupied ∧ (world t).daemon.slots = (world s).daemon.slots
  durable : (fleet t).grants = (fleet s).grants ∧ (fleet t).grantReplies = (fleet s).grantReplies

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
  rcases exit.cover.2 addr effect known with ⟨d, disposed⟩ | ⟨id, same, handed⟩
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
  exact ⟨rfl, Or.inl ⟨_, _, rfl, rfl⟩, Nat.le_of_eq (by assumption), by assumption,
    rfl, nativeReflection _ _ _ _ _, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩⟩

private theorem nativeAbortConclusion {s t : RuleRunner.State} {p issue epoch}
    (edge : RuleRunner.Step Original s p (.drain (.abortSwitch issue epoch)) t) :
    ∃ restored, Conclusion s t p (.drain (.abortSwitch issue epoch)) issue (epoch+1) restored := by
  cases edge
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  expose_names
  exact ⟨_, rfl, Or.inr (Or.inl ⟨_, rfl, rfl⟩),
    Nat.le_trans (Nat.le_of_eq (by assumption)) (Nat.le_succ _), by assumption,
    rfl, nativeReflection _ _ _ _ _, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩⟩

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
    covered, ?_, ?_, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩⟩
  · simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.switchAttachedGrants,
      NativeDrain.State.followAttached, NativeDrain.mirrorsControl, NativeDrain.State.setControl, ← current]
  · rw [current]
    exact attachedReflection observes rfl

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
    Nat.le_trans (Nat.le_of_eq stamp) (Nat.le_succ _), gate.1, ?_, ?_, ⟨rfl, rfl⟩, ⟨rfl, rfl⟩⟩
  · simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.switchAttachedGrants,
      NativeDrain.State.followAttached, NativeDrain.mirrorsControl, NativeDrain.State.setControl, ← current]
  · rw [current]
    exact attachedReflection observes rfl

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
  | some entry => exact queue i addr effect (by rw [captured] at wrote; exact wrote)

private theorem handsExactAddresses (s : NativeDrain.State) (f : TimedFleet.State)
    (issue generation : Nat) (mode : OpaqueModeDrain.Mode) (old : ExactAddresses s) :
    ExactAddresses (s.handoverGrants f issue mode generation) := by
  intro i ⟨kind, id⟩ effect wrote
  by_cases owns : i = issue
  · subst i
    change (if kind = .admissionGrant generation ∧ s.canHandoverGrant f issue generation id then
      some (⟨id, .admissionGrant generation, mode, generation⟩ : OpaqueModeDrain.Effect)
      else (s.rows issue).effects (kind, id)) = some effect at wrote
    split at wrote
    · rename_i h
      have exactRow := Option.some.inj wrote
      subst effect
      exact congrArg (fun k : OpaqueModeDrain.Kind => (k, id)) h.1.symm
    · exact old issue (kind, id) effect wrote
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
    cases e <;> first | exact old | exact handsExactAddresses _ _ _ _ _ old
    case abortSwitch =>
      cases h : mode.phase <;>
        simp only [NativeDrain.State.switchAttachedGrants, h] <;>
        first | exact old | exact handsExactAddresses _ _ _ _ _ old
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
    cases configured : s.native.limits <;> simpa [RuleRunner.NativeState.captureGap, configured] using old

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

private theorem certifiedConclusionAt (r : Runner Original) (n i generation : Nat)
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

end Engine.V7.Contracts.Ownership
