import Engine.Contracts

/-! R70: "Restart resumes or aborts the drain." Dispatch boots a crashed
issue drain again, and at that boot the drain resumes with the phase and
epoch it had; only a later conclusion moves it on, and an abort always takes
a newer epoch.

The boot-service argument is carried from the published drain-recovery
proofs at df665198 (`Engine/Proofs/R9A/DrainBootService.lean`,
`Engine/Proofs/R9/QuietSample.lean` and the mode lemmas of
`Engine/Proofs/R9A/ReceiptProgress.lean`), ported to this model. -/
namespace Engine.V7.Contracts.DrainRecovery

open Engine.V6 TimedFleet

set_option linter.unusedSimpArgs false

private theorem urgentExit {rules : Rules} {s t : RuleRunner.State} {p e buffer}
    (step : RuleRunner.Step rules s p e t) (handles : RuleRunner.NativeUrgency.handles buffer e) :
    t.native.pendingInput = none := by
  cases buffer with
  | ready id =>
    rcases handles with rfl | rfl | rfl <;> cases step <;> rfl
  | stopFeed receipt =>
    change e = .applyStop receipt at handles
    subst e
    cases step
    rfl

private theorem nextQuietSample (r : Runner Original) (limits : Limits) (k : Nat)
    (configured : ∀ n, (r.state n).native.limits = some limits) :
    ∃ m ≥ k, (r.state m).native.pendingInput = none := by
  cases seen : (r.state k).native.pendingInput with
  | none => exact ⟨k, Nat.le_refl k, seen⟩
  | some buffer =>
    have handling := r.originalHandlesBuffered k (configured k) seen
    have native := r.nativeStepAt k (r.event k) rfl (by
      intro action impossible
      rw [impossible] at handling
      cases buffer with
      | ready id => rcases handling with nope | nope | nope <;> cases nope
      | stopFeed receipt => cases handling)
    exact ⟨k + 1, Nat.le_succ k, urgentExit native handling⟩

private def HasIssue (s : RuleRunner.State) : Prop := ∃ id x, (world s).dispatch.issues id = some x

