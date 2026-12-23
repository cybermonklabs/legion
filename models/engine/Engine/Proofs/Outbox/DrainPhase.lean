import Engine.Proofs.R9.NativeTerminalWindow

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

def DrainExitLabel (s : RuleRunner.State) (e : RuleRunner.Event) (issue : IssueId) : Prop :=
  (∃ epoch target, e = .drain (.finishSwitch issue epoch target)) ∨
  (∃ epoch, e = .drain (.abortSwitch issue epoch)) ∨
  (s.modeIssue = some issue ∧
    ((∃ epoch target, e = .mode (.finishSwitch epoch target)) ∨ (∃ epoch, e = .mode (.abortSwitch epoch))))

private theorem controlExistsDuringDrain {s : NativeDrain.State} {f : TimedFleet.State} {i old target}
    (phase : (s.ledger f i).phase = .draining old target) : ∃ c, s.control i = some c := by
  cases found : s.control i with
  | some c => exact ⟨c, rfl⟩
  | none =>
    cases row : (NativeDrain.world f).dispatch.issues i <;>
      simp [NativeDrain.State.ledger, found, row] at phase

private def KeepsDrainPhase (s t : NativeDrain.State) (f g : TimedFleet.State) (i : IssueId) : Prop :=
  (t.ledger g i).phase = (s.ledger f i).phase ∧ (t.ledger g i).epoch = (s.ledger f i).epoch

private theorem sameControlKeepsPhase {s t : NativeDrain.State} {f g : TimedFleet.State} {i old target}
    (phase : (s.ledger f i).phase = .draining old target) (same : t.control i = s.control i) :
    KeepsDrainPhase s t f g i := by
  obtain ⟨_, stored⟩ := controlExistsDuringDrain phase
  simp [KeepsDrainPhase, NativeDrain.State.ledger, stored, same]

private theorem processOnlyKeepsPhase (s : NativeDrain.State) (f : TimedFleet.State) (i : IssueId)
    (process : OpaqueModeDrain.Process) :
    KeepsDrainPhase s (s.setControl i { (s.ledger f i).toControl with process }) f f i := by
  simp [KeepsDrainPhase, NativeDrain.State.ledger, NativeDrain.State.setControl, put]

private theorem nativeStepKeepsPhase {s t : NativeDrain.State} {f g p e owner i old target}
    (move : NativeDrain.Step s f p e t g) (scopedIssue : e.cutoverIssue = some owner)
    (phase : (s.ledger f i).phase = .draining old target)
    (noFinish : ∀ epoch next, e ≠ .finishSwitch i epoch next) (noAbort : ∀ epoch, e ≠ .abortSwitch i epoch) :
    KeepsDrainPhase s t f g i := by
  by_cases same : i = owner
  · subst owner
    cases move <;> try exact sameControlKeepsPhase phase rfl
    case fence =>
      expose_names
      have exactOwner := Option.some.inj scopedIssue
      subst i
      rw [phase] at active
      cases active
    case finishSwitch =>
      have exactOwner := Option.some.inj scopedIssue
      subst i
      exact (noFinish _ _ rfl).elim
    case abortSwitch =>
      have exactOwner := Option.some.inj scopedIssue
      subst i
      exact (noAbort _ rfl).elim
    case crash =>
      have exactOwner := Option.some.inj scopedIssue
      subst i
      exact processOnlyKeepsPhase _ _ _ _
    case boot =>
      have exactOwner := Option.some.inj scopedIssue
      subst i
      exact processOnlyKeepsPhase _ _ _ _
  · have frame := (R9.nativeCutoverFramesOtherIssue move scopedIssue same).1
    exact ⟨congrArg (fun l : NativeDrain.Ledger => l.phase) frame, congrArg (fun l : NativeDrain.Ledger => l.epoch) frame⟩

