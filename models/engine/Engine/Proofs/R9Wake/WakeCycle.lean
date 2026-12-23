import Engine.Proofs.R9Wake.WakeBody
import Engine.Proofs.R9Wake.WakeReplayCarry

namespace Engine.V7.Contracts.Proofs.R9.WakeCycle

open Engine.V6 TimedFleet WakeBody
open OpaqueModeDrain (Phase)

private abbrev seed (merge : OpaqueMerge.State) := (WakeFirstDrain.tape merge).state 24
private abbrev draining : Phase := .draining .a2 .a1
private abbrev active : Phase := .active .a2
private abbrev duty : NativeDuties.Duty := .work 4
private abbrev carry : NativeDutyDrain.Disposition := ⟨answerDebt, .carry⟩

/-- This frame leaves rate and transport-cursor details free. Those may
change on clock or reconnect edges without changing any stored work. -/
structure Frame (merge : OpaqueMerge.State) (s : RuleRunner.State) (clock epoch : Nat) (phase : Phase) : Prop where
  fleet : s.fleet = body merge clock epoch
  unattached : s.modeIssue = none
  limits : s.native.limits = some {}
  quiet : s.native.pendingInput = none
  request : s.request = none
  ordinary : s.native.drain.rows = (seed merge).native.drain.rows
  control : s.native.drain.control = put (fun _ => none) 0 (some ⟨phase, epoch, .running⟩)
  duties : s.native.duties = (seed merge).native.duties
  finalization : s.native.finalization = (seed merge).native.finalization
  saved : s.native.savedReady = (seed merge).native.savedReady
  workerSource : s.native.workerSources = (seed merge).native.workerSources

structure Cut (merge : OpaqueMerge.State) (clock old : Nat) where
  state : RuleRunner.State
  cursor : GapControls.Cursor
  tracked : state.gap = some cursor
  disconnected : cursor.connected = false
  frame : Frame merge state clock (old + 1) draining
  snapshot : ∀ d, state.native.dutyDrain.snapshots (0, old, d) = if d = duty then some answerDebt else none
  future : ∀ epoch > old, ∀ d, state.native.dutyDrain.snapshots (0, epoch, d) = none
  fresh : ∀ epoch ≥ old, ∀ d, state.native.dutyDrain.proposals (0, epoch, d) = none ∧
    state.native.dutyDrain.dispositions (0, epoch, d) = none
  frozen : ∀ epoch, state.native.dutyDrain.growingCuts (0, epoch) = none

private theorem controlAt {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock epoch : Nat} {phase}
    (f : Frame merge s clock epoch phase) : (s.native.drain.ledger s.fleet 0).toControl = ⟨phase, epoch, .running⟩ := by
  simp [NativeDrain.State.ledger, f.control, put]

private theorem originalOrdinaryCovered {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock epoch : Nat} {phase}
    (f : Frame merge s clock epoch phase) (generation : Nat) : s.native.drain.coveredAtSwitch s.fleet 0 generation := by
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld
  · intro addr effect found
    change (s.native.drain.rows 0).effects addr = some effect at found
    rw [f.ordinary] at found
    obtain ⟨disposition, saved⟩ := WakeFirstDrain.firstDrainOrdinaryCovered merge addr effect found
    exact ⟨disposition, by change (s.native.drain.rows 0).dispositions addr = _; rw [f.ordinary]; exact saved⟩
  · rw [f.fleet]
    exact noHeldGrant merge clock epoch

private theorem tickKeepsRows (d : NativeDrain.State) (s t : TimedFleet.State) :
    (d.afterFleet s .tick t).rows = d.rows := by
  funext issue
  change { d.rows issue with
    effects := fun a => (NativeDrain.captureQueue d s t .tick issue a).orElse fun _ => (d.rows issue).effects a
    receipts := fun a => if NativeDrain.captureCommit s t .tick issue a then ((d.rows issue).effects a).map _
      else (d.rows issue).receipts a } = d.rows issue
  have queue (a : NativeDrain.Addr) : NativeDrain.captureQueue d s t .tick issue a = none := by
    obtain ⟨kind, id⟩ := a
    cases kind <;> rfl
  have commit (a : NativeDrain.Addr) : NativeDrain.captureCommit s t .tick issue a = false := by
    obtain ⟨kind, id⟩ := a
    cases kind <;> rfl
  simp only [queue, commit, Option.orElse, Bool.false_eq_true, ↓reduceIte]