private theorem modeFromAnyIssue {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (before : HasIssue s → s.keepsMode s.fleet) :
    HasIssue t → t.keepsMode t.fleet := by
  have preserved := (RuleRunner.Step.preservesModeAttachment step).2
  cases step <;> first
  | exact fun _ => by assumption
  | exact fun existsIssue => preserved (before existsIssue)
  | skip
  case fleet =>
    expose_names
    by_cases tick : e = .tick
    · subst e
      have same : t.fleet = s.fleet.fleet := by
        cases move <;> first
        | (cases ‹TimedFleet.Step _ _ .tick _›; rfl)
        | cases ‹Audit.MovedParentEvent _ _ _ _›
      intro found
      apply preserved
      apply before
      change ∃ i x, t.fleet.engine.world.dispatch.issues i = some x at found
      rw [same] at found
      exact found
    · intro _
      intro i attached
      have checked := keepsMode i attached
      have notTick : (RuleRunner.Event.fleet e).isFleetTick = false := by
        cases e <;> first | rfl | contradiction
      simpa only [notTick, Bool.false_eq_true, ite_false] using checked
  case gap =>
    expose_names
    by_cases tick : e = .fleet .tick
    · subst e
      have same : t.fleet.fleet = s.fleet.fleet := by
        cases move
        cases ‹TimedFleet.Step _ _ .tick _›
        rfl
      intro found
      apply preserved
      apply before
      change ∃ i x, t.fleet.fleet.engine.world.dispatch.issues i = some x at found
      rw [same] at found
      exact found
    · intro _
      intro i attached
      have checked := keepsMode i attached
      have notTick : (RuleRunner.Event.gap e).isFleetTick = false := by
        cases e <;> try rfl
        cases ‹TimedFleet.Event› <;> first | rfl | contradiction
      simpa only [notTick, Bool.false_eq_true, ite_false] using checked
  case mode =>
    expose_names
    intro _
    apply preserved
    intro j attached
    have exactIssue := Option.some.inj (attached.symm.trans bound)
    subst j
    exact observes

private theorem keepsAtIssue (r : Runner Original) (boot : Boots r) (n : Nat) :
    HasIssue (r.state n) → (r.state n).keepsMode (r.state n).fleet := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    rintro ⟨id, row, found⟩
    change (r.state 0).fleet.fleet.engine.world.dispatch.issues id = some row at found
    rw [empty] at found
    cases found
  | succ n prior =>
    have valid := r.valid n
    cases event : r.senderEvent n with
    | none =>
      rw [event] at valid
      exact modeFromAnyIssue valid.1 prior
    | some action =>
      have same := ((r.senderMoveAt n action).mp event).2.1
      rw [same]
      exact prior

/-- Once an issue exists, the attached mode view stays coherent on every
later state. -/
private theorem keepsFromIssue (r : Runner Original) (boot : Boots r) (n issue : Nat) (row : Issue)
    (found : (world (r.state n)).dispatch.issues issue = some row) :
    ∀ j ≥ n, (r.state j).keepsMode (r.state j).fleet := by
  intro j later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  induction k with
  | zero => exact keepsAtIssue r boot n ⟨issue, row, found⟩
  | succ k prior =>
    have valid := r.valid (n + k)
    cases event : r.senderEvent (n + k) with
    | none =>
      rw [event] at valid
      exact (RuleRunner.Step.preservesModeAttachment valid.1).2 (prior (Nat.le_add_right n k))
    | some action =>
      have same := ((r.senderMoveAt (n + k) action).mp event).2.1
      rw [show n + (k + 1) = n + k + 1 from rfl, same]
      exact prior (Nat.le_add_right n k)

/-- A stored native control of an attached issue has the three exact opaque
control fields. An issue with no stored control cannot be crashed. -/
private def ExplicitMirror (s : RuleRunner.State) : Prop :=
  ∀ i, s.modeIssue = some i → ∀ c, s.native.drain.control i = some c →
    c = ⟨s.mode.phase, s.mode.epoch, s.mode.process⟩

private theorem captureFleetControl (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet f e g).drain.control = s.drain.control := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem captureGapControl (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : GapControls.Event) :
    (s.captureGap f e g).drain.control = s.drain.control := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases e <;> first | rfl | exact captureFleetControl _ _ _ _

private theorem nativeKeepsForeignControl {s t : NativeDrain.State} {f g p e i}
    (move : NativeDrain.Step s f p e t g)
    (foreign : ∀ touched, e.cutoverIssue = some touched → e.writesControl = true → i ≠ touched) :
    t.control i = s.control i := by
  cases move <;> try rfl
  all_goals
    expose_names
    simp [NativeDrain.State.setControl, put, foreign _ rfl rfl,
      NativeDrain.State.handoverGrantsKeepsControl, NativeDrain.State.freezeWorkers]

private theorem attachedNoPhaseWrite {s t : OpaqueModeDrain.State} {p e}
    (move : OpaqueModeDrain.Step .original s p e t) (quiet : NativeDrain.mirrorsControl e = false) :
    t.phase = s.phase ∧ t.epoch = s.epoch ∧ t.process = s.process := by
  cases move <;> first | exact ⟨rfl, rfl, rfl⟩ | cases quiet

private theorem modePreservesMirror {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p (.mode e) t) (cfg : s.native.limits = some limits)
    (old : ExplicitMirror s) : ExplicitMirror t := by
  intro i attached c control
  have atSource : s.modeIssue = some i := move.preservesModeAttachment.1 ▸ attached
  by_cases mirrored : NativeDrain.mirrorsControl e = true
  · have synced := move.attachedControlAgreesAfterPhaseEdge cfg atSource mirrored
    simp only [RuleRunner.State.attachedControlAgrees, NativeDrain.State.ledger, control] at synced
    cases c
    obtain ⟨phase, epoch, process⟩ := synced
    simp_all
  · have notMirrored : NativeDrain.mirrorsControl e = false := by
      cases h : NativeDrain.mirrorsControl e <;> simp_all
    cases move
    expose_names
    have oldControl : s.native.drain.control i = some c := by
      simpa [RuleRunner.NativeState.afterAttachedMode, cfg, NativeDrain.State.followAttached, notMirrored,
        NativeDrain.State.switchAttachedGrantsKeepsControl] using control
    have ⟨phase, epoch, process⟩ := attachedNoPhaseWrite move notMirrored
    simpa only [phase, epoch, process] using old i atSource c oldControl

private theorem drainPreservesMirror {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p (.drain e) t) (cfg : s.native.limits = some limits)
    (old : ExplicitMirror s) : ExplicitMirror t := by
  intro i attached c control
  have atSource : s.modeIssue = some i := move.preservesModeAttachment.1 ▸ attached
  have foreign (other : IssueId) (identified : e.cutoverIssue = some other) (writes : e.writesControl = true) :
      i ≠ other := by
    intro same
    subst other
    exact move.configuredNativeControlUnattached cfg identified writes atSource
  cases move
  expose_names
  exact old i atSource c (by simpa only [nativeKeepsForeignControl move foreign] using control)

private theorem stepPreservesMirror {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p e t) (cfg : s.native.limits = some limits)
    (old : ExplicitMirror s) : ExplicitMirror t := by
  cases move <;> try exact old
  case mode =>
    expose_names
    exact modePreservesMirror (.mode s move bound observes drain duties) cfg old
  case drain =>
    expose_names
    exact drainPreservesMirror (.drain s identified move keepsMode routed duties) cfg old
  case ingress => cases ‹RuleRunner.Ingress› <;> exact old
  case releaseEndInput =>
    intro i attached c stored
    unfold RuleRunner.NativeState.recordReleaseEnd at stored
    split at stored <;> (try split at stored) <;> exact old i attached c stored
  all_goals
    intro i attached c stored
    apply old i attached c
    first
    | exact stored
    | simpa only [captureFleetControl] using stored
    | simpa only [captureGapControl] using stored

private theorem bootedExplicitMirror (r : Runner Original) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n : Nat) : ExplicitMirror (r.state n) := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank, _⟩ := boot
    intro i _ c stored
    rw [blank] at stored
    cases stored
  | succ n old =>
    cases sender : r.senderEvent n with
    | some action => rwa [((r.senderMoveAt n action).mp sender).2.1]
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      exact stepPreservesMirror step ((r.configurationIsImmutable n).trans cfg) old

