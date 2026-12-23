import Engine.Proofs.R12b2.WorkerLaunch
import Engine.Proofs.R12b2.WorkStop

namespace Engine.V7.Proofs.R12b2.RetainedHistory

open Engine.V6 Contracts TimedFleet FairContinuation

def limits : NativeTiming.Limits := { workerBudget := fun _ => 4 }

private def setNative (s : RuleRunner.NativeState) : RuleRunner.NativeState := { s with limits := some limits }
private def setBudget (s : RuleRunner.State) : RuleRunner.State := { s with native := setNative s.native }

private theorem captureBudget (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : TimedFleet.Event) (configured : s.limits = some {})
    (notEnd : ∀ id, e ≠ .base (.engine (.engine (.attemptEnded id)))) :
    (setNative s).captureFleet before e after = setNative (s.captureFleet before e after) := by
  rcases s with ⟨readyAt, saved, stopAt, stored, input, spent, workers, sources, drain, duties, dutyDrain,
    delivery, finalization, releaseEnds, releasePending, blockers, lastVerdict, debt, choice, pending⟩
  change stored = some {} at configured
  subst stored
  cases e <;> try rfl
  case base action =>
    cases action <;> try rfl
    case engine action =>
      cases action <;> try rfl
      case engine e =>
        cases e <;> first | rfl | exact (notEnd _ rfl).elim

private theorem nativeBudget {s : RuleRunner.State} {f : TimedFleet.State} {e : TimedFleet.Event}
    (configured : s.native.limits = some {}) (original : Original.permitsNativeFleet s e f) :
    Original.permitsNativeFleet (setBudget s) e f := by
  unfold RuleRunner.Rules.permitsNativeFleet at original ⊢
  rw [configured] at original
  cases e <;> exact original

private theorem scopeBudget {s : RuleRunner.State} {f : TimedFleet.State} {e : TimedFleet.Event}
    (configured : s.native.limits = some {}) (original : Original.permitsDrainFleet s e f) :
    Original.permitsDrainFleet (setBudget s) e f := by
  unfold RuleRunner.Rules.permitsDrainFleet at original ⊢
  rw [configured] at original
  exact original

private theorem fleetBudget {s t : RuleRunner.State} {part e}
    (configured : s.native.limits = some {})
    (notEnd : ∀ id, e ≠ .base (.engine (.engine (.attemptEnded id))))
    (move : RuleRunner.Step Original s part (.fleet e) t) :
    RuleRunner.Step Original (setBudget s) part (.fleet e) (setBudget t) := by
  cases move with
  | fleet actual mode gap allowed parent native drain =>
    have edge := RuleRunner.Step.fleet (setBudget s) actual mode gap allowed parent
      (nativeBudget configured native) (scopeBudget configured drain)
    simpa only [setBudget, captureBudget s.native s.fleet _ e configured notEnd] using edge
  | admission actual mode gap allowed parent native drain =>
    have edge := RuleRunner.Step.admission (setBudget s) actual mode gap allowed parent
      (nativeBudget configured native) (scopeBudget configured drain)
    simpa only [setBudget, captureBudget s.native s.fleet _ e configured notEnd] using edge
  | parent actual mode gap allowed native drain =>
    have edge := RuleRunner.Step.parent (setBudget s) actual mode gap allowed
      (nativeBudget configured native) (scopeBudget configured drain)
    simpa only [setBudget, captureBudget s.native s.fleet _ e configured notEnd] using edge
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem eligibilityBudget {s t : RuleRunner.State} {part verdict}
    (configured : s.native.limits = some {}) (move : RuleRunner.Step Original s part (.eligibility verdict) t) :
    RuleRunner.Step Original (setBudget s) part (.eligibility verdict) (setBudget t) := by
  cases move
  expose_names
  have edge := RuleRunner.Step.eligibility (setBudget s) verdict authorized publish payload applied keepsMode
    (scopeBudget configured drain)
  have capture := captureBudget s.native s.fleet next verdict.event configured (by intro id h; cases h)
  simp only [setBudget, capture] at edge ⊢
  simp only [setNative, RuleRunner.EligibilityVerdict.nextBlockers] at edge ⊢
  exact edge

