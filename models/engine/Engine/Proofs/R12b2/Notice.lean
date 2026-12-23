import Engine.Contracts
import Engine.NativeDrainControls
import Engine.Proofs.R12b2.Violations

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet
open RuleRunner (grantLaunchState grantLaunchStep grantLaunchOwner grantLaunchEvent)

private def parent : EscalationKey := ⟨0, 0⟩
private def child : EscalationKey := ⟨1, 0⟩
private def key : ParentDutyKey := ⟨parent, child, .childOverdue, 0⟩
private def childRow : V3.IssueRow := ⟨.todo, true, ⟨1, 0⟩⟩
private def mutant : Rules := { fleet := .sendsIssueNoticeToController }
private def createChild : Fleet.Action := .engine (.engine (.create 1))
private def eligibleChild : Fleet.Action := .engine (.eligibleChild child)
private def enqueue : Fleet.Action := .engine (.enqueue key)
private def label : RuleRunner.Event := .fleet (.base enqueue)

private def captured (s : RuleRunner.State) (event : TimedFleet.Event)
    (fleet : TimedFleet.State) : RuleRunner.State :=
  { s with fleet, native := s.native.captureFleet s.fleet event fleet }

private def withEngine (s : TimedFleet.State) (e : Fleet.Action) (engine : V7.State) : TimedFleet.State :=
  s.afterBase e { s.fleet with engine }

private def created (s : RuleRunner.State) : TimedFleet.State :=
  let w := world s
  withEngine s.fleet createChild { s.fleet.fleet.engine with world := {
    w with dispatch := w.dispatch.createIssue 1 (some 0) childRow } }

private def eligible (s : RuleRunner.State) : TimedFleet.State :=
  withEngine s.fleet eligibleChild { s.fleet.fleet.engine with
    eligibleSince := put s.fleet.fleet.engine.eligibleSince child (some 0) }

private def queued (s : RuleRunner.State) : TimedFleet.State :=
  withEngine s.fleet enqueue { s.fleet.fleet.engine with
    pending := put s.fleet.fleet.engine.pending key (some ⟨1, 2⟩) }

private def misrouted (s : RuleRunner.State) : TimedFleet.State :=
  let w := world s
  { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := {
    w with daemon := { w.daemon with exhausted := key.child :: w.daemon.exhausted } } } } }

