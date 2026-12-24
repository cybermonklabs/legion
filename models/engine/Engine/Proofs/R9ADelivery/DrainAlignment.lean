import Engine.Proofs.R9ADelivery.DrainOrigin
import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.R9.ModeEpoch

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem nativeFenceRow {s t : NativeDrain.State} {f g : TimedFleet.State} {p issue target}
    (step : NativeDrain.Step s f p (.fence issue target) t g) :
    ∃ row, (NativeDrain.world g).dispatch.issues issue = some row ∧ row.modeEpoch = (t.ledger g issue).epoch := by
  cases step
  expose_names
  refine ⟨{x with modeEpoch := x.modeEpoch + 1, stepless := decide (old = .a2)}, ?_, ?_⟩
  · simp [NativeDrain.reflect, NativeDrain.world, put]
  · simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]

private theorem attachedFenceRow {rules : Rules} {s t : RuleRunner.State} {p issue target limits}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (attach : s.modeIssue = some issue) (cfg : s.native.limits = some limits) :
    ∃ row, (world t).dispatch.issues issue = some row ∧
      row.modeEpoch = (t.native.drain.ledger t.fleet issue).epoch := by
  cases step
  expose_names
  have exactIssue := Option.some.inj (bound.symm.trans attach)
  subst issue
  obtain ⟨row, known, _, _⟩ := observes
  refine ⟨{row with modeEpoch := t.epoch, stepless := RuleRunner.modeIsA2 t}, ?_, ?_⟩
  · change put (world s).dispatch.issues issue_1 ((world s).dispatch.issues issue_1 |>.map _) issue_1 = _
    simp [known, put]
  · simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
      NativeDrain.State.ledger, NativeDrain.State.setControl, cfg, put]

theorem fenceWritesAlignedRow (r : Runner Original) {n i old : Nat} {owner target : OpaqueModeDrain.Mode}
    {limits : Limits} (cfg : (r.state n).native.limits = some limits) (fence : IssueFenceAt r i old n owner target) :
    ∃ row, (world (r.state (n + 1))).dispatch.issues i = some row ∧
      row.modeEpoch = ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) i).epoch := by
  rcases fence.2.2 with native | ⟨attach, selected⟩
  · exact nativeFenceRow (r.nativeStepAt n _ native (by intro _ h; cases h)).drainEffect
  · exact attachedFenceRow (r.nativeStepAt n _ selected (by intro _ h; cases h)) attach cfg

