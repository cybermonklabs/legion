import Engine.NativeDrainControls
import Engine.Proofs.R12b2.Violations
import Engine.Proofs.R12b2.WorkReplay
import Engine.Proofs.R12b2.WorkStop
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame

namespace Engine.V7.Proofs.R12b2.DeadlineActivity

open Engine.V6 Contracts FairContinuation
open RuleRunner (grantLaunchState grantLaunchStep)
open Contracts.Proofs.R12b2 (appendNative)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def basis : CloseBasis := { issueRevision := 2 }
private def revised : Issue := { row with closeBasis := basis }
private def check : CheckSubject := ⟨4, 2⟩
private def owed : OwedRecord := ⟨key, 0, 1⟩
private def extended : OwedRecord := { owed with deadline := 2 }
private def checked : Issue := { revised with closeBasis := {
  basis with results := put basis.results check (some .holds) } }
private def verdict : RuleRunner.EligibilityVerdict :=
  { issue := 0, eligibility := ⟨⟨2, 0⟩, true⟩, source := .other, ordinal := 2 }
private def activityFault : Rules := { fleet := .restartsDeadlineOnActivity }
private def basisLabel : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))
private def checkLabel : NativeDuties.Event := .check key check (some .holds) 9

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def basisMarked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 4
  let f := s.fleet.fleet
  let w := world s
  let engine := { f.engine with world := { w with dispatch := {
    w.dispatch with issues := put w.dispatch.issues 0 (some revised) } } }
  capture s basisLabel { s.fleet with fleet := { f with engine } }

private def owedAt (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := basisMarked merge
  let next := NativeDuties.recordCheck s.fleet key revised check (some .holds) 9
  { s with
    fleet := next
    native := { s.native with
      duties := s.native.duties.markSource (.check check) key 9
      choice := s.native.captureChoice s.fleet next } }

private def cut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := owedAt merge
  capture s .tick { s.fleet with now := s.fleet.now + 1 }

private def published (s : RuleRunner.State) : TimedFleet.State :=
  { s.fleet with fleet := { s.fleet.fleet with
    eligibility := put s.fleet.fleet.eligibility 0 (some verdict.eligibility) } }

private def reset (s : RuleRunner.State) : TimedFleet.State :=
  let f := published s
  let w := NativeDrain.world f
  let engine := { f.fleet.engine with world := { w with dispatch := {
    w.dispatch with obligations := put w.dispatch.obligations 9 (some extended) } } }
  { f with fleet := { f.fleet with engine } }

private def observed (s : RuleRunner.State) (f : TimedFleet.State) : RuleRunner.State :=
  { s with
    fleet := f
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 }
    native := { s.native.captureFleet s.fleet verdict.event f with
      blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
      lastVerdict := put s.native.lastVerdict verdict.issue (some verdict.ordinal) } }

private theorem alignBasis (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantLaunchState merge 4) .dispatch (.fleet basisLabel) (basisMarked merge) := by
  let s := grantLaunchState merge 4
  let t := (basisMarked merge).fleet
  have frame : ∀ i, i ≠ 0 → (NativeDrain.world t).dispatch.issues i = (world s).dispatch.issues i := by
    intro i other
    change put (world s).dispatch.issues 0 (some revised) i = (world s).dispatch.issues i
    rw [put, ite_eq_right other]
  have step : TimedFleet.Step s.fleet .dispatch basisLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 row basis rfl rfl) rfl) trivial trivial) trivial trivial
  have native : Original.permitsNativeFleet s basisLabel t := by
    refine ⟨trivial, ?_⟩
    intro x y prior next
    have sameX : row = x := Option.some.inj prior
    have sameY : revised = y := Option.some.inj next
    subst x; subst y
    exact ⟨rfl, rfl⟩
  have drain : Original.permitsDrainFleet s basisLabel t := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x prior
      by_cases atZero : i = 0
      · subst i
        have same : row = x := Option.some.inj prior
        subst x
        exact ⟨revised, rfl, rfl, rfl⟩
      · exact ⟨x, (frame i atZero).trans prior, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native step) (by intro i h; cases h) rfl trivial (Or.inl rfl) native drain