private theorem crashedModeMirrors (r : Runner Original) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n issue : Nat)
    (attached : (r.state n).modeIssue = some issue)
    (crashed : ((r.state n).native.drain.ledger (timed (r.state n)) issue).process = .crashed) :
    (r.state n).attachedControlAgrees issue := by
  cases stored : (r.state n).native.drain.control issue with
  | none =>
    unfold NativeDrain.State.ledger at crashed
    rw [stored] at crashed
    cases row : (NativeDrain.world (timed (r.state n))).dispatch.issues issue <;> simp_all
  | some c =>
    have eq := bootedExplicitMirror r boot cfg n issue attached c stored
    simp [RuleRunner.State.attachedControlAgrees, NativeDrain.State.ledger, stored, eq]

private theorem nativeBootOffer (s : RuleRunner.State) (issue : IssueId) (unattached : s.modeIssue ≠ some issue)
    (keeps : s.keepsMode s.fleet) (quiet : s.native.pendingInput = none)
    (down : (s.native.drain.ledger s.fleet issue).process = .crashed) :
    ∃ t, RuleRunner.Step Original s .dispatch (.drain (.boot issue)) t ∧
      RuleRunner.NativeUrgency.permits Original s (.drain (.boot issue)) :=
  ⟨_, .drain s rfl (.boot _ _ _ down) keeps (Or.inr (Or.inr unattached)),
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

private theorem attachedBootOffer (s : RuleRunner.State) (issue : IssueId) {limits : Limits}
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue)
    (agrees : s.attachedControlAgrees issue) (keeps : s.keepsMode s.fleet) (quiet : s.native.pendingInput = none)
    (down : (s.native.drain.ledger s.fleet issue).process = .crashed) :
    ∃ t, RuleRunner.Step Original s .dispatch (.mode .boot) t ∧
      RuleRunner.NativeUrgency.permits Original s (.mode .boot) := by
  have crash : s.mode.process = .crashed := agrees.2.2.symm.trans down
  have permits : Original.permitsAttachedMode s issue .boot := by
    simp [RuleRunner.Rules.permitsAttachedMode, configured, NativeDrain.State.permitsAttached, agrees]
  exact ⟨_, .mode s (.boot _ crash) attached (keeps issue attached) permits,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

