import Engine.Proofs.R9.QuietSample
import Engine.Proofs.R9A.ReleasePhase
import Engine.Proofs.Ownership.Release

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def Online (s : RuleRunner.State) : Prop :=
  ∀ cursor, s.gap = some cursor → cursor.connected = true

theorem reconnectOrCatchupEnabled (s : RuleRunner.State) (cursor : GapControls.Cursor)
    (observes : s.gap = some cursor) (needsRead : cursor.connected = false ∨ cursor.acknowledged + 1 < cursor.published)
    (keeps : s.keepsMode s.fleet) (quiet : s.native.pendingInput = none) :
    ∃ mark t, RuleRunner.Step Original s .daemon (.gap (.reconnect mark)) t ∧
      RuleRunner.NativeUrgency.permits Original s (.gap (.reconnect mark)) := by
  let gap := cursor.withFleet s.fleet
  have reconnect : GapControls.Step .original gap .daemon (.reconnect gap.published) gap.reconcile :=
    .reconnect gap needsRead
  have native : Original.permitsNativeGap s (.reconnect gap.published) gap.reconcile.fleet := by
    cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, limits]
  have drain : Original.permitsDrainGap s (.reconnect gap.published) gap.reconcile.fleet := by
    cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, limits]
  refine ⟨gap.published, _, .gap s observes reconnect keeps trivial native drain, ?_⟩
  exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem reconnectNeverHandlesInput {event : RuleRunner.Event} {buffer : RuleRunner.Ingress}
    {mark : Nat} (reconnect : event = .gap (.reconnect mark)) :
    ¬ RuleRunner.NativeUrgency.handles buffer event := by
  subst event
  cases buffer <;> simp [RuleRunner.NativeUrgency.handles]

private theorem reconnectMakesOnline {s t : RuleRunner.State} {p mark}
    (edge : RuleRunner.Step Original s p (.gap (.reconnect mark)) t) :
    Online t ∧ t.native.pendingInput = s.native.pendingInput := by
  cases edge
  cases ‹GapControls.Step _ _ _ _ _›
  · constructor
    · intro cursor found
      cases Option.some.inj found
      rfl
    · unfold RuleRunner.NativeState.captureGap
      cases s.native.limits <;> rfl
  · contradiction

private theorem quietOnline (r : Runner Original) (limits : Limits) (envoy : EnvoyService r)
    (configured : ∀ n, (r.state n).native.limits = some limits) (k : Nat)
    (keeps : ∀ n ≥ k, (r.state n).keepsMode (r.state n).fleet) :
    ∃ j ≥ k, (r.state j).native.pendingInput = none ∧ Online (r.state j) := by
  apply Classical.byContradiction
  intro missing
  have offers (lower : Nat) (past : k ≤ lower) :
      ∃ m ≥ lower, ∃ e t, (∃ mark, e = .gap (.reconnect mark)) ∧
        RuleRunner.Step (r.policy m) (r.state m) .daemon e t ∧
        RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e := by
    obtain ⟨m, later, quiet⟩ := Proofs.R9.nextQuietSample r limits lower configured
    have after : k ≤ m := Nat.le_trans past later
    have absent : ¬ Online (r.state m) := fun online => missing ⟨m, after, quiet, online⟩
    have offline : ∃ cursor, (r.state m).gap = some cursor ∧ cursor.connected = false := by
      cases found : (r.state m).gap with
      | none =>
        exfalso
        apply absent
        intro cursor seen
        rw [found] at seen
        cases seen
      | some cursor =>
        have down : cursor.connected ≠ true := by
          intro up
          apply absent
          intro other seen
          have equal := Option.some.inj (found.symm.trans seen)
          subst other
          exact up
        exact ⟨cursor, rfl, by cases h : cursor.connected <;> simp_all⟩
    obtain ⟨cursor, found, down⟩ := offline
    obtain ⟨mark, t, step, urgency⟩ := reconnectOrCatchupEnabled (r.state m) cursor found (Or.inl down) (keeps m after) quiet
    have policy : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, _, t, ⟨mark, rfl⟩, policy.symm ▸ step, policy.symm ▸ urgency⟩
  obtain ⟨m, later, _, mark, seen⟩ := envoy.2.2.1 k offers
  have quiet : (r.state m).native.pendingInput = none := by
    cases buffer : (r.state m).native.pendingInput with
    | none => rfl
    | some input => exact (reconnectNeverHandlesInput seen (r.originalHandlesBuffered m (configured m) buffer)).elim
  have step := r.nativeStepAt m _ seen (by intro a impossible; cases impossible)
  have policy : r.policy m = Original := by simp [Runner.policy]
  rw [policy] at step
  obtain ⟨online, same⟩ := reconnectMakesOnline step
  exact missing ⟨m + 1, Nat.le_trans later (Nat.le_succ m), same.trans quiet, online⟩

