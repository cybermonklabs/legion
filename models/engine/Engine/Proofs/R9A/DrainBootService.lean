import Engine.Proofs.R9.QuietSample
import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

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
  have foreign (other : IssueId) (identified : e.cutoverIssue = some other) (writes : e.writesControl = true) : i ≠ other := by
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
    split at stored <;> exact old i attached c stored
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
    obtain ⟨_, _, _, _, _, blank⟩ := boot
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
    ∃ t, RuleRunner.Step Original s .dispatch (.mode .boot) t ∧ RuleRunner.NativeUrgency.permits Original s (.mode .boot) := by
  have crash : s.mode.process = .crashed := agrees.2.2.symm.trans down
  have permits : Original.permitsAttachedMode s issue .boot := by
    simp [RuleRunner.Rules.permitsAttachedMode, configured, NativeDrain.State.permitsAttached, agrees]
  exact ⟨_, .mode s (.boot _ crash) attached (keeps issue attached) permits,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

private theorem bootLeavesLive {s t : RuleRunner.State} {p : Part} {issue : IssueId} {event : RuleRunner.Event}
    {limits : Limits} (configured : s.native.limits = some limits)
    (label : event = .drain (.boot issue) ∨ event = .mode .boot ∧ s.modeIssue = some issue)
    (move : RuleRunner.Step Original s p event t) :
    (t.native.drain.ledger t.fleet issue).process ≠ .crashed ∧ t.native.pendingInput = s.native.pendingInput := by
  rcases label with rfl | ⟨rfl, attached⟩
  · cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact ⟨by simp [NativeDrain.State.setControl, NativeDrain.State.ledger, put], rfl⟩
  · have synced := move.attachedControlAgreesAfterPhaseEdge configured attached rfl
    have live : ((t.native.drain.ledger t.fleet issue).process = .recovered) := by
      rw [synced.2.2]
      cases move
      cases ‹OpaqueModeDrain.Step _ _ _ _ _›
      rfl
    refine ⟨(fun no => by cases live.symm.trans no), ?_⟩
    cases move
    rfl

private theorem bootLabelsNotUrgent {event : RuleRunner.Event} {buffer : RuleRunner.Ingress} {issue : IssueId}
    (label : event = .drain (.boot issue) ∨ event = .mode .boot) :
    ¬ RuleRunner.NativeUrgency.handles buffer event := by
  rcases label with rfl | rfl <;> cases buffer <;> simp [RuleRunner.NativeUrgency.handles]

/-- A crashed issue eventually has a live, quiet sample even if Envoy
stays disconnected. Boot uses the exact attached or unattached route. -/
theorem eventuallyQuietLiveDrain (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n : Nat) (issue : IssueId)
    (keeps : ∀ j ≥ n, (r.state j).keepsMode (timed (r.state j))) :
    ∃ j ≥ n, (r.state j).native.pendingInput = none ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) issue).process ≠ .crashed := by
  apply Classical.byContradiction
  intro no
  have atConfig (j : Nat) := (r.configurationIsImmutable j).trans cfg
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
  have opportunity (k : Nat) (lower : n ≤ k) : ∃ m ≥ k,
      (r.state m).native.pendingInput = none ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).process = .crashed := by
    obtain ⟨m, later, quiet⟩ := Proofs.R9.nextQuietSample r limits k atConfig
    refine ⟨m, later, quiet, Classical.byContradiction ?_⟩
    exact fun live => no ⟨m, Nat.le_trans lower later, quiet, live⟩
  have fired : ∃ m ≥ n, r.event m = .drain (.boot issue) ∨ r.event m = .mode .boot ∧ (r.state m).modeIssue = some issue := by
    obtain ⟨_, _, _, _, _, _, nativeBoot, attachedBoot, _⟩ := dispatch
    by_cases attached : (r.state 0).modeIssue = some issue
    · obtain ⟨m, after, _, label⟩ := attachedBoot issue attached n (by
        intro k lower
        obtain ⟨j, later, quiet, down⟩ := opportunity k lower
        have bound := (zeroAttachment j).trans attached
        obtain ⟨t, step, urgent⟩ := attachedBootOffer _ issue (atConfig j) bound
          (crashedModeMirrors r boot cfg j issue bound down) (keeps j (Nat.le_trans lower later)) quiet down
        have plain : r.policy j = Original := by simp [Runner.policy]
        exact ⟨j, later, _, t, rfl, plain.symm ▸ step, plain.symm ▸ urgent⟩)
      exact ⟨m, after, Or.inr ⟨label, (zeroAttachment m).trans attached⟩⟩
    · obtain ⟨m, after, _, label⟩ := nativeBoot issue n (by
        intro k lower
        obtain ⟨j, later, quiet, down⟩ := opportunity k lower
        obtain ⟨t, step, urgent⟩ := nativeBootOffer _ issue
          (fun wrong => attached ((zeroAttachment j).symm.trans wrong)) (keeps j (Nat.le_trans lower later)) quiet down
        have plain : r.policy j = Original := by simp [Runner.policy]
        exact ⟨j, later, _, t, rfl, plain.symm ▸ step, plain.symm ▸ urgent⟩)
      exact ⟨m, after, Or.inl label⟩
  obtain ⟨m, after, label⟩ := fired
  have plainLabel : r.event m = .drain (.boot issue) ∨ r.event m = .mode .boot := label.imp id And.left
  have quiet : (r.state m).native.pendingInput = none := by
    cases buffer : (r.state m).native.pendingInput with
    | none => rfl
    | some input => exact (bootLabelsNotUrgent plainLabel (r.originalHandlesBuffered m (atConfig m) buffer)).elim
  have move := r.nativeStepAt m (r.event m) rfl (by
    intro action bad
    rw [bad] at plainLabel
    rcases plainLabel with impossible | impossible <;> cases impossible)
  have plain : r.policy m = Original := by simp [Runner.policy]
  rw [plain] at move
  obtain ⟨live, still⟩ := bootLeavesLive (atConfig m) label move
  exact no ⟨m + 1, Nat.le_trans after (Nat.le_succ _), still.trans quiet, live⟩

#print axioms eventuallyQuietLiveDrain

end Engine.V7.Contracts.Proofs.R9A