private theorem frameReconnect {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock epoch : Nat} {phase}
    (f : Frame merge s clock epoch phase) (cursor : GapControls.Cursor) :
    Frame merge (connectedAt s cursor) clock epoch phase := by
  constructor <;> simp only [connectedAt, changesCursor, GapControls.Cursor.withFleet,
    GapControls.State.reconcile, RuleRunner.NativeState.captureGap, f.limits, RuleRunner.NativeState.afterFleet]
  all_goals first | exact f.fleet | exact f.unattached | exact f.request | exact f.limits | exact f.quiet |
    exact f.ordinary | exact f.control | exact f.duties | exact f.finalization | exact f.saved | exact f.workerSource

private theorem frameDisconnect {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock epoch : Nat} {phase}
    (f : Frame merge s clock epoch phase) (cursor : GapControls.Cursor) :
    Frame merge (offlineAgain s cursor) clock epoch phase := by
  constructor <;> simp only [offlineAgain, changesCursor, GapControls.Cursor.withFleet,
    RuleRunner.NativeState.captureGap, f.limits, RuleRunner.NativeState.afterFleet]
  all_goals first | exact f.fleet | exact f.unattached | exact f.request | exact f.limits | exact f.quiet |
    exact f.ordinary | exact f.control | exact f.duties | exact f.finalization | exact f.saved | exact f.workerSource

private theorem frameCarry {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock epoch : Nat} {phase}
    (f : Frame merge s clock epoch phase) (old : Nat) :
    Frame merge (recordCarry s 0 old duty answerDebt) clock epoch phase := f

private theorem frameTick {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock epoch : Nat} {phase}
    (f : Frame merge s clock epoch phase) (cursor : GapControls.Cursor) :
    Frame merge (tickReplay s cursor) (clock + 1) epoch phase := by
  have nextFleet : (tickReplay s cursor).fleet = body merge (clock + 1) epoch := by
    change { s.fleet with now := s.fleet.now + 1 } = _
    rw [f.fleet]
    rfl
  constructor <;> simp only [tickReplay, changesCursor, GapControls.Cursor.withFleet,
    RuleRunner.NativeState.captureGap, f.limits, RuleRunner.NativeState.captureFleet,
    RuleRunner.NativeState.afterFleet, NativeDuties.State.captureFleet, ↓reduceIte,
    Option.isSome_some, Bool.true_eq_true, tickKeepsRows]
  all_goals first | exact nextFleet | exact f.unattached | exact f.request | exact f.limits | exact f.quiet |
    exact f.ordinary | exact f.control | exact f.duties | exact f.finalization | exact f.saved | exact f.workerSource

private theorem frameAbort {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock old : Nat}
    (f : Frame merge s clock (old + 1) draining) :
    Frame merge (abortFrom s 0 (rowAt (old + 1))) clock (old + 2) active := by
  have noPending : ∀ id, ¬ NativeDrain.HeldPendingGrant s.fleet 0 id := by
    rw [f.fleet]; exact noHeldGrant merge clock (old + 1)
  constructor
  · change NativeDrain.reflect s.fleet 0 (rowAt (old + 1)) .a2 (old + 1 + 1) = _
    rw [f.fleet, bodyReflect]
  · exact f.unattached
  · exact f.limits
  · exact f.quiet
  · exact f.request
  · simp only [abortFrom, drainResult, NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ noPending,
      NativeDrain.State.setControl, f.ordinary]
  · change put s.native.drain.control 0 (some _) = _
    rw [f.control]
    funext i
    by_cases atRoot : i = 0 <;> simp [put, atRoot, rowAt]
  · exact f.duties
  · exact f.finalization
  · exact f.saved
  · exact f.workerSource

private theorem frameFence {merge : OpaqueMerge.State} {s : RuleRunner.State} {clock old : Nat}
    (f : Frame merge s clock old active) :
    Frame merge (fenceFrom s 0 (rowAt old)) clock (old + 1) draining := by
  constructor
  · change NativeDrain.reflect s.fleet 0 (rowAt old) .a2 (old + 1) = _
    rw [f.fleet, bodyReflect]
  · exact f.unattached
  · exact f.limits
  · exact f.quiet
  · exact f.request
  · exact f.ordinary
  · change put s.native.drain.control 0 (some _) = _
    rw [f.control]
    funext i
    by_cases atRoot : i = 0 <;> simp [put, atRoot, rowAt]
  · exact f.duties
  · exact f.finalization
  · exact f.saved
  · exact f.workerSource