/-- The operator's input is the only outside act needed to end a pause.
Once it is durably recorded, exact release completion cannot be starved. -/
theorem activeReleaseEventuallyFinishes (r : Runner Original) (boot : Boots r) (timers : Temporal r)
    (limits : Limits) (bootConfig : (r.state 0).native.limits = some limits) (n episode : Nat)
    (active : (fleet (r.state n)).release = .active episode) : ∃ m ≥ n, Seen r m (.finishRelease episode) := by
  apply Classical.byContradiction
  intro never
  have noFinish (m : Nat) (later : n ≤ m) : ¬ Seen r m (.finishRelease episode) :=
    fun finish => never ⟨m, later, finish⟩
  have activeAt (m : Nat) (later : n ≤ m) : (fleet (r.state m)).release = .active episode := by
    obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction offset with
    | zero => exact active
    | succ k ih =>
      exact (activeReleasePersistsUntilFinish r (n + k) episode ih (noFinish _ (by omega))).1
  have configured (m : Nat) := (r.configurationIsImmutable m).trans bootConfig
  have anyReceipt : ∃ k ≥ n, (r.state k).native.releaseEnds episode = some () := by
    cases receipt : (r.state n).native.releaseEnds episode with
    | some u => cases u; exact ⟨n, Nat.le_refl n, receipt⟩
    | none =>
      obtain ⟨m, later, still, input⟩ := timers.2.2.2.2 n episode active receipt
      exact ⟨m + 1, Nat.le_trans later (Nat.le_succ m), (Proofs.R9.releaseEndRecordsWhilePaused r m episode still input).2⟩
  obtain ⟨k, after, recorded⟩ := anyReceipt
  have keeps (m : Nat) (later : n ≤ m) := activeReleaseKeepsMode r boot m episode (activeAt m later)
  have offers (lower : Nat) (past : k ≤ lower) :
      ∃ m ≥ lower, ∃ e t, timedEvent e = some (.finishRelease episode) ∧
        RuleRunner.Step (r.policy m) (r.state m) .daemon e t ∧
        RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e := by
    obtain ⟨m, later, quiet, online⟩ := quietOnline r limits timers.2.2.1 configured lower
      (fun j ge => keeps j (Nat.le_trans after (Nat.le_trans past ge)))
    have still := activeAt m (Nat.le_trans after (Nat.le_trans past later))
    obtain ⟨e, t, label, step, permitted, _⟩ := Proofs.R9.recordedReleaseEndEnablesFinish (r.state m) episode
      still (Proofs.R9.recordedReleaseEndPersists r k episode recorded m (Nat.le_trans past later))
      (activeReleaseHasActor r boot m episode still) quiet online (keeps m (Nat.le_trans after (Nat.le_trans past later)))
    have policy : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, e, t, label, policy.symm ▸ step, policy.symm ▸ permitted⟩
  obtain ⟨m, later, _, seen⟩ := timers.1.1 (.finishRelease episode) trivial k offers
  exact never ⟨m, Nat.le_trans after later, seen⟩

/-- Under operator and daemon service, a launch cannot be kept paused
forever by an active release episode. The witness is the actual ready state
after completion of that exact episode. -/
theorem releaseOffersOpenSample (r : Runner Original) (boot : Boots r) (service : Temporal r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits) (n : Nat) :
    ∃ m ≥ n, (fleet (r.state m)).startsOpen := by
  cases active : (fleet (r.state n)).release with
  | ready episode => exact ⟨n, Nat.le_refl _, episode, active⟩
  | active episode =>
    obtain ⟨m, after, seen⟩ := activeReleaseEventuallyFinishes r boot service limits configured n episode active
    have opened := ((Ownership.releaseSafe r).1 m episode seen).2.2
    exact ⟨m + 1, Nat.le_trans after (Nat.le_succ _), episode, opened⟩

theorem serviceExcludesPermanentPause (r : Runner Original) (boot : Boots r) (service : Temporal r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits) (n : Nat)
    (debt : RuleRunner.State → Prop) : ¬ PausedFrom r n debt := by
  rintro ⟨episode, paused⟩
  obtain ⟨m, after, ready, opened⟩ := releaseOffersOpenSample r boot service configured n
  cases (paused m after).1.symm.trans opened

#print axioms reconnectOrCatchupEnabled
#print axioms releaseOffersOpenSample
#print axioms serviceExcludesPermanentPause

/-- Reconnect service supplies a sample that is both connected and free
of an earlier urgent input, without assuming the next handler's execution. -/
theorem quietConnectedSample (r : Runner Original) (limits : Limits) (envoy : EnvoyService r)
    (configured : ∀ n, (r.state n).native.limits = some limits) (k : Nat)
    (keeps : ∀ n ≥ k, (r.state n).keepsMode (r.state n).fleet) :
    ∃ j ≥ k, (r.state j).native.pendingInput = none ∧
      (∀ cursor, (r.state j).gap = some cursor → cursor.connected = true) :=
  quietOnline r limits envoy configured k keeps

#print axioms quietConnectedSample
#print axioms activeReleaseEventuallyFinishes

end Engine.V7.Contracts.Proofs.R9A
