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

#print axioms keepsDrainingThrough
#print axioms stepKeepsDrainingPhase
#print axioms keepsDrainingUntilConclusion

end Engine.V7.Contracts.Proofs.Outbox
