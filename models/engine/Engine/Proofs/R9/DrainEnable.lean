import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem quietPriority (s : RuleRunner.State) (quiet : s.native.pendingInput = none)
    (event : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s event :=
  Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem nativeReflectionKeepsAttachment (s : RuleRunner.State) (i : Nat) (row : Issue)
    (mode : Mode) (epoch : Nat) (unattached : s.modeIssue ≠ some i) (keep : s.keepsMode s.fleet) :
    s.keepsMode (NativeDrain.reflect s.fleet i row mode epoch) := by
  intro j tracked
  have other : j ≠ i := fun same => unattached (same ▸ tracked)
  obtain ⟨before, found, birth, kind⟩ := keep j tracked
  refine ⟨before, ?_, birth, kind⟩
  change put (world s).dispatch.issues i _ j = some before
  simpa [put, other] using found

/-- A covered, live native drain offers the exact Dispatch conclusion at a
quiet sample even if the daemon's replay route is disconnected. -/
theorem nativeDrainConclusionEnabled (s : RuleRunner.State) (i epoch : Nat) (row : Issue)
    (old target : Mode) (abort : Bool) (unattached : s.modeIssue ≠ some i)
    (found : (world s).dispatch.issues i = some row) (storedEpoch : row.modeEpoch = epoch)
    (live : (s.native.drain.ledger s.fleet i).process ≠ .crashed)
    (phase : (s.native.drain.ledger s.fleet i).phase = .draining old target)
    (generation : (s.native.drain.ledger s.fleet i).epoch = epoch)
    (covered : s.native.drain.coveredAtSwitch s.fleet i (if abort then epoch + 1 else epoch))
    (dutiesCovered : s.native.dutyDrain.covered s.fleet i old (epoch - 1))
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) :
    let event := RuleRunner.Event.drain (if abort then .abortSwitch i epoch else .finishSwitch i epoch target)
    ∃ t, RuleRunner.Step Original s .dispatch event t ∧ RuleRunner.NativeUrgency.permits Original s event := by
  have typed : Original.permitsDutyConclusion s i (.draining old target) epoch :=
    Or.inr (Or.inr dutiesCovered)
  cases abort
  · exact ⟨_, .drain s rfl (.finishSwitch _ _ i row old target epoch found live phase generation storedEpoch covered)
      (nativeReflectionKeepsAttachment s i row target epoch unattached mode) (Or.inr (Or.inr unattached))
      (by simpa only [RuleRunner.Rules.permitsNativeDutyDrain, phase, generation] using typed),
      quietPriority s quiet _⟩
  · exact ⟨_, .drain s rfl (.abortSwitch _ _ i row old target epoch found live phase generation storedEpoch covered)
      (nativeReflectionKeepsAttachment s i row old (epoch + 1) unattached mode) (Or.inr (Or.inr unattached))
      (by simpa only [RuleRunner.Rules.permitsNativeDutyDrain, phase, generation] using typed),
      quietPriority s quiet _⟩

/-- A configured attached drain uses the single mirrored phase writer. The
finish checks both ledgers; the abort checks native coverage at its new epoch. -/
theorem attachedDrainConclusionEnabled (s : RuleRunner.State) (i epoch : Nat) (limits : Limits)
    (old target : Mode) (abort : Bool) (tracked : s.modeIssue = some i)
    (config : s.native.limits = some limits) (aligned : s.attachedControlAgrees i)
    (observed : RuleRunner.observeMode s.fleet i s.mode)
    (live : (s.native.drain.ledger s.fleet i).process ≠ .crashed)
    (phase : (s.native.drain.ledger s.fleet i).phase = .draining old target)
    (generation : (s.native.drain.ledger s.fleet i).epoch = epoch)
    (covered : s.native.drain.coveredAtSwitch s.fleet i (if abort then epoch + 1 else epoch))
    (dutiesCovered : s.native.dutyDrain.covered s.fleet i old (epoch - 1))
    (legacyCovered : abort = false → s.mode.covered) (quiet : s.native.pendingInput = none) :
    let event := RuleRunner.Event.mode (if abort then .abortSwitch epoch else .finishSwitch epoch target)
    ∃ t, RuleRunner.Step Original s .dispatch event t ∧ RuleRunner.NativeUrgency.permits Original s event := by
  have opaqueLive : s.mode.available := fun crashed => live (aligned.2.2.trans crashed)
  have opaquePhase : s.mode.phase = .draining old target := aligned.1.symm.trans phase
  have opaqueEpoch : epoch = s.mode.epoch := generation.symm.trans aligned.2.1
  have typed : Original.permitsDutyConclusion s i (.draining old target) epoch :=
    Or.inr (Or.inr dutiesCovered)
  cases abort
  · have guard : Original.permitsAttachedMode s i (.finishSwitch epoch target) := by
      rw [RuleRunner.Rules.permitsAttachedMode, config]
      exact ⟨Or.inl covered, fun _ => aligned⟩
    have dutyGuard : Original.permitsAttachedDutyDrain s i (.finishSwitch epoch target) := by
      change Original.permitsDutyConclusion s i s.mode.phase s.mode.epoch
      rw [opaquePhase, ← opaqueEpoch]
      exact typed
    exact ⟨_, .mode s (.finishSwitch s.mode old target epoch opaqueLive opaquePhase opaqueEpoch
      (Or.inl (legacyCovered rfl))) tracked observed guard dutyGuard, quietPriority s quiet _⟩
  · have guard : Original.permitsAttachedMode s i (.abortSwitch epoch) := by
      rw [RuleRunner.Rules.permitsAttachedMode, config]
      exact ⟨covered, fun _ => aligned⟩
    have dutyGuard : Original.permitsAttachedDutyDrain s i (.abortSwitch epoch) := by
      change Original.permitsDutyConclusion s i s.mode.phase s.mode.epoch
      rw [opaquePhase, ← opaqueEpoch]
      exact typed
    exact ⟨_, .mode s (.abortSwitch s.mode old target epoch opaqueLive opaquePhase opaqueEpoch)
      tracked observed guard dutyGuard, quietPriority s quiet _⟩