private def up {merge clock old} (c : Cut merge clock old) := connectedAt c.state c.cursor
private def online {merge clock old} (c : Cut merge clock old) :=
  (c.cursor.withFleet c.state.fleet).reconcile.cursor
private def carrying {merge clock old} (c : Cut merge clock old) := recordCarry (up c) 0 old duty answerDebt
private def ticked {merge clock old} (c : Cut merge clock old) := tickReplay (carrying c) (online c)
private def down {merge clock old} (c : Cut merge clock old) := offlineAgain (ticked c) (online c)
private noncomputable def aborted {merge clock old} (c : Cut merge clock old) :=
  abortFrom (down c) 0 (rowAt (old + 1))
private noncomputable def next {merge clock old} (c : Cut merge clock old) :=
  fenceFrom (aborted c) 0 (rowAt (old + 2))

private theorem upFrame {merge clock old} (c : Cut merge clock old) :
    Frame merge (up c) clock (old + 1) draining := frameReconnect c.frame c.cursor
private theorem carryFrame {merge clock old} (c : Cut merge clock old) :
    Frame merge (carrying c) clock (old + 1) draining := frameCarry (upFrame c) old
private theorem tickFrame {merge clock old} (c : Cut merge clock old) :
    Frame merge (ticked c) (clock + 1) (old + 1) draining := frameTick (carryFrame c) (online c)
private theorem downFrame {merge clock old} (c : Cut merge clock old) :
    Frame merge (down c) (clock + 1) (old + 1) draining := frameDisconnect (tickFrame c) (online c)
private theorem abortFrame {merge clock old} (c : Cut merge clock old) :
    Frame merge (aborted c) (clock + 1) (old + 2) active := frameAbort (downFrame c)

private theorem upDebt {merge clock old} (c : Cut merge clock old) :
    (up c).native.dutyDrain = c.state.native.dutyDrain := by
  simp [up, connectedAt, changesCursor, RuleRunner.NativeState.captureGap, c.frame.limits,
    RuleRunner.NativeState.afterFleet]

private theorem downDebt {merge clock old} (c : Cut merge clock old) :
    (down c).native.dutyDrain = c.state.native.dutyDrain.record 0 old duty carry := by
  change (offlineAgain (ticked c) (online c)).native.dutyDrain = _
  rw [show (offlineAgain (ticked c) (online c)).native.dutyDrain = (ticked c).native.dutyDrain by
    simp [offlineAgain, changesCursor, RuleRunner.NativeState.captureGap, (tickFrame c).limits,
      RuleRunner.NativeState.afterFleet]]
  rw [show (ticked c).native.dutyDrain = (carrying c).native.dutyDrain by
    simp [ticked, tickReplay, changesCursor, RuleRunner.NativeState.captureGap, (carryFrame c).limits,
      RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet]]
  change (up c).native.dutyDrain.record 0 old duty carry = _
  rw [upDebt]

private theorem carryMove {merge clock old} (c : Cut merge clock old) :
    RuleRunner.Step Original (up c) .dispatch (.dutyDrain 0 old duty carry) (carrying c) := by
  apply RuleRunner.Step.dutyDrain
  have control := controlAt (upFrame c)
  have live : ((up c).native.drain.ledger (up c).fleet 0).process ≠ .crashed := by
    change ((up c).native.drain.ledger (up c).fleet 0).toControl.process ≠ _
    rw [control]; intro bad; cases bad
  refine ⟨by simp [(upFrame c).limits], live, congrArg NativeDrain.Control.epoch control,
    by rw [upDebt]; exact (c.fresh old (Nat.le_refl _) duty).2, .a1,
    congrArg NativeDrain.Control.phase control, Or.inl ⟨?_, ?_⟩⟩
  · rw [upDebt]; exact (c.fresh old (Nat.le_refl _) duty).1
  · refine .carry answerDebt answerDebt ?_ ?_ ⟨rfl, rfl, rfl, fun _ same => same⟩
    · rw [upDebt, NativeDutyDrain.State.frozenCut (c.frozen old), c.snapshot]
      rfl
    · rw [(upFrame c).fleet, onlyAnswer]
      rfl

