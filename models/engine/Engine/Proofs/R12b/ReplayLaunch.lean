import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Proofs.R12b.ReplayTrace

open Engine.V6 Contracts TimedFleet
open RuleRunner (grantLaunchState grantLaunchEvent grantLaunchOwner grantLaunchStep grantLaunchVerdict)

def gapRules (v : GapControls.Variant) : Rules := { gap := v }

def track (s : RuleRunner.State) (cursor : GapControls.Cursor) : RuleRunner.State :=
  { s with gap := some cursor }

private theorem gapEpoch {s : TimedFleet.State} {key : EscalationKey}
    (admitted : Original.permitsEpoch s key) (v : GapControls.Variant) :
    (gapRules v).permitsEpoch s key := by
  rcases admitted with good | impossible
  · exact Or.inl good
  · cases impossible

private theorem trackedNative {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event}
    (native : Original.permitsNativeFleet s e t) (v : GapControls.Variant) (cursor : GapControls.Cursor) :
    (gapRules v).permitsNativeFleet (track s cursor) e t := by
  cases configured : s.native.limits with
  | none => simp only [RuleRunner.Rules.permitsNativeFleet, track, configured, gapRules] <;> trivial
  | some limits =>
    simp only [RuleRunner.Rules.permitsNativeFleet, track, configured] at native ⊢
    refine ⟨native.1, ?_⟩
    cases e <;> try exact native.2
    case start key id => exact ⟨native.2.1, gapEpoch native.2.2.1 v, native.2.2.2.1, native.2.2.2.2⟩
    case worker key id => exact ⟨native.2.1, gapEpoch native.2.2.1 v, native.2.2.2⟩
    case base action =>
      cases action <;> try exact native.2
      case admission a => cases a <;> exact native.2
      case work a => cases a <;> exact native.2
      case engine a =>
        cases a <;> try exact native.2
        case engine e => cases e <;> exact native.2
    case send id =>
      refine ⟨native.2.1, ?_⟩
      intro attempt found
      have valid := native.2.2 attempt found
      exact ⟨valid.1, gapEpoch valid.2 v⟩

private def needsObservation : TimedFleet.Event → Prop
  | .base (.admission (.eligibility _)) | .base (.admission .external) => True
  | _ => False

/-- The configured non-observation fleet edge can run against the gap
cursor, with the same native captures and the real Dispatch publication count. -/
theorem originalFleetCanTrack {s t : RuleRunner.State} {p : Part} {e : TimedFleet.Event}
    (move : RuleRunner.Step Original s p (.fleet e) t) (nativeOnly : ¬ needsObservation e)
    {limits : NativeTiming.Limits} (configured : s.native.limits = some limits)
    (v : GapControls.Variant) (cursor : GapControls.Cursor)
    (connected : p ≠ .daemon ∨ cursor.connected = true)
    (current : (cursor.withFleet s.fleet).actGuard e) :
    RuleRunner.Step (gapRules v) (track s cursor) p (.gap (.fleet e))
      (track t ((cursor.withFleet s.fleet).afterFleet p t.fleet).cursor) := by
  have lift {f : TimedFleet.State} (real : TimedFleet.Step s.fleet p e f)
      (mode : s.keepsModeAt (.gap (.fleet e)) f) (parent : Original.parent.keeps e)
      (native : Original.permitsNativeFleet s e f) (drain : Original.permitsDrainFleet s e f) :
      RuleRunner.Step (gapRules v) (track s cursor) p (.gap (.fleet e))
        (track { s with fleet := f, native := s.native.captureFleet s.fleet e f }
          ((cursor.withFleet s.fleet).afterFleet p f).cursor) := by
    have nativeGap : (gapRules v).permitsNativeGap (track s cursor) (.fleet e) f := by
      simp only [RuleRunner.Rules.permitsNativeGap, track, configured]
      exact trackedNative native v cursor
    have drainGap : (gapRules v).permitsDrainGap (track s cursor) (.fleet e) f := by
      simp only [RuleRunner.Rules.permitsDrainGap, track, configured]
      change Original.permitsDrainFleet s e f
      exact drain
    have edge := RuleRunner.Step.gap (rules := gapRules v) (track s cursor) rfl
      (GapControls.Step.native (v := v) (cursor.withFleet s.fleet) real connected (Or.inl current))
      mode parent nativeGap drainGap
    simpa only [track, RuleRunner.NativeState.captureGap, configured, GapControls.State.afterFleet] using edge
  have trackedMode {event : TimedFleet.Event} {next : TimedFleet.State}
      (kept : s.keepsModeAt (.fleet event) next) : s.keepsModeAt (.gap (.fleet event)) next := by
    cases event <;> exact kept
  cases move with
  | fleet actual mode _ _ parent native drain =>
    exact lift (Audit.originalStep actual) (trackedMode mode) parent native drain
  | admission actual mode _ _ parent native drain =>
    cases actual with
    | native real => exact lift real (RuleRunner.State.keepsModeAtOfKeepsMode mode) parent native drain
    | observed o => cases o <;> exact (nativeOnly trivial).elim
    | missesProtectedVerdict => contradiction
    | ignoresGrantRevision => contradiction
    | commitsStoppedGrant => contradiction
    | startsWithoutReservation => contradiction
  | parent actual mode _ _ native drain =>
    cases actual with
    | native real original => exact lift real (RuleRunner.State.keepsModeAtOfKeepsMode mode) original native drain
    | observed o => cases o <;> exact (nativeOnly trivial).elim
    | dropsOverdueChildDuty => contradiction
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private def published (cursor : GapControls.Cursor) : GapControls.Cursor :=
  { cursor with published := cursor.published + 1 }