private theorem attachedOtherControl (s : RuleRunner.NativeState) (f : TimedFleet.State) (owner i : IssueId)
    (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (other : i ≠ owner) :
    (s.afterAttachedMode f owner mode event).drain.control i = s.drain.control i := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> simp [NativeDrain.State.setControl, put, other, NativeDrain.State.switchAttachedGrantsKeepsControl]
  · rfl

private theorem attachedUnmirroredControl (s : RuleRunner.NativeState) (f : TimedFleet.State) (owner i : IssueId)
    (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (unmirrored : NativeDrain.mirrorsControl event = false) :
    (s.afterAttachedMode f owner mode event).drain.control i = s.drain.control i := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · simp [NativeDrain.State.followAttached, unmirrored, NativeDrain.State.switchAttachedGrantsKeepsControl]
  · rfl

private theorem attachedProcessOnly {s : RuleRunner.State} {i limits} {next : OpaqueModeDrain.State} {event}
    (configured : s.native.limits = some limits) (mirrors : NativeDrain.mirrorsControl event = true)
    (phase : next.phase = (s.native.drain.ledger s.fleet i).phase)
    (epoch : next.epoch = (s.native.drain.ledger s.fleet i).epoch) :
    KeepsDrainPhase s.native.drain (s.native.afterAttachedMode s.fleet i next event).drain
      s.fleet (RuleRunner.reflectMode s.fleet i next) i := by
  have written : (s.native.afterAttachedMode s.fleet i next event).drain.control i =
      some ⟨next.phase, next.epoch, next.process⟩ := by
    simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
      mirrors, NativeDrain.State.setControl, put]
  exact ⟨by simpa [NativeDrain.State.ledger, written] using phase,
    by simpa [NativeDrain.State.ledger, written] using epoch⟩

private theorem attachedStepKeepsPhase {s t : RuleRunner.State} {p event i old target limits}
    (move : RuleRunner.Step Original s p (.mode event) t) (configured : s.native.limits = some limits)
    (phase : (s.native.drain.ledger s.fleet i).phase = .draining old target)
    (notExit : ¬ DrainExitLabel s (.mode event) i) : KeepsDrainPhase s.native.drain t.native.drain s.fleet t.fleet i := by
  cases move
  expose_names
  by_cases other : i ≠ issue
  · exact sameControlKeepsPhase phase (attachedOtherControl _ _ _ _ _ _ other)
  · have same : i = issue := Classical.byContradiction other
    subst issue
    cases event <;> try exact sameControlKeepsPhase phase (attachedUnmirroredControl _ _ _ _ _ _ rfl)
    case fence =>
      rw [RuleRunner.Rules.permitsAttachedMode, configured] at drain
      obtain ⟨m, active⟩ := drain.1
      rw [phase] at active
      cases active
    case finishSwitch => exact (notExit (Or.inr (Or.inr ⟨bound, Or.inl ⟨_, _, rfl⟩⟩))).elim
    case abortSwitch => exact (notExit (Or.inr (Or.inr ⟨bound, Or.inr ⟨_, rfl⟩⟩))).elim
    case crash =>
      rw [RuleRunner.Rules.permitsAttachedMode, configured] at drain
      have aligned := drain.2 rfl
      cases move
      exact attachedProcessOnly configured rfl aligned.1.symm aligned.2.1.symm
    case boot =>
      rw [RuleRunner.Rules.permitsAttachedMode, configured] at drain
      have aligned := drain.2 rfl
      cases move
      exact attachedProcessOnly configured rfl aligned.1.symm aligned.2.1.symm

private theorem quietGapControl (s : RuleRunner.NativeState) (f g : TimedFleet.State) (event : GapControls.Event)
    (uncaptured : (RuleRunner.Event.gap event).capturedFleet = none) :
    (s.captureGap f event g).drain.control = s.drain.control := by
  cases event
  case fleet => cases (show some _ = (none : Option TimedFleet.Event) from uncaptured)
  all_goals
    cases config : s.limits with
    | none => simp only [RuleRunner.NativeState.captureGap, config]
    | some _ => simp only [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, config]

theorem stepKeepsDrainingPhase {s t : RuleRunner.State} {p e i old target limits}
    (step : RuleRunner.Step Original s p e t) (configured : s.native.limits = some limits)
    (phase : (s.native.drain.ledger s.fleet i).phase = .draining old target)
    (notExit : ¬ DrainExitLabel s e i) : KeepsDrainPhase s.native.drain t.native.drain s.fleet t.fleet i := by
  cases captured : e.capturedFleet with
  | some label =>
    have after := (step.captureEdge (by rw [configured]; rfl) captured).2.1
    apply sameControlKeepsPhase phase
    rw [after]
    rfl
  | none =>
    cases step <;> try exact sameControlKeepsPhase phase rfl
    case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
      cases (show some _ = (none : Option TimedFleet.Event) from captured)
    case mode =>
      expose_names
      exact attachedStepKeepsPhase (.mode s move bound observes drain duties) configured phase notExit
    case drain =>
      expose_names
      exact nativeStepKeepsPhase move identified phase
        (fun ep tg eq => notExit (Or.inl ⟨ep, tg, congrArg RuleRunner.Event.drain eq⟩))
        (fun ep eq => notExit (Or.inr (Or.inl ⟨ep, congrArg RuleRunner.Event.drain eq⟩)))
    case gap =>
      exact sameControlKeepsPhase phase (congrFun (quietGapControl _ _ _ _ captured) i)
    case ingress => cases ‹RuleRunner.Ingress› <;> exact sameControlKeepsPhase phase rfl
    case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact sameControlKeepsPhase phase rfl

theorem keepsDrainingThrough (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (k i epoch : Nat) (old target : Mode)
    (phase : ((r.state k).native.drain.ledger (timed (r.state k)) i).phase = .draining old target)
    (stamp : ((r.state k).native.drain.ledger (timed (r.state k)) i).epoch = epoch)
    (n : Nat) (later : k ≤ n)
    (noExit : ∀ j, k ≤ j → j < n → ¬ DrainExitLabel (r.state j) (r.event j) i) :
    ((r.state n).native.drain.ledger (timed (r.state n)) i).phase = .draining old target ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch = epoch := by
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  revert noExit
  induction steps with
  | zero => intro _; exact ⟨phase, stamp⟩
  | succ j ih =>
    intro noExit
    let n := k+j
    have prior := ih (fun h lo hi => noExit h lo (by omega))
    cases sender : r.senderEvent n with
    | some action =>
      change ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) i).phase = .draining old target ∧
        ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) i).epoch = epoch
      rw [((r.senderMoveAt n action).mp sender).2.1]
      exact prior
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      have cfg : (r.state n).native.limits = some limits := by rwa [r.configurationIsImmutable]
      have stable := stepKeepsDrainingPhase step cfg prior.1 (noExit n (by dsimp [n]; omega) (by dsimp [n]; omega))
      exact ⟨stable.1.trans prior.1, stable.2.trans prior.2⟩