private theorem carriedResolution {merge clock old} (c : Cut merge clock old) :
    (down c).native.dutyDrain.resolve (down c).fleet 0 old duty = some carry := by
  apply NativeDutyDrain.State.resolveCarry
  · rw [downDebt]
    exact (c.fresh old (Nat.le_refl _) duty).2
  · simp [downDebt, NativeDutyDrain.State.record, put]
  · change ¬ (NativeDuties.world (down c).fleet).dispatch.decided 4 ≠ none
    rw [(downFrame c).fleet]
    exact fun handled => handled rfl
  · rw [(downFrame c).fleet]
    intro impossible
    rcases impossible with invalid | impossible
    · exact notInvalidated merge (clock + 1) (old + 1) invalid
    · cases impossible
  · rw [(downFrame c).fleet, onlyAnswer]
    rfl

private theorem carriedCovered {merge clock old} (c : Cut merge clock old) :
    (down c).native.dutyDrain.covered (down c).fleet 0 .a2 old := by
  have frozen : (down c).native.dutyDrain.growingCuts (0, old) = none := by
    rw [downDebt]; exact c.frozen old
  refine ⟨?_, ?_⟩
  · intro d debt seen
    rw [NativeDutyDrain.State.frozenCut frozen, downDebt] at seen
    change c.state.native.dutyDrain.snapshots (0, old, d) = some debt at seen
    rw [c.snapshot] at seen
    by_cases same : d = duty
    · subst d; rw [carriedResolution]; rfl
    · rw [ite_eq_right same] at seen
      cases seen
  · intro d rec seen
    by_cases same : d = duty
    · subst d; rw [carriedResolution]; rfl
    · rw [downDebt] at seen
      change put c.state.native.dutyDrain.proposals (0, old, duty) (some carry) (0, old, d) = some rec at seen
      have apart : ((0, old, d) : NativeDutyDrain.Address) ≠ (0, old, duty) :=
        fun h => same (congrArg (fun a : NativeDutyDrain.Address => a.2.2) h)
      simp [put, apart, (c.fresh old (Nat.le_refl _) d).1] at seen

private theorem abortMove {merge clock old} (c : Cut merge clock old) :
    RuleRunner.Step Original (down c) .dispatch (.drain (.abortSwitch 0 (old + 1))) (aborted c) := by
  have f := downFrame c
  have ctrl := controlAt f
  apply abortsWhileOffline (down c) 0 (rowAt (old + 1))
  · change (NativeDrain.world (down c).fleet).dispatch.issues 0 = _
    rw [f.fleet]; exact bodyRow merge (clock + 1) (old + 1)
  · exact f.unattached
  · exact congrArg NativeDrain.Control.phase ctrl
  · change ((down c).native.drain.ledger (down c).fleet 0).toControl.process ≠ _
    rw [ctrl]; intro bad; cases bad
  · exact congrArg NativeDrain.Control.epoch ctrl
  · exact originalOrdinaryCovered f _
  · simp only [rowAt, Nat.add_sub_cancel]
    exact carriedCovered c

private theorem fenceMove {merge clock old} (c : Cut merge clock old) :
    RuleRunner.Step Original (aborted c) .dispatch (.drain (.fence 0 .a1)) (next c) := by
  have f := abortFrame c
  have ctrl := controlAt f
  apply fencesWhileOffline (aborted c) 0 (rowAt (old + 2))
  · change (NativeDrain.world (aborted c).fleet).dispatch.issues 0 = _
    rw [f.fleet]; exact bodyRow merge (clock + 1) (old + 2)
  · exact f.unattached
  · exact congrArg NativeDrain.Control.phase ctrl
  · change ((aborted c).native.drain.ledger (aborted c).fleet 0).toControl.process ≠ _
    rw [ctrl]; intro bad; cases bad
  · rfl
  · exact congrArg NativeDrain.Control.epoch ctrl

