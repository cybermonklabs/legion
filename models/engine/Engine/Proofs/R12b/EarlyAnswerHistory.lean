import Engine.Proofs.R12b.EarlyAnswer
import Engine.Proofs.R12b.ReplayHistory

namespace Engine.V7.Proofs.R12b.EarlyAnswerTrace

open Engine.V6 Contracts TimedFleet ReplayTrace

private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ask : PersonAsk := ⟨key, 0, .issueProgress⟩
private def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
private def stamp : OpaqueModeDrain.Effect := ⟨2, .personAsk, .a2, 0⟩
private def authorEvent : TimedFleet.Event := .base (.engine (.engine (.authorAsk 2 3)))
private def commitEvent : TimedFleet.Event := .base (.engine (.engine (.commitAsk 2)))
private def declareEvent : TimedFleet.Event := .base (.engine (.engine (.declarePersonWait 0 2 3)))
private def registerEvent : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait 0)))

def rules (faulty : Bool) : Rules := if faulty then dropsWakeRules else Original

private def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def authored (merge : OpaqueMerge.State) :=
  let s := configuredArchitect merge
  capture s authorEvent (withWorld s { (world s) with agents := { (world s).agents with
    personAskIntents := put (world s).agents.personAskIntents 2 (some ask) } })

private def committed (merge : OpaqueMerge.State) :=
  let s := authored merge
  capture s commitEvent (withWorld s { (world s) with dispatch := { (world s).dispatch with
    personAsks := put (world s).dispatch.personAsks 2 (some ask) } })

private def declared (merge : OpaqueMerge.State) :=
  let s := committed merge
  capture s declareEvent (withWorld s { (world s) with agents := { (world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents 0 (some 2) } })

def early (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := declared merge
  let t := NativeDuties.recordAnswer s.fleet 2 4 ask
  { s with fleet := t, native := { s.native with
    duties := s.native.duties.markSource (.answer 2) key 4
    choice := s.native.captureChoice s.fleet t } }

def registered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := early merge
  capture s registerEvent (withWorld s { (world s) with daemon := { (world s).daemon with
    personWaits := put (world s).daemon.personWaits 0 (some 2) } })

private theorem originalSlot (merge : OpaqueMerge.State) :
    (fleet (configuredArchitect merge)).hasAdmittedSlot key :=
  ⟨reservation, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

private theorem modeUnattached {s : RuleRunner.State} (free : s.modeIssue = none) {f : TimedFleet.State} :
    s.keepsMode f := by
  intro i attached
  rw [free] at attached
  cases attached

private theorem liftFleet (faulty : Bool) {s : RuleRunner.State} {p e t}
    (move : TimedFleet.Step s.fleet p e t) (mode : s.modeIssue = none) (gap : s.gap = none)
    (ordinary : (rules faulty).permitsFleetEvent s e)
    (parent : ParentCapacityControls.Variant.original.keeps e)
    (native : (rules faulty).permitsNativeFleet s e t)
    (drain : s.native.drain.permitsFleet s.fleet e t .original) :
    RuleRunner.Step (rules faulty) s p (.fleet e) (capture s e t) := by
  have configured : (rules faulty).permitsDrainFleet s e t := by
    cases limits : s.native.limits with
    | none => simp only [RuleRunner.Rules.permitsDrainFleet, limits]
    | some bound =>
      simp only [RuleRunner.Rules.permitsDrainFleet, limits]
      cases faulty <;> exact drain
  cases faulty <;> exact .fleet s (.native move)
    (RuleRunner.State.keepsModeAtOfKeepsMode (modeUnattached mode)) gap ordinary parent native configured

private theorem stable {s : RuleRunner.State} {t : TimedFleet.State}
    (same : (NativeDrain.world t).dispatch.issues = (world s).dispatch.issues) :
    ∀ i x, (world s).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless :=
  fun i x found => ⟨x, (congrFun same i).trans found, rfl, rfl⟩

private theorem author (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (configuredArchitect merge) .agent (.fleet authorEvent) (authored merge) := by
  let s := configuredArchitect merge
  let t := (authored merge).fleet
  have move : TimedFleet.Step s.fleet .agent authorEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ 2 0 3 ask issue rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
        trivial trivial) trivial trivial
  apply liftFleet faulty move rfl rfl trivial (Or.inl rfl)
  · cases faulty <;> exact ⟨trivial, ask, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩,
      originalSlot merge, ⟨rfl, rfl⟩, Or.inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  · refine ⟨stable rfl, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      by_cases hi : i = 0 <;> by_cases hd : id = 2
      · subst i; subst id
        have exact : stamp = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
      all_goals
        change (if (decide (2 = id ∧ (none : Option PersonAsk) = none) &&
          ((put (fun _ => none) 2 (some ask) id).any (fun a => decide (a.key.issue = i))))
          then _ else none) = some effect at captured
        simp [hi, hd, Ne.symm, put, ask, key] at captured
    · rintro i ⟨kind, id⟩ captured
      cases kind <;> cases captured

private theorem commit (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (authored merge) .dispatch (.fleet commitEvent) (committed merge) := by
  let s := authored merge
  let t := (committed merge).fleet
  have move : TimedFleet.Step s.fleet .dispatch commitEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.commitAsk _ 2 ask issue rfl rfl rfl rfl) rfl) trivial trivial) trivial trivial
  apply liftFleet faulty move rfl rfl trivial (Or.inl rfl)
  · cases faulty <;> exact ⟨trivial, trivial⟩
  · refine ⟨stable rfl, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ captured
      cases kind <;> try cases captured
      by_cases hi : i = 0 <;> by_cases hd : id = 2
      · subst i; subst id
        refine ⟨?_, fun _ => rfl⟩
        intro effect present
        have exact : stamp = effect := Option.some.inj present
        subst effect
        exact ⟨issue, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
      all_goals
        change (decide (2 = id ∧ (none : Option PersonAsk) = none) &&
          ((put (fun _ => none) 2 (some ask) id).any (fun a => decide (a.key.issue = i)))) = true at captured
        simp [hi, hd, Ne.symm, put, ask, key] at captured