/-- A pre-fence receipt and any required start result enable the actual
same-address completion, including on an attached issue's native ledger. -/
theorem drainReceiptDispositionEnabled (s : RuleRunner.State) (i epoch receipt : Nat)
    (addr : NativeDrain.Addr) (source : OpaqueModeDrain.Effect)
    (live : NativeDrain.InDrain s.native.drain s.fleet i) (opened : NativeDrain.Open s.native.drain i addr source)
    (recorded : (s.native.drain.rows i).receipts addr = some receipt) (earlier : receipt < epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet i source receipt)
    (generation : (s.native.drain.ledger s.fleet i).epoch = epoch)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) :
    ∃ t, RuleRunner.Step Original s .dispatch (.drain (.complete i addr)) t ∧
      RuleRunner.NativeUrgency.permits Original s (.drain (.complete i addr)) ∧
      NativeDispositionSelects i epoch addr source s (.drain (.complete i addr)) ∧
      (t.native.drain.rows i).dispositions addr = some .completed := by
  obtain ⟨old, target, phase⟩ := live.2
  refine ⟨_, .drain s rfl (.complete _ _ i addr source receipt live opened recorded (generation.symm ▸ earlier) settled)
    mode (Or.inr (Or.inl rfl)), quietPriority s quiet _, ?_, ?_⟩
  · exact ⟨⟨old, target, phase⟩, generation, opened.1, opened.2.2.1, Or.inr (Or.inl rfl)⟩
  · simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]

/-- An unconsumed effect can be cancelled directly only after excluding a
live start and a held unanswered reservation for that exact address. -/
theorem drainCancellationEnabled (s : RuleRunner.State) (i epoch : Nat)
    (addr : NativeDrain.Addr) (source : OpaqueModeDrain.Effect)
    (live : NativeDrain.InDrain s.native.drain s.fleet i)
    (uncommitted : NativeDrain.Uncommitted s.native.drain i addr source)
    (notStart : NativeDrain.NoLiveStart s.fleet i addr)
    (notGrant : ∀ gen, addr.1 = .admissionGrant gen → ¬ NativeDrain.HeldPendingGrant s.fleet i addr.2)
    (generation : (s.native.drain.ledger s.fleet i).epoch = epoch)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) :
    ∃ t, RuleRunner.Step Original s .dispatch (.drain (.cancel i addr)) t ∧
      RuleRunner.NativeUrgency.permits Original s (.drain (.cancel i addr)) ∧
      NativeDispositionSelects i epoch addr source s (.drain (.cancel i addr)) ∧
      (t.native.drain.rows i).dispositions addr = some .cancelled := by
  obtain ⟨old, target, phase⟩ := live.2
  refine ⟨_, .drain s rfl (.cancel _ _ i addr source live uncommitted notStart notGrant)
    mode (Or.inr (Or.inl rfl)), quietPriority s quiet _, ?_, ?_⟩
  · exact ⟨⟨old, target, phase⟩, generation, uncommitted.1.1, uncommitted.1.2.2.1, Or.inl rfl⟩
  · simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]

#print axioms nativeDrainConclusionEnabled
#print axioms attachedDrainConclusionEnabled
#print axioms drainReceiptDispositionEnabled
#print axioms drainCancellationEnabled

end Engine.V7.Contracts.Proofs.R9