private theorem checkStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (basisMarked merge) .dispatch (.duties checkLabel) (owedAt merge) :=
  .duties _ trivial (.check _ _ _ key check (some .holds) 9 revised rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl⟩)
    (by intro i h; cases h)

private theorem tickStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (owedAt merge) .daemon (.fleet .tick) (cut merge) := by
  let s := owedAt merge
  exact .fleet s (.native (.tick _)) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩
    ⟨fun _ x found => ⟨x, found, rfl, rfl⟩,
      (by rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible),
      (by rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible)⟩

private theorem launch (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 4) :
    RuleRunner.Path Original (grantLaunchState merge 0) (grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (grantLaunchStep merge n (by omega))

private theorem fork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (cut merge) .dispatch (.eligibility verdict) (observed (cut merge) (published (cut merge))) ∧
    RuleRunner.Step activityFault (cut merge) .dispatch (.eligibility verdict) (observed (cut merge) (reset (cut merge))) := by
  let s := cut merge
  have publish : TimedFleet.Step s.fleet .dispatch verdict.event (published s) :=
    .base s.fleet .dispatch (.admission (.eligibility 0)) _
      (.admission s.fleet.fleet .dispatch (.eligibility 0) _
        (.eligibility s.fleet.fleet.admission 0 checked true rfl) trivial trivial) trivial trivial
  have approved : verdict.authorized s := by
    refine ⟨rfl, ?_, _, rfl, rfl, trivial⟩
    change true = true ↔ ∀ blocker ∈ ([] : List IssueId), _
    simp
  have originalDrain : Original.permitsDrainFleet s verdict.event (published s) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have faultDrain : activityFault.permitsDrainFleet s verdict.event (reset s) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact ⟨.eligibility s verdict approved (.native publish) rfl (Or.inl ⟨id, rfl⟩) (by intro i h; cases h) originalDrain,
    .eligibility s verdict approved (.restartsDeadlineOnActivity _ _ 9 owed rfl rfl (Nat.le_refl 1) publish)
      rfl (Or.inl ⟨id, rfl⟩) (by intro i h; cases h) faultDrain⟩

/-- A real native check opens the obligation; a later typed eligibility verdict for
that issue is not progress and cannot move that deadline. -/
theorem bootedDeadlineActivityFork (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      (world before).dispatch.obligations 9 = some owed ∧ owed.deadline ≤ (timed before).now ∧
      RuleRunner.Step Original before .dispatch (.eligibility verdict) good ∧
      RuleRunner.Step activityFault before .dispatch (.eligibility verdict) bad ∧
      (world good).dispatch.obligations 9 = some owed ∧
      (world bad).dispatch.obligations 9 = some extended ∧ owed.deadline < extended.deadline := by
  refine ⟨cut merge, _, _, ?_, rfl, Nat.le_refl 1, (fork merge).1, (fork merge).2, rfl, rfl, Nat.lt_succ_self 1⟩
  exact .next (.next (.next (launch merge 4 (by decide)) (alignBasis merge)) (checkStep merge)) (tickStep merge)

private def activityLaunchPrefix (merge : OpaqueMerge.State) : Prefix Original 4 :=
  ⟨grantLaunchState merge, fun _ => {}, RuleRunner.grantLaunchOwner, RuleRunner.grantLaunchEvent, fun _ => none,
    by
      intro n early
      refine ⟨grantLaunchStep merge n (by omega), rfl, ?_⟩
      rcases n with _ | _ | _ | _ | n <;> first | exact Or.inr (Or.inl trivial) | omega⟩

private def activityBefore (merge : OpaqueMerge.State) : Prefix Original 7 :=
  let p5 := appendNative (activityLaunchPrefix merge) .dispatch (.fleet basisLabel) (basisMarked merge)
    (alignBasis merge) (Or.inr (Or.inl trivial))
  let p6 := appendNative p5 .dispatch (.duties checkLabel) (owedAt merge)
    (checkStep merge) (Or.inr (Or.inl trivial))
  appendNative p6 .daemon (.fleet .tick) (cut merge) (tickStep merge) (Or.inr (Or.inl trivial))

def unchangedActivityPrefix (merge : OpaqueMerge.State) : Prefix Original 8 :=
  appendNative (activityBefore merge) .dispatch (.eligibility verdict) (observed (cut merge) (published (cut merge)))
    (fork merge).1 (Or.inr (Or.inl trivial))

def resetActivityPrefix (merge : OpaqueMerge.State) : Prefix activityFault 8 :=
  let pre := replaySharedWorkPrefix .activity (activityBefore merge)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | n <;>
        first | exact .fleet _ | exact .eligibility _ | exact .duties _ | omega)
  appendNative pre .dispatch (.eligibility verdict) (observed (cut merge) (reset (cut merge)))
    (fork merge).2 (Or.inr (Or.inl trivial))

theorem indexedDeadlineActivity (merge : OpaqueMerge.State) :
    let a := unchangedActivityPrefix merge
    let b := resetActivityPrefix merge
    (∀ n ≤ 7, a.state n = b.state n ∧ a.sender n = b.sender n) ∧
    a.event 7 = .eligibility verdict ∧ b.event 7 = .eligibility verdict ∧
    (world (a.state 7)).dispatch.obligations 9 = some owed ∧
    owed.deadline ≤ (timed (a.state 7)).now ∧
    (world (a.state 8)).dispatch.obligations 9 = some owed ∧
    (world (b.state 8)).dispatch.obligations 9 = some extended ∧ owed.deadline < extended.deadline := by
  refine ⟨?_, rfl, rfl, rfl, Nat.le_refl 1, rfl, rfl, Nat.lt_succ_self 1⟩
  intro n within
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega

#print axioms unchangedActivityPrefix
#print axioms resetActivityPrefix
#print axioms indexedDeadlineActivity

private def activityVariant (fault : Bool) : TimedFleet.Audit.Variant :=
  if fault then .restartsDeadlineOnActivity else .original

private def selectedActivity (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := activityVariant fault } 8 :=
  match fault with
  | false => unchangedActivityPrefix merge
  | true => resetActivityPrefix merge

private theorem activityCanSubmit (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanSubmit ((selectedActivity fault merge).state 8) checked.closeBasis := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private theorem activityCanAnswer (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanAnswer (WorkStop.submitted ((selectedActivity fault merge).state 8)) checked.closeBasis := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private noncomputable def stoppedActivity (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := activityVariant fault } 12 :=
  WorkStop.appendStop (activityVariant fault) (selectedActivity fault merge)
    (activityCanSubmit fault merge) (activityCanAnswer fault merge)

private theorem activityCanFree (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanFree ((stoppedActivity fault merge).state 12) := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩

private theorem activityTransport (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.StoppedTransport 21 (WorkStop.freed ((stoppedActivity fault merge).state 12)) := by
  cases fault <;> exact ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩

private theorem activityUnsent (fault : Bool) (merge : OpaqueMerge.State) :
    (stoppedActivity fault merge).sender 12 = {} := by cases fault <;> rfl

noncomputable def settledActivityPrefix (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := activityVariant fault } 19 :=
  WorkStop.appendExit (activityVariant fault) (stoppedActivity fault merge) 21
    (activityCanFree fault merge) (activityTransport fault merge) (activityUnsent fault merge)

private theorem settledActivityFrame (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 8) :
    (settledActivityPrefix fault merge).state n = (selectedActivity fault merge).state n ∧
    (settledActivityPrefix fault merge).sender n = (selectedActivity fault merge).sender n := by
  have exit := WorkStop.appendExitFrame (activityVariant fault) (stoppedActivity fault merge) 21
    (activityCanFree fault merge) (activityTransport fault merge) (activityUnsent fault merge) (n := n) (by omega)
  have stop := WorkStop.appendStopFrame (activityVariant fault) (selectedActivity fault merge)
    (activityCanSubmit fault merge) (activityCanAnswer fault merge) early
  exact ⟨exit.1.trans stop.1, exit.2.trans stop.2⟩

#print axioms settledActivityPrefix

private noncomputable def activityTail (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := settledActivityPrefix fault merge
  let s := p.state 19
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 19⟩

private theorem activityIssues (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    (world (activityTail fault merge n).state).dispatch.issues i =
      put (fun _ => none) 0 (some (checked.withStop key (.person 0))) i := by
  by_cases hit : i = 0
  · subst i; cases fault <;> rfl
  · let s := (selectedActivity fault merge).state 8
    have noIssue : (world s).dispatch.issues i = none := by
      cases fault <;>
        change put (put (put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue)))
          0 (some row)) 0 (some revised)) 0 (some checked) i = none <;> simp [put, hit]
    have frame : (world (activityTail fault merge n).state).dispatch.issues =
        ((world s).stopFamily key checked (.person 0)).dispatch.issues := by cases fault <;> rfl
    rw [frame]
    simp [World.stopFamily, key, put, hit, noIssue]

private theorem activityNoWork (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (duty : DispatchDuty) :
    ¬ duty.effect.ready (world (activityTail fault merge n).state) := by
  cases duty
  case deliver => rintro ⟨_, _, authored, _⟩; cases fault <;> cases authored
  case commit =>
    rintro ⟨_, _, _, _, _, _, authored, _⟩
    cases fault <;> cases authored

private theorem activityMode (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (activityTail fault merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  have absent : (activityTail fault merge n).state.native.drain.control i = none := by cases fault <;> rfl
  unfold NativeDrain.State.ledger
  rw [absent]
  generalize (NativeDrain.world (activityTail fault merge n).state.fleet).dispatch.issues i = found
  cases found <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem activityNoChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (activityTail fault merge n).state.native.choice.candidate k since := by
  let before := WorkStop.retired (activityVariant fault)
    (WorkStop.stopped (WorkStop.submitted ((selectedActivity fault merge).state 8)) checked.closeBasis)
  let after := WorkStop.freed before
  have capture : (activityTail fault merge n).state.native.choice = before.native.choice.capture before.fleet after.fleet := by
    cases fault <;> rfl
  have noSlot : after.fleet.fleet.occupied = [] := by cases fault <;> rfl
  have notIdle : ¬ NativeChoice.idleScope after.fleet k := by
    rintro ⟨_, ⟨_, held, _⟩, _⟩
    rw [noSlot] at held
    cases held
  rw [capture]
  rintro (⟨_, idle⟩ | ⟨ready, _⟩)
  · exact notIdle idle
  · exact notIdle ready.1

private theorem activityIdle (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    Contracts.Proofs.R12b2.NoQueuedNativeWork (activityTail fault merge n).state := by
  let s := (activityTail fault merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, activityNoChoice fault merge n, fun i => (activityMode fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => intro id a found; cases fault <;> cases found
    case noWorkOffer => exact activityNoWork fault merge n
    case noCandidate =>
      rintro i x route ⟨⟨found, _, _⟩, wrong, _⟩
      change (world s).dispatch.issues i = some x at found
      rw [activityIssues] at found
      unfold put at found
      split at found <;> cases found
      cases route
      · cases wrong
      · rcases wrong with h | h | h | h <;> cases h
    case noOverdue => intro k since absent; cases fault <;> cases absent
    case pendingSettled => intro k duty absent; cases fault <;> cases absent
    case noFailedChild => intro k retry absent; cases fault <;> cases absent
    case noRelease => intro res held; cases fault <;> cases held
    case grantsSettled =>
      intro id res sent blank
      by_cases hit : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 3 (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id =
            some res at sent <;> simp [put, hit] at sent
    case workSettled => intro id req sent; cases fault <;> cases sent
    case terminalSettled =>
      intro id req sent blank
      by_cases hit : id = 21
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 21 (some (.stop key (.person 0) 0 3 : TerminalRequest)) id = some req at sent <;>
          simp [put, hit] at sent
    all_goals first
      | (unfold Contracts.Proofs.R12b2.EmptyDialogue; cases fault <;> intro _ <;> rfl)
      | (cases fault <;> intros <;> rfl)
  all_goals cases fault <;> first | (intros; rfl) | (intro h; cases h)

private theorem activityClock (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep { fleet := activityVariant fault } (activityTail fault merge n).state (activityTail fault merge n).sender
      .daemon (.fleet .tick) none (activityTail fault merge (n + 1)).state (activityTail fault merge (n + 1)).sender := by
  let s := (activityTail fault merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  let rules : Rules := { fleet := activityVariant fault }
  have configured : s.native.limits = some {} := by cases fault <;> rfl
  have ordinary : rules.allowsNormal s.native := by cases fault <;> trivial
  have native : rules.permitsNativeFleet s .tick f := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨ordinary, trivial⟩
  have drain : rules.permitsDrainFleet s .tick f := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have edge : RuleRunner.Step rules s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet s (.native (.tick _)) (by intro i h; cases fault <;> cases h)
      (activityIdle fault merge n).noGap trivial (Or.inl rfl) native drain
  rw [clockNativeFrame s _ configured (by cases fault <;> rfl) (fun _ _ h => by cases fault <;> cases h)] at edge
  exact ⟨edge, rfl, by cases fault <;> exact Or.inr (Or.inl ordinary)⟩

private theorem activitySenderQuiet (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    (∀ req, (activityTail fault merge n).sender.offered req = none) ∧
    ∀ req, RuleRunner.RequestRecorded (activityTail fault merge n).state req →
      (activityTail fault merge n).sender.reply req ≠ none := by
  constructor
  · intro req
    by_cases grant : req = .grant 3
    · subst req; cases fault <;> rfl
    by_cases terminal : req = .terminal 21
    · subst req; cases fault <;> rfl
    cases fault <;>
      change put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
        (.terminal 21) (some ())) (.terminal 21) none req = none <;> simp [put, grant, terminal]
  · intro req sent blank
    cases req with
    | work id | parent id => cases fault <;> exact sent rfl
    | grant id =>
      by_cases hit : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;> apply sent <;>
          change put (fun _ => none) 3 (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none <;>
          simp [put, hit]
    | terminal id =>
      by_cases hit : id = 21
      · subst id; cases fault <;> cases blank
      · cases fault <;> apply sent <;>
          change put (fun _ => none) 21 (some (.stop key (.person 0) 0 3 : TerminalRequest)) id = none <;>
          simp [put, hit]

private theorem activitySettled (fault : Bool) (merge : OpaqueMerge.State) :
    Contracts.Proofs.R12b2.SettledCuts { fleet := activityVariant fault } (activityTail fault merge) := by
  refine ⟨activityClock fault merge, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, ?_, ?_⟩
  · intro n part selects need
    let frame := activityIdle fault merge n
    have profile : Contracts.Proofs.R12b2.SettledProfile { fleet := activityVariant fault } := by
      cases fault
      · exact ⟨Or.inl rfl, rfl, rfl⟩
      · refine ⟨?_, rfl, rfl⟩
        repeat first | exact Or.inl rfl | apply Or.inr
    have free : (fleet (activityTail fault merge n).state).occupied = [] := by cases fault <;> rfl
    exact Contracts.Proofs.R12b2.noNeededNativeWithProfile profile _ frame
      (Contracts.Proofs.R12b2.noSettledLaunchWithNoSlot profile frame.toNoQueuedFleetWork free)
      (by intro id; cases fault <;> rfl) need _
  · intro n selects need
    exact Contracts.Proofs.R12b2.noScopedHandlerOutsideDrain _ (fun i => (activityMode fault merge n i).2)
      (by intro _ _ h; cases fault <;> cases h)
      (Contracts.Proofs.R12b2.noRejectionWithoutDecision _ (by intro _; cases fault <;> rfl)) need
  · intro n part action _
    exact Contracts.Proofs.R12b2.noSenderAfterSettlingRequests _ _ (activitySenderQuiet fault merge n).1
      (activitySenderQuiet fault merge n).2
  · intro n duty attempt
    apply Contracts.Proofs.R12b2.noOfferingWithoutArchitect
    intro k id current
    have running := current.2
    cases fault <;> cases running
  · intro n ep h
    cases fault <;> cases h

#print axioms activitySettled

private def activityEvent (n : Nat) : RuleRunner.Event :=
  if n < 4 then RuleRunner.grantLaunchEvent n else
  match n with
  | 4 => .fleet basisLabel
  | 5 => .duties checkLabel
  | 6 => .fleet .tick
  | 7 => .eligibility verdict
  | 8 => .fleet WorkStop.submit
  | 9 => .fleet WorkStop.answer
  | 10 => .ingress (.stopFeed WorkStop.stop)
  | 11 => .applyStop WorkStop.stop
  | 12 => .fleet WorkStop.release
  | 13 => .sender (.offer (.grant 3))
  | 14 => .sender (.arrive (.grant 3))
  | 15 => .sender (.receive (.grant 3))
  | 16 => .sender (.offer (.terminal 21))
  | 17 => .sender (.arrive (.terminal 21))
  | 18 => .sender (.receive (.terminal 21))
  | _ => .fleet .tick

private def activityOwner : Nat → Part
  | 0 | 1 | 3 | 4 | 5 | 7 | 9 | 13 | 16 => .dispatch
  | 8 | 17 | 18 => .agent
  | _ => .daemon

private def activitySender : Nat → Option RuleRunner.SenderAction
  | 13 => some (.offer (.grant 3))
  | 14 => some (.arrive (.grant 3))
  | 15 => some (.receive (.grant 3))
  | 16 => some (.offer (.terminal 21))
  | 17 => some (.arrive (.terminal 21))
  | 18 => some (.receive (.terminal 21))
  | _ => none

private def activityEntries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 7 => some (.eligibility verdict)
  | 8 => some (.agent WorkStop.submit)
  | 10 => some (.stopFeed WorkStop.stop)
  | 14 => some (.senderAccepted (.grant 3))
  | 17 => some (.senderAccepted (.terminal 21))
  | _ => none

private def activityScript : InputTrace := sampleScript activityEntries (fun _ => true) {}

local macro "split_activity_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem activityPrefixLabels (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < 19) :
    (settledActivityPrefix fault merge).event n = activityEvent n ∧
    (settledActivityPrefix fault merge).owner n = activityOwner n ∧
    (settledActivityPrefix fault merge).senderEvent n = activitySender n := by
  split_activity_sample n <;> cases fault <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem activityCausal {rules : Rules} (r : Runner rules)
    (events : ∀ n, r.event n = activityEvent n) (owners : ∀ n, r.owner n = activityOwner n)
    (senders : ∀ n, r.senderEvent n = activitySender n) (configured : (r.state 0).native.limits = some {})
    (stop : NewStop r 9 WorkStop.stop)
    (grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none)
    (terminal : RuleRunner.DurableReply (r.state 10) (.terminal 21) ≠ none) :
    CausalInputs r activityScript := by
  have native : NativeInputsFit r activityScript := by
    constructor
    · intro n entry found
      rw [events] at found
      split_activity_sample n <;> cases found <;> rfl
    · intro n entry typed found
      rw [events]
      split_activity_sample n <;> cases found <;> first | rfl | cases typed
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, configured⟩, ?_, ?_, ?_⟩
  · intro n id
    rw [events]
    split_activity_sample n <;> constructor <;> intro h <;> cases h
  · intro n receipt
    rw [events]
    split_activity_sample n <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_activity_sample n <;> cases seen
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_activity_sample n <;> cases seen
  · intro n ep seen
    unfold Seen at seen
    rw [events] at seen
    split_activity_sample n <;> cases seen
  · intro n ep
    rw [events]
    split_activity_sample n <;> constructor <;> intro h <;> cases h
  · intro n id lost
    rw [events] at lost
    split_activity_sample n <;> cases lost
  · intro n disconnected
    rw [events] at disconnected
    split_activity_sample n <;> cases disconnected
  · intro n e sender owner label
    rw [senders] at sender
    rw [owners] at owner
    rw [events] at label
    split_activity_sample n <;> try cases sender <;> try cases owner <;> cases label <;> rfl
  · intro n req arrival
    rw [senders] at arrival
    split_activity_sample n <;> cases arrival <;> rfl
  · intro n req lost
    rw [senders] at lost
    split_activity_sample n <;> cases lost
  · intro n req silent
    rw [senders] at silent
    split_activity_sample n <;> cases silent
  · intro n e controller _
    rw [owners] at controller
    split_activity_sample n <;> cases controller
  · intro n e dispatch seen command
    unfold Seen at seen
    rw [owners] at dispatch
    rw [events] at seen
    split_activity_sample n <;> try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound
    rw [events] at inbound
    split_activity_sample n <;> cases inbound
  · intro n receipt inbound
    rw [events] at inbound
    split_activity_sample n <;> cases inbound <;> exact ⟨9, by decide, stop⟩
  · intro n req arrived
    split_activity_sample n <;> cases arrived <;>
      first | exact ⟨4, by decide, grant⟩ | exact ⟨10, by decide, terminal⟩

private theorem activityBootAndInputs {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 19, r.state n = (settledActivityPrefix fault merge).state n)
    (sender : r.sender 0 = {}) (events : ∀ n, r.event n = activityEvent n)
    (owners : ∀ n, r.owner n = activityOwner n) (transport : ∀ n, r.senderEvent n = activitySender n) :
    Boots r ∧ CausalInputs r activityScript := by
  have boot : Boots r := by
    unfold Boots
    rw [states 0 (by decide)]
    cases fault <;>
      exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), sender, rfl⟩
  have limits : (r.state 0).native.limits = some {} := by rw [states 0 (by decide)]; cases fault <;> rfl
  have stop : NewStop r 9 WorkStop.stop := by
    unfold NewStop
    rw [owners, states 9 (by decide), states 10 (by decide)]
    cases fault <;> exact ⟨rfl, checked, checked.withStop key (.person 0),
      rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none := by
    rw [states 4 (by decide)]
    cases fault <;> intro h <;> cases h
  have terminal : RuleRunner.DurableReply (r.state 10) (.terminal 21) ≠ none := by
    rw [states 10 (by decide)]
    cases fault <;> intro h <;> cases h
  exact ⟨boot, activityCausal r events owners transport limits stop grant terminal⟩

private theorem activityCarry (fault : Bool) (merge : OpaqueMerge.State) :
    (settledActivityPrefix fault merge).ReleaseCarry := by
  intro n before ep active _
  split_activity_sample n <;> cases fault <;> first | omega | cases active

private theorem activitySharedStates (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 7) :
    (settledActivityPrefix false merge).state n = (settledActivityPrefix true merge).state n ∧
      (settledActivityPrefix false merge).sender n = (settledActivityPrefix true merge).sender n := by
  obtain ⟨a, sa⟩ := settledActivityFrame false merge n (by omega)
  obtain ⟨b, sb⟩ := settledActivityFrame true merge n (by omega)
  obtain ⟨states, senders⟩ := (indexedDeadlineActivity merge).1 n early
  exact ⟨a.trans (states.trans b.symm), sa.trans (senders.trans sb.symm)⟩

/-- A real check opens the obligation. Both fair runs then accept the exact
same eligibility update, and only the selected fault moves its deadline. -/
theorem matchedDeadlineActivity (merge : OpaqueMerge.State) :
    ∃ (good : Runner Original) (bad : Runner activityFault),
      Boots good ∧ Boots bad ∧ CausalInputs good activityScript ∧ CausalInputs bad activityScript ∧
      Temporal good ∧ Temporal bad ∧ bad.originalUntil = 0 ∧
      MatchedArrivals activityScript activityScript 7 false ∧ CausalArrivals good bad activityScript activityScript ∧
      (∀ n ≤ 7, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 7, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      (world (good.state 7)).dispatch.obligations 9 = some owed ∧
      (world (bad.state 7)).dispatch.obligations 9 = some owed ∧
      owed.deadline ≤ (timed (good.state 7)).now ∧ owed.deadline ≤ (timed (bad.state 7)).now ∧
      Seen good 7 verdict.event ∧ Seen bad 7 verdict.event ∧
      (world (good.state 8)).dispatch.obligations 9 = some owed ∧
      (world (bad.state 8)).dispatch.obligations 9 = some extended ∧ owed.deadline < extended.deadline ∧
      ¬ Deadlines bad (project bad activityScript) := by
  obtain ⟨a, b, fairA, fairB, _, fixed, states, before, after, _⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair (settledActivityPrefix false merge) (settledActivityPrefix true merge)
      (activitySettled false merge) (activitySettled true merge) ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
      (activityCarry false merge) (activityCarry true merge)
  have labels (n : Nat) : a.event n = activityEvent n ∧ b.event n = activityEvent n ∧
      a.owner n = activityOwner n ∧ b.owner n = activityOwner n ∧
      a.senderEvent n = activitySender n ∧ b.senderEvent n = activitySender n := by
    by_cases early : n < 19
    · obtain ⟨ae, ao, as⟩ := activityPrefixLabels false merge n early
      obtain ⟨be, bo, bs⟩ := activityPrefixLabels true merge n early
      obtain ⟨al, bl, ap, bp, ad, bd⟩ := before n early
      exact ⟨al.trans ae, bl.trans be, ap.trans ao, bp.trans bo, ad.trans as, bd.trans bs⟩
    · have idx : n = 19 + (n - 19) := by omega
      have quiet : activityEvent n = .fleet .tick ∧ activityOwner n = .daemon ∧ activitySender n = none := by
        split_activity_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2]
      simpa only [← idx] using after (n - 19)
  obtain ⟨bootA, fitA⟩ := activityBootAndInputs a false merge (fun n h => (states n h).1)
    (states 0 (by decide)).2.2.1 (fun n => (labels n).1)
    (fun n => (labels n).2.2.1) (fun n => (labels n).2.2.2.2.1)
  obtain ⟨bootB, fitB⟩ := activityBootAndInputs b true merge (fun n h => (states n h).2.1)
    (states 0 (by decide)).2.2.2 (fun n => (labels n).2.1)
    (fun n => (labels n).2.2.2.1) (fun n => (labels n).2.2.2.2.2)
  have beforeBad : (world (b.state 7)).dispatch.obligations 9 = some owed := by
    rw [(states 7 (by decide)).2.1]; rfl
  have afterBad : (world (b.state 8)).dispatch.obligations 9 = some extended := by
    rw [(states 8 (by decide)).2.1]; rfl
  refine ⟨a, b, bootA, bootB, fitA, fitB, fairA, fairB, fixed,
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl),
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩,
    ?_, ?_, ?_, beforeBad, ?_, ?_, ?_, ?_, ?_, afterBad, Nat.lt_succ_self 1,
    changedObligationRefutesDeadlines beforeBad afterBad (Nat.lt_succ_self 1)⟩
  · intro n early
    obtain ⟨sa, sb, ta, tb⟩ := states n (by omega)
    obtain ⟨same, sender⟩ := activitySharedStates merge n early
    exact ⟨sa.trans (same.trans sb.symm), ta.trans (sender.trans tb.symm)⟩
  · intro n _
    obtain ⟨ea, eb, oa, ob, sa, sb⟩ := labels n
    exact ⟨oa.trans ob.symm, ea.trans eb.symm, sa.trans sb.symm⟩
  · rw [(states 7 (by decide)).1]; rfl
  · rw [(states 7 (by decide)).1]; exact Nat.le_refl 1
  · rw [(states 7 (by decide)).2.1]; exact Nat.le_refl 1
  · unfold Seen; rw [(labels 7).1]; rfl
  · unfold Seen; rw [(labels 7).2.1]; rfl
  · rw [(states 8 (by decide)).1]; rfl

#print axioms matchedDeadlineActivity

#print axioms bootedDeadlineActivityFork

end Engine.V7.Proofs.R12b2.DeadlineActivity