private theorem nativeFenceHasPreRow {d d' : NativeDrain.State} {f g : TimedFleet.State} {p issue target owner}
    (step : NativeDrain.Step d f p (.fence issue target) d' g)
    (activeBefore : (d.ledger f issue).phase = .active owner) :
    ∃ row, (NativeDrain.world f).dispatch.issues issue = some row ∧
      row.modeEpoch = (d.ledger f issue).epoch ∧ NativeDrain.issueMode row = owner := by
  cases step
  expose_names
  exact ⟨_, found, epoch.symm, mode.trans (OpaqueModeDrain.Phase.active.inj (active.symm.trans activeBefore))⟩

private theorem attachedFenceHasPreRow {rules : Rules} {s t : RuleRunner.State} {p i target limits owner}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (attach : s.modeIssue = some i) (cfg : s.native.limits = some limits)
    (activeBefore : (s.native.drain.ledger s.fleet i).phase = .active owner) :
    ∃ row, (world s).dispatch.issues i = some row ∧
      row.modeEpoch = (s.native.drain.ledger s.fleet i).epoch ∧ NativeDrain.issueMode row = owner := by
  have agrees := step.attachedControlAgreesAtPhaseEdge cfg attach rfl
  cases step
  expose_names
  have same := Option.some.inj (bound.symm.trans attach)
  subst i
  obtain ⟨row, found, stamp, mode⟩ := observes
  have seesActive := agrees.1.symm.trans activeBefore
  refine ⟨row, found, stamp.trans agrees.2.1.symm, ?_⟩
  cases owner <;> simp [NativeDrain.issueMode, mode, RuleRunner.modeIsA2, seesActive]

/-- A real fence reads the same old mode epoch from its Dispatch row
and from its issue control. -/
theorem fenceReadsAlignedDecider (r : Runner Original) {n i old : Nat} {owner target : OpaqueModeDrain.Mode}
    {limits : Limits} (cfg : (r.state n).native.limits = some limits) (fence : IssueFenceAt r i old n owner target) :
    ∃ row, (world (r.state n)).dispatch.issues i = some row ∧ row.modeEpoch = old ∧ NativeDrain.issueMode row = owner := by
  have read : ∃ row, (world (r.state n)).dispatch.issues i = some row ∧
      row.modeEpoch = ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch ∧
      NativeDrain.issueMode row = owner := by
    rcases fence.2.2 with native | ⟨attach, selected⟩
    · exact nativeFenceHasPreRow (r.nativeStepAt n _ native (by intro _ h; cases h)).drainEffect fence.1
    · exact attachedFenceHasPreRow (r.nativeStepAt n _ selected (by intro _ h; cases h)) attach cfg fence.1
  obtain ⟨row, found, stamp, mode⟩ := read
  exact ⟨row, found, stamp.trans fence.2.1, mode⟩

#print axioms fenceReadsAlignedDecider

theorem fenceReadsAlignedRow (r : Runner Original) {n i old : Nat} {owner target : OpaqueModeDrain.Mode}
    {limits : Limits} (cfg : (r.state n).native.limits = some limits) (fence : IssueFenceAt r i old n owner target) :
    ∃ row, (world (r.state n)).dispatch.issues i = some row ∧ row.modeEpoch = old := by
  obtain ⟨row, found, stamp, _⟩ := fenceReadsAlignedDecider r cfg fence
  exact ⟨row, found, stamp⟩

/-- Once the row has recorded a fence, no later cut can fence the same
issue again with that old epoch. This also orders typed proposal origins. -/
theorem uniqueIssueFenceAtEpoch (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) {issue epoch left right : Nat}
    {leftOwner leftTarget rightOwner rightTarget : OpaqueModeDrain.Mode}
    (first : IssueFenceAt r issue epoch left leftOwner leftTarget)
    (second : IssueFenceAt r issue epoch right rightOwner rightTarget) : left = right := by
  have notLater (i j : Nat) {owner target laterOwner laterTarget : OpaqueModeDrain.Mode}
      (one : IssueFenceAt r issue epoch i owner target) (two : IssueFenceAt r issue epoch j laterOwner laterTarget)
      (strict : i < j) : False := by
    have cfgI := (r.configurationIsImmutable i).trans config
    have cfgJ := (r.configurationIsImmutable j).trans config
    obtain ⟨row, found, stamp⟩ := fenceWritesAlignedRow r cfgI one
    have advanced := stamp.trans (fenceStartsAndAdvances r cfgI one).2
    obtain ⟨next, visible, grows⟩ := R9.issueModeEpochNeverBackwards r limits config (i + 1) issue row found j
      (Nat.succ_le_of_lt strict)
    obtain ⟨before, saved, previous⟩ := fenceReadsAlignedRow r cfgJ two
    have same := Option.some.inj (visible.symm.trans saved)
    subst before
    omega
  rcases Nat.lt_trichotomy left right with earlier | same | later
  · exact (notLater left right first second earlier).elim
  · exact same
  · exact (notLater right left second first later).elim

#print axioms fenceWritesAlignedRow
#print axioms fenceReadsAlignedRow
#print axioms uniqueIssueFenceAtEpoch

/-- The draining ledger does not borrow its epoch from a different run
or mode while the actual Dispatch issue row remains in this drain. -/
theorem drainingUsesIssueEpoch (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i : Nat) :
    ∀ old target, IssueDrainPhase (r.state n) i old target →
    ∃ row, (world (r.state n)).dispatch.issues i = some row ∧
      row.modeEpoch = ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch := by
  induction n with
  | zero =>
    intro old target phase
    obtain ⟨_, _, _, empty⟩ := boot.1
    unfold IssueDrainPhase at phase
    rw [boot.2.2.2.2.2, empty] at phase
    cases phase
  | succ n ih =>
    intro old target post
    have cfg := (r.configurationIsImmutable n).trans config
    cases prior : ((r.state n).native.drain.ledger (timed (r.state n)) i).phase with
    | active owner =>
      obtain ⟨selected, _⟩ := activeEntersDrainAt r config n i owner old target prior post
      exact fenceWritesAlignedRow r cfg selected
    | draining former aim =>
      obtain ⟨row, found, aligned⟩ := ih former aim prior
      have noActive (owner : OpaqueModeDrain.Mode) :
          ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) i).phase ≠ .active owner := by
        intro active
        exact OpaqueModeDrain.Phase.noConfusion (post.symm.trans active)
      have epoch := (nonactiveEdgeKeepsDraining r config n i prior noActive).2
      rcases Ownership.runPhaseMove r n i cfg with stable | ⟨_, _, _, _, matched⟩ | ⟨generation, picked⟩
      · obtain ⟨next, nextAt, _⟩ := R9.issueModeEpochNeverBackwards r limits config n i row found (n + 1) (Nat.le_succ _)
        exact ⟨next, nextAt, (stable.1 row next found nextAt).1.symm.trans (aligned.trans epoch.symm)⟩
      · exact matched
      · obtain ⟨owner, ended⟩ := Ownership.certifiedConclusionAt r n i generation cfg picked
        exact (noActive owner ended.installed.1).elim

#print axioms drainingUsesIssueEpoch

end Engine.V7.Contracts.Proofs.R9ADelivery