/-- At the boot the drain is live again with the phase and epoch it had. -/
private theorem bootResumesDrain {s t : RuleRunner.State} {p : Part} {issue : IssueId} {event : RuleRunner.Event}
    {limits : Limits} (configured : s.native.limits = some limits)
    (label : event = .drain (.boot issue) ∨ event = .mode .boot ∧ s.modeIssue = some issue)
    (agrees : s.modeIssue = some issue → s.attachedControlAgrees issue)
    (move : RuleRunner.Step Original s p event t) :
    let before := s.native.drain.ledger s.fleet issue
    let after := t.native.drain.ledger t.fleet issue
    after.process ≠ .crashed ∧ after.phase = before.phase ∧ after.epoch = before.epoch := by
  rcases label with rfl | ⟨rfl, attached⟩
  · cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    refine ⟨?_, ?_, ?_⟩ <;> simp [NativeDrain.State.setControl, NativeDrain.State.ledger, put]
  · have synced := move.attachedControlAgreesAfterPhaseEdge configured attached rfl
    have before := agrees attached
    cases move
    cases ‹OpaqueModeDrain.Step _ _ _ _ _›
    obtain ⟨phase, epoch, process⟩ := synced
    obtain ⟨phase0, epoch0, _⟩ := before
    refine ⟨?_, phase.trans phase0.symm, epoch.trans epoch0.symm⟩
    rw [process]
    intro bad
    cases bad

/-- A native drain edge leaves a crashed issue's stored control as it was,
unless it is that issue's boot: every other control writer needs a live drain. -/
private theorem drainCrashFrame {s t : RuleRunner.State} {p : Part} {e : NativeDrain.Event} {i : IssueId}
    (move : RuleRunner.Step Original s p (.drain e) t)
    (down : (s.native.drain.ledger s.fleet i).process = .crashed) :
    t.native.drain.control i = s.native.drain.control i ∨ e = .boot i := by
  by_cases own : e.cutoverIssue = some i ∧ e.writesControl = true
  · obtain ⟨mine, writes⟩ := own
    cases move
    expose_names
    cases move <;> simp [NativeDrain.Event.cutoverIssue, NativeDrain.Event.writesControl] at mine writes <;>
      subst mine
    all_goals first
    | exact absurd down (by assumption)
    | exact Or.inr rfl
  · cases move
    expose_names
    refine Or.inl (nativeKeepsForeignControl move fun touched issued writes same => own ⟨?_, writes⟩)
    subst same
    exact issued

/-- An attached mode edge leaves a crashed issue's stored control as it was,
unless it is that issue's mode boot: the mirrored writers other than the boot
need an available opaque drain, and the mirror makes the opaque drain
crashed too. -/
private theorem modeCrashFrame {s t : RuleRunner.State} {p : Part} {e : OpaqueModeDrain.Event} {i : IssueId}
    {limits : Limits} (move : RuleRunner.Step Original s p (.mode e) t) (cfg : s.native.limits = some limits)
    (mirror : ExplicitMirror s) (c : NativeDrain.Control) (stored : s.native.drain.control i = some c)
    (down : c.process = .crashed) :
    t.native.drain.control i = s.native.drain.control i ∨ (e = .boot ∧ s.modeIssue = some i) := by
  cases move
  expose_names
  by_cases mirrored : NativeDrain.mirrorsControl e = true
  · by_cases same : i = issue
    · subst same
      have fields := mirror i bound c stored
      have crashedMode : s.mode.process = .crashed := by
        rw [fields] at down
        exact down
      cases move <;> first
      | exact absurd crashedMode (by assumption)
      | exact Or.inr ⟨rfl, bound⟩
      | cases mirrored
    · left
      simp [RuleRunner.NativeState.afterAttachedMode, cfg, NativeDrain.State.followAttached, mirrored,
        NativeDrain.State.setControl, put, same, NativeDrain.State.switchAttachedGrantsKeepsControl]
  · have notMirrored : NativeDrain.mirrorsControl e = false := by
      cases h : NativeDrain.mirrorsControl e <;> simp_all
    left
    simp [RuleRunner.NativeState.afterAttachedMode, cfg, NativeDrain.State.followAttached, notMirrored,
      NativeDrain.State.switchAttachedGrantsKeepsControl]

