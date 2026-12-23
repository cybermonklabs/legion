import Engine.Proofs.R12a.GrantReady
import Engine.Proofs.R12a.StopArrival

namespace Engine.V7.Contracts.Proofs.R12a.TrackedStop

open Engine.V6 TimedFleet RuleRunner

private def policy (bad : Bool) : Rules :=
  { gap := if bad then .losesGapSnapshot else .original }

private def tracked (s : RuleRunner.State) (cursor : GapControls.Cursor) : RuleRunner.State :=
  { s with gap := some cursor }

private def ordinary : TimedFleet.Event → Prop
  | .base (.engine (.engine (.create _))) | .base (.engine (.engine (.resumed _)))
  | .base (.admission (.reserve _)) | .base (.admission (.reply _)) | .base (.terminal (.submit _))
  | .base (.terminal (.answer _)) | .start .. | .send _ => True
  | _ => False

private theorem nativePermit (bad : Bool) {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event}
    (permit : Original.permitsNativeFleet s e t) : (policy bad).permitsNativeFleet s e t := by
  cases cfg : s.native.limits with
  | none => simp [Rules.permitsNativeFleet, cfg]
  | some limits =>
    simp only [Rules.permitsNativeFleet, cfg] at permit ⊢
    refine ⟨permit.1, ?_⟩
    cases e <;> try exact permit.2
    case start => exact ⟨permit.2.1, Or.inl (permit.2.2.resolve_right (by decide))⟩
    case worker => exact ⟨permit.2.1, Or.inl (permit.2.2.resolve_right (by decide))⟩
    case send =>
      exact ⟨permit.2.1, fun a found =>
        ⟨(permit.2.2 a found).1, Or.inl ((permit.2.2 a found).2.resolve_right (by decide))⟩⟩
    case base action =>
      cases action <;> try exact permit.2
      case admission action => cases action <;> exact permit.2
      case engine action =>
        cases action <;> try exact permit.2
        case engine action => cases action <;> exact permit.2