/-- Tracked eligibility is still the authored typed event, not a legacy
fleet update injected into the replay path. -/
theorem originalVerdictCanTrack {s t : RuleRunner.State} {verdict}
    (move : RuleRunner.Step Original s .dispatch (.eligibility verdict) t)
    (v : GapControls.Variant) (cursor : GapControls.Cursor) :
    RuleRunner.Step (gapRules v) (track s cursor) .dispatch (.eligibility verdict)
      (track t (published cursor)) := by
  cases move with
  | eligibility verdict authorized native payload applied mode drain =>
    exact .eligibility _ _ authorized native payload applied mode drain

private theorem newActAtZero {s : GapControls.State} {key : EscalationKey} {status : IssueStatus}
    (saved : s.observed.issues key.issue = some (status, key.epoch)) (zero : key.epoch = 0) :
    s.beforeNewAct key := by
  refine ⟨⟨status, saved⟩, ?_⟩
  rintro ⟨id, attempt, oldStatus, oldEpoch, _, _, _, found, older⟩
  rw [saved] at found
  have same := congrArg Prod.snd (Option.some.inj found)
  change key.epoch = oldEpoch at same
  rw [← same, zero] at older
  omega

def bootCursor (merge : OpaqueMerge.State) :=
  (GapControls.initial (grantLaunchState merge 0).fleet).cursor

def boot (merge : OpaqueMerge.State) := track (grantLaunchState merge 0) (bootCursor merge)

def firstCursor (merge : OpaqueMerge.State) := published (bootCursor merge)
def eligibleCursor (merge : OpaqueMerge.State) := published (firstCursor merge)
def committedCursor (merge : OpaqueMerge.State) := published (eligibleCursor merge)
def caughtUp (merge : OpaqueMerge.State) :=
  ((committedCursor merge).withFleet (grantLaunchState merge 4).fleet).reconcile.cursor