theorem keepsDrainingUntilConclusion (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (k i epoch : Nat) (old target : Mode)
    (phase : ((r.state k).native.drain.ledger (timed (r.state k)) i).phase = .draining old target)
    (stamp : ((r.state k).native.drain.ledger (timed (r.state k)) i).epoch = epoch)
    (noExit : ∀ n ≥ k, ¬ DrainExitLabel (r.state n) (r.event n) i) :
    ∀ n ≥ k, ((r.state n).native.drain.ledger (timed (r.state n)) i).phase = .draining old target ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch = epoch :=
  fun n later => keepsDrainingThrough r limits configured k i epoch old target phase stamp n later
    (fun j lower _ => noExit j lower)

def DrainingAt (s : NativeDrain.State) (f : TimedFleet.State) (i epoch : Nat) : Prop :=
  (∃ old target, (s.ledger f i).phase = .draining old target) ∧ (s.ledger f i).epoch = epoch

private theorem matchingControlBack {s t : NativeDrain.State} {f g : TimedFleet.State} {i epoch : Nat}
    (same : t.control i = s.control i) (post : DrainingAt t g i epoch) : DrainingAt s f i epoch := by
  obtain ⟨⟨old, target, draining⟩, stamp⟩ := post
  obtain ⟨c, stored⟩ := controlExistsDuringDrain draining
  have prior := same.symm.trans stored
  exact ⟨⟨old, target, by simpa [NativeDrain.State.ledger, stored, prior] using draining⟩,
    by simpa [NativeDrain.State.ledger, stored, prior] using stamp⟩

private theorem nativeDrainBack {s t : NativeDrain.State} {f g p event owner i ep}
    (step : NativeDrain.Step s f p event t g) (scope : event.cutoverIssue = some owner)
    (post : DrainingAt t g i ep) :
    DrainingAt s f i ep ∨ ∃ row, (NativeDrain.world g).dispatch.issues i = some row ∧ row.modeEpoch = ep := by
  by_cases same : i = owner
  · subst owner
    cases step <;> try exact Or.inl (matchingControlBack rfl post)
    case fence =>
      cases scope
      expose_names
      have exactEpoch := post.2
      simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put] at exactEpoch
      exact Or.inr ⟨{ x with stepless := decide (old = .a2), modeEpoch := x.modeEpoch+1 },
        by simp [NativeDrain.reflect, NativeDrain.world, put], exactEpoch⟩
    case finishSwitch =>
      cases scope
      obtain ⟨⟨_, _, clash⟩, _⟩ := post
      simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put] at clash
    case abortSwitch =>
      cases scope
      obtain ⟨⟨_, _, clash⟩, _⟩ := post
      simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put] at clash
    case crash =>
      cases scope
      have frame := processOnlyKeepsPhase _ _ _ .crashed
      obtain ⟨⟨old, target, draining⟩, stamp⟩ := post
      exact Or.inl ⟨⟨old, target, frame.1.symm.trans draining⟩, frame.2.symm.trans stamp⟩
    case boot =>
      cases scope
      have frame := processOnlyKeepsPhase _ _ _ .recovered
      obtain ⟨⟨old, target, draining⟩, stamp⟩ := post
      exact Or.inl ⟨⟨old, target, frame.1.symm.trans draining⟩, frame.2.symm.trans stamp⟩
  · have frame := (R9.nativeCutoverFramesOtherIssue step scope same).1
    obtain ⟨⟨old, target, phase⟩, stamp⟩ := post
    rw [frame] at phase stamp
    exact Or.inl ⟨⟨old, target, phase⟩, stamp⟩

