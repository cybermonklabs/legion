import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def tick (s : RuleRunner.State) : RuleRunner.State :=
  let next := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := next, native := s.native.captureFleet s.fleet .tick next }

private theorem tickDoesNotTouchDrain (d : NativeDrain.State) (before after : TimedFleet.State) :
    d.afterFleet before .tick after = d := by
  have frames : (d.afterFleet before .tick after).rows = d.rows := by
    funext i
    have effects : (fun a => (NativeDrain.captureQueue d before after .tick i a).orElse
        (fun _ => (d.rows i).effects a)) = (d.rows i).effects := by
      funext a
      obtain ⟨kind, id⟩ := a
      cases kind <;> rfl
    have receipts : (fun a => if NativeDrain.captureCommit before after .tick i a then
        ((d.rows i).effects a).map OpaqueModeDrain.Effect.epoch else (d.rows i).receipts a) =
        (d.rows i).receipts := by
      funext a
      obtain ⟨kind, id⟩ := a
      cases kind <;> rfl
    unfold NativeDrain.State.afterFleet
    dsimp only
    rw [effects, receipts]
  calc
    d.afterFleet before .tick after = { d with rows := (d.afterFleet before .tick after).rows } := rfl
    _ = { d with rows := d.rows } := by rw [frames]
    _ = d := by cases d; rfl

private theorem tickDrain (s : RuleRunner.State) : (tick s).native.drain = s.native.drain := by
  unfold tick RuleRunner.NativeState.captureFleet
  split
  · exact tickDoesNotTouchDrain _ _ _
  · rfl

private theorem tickBuffer (s : RuleRunner.State) : (tick s).native.pendingInput = s.native.pendingInput := by
  unfold tick RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem tickStep (s : RuleRunner.State) (free : s.gap = none)
    (quiet : s.native.pendingInput = none) (stable : s.keepsMode s.fleet) :
    ComposedStep Original s {} .daemon (.fleet .tick) none (tick s) {} := by
  have native : Original.permitsNativeFleet s .tick (tick s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial⟩
  have drain : Original.permitsDrainFleet s .tick (tick s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, id⟩ effect captured
        cases kind <;> cases captured
      · rintro i ⟨kind, id⟩ captured
        cases kind <;> cases captured
  exact ⟨.fleet s (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode stable)
    free trivial (Or.inl rfl) native drain, rfl,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

private def snapshots (s : RuleRunner.State) : Nat → RuleRunner.State
  | 0 => s
  | n + 1 => tick (snapshots s n)

private theorem snapshotFrame (s : RuleRunner.State) (n : Nat) :
    (snapshots s n).fleet.fleet = s.fleet.fleet ∧ (snapshots s n).native.drain = s.native.drain ∧
    (snapshots s n).gap = s.gap ∧ (snapshots s n).native.pendingInput = s.native.pendingInput ∧
    (snapshots s n).modeIssue = s.modeIssue ∧ (snapshots s n).mode = s.mode := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  | succ n prior =>
    exact ⟨prior.1, (tickDrain _).trans prior.2.1, prior.2.2.1,
      (tickBuffer _).trans prior.2.2.2.1, prior.2.2.2.2.1, prior.2.2.2.2.2⟩

private def ticksOnly (s : RuleRunner.State) (free : s.gap = none)
    (quiet : s.native.pendingInput = none) (stable : s.keepsMode s.fleet) : Runner Original where
  state := snapshots s
  event _ := .fleet .tick
  owner _ := .daemon
  sender _ := {}
  senderEvent _ := none
  valid n := by
    obtain ⟨same, _, untracked, empty, owner, mode⟩ := snapshotFrame s n
    apply tickStep _ (untracked.trans free) (empty.trans quiet)
    intro i attached
    obtain ⟨row, found, epoch, modeMatches⟩ := stable i (owner.symm.trans attached)
    exact ⟨row, by simpa only [same] using found, by rw [mode]; exact epoch, by rw [mode]; exact modeMatches⟩

/-- The clock can run without covering a drain. The negative has actual
composed tick edges, preserves the exact reservation and reply slot, and
never selects the otherwise executable finish/abort handler. -/
theorem clockDoesNotSupplyDrainConclusion (s : RuleRunner.State) (free : s.gap = none)
    (quiet : s.native.pendingInput = none) (stable : s.keepsMode s.fleet)
    (issue epoch id : Nat) (reservation : Admission.Reservation)
    (stored : s.fleet.fleet.grants id = some reservation) (pending : s.fleet.fleet.grantReplies id = none)
    (offered : ∀ k, ∃ e t,
      ((∃ target, e = .drain (.finishSwitch issue epoch target)) ∨ e = .drain (.abortSwitch issue epoch)) ∧
      RuleRunner.Step Original (snapshots s k) .dispatch e t ∧
      RuleRunner.NativeUrgency.permits Original (snapshots s k) e) :
    ∃ r : Runner Original,
      (∀ n, (fleet (r.state n)).grants id = some reservation ∧ (fleet (r.state n)).grantReplies id = none) ∧
      ¬ DrainConclusionService r := by
  let r := ticksOnly s free quiet stable
  refine ⟨r, ?_, ?_⟩
  · intro n
    change (snapshots s n).fleet.fleet.grants id = some reservation ∧ _
    exact ⟨(congrArg (fun f : Fleet.State => f.grants id) (snapshotFrame s n).1).trans stored,
      (congrArg (fun f : Fleet.State => f.grantReplies id) (snapshotFrame s n).1).trans pending⟩
  · intro service
    obtain ⟨m, _, chosen, _⟩ := service issue epoch 0 (fun k _ => by
      obtain ⟨e, t, exactEdge, step, urgency⟩ := offered k
      refine ⟨k, Nat.le_refl k, e, t, ?_, step, urgency⟩
      exact exactEdge.imp (fun finish => finish) Or.inl)
    cases chosen

#print axioms clockDoesNotSupplyDrainConclusion

end Engine.V7.Contracts.Proofs.R9