private theorem readyBudget {s t : RuleRunner.State} {part id}
    (configured : s.native.limits = some {}) (move : RuleRunner.Step Original s part (.acceptReady id) t) :
    RuleRunner.Step Original (setBudget s) part (.acceptReady id) (setBudget t) := by
  cases move
  expose_names
  have allowed : Original.authorizesReady (setBudget s) ticket := by
    unfold RuleRunner.Rules.authorizesReady at current ⊢
    rw [configured] at current
    exact ⟨current.1, Or.inr (current.2.resolve_left (by intro h; cases h))⟩
  have edge := RuleRunner.Step.acceptReady (setBudget s) id ticket next buffered pending sent allowed timely receives keepsMode
    (scopeBudget configured drain)
  have capture := captureBudget s.native s.fleet (NativeTiming.acceptReady s.fleet id ticket next)
    (.connected id) configured (by intro _ h; cases h)
  simp only [setBudget, capture] at edge ⊢
  simp only [setNative] at edge ⊢
  exact edge

private theorem choiceBudget {s t : RuleRunner.State} {part key owed}
    (configured : s.native.limits = some {}) (move : RuleRunner.Step Original s part (.openChoice key owed) t) :
    RuleRunner.Step Original (setBudget s) part (.openChoice key owed) (setBudget t) := by
  cases move
  expose_names
  have eq : limits = ({} : NativeTiming.Limits) :=
    Option.some.inj ((show s.native.limits = some limits from by assumption).symm.trans configured)
  subst limits
  exact .openChoice _ _ _ _ RetainedHistory.limits rfl candidate idle fresh undecided

private theorem workerPrefixBudgetStep (merge : OpaqueMerge.State) (n : Nat) (early : n < 16) :
    let p := WorkerLaunch.runningPrefix merge
    RuleRunner.Step Original (setBudget (p.state n)) (p.owner n) (p.event n) (setBudget (p.state (n + 1))) := by
  let p := WorkerLaunch.runningPrefix merge
  have sender : p.senderEvent n = none := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
  have valid := p.valid n early
  rw [sender] at valid
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first
    | exact fleetBudget rfl (by intro id h; cases h) valid.1
    | exact eligibilityBudget rfl valid.1
    | exact readyBudget rfl valid.1
    | exact choiceBudget rfl valid.1
    | (cases valid.1; exact .ingress _ _ (by assumption))
    | omega

/-- Change only the configured budget. The real work assignment, launch,
ready handling and first-turn receipt are the same run as the ordinary
fixture; no exhausted worker or receipt is inserted by the configuration. -/
def configuredWorkerPrefix (merge : OpaqueMerge.State) : Prefix Original 16 where
  state n := setBudget ((WorkerLaunch.runningPrefix merge).state n)
  sender := (WorkerLaunch.runningPrefix merge).sender
  owner := (WorkerLaunch.runningPrefix merge).owner
  event := (WorkerLaunch.runningPrefix merge).event
  senderEvent := (WorkerLaunch.runningPrefix merge).senderEvent
  valid n early := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> try omega
    all_goals
      refine ⟨workerPrefixBudgetStep merge _ (by decide), rfl, ?_⟩
      first | exact Or.inr (Or.inl trivial) | exact Or.inr (Or.inr ⟨.ready _, rfl, Or.inl rfl⟩)

theorem configuredWorkerIsRunning (merge : OpaqueMerge.State) :
    let s := (configuredWorkerPrefix merge).state 16
    s.native.limits = some limits ∧ (world s).daemon.attempts 7 = some ⟨⟨0, 0⟩, .worker, .running⟩ ∧
    s.native.spent 7 = 0 := ⟨rfl, rfl, rfl⟩

private def key : EscalationKey := ⟨0, 0⟩
def owed : OwedRecord := ⟨key, 1, 2⟩
def retained : NativeTiming.RetentionRecord := ⟨3, 7, 2, "worker is still running"⟩
def nudge : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 10)))