private theorem abortDebt {merge clock old} (c : Cut merge clock old) :
    (aborted c).native.dutyDrain = (c.state.native.dutyDrain.record 0 old duty carry).conclude
      (down c).fleet 0 .a2 old .a2 (old + 2) := by
  have f := downFrame c
  have ctrl := controlAt f
  simp only [aborted, abortFrom, drainResult, RuleRunner.Rules.afterNativeDutyDrain,
    RuleRunner.Rules.afterDutyDrain, f.limits, Option.isNone_some, Bool.false_or]
  change _ = _
  rw [show ((down c).native.drain.ledger (down c).fleet 0).phase = draining from
    congrArg NativeDrain.Control.phase ctrl,
    show ((down c).native.drain.ledger (down c).fleet 0).epoch = old + 1 from
      congrArg NativeDrain.Control.epoch ctrl, downDebt]
  simp [Original, RuleRunner.Rules.dropsDutyHandover]

private theorem nextDebt {merge clock old} (c : Cut merge clock old) :
    (next c).native.dutyDrain = (aborted c).native.dutyDrain.fence (aborted c).fleet 0 .a2 (old + 2) := by
  have f := abortFrame c
  have ctrl := controlAt f
  simp only [next, fenceFrom, drainResult, RuleRunner.Rules.afterNativeDutyDrain,
    RuleRunner.Rules.afterDutyDrain, f.limits, Option.isNone_some, Bool.false_or]
  rw [show ((aborted c).native.drain.ledger (aborted c).fleet 0).phase = active from
    congrArg NativeDrain.Control.phase ctrl,
    show ((aborted c).native.drain.ledger (aborted c).fleet 0).epoch = old + 2 from
      congrArg NativeDrain.Control.epoch ctrl]
  rfl

noncomputable def nextCut {merge clock old} (c : Cut merge clock old) : Cut merge (clock + 1) (old + 2) where
  state := next c
  cursor := { online c with connected := false, published := (online c).published + 1 + 1 }
  tracked := rfl
  disconnected := rfl
  frame := frameFence (abortFrame c)
  snapshot d := by
    rw [nextDebt]
    have blank : (aborted c).native.dutyDrain.snapshots (0, old + 2, d) = none := by
      rw [abortDebt]; exact c.future (old + 2) (by omega) d
    simp [NativeDutyDrain.State.fence, (abortFrame c).fleet, onlyAnswer, blank]
  future epoch later d := by
    rw [nextDebt, abortDebt]
    have other : epoch ≠ old + 2 := by omega
    simp [NativeDutyDrain.State.fence, NativeDutyDrain.State.conclude, NativeDutyDrain.State.record,
      other, c.future epoch (by omega) d]
  fresh epoch later d := by
    rw [nextDebt, abortDebt]
    have other : epoch ≠ old := by omega
    have addr : ((0, epoch, d) : NativeDutyDrain.Address) ≠ (0, old, duty) :=
      fun h => other (congrArg (fun a : NativeDutyDrain.Address => a.2.1) h)
    simpa [NativeDutyDrain.State.fence, NativeDutyDrain.State.conclude, NativeDutyDrain.State.record,
      put, other, addr] using c.fresh epoch (by omega) d
  frozen epoch := by
    rw [nextDebt, abortDebt]
    exact c.frozen epoch

/-- The full six-move recurrence ends at the next disconnected frozen cut.
There is never a connected sample with the native mode active. -/
theorem cycleEdges {merge clock old} (c : Cut merge clock old) :
    RuleRunner.Step Original c.state .daemon (.gap (.reconnect c.cursor.published)) (up c) ∧
    RuleRunner.Step Original (up c) .dispatch (.dutyDrain 0 old duty carry) (carrying c) ∧
    RuleRunner.Step Original (carrying c) .daemon (.gap (.fleet .tick)) (ticked c) ∧
    RuleRunner.Step Original (ticked c) .daemon (.gap .disconnect) (down c) ∧
    RuleRunner.Step Original (down c) .dispatch (.drain (.abortSwitch 0 (old + 1))) (aborted c) ∧
    RuleRunner.Step Original (aborted c) .dispatch (.drain (.fence 0 .a1)) (nextCut c).state :=
  ⟨reconnectsInsideDrain _ _ c.tracked c.frame.unattached c.disconnected {} c.frame.limits,
    carryMove c, tickReplayStep _ _ {} (carryFrame c).limits (carryFrame c).unattached rfl rfl (carryFrame c).quiet,
    disconnectsInsideDrain _ _ rfl (tickFrame c).unattached rfl {} (tickFrame c).limits, abortMove c, fenceMove c⟩