private theorem trackFleet (bad : Bool) {s t : RuleRunner.State} {p : Part} {e : TimedFleet.Event}
    (cursor : GapControls.Cursor) (ordinaryEdge : ordinary e)
    (step : RuleRunner.Step Original s p (.fleet e) t)
    (configured : s.native.limits.isSome = true)
    (online : p ≠ .daemon ∨ cursor.connected = true)
    (authorized : (cursor.withFleet s.fleet).actGuard e) :
    RuleRunner.Step (policy bad) (tracked s cursor) p (.gap (.fleet e))
      (tracked t ((cursor.withFleet s.fleet).afterFleet p t.fleet).cursor) := by
  have lift {after : TimedFleet.State} (edge : TimedFleet.Step s.fleet p e after)
      (keeps : s.keepsMode after) (parent : Original.parent.keeps e)
      (guard : Original.permitsNativeFleet s e after) (drain : Original.permitsDrainFleet s e after) :
      RuleRunner.Step (policy bad) (tracked s cursor) p (.gap (.fleet e))
        (tracked { s with fleet := after, native := s.native.captureFleet s.fleet e after }
          ((cursor.withFleet s.fleet).afterFleet p after).cursor) := by
    have move := GapControls.Step.native (v := (policy bad).gap) (cursor.withFleet s.fleet) edge online
      (Or.inl authorized)
    have configured' : ∃ limits, s.native.limits = some limits := by
      cases found : s.native.limits with
      | none => simp [found] at configured
      | some limits => exact ⟨limits, rfl⟩
    obtain ⟨limits, found⟩ := configured'
    have native : (policy bad).permitsNativeGap (tracked s cursor) (.fleet e) after := by
      simpa only [tracked, Rules.permitsNativeGap, found] using nativePermit bad guard
    have drained : (policy bad).permitsDrainGap (tracked s cursor) (.fleet e) after := by
      simpa only [tracked, Rules.permitsDrainGap, Rules.permitsDrainFleet, found] using drain
    have capture : s.native.captureGap s.fleet (.fleet e) after =
        s.native.captureFleet s.fleet e after := by simp [NativeState.captureGap, found]
    have projected : ((cursor.withFleet s.fleet).afterFleet p after).fleet = after := rfl
    simpa only [tracked, projected, capture] using RuleRunner.Step.gap (rules := policy bad) (tracked s cursor)
      rfl move keeps parent native drained
  cases step
  case fleet => exact lift (Audit.originalStep (by assumption)) (by assumption) (by assumption) (by assumption) (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact lift (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact ordinaryEdge.elim
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact lift native (by assumption) (Or.inl rfl) (by assumption) (by assumption)
    · cases observed <;> exact ordinaryEdge.elim

private def baseSample (n : Nat) : Nat :=
  if n < 5 then n else if n ≤ 10 then n - 1 else n - 2

private def cursorAt (merge : OpaqueMerge.State) (n : Nat) : GapControls.Cursor :=
  { observed := GapControls.Snapshot.read (grantLaunchState merge (if n < 5 then 0 else 4)).fleet
    connected := decide (n < 11)
    published := if n = 0 then 0 else if n = 1 then 1 else if n < 4 then 2 else if n < 12 then 3 else if n = 12 then 4 else 5
    acknowledged := if n < 5 then 0 else 3 }

noncomputable def state (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  tracked (stopResumeState merge (baseSample n)) (cursorAt merge n)

def event (n : Nat) : RuleRunner.Event :=
  if n = 4 then .gap (.reconnect 3)
  else if n = 10 then .gap .disconnect
  else match stopResumeEvent (baseSample n) with
    | .fleet e => .gap (.fleet e)
    | other => other

def owner (n : Nat) : Part :=
  if n = 4 ∨ n = 10 then .daemon else stopResumeOwner (baseSample n)

private theorem guardAtOldEpoch {f : TimedFleet.State} {cursor : GapControls.Cursor} {status : IssueStatus}
    (observed : cursor.observed.issues 0 = some (status, 0)) :
    (cursor.withFleet f).beforeNewAct ⟨0, 0⟩ := by
  refine ⟨⟨status, observed⟩, ?_⟩
  rintro ⟨id, attempt, seenStatus, epoch, _, _, _, other, earlier⟩
  change cursor.observed.issues 0 = some (seenStatus, epoch) at other
  have zero : 0 = epoch := congrArg Prod.snd (Option.some.inj (observed.symm.trans other))
  omega

/-- Replay starts from an empty cursor, reads the actual grant, and loses the
connection only after the architect really submitted the stop. -/
theorem bootCursor (merge : OpaqueMerge.State) :
    (state merge 0).gap = some (GapControls.initial (state merge 0).fleet).cursor := rfl

private theorem trackVerdict (bad : Bool) {s t : RuleRunner.State} {verdict : EligibilityVerdict}
    (cursor : GapControls.Cursor) (step : RuleRunner.Step Original s .dispatch (.eligibility verdict) t) :
    RuleRunner.Step (policy bad) (tracked s cursor) .dispatch (.eligibility verdict)
      (tracked t { cursor with published := cursor.published + 1 }) := by
  cases step
  exact .eligibility _ verdict (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption)

private theorem trackReady (bad : Bool) {s t : RuleRunner.State} {id : SessionId}
    (cursor : GapControls.Cursor) (step : RuleRunner.Step Original s .daemon (.acceptReady id) t) :
    RuleRunner.Step (policy bad) (tracked s cursor) .daemon (.acceptReady id) (tracked t cursor) := by
  cases step with
  | acceptReady id ticket next buffered pending sent current timely receives mode drain =>
    have epoch : (policy bad).authorizesReady (tracked s cursor) ticket := by
      refine ⟨current.1, current.2.imp (fun unconfigured => unconfigured) ?_⟩
      intro allowed
      exact Or.inl (allowed.resolve_right (by decide))
    exact .acceptReady (tracked s cursor) id ticket next buffered pending sent epoch timely receives mode drain

private theorem nativeAt (merge : OpaqueMerge.State) (n : Nat) (within : n < 11) :
    RuleRunner.Step Original (stopResumeState merge n) (stopResumeOwner n) (stopResumeEvent n)
      (stopResumeState merge (n + 1)) :=
  (stopResumePrefixStep merge n within).1

private theorem replayStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 13) :
    RuleRunner.Step (policy bad) (state merge n) (owner n) (event n) (state merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact trackFleet bad (cursorAt merge 0) trivial (nativeAt merge 0 (by decide)) rfl (Or.inr rfl) trivial
  · exact trackVerdict bad (cursorAt merge 1) (nativeAt merge 1 (by decide))
  · exact trackFleet bad (cursorAt merge 2) trivial (nativeAt merge 2 (by decide)) rfl (Or.inr rfl) trivial
  · exact trackFleet bad (cursorAt merge 3) trivial (nativeAt merge 3 (by decide)) rfl (Or.inr rfl) trivial
  · exact .gap (rules := policy bad) (state merge 4) rfl (.reconnect _ (Or.inr (by change 1 < 3; decide)))
      (by intro _ absent; cases absent) trivial trivial trivial
  · exact trackFleet bad (cursorAt merge 5) trivial (nativeAt merge 4 (by decide)) rfl (Or.inr rfl)
      (guardAtOldEpoch (status := .in_progress) rfl)
  · refine trackFleet bad (cursorAt merge 6) trivial (nativeAt merge 5 (by decide)) rfl (Or.inr rfl) ?_
    intro attempt found
    have exactAttempt : (⟨⟨0, 0⟩, .architect, .pending⟩ : Attempt) = attempt := Option.some.inj found
    subst attempt
    exact guardAtOldEpoch (status := .in_progress) rfl
  · exact .ingress (state merge 7) (.ready 3) rfl
  · exact trackReady bad (cursorAt merge 8) (nativeAt merge 7 (by decide))
  · exact trackFleet bad (cursorAt merge 9) trivial (nativeAt merge 8 (by decide)) rfl (Or.inr rfl) trivial
  · exact .gap (rules := policy bad) (state merge 10) rfl (.disconnect _ rfl)
      (by intro _ absent; cases absent) trivial trivial trivial
  · exact trackFleet bad (cursorAt merge 11) trivial (nativeAt merge 9 (by decide)) rfl
      (Or.inl (by intro different; cases different)) trivial
  · exact trackFleet bad (cursorAt merge 12) trivial (nativeAt merge 10 (by decide)) rfl
      (Or.inl (by intro different; cases different)) trivial
  · omega

theorem replayPrefix (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 13) :
    ComposedStep (policy bad) (state merge n) {} (owner n) (event n) none (state merge (n + 1)) {} := by
  refine ⟨replayStep merge bad n within, rfl, ?_⟩
  by_cases buffered : n = 8
  · subst n
    exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩)
  · have clear : (state merge n).native.pendingInput = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega | contradiction
    exact Or.inr (Or.inl (by simp [Rules.allowsNormal, clear]))

#print axioms replayPrefix

/-- The full read in the original and the lossy acknowledgement in the
mutant take the same native stop receipt from the same buffered sample. -/
noncomputable def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := state merge 13
  { s with native := s.native.ingest s.fleet.now (.stopFeed firstStopReceipt) }

noncomputable def applied (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := buffered merge
  { s with fleet := NativeTiming.applyStop s.fleet ((policy bad).stopFromView s firstStopReceipt)
           gap := (policy bad).stopGap s
           native := { s.native with pendingInput := none } }

theorem applyStopFork (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (state merge 13) .daemon (.ingress (.stopFeed firstStopReceipt)) (buffered merge) ∧
    RuleRunner.Step (policy bad) (buffered merge) .daemon (.applyStop firstStopReceipt) (applied merge bad) ∧
    (world (applied merge bad)).daemon.attempts 3 = some
      ⟨⟨0, 0⟩, .architect, if bad then .running else .ended⟩ := by
  refine ⟨.ingress _ _ rfl, .applyStop _ _ rfl, ?_⟩
  cases bad <;> rfl

#print axioms bootCursor
#print axioms applyStopFork

private def clockSample (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureGap s.fleet (.fleet .tick) f }

private theorem connectedTick (bad : Bool) (s : RuleRunner.State) (cursor : GapControls.Cursor)
    (tracking : s.gap = some cursor) (online : cursor.connected = true)
    (unattached : s.modeIssue = none) (clear : s.native.pendingInput = none) (limits : s.native.limits = some {}) :
    RuleRunner.Step (policy bad) s .daemon (.gap (.fleet .tick)) (clockSample s) := by
  let f := (clockSample s).fleet
  have move : GapControls.Step (policy bad).gap (cursor.withFleet s.fleet) .daemon (.fleet .tick)
      ((cursor.withFleet s.fleet).afterFleet .daemon f) := .native _ (.tick _) (Or.inr online) (Or.inl trivial)
  have drain : (policy bad).permitsDrainGap s (.fleet .tick) f := by
    simp only [Rules.permitsDrainGap, Rules.permitsDrainFleet, limits]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  have permit : (policy bad).permitsNativeGap s (.fleet .tick) f := by
    simp [Rules.permitsNativeGap, Rules.permitsNativeFleet, Rules.allowsNormal, limits, clear]
  have same : ((cursor.withFleet s.fleet).afterFleet .daemon f).cursor = cursor := by cases cursor <;> rfl
  have edge := RuleRunner.Step.gap (rules := policy bad) s tracking move
    (by intro _ attached; rw [unattached] at attached; cases attached) (Or.inr (by simp [ParentCapacityControls.removedRule]))
    permit drain
  have projected : ((cursor.withFleet s.fleet).afterFleet .daemon f).fleet = f := rfl
  simpa only [projected, same, ← tracking, clockSample, f] using edge

noncomputable def stopTick (merge : OpaqueMerge.State) (bad : Bool) : Nat → RuleRunner.State
  | 0 => applied merge bad
  | n + 1 => clockSample (stopTick merge bad n)

private theorem keptTickFields (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (stopTick merge bad n).gap = (applied merge bad).gap ∧
      (stopTick merge bad n).modeIssue = none ∧
      (stopTick merge bad n).native.pendingInput = none ∧
      (stopTick merge bad n).native.limits = some {} := by
  induction n with
  | zero => cases bad <;> exact ⟨rfl, rfl, rfl, rfl⟩
  | succ n before =>
    obtain ⟨ready, mode, clear, limits⟩ := before
    refine ⟨ready, mode, ?_, ?_⟩
    · simpa [stopTick, clockSample, NativeState.captureGap, NativeState.captureFleet, NativeState.afterFleet, limits]
        using clear
    · simp [stopTick, clockSample, NativeState.captureGap, NativeState.captureFleet, NativeState.afterFleet, limits]

private theorem stopClockNow (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (timed (stopTick merge bad n)).now = n := by
  induction n with
  | zero => cases bad <;> rfl
  | succ n prior =>
    change (timed (stopTick merge bad n)).now + 1 = n + 1
    rw [prior]

theorem stopClockStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    RuleRunner.Step (policy bad) (stopTick merge bad n) .daemon (.gap (.fleet .tick))
      (stopTick merge bad (n + 1)) ∧ (timed (stopTick merge bad n)).now = n := by
  let s := stopTick merge bad n
  let cursor := ((applied merge bad).gap).getD (cursorAt merge 13)
  obtain ⟨tracking, unattached, clear, limits⟩ := keptTickFields merge bad n
  have stored : (applied merge bad).gap = some cursor := by cases bad <;> rfl
  have online : cursor.connected = true := by cases bad <;> rfl
  exact ⟨connectedTick bad s cursor (tracking.trans stored) online unattached clear limits, stopClockNow merge bad n⟩

theorem stopClockKeepsAttempt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (world (stopTick merge bad n)).daemon.attempts 3 = some
      ⟨⟨0, 0⟩, .architect, if bad then .running else .ended⟩ := by
  induction n with
  | zero => exact (applyStopFork merge bad).2.2
  | succ n prior => exact prior

#print axioms stopClockStep
#print axioms stopClockKeepsAttempt

noncomputable def reconciledLate (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := stopTick merge true 2
  { s with fleet := NativeTiming.retireOlder s.fleet 3 ⟨⟨0, 0⟩, .architect, .running⟩ }

/-- The bad arm can serve retirement, but only after it has already missed
the configured one-tick bound. Its continuation need not starve the handler. -/
theorem lateRetirementAfterClock (merge : OpaqueMerge.State) :
    1 < (timed (stopTick merge true 2)).now ∧
    RuleRunner.Step (policy true) (stopTick merge true 2) .daemon (.retireOlder 3) (reconciledLate merge) ∧
    (world (reconciledLate merge)).daemon.attempts 3 = some ⟨⟨0, 0⟩, .architect, .ended⟩ := by
  obtain ⟨x, found, key⟩ := (configuredResumeKeepsOldAttempt merge).2.2
  have elapsed := stopClockNow merge true 2
  have epoch : x.row.basis.epoch = 1 := congrArg EscalationKey.epoch key
  refine ⟨by omega, .retireOlder _ 3 ⟨⟨0, 0⟩, .architect, .running⟩ x
    (stopClockKeepsAttempt merge true 2) found (by change 0 < x.row.basis.epoch; omega)
    (by intro ended; cases ended), rfl⟩

#print axioms lateRetirementAfterClock

end Engine.V7.Contracts.Proofs.R12a.TrackedStop