private theorem declare (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (committed merge) .agent (.fleet declareEvent) (declared merge) := by
  let s := committed merge
  let t := (declared merge).fleet
  have move : TimedFleet.Step s.fleet .agent declareEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ 2 0 3 ask issue rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
        trivial trivial) trivial trivial
  apply liftFleet faulty move rfl rfl trivial (Or.inl rfl)
  · cases faulty <;> exact ⟨trivial, ask, rfl, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩,
      originalSlot merge, ⟨rfl, rfl⟩, Or.inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  · refine ⟨stable rfl, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ captured
      cases kind <;> cases captured

private theorem answer (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (declared merge) .dispatch (.duties (.answer 2 4)) (early merge) :=
  .duties _ trivial (.answer _ _ _ 2 4 ask rfl rfl ⟨rfl, rfl⟩) (modeUnattached rfl)

private theorem register (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (early merge) .daemon (.fleet registerEvent) (registered merge) := by
  let s := early merge
  let t := (registered merge).fleet
  have move : TimedFleet.Step s.fleet .daemon registerEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.acceptPersonWait _ 0 2 rfl rfl) rfl) trivial trivial) trivial trivial
  apply liftFleet faulty move rfl rfl trivial (Or.inl rfl)
  · cases faulty <;> exact ⟨trivial, 2, ask, rfl, rfl, rfl, rfl,
      ⟨issue, rfl, rfl, Or.inl rfl⟩, originalSlot merge⟩
  · refine ⟨stable rfl, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ captured
      cases kind <;> cases captured

