import Engine.Proofs.R9.QuietSample
import Engine.Proofs.R9.Terminal

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A plain cut needs no replay connection. A tracked cut can dispatch its
ordinary native daemon handlers only with this exact cursor connected. -/
def ReplayOnline (s : RuleRunner.State) : Prop :=
  ∀ cursor, s.gap = some cursor → (cursor.withFleet s.fleet).connected = true

private theorem reconnectOffered (s : RuleRunner.State) (cursor : GapControls.Cursor) (limits : Limits)
    (config : s.native.limits = some limits) (located : s.gap = some cursor)
    (offline : (cursor.withFleet s.fleet).connected = false) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet) :
    ∃ e t, (∃ mark, e = .gap (.reconnect mark)) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  let replay := cursor.withFleet s.fleet
  refine ⟨.gap (.reconnect replay.published), _, ⟨_, rfl⟩,
    .gap s located (.reconnect replay (Or.inl offline)) ?_ trivial ?_ ?_, ?_⟩
  · exact RuleRunner.State.keepsModeAtOfKeepsMode mode
  · simp [RuleRunner.Rules.permitsNativeGap, config]
  · simp [RuleRunner.Rules.permitsDrainGap, config]
  · exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem reconnectLeavesQuietOnline {s t : RuleRunner.State} {mark : Nat} (limits : Limits)
    (config : s.native.limits = some limits) (step : RuleRunner.Step Original s .daemon (.gap (.reconnect mark)) t)
    (quiet : s.native.pendingInput = none) : t.native.pendingInput = none ∧ ReplayOnline t := by
  cases step
  expose_names
  cases move
  case reconnect =>
    constructor
    · simpa [RuleRunner.NativeState.captureGap, config, GapControls.State.reconcile,
        RuleRunner.NativeState.afterFleet] using quiet
    · intro cursor found
      have same := Option.some.inj found
      subst cursor
      rfl
  case skipSnapshot =>
    expose_names
    cases mutant

/-- In every suffix after mode agreement holds, an ordinary routed daemon
handler has a quiet connected sample. Service schedules the actual
reconnect event; an urgent buffered input cannot substitute for it. -/
theorem nextQuietReplaySample (r : Runner Original) (limits : Limits) (envoy : EnvoyService r)
    (configured : ∀ n, (r.state n).native.limits = some limits)
    (origin k : Nat) (lower : origin ≤ k) (mode : (r.state origin).keepsMode (r.state origin).fleet) :
    ∃ m ≥ k, (r.state m).native.pendingInput = none ∧ ReplayOnline (r.state m) := by
  apply Classical.byContradiction
  intro noOnline
  have recurrent (j : Nat) (since : k ≤ j) :
      ∃ m ≥ j, ∃ e t, (∃ mark, e = .gap (.reconnect mark)) ∧
        RuleRunner.Step (r.policy m) (r.state m) .daemon e t ∧ RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e := by
    obtain ⟨m, later, quiet⟩ := nextQuietSample r limits j configured
    have enough := Nat.le_trans since later
    have offline : ¬ ReplayOnline (r.state m) := fun online => noOnline ⟨m, enough, quiet, online⟩
    by_cases present : (r.state m).gap = none
    · exact (offline (fun c h => by rw [present] at h; cases h)).elim
    · cases tracked : (r.state m).gap with
      | none => exact (present tracked).elim
      | some cursor =>
        have disconnected : (cursor.withFleet (r.state m).fleet).connected = false := by
          cases connected : (cursor.withFleet (r.state m).fleet).connected
          · rfl
          · apply False.elim
            apply offline
            intro other stored
            have same := Option.some.inj (tracked.symm.trans stored)
            subst other
            exact connected
        have agreement := modeFramePersists r origin mode m (Nat.le_trans lower enough)
        have pinned : r.policy m = Original := by simp [Runner.policy]
        obtain ⟨e, t, select, step, permits⟩ :=
          reconnectOffered (r.state m) cursor limits (configured m) tracked disconnected quiet agreement
        exact ⟨m, later, e, t, select, pinned.symm ▸ step, pinned.symm ▸ permits⟩
  obtain ⟨m, later, daemon, mark, selected⟩ := envoy.2.2.1 k recurrent
  have stepped := r.nativeStepAt m _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rw [daemon, pinned] at stepped
  have quiet : (r.state m).native.pendingInput = none := by
    cases buffered : (r.state m).native.pendingInput with
    | none => rfl
    | some buffer =>
      have handling := r.originalHandlesBuffered m (configured m) buffered
      rw [selected] at handling
      cases buffer with
      | ready _ => rcases handling with bad | bad | bad <;> cases bad
      | stopFeed _ => cases handling
  exact noOnline ⟨m + 1, Nat.le_trans later (Nat.le_succ _), reconnectLeavesQuietOnline limits (configured m) stepped quiet⟩

#print axioms ReplayOnline
#print axioms nextQuietReplaySample

end Engine.V7.Contracts.Proofs.R9