/-- Only a boot of that issue, native or attached, turns its crashed drain
live again. -/
private theorem crashClearedOnlyByBoot {s t : RuleRunner.State} {p : Part} {e : RuleRunner.Event}
    {i : IssueId} {limits : Limits}
    (move : RuleRunner.Step Original s p e t) (cfg : s.native.limits = some limits) (mirror : ExplicitMirror s)
    (down : (s.native.drain.ledger s.fleet i).process = .crashed)
    (live : (t.native.drain.ledger t.fleet i).process ≠ .crashed) :
    e = .drain (.boot i) ∨ (e = .mode .boot ∧ s.modeIssue = some i) := by
  obtain ⟨c, stored, crashedC⟩ : ∃ c, s.native.drain.control i = some c ∧ c.process = .crashed := by
    cases h : s.native.drain.control i with
    | none =>
      unfold NativeDrain.State.ledger at down
      rw [h] at down
      cases row : (NativeDrain.world s.fleet).dispatch.issues i <;> simp_all
    | some c =>
      refine ⟨c, rfl, ?_⟩
      unfold NativeDrain.State.ledger at down
      rw [h] at down
      exact down
  have unchanged (same : t.native.drain.control i = s.native.drain.control i) : False := by
    apply live
    unfold NativeDrain.State.ledger
    rw [same, stored]
    exact crashedC
  cases move
  case mode =>
    expose_names
    rcases modeCrashFrame (.mode s move bound observes drain duties) cfg mirror c stored crashedC with
      same | ⟨boot, attached⟩
    · exact (unchanged same).elim
    · subst boot
      exact Or.inr ⟨rfl, attached⟩
  case drain =>
    expose_names
    rcases drainCrashFrame (.drain s identified move keepsMode routed duties) down with same | boot
    · exact (unchanged same).elim
    · subst boot
      exact Or.inl rfl
  case ingress => exact (unchanged (by cases ‹RuleRunner.Ingress› <;> rfl)).elim
  case releaseEndInput =>
    exact (unchanged (by unfold RuleRunner.NativeState.recordReleaseEnd; split <;> (try split) <;> rfl)).elim
  all_goals exact (unchanged (by
    first
    | rfl
    | (simp only [captureFleetControl, captureGapControl]; done))).elim