#print axioms nextCut
#print axioms cycleEdges

private theorem seedDebt (merge : OpaqueMerge.State) :
    (seed merge).native.dutyDrain = ({} : NativeDutyDrain.State).fence
      (WakeFirstDrain.before merge).fleet 0 .a2 0 := rfl

noncomputable def firstCut (merge : OpaqueMerge.State) : Cut merge 0 0 where
  state := seed merge
  cursor := (seed merge).gap.getD (GapControls.initial (seed merge).fleet).cursor
  tracked := rfl
  disconnected := rfl
  frame := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  snapshot d := by
    rw [seedDebt, ← bodyAtZero merge]
    simp [NativeDutyDrain.State.fence, onlyAnswer]
  future epoch later d := by
    rw [seedDebt]
    have other : epoch ≠ 0 := by omega
    simp [NativeDutyDrain.State.fence, other]
  fresh _ _ _ := ⟨rfl, rfl⟩
  frozen _ := rfl

noncomputable def sample {merge clock old} (c : Cut merge clock old) : Nat → RuleRunner.State
  | 0 => c.state
  | 1 => up c
  | 2 => carrying c
  | 3 => ticked c
  | 4 => down c
  | _ => aborted c

def owner : Nat → Part
  | 0 | 2 | 3 => .daemon
  | _ => .dispatch

def event {merge clock old} (c : Cut merge clock old) : Nat → RuleRunner.Event
  | 0 => .gap (.reconnect c.cursor.published)
  | 1 => .dutyDrain 0 old duty carry
  | 2 => .gap (.fleet .tick)
  | 3 => .gap .disconnect
  | 4 => .drain (.abortSwitch 0 (old + 1))
  | _ => .drain (.fence 0 .a1)

theorem inside {merge clock old} (c : Cut merge clock old) (j : Nat) (bound : j < 5) :
    RuleRunner.Step Original (sample c j) (owner j) (event c j) (sample c (j + 1)) := by
  obtain ⟨reconnect, carry, tick, disconnect, abort, _⟩ := cycleEdges c
  rcases j with _ | _ | _ | _ | _ | excess
  · exact reconnect
  · exact carry
  · exact tick
  · exact disconnect
  · exact abort
  · omega

theorem closeRound {merge clock old} (c : Cut merge clock old) :
    RuleRunner.Step Original (sample c 5) (owner 5) (event c 5) (sample (nextCut c) 0) :=
  (cycleEdges c).2.2.2.2.2

theorem sampleFrame {merge clock old} (c : Cut merge clock old) (j : Nat) :
    Frame merge (sample c j) (clock + if j < 3 then 0 else 1)
      (old + if j < 5 then 1 else 2) (if j < 5 then draining else active) := by
  rcases j with _ | _ | _ | _ | _ | excess
  · exact c.frame
  · exact upFrame c
  · exact carryFrame c
  · exact tickFrame c
  · exact downFrame c
  · have bound : ¬ excess + 1 + 1 + 1 + 1 + 1 < 5 := by omega
    have clocked : ¬ excess + 1 + 1 + 1 + 1 + 1 < 3 := by omega
    simpa only [sample, ite_eq_right bound, ite_eq_right clocked] using abortFrame c

theorem lastDisconnected {merge clock old} (c : Cut merge clock old) :
    ∃ cursor, (sample c 5).gap = some cursor ∧ cursor.connected = false := ⟨_, rfl, rfl⟩

theorem sampleTracked {merge clock old} (c : Cut merge clock old) (j : Nat) :
    ∃ cursor, (sample c j).gap = some cursor := by
  rcases j with _ | _ | _ | _ | _ | _
  · exact ⟨c.cursor, c.tracked⟩
  all_goals exact ⟨_, rfl⟩

theorem frameControl {merge clock epoch s phase} (f : Frame merge s clock epoch phase) :
    (s.native.drain.ledger s.fleet 0).toControl = ⟨phase, epoch, .running⟩ := controlAt f

#print axioms firstCut
#print axioms sample
#print axioms owner
#print axioms event
#print axioms inside
#print axioms closeRound
#print axioms sampleFrame
#print axioms lastDisconnected
#print axioms sampleTracked
#print axioms frameControl

#print axioms Frame
#print axioms Cut

end Engine.V7.Contracts.Proofs.R9.WakeCycle