private def afterCreate (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 4
  captured s (.base createChild) (created s)

private def afterEligible (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := afterCreate merge
  captured s (.base eligibleChild) (eligible s)

private def cut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := afterEligible merge
  captured s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem core {s : TimedFleet.State} {p e engine}
    (move : V7.Step s.fleet.engine p e engine) (allowed : Fleet.allowCore e) (gate : s.fleet.engineGate e)
    (regular : TimedFleet.regular (.engine e)) (guard : s.baseGuard (.engine e)) :
    TimedFleet.Step s p (.base (.engine e)) (withEngine s (.engine e) engine) :=
  .base _ _ _ _ (.engine _ _ _ _ move allowed gate) regular guard

private theorem enqueueDue (merge : OpaqueMerge.State) : NativeTiming.parentDue {} (cut merge).fleet key := by
  have notHeld : key.child.issue ∉ (cut merge).fleet.fleet.engine.world.daemon.slots := by
    change 1 ∉ ([0] : List IssueId)
    decide
  exact ⟨⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => notHeld⟩,
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, Or.inl rfl, ⟨0, rfl, Nat.le_refl 1⟩⟩

private theorem createPrefix (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantLaunchState merge 4) .dispatch (.fleet (.base createChild)) (afterCreate merge) := by
  let s := grantLaunchState merge 4
  have move : TimedFleet.Step s.fleet .dispatch (.base createChild) (created s) :=
    core (.engine _ _ _ _ (.create _ 1 (some 0) childRow rfl rfl) rfl) trivial trivial trivial trivial
  have drain : Original.permitsDrainFleet s (.base createChild) (created s) := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases same : i = 1
      · subst i; cases found
      · refine ⟨x, ?_, rfl, rfl⟩
        change put (world s).dispatch.issues 1 (some { row := childRow }) i = some x
        rw [put, ite_eq_right same]
        exact found
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet s (.native move) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem eligiblePrefix (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (afterCreate merge) .daemon (.fleet (.base eligibleChild)) (afterEligible merge) := by
  let s := afterCreate merge
  have move : TimedFleet.Step s.fleet .daemon (.base eligibleChild) (eligible s) :=
    core (.eligibleChild _ child 0 _ rfl rfl rfl rfl rfl) trivial trivial trivial trivial
  have drain : Original.permitsDrainFleet s (.base eligibleChild) (eligible s) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet s (.native move) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem tickPrefix (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (afterEligible merge) .daemon (.fleet .tick) (cut merge) := by
  let s := afterEligible merge
  have drain : Original.permitsDrainFleet s .tick { s.fleet with now := s.fleet.now + 1 } := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet s (.native (.tick _)) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem launchPrefix (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 4) :
    RuleRunner.Path Original (grantLaunchState merge 0) (grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (grantLaunchStep merge n (by omega))

private theorem retagFleet {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t)
    (sameGuard : ∀ next, Original.permitsNativeFleet s e next → mutant.permitsNativeFleet s e next) :
    RuleRunner.Step mutant s p (.fleet e) t := by
  cases move with
  | fleet actual mode gap permits parent native drain =>
    exact .fleet _ (.native (Audit.originalStep actual)) mode gap permits parent (sameGuard _ native) drain
  | admission actual mode gap permits parent native drain =>
    exact .admission _ actual mode gap permits parent (sameGuard _ native) drain
  | parent actual mode gap permits native drain =>
    exact .parent _ actual mode gap permits (sameGuard _ native) drain
  | dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem retagVerdict {s t : RuleRunner.State} {p verdict}
    (move : RuleRunner.Step Original s p (.eligibility verdict) t) :
    RuleRunner.Step mutant s p (.eligibility verdict) t := by
  cases move
  expose_names
  exact .eligibility _ _ authorized (.native (Audit.originalStep publish)) payload applied keepsMode drain

private theorem faultyLaunch (merge : OpaqueMerge.State) (n : Nat) (within : n < 4) :
    RuleRunner.Step mutant (grantLaunchState merge n) (RuleRunner.grantLaunchOwner n)
      (grantLaunchEvent n) (grantLaunchState merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | n
  · exact retagFleet (grantLaunchStep merge 0 (by decide)) (fun _ h => h)
  · exact retagVerdict (grantLaunchStep merge 1 (by decide))
  · exact retagFleet (grantLaunchStep merge 2 (by decide)) (fun _ h => h)
  · exact retagFleet (grantLaunchStep merge 3 (by decide)) (fun _ h => h)
  · omega

private theorem faultyPrefix (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 4) :
    RuleRunner.Path mutant (grantLaunchState merge 0) (grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (faultyLaunch merge n (by omega))

private theorem fork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (cut merge) .daemon label (captured (cut merge) (.base enqueue) (queued (cut merge))) ∧
    RuleRunner.Step mutant (cut merge) .daemon label (captured (cut merge) (.base enqueue) (misrouted (cut merge))) := by
  let s := cut merge
  have due := enqueueDue merge
  have move : TimedFleet.Step s.fleet .daemon (.base enqueue) (queued s) :=
    core (.overdueChild _ key 0 1 1 2 rfl due.1 rfl
      (by change 1 ∉ ([0] : List IssueId); decide) (Nat.le_refl 1) (Or.inl rfl) rfl)
      trivial trivial trivial trivial
  have goodDrain : Original.permitsDrainFleet s (.base enqueue) (queued s) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have badDrain : mutant.permitsDrainFleet s (.base enqueue) (misrouted s) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have goodEnvelope : NativeTiming.parentEnvelope s.fleet (queued s) key {} := by
    intro entry _ after
    have eq : (⟨1, 2⟩ : ParentDuty) = entry := Option.some.inj after
    subst entry
    exact ⟨due, rfl, rfl⟩
  have badEnvelope : NativeTiming.parentEnvelope s.fleet (misrouted s) key {} := by
    intro entry before after
    change s.fleet.fleet.engine.pending key = some entry at after
    rw [before] at after
    cases after
  exact ⟨.fleet s (.native move) (by intro i h; cases h) rfl trivial (Or.inl rfl)
      ⟨trivial, goodEnvelope⟩ goodDrain,
    .fleet s (.sendsIssueNoticeToController _ _ key rfl move) (by intro i h; cases h) rfl trivial (Or.inl rfl)
      ⟨trivial, badEnvelope⟩ badDrain⟩

/-- Both configured profiles reach the same cut from empty boot. The fault
sends the child keyed notice to the controller instead of writing
an outbox entry addressed to the parent architect. This is a finite prefix. -/
theorem bootedNoticeFork (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State, ∃ duty : ParentDutyKey,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      RuleRunner.Path mutant (grantLaunchState merge 0) before ∧
      some ({} : NativeTiming.Limits) = before.native.limits ∧
      NativeTiming.parentDue {} before.fleet duty ∧
      RuleRunner.Step Original before .daemon (.fleet (.base (.engine (.enqueue duty)))) good ∧
      RuleRunner.Step mutant before .daemon (.fleet (.base (.engine (.enqueue duty)))) bad ∧
      (fleet before).engine.pending duty = none ∧ (fleet good).engine.pending duty = some ⟨1, 2⟩ ∧
      (fleet bad).engine.pending duty = none ∧
      (world bad).daemon.exhausted = duty.child :: (world before).daemon.exhausted := by
  refine ⟨cut merge, _, _, key, ?_, ?_, rfl, enqueueDue merge, (fork merge).1, (fork merge).2, rfl, rfl, rfl, rfl⟩
  · exact .next (.next (.next (launchPrefix merge 4 (by decide)) (createPrefix merge)) (eligiblePrefix merge))
      (tickPrefix merge)
  · exact .next (.next (.next (faultyPrefix merge 4 (by decide)) (retagFleet (createPrefix merge) (fun _ h => h)))
      (retagFleet (eligiblePrefix merge) (fun _ h => h))) (retagFleet (tickPrefix merge) (fun _ h => h))

/-- Indexed observations through the notice. Only state 8 is allowed to
differ: both executions start from the same empty boot and use the same inputs. -/
def noticeState (fault : Bool) (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => grantLaunchState merge 0
  | 1 => grantLaunchState merge 1
  | 2 => grantLaunchState merge 2
  | 3 => grantLaunchState merge 3
  | 4 => grantLaunchState merge 4
  | 5 => afterCreate merge
  | 6 => afterEligible merge
  | 7 => cut merge
  | _ => captured (cut merge) (.base enqueue) (if fault then misrouted (cut merge) else queued (cut merge))

def noticeEvent : Nat → RuleRunner.Event
  | 0 => grantLaunchEvent 0
  | 1 => grantLaunchEvent 1
  | 2 => grantLaunchEvent 2
  | 3 => grantLaunchEvent 3
  | 4 => .fleet (.base createChild)
  | 5 => .fleet (.base eligibleChild)
  | 6 => .fleet .tick
  | _ => label

def noticeOwner : Nat → Part
  | 0 | 1 | 3 | 4 => .dispatch
  | _ => .daemon

def noticeInput : InputTrace where
  script
    | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
    | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
    | 2 => some (.dispatch (.base createChild))
    | _ => none
  arrival
    | 0 => some 0
    | 1 => some 1
    | 4 => some 2
    | _ => none
  limits := {}

theorem noticePrefix (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 7) :
    ComposedStep Original (noticeState false merge n) {} (noticeOwner n) (noticeEvent n) none
      (noticeState false merge (n + 1)) {} ∧
    ComposedStep mutant (noticeState true merge n) {} (noticeOwner n) (noticeEvent n) none
      (noticeState true merge (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact ⟨⟨grantLaunchStep merge 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩,
      ⟨faultyLaunch merge 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨grantLaunchStep merge 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩,
      ⟨faultyLaunch merge 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨grantLaunchStep merge 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩,
      ⟨faultyLaunch merge 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨grantLaunchStep merge 3 (by decide), rfl, Or.inr (Or.inl trivial)⟩,
      ⟨faultyLaunch merge 3 (by decide), rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨createPrefix merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨retagFleet (createPrefix merge) (fun _ h => h), rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨eligiblePrefix merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨retagFleet (eligiblePrefix merge) (fun _ h => h), rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨tickPrefix merge, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨retagFleet (tickPrefix merge) (fun _ h => h), rfl, Or.inr (Or.inl trivial)⟩⟩
  · exact ⟨⟨(fork merge).1, rfl, Or.inr (Or.inl trivial)⟩,
      ⟨(fork merge).2, rfl, Or.inr (Or.inl trivial)⟩⟩
  · omega

theorem noticePrefixAgrees (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 7) :
    noticeState false merge n = noticeState true merge n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega

theorem noticePrefixInput (n : Nat) (within : n ≤ 7) :
    (∀ entry, nativeInputAt (noticeEvent n) = some entry → noticeInput.at n = some entry) ∧
    (∀ entry, entry.isNativeIntake → noticeInput.at n = some entry → nativeInputAt (noticeEvent n) = some entry) ∧
    (∀ event, noticeOwner n = .dispatch → timedEvent (noticeEvent n) = some event →
      DispatchCommand event → noticeInput.at n = some (.dispatch event)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro entry read
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases read <;> rfl
  · intro entry typed read
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases read <;> first | rfl | cases typed
  · intro event owner read command
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> try cases owner
    all_goals cases read <;> first | rfl | cases command

theorem noticeForkRefutesRoute (merge : OpaqueMerge.State)
    (good : Runner Original) (bad : Runner mutant) (a b : InputTrace)
    (goodPrefix : ∀ n ≤ 8, good.state n = noticeState false merge n)
    (badPrefix : ∀ n ≤ 8, bad.state n = noticeState true merge n)
    (goodEvent : good.event 7 = noticeEvent 7) (badEvent : bad.event 7 = noticeEvent 7) :
    ∃ duty, ParentDue (good.state 7) (project good a) duty ∧ ParentDue (bad.state 7) (project bad b) duty ∧
      NoticeAt good 7 duty .agent (some duty.parent.issue) ∧ NoticeAt bad 7 duty .controller none ∧
      ¬ (r9B bad (project bad b) ∧ RouteNotice bad) := by
  have goodLimits : good.limits = {} := by
    unfold Runner.limits
    rw [goodPrefix 0 (by decide)]
    rfl
  have badLimits : bad.limits = {} := by
    unfold Runner.limits
    rw [badPrefix 0 (by decide)]
    rfl
  have wrongNotice : NoticeAt bad 7 key .controller none := by
    refine ⟨congrArg timedEvent badEvent, ?_⟩
    change (Part.controller = .agent ∧ _) ∨
      (Part.controller = .controller ∧ none = (none : Option IssueId) ∧
        (world (bad.state 8)).daemon.exhausted = key.child :: (world (bad.state 7)).daemon.exhausted)
    exact Or.inr ⟨rfl, rfl, by rw [badPrefix 7 (by decide), badPrefix 8 (by decide)]; rfl⟩
  refine ⟨key, ?_, ?_, ?_, ?_, ?_⟩
  · change NativeTiming.parentDue good.limits (good.state 7).fleet key
    rw [goodLimits, goodPrefix 7 (by decide)]
    exact enqueueDue merge
  · change NativeTiming.parentDue bad.limits (bad.state 7).fleet key
    rw [badLimits, badPrefix 7 (by decide)]
    exact enqueueDue merge
  · refine ⟨congrArg timedEvent goodEvent, ?_⟩
    change (_ ∧ _ ∧ (fleet (good.state 7)).engine.pending key = none ∧
      (fleet (good.state 8)).engine.pending key ≠ none) ∨ _
    exact Or.inl ⟨rfl, rfl, by rw [goodPrefix 7 (by decide)]; rfl,
      by rw [goodPrefix 8 (by decide)]; intro same; cases same⟩
  · exact wrongNotice
  · exact misroutedNoticeRefutesRule wrongNotice

#print axioms bootedNoticeFork
#print axioms noticePrefix
#print axioms noticePrefixAgrees
#print axioms noticePrefixInput
#print axioms noticeForkRefutesRoute

end Engine.V7.Proofs.R12b2