/-- R70: with Dispatch available, a crashed drain of an existing issue is
booted, and at that boot it resumes the same drain: live, with the phase and
epoch it had. No runtime start and no other premise is used. -/
theorem crashedDrainResumes (r : Runner Original) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (dispatch : DispatchService r) : DrainRestart r := by
  intro n issue row found crashedAtN
  have atConfig (j : Nat) := (r.configurationIsImmutable j).trans cfg
  have keeps := keepsFromIssue r boot n issue row found
  have zeroAttachment (j : Nat) : (r.state j).modeIssue = (r.state 0).modeIssue := by
    induction j with
    | zero => rfl
    | succ j old =>
      cases tag : r.senderEvent j with
      | some action => rw [((r.senderMoveAt j action).mp tag).2.1]; exact old
      | none =>
        have valid := r.valid j
        rw [tag] at valid
        exact (RuleRunner.Step.preservesModeAttachment valid.1).1.trans old
  -- Until the drain is booted it stays crashed: only a boot clears the crash.
  apply Classical.byContradiction
  intro never
  have stillCrashed : ∀ k ≥ n, ((r.state k).native.drain.ledger (timed (r.state k)) issue).process = .crashed := by
    intro k later
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
    induction d with
    | zero => exact crashedAtN
    | succ d prior =>
      have down := prior (Nat.le_add_right n d)
      apply Classical.byContradiction
      intro live
      -- The only steps that clear a crashed drain process are its boots.
      have valid := r.valid (n + d)
      cases tag : r.senderEvent (n + d) with
      | some action =>
        have same := ((r.senderMoveAt (n + d) action).mp tag).2.1
        exact live (by rw [show n + (d + 1) = n + d + 1 from rfl, same]; exact down)
      | none =>
        rw [tag] at valid
        have step : RuleRunner.Step Original (r.state (n + d)) (r.owner (n + d)) (r.event (n + d))
            (r.state (n + d + 1)) := by simpa only [Runner.policy, ite_self] using valid.1
        rcases crashClearedOnlyByBoot step (atConfig (n + d)) (bootedExplicitMirror r boot cfg (n + d)) down live
          with nativeBoot | ⟨modeBoot, attached⟩
        · have agrees : (r.state (n + d)).modeIssue = some issue →
              (r.state (n + d)).attachedControlAgrees issue :=
            fun bound => crashedModeMirrors r boot cfg (n + d) issue bound down
          have resumed := bootResumesDrain (atConfig (n + d)) (Or.inl nativeBoot) agrees step
          exact never ⟨n + d, Nat.le_add_right n d, Or.inl nativeBoot, down, resumed⟩
        · have agrees : (r.state (n + d)).modeIssue = some issue →
              (r.state (n + d)).attachedControlAgrees issue :=
            fun bound => crashedModeMirrors r boot cfg (n + d) issue bound down
          have resumed := bootResumesDrain (atConfig (n + d)) (Or.inr ⟨modeBoot, attached⟩) agrees step
          exact never ⟨n + d, Nat.le_add_right n d, Or.inr ⟨modeBoot, attached⟩, down, resumed⟩
  have opportunity (k : Nat) (lower : n ≤ k) : ∃ m ≥ k,
      (r.state m).native.pendingInput = none ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).process = .crashed := by
    obtain ⟨m, later, quiet⟩ := nextQuietSample r limits k atConfig
    exact ⟨m, later, quiet, stillCrashed m (Nat.le_trans lower later)⟩
  obtain ⟨_, _, _, _, _, nativeBootService, attachedBootService, _⟩ := dispatch
  have fired : ∃ m ≥ n, r.event m = .drain (.boot issue) ∨
      r.event m = .mode .boot ∧ (r.state m).modeIssue = some issue := by
    by_cases attached : (r.state 0).modeIssue = some issue
    · obtain ⟨m, after, _, label⟩ := attachedBootService issue attached n (by
        intro k lower
        obtain ⟨j, later, quiet, down⟩ := opportunity k lower
        have bound := (zeroAttachment j).trans attached
        obtain ⟨t, step, urgent⟩ := attachedBootOffer _ issue (atConfig j) bound
          (crashedModeMirrors r boot cfg j issue bound down) (keeps j (Nat.le_trans lower later)) quiet down
        have plain : r.policy j = Original := by simp [Runner.policy]
        exact ⟨j, later, _, t, rfl, plain.symm ▸ step, plain.symm ▸ urgent⟩)
      exact ⟨m, after, Or.inr ⟨label, (zeroAttachment m).trans attached⟩⟩
    · obtain ⟨m, after, _, label⟩ := nativeBootService issue n (by
        intro k lower
        obtain ⟨j, later, quiet, down⟩ := opportunity k lower
        obtain ⟨t, step, urgent⟩ := nativeBootOffer _ issue
          (fun wrong => attached ((zeroAttachment j).symm.trans wrong)) (keeps j (Nat.le_trans lower later))
          quiet down
        have plain : r.policy j = Original := by simp [Runner.policy]
        exact ⟨j, later, _, t, rfl, plain.symm ▸ step, plain.symm ▸ urgent⟩)
      exact ⟨m, after, Or.inl label⟩
  obtain ⟨m, after, label⟩ := fired
  have plainLabel : r.event m = .drain (.boot issue) ∨ r.event m = .mode .boot := label.imp id And.left
  have move := r.nativeStepAt m (r.event m) rfl (by
    intro action bad
    rw [bad] at plainLabel
    rcases plainLabel with impossible | impossible <;> cases impossible)
  have plain : r.policy m = Original := by simp [Runner.policy]
  rw [plain] at move
  have down := stillCrashed m after
  have agrees : (r.state m).modeIssue = some issue → (r.state m).attachedControlAgrees issue :=
    fun attached => crashedModeMirrors r boot cfg m issue attached down
  exact never ⟨m, after, label, down, bootResumesDrain (atConfig m) label agrees move⟩

#print axioms crashedDrainResumes

end Engine.V7.Contracts.DrainRecovery