private theorem attachedDrainBack (s : RuleRunner.State) (owner i ep : Nat)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (config : s.native.limits = some limits)
    (observes : RuleRunner.observeMode s.fleet owner s.mode)
    (post : DrainingAt (s.native.afterAttachedMode s.fleet owner next event).drain (RuleRunner.reflectMode s.fleet owner next) i ep) :
    DrainingAt s.native.drain s.fleet i ep ∨
      ∃ row, (NativeDrain.world (RuleRunner.reflectMode s.fleet owner next)).dispatch.issues i = some row ∧ row.modeEpoch = ep := by
  by_cases scoped : i = owner
  · subst i
    cases mirrors : NativeDrain.mirrorsControl event
    · exact Or.inl (matchingControlBack (attachedUnmirroredControl _ _ _ _ _ _ mirrors) post)
    · obtain ⟨row, found, _, _⟩ := observes
      have stamp := post.2
      have exactEpoch : next.epoch = ep := by
        simpa [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, mirrors, config,
          NativeDrain.State.ledger, NativeDrain.State.setControl, put] using stamp
      refine Or.inr ⟨{ row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next }, ?_, exactEpoch⟩
      change put (NativeDrain.world s.fleet).dispatch.issues owner
        ((NativeDrain.world s.fleet).dispatch.issues owner |>.map _) owner = _
      change (NativeDrain.world s.fleet).dispatch.issues owner = some row at found
      simp [put, found]
  · exact Or.inl (matchingControlBack (attachedOtherControl _ _ _ _ _ _ scoped) post)

theorem drainingHasEarlierLedgerOrAlignedRow {s t : RuleRunner.State} {p event i ep limits}
    (step : RuleRunner.Step Original s p event t) (config : s.native.limits = some limits)
    (post : DrainingAt t.native.drain t.fleet i ep) :
    DrainingAt s.native.drain s.fleet i ep ∨ ∃ row, (world t).dispatch.issues i = some row ∧ row.modeEpoch = ep := by
  cases captured : event.capturedFleet with
  | some label =>
    have frame := (step.captureEdge (by rw [config]; rfl) captured).2.1
    exact Or.inl (matchingControlBack (by rw [frame]; rfl) post)
  | none =>
    cases step <;> try exact Or.inl (matchingControlBack rfl post)
    case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
      cases (show some _ = (none : Option TimedFleet.Event) from captured)
    case mode => exact attachedDrainBack _ _ _ _ _ _ config (by assumption) post
    case drain => exact nativeDrainBack (by assumption) (by assumption) post
    case gap => exact Or.inl (matchingControlBack (congrFun (quietGapControl _ _ _ _ captured) i) post)
    case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl (matchingControlBack rfl post)
    case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd at post ⊢; split at post <;>
      exact Or.inl (matchingControlBack rfl post)

#print axioms drainingHasEarlierLedgerOrAlignedRow
#print axioms keepsDrainingThrough
#print axioms stepKeepsDrainingPhase
#print axioms keepsDrainingUntilConclusion

end Engine.V7.Contracts.Proofs.Outbox