private theorem prefixCreate (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (boot merge) .dispatch
      (.gap (.fleet (.base (.engine (.engine (.create 0)))))) (track (grantLaunchState merge 1) (firstCursor merge)) := by
  have real : RuleRunner.Step Original (grantLaunchState merge 0) .dispatch
      (.fleet (.base (.engine (.engine (.create 0))))) (grantLaunchState merge 1) := grantLaunchStep merge 0 (by decide)
  exact originalFleetCanTrack real (by intro h; cases h) rfl v _ (Or.inl (by decide)) trivial

private theorem prefixEligibility (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (track (grantLaunchState merge 1) (firstCursor merge)) .dispatch
      (.eligibility grantLaunchVerdict) (track (grantLaunchState merge 2) (eligibleCursor merge)) :=
  originalVerdictCanTrack (grantLaunchStep merge 1 (by decide)) v _

private theorem prefixReserve (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (track (grantLaunchState merge 2) (eligibleCursor merge)) .daemon
      (.gap (.fleet (.base (.admission (.reserve 3))))) (track (grantLaunchState merge 3) (eligibleCursor merge)) := by
  have real : RuleRunner.Step Original (grantLaunchState merge 2) .daemon
      (.fleet (.base (.admission (.reserve 3)))) (grantLaunchState merge 3) := grantLaunchStep merge 2 (by decide)
  exact originalFleetCanTrack real (by intro h; cases h) rfl v _ (Or.inr rfl) trivial

private theorem prefixGrant (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (track (grantLaunchState merge 3) (eligibleCursor merge)) .dispatch
      (.gap (.fleet (.base (.admission (.reply 3))))) (track (grantLaunchState merge 4) (committedCursor merge)) := by
  have real : RuleRunner.Step Original (grantLaunchState merge 3) .dispatch
      (.fleet (.base (.admission (.reply 3)))) (grantLaunchState merge 4) := grantLaunchStep merge 3 (by decide)
  exact originalFleetCanTrack real (by intro h; cases h) rfl v _ (Or.inl (by decide)) trivial

private theorem prefixSnapshot (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (track (grantLaunchState merge 4) (committedCursor merge)) .daemon
      (.gap (.reconnect 3)) (track (grantLaunchState merge 4) (caughtUp merge)) := by
  let source := track (grantLaunchState merge 4) (committedCursor merge)
  let gap := (committedCursor merge).withFleet (grantLaunchState merge 4).fleet
  have reads : GapControls.Step v gap .daemon (.reconnect 3) gap.reconcile :=
    .reconnect gap (Or.inr (show 1 < 3 by decide))
  exact RuleRunner.Step.gap (rules := gapRules v) (p := .daemon) (e := .reconnect 3)
    (t := gap.reconcile) (cursor := committedCursor merge) source rfl reads
    (by intro _ h; cases h) trivial trivial trivial

def key : EscalationKey := ⟨0, 0⟩

private theorem prefixStart (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (track (grantLaunchState merge 4) (caughtUp merge)) .daemon
      (.gap (.fleet (.start key 3))) (track (grantLaunchState merge 5) (caughtUp merge)) := by
  have real : RuleRunner.Step Original (grantLaunchState merge 4) .daemon (.fleet (.start key 3))
      (grantLaunchState merge 5) := grantLaunchStep merge 4 (by decide)
  exact originalFleetCanTrack real (by intro h; cases h) rfl v _ (Or.inr rfl)
    (newActAtZero (status := .in_progress) rfl rfl)

def sent (merge : OpaqueMerge.State) := track (grantLaunchState merge 6) (caughtUp merge)

private theorem prefixSend (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (track (grantLaunchState merge 5) (caughtUp merge)) .daemon
      (.gap (.fleet (.send 3))) (sent merge) := by
  have real : RuleRunner.Step Original (grantLaunchState merge 5) .daemon (.fleet (.send 3))
      (grantLaunchState merge 6) := grantLaunchStep merge 5 (by decide)
  apply originalFleetCanTrack real (by intro h; cases h) rfl v _ (Or.inr rfl)
  intro a found
  have exactAttempt : (⟨key, .architect, .pending⟩ : Attempt) = a := Option.some.inj found
  subst a
  exact newActAtZero (status := .in_progress) rfl rfl

def launchState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => boot merge
  | 1 => track (grantLaunchState merge 1) (firstCursor merge)
  | 2 => track (grantLaunchState merge 2) (eligibleCursor merge)
  | 3 => track (grantLaunchState merge 3) (eligibleCursor merge)
  | 4 => track (grantLaunchState merge 4) (committedCursor merge)
  | 5 => track (grantLaunchState merge 4) (caughtUp merge)
  | 6 => track (grantLaunchState merge 5) (caughtUp merge)
  | _ => sent merge

def launchOwner : Nat → Part
  | 0 | 1 | 3 => .dispatch
  | _ => .daemon

def launchEvent : Nat → RuleRunner.Event
  | 0 => .gap (.fleet (.base (.engine (.engine (.create 0)))))
  | 1 => .eligibility grantLaunchVerdict
  | 2 => .gap (.fleet (.base (.admission (.reserve 3))))
  | 3 => .gap (.fleet (.base (.admission (.reply 3))))
  | 4 => .gap (.reconnect 3)
  | 5 => .gap (.fleet (.start key 3))
  | _ => .gap (.fleet (.send 3))

theorem launchStep (merge : OpaqueMerge.State) (v : GapControls.Variant) (n : Nat) (bound : n < 7) :
    RuleRunner.Step (gapRules v) (launchState merge n) (launchOwner n) (launchEvent n)
      (launchState merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | excess
  · exact prefixCreate merge v
  · exact prefixEligibility merge v
  · exact prefixReserve merge v
  · exact prefixGrant merge v
  · exact prefixSnapshot merge v
  · exact prefixStart merge v
  · exact prefixSend merge v
  · omega

#print axioms launchStep

/-- A tracked daemon really starts at empty configured boot and reaches an
ordinary runtime send, under either of the two reconnect policies. -/
theorem trackedLaunchSends (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Path (gapRules v) (boot merge) (sent merge) := by
  exact .next (.next (.next (.next (.next (.next (.next .initial (prefixCreate merge v))
    (prefixEligibility merge v)) (prefixReserve merge v)) (prefixGrant merge v)) (prefixSnapshot merge v))
    (prefixStart merge v)) (prefixSend merge v)

#print axioms trackedLaunchSends

#print axioms originalFleetCanTrack
#print axioms originalVerdictCanTrack

end Engine.V7.Proofs.R12b.ReplayTrace
