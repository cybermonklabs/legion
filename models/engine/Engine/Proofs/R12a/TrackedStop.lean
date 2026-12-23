import Engine.Proofs.R12a.GrantReady
import Engine.Proofs.R12a.StopArrival
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.R12a.CloseFork
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.FiniteInputs

namespace Engine.V7.Contracts.Proofs.R12a.TrackedStop

open Engine.V6 TimedFleet RuleRunner

def policy (bad : Bool) : Rules :=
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
  | none => cases bad <;> simp [Rules.permitsNativeFleet, policy, cfg]
  | some limits =>
    simp only [Rules.permitsNativeFleet, cfg] at permit ⊢
    refine ⟨permit.1, ?_⟩
    cases e <;> try exact permit.2
    case start => exact ⟨permit.2.1, Or.inl (permit.2.2.1.resolve_right (by decide)), permit.2.2.2⟩
    case worker => exact ⟨permit.2.1, Or.inl (permit.2.2.1.resolve_right (by decide)), permit.2.2.2⟩
    case send =>
      exact ⟨permit.2.1, fun a found =>
        ⟨(permit.2.2 a found).1, Or.inl ((permit.2.2 a found).2.resolve_right (by decide))⟩⟩
    case base action =>
      cases action <;> try exact permit.2
      case admission action => cases action <;> exact permit.2
      case work action => cases action <;> exact permit.2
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
      (keeps : s.keepsModeAt (.fleet e) after) (parent : Original.parent.keeps e)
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
      have native := nativePermit bad guard
      simp only [tracked, Rules.permitsNativeGap, Rules.permitsNativeFleet, found] at native ⊢
      exact ⟨native.1, by cases e <;> exact native.2⟩
    have drained : (policy bad).permitsDrainGap (tracked s cursor) (.fleet e) after := by
      have sameMode : (policy bad).mode = .original := rfl
      simpa only [tracked, Rules.permitsDrainGap, Rules.permitsDrainFleet, found, sameMode] using drain
    have capture : s.native.captureGap s.fleet (.fleet e) after =
        s.native.captureFleet s.fleet e after := by simp [NativeState.captureGap, found]
    have projected : ((cursor.withFleet s.fleet).afterFleet p after).fleet = after := rfl
    simpa only [tracked, projected, capture] using RuleRunner.Step.gap (rules := policy bad) (tracked s cursor)
      rfl move (by cases e <;> exact keeps) parent native drained
  cases step
  case fleet => exact lift (Audit.originalStep (by assumption)) (by assumption) (by assumption) (by assumption) (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact lift (by assumption) (State.keepsModeAtOfKeepsMode (by assumption)) (by assumption)
        (by assumption) (by assumption)
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact ordinaryEdge.elim
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact lift native (State.keepsModeAtOfKeepsMode (by assumption)) (Or.inl rfl)
        (by assumption) (by assumption)
    · cases observed <;> exact ordinaryEdge.elim
  case dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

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

private theorem idleNative (native : RuleRunner.NativeState) (f : TimedFleet.State) :
    native.afterFleet f f = native := by
  have spent : NativeTiming.meters f native.spent f.now = native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  cases native
  cases f.fleet.release <;> simp_all [RuleRunner.NativeState.afterFleet]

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
  · let s := state merge 10
    let c := cursorAt merge 10
    have capture : s.native.captureGap s.fleet .disconnect s.fleet = s.native := by
      have cfg : s.native.limits = some {} := rfl
      simp [NativeState.captureGap, cfg, idleNative]
    have move : GapControls.Step (policy bad).gap (c.withFleet s.fleet) .daemon .disconnect
        ({ c with connected := false }.withFleet s.fleet) := .disconnect _ rfl
    have step := RuleRunner.Step.gap (rules := policy bad) s rfl move
      (by intro _ absent; cases absent) trivial trivial trivial
    change RuleRunner.Step (policy bad) s .daemon (.gap .disconnect)
      { state merge 11 with native := s.native.captureGap s.fleet .disconnect s.fleet } at step
    rw [capture] at step
    exact step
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

noncomputable def appliedPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (policy bad) 15 where
  state n := if n ≤ 13 then state merge n else if n = 14 then buffered merge else applied merge bad
  sender _ := {}
  owner n := if n < 13 then owner n else .daemon
  event n := if n < 13 then event n else
    if n = 13 then .ingress (.stopFeed firstStopReceipt) else .applyStop firstStopReceipt
  senderEvent _ := none
  valid n within := by
    by_cases earlier : n < 13
    · have start : n ≤ 13 := by omega
      have finish : n + 1 ≤ 13 := by omega
      simpa only [start, finish, earlier, ite_true] using replayPrefix merge bad n earlier
    · have fork : n = 13 ∨ n = 14 := by omega
      rcases fork with sample | sample <;> subst n
      · exact ⟨(applyStopFork merge bad).1, rfl, Or.inr (Or.inl trivial)⟩
      · exact ⟨(applyStopFork merge bad).2.1, rfl, Or.inr (Or.inr ⟨.stopFeed firstStopReceipt, rfl, rfl⟩)⟩

def scriptEntries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 7 => some (.ready 3)
  | 9 => some (.agent (.base (.terminal (.submit 2))))
  | 10 => some .disconnect
  | 12 => some (.dispatch (.base (.engine (.engine (.resumed 0)))))
  | 13 => some (.stopFeed firstStopReceipt)
  | _ => none

#print axioms appliedPrefix

private def clockSample (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureGap s.fleet (.fleet .tick) f }

private theorem connectedTick (bad : Bool) (s : RuleRunner.State) (cursor : GapControls.Cursor)
    (tracking : s.gap = some cursor) (online : cursor.connected = true)
    (unattached : s.modeIssue = none) (clear : s.native.pendingInput = none) (limits : s.native.limits = some {}) :
    RuleRunner.Step (policy bad) s .daemon (.gap (.fleet .tick)) (clockSample s) := by
  let f := (clockSample s).fleet
  have move : GapControls.Step (policy bad).gap (cursor.withFleet s.fleet) .daemon (.fleet .tick)
      (cursor.withFleet f) := by
    cases cursor
    exact .native _ (.tick _) (Or.inr online) (Or.inl trivial)
  have drain : (policy bad).permitsDrainGap s (.fleet .tick) f := by
    simp only [Rules.permitsDrainGap, Rules.permitsDrainFleet, limits]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  have permit : (policy bad).permitsNativeGap s (.fleet .tick) f := by
    simp [Rules.permitsNativeGap, Rules.permitsNativeFleet, Rules.allowsNormal, limits, clear]
  have edge := RuleRunner.Step.gap (rules := policy bad) s tracking move
    (by intro _ attached; rw [unattached] at attached; cases attached) (Or.inl (by cases bad <;> rfl))
    permit drain
  have stored : (cursor.withFleet f).cursor = cursor := by cases cursor <;> rfl
  change RuleRunner.Step (policy bad) s .daemon (.gap (.fleet .tick))
    { s with
      fleet := f
      gap := some (cursor.withFleet f).cursor
      native := s.native.captureGap s.fleet (.fleet .tick) f } at edge
  rw [stored, ← tracking] at edge
  exact edge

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
    (stopClockKeepsAttempt merge true 2) found (Or.inl (by change 0 < x.row.basis.epoch; omega))
    (by intro ended; cases ended), rfl⟩

#print axioms lateRetirementAfterClock

noncomputable def beforeSlotRelease (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then reconciledLate merge else stopTick merge false 3

private def released (s : RuleRunner.State) : Fleet.State :=
  let f := fleet s
  let a := f.admission
  f.applyAdmission { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 0) } }
    occupied := a.occupied.filter (fun r => r.key.issue != 0) }