def sample (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => configuredArchitect merge
  | 1 => authored merge
  | 2 => committed merge
  | 3 => declared merge
  | 4 => early merge
  | _ => registered merge

def owner : Nat → Part
  | 0 | 2 => .agent
  | 1 | 3 => .dispatch
  | _ => .daemon

def event : Nat → RuleRunner.Event
  | 0 => .fleet authorEvent
  | 1 => .fleet commitEvent
  | 2 => .fleet declareEvent
  | 3 => .duties (.answer 2 4)
  | _ => .fleet registerEvent

theorem authoredAskStep (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (h : n < 5) :
    RuleRunner.Step (rules faulty) (sample merge n) (owner n) (event n) (sample merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | later
  · exact author merge faulty
  · exact commit merge faulty
  · exact declare merge faulty
  · exact answer merge faulty
  · exact register merge faulty
  · omega

#print axioms authoredAskStep

/-- The architect authors the ask, Dispatch commits it, and the recipient's
answer is sampled after the architect declares the wait but before the
Daemon registers it. Both policies execute the same five authority edges. -/
theorem authoredAnswerBeforeRegistration (merge : OpaqueMerge.State) (faulty : Bool) :
    ∃ a b c,
      RuleRunner.Step (rules faulty) (configuredArchitect merge) .agent (.fleet authorEvent) a ∧
      RuleRunner.Step (rules faulty) a .dispatch (.fleet commitEvent) b ∧
      RuleRunner.Step (rules faulty) b .agent (.fleet declareEvent) c ∧
      RuleRunner.Step (rules faulty) c .dispatch (.duties (.answer 2 4)) (early merge) ∧
      (world (early merge)).dispatch.personAnswers 2 = some () ∧
      (world (early merge)).agents.personWaitIntents 0 = some 2 ∧
      (world (early merge)).daemon.personWaits 0 = none ∧
      RuleRunner.Step (rules faulty) (early merge) .daemon (.fleet registerEvent) (registered merge) ∧
      CurrentWait (registered merge) key 2 ∧
      (world (registered merge)).dispatch.personAnswers 2 = some () ∧
      (fleet (registered merge)).hasAdmittedSlot key := by
  exact ⟨_, _, _, author merge faulty, commit merge faulty, declare merge faulty, answer merge faulty,
    rfl, rfl, rfl, register merge faulty, ⟨ask, rfl, rfl, rfl, rfl, rfl, issue, rfl, rfl, Or.inl rfl⟩,
    rfl, originalSlot merge⟩

theorem authoredEarlyAnswerWakeFork (merge : OpaqueMerge.State) :
    ∃ good bad,
      RuleRunner.Step Original (registered merge) .daemon
        (.fleet (.base (.engine (.engine (.wakePersonWait 0))))) good ∧
      RuleRunner.Step dropsWakeRules (registered merge) .daemon
        (.fleet (.base (.engine (.engine (.wakePersonWait 0))))) bad ∧
      (world good).daemon.personWaits 0 = none ∧ (fleet good).hasAdmittedSlot key ∧
      (world bad).daemon.personWaits 0 = some 2 ∧ (fleet bad).hasAdmittedSlot key := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, wait, answered, held⟩ := authoredAnswerBeforeRegistration merge false
  exact answeredWaitWakeFork (registered merge) key 2 wait answered held rfl rfl rfl
    ⟨issue, rfl, rfl, rfl, rfl, rfl⟩

private theorem keepsLaunchFleet {s t : RuleRunner.State} {p e}
    (source : RuleRunner.Step Original s p (.fleet e) t)
    (native : dropsWakeRules.permitsNativeFleet s e t.fleet) :
    RuleRunner.Step dropsWakeRules s p (.fleet e) t := by
  cases source with
  | fleet move mode gap permits parent _ drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap permits parent native drain
  | admission move mode gap permits parent _ drain =>
    exact .admission _ move mode gap permits parent native drain
  | parent move mode gap permits _ drain =>
    exact .parent _ move mode gap permits native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem keepsLaunchVerdict {s t : RuleRunner.State} {p q}
    (source : RuleRunner.Step Original s p (.eligibility q) t) :
    RuleRunner.Step dropsWakeRules s p (.eligibility q) t := by
  cases source
  exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem keepsLaunchIngress {s t : RuleRunner.State} {p id}
    (source : RuleRunner.Step Original s p (.ingress (.ready id)) t) :
    RuleRunner.Step dropsWakeRules s p (.ingress (.ready id)) t := by
  cases source
  exact .ingress _ _ (by assumption)

private theorem keepsLaunchReady {s t : RuleRunner.State} {p id}
    (source : RuleRunner.Step Original s p (.acceptReady id) t) :
    RuleRunner.Step dropsWakeRules s p (.acceptReady id) t := by
  cases source
  expose_names
  have legal := ‹Original.authorizesReady _ _›
  have kept : dropsWakeRules.authorizesReady s ticket :=
    ⟨Or.inl (legal.1.resolve_right (by intro fault; cases fault.1)), legal.2⟩
  exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) kept
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem takesGrantStep (merge : OpaqueMerge.State) (n : Nat) (bound : n < 6) :
    RuleRunner.Step dropsWakeRules (RuleRunner.grantLaunchState merge n) (RuleRunner.grantLaunchOwner n)
      (RuleRunner.grantLaunchEvent n) (RuleRunner.grantLaunchState merge (n + 1)) := by
  have move := RuleRunner.grantLaunchStep merge n bound
  rcases n with _ | _ | _ | _ | _ | _ | later
  · exact keepsLaunchFleet move ⟨trivial, trivial⟩
  · exact keepsLaunchVerdict move
  · exact keepsLaunchFleet move ⟨trivial, trivial⟩
  · exact keepsLaunchFleet move ⟨trivial, trivial⟩
  · apply keepsLaunchFleet move
    exact ⟨trivial, trivial, dropsWakeRules.permitsEpochZero _ _ rfl,
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ absent => by cases absent⟩
  · apply keepsLaunchFleet move
    refine ⟨trivial, trivial, ?_⟩
    intro a found
    have pending : (⟨key, .architect, .pending⟩ : Attempt) = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, dropsWakeRules.permitsEpochZero _ _ rfl⟩
  · omega

private def bootSample (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => RuleRunner.grantLaunchState merge 0
  | 1 => RuleRunner.grantLaunchState merge 1
  | 2 => RuleRunner.grantLaunchState merge 2
  | 3 => RuleRunner.grantLaunchState merge 3
  | 4 => RuleRunner.grantLaunchState merge 4
  | 5 => RuleRunner.grantLaunchState merge 5
  | 6 => RuleRunner.grantLaunchState merge 6
  | 7 => configuredReady merge
  | n + 8 => sample merge n

private def bootOwner : Nat → Part
  | 0 | 1 | 3 => .dispatch
  | n + 8 => owner n
  | _ => .daemon

private def bootEvent : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => RuleRunner.grantLaunchEvent 3
  | 4 => RuleRunner.grantLaunchEvent 4
  | 5 => RuleRunner.grantLaunchEvent 5
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | n + 8 => event n

private theorem earlyBootStep (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (bound : n < 13) :
    RuleRunner.Step (rules faulty) (bootSample merge n) (bootOwner n) (bootEvent n) (bootSample merge (n + 1)) := by
  have grant (i : Nat) (within : i < 6) :
      RuleRunner.Step (rules faulty) (RuleRunner.grantLaunchState merge i) (RuleRunner.grantLaunchOwner i)
        (RuleRunner.grantLaunchEvent i) (RuleRunner.grantLaunchState merge (i + 1)) := by
    cases faulty
    · exact RuleRunner.grantLaunchStep merge i within
    · exact takesGrantStep merge i within
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact grant 0 (by decide)
  · exact grant 1 (by decide)
  · exact grant 2 (by decide)
  · exact grant 3 (by decide)
  · exact grant 4 (by decide)
  · exact grant 5 (by decide)
  · cases faulty
    · exact (configuredArchitectStarts merge).1
    · exact keepsLaunchIngress (configuredArchitectStarts merge).1
  · cases faulty
    · exact (configuredArchitectStarts merge).2
    · exact keepsLaunchReady (configuredArchitectStarts merge).2
  · exact authoredAskStep merge faulty 0 (by decide)
  · exact authoredAskStep merge faulty 1 (by decide)
  · exact authoredAskStep merge faulty 2 (by decide)
  · exact authoredAskStep merge faulty 3 (by decide)
  · exact authoredAskStep merge faulty 4 (by decide)
  · omega

/-- Both policies start from the same configured empty fleet, sample the
answer at 11, and register the already answered wait at 12. -/
def earlyPrefix (merge : OpaqueMerge.State) (faulty : Bool) : FairContinuation.Prefix (rules faulty) 13 where
  state := bootSample merge
  owner := bootOwner
  event := bootEvent
  sender _ := {}
  senderEvent _ := none
  valid n bound := by
    refine ⟨earlyBootStep merge faulty n bound, rfl, ?_⟩
    cases faulty <;>
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first | exact Or.inr (Or.inl trivial) | exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩) | omega

theorem earlyPrefixSameHistory (merge : OpaqueMerge.State) (n : Nat) :
    (earlyPrefix merge false).state n = (earlyPrefix merge true).state n ∧
      (earlyPrefix merge false).owner n = (earlyPrefix merge true).owner n ∧
      (earlyPrefix merge false).event n = (earlyPrefix merge true).event n := ⟨rfl, rfl, rfl⟩

#print axioms earlyPrefix
#print axioms earlyPrefixSameHistory

private def registeredUnanswered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := declared merge
  capture s registerEvent (withWorld s { (world s) with daemon := { (world s).daemon with
    personWaits := put (world s).daemon.personWaits 0 (some 2) } })

private theorem registerUnanswered (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (declared merge) .daemon (.fleet registerEvent) (registeredUnanswered merge) := by
  let s := declared merge
  let t := (registeredUnanswered merge).fleet
  have move : TimedFleet.Step s.fleet .daemon registerEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.acceptPersonWait _ 0 2 rfl rfl) rfl) trivial trivial) trivial trivial
  apply liftFleet false move rfl rfl trivial (Or.inl rfl)
  · exact ⟨trivial, 2, ask, rfl, rfl, rfl, rfl,
      ⟨issue, rfl, rfl, Or.inl rfl⟩, originalSlot merge⟩
  · refine ⟨stable rfl, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ captured
      cases kind <;> cases captured

private def prematureRules : Rules := { fleet := .releasesSlotOnRegisteredWait }
private def releaseLabel : TimedFleet.Event := .base (.admission (.release reservation.id))

private theorem tickWaiting (merge : OpaqueMerge.State) :
    ∃ t, RuleRunner.Step Original (registeredUnanswered merge) .daemon (.fleet .tick) t ∧
      reservation ∈ (fleet t).occupied := by
  let s := registeredUnanswered merge
  let t : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have move : TimedFleet.Step s.fleet .daemon .tick t := .tick _
  refine ⟨capture s .tick t, ?_, List.mem_cons_self ..⟩
  apply liftFleet false move rfl rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩
  refine ⟨stable rfl, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ captured; cases kind <;> cases captured
  · rintro _ ⟨kind, _⟩ captured; cases kind <;> cases captured

private theorem releasesWaiting (merge : OpaqueMerge.State) :
    ∃ t, RuleRunner.Step prematureRules (registeredUnanswered merge) .daemon (.fleet releaseLabel) t ∧
      (timed t).current key ∧ reservation ∉ (fleet t).occupied := by
  let s := registeredUnanswered merge
  let t := TimedFleet.Audit.releaseRegisteredSlot s.fleet reservation
  have unique : ∀ other ∈ (fleet s).occupied, other.key.issue = reservation.key.issue → other = reservation := by
    intro other held _
    rcases List.mem_cons.mp held with same | absent
    · exact same
    · cases absent
  have actual : TimedFleet.Audit.MoveWith .releasesSlotOnRegisteredWait s.fleet .daemon releaseLabel t :=
    .releasesSlotOnRegisteredWait _ reservation rfl ⟨2, ask, rfl, rfl, rfl, rfl⟩
      ⟨2, ask, rfl, rfl, rfl, rfl⟩ ⟨issue, rfl, rfl, Or.inl rfl⟩
      (List.mem_cons_self ..) (Or.inr ⟨⟨0, 2⟩, rfl⟩) unique
  have drain : prematureRules.permitsDrainFleet s releaseLabel t := by
    refine ⟨stable rfl, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ captured; cases kind <;> cases captured
    · rintro _ ⟨kind, _⟩ captured; cases kind <;> cases captured
  exact ⟨capture s releaseLabel t, .fleet _ actual (modeUnattached rfl) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain, ⟨issue, rfl, rfl, Or.inl rfl⟩, fun absent => by cases absent⟩

private theorem keepsPrematureFleet {s t : RuleRunner.State} {p e}
    (actual : RuleRunner.Step Original s p (.fleet e) t)
    (native : prematureRules.permitsNativeFleet s e t.fleet) :
    RuleRunner.Step prematureRules s p (.fleet e) t := by
  cases actual with
  | fleet move mode gap permits parent _ drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap permits parent native drain
  | admission move mode gap permits parent _ drain =>
    exact .admission _ move mode gap permits parent native drain
  | parent move mode gap permits _ drain =>
    exact .parent _ move mode gap permits native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem prematureRegister (merge : OpaqueMerge.State) :
    RuleRunner.Path prematureRules (configuredArchitect merge) (registeredUnanswered merge) := by
  have authoredEdge := keepsPrematureFleet (author merge false)
    ⟨trivial, ask, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩, originalSlot merge, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  have committedEdge := keepsPrematureFleet (commit merge false) ⟨trivial, trivial⟩
  have declaredEdge := keepsPrematureFleet (declare merge false)
    ⟨trivial, ask, rfl, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩, originalSlot merge, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  have registeredEdge := keepsPrematureFleet (registerUnanswered merge)
    ⟨trivial, 2, ask, rfl, rfl, rfl, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩, originalSlot merge⟩
  exact .next (.next (.next (.next .initial authoredEdge) committedEdge) declaredEdge) registeredEdge

/-- An unanswered, authored wait remains on its current run. The original
retains its admitted reservation while the selected fault removes it. -/
theorem prematureReleaseAtRegisteredWait (merge : OpaqueMerge.State) :
    ∃ s good bad, RuleRunner.Path Original (configuredArchitect merge) s ∧
      RuleRunner.Path prematureRules (configuredArchitect merge) s ∧
      CurrentWait s key 2 ∧ (world s).dispatch.personAnswers 2 = none ∧
      reservation ∈ (fleet s).occupied ∧ (fleet s).grantReplies reservation.id = some (.committed ⟨0, 2⟩) ∧
      RuleRunner.Step Original s .daemon (.fleet .tick) good ∧ reservation ∈ (fleet good).occupied ∧
      RuleRunner.Step prematureRules s .daemon (.fleet releaseLabel) bad ∧
      (timed bad).current key ∧ reservation ∉ (fleet bad).occupied := by
  obtain ⟨good, tick, keeps⟩ := tickWaiting merge
  obtain ⟨bad, release, current, removed⟩ := releasesWaiting merge
  exact ⟨registeredUnanswered merge, good, bad,
    .next (.next (.next (.next .initial (author merge false)) (commit merge false)) (declare merge false))
      (registerUnanswered merge), prematureRegister merge,
    ⟨ask, rfl, rfl, rfl, rfl, rfl, issue, rfl, rfl, Or.inl rfl⟩,
    rfl, List.mem_cons_self .., rfl, tick, keeps, release, current, removed⟩

#print axioms prematureReleaseAtRegisteredWait

#print axioms authoredAnswerBeforeRegistration
#print axioms authoredEarlyAnswerWakeFork

end Engine.V7.Proofs.R12b.EarlyAnswerTrace