private def afterTick (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem tick (s : RuleRunner.State) (configured : s.native.limits = some limits)
    (empty : s.native.pendingInput = none) (gap : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (afterTick s) := by
  have native : Original.permitsNativeFleet s .tick (afterTick s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨by unfold RuleRunner.Rules.allowsNormal; rw [empty]; trivial, trivial⟩
  have drain : Original.permitsDrainFleet s .tick (afterTick s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native (.tick _)) (by intro _ h; rw [unattached] at h; cases h) gap trivial
    (Or.inl rfl) native drain

private def owedWorker (s : RuleRunner.State) : RuleRunner.State :=
  let next := WorkerDueSource.openOwed s.fleet key 10
  { s with fleet := next, native := { s.native with
    workerSources := s.native.workerSources.record (7, 0) key 10
    choice := s.native.captureChoice s.fleet next } }

private def nudgeWorkerOwner (s : RuleRunner.State) : RuleRunner.State :=
  let next := NativeTiming.mapDaemon s.fleet fun d => { d with nudged := put d.nudged 10 (some 2) }
  { s with fleet := next, native := s.native.captureFleet s.fleet nudge next }

private theorem ownerNudge (s : RuleRunner.State) (configured : s.native.limits = some limits)
    (found : (world s).dispatch.obligations 10 = some owed)
    (blank : (world s).daemon.nudged 10 = none)
    (unresolved : (world s).dispatch.decided 10 = none)
    (current : (world s).currentArchitect key 3)
    (active : s.fleet.current key) (stamp : s.nativeStampedArchitect key 3)
    (noCarry : ¬ s.pendingInheritedWorkerNudge 10)
    (atTwo : s.fleet.now = 2)
    (empty : s.native.pendingInput = none) (gap : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.fleet nudge) (nudgeWorkerOwner s) := by
  have actual : TimedFleet.Step s.fleet .daemon nudge (nudgeWorkerOwner s).fleet := by
    refine .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ ?_ rfl) trivial trivial) trivial trivial
    have due : owed.deadline ≤ s.fleet.now := by rw [atTwo]; exact Nat.le_refl 2
    have move := Move.nudgeArchitect (world s) 10 s.fleet.now owed 3 found unresolved due blank current.2
    simpa only [atTwo] using move
  have native : Original.permitsNativeFleet s nudge (nudgeWorkerOwner s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨by unfold RuleRunner.Rules.allowsNormal; rw [empty]; trivial,
      ⟨owed, 3, found, unresolved, active, current, stamp⟩, (by rw [atTwo]; rfl), noCarry, trivial⟩
  have drain : Original.permitsDrainFleet s nudge (nudgeWorkerOwner s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native actual) (by intro _ h; rw [unattached] at h; cases h)
    gap trivial (Or.inl rfl) native drain

private def keepWorker (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := { s.native with workers := { s.native.workers with
    retained := put s.native.workers.retained (10, 2) (some retained) } } }

/-- A real worker misses its progress point and Dispatch records that exact
source. The real architect is nudged and retains the same worker within
its configured budget. No obligation or receipt is present at boot. -/
def retentionCutPrefix (merge : OpaqueMerge.State) : Prefix Original 23 :=
  let p16 := configuredWorkerPrefix merge
  let s17 := afterTick (p16.state 16)
  let p17 := Contracts.Proofs.R12b2.appendNative p16 .daemon (.fleet .tick) s17
    (tick _ rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  let s18 := { s17 with native := { s17.native with workers := { s17.native.workers with
    due := put s17.native.workers.due (7, 0) (some key) } } }
  let p18 := Contracts.Proofs.R12b2.appendNative p17 .daemon (.workerClock (.due 7 0)) s18
    (by
      change RuleRunner.Step Original s17 .daemon (.workerClock (.due 7 0)) s18
      exact .workerClock s17 limits rfl (.due _ _ 7 key 0 rfl rfl (Nat.le_refl 1) rfl) (by intro _ h; cases h))
    (by exact Or.inr (Or.inl True.intro))
  let s19 := owedWorker s18
  let p19 := Contracts.Proofs.R12b2.appendNative p18 .dispatch (.workerDueSource (.commit 7 0 10)) s19
    (by
      change RuleRunner.Step Original s18 .dispatch (.workerDueSource (.commit 7 0 10)) s19
      exact .workerDueSource s18 (.commit _ _ 7 0 10 key rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩
        (by intro _ h; cases h) rfl rfl rfl) (by intro _ h; cases h))
    (by exact Or.inr (Or.inl True.intro))
  let s20 := afterTick s19
  let p20 := Contracts.Proofs.R12b2.appendNative p19 .daemon (.fleet .tick) s20
    (tick s19 rfl rfl rfl rfl) (by exact Or.inr (Or.inl True.intro))
  let s21 := nudgeWorkerOwner s20
  let p21 := Contracts.Proofs.R12b2.appendNative p20 .daemon (.fleet nudge) s21
    (ownerNudge s20 rfl rfl rfl rfl ⟨rfl, rfl⟩
      ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨⟨_, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩
      (by rintro ⟨_, _, _, missing, _⟩; cases missing) rfl rfl rfl rfl)
    (by exact Or.inr (Or.inl True.intro))
  let s22 := keepWorker s21
  let p22 := Contracts.Proofs.R12b2.appendNative p21 .dispatch (.workerClock (.retain 10 retained)) s22
    (by
      change RuleRunner.Step Original s21 .dispatch (.workerClock (.retain 10 retained)) s22
      exact .workerClock s21 limits rfl
        (.retain _ _ 10 retained owed 2 0 rfl rfl ⟨rfl, rfl⟩ rfl (by decide) rfl rfl rfl
          (by decide : 2 < 4) rfl) (by intro _ h; cases h))
    (by exact Or.inr (Or.inl True.intro))
  Contracts.Proofs.R12b2.appendNative p22 .daemon (.fleet .tick) (afterTick s22)
    (tick s22 rfl rfl rfl rfl) (by exact Or.inr (Or.inl True.intro))

theorem retainedWorkerAtCut (merge : OpaqueMerge.State) :
    let p := retentionCutPrefix merge
    p.event 21 = .workerClock (.retain 10 retained) ∧
    (world (p.state 23)).dispatch.obligations 10 = some owed ∧
    (p.state 23).native.workers.retained (10, 2) = some retained ∧
    (p.state 23).native.spent 7 = 3 := ⟨rfl, rfl, rfl, rfl⟩

private def repeatRules : Rules := { fleet := .renudgesAfterRetention }

private def repeatNudge (s : RuleRunner.State) : RuleRunner.State :=
  let without := Audit.withNudgeCleared s.fleet 10
  let moved := NativeTiming.mapDaemon without fun d => { d with nudged := put d.nudged 10 (some 3) }
  { s with fleet := moved, native := s.native.captureFleet s.fleet nudge moved }

private theorem priorNudgeAbsent {f t : TimedFleet.State} {p} (move : TimedFleet.Step f p nudge t) :
    (NativeDuties.world f).daemon.nudged 10 = none := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  cases ‹Engine.V6.Move _ _ _ _›
  assumption

private theorem originalCannotRepeat {s t : RuleRunner.State} {p}
    (move : RuleRunner.Step Original s p (.fleet nudge) t) :
    (world s).daemon.nudged 10 = none := by
  cases move with
  | fleet actual _ _ _ _ _ _ => exact priorNudgeAbsent (Audit.originalStep actual)
  | admission actual _ _ _ _ _ _ => cases actual <;> first | exact priorNudgeAbsent (by assumption) | contradiction
  | parent actual _ _ _ _ _ => cases actual <;> first | exact priorNudgeAbsent (by assumption) | contradiction

/-- At the concrete configured retention cut, the unchanged runner cannot
send the same nudge again. The selected rule takes a real second nudge
without creating another obligation or ending the retained worker. -/
theorem retainedCutRepeatsOnlyUnderFault (merge : OpaqueMerge.State) :
    let s := (retentionCutPrefix merge).state 23
    (∀ p t, ¬ RuleRunner.Step Original s p (.fleet nudge) t) ∧
    RuleRunner.Step repeatRules s .daemon (.fleet nudge) (repeatNudge s) ∧
    (world (repeatNudge s)).dispatch.obligations 10 = some owed ∧
    (world (repeatNudge s)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by
  let s := (retentionCutPrefix merge).state 23
  let f := Audit.withNudgeCleared s.fleet 10
  let next := (repeatNudge s).fleet
  have actual : TimedFleet.Step f .daemon nudge next :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 10 3 owed 3 rfl rfl (Nat.le_succ 2) rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : repeatRules.permitsDrainFleet s nudge next := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have native : repeatRules.permitsNativeFleet s nudge next :=
    ⟨trivial, ⟨owed, 3, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩,
      ⟨⟨_, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩, rfl,
      (by rintro ⟨_, _, _, missing, _⟩; cases missing),
      Or.inr ⟨owed, retained, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩,
        rfl, (by decide : 3 < 4)⟩⟩
  refine ⟨?_, .fleet _ (.renudgesAfterRetention _ _ 10 2 rfl rfl (Nat.lt_succ_self 2) actual rfl)
    (by intro _ h; cases h) rfl trivial (Or.inl rfl) native drain, rfl, rfl⟩
  intro part t step
  have absent : (some 2 : Option Nat) = none := originalCannotRepeat step
  cases absent

private theorem repeatNativeGuard {s : RuleRunner.State} {f : TimedFleet.State} {e : TimedFleet.Event}
    (configured : s.native.limits = some limits)
    (once : ∀ id, e = .base (.engine (.engine (.nudgeArchitect id))) → (world s).daemon.nudged id = none)
    (native : Original.permitsNativeFleet s e f) : repeatRules.permitsNativeFleet s e f := by
  unfold RuleRunner.Rules.permitsNativeFleet at native ⊢
  rw [configured] at native ⊢
  refine ⟨?_, ?_⟩
  · unfold RuleRunner.Rules.allowsNormal at *
    cases input : s.native.pendingInput with
    | none => trivial
    | some e =>
      obtain impossible := native.1
      rw [input] at impossible
      cases e <;> cases impossible
  · have guard := native.2
    cases e <;> try
      (simp [Original, repeatRules, RuleRunner.Rules.permitsCompetingStart, RuleRunner.Rules.permitsEpoch,
        RuleRunner.Rules.authorizesStartAction, RuleRunner.Rules.permitsReleaseBegin] at guard ⊢ <;> exact guard)
    case base action =>
      cases action <;> try exact guard
      case work action => cases action <;> exact guard
      case admission action => cases action <;> exact guard
      case engine action =>
        cases action <;> try exact guard
        case engine event =>
          cases event <;> try exact guard
          case nudgeArchitect id => exact ⟨guard.1, guard.2.1, guard.2.2.1, Or.inl (once id rfl)⟩

private theorem repeatFleetStep {s t : RuleRunner.State} {part e}
    (configured : s.native.limits = some limits)
    (once : ∀ id, e = .base (.engine (.engine (.nudgeArchitect id))) → (world s).daemon.nudged id = none)
    (move : RuleRunner.Step Original s part (.fleet e) t) : RuleRunner.Step repeatRules s part (.fleet e) t := by
  cases move with
  | fleet actual mode gap allowed parent native drain =>
    exact .fleet _ (.native (Audit.originalStep actual)) mode gap allowed parent (repeatNativeGuard configured once native) drain
  | admission actual mode gap allowed parent native drain =>
    exact .admission _ actual mode gap allowed parent (repeatNativeGuard configured once native) drain
  | parent actual mode gap allowed native drain =>
    exact .parent _ actual mode gap allowed (repeatNativeGuard configured once native) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem repeatEligibility {s t : RuleRunner.State} {p verdict}
    (move : RuleRunner.Step Original s p (.eligibility verdict) t) :
    RuleRunner.Step repeatRules s p (.eligibility verdict) t := by
  cases move
  expose_names
  exact .eligibility _ _ authorized (.native (Audit.originalStep publish)) payload applied keepsMode drain

private theorem repeatReady {s t : RuleRunner.State} {p id}
    (move : RuleRunner.Step Original s p (.acceptReady id) t) : RuleRunner.Step repeatRules s p (.acceptReady id) t := by
  cases move
  expose_names
  have keep : repeatRules.authorizesReady s ticket := by
    refine ⟨Or.inl (current.1.resolve_right (fun h => by cases h.1)), current.2⟩
  exact .acceptReady _ _ _ _ buffered pending sent keep timely receives keepsMode drain

private theorem repeatChoice {s t : RuleRunner.State} {p k id}
    (edge : RuleRunner.Step Original s p (.openChoice k id) t) : RuleRunner.Step repeatRules s p (.openChoice k id) t := by
  cases edge
  exact .openChoice _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)

private theorem repeatDue {s t : RuleRunner.State} {p id since}
    (edge : RuleRunner.Step Original s p (.workerClock (.due id since)) t) :
    RuleRunner.Step repeatRules s p (.workerClock (.due id since)) t := by
  cases edge
  exact .workerClock _ _ (by assumption) (by assumption) (by assumption)

private theorem repeatRetain {s t : RuleRunner.State} {p owed record}
    (edge : RuleRunner.Step Original s p (.workerClock (.retain owed record)) t) :
    RuleRunner.Step repeatRules s p (.workerClock (.retain owed record)) t := by
  cases edge
  exact .workerClock _ _ (by assumption) (by assumption) (by assumption)

private theorem repeatSource {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p (.workerDueSource e) t) : RuleRunner.Step repeatRules s p (.workerDueSource e) t := by
  cases edge
  exact .workerDueSource _ (by assumption) (by assumption)

private theorem repeatIngress {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p (.ingress e) t) : RuleRunner.Step repeatRules s p (.ingress e) t := by
  cases edge
  exact .ingress _ _ (by assumption)

set_option maxHeartbeats 1200000 in
private theorem replayRetentionStep (merge : OpaqueMerge.State) (n : Nat) (early : n < 23) :
    let p := retentionCutPrefix merge
    RuleRunner.Step repeatRules (p.state n) (p.owner n) (p.event n) (p.state (n + 1)) := by
  let p := retentionCutPrefix merge
  have sender : p.senderEvent n = none := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
  have committed := p.valid n early
  rw [sender] at committed
  have edge := committed.1
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first
    | exact repeatFleetStep rfl (fun _ selected => by cases selected <;> rfl) edge
    | exact repeatEligibility edge
    | exact repeatReady edge
    | exact repeatIngress edge
    | exact repeatChoice edge
    | exact repeatDue edge
    | exact repeatRetain edge
    | exact repeatSource edge
    | omega

private theorem repeatUrgency {s : RuleRunner.State} {e : RuleRunner.Event}
    (original : RuleRunner.NativeUrgency.permits Original s e) :
    RuleRunner.NativeUrgency.permits repeatRules s e := by
  change s.native.limits = none ∨ Original.allowsNormal s.native ∨
    (∃ input, s.native.pendingInput = some input ∧ RuleRunner.NativeUrgency.handles input e) at original
  change s.native.limits = none ∨ repeatRules.allowsNormal s.native ∨
    (∃ input, s.native.pendingInput = some input ∧ RuleRunner.NativeUrgency.handles input e)
  rcases original with missing | normal | handled
  · exact Or.inl missing
  · refine Or.inr (Or.inl ?_)
    unfold RuleRunner.Rules.allowsNormal at *
    cases waiting : s.native.pendingInput with
    | none => trivial
    | some input =>
      rw [waiting] at normal
      cases input <;> cases normal
  · exact Or.inr (Or.inr handled)

def retentionMutantSharedPrefix (merge : OpaqueMerge.State) : Prefix repeatRules 23 where
  state := (retentionCutPrefix merge).state
  sender := (retentionCutPrefix merge).sender
  owner := (retentionCutPrefix merge).owner
  event := (retentionCutPrefix merge).event
  senderEvent := (retentionCutPrefix merge).senderEvent
  valid n early := by
    let p := retentionCutPrefix merge
    have sender : p.senderEvent n = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
    change ComposedStep repeatRules (p.state n) (p.sender n) (p.owner n) (p.event n)
      (p.senderEvent n) (p.state (n + 1)) (p.sender (n + 1))
    have valid := p.valid n early
    rw [sender] at valid ⊢
    exact ⟨replayRetentionStep merge n early, valid.2.1, repeatUrgency valid.2.2⟩

def retentionMutantPrefix (merge : OpaqueMerge.State) : Prefix repeatRules 24 :=
  let p := retentionMutantSharedPrefix merge
  Contracts.Proofs.R12b2.appendNative p .daemon (.fleet nudge) (repeatNudge (p.state 23))
    (retainedCutRepeatsOnlyUnderFault merge).2.1 (Or.inr (Or.inl trivial))

def retentionOriginalPrefix (merge : OpaqueMerge.State) : Prefix Original 24 :=
  let p := retentionCutPrefix merge
  Contracts.Proofs.R12b2.appendNative p .daemon (.fleet .tick) (afterTick (p.state 23))
    (tick _ rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

def retentionVariant : Bool → Audit.Variant
  | false => .original
  | true => .renudgesAfterRetention

def selectedPrefix (fault : Bool) (merge : OpaqueMerge.State) : Prefix { fleet := retentionVariant fault } 24 :=
  match fault with
  | false => retentionOriginalPrefix merge
  | true => retentionMutantPrefix merge

def selectedEnd (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  (selectedPrefix fault merge).state 24

private theorem submitAfterRetention (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanSubmit (selectedEnd fault merge) (limits := limits) := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private theorem answerAfterRetention (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanAnswer (WorkStop.submitted (selectedEnd fault merge)) (limits := limits) := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

noncomputable def retentionRetiredPrefix (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := retentionVariant fault } 28 :=
  WorkStop.appendStop (retentionVariant fault) (selectedPrefix fault merge)
    (submitAfterRetention fault merge) (answerAfterRetention fault merge)

private theorem freeAfterRetention (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanFree ((retentionRetiredPrefix fault merge).state 28) limits := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩

noncomputable def retentionSettledPrefix (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := retentionVariant fault } 35 :=
  WorkStop.appendExit (retentionVariant fault) (retentionRetiredPrefix fault merge) 21
    (freeAfterRetention fault merge)
    (by cases fault <;> exact ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩)
    (by cases fault <;> rfl)

theorem retentionStateFrame (fault : Bool) (merge : OpaqueMerge.State) {n : Nat} (early : n ≤ 23) :
    (retentionSettledPrefix fault merge).state n = (retentionCutPrefix merge).state n ∧
    (retentionSettledPrefix fault merge).sender n = (retentionCutPrefix merge).sender n := by
  have exit := WorkStop.appendExitFrame (retentionVariant fault) (retentionRetiredPrefix fault merge) 21
    (freeAfterRetention fault merge)
    (by cases fault <;> exact ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩)
    (by cases fault <;> rfl) (Nat.le_trans early (by decide : 23 ≤ 28))
  have stop := WorkStop.appendStopFrame (retentionVariant fault) (selectedPrefix fault merge)
    (submitAfterRetention fault merge) (answerAfterRetention fault merge) (Nat.le_succ_of_le early)
  have prefixState :
      (selectedPrefix fault merge).state n = (retentionCutPrefix merge).state n ∧
      (selectedPrefix fault merge).sender n = (retentionCutPrefix merge).sender n := by
    cases fault <;> exact ⟨ite_eq_left early, ite_eq_left early⟩
  exact ⟨exit.1.trans (stop.1.trans prefixState.1), exit.2.trans (stop.2.trans prefixState.2)⟩

#print axioms retentionStateFrame

#print axioms retentionSettledPrefix

private def takeRetainedDuty (s : RuleRunner.State) : RuleRunner.State :=
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 10, 3) (some key) }
  { s with native := s.native.captureDutyInput next s.native.finalization (.work 10) 3 s.fleet.now }

private theorem takeAtThree (merge : OpaqueMerge.State) :
    let s := (retentionCutPrefix merge).state 23
    RuleRunner.Step Original s .daemon (.dutyInput (.work 10) 3) (takeRetainedDuty s) := by
  let s := (retentionCutPrefix merge).state 23
  exact .dutyInput _ (.deliver (.delivery _ _ _ _ _ key ⟨owed, rfl, rfl, rfl⟩ ⟨_, rfl, rfl, Or.inl rfl⟩
    ⟨rfl, rfl⟩ ⟨rfl, trivial⟩)) (by intro i h; cases h)
    (s.intakeOfReader (.work 10) 3 key (Or.inl ⟨⟨_, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩))

def retentionDeliveredPrefix (merge : OpaqueMerge.State) : Prefix Original 24 :=
  let p := retentionCutPrefix merge
  Contracts.Proofs.R12b2.appendNative p .daemon (.dutyInput (.work 10) 3) (takeRetainedDuty (p.state 23))
    (takeAtThree merge) (Or.inr (Or.inl trivial))

/-- Both arms consume the exact source and deliver it before the budget
boundary. The earlier retained decision does not prevent budget exhaustion. -/
def budgetProbePrefix (merge : OpaqueMerge.State) : Prefix Original 25 :=
  let next := retentionDeliveredPrefix merge
  let s := next.state 24
  Contracts.Proofs.R12b2.appendNative next .daemon (.fleet .tick) (afterTick s)
    (tick s rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

theorem atSpentBudget (merge : OpaqueMerge.State) :
    let s := (budgetProbePrefix merge).state 25
    (world s).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
    s.native.spent 7 = 4 ∧ s.native.limits = some limits := ⟨rfl, rfl, rfl⟩

private def budgetExtraTickPrefix (merge : OpaqueMerge.State) : Prefix Original 26 :=
  let p := budgetProbePrefix merge
  let s := p.state 25
  Contracts.Proofs.R12b2.appendNative p .daemon (.fleet .tick) (afterTick s)
    (tick s rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

def budgetMutantPrefix (merge : OpaqueMerge.State) : Prefix WorkFault.budget.rules 26 :=
  replaySharedWorkPrefix .budget (budgetExtraTickPrefix merge)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first
      | exact .fleet _
      | exact .eligibility _
      | exact .ingress _
      | exact .ready _
      | exact .choice _ _
      | exact .due _ _
      | exact .retain _ _
      | exact .source _
      | exact .dutyInput _ _
      | omega)

private def atExhaustion (s : RuleRunner.State) : RuleRunner.State :=
  { s with fleet := NativeWorker.endAttempt s.fleet 7 key,
           native := { s.native with workers := s.native.workers.recordExhaustion 7 key } }

def budgetOriginalPrefix (merge : OpaqueMerge.State) : Prefix Original 26 :=
  let p := budgetProbePrefix merge
  Contracts.Proofs.R12b2.appendNative p .daemon (.workerClock (.exhaust 7)) (atExhaustion (p.state 25))
    (.workerClock _ limits rfl (.exhaust _ _ 7 key rfl (Nat.le_refl 4)) (by intro i h; cases h))
    (Or.inr (Or.inl trivial))

def budgetVariant : Bool → Audit.Variant
  | false => .original
  | true => .ignoresSpentWorkerBudget

private def budgetBranch (fault : Bool) (merge : OpaqueMerge.State) : Prefix { fleet := budgetVariant fault } 26 :=
  match fault with
  | false => budgetOriginalPrefix merge
  | true => budgetMutantPrefix merge

def budgetReceiptedPrefix (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := budgetVariant fault } 29 :=
  WorkStop.appendReceipt (budgetVariant fault) (budgetBranch fault merge) (.grant 3) (.grant (.committed ⟨0, 2⟩))
    (by intro id h; cases h) (by cases fault <;> intro h <;> cases h) (by cases fault <;> rfl)
    (by cases fault <;> rfl) (by cases fault <;> rfl) (by cases fault <;> rfl) (by cases fault <;> rfl)

theorem budgetSharedState (fault : Bool) (merge : OpaqueMerge.State) {n : Nat} (early : n ≤ 25) :
    (budgetReceiptedPrefix fault merge).state n = (budgetProbePrefix merge).state n ∧
    (budgetReceiptedPrefix fault merge).sender n = (budgetProbePrefix merge).sender n := by
  have receipts := WorkStop.appendReceiptFrame (budgetVariant fault) (budgetBranch fault merge) (.grant 3)
    (.grant (.committed ⟨0, 2⟩)) (by intro id h; cases h) (by cases fault <;> intro h <;> cases h)
    (by cases fault <;> rfl) (by cases fault <;> rfl) (by cases fault <;> rfl)
    (by cases fault <;> rfl) (by cases fault <;> rfl) (Nat.le_succ_of_le early)
  have shared :
      (budgetBranch fault merge).state n = (budgetProbePrefix merge).state n ∧
      (budgetBranch fault merge).sender n = (budgetProbePrefix merge).sender n := by
    cases fault <;> exact ⟨ite_eq_left early, ite_eq_left early⟩
  exact ⟨receipts.1.trans shared.1, receipts.2.trans shared.2⟩

#print axioms budgetSharedState

#print axioms budgetProbePrefix
#print axioms atSpentBudget
#print axioms budgetOriginalPrefix
#print axioms budgetMutantPrefix
#print axioms budgetReceiptedPrefix

#print axioms retentionMutantSharedPrefix
#print axioms retentionMutantPrefix
#print axioms retentionOriginalPrefix

#print axioms retainedCutRepeatsOnlyUnderFault

#print axioms retentionCutPrefix
#print axioms retainedWorkerAtCut

#print axioms configuredWorkerPrefix
#print axioms configuredWorkerIsRunning

end Engine.V7.Proofs.R12b2.RetainedHistory