def releaseEvent : TimedFleet.Event := .base (.admission (.release 3))

noncomputable def afterSlotRelease (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := beforeSlotRelease merge bad
  let next := s.fleet.afterBase (.admission (.release 3)) (released s)
  { s with fleet := next, native := s.native.captureGap s.fleet (.fleet releaseEvent) next }

theorem releaseObsoleteSlot (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (beforeSlotRelease merge bad) .daemon (.gap (.fleet releaseEvent))
      (afterSlotRelease merge bad) ∧ (fleet (afterSlotRelease merge bad)).occupied = [] := by
  let s := beforeSlotRelease merge bad
  let t := afterSlotRelease merge bad
  let res : Admission.Reservation := ⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩
  let cursor := s.gap.getD (cursorAt merge 13)
  obtain ⟨row, found, epoch⟩ := (configuredResumeKeepsOldAttempt merge).2.2
  have current : (world s).dispatch.issues 0 = some row := by cases bad <;> exact found
  have obsolete : row.key 0 ≠ res.key := by rw [epoch]; decide
  have held : res ∈ (fleet s).admission.occupied := by cases bad <;> exact List.mem_cons_self ..
  have releasedSlot : Fleet.Step (fleet s) .daemon (.admission (.release 3)) (released s) :=
    .admission _ _ _ _ (.release _ res held (Or.inr ⟨row, current, Or.inl obsolete⟩)) trivial trivial
  have base : TimedFleet.Step s.fleet .daemon releaseEvent t.fleet :=
    .base _ _ _ _ releasedSlot trivial trivial
  have trackedNow : s.gap = some cursor := by cases bad <;> rfl
  have online : cursor.connected = true := by cases bad <;> rfl
  have cfg : s.native.limits = some {} := by cases bad <;> rfl
  have permit : (policy bad).permitsNativeGap s (.fleet releaseEvent) t.fleet := by
    cases bad <;> exact ⟨trivial, trivial⟩
  have drain : (policy bad).permitsDrainGap s (.fleet releaseEvent) t.fleet := by
    simp only [Rules.permitsDrainGap, Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ noneQueued
      cases kind <;> cases noneQueued
    · rintro _ ⟨kind, _⟩ noneTaken
      cases kind <;> cases noneTaken
  have move := GapControls.Step.native (v := (policy bad).gap) (cursor.withFleet s.fleet) base
    (Or.inr online) (Or.inl trivial)
  have step := RuleRunner.Step.gap (rules := policy bad) s trackedNow move
    (by intro _ attached; cases bad <;> cases attached) (Or.inl (by cases bad <;> rfl)) permit drain
  have same : ((cursor.withFleet s.fleet).afterFleet .daemon t.fleet).cursor = cursor := by cases cursor <;> rfl
  change RuleRunner.Step (policy bad) s .daemon (.gap (.fleet releaseEvent))
    { s with
      fleet := t.fleet
      gap := some ((cursor.withFleet s.fleet).afterFleet .daemon t.fleet).cursor
      native := s.native.captureGap s.fleet (.fleet releaseEvent) t.fleet } at step
  rw [same, ← trackedNow] at step
  exact ⟨step, by cases bad <;> rfl⟩

#print axioms releaseObsoleteSlot

private noncomputable def serviceState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 15 then (appliedPrefix merge bad).state n else
  match n with
  | 16 => stopTick merge bad 1
  | 17 => stopTick merge bad 2
  | 18 => beforeSlotRelease merge bad
  | _ => afterSlotRelease merge bad

private noncomputable def serviceEvent (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 15 then (appliedPrefix merge bad).event n else
  if n = 18 then .gap (.fleet releaseEvent) else
  if n = 17 ∧ bad = true then .retireOlder 3 else .gap (.fleet .tick)

private noncomputable def serviceOwner (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : Part :=
  if n < 15 then (appliedPrefix merge bad).owner n else .daemon

private theorem servicePrefixStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 19) :
    ComposedStep (policy bad) (serviceState merge bad n) {} (serviceOwner merge bad n)
      (serviceEvent merge bad n) none (serviceState merge bad (n + 1)) {} := by
  by_cases earlier : n < 15
  · have source : n ≤ 15 := by omega
    have target : n + 1 ≤ 15 := by omega
    have step : ComposedStep (policy bad) ((appliedPrefix merge bad).state n) {} ((appliedPrefix merge bad).owner n)
        ((appliedPrefix merge bad).event n) none ((appliedPrefix merge bad).state (n + 1)) {} :=
      (appliedPrefix merge bad).valid n earlier
    simpa only [serviceState, serviceOwner, serviceEvent, earlier, source, target, ite_true] using step
  · have normal {s : RuleRunner.State} {e : RuleRunner.Event} (clear : s.native.pendingInput = none) :
        NativeUrgency.permits (policy bad) s e := by
      cases bad <;> exact Or.inr (Or.inl (by simp [Rules.allowsNormal, clear]))
    have sample : n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 := by omega
    rcases sample with i | i | i | i <;> subst n
    · exact ⟨(stopClockStep merge bad 0).1, rfl, normal (keptTickFields merge bad 0).2.2.1⟩
    · exact ⟨(stopClockStep merge bad 1).1, rfl, normal (keptTickFields merge bad 1).2.2.1⟩
    · cases bad
      · exact ⟨(stopClockStep merge false 2).1, rfl, normal (keptTickFields merge false 2).2.2.1⟩
      · exact ⟨(lateRetirementAfterClock merge).2.1, rfl, normal (keptTickFields merge true 2).2.2.1⟩
    · exact ⟨(releaseObsoleteSlot merge bad).1, rfl, normal (by cases bad <;> rfl)⟩

noncomputable def stopServicePrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (policy bad) 19 where
  state := serviceState merge bad
  sender _ := {}
  owner := serviceOwner merge bad
  event := serviceEvent merge bad
  senderEvent _ := none
  valid := servicePrefixStep merge bad

#print axioms stopServicePrefix

def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)

private noncomputable def settledReplayState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n < 19 then serviceState merge bad n else afterSlotRelease merge bad

private noncomputable def settledReplayOwner (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : Part :=
  if n < 19 then serviceOwner merge bad n else grantAndStopOwner (n - 19)

private noncomputable def settledReplayEvent (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 19 then serviceEvent merge bad n else grantAndStopEvent (n - 19)

private def settledReplayTag (n : Nat) : Option SenderAction :=
  if n < 19 then none else grantAndStopTag (n - 19)

private theorem settledReplayStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 25) :
    ComposedStep (policy bad) (settledReplayState merge bad n) (grantAndStop grantReply (n - 19))
      (settledReplayOwner merge bad n) (settledReplayEvent merge bad n) (settledReplayTag n)
      (settledReplayState merge bad (n + 1)) (grantAndStop grantReply (n + 1 - 19)) := by
  by_cases early : n < 19
  · have after : settledReplayState merge bad (n + 1) = serviceState merge bad (n + 1) := by
      by_cases last : n + 1 < 19
      · exact ite_eq_left last
      · have same : n + 1 = 19 := by omega
        rw [same]
        rfl
    rw [after]
    simp only [settledReplayState, settledReplayOwner, settledReplayEvent, settledReplayTag, early, ite_true,
      show n - 19 = 0 by omega, show n + 1 - 19 = 0 by omega, grantAndStop]
    exact servicePrefixStep merge bad n early
  · let s := afterSlotRelease merge bad
    have grant : DurableReply s (.grant 3) = some grantReply := by cases bad <;> rfl
    have stop : DurableReply s (.terminal 2) = some (.terminal .committed) := by cases bad <;> rfl
    have grantPresent : s.fleet.fleet.grants 3 = some ⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩ := by cases bad <;> rfl
    have stopPresent : s.fleet.fleet.finalRequests 2 = some (.stop ⟨0, 0⟩ (.person 0) 0 3) := by cases bad <;> rfl
    have moves := grantAndStopEdges (policy bad) s grantReply (by cases bad <;> rfl)
      (by intro absent; cases grantPresent.symm.trans absent)
      (by intro absent; cases stopPresent.symm.trans absent) grant stop (n - 19) (by omega)
    simpa only [settledReplayState, settledReplayOwner, settledReplayEvent, settledReplayTag, early, ite_false,
      show ¬ n + 1 < 19 by omega, show n + 1 - 19 = (n - 19) + 1 by omega] using moves

noncomputable def settledReplayPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (policy bad) 25 where
  state := settledReplayState merge bad
  sender n := grantAndStop grantReply (n - 19)
  owner := settledReplayOwner merge bad
  event := settledReplayEvent merge bad
  senderEvent := settledReplayTag
  valid := settledReplayStep merge bad

def settledReplayScript : Nat → Option Input
  | 20 => some (.senderAccepted (.grant 3))
  | 23 => some (.senderAccepted (.terminal 2))
  | n => scriptEntries n

def replayClockStart (bad : Bool) : Nat := if bad then 2 else 3

theorem replayReleasedAttempts (merge : OpaqueMerge.State) (bad : Bool) (id : SessionId) :
    (world (afterSlotRelease merge bad)).daemon.attempts id =
      if id = 3 then some ⟨⟨0, 0⟩, .architect, .ended⟩ else none := by
  let incoming := (world (state merge 13)).daemon.attempts
  have initial : incoming id =
      if id = 3 then some ⟨⟨0, 0⟩, .architect, .running⟩ else
        if id = 3 then some ⟨⟨0, 0⟩, .architect, .pending⟩ else none := rfl
  cases bad
  · change (incoming id).map (fun a => if NativeTiming.retires firstStopReceipt a then { a with phase := .ended } else a) = _
    rw [initial]
    by_cases same : id = 3 <;> simp [same, NativeTiming.retires, firstStopReceipt] <;> rfl
  · change (if id = 3 then some (⟨⟨0, 0⟩, .architect, .ended⟩ : Attempt)
      else (incoming id).map (fun a =>
        if NativeTiming.retires ((policy true).stopFromView (buffered merge) firstStopReceipt) a then
          { a with phase := .ended } else a)) = _
    rw [initial]
    by_cases same : id = 3 <;> simp [same]

private theorem postStopClock (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    RuleRunner.Step (policy bad) (StopContinuation.clockSample (afterSlotRelease merge bad) n)
      .daemon (.gap (.fleet .tick)) (StopContinuation.clockSample (afterSlotRelease merge bad) (n + 1)) := by
  let s := StopContinuation.clockSample (afterSlotRelease merge bad) n
  let cursor := s.gap.getD (cursorAt merge 13)
  let next := (clockSample s).fleet
  have cfg : s.native.limits = some {} := by cases bad <;> rfl
  have edge := connectedTick bad s cursor (by cases bad <;> rfl) (by cases bad <;> rfl)
    (by cases bad <;> rfl) (by cases bad <;> rfl) cfg
  have meters : NativeTiming.meters s.fleet s.native.spent next.now = s.native.spent := by
    funext i
    unfold NativeTiming.meters
    have attempts : s.fleet.fleet.engine.world.daemon.attempts i =
        if i = 3 then some ⟨⟨0, 0⟩, .architect, .ended⟩ else none := replayReleasedAttempts merge bad i
    rw [attempts]
    by_cases same : i = 3 <;> simp [same]
  have native : s.native.captureGap s.fleet (.fleet .tick) next = s.native := by
    have same := ReadyClose.nativeTick s.native s.fleet next (by rw [cfg]; rfl) (by cases bad <;> rfl) meters
    simpa only [NativeState.captureGap, cfg] using same
  change RuleRunner.Step (policy bad) s .daemon (.gap (.fleet .tick))
    { s with fleet := next, native := s.native.captureGap s.fleet (.fleet .tick) next } at edge
  rw [native] at edge
  exact edge

noncomputable def replayTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (policy bad) where
  state n := StopContinuation.clockSample (afterSlotRelease merge bad) (replayClockStart bad + n)
  sender _ := grantAndStop grantReply 6
  owner _ := .daemon
  event _ := .gap (.fleet .tick)
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    refine ⟨postStopClock merge bad _, rfl, ?_⟩
    cases bad <;> exact Or.inr (Or.inl trivial)

noncomputable def stoppedReplayRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (policy bad) :=
  (settledReplayPrefix merge bad).join (replayTail merge bad) rfl (by cases bad <;> rfl) rfl

#print axioms settledReplayPrefix
#print axioms replayReleasedAttempts
#print axioms stoppedReplayRun

def replayProbe : EpochProbe :=
  ⟨firstStopReceipt, 3, ⟨⟨0, 0⟩, .architect, .running⟩, ⟨0, 1⟩, 4⟩

def replayInput : InputTrace := FiniteInputs.input settledReplayScript {}

private theorem replayNewStop (merge : OpaqueMerge.State) (bad : Bool) :
    NewStop (stoppedReplayRun merge bad) 11 firstStopReceipt := by
  cases bad <;> refine ⟨rfl, _, _, rfl, rfl, rfl, ?_, rfl, rfl⟩ <;> intro old <;> cases old

theorem replayBoundedFeed (merge : OpaqueMerge.State) (bad : Bool) :
    StopFeedWithinBound (stoppedReplayRun merge bad) (project (stoppedReplayRun merge bad) replayInput)
      11 firstStopReceipt 13 := by
  refine ⟨replayNewStop merge bad, by decide, ?_, ?_, (by change 1 ≤ 1; decide), ?_⟩
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> change 0 ≤ 0 + 1 <;> decide

theorem replayAfterStopResume (merge : OpaqueMerge.State) (bad : Bool) :
    AfterStopResume (stoppedReplayRun merge bad) 14 replayProbe := by
  obtain ⟨x, found, key⟩ := (configuredResumeKeepsOldAttempt merge).2.2
  refine ⟨rfl, rfl, rfl, by decide, ?_, rfl, ⟨x, ?_, key⟩, 11, 12, by decide, by decide,
    replayNewStop merge bad, ?_, ?_⟩
  all_goals cases bad <;> first | rfl | exact found

theorem originalReplayRetiresWithinBound (merge : OpaqueMerge.State) :
    ∃ n ≥ 14, ∃ stop < 14, NewStop (stoppedReplayRun merge false) stop replayProbe.stop ∧
      (timed ((stoppedReplayRun merge false).state (n + 1))).now ≤
        (timed ((stoppedReplayRun merge false).state (stop + 1))).now +
          (project (stoppedReplayRun merge false) replayInput).stopLimit replayProbe.current.issue ∧
      (world ((stoppedReplayRun merge false).state (n + 1))).daemon.attempts replayProbe.older =
        some { replayProbe.oldAttempt with phase := .ended } :=
  ⟨14, by decide, 11, by decide, replayNewStop merge false, (by change 0 ≤ 0 + 1; decide), rfl⟩

private theorem replayMonotone (merge : OpaqueMerge.State) (bad : Bool) {i j : Nat} (after : i ≤ j) :
    (timed ((stoppedReplayRun merge bad).state i)).now ≤ (timed ((stoppedReplayRun merge bad).state j)).now := by
  induction j with
  | zero => cases Nat.eq_zero_of_le_zero after; exact Nat.le_refl _
  | succ n prior =>
    by_cases same : i = n + 1
    · subst i; exact Nat.le_refl _
    · exact Nat.le_trans (prior (by omega))
        (FairContinuation.composedClockMonotone ((stoppedReplayRun merge bad).valid n))

theorem staleReplayMissesBound (merge : OpaqueMerge.State) :
    ∃ stop < 14, NewStop (stoppedReplayRun merge true) stop replayProbe.stop ∧
      ∀ m > stop, (timed ((stoppedReplayRun merge true).state (m + 1))).now ≤
          (timed ((stoppedReplayRun merge true).state (stop + 1))).now +
            (project (stoppedReplayRun merge true) replayInput).stopLimit replayProbe.current.issue →
        (world ((stoppedReplayRun merge true).state (m + 1))).daemon.attempts replayProbe.older ≠
          some { replayProbe.oldAttempt with phase := .ended } := by
  refine ⟨11, by decide, replayNewStop merge true, ?_⟩
  intro n later within
  change (timed ((stoppedReplayRun merge true).state (n + 1))).now ≤ 1 at within
  have clock (enough : 16 ≤ n) : 2 ≤ (timed ((stoppedReplayRun merge true).state (n + 1))).now :=
    replayMonotone merge true (i := 17) (by omega)
  have index : n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 := by
    by_cases enough : 16 ≤ n
    · have elapsed := clock enough
      omega
    · omega
  rcases index with sample | sample | sample | sample <;> subst n <;> intro ended <;> cases ended

#print axioms replayBoundedFeed
#print axioms replayAfterStopResume
#print axioms originalReplayRetiresWithinBound
#print axioms staleReplayMissesBound

private def ReplayPoint (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : Prop :=
  FiniteInputs.WirePoint settledReplayScript n (settledReplayOwner merge bad n)
    (settledReplayEvent merge bad n) (settledReplayTag n)

private theorem replayBaseLabel (n : Nat) : stopResumeEvent n =
    if n < 6 then RuleRunner.grantLaunchEvent n else
      match n with
      | 6 => .ingress (.ready 3)
      | 7 => .acceptReady 3
      | 8 => .fleet (.base (.terminal (.submit 2)))
      | 9 => .fleet (.base (.terminal (.answer 2)))
      | _ => .fleet (.base (.engine (.engine (.resumed 0)))) := rfl

local macro "check_replay_wire" : tactic =>
  `(tactic|
    (simp [ReplayPoint, settledReplayOwner, settledReplayEvent, settledReplayTag, serviceOwner, serviceEvent,
      appliedPrefix, owner, event, baseSample, stopResumeOwner, replayBaseLabel, architectTapeOwner,
      architectTapeEvent, RuleRunner.grantLaunchOwner, FiniteInputs.launchEventEq, grantAndStopTag,
      grantAndStopOwner, grantAndStopEvent, releaseEvent, settledReplayScript, scriptEntries];
     constructor <;>
      simp [settledReplayScript, scriptEntries, nativeInputAt, Input.isNativeIntake, timedEvent,
        RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent, FiniteInputs.launchVerdictLabel, DispatchCommand]))

set_option linter.unusedSimpArgs false in
private theorem replayWireLaunch (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 9) :
    ReplayPoint merge bad n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals check_replay_wire
  all_goals first | exact ⟨7, by decide, rfl⟩ | (rintro entry typed rfl; exact typed)

set_option linter.unusedSimpArgs false in
private theorem replayWireStop (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 8) :
    ReplayPoint merge bad (n + 9) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals check_replay_wire
  all_goals rintro entry typed rfl; exact typed

set_option linter.unusedSimpArgs false in
private theorem replayWireSettle (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 8) :
    ReplayPoint merge bad (n + 17) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals cases bad <;> check_replay_wire
  all_goals rintro entry typed rfl; exact typed

private theorem replayWirePrefix (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (bound : n < 25) :
    ReplayPoint merge bad n := by
  if early : n < 9 then exact replayWireLaunch merge bad n early
  else if middle : n < 17 then
    have sample : n - 9 + 9 = n := by omega
    rw [← sample]
    exact replayWireStop merge bad (n - 9) (by omega)
  else
    have sample : n - 17 + 17 = n := by omega
    rw [← sample]
    exact replayWireSettle merge bad (n - 17) (by omega)

private theorem replayFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (stoppedReplayRun merge bad) replayInput := by
  apply FiniteInputs.wireFits _ _ _ (by cases bad <;> rfl)
  intro n
  by_cases early : n < 25
  · obtain ⟨own, label, tag⟩ :=
      ((settledReplayPrefix merge bad).joinBefore (replayTail merge bad) rfl (by cases bad <;> rfl) rfl).2 n early
    change (stoppedReplayRun merge bad).owner n = _ at own
    change (stoppedReplayRun merge bad).event n = _ at label
    change (stoppedReplayRun merge bad).senderEvent n = _ at tag
    rw [own, label, tag]
    exact replayWirePrefix merge bad n early
  · have sample : n = 25 + (n - 25) := by omega
    have empty : settledReplayScript n = none := by
      have index : n = (n - 25) + 25 := by omega
      rw [index]
      rfl
    have tail (k : Nat) : (stoppedReplayRun merge bad).owner (25 + k) = .daemon ∧
        (stoppedReplayRun merge bad).event (25 + k) = .gap (.fleet .tick) ∧
        (stoppedReplayRun merge bad).senderEvent (25 + k) = none := by
      simp [stoppedReplayRun, replayTail]
    obtain ⟨own, label, tag⟩ := tail (n - 25)
    rw [← sample] at own label tag
    rw [own, label, tag]
    constructor <;> simp [empty, nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet]

private theorem replayReadyIndex {n id : Nat} (listed : settledReplayScript n = some (.ready id)) : n = 7 ∧ id = 3 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;> exact ⟨rfl, rfl⟩

private theorem replayStopIndex {n : Nat} {stop : StopReceipt} (listed : settledReplayScript n = some (.stopFeed stop)) :
    n = 13 ∧ stop = firstStopReceipt := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;> exact ⟨rfl, rfl⟩

private theorem replayReplyIndex {n : Nat} {req : RequestRef} (listed : settledReplayScript n = some (.senderAccepted req)) :
    (n = 20 ∧ req = .grant 3) ∨ (n = 23 ∧ req = .terminal 2) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;>
    first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr ⟨rfl, rfl⟩

theorem replayCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (stoppedReplayRun merge bad) replayInput := by
  have fit := replayFits merge bad
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id arrived
    have listed := (fit.2.1 n id).mpr arrived
    change (FiniteInputs.input settledReplayScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    obtain ⟨rfl, rfl⟩ := replayReadyIndex listed
    exact ⟨6, by decide, ⟨0, 0⟩, by cases bad <;> exact ⟨rfl, rfl, rfl⟩⟩
  · intro n stop arrived
    have listed := (fit.2.2.1 n stop).mpr arrived
    change (FiniteInputs.input settledReplayScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    obtain ⟨rfl, rfl⟩ := replayStopIndex listed
    exact ⟨11, by decide, replayNewStop merge bad⟩
  · intro n req listed
    change (FiniteInputs.input settledReplayScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    rcases replayReplyIndex listed with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨4, by decide, ?_⟩
      have reply : DurableReply ((stoppedReplayRun merge bad).state 4) (.grant 3) = some grantReply := by cases bad <;> rfl
      intro absent
      cases reply.symm.trans absent
    · refine ⟨12, by decide, ?_⟩
      have reply : DurableReply ((stoppedReplayRun merge bad).state 12) (.terminal 2) =
          some (.terminal .committed) := by cases bad <;> rfl
      intro absent
      cases reply.symm.trans absent

#print axioms replayCausal

theorem replayBoots (merge : OpaqueMerge.State) (bad : Bool) : Boots (stoppedReplayRun merge bad) := by
  cases bad <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  all_goals
    first
    | (intro c stored; exact Option.some.inj (stored.symm.trans (bootCursor merge)))
    | (intro _ impossible; cases impossible)

private theorem replayStateBeforeFeed (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 14) :
    settledReplayState merge false n = settledReplayState merge true n := by
  have before : n < 19 := by omega
  have applied : n ≤ 15 := by omega
  simp only [settledReplayState, before, serviceState, applied, appliedPrefix, ite_true]
  by_cases initial : n ≤ 13
  · simp only [initial, ite_true]
  · have sample : n = 14 := by omega
    subst n
    rfl

private theorem replayLabelBeforeFeed (merge : OpaqueMerge.State) (n : Nat) (early : n < 14) :
    settledReplayEvent merge false n = settledReplayEvent merge true n := by
  simp only [settledReplayEvent, show n < 19 by omega, serviceEvent, show n < 15 by omega,
    appliedPrefix, ite_true]

theorem replayPrefixMatches (merge : OpaqueMerge.State) :
    (∀ n ≤ 14, (stoppedReplayRun merge false).state n = (stoppedReplayRun merge true).state n ∧
      (stoppedReplayRun merge false).sender n = (stoppedReplayRun merge true).sender n) ∧
    (∀ n < 14, (stoppedReplayRun merge false).owner n = (stoppedReplayRun merge true).owner n ∧
      (stoppedReplayRun merge false).event n = (stoppedReplayRun merge true).event n ∧
      (stoppedReplayRun merge false).senderEvent n = (stoppedReplayRun merge true).senderEvent n) := by
  have good := (settledReplayPrefix merge false).joinBefore (replayTail merge false) rfl rfl rfl
  have bad := (settledReplayPrefix merge true).joinBefore (replayTail merge true) rfl rfl rfl
  constructor
  · intro n early
    obtain ⟨s₁, t₁⟩ := good.1 n (by omega)
    obtain ⟨s₂, t₂⟩ := bad.1 n (by omega)
    exact ⟨s₁.trans ((replayStateBeforeFeed merge n early).trans s₂.symm), t₁.trans t₂.symm⟩
  · intro n early
    obtain ⟨p₁, e₁, t₁⟩ := good.2 n (by omega)
    obtain ⟨p₂, e₂, t₂⟩ := bad.2 n (by omega)
    have ownerSame : settledReplayOwner merge false n = settledReplayOwner merge true n := by
      simp only [settledReplayOwner, show n < 19 by omega, serviceOwner, show n < 15 by omega, appliedPrefix, ite_true]
    exact ⟨p₁.trans (ownerSame.trans p₂.symm), e₁.trans ((replayLabelBeforeFeed merge n early).trans e₂.symm),
      t₁.trans t₂.symm⟩

theorem replaySnapshotOnlyFault : SingleFault (policy true) := by
  unfold SingleFault
  right; refine ⟨by decide, ?_⟩
  right; refine ⟨by decide, ?_⟩
  right; refine ⟨by decide, ?_⟩
  right; refine ⟨by decide, ?_⟩
  left
  refine ⟨by decide, ?_⟩
  intro p selected
  simp only [List.mem_cons, List.not_mem_nil, or_false] at selected
  rcases selected with same | same | same | same | same | same | same | same | same | same | same <;>
    subst p <;> exact fun h => h rfl

theorem replayBreaksRetirement (merge : OpaqueMerge.State) :
    ¬ Retirement (stoppedReplayRun merge true) (project (stoppedReplayRun merge true) replayInput) := by
  intro retired
  have bound := replayBoundedFeed merge true
  have old : (world ((stoppedReplayRun merge true).state 12)).daemon.attempts 3 = some replayProbe.oldAttempt := rfl
  have running : replayProbe.oldAttempt.phase ≠ .ended := by decide
  have related : replayProbe.oldAttempt.key.issue = firstStopReceipt.stopped.issue := rfl
  have epoch : replayProbe.oldAttempt.key.epoch < firstStopReceipt.newEpoch := by decide
  obtain ⟨m, later, within, ended⟩ := retired.2 11 firstStopReceipt 13 3 replayProbe.oldAttempt
    bound old related epoch running
  have age : (timed ((stoppedReplayRun merge true).state m)).now ≤ 1 := within
  have elapsed : ¬ 17 ≤ m := fun past => by
    have time : 2 ≤ (timed ((stoppedReplayRun merge true).state m)).now :=
      replayMonotone merge true (i := 17) past
    omega
  have atSample : m = 12 ∨ m = 13 ∨ m = 14 ∨ m = 15 ∨ m = 16 := by omega
  rcases atSample with sample | sample | sample | sample | sample <;> subst m <;> cases ended

#print axioms replayBoots
#print axioms replayPrefixMatches

theorem replayNoCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (x : Issue)
    (route : Admission.Route) : ¬ (fleet (afterSlotRelease merge bad)).admission.candidate i x route := by
  rintro ⟨⟨found, _, eligible⟩, _⟩
  have inert : (fleet (afterSlotRelease merge bad)).eligibility i =
      if i = 0 then some RuleRunner.grantLaunchVerdict.eligibility else none := by
    cases bad <;> rfl
  change (fleet (afterSlotRelease merge bad)).eligibility i = some ⟨x.row.basis, true⟩ at eligible
  rw [inert] at eligible
  split at eligible
  · rename_i issue
    subst i
    obtain ⟨row, resumed, epoch⟩ := (configuredResumeKeepsOldAttempt merge).2.2
    have exactly : (world (afterSlotRelease merge bad)).dispatch.issues 0 = some row := by
      cases bad <;> exact resumed
    have same : x = row := Option.some.inj (found.symm.trans exactly)
    subst x
    have epochZero : 0 = row.row.basis.epoch :=
      congrArg (fun a : Admission.Eligibility => a.basis.epoch) (Option.some.inj eligible)
    have epochOne : row.row.basis.epoch = 1 := congrArg EscalationKey.epoch epoch
    omega
  · cases eligible


theorem replayCursorSettled (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (c : GapControls.Cursor)
    (stored : ((replayTail merge bad).state n).gap = some c) :
    c.connected = true ∧ c.acknowledged = c.published := by
  have actual : ((replayTail merge bad).state n).gap =
      some (((afterSlotRelease merge bad).gap).getD (cursorAt merge 13)) := by cases bad <;> rfl
  rw [Option.some.inj (stored.symm.trans actual)]
  cases bad <;> exact ⟨rfl, rfl⟩

#print axioms replayCursorSettled

#print axioms replayNoCandidate
#print axioms replayBreaksRetirement

private theorem replayInitialRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 8) :
    (fleet (settledReplayState merge bad n)).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | (exfalso; omega)

private theorem replayAppliedRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 8) :
    (fleet (settledReplayState merge bad (n + 8))).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | (exfalso; omega)

private theorem replaySettlingRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 9) :
    (fleet (settledReplayState merge bad (n + 16))).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | (exfalso; omega)

theorem replayReleaseCarry (merge : OpaqueMerge.State) (bad : Bool) : (settledReplayPrefix merge bad).ReleaseCarry := by
  intro n within episode active _
  have inactive : (fleet (settledReplayState merge bad n)).release = .ready 0 := by
    if first : n < 8 then exact replayInitialRelease merge bad n first
    else if second : n < 16 then
      have same : n - 8 + 8 = n := by omega
      rw [← same]
      exact replayAppliedRelease merge bad (n - 8) (by omega)
    else
      have same : n - 16 + 16 = n := by omega
      rw [← same]
      exact replaySettlingRelease merge bad (n - 16) (by omega)
  change (fleet (settledReplayState merge bad n)).release = .active episode at active
  rw [inactive] at active
  cases active

theorem replayTrigger (merge : OpaqueMerge.State) (bad : Bool) :
    AfterStopResume (stoppedReplayRun merge bad) 14 replayProbe ∧
    (∃ stop < 14, ∃ arrival,
      StopFeedWithinBound (stoppedReplayRun merge bad) (project (stoppedReplayRun merge bad) replayInput)
        stop replayProbe.stop arrival) ∧
    ∃ c, ((stoppedReplayRun merge bad).state 14).gap = some c ∧ c.connected = false := by
  refine ⟨replayAfterStopResume merge bad, ⟨11, by decide, 13, replayBoundedFeed merge bad⟩, ?_⟩
  cases bad <;> exact ⟨cursorAt merge 13, rfl, rfl⟩

#print axioms replayReleaseCarry
#print axioms replayTrigger

end Engine.V7.Contracts.Proofs.R12a.TrackedStop
