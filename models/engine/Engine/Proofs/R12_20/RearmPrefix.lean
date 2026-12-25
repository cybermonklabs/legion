import Engine.Proofs.R12b.ParentHistory

/-!
# R12 row 20, rearm: common history and the two continuations

The common history is the audited one-slot Original history of
`Engine.Proofs.R12b.ParentHistory` through the parent's duty reply (27
steps). The parent's architect then decides `waitUntil 2` on episode 0,
Dispatch commits that choice and its effect, and the clock reaches the
deadline. At that cut (index 31) episode 1 of the same child duty is due.

The Original continuation enqueues, commits, delivers and replies to
episode 1, then only advances its clock. The mutant continuation repeats the
exact stuttering enqueue of episode 1 at every clock sample. The mutant runner
applies the fault only from the cut: it runs the Original rules before it.
-/

namespace Engine.V7.Proofs.R12_20.Rearm

open Engine.V6 Contracts TimedFleet
open Engine.V7.Proofs.R12b.ParentTrace Engine.V7.Proofs.R12b.ReplayTrace
open Engine.V7.Contracts.FairContinuation Engine.V7.Contracts.Proofs.R12a2

/-- The selected fault of row 20. -/
abbrev Mutant : Rules := { parent := .dropsOverdueChildDuty }

/-- Episode 1 of the audited one-slot child duty. -/
def rearmKey : ParentDutyKey := { duty with episode := 1 }
def rearmEntry : ParentDuty := ⟨2, 3⟩
def rearmRequest : RuleRunner.RequestRef := .parent rearmKey
def rearmReply : RuleRunner.ReplyPayload := .parentCommitted rearmEntry
/-- The current parent architect (attempt 3) waits until clock 2. -/
def waitChoice : ParentChoice := ⟨0, 3, 0, .waitUntil 2⟩

abbrev coreEvent (a : V7.Action) : TimedFleet.Event := .base (.engine a)
abbrev rearmEnqueue : TimedFleet.Event := coreEvent (.enqueue rearmKey)
abbrev rearmCommit : TimedFleet.Event := coreEvent (.commit rearmKey)

def rootIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
def childIssue : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
def askRecord : PersonAsk := ⟨key, 0, .issueProgress⟩

/-! ## Original prefix after the parent duty reply -/

def advance (s : RuleRunner.State) (a : V7.Action) (eng : V7.State) : RuleRunner.State :=
  let f := s.fleet.afterBase (.engine a) { s.fleet.fleet with engine := eng }
  { s with fleet := f, native := s.native.captureFleet s.fleet (coreEvent a) f }

theorem advanceStep {s : RuleRunner.State} {p : Part} {a : V7.Action} {eng : V7.State}
    (step : V7.Step (fleet s).engine p a eng) (allowed : Fleet.allowCore a) (gate : (fleet s).engineGate a)
    (regular : TimedFleet.regular (.engine a)) (guard : s.fleet.baseGuard (.engine a))
    (mode : s.modeIssue = none) (gap : s.gap = none)
    (native : Original.permitsNativeFleet s (coreEvent a) (advance s a eng).fleet)
    (drain : Original.permitsDrainFleet s (coreEvent a) (advance s a eng).fleet) :
    RuleRunner.Step Original s p (.fleet (coreEvent a)) (advance s a eng) :=
  .fleet _ (.native (.base _ _ _ _ (.engine _ _ _ _ step allowed gate) regular guard))
    (by intro i h; rw [mode] at h; cases h) gap trivial (Or.inl rfl) native drain

#print axioms advanceStep

theorem advanceDrain {s : RuleRunner.State} {a : V7.Action} {eng : V7.State}
    (configured : s.native.limits = some {})
    (frame : ∀ i row, (world s).dispatch.issues i = some row → ∃ next,
      (world (advance s a eng)).dispatch.issues i = some next ∧ next.modeEpoch = row.modeEpoch ∧
        next.stepless = row.stepless)
    (clean : ∀ i addr e, NativeDrain.captureQueue s.native.drain s.fleet (advance s a eng).fleet
      (coreEvent a) i addr = some e → False)
    (blank : ∀ i addr, NativeDrain.captureCommit s.fleet (advance s a eng).fleet (coreEvent a) i addr = true →
      False) :
    Original.permitsDrainFleet s (coreEvent a) (advance s a eng).fleet := by
  rw [RuleRunner.Rules.permitsDrainFleet, configured]
  exact ⟨frame, (fun i addr e seen => (clean i addr e seen).elim), fun i addr seen => (blank i addr seen).elim⟩

#print axioms advanceDrain

def authored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := personWaitingDelivered merge
  let eng := (fleet s).engine
  advance s (.decide duty) { eng with parentChoices := put eng.parentChoices duty (some waitChoice) }

def committed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authored merge
  let eng := (fleet s).engine
  advance s (.commitParentChoice duty) { eng with decisions := put eng.decisions duty (some (.waitUntil 2)) }

def applied (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := committed merge
  let eng := (fleet s).engine
  advance s (.commitParentEffect duty)
    { eng with parentEffects := put eng.parentEffects duty (some (.waitUntil 2)) }

/-- The exact cut: the `waitUntil 2` deadline has been reached. -/
def rearmCut (merge : OpaqueMerge.State) : RuleRunner.State := R12b.atClock (applied merge) 2

theorem deliveredCurrent (merge : OpaqueMerge.State) (k : ParentDutyKey)
    (parentKey : k.parent = key) (childKey : k.child = ⟨1, 0⟩) (generation : k.linkGeneration = 0 := by rfl) :
    k.current (world (personWaitingDelivered merge)) := by
  rcases k with ⟨p, c, cause, episode, link⟩
  change p = key at parentKey
  change c = ⟨1, 0⟩ at childKey
  subst p c
  exact ⟨rfl, rootIssue, childIssue, rfl, rfl, rfl, rfl, Or.inl rfl,
    (fun _ => by change 1 ∉ ([0] : List Nat); decide), generation⟩

#print axioms deliveredCurrent

theorem decideStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (personWaitingDelivered merge) .agent
      (.fleet (coreEvent (.decide duty))) (authored merge) := by
  have current : duty.current (world (personWaitingDelivered merge)) := deliveredCurrent merge duty rfl rfl
  apply advanceStep (.parentDecides _ duty ⟨1, 2⟩ _ waitChoice rfl current rfl rfl rfl ⟨rfl, rfl⟩ rfl)
    trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
  apply advanceDrain (s := personWaitingDelivered merge) rfl
  · exact fun _ row found => ⟨row, found, rfl, rfl⟩
  · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
  · rintro i ⟨kind, id⟩ h; cases kind <;> cases h

#print axioms decideStep

theorem commitChoiceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authored merge) .dispatch
      (.fleet (coreEvent (.commitParentChoice duty))) (committed merge) := by
  have current : duty.current (world (authored merge)) := deliveredCurrent merge duty rfl rfl
  apply advanceStep (.commitParentChoice _ duty waitChoice _ rfl current rfl rfl rfl ⟨rfl, rfl⟩ rfl rfl
    (by decide)) trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
  apply advanceDrain (s := authored merge) rfl
  · exact fun _ row found => ⟨row, found, rfl, rfl⟩
  · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
  · rintro i ⟨kind, id⟩ h; cases kind <;> cases h

#print axioms commitChoiceStep

theorem commitEffectStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (committed merge) .dispatch
      (.fleet (coreEvent (.commitParentEffect duty))) (applied merge) := by
  have current : duty.current (world (committed merge)) := deliveredCurrent merge duty rfl rfl
  apply advanceStep (.commitParentEffect _ duty (.waitUntil 2) rfl current rfl rfl (by decide))
    trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
  apply advanceDrain (s := committed merge) rfl
  · exact fun _ row found => ⟨row, found, rfl, rfl⟩
  · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
  · rintro i ⟨kind, id⟩ h; cases kind <;> cases h

#print axioms commitEffectStep

/-- The only attempt in every later sample is the running parent architect. -/
theorem onlyArchitectAttempt (merge : OpaqueMerge.State) (id : Nat) (a : Attempt)
    (found : (world (personWaitingDelivered merge)).daemon.attempts id = some a) :
    id = 3 ∧ a = ⟨key, .architect, .running⟩ := by
  by_cases same : id = 3
  · subst same
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · change put (put (fun _ : Nat => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
      3 (some ⟨key, .architect, .running⟩) id = some a at found
    simp [put, same] at found

#print axioms onlyArchitectAttempt

theorem noRunningWorker (merge : OpaqueMerge.State) (id : Nat) (other : EscalationKey) :
    (world (personWaitingDelivered merge)).daemon.attempts id ≠ some ⟨other, .worker, .running⟩ := by
  intro observed
  have shape := (onlyArchitectAttempt merge id _ observed).2
  cases shape

#print axioms noRunningWorker

theorem cutTick (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (applied merge) .daemon (.fleet .tick) (rearmCut merge) :=
  R12b.settledClockStep (rules := Original) (applied merge) 1 rfl rfl rfl rfl (noRunningWorker merge)

#print axioms cutTick

def decisionSuffix (merge : OpaqueMerge.State) : Prefix Original 4 where
  state
    | 0 => personWaitingDelivered merge
    | 1 => authored merge
    | 2 => committed merge
    | 3 => applied merge
    | _ => rearmCut merge
  sender _ := parentTailMail false
  owner
    | 0 => .agent
    | 1 | 2 => .dispatch
    | _ => .daemon
  event
    | 0 => .fleet (coreEvent (.decide duty))
    | 1 => .fleet (coreEvent (.commitParentChoice duty))
    | 2 => .fleet (coreEvent (.commitParentEffect duty))
    | _ => .fleet .tick
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (decideStep merge) trivial
    · exact CloseMail.normalLocalStep (commitChoiceStep merge) trivial
    · exact CloseMail.normalLocalStep (commitEffectStep merge) trivial
    · exact CloseMail.normalLocalStep (cutTick merge) trivial
    · omega

#print axioms decisionSuffix

def matchedPrefix (merge : OpaqueMerge.State) : Prefix Original 27 := parentMatchedPrefix merge false

/-- The whole common history, shared by both runners. -/
def sharedPrefix (merge : OpaqueMerge.State) : Prefix Original 31 :=
  R12b.appendPrefix (matchedPrefix merge) (decisionSuffix merge)
    (parentMatchedPrefixEnds merge false).1.symm (parentMatchedPrefixEnds merge false).2.symm

#print axioms matchedPrefix
#print axioms sharedPrefix

/-- Splicing keeps the first piece through its cut. -/
theorem appendBefore {rules : Rules} {cut length : Nat} (p : Prefix rules cut) (q : Prefix rules length)
    (states : q.state 0 = p.state cut) (mail : q.sender 0 = p.sender cut) :
    (∀ n ≤ cut, (R12b.appendPrefix p q states mail).state n = p.state n ∧
      (R12b.appendPrefix p q states mail).sender n = p.sender n) ∧
    (∀ n < cut, (R12b.appendPrefix p q states mail).owner n = p.owner n ∧
      (R12b.appendPrefix p q states mail).event n = p.event n ∧
      (R12b.appendPrefix p q states mail).senderEvent n = p.senderEvent n) := by
  constructor
  · intro n early
    by_cases strict : n < cut
    · constructor
      · show (if n < cut then p.state n else q.state (n - cut)) = p.state n
        rw [ite_eq_left strict]
      · show (if n < cut then p.sender n else q.sender (n - cut)) = p.sender n
        rw [ite_eq_left strict]
    · have same : n = cut := by omega
      rw [same]
      constructor
      · show (if cut < cut then p.state cut else q.state (cut - cut)) = p.state cut
        rw [ite_eq_right (Nat.lt_irrefl cut), Nat.sub_self]
        exact states
      · show (if cut < cut then p.sender cut else q.sender (cut - cut)) = p.sender cut
        rw [ite_eq_right (Nat.lt_irrefl cut), Nat.sub_self]
        exact mail
  · intro n early
    refine ⟨?_, ?_, ?_⟩
    · show (if n < cut then p.owner n else q.owner (n - cut)) = p.owner n
      rw [ite_eq_left early]
    · show (if n < cut then p.event n else q.event (n - cut)) = p.event n
      rw [ite_eq_left early]
    · show (if n < cut then p.senderEvent n else q.senderEvent (n - cut)) = p.senderEvent n
      rw [ite_eq_left early]

#print axioms appendBefore

/-! ## Episode 1 at every later clock sample -/

def queuedAt (merge : OpaqueMerge.State) (n : Nat) : TimedFleet.State :=
  let s := R12b.atClock (applied merge) (2 + n)
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    pending := put (fleet s).engine.pending rearmKey (some ⟨2 + n, 2 + n + 1⟩) } } }

theorem heldParentSlot (merge : OpaqueMerge.State) (n : Nat) :
    (fleet (R12b.atClock (applied merge) (2 + n))).hasAdmittedSlot key :=
  ⟨⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

#print axioms heldParentSlot

/-- The episode 0 decision rearms episode 1 at and after its deadline. -/
theorem rearmNativeDue (merge : OpaqueMerge.State) (n : Nat) :
    NativeTiming.parentDue {} (R12b.atClock (applied merge) (2 + n)).fleet rearmKey :=
  ⟨deliveredCurrent merge rearmKey rfl rfl, heldParentSlot merge n,
    Or.inr ⟨0, 2, rfl, rfl, Nat.le_add_right 2 n⟩, 0, rfl, by change 0 + 1 ≤ 2 + n; omega⟩

#print axioms rearmNativeDue

theorem rearmDue (merge : OpaqueMerge.State) (n : Nat) (b : Boundary)
    (limit : b.admissionLimit rearmKey.child.issue = 1) :
    ParentDue (R12b.atClock (applied merge) (2 + n)) b rearmKey := by
  have native := rearmNativeDue merge n
  refine ⟨native.1, native.2.1, native.2.2.1, ?_⟩
  change ∃ t, (fleet (R12b.atClock (applied merge) (2 + n))).engine.eligibleSince rearmKey.child = some t ∧
    t + b.admissionLimit rearmKey.child.issue ≤ (timed (R12b.atClock (applied merge) (2 + n))).now
  rw [limit]
  exact ⟨0, rfl, by change 0 + 1 ≤ 2 + n; omega⟩

#print axioms rearmDue

theorem rearmEnqueueFork (merge : OpaqueMerge.State) (n : Nat) :
    let s := R12b.atClock (applied merge) (2 + n)
    RuleRunner.Step Original s .daemon (.fleet rearmEnqueue) (R12b.parentEnqueueState s rearmKey (queuedAt merge n)) ∧
    RuleRunner.Step Mutant s .daemon (.fleet rearmEnqueue) (R12b.parentEnqueueState s rearmKey s.fleet) ∧
    rearmKey.current (world s) ∧ (fleet s).engine.owed rearmKey = none := by
  let s := R12b.atClock (applied merge) (2 + n)
  have nowDue := rearmNativeDue merge n
  obtain ⟨_, _, _, _, _, _, _, _, unheld, _⟩ := nowDue.1
  have actual : TimedFleet.Step s.fleet .daemon rearmEnqueue (queuedAt merge n) :=
    .base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ rearmKey 0 (2 + n) 1 (2 + n + 1)
      rfl nowDue.1 rfl (unheld rfl) (by change 0 + 1 ≤ 2 + n; omega)
      (Or.inr ⟨0, 2, rfl, rfl, Nat.le_add_right 2 n⟩) rfl) trivial trivial) trivial trivial
  have envelope : NativeTiming.parentEnvelope s.fleet (queuedAt merge n) rearmKey {} := by
    intro entry _ found
    have equal : (⟨2 + n, 2 + n + 1⟩ : ParentDuty) = entry := Option.some.inj found
    subst entry
    exact ⟨nowDue, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s rearmEnqueue (queuedAt merge n) := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  obtain ⟨good, bad, _⟩ := R12b.nativeParentEnqueueExact rearmKey rfl rfl rfl rfl {} rfl actual envelope drain
  exact ⟨good, bad, nowDue.1, rfl⟩

#print axioms rearmEnqueueFork

/-- A person wait on the sole held parent blocks every idle-choice scope. -/
theorem noIdleScope {f : TimedFleet.State} {k : EscalationKey} (idle : NativeChoice.idleScope f k)
    (slots : f.fleet.occupied = [⟨3, key, ⟨1, 0⟩, .needsGrant⟩])
    (waits : (NativeChoice.world f).daemon.personWaits key.issue = some 2)
    (asks : (NativeChoice.world f).dispatch.personAsks 2 = some askRecord) : False := by
  obtain ⟨res, member, belongs, _⟩ := idle.2.1
  rw [slots] at member
  have only := List.mem_singleton.mp member
  subst res
  have same : key = k := belongs
  subst same
  exact idle.2.2.1 2 askRecord waits asks rfl

#print axioms noIdleScope

theorem captureKeepsBlockedChoice (choice : NativeChoice.State) (f : TimedFleet.State)
    (idle : ∀ k, ¬ NativeChoice.idleScope f k) (empty : ∀ k n, ¬ choice.candidate k n) :
    choice.capture f f = choice := by
  have candidates : (choice.capture f f).candidate = choice.candidate := by
    funext k n
    apply propext
    constructor
    · rintro (⟨_, scope⟩ | ⟨ready, _⟩)
      · exact (idle k scope).elim
      · exact (idle k ready.1).elim
    · intro earlier; exact (empty k n earlier).elim
  have superseded : (choice.capture f f).superseded = choice.superseded := by
    funext k n
    apply propext
    constructor
    · rintro (earlier | ⟨candidate, _⟩)
      · exact earlier
      · exact (empty k n candidate).elim
    · exact Or.inl
  have rebuilt : ({ choice with
      candidate := (choice.capture f f).candidate
      superseded := (choice.capture f f).superseded } : NativeChoice.State) = choice := by
    rw [candidates, superseded]
  exact rebuilt

#print axioms captureKeepsBlockedChoice

set_option maxHeartbeats 1000000 in
/-- On the selected fault, the episode 1 enqueue is a stutter at every
clock sample after the deadline. -/
theorem mutantEnqueueStutters (merge : OpaqueMerge.State) (n : Nat) :
    let s := R12b.atClock (applied merge) (2 + n)
    RuleRunner.Step Mutant s .daemon (.fleet rearmEnqueue) s := by
  let s := R12b.atClock (applied merge) (2 + n)
  have empty : ∀ k t, ¬ s.native.choice.candidate k t := by
    intro k t candidate
    rcases candidate with ⟨_, idle⟩ | ⟨ready, _⟩
    · exact noIdleScope idle rfl rfl rfl
    · exact noIdleScope ready.1 rfl rfl rfl
  have choice : s.native.choice.capture s.fleet s.fleet = s.native.choice :=
    captureKeepsBlockedChoice _ _ (fun k idle => noIdleScope idle rfl rfl rfl) empty
  have drain : s.native.drain.afterFleet s.fleet rearmEnqueue s.fleet = s.native.drain := by
    apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, id⟩
    cases kind <;> exact ⟨rfl, rfl⟩
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have config : s.native.limits = some {} := rfl
  have pending : s.native.pendingRelease = none := rfl
  have observes : NativeChoice.observesFleet rearmEnqueue = true := rfl
  have duties : s.native.duties.captureFleet s.fleet s.fleet rearmEnqueue = s.native.duties := rfl
  have frame : s.native.captureFleet s.fleet rearmEnqueue s.fleet = s.native := by
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, config,
      Option.isSome, ite_true, drain, meter, pending, observes, Bool.and_true, duties, choice]
    generalize s.native = prior at config pending ⊢
    cases prior
    cases config
    cases pending
    rfl
  have step := (rearmEnqueueFork merge n).2.1
  change RuleRunner.Step _ s .daemon (.fleet rearmEnqueue)
    { s with native := s.native.captureFleet s.fleet rearmEnqueue s.fleet } at step
  rw [frame] at step
  exact step

#print axioms mutantEnqueueStutters

/-! ## The Original continuation pays, delivers and replies to episode 1 -/

def rearmQueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  R12b.parentEnqueueState (rearmCut merge) rearmKey (queuedAt merge 0)

def rearmOwed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := rearmQueued merge
  let t : TimedFleet.State := { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    owed := put (fleet s).engine.owed rearmKey (some rearmEntry) } } }
  { s with fleet := t, native := s.native.captureFleet s.fleet rearmCommit t }

theorem rearmCommitStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (rearmQueued merge) .dispatch (.fleet rearmCommit) (rearmOwed merge) := by
  let s := rearmQueued merge
  let t := (rearmOwed merge).fleet
  have current : rearmKey.current (world s) := deliveredCurrent merge rearmKey rfl rfl
  have commit : TimedFleet.Step s.fleet .dispatch rearmCommit t :=
    .base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ rearmKey rearmEntry rfl current rfl rfl) trivial trivial)
      trivial trivial
  have drain : Original.permitsDrainFleet s rearmCommit t := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  have unattached : s.modeIssue = none := rfl
  exact .fleet _ (.native commit) (by intro i h; rw [unattached] at h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

#print axioms rearmCommitStep

def rearmIntake (s : RuleRunner.State) : NativeDuties.State :=
  { s.native.duties with reads := put s.native.duties.reads (.parent rearmKey, 3) (some key) }

def rearmDelivered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := rearmOwed merge
  { s with
    fleet := NativeDuties.deliver s.fleet (.parent rearmKey) 3
    native := s.native.captureDutyInput (rearmIntake s) s.native.finalization (.parent rearmKey) 3 s.fleet.now }

set_option maxHeartbeats 1200000 in
theorem rearmReadsStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (rearmOwed merge) .daemon (.dutyInput (.parent rearmKey) 3)
      (rearmDelivered merge) := by
  let s := rearmOwed merge
  have current : rearmKey.current (world s) := deliveredCurrent merge rearmKey rfl rfl
  have edge : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery (.parent rearmKey) 3) (rearmIntake s) (NativeDuties.deliver s.fleet (.parent rearmKey) 3)
      s.native.finalization :=
    .delivery _ _ _ _ _ key ⟨rfl, current, ⟨rearmEntry, rfl⟩, rfl, rfl⟩
      ⟨rootIssue, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
  have reader : s.nativeDutyReader key (.parent rearmKey) 3 :=
    Or.inl ⟨⟨rootIssue, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact RuleRunner.Step.dutyInput (rules := Original) s
    (.deliver edge) (by intro _ h; cases h) (s.intakeOfReader _ _ _ reader)

#print axioms rearmReadsStep

def rearmMail : RuleRunner.SenderState := CloseMail.received (parentTailMail false) rearmRequest rearmReply

theorem rearmExchange (merge : OpaqueMerge.State) :
    ComposedStep Original (rearmDelivered merge) (parentTailMail false) .dispatch
      (.sender (.offer rearmRequest)) (some (.offer rearmRequest)) (rearmDelivered merge)
      (CloseMail.offered (parentTailMail false) rearmRequest) ∧
    ComposedStep Original (rearmDelivered merge) (CloseMail.offered (parentTailMail false) rearmRequest) .daemon
      (.sender (.arrive rearmRequest)) (some (.arrive rearmRequest)) (rearmDelivered merge)
      (CloseMail.arrived (parentTailMail false) rearmRequest) ∧
    ComposedStep Original (rearmDelivered merge) (CloseMail.arrived (parentTailMail false) rearmRequest) .daemon
      (.sender (.receive rearmRequest)) (some (.receive rearmRequest)) (rearmDelivered merge) rearmMail :=
  CloseMail.exchange (fun _ h => by cases h) (by intro h; cases h) rfl ⟨rfl, rfl, rfl⟩ rfl

#print axioms rearmExchange

def forkSuffix (merge : OpaqueMerge.State) : Prefix Original 6 where
  state
    | 0 => rearmCut merge
    | 1 => rearmQueued merge
    | 2 => rearmOwed merge
    | _ => rearmDelivered merge
  sender
    | 0 | 1 | 2 | 3 => parentTailMail false
    | 4 => CloseMail.offered (parentTailMail false) rearmRequest
    | 5 => CloseMail.arrived (parentTailMail false) rearmRequest
    | _ => rearmMail
  owner
    | 1 | 3 => .dispatch
    | _ => .daemon
  event
    | 0 => .fleet rearmEnqueue
    | 1 => .fleet rearmCommit
    | 2 => .dutyInput (.parent rearmKey) 3
    | 3 => .sender (.offer rearmRequest)
    | 4 => .sender (.arrive rearmRequest)
    | _ => .sender (.receive rearmRequest)
  senderEvent
    | 3 => some (.offer rearmRequest)
    | 4 => some (.arrive rearmRequest)
    | 5 => some (.receive rearmRequest)
    | _ => none
  valid n before := by
    obtain ⟨offer, arrive, receive⟩ := rearmExchange merge
    rcases n with _ | _ | _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (rearmEnqueueFork merge 0).1 trivial
    · exact CloseMail.normalLocalStep (rearmCommitStep merge) trivial
    · exact CloseMail.normalLocalStep (rearmReadsStep merge) trivial
    · exact offer
    · exact arrive
    · exact receive
    · omega

#print axioms forkSuffix

def goodPrefix (merge : OpaqueMerge.State) : Prefix Original 37 :=
  R12b.appendPrefix (sharedPrefix merge) (forkSuffix merge) rfl rfl

#print axioms goodPrefix

def goodTail (merge : OpaqueMerge.State) : Runner Original where
  state n := R12b.atClock (rearmDelivered merge) (2 + n)
  sender _ := rearmMail
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact CloseMail.normalLocalStep (R12b.settledClockStep (rules := Original) (rearmDelivered merge)
      (2 + n) rfl rfl rfl rfl (noRunningWorker merge)) trivial

#print axioms goodTail

/-- The Original runner of the comparison. -/
def goodRun (merge : OpaqueMerge.State) : Runner Original :=
  (goodPrefix merge).join (goodTail merge) rfl rfl rfl

#print axioms goodRun

/-! ## The runner that switches to the fault at the cut -/

def rearmSplit {α : Type} (cut : Nat) (first last : Nat → α) (n : Nat) : α :=
  if n < cut then first n else last (n - cut)

theorem rearmSplitAdd {α : Type} (cut : Nat) (first last : Nat → α) (n : Nat) :
    rearmSplit cut first last (cut + n) = last n := by
  simp [rearmSplit, Nat.not_lt.mpr (Nat.le_add_right ..)]

theorem rearmSplitBefore {α : Type} {cut n : Nat} {first last : Nat → α}
    (early : n ≤ cut) (agrees : last 0 = first cut) : rearmSplit cut first last n = first n := by
  by_cases strict : n < cut
  · simp [rearmSplit, strict]
  · have same : n = cut := by omega
    subst n
    simpa [rearmSplit] using agrees

#print axioms rearmSplitAdd
#print axioms rearmSplitBefore

/-- Run an Original prefix and then a tail of the selected rules; the
resulting runner's `originalUntil` is exactly the cut. -/
def mixedJoin {rules : Rules} {cut : Nat} (p : Prefix Original cut) (tail : Runner rules)
    (uniform : tail.originalUntil = 0) (state : tail.state 0 = p.state cut)
    (sender : tail.sender 0 = p.sender cut) : Runner rules where
  state := rearmSplit cut p.state tail.state
  sender := rearmSplit cut p.sender tail.sender
  owner := rearmSplit cut p.owner tail.owner
  event := rearmSplit cut p.event tail.event
  senderEvent := rearmSplit cut p.senderEvent tail.senderEvent
  originalUntil := cut
  valid n := by
    by_cases early : n < cut
    · have next : n + 1 ≤ cut := by omega
      rw [ite_eq_left early, rearmSplitBefore (Nat.le_of_lt early) state, rearmSplitBefore (Nat.le_of_lt early) sender,
        rearmSplitBefore next state, rearmSplitBefore next sender]
      simpa only [rearmSplit, early, ite_true] using p.valid n early
    · rw [ite_eq_right early]
      let k := n - cut
      have here : cut + k = n := by dsimp [k]; omega
      rw [← here]
      simpa only [Nat.add_assoc, rearmSplitAdd, uniform, Nat.not_lt_zero, ite_false] using tail.valid k

#print axioms mixedJoin

theorem mixedJoinOriginalUntil {rules : Rules} {cut : Nat} (p : Prefix Original cut) (tail : Runner rules)
    (uniform state sender) : (mixedJoin p tail uniform state sender).originalUntil = cut := rfl

theorem mixedJoinBefore {rules : Rules} {cut : Nat} (p : Prefix Original cut) (tail : Runner rules)
    (uniform state sender) :
    (∀ n ≤ cut, (mixedJoin p tail uniform state sender).state n = p.state n ∧
      (mixedJoin p tail uniform state sender).sender n = p.sender n) ∧
    (∀ n < cut, (mixedJoin p tail uniform state sender).owner n = p.owner n ∧
      (mixedJoin p tail uniform state sender).event n = p.event n ∧
      (mixedJoin p tail uniform state sender).senderEvent n = p.senderEvent n) := by
  refine ⟨fun n early => ⟨rearmSplitBefore early state, rearmSplitBefore early sender⟩, ?_⟩
  intro n early
  refine ⟨?_, ?_, ?_⟩
  · show rearmSplit cut p.owner tail.owner n = p.owner n
    simp [rearmSplit, early]
  · show rearmSplit cut p.event tail.event n = p.event n
    simp [rearmSplit, early]
  · show rearmSplit cut p.senderEvent tail.senderEvent n = p.senderEvent n
    simp [rearmSplit, early]

theorem mixedJoinAtTail {rules : Rules} {cut : Nat} (p : Prefix Original cut) (tail : Runner rules)
    (uniform state sender) (n : Nat) :
    (mixedJoin p tail uniform state sender).state (cut + n) = tail.state n ∧
    (mixedJoin p tail uniform state sender).sender (cut + n) = tail.sender n ∧
    (mixedJoin p tail uniform state sender).owner (cut + n) = tail.owner n ∧
    (mixedJoin p tail uniform state sender).event (cut + n) = tail.event n ∧
    (mixedJoin p tail uniform state sender).senderEvent (cut + n) = tail.senderEvent n ∧
    (mixedJoin p tail uniform state sender).policy (cut + n) = tail.policy n := by
  refine ⟨rearmSplitAdd .., rearmSplitAdd .., rearmSplitAdd .., rearmSplitAdd .., rearmSplitAdd .., ?_⟩
  show (if cut + n < cut then Original else rules) = (if n < tail.originalUntil then Original else rules)
  have late : ¬ cut + n < cut := by omega
  rw [ite_eq_right late, uniform, ite_eq_right (Nat.not_lt_zero n)]

#print axioms mixedJoinOriginalUntil
#print axioms mixedJoinBefore
#print axioms mixedJoinAtTail

def badTail (merge : OpaqueMerge.State) : Runner Mutant :=
  R12b.pulseTail (applied merge) (parentTailMail false) 2 (.fleet rearmEnqueue)
    (fun n => ⟨mutantEnqueueStutters merge n, rfl, Or.inr (Or.inl trivial)⟩)
    (fun n => ⟨R12b.settledClockStep (rules := Mutant) (applied merge) (2 + n) rfl rfl rfl rfl
      (noRunningWorker merge), rfl, Or.inr (Or.inl trivial)⟩)

#print axioms badTail

/-- The mutant runner of the comparison: Original rules through the cut,
the selected fault from it. -/
def badRun (merge : OpaqueMerge.State) : Runner Mutant :=
  mixedJoin (sharedPrefix merge) (badTail merge) rfl rfl rfl

#print axioms badRun

/-! ## Sample identities -/

theorem goodRunBefore (merge : OpaqueMerge.State) :
    (∀ n ≤ 37, (goodRun merge).state n = (goodPrefix merge).state n ∧
      (goodRun merge).sender n = (goodPrefix merge).sender n) ∧
    (∀ n < 37, (goodRun merge).owner n = (goodPrefix merge).owner n ∧
      (goodRun merge).event n = (goodPrefix merge).event n ∧
      (goodRun merge).senderEvent n = (goodPrefix merge).senderEvent n) :=
  (goodPrefix merge).joinBefore (goodTail merge) rfl rfl rfl

theorem goodRunAfter (merge : OpaqueMerge.State) (n : Nat) :
    (goodRun merge).state (37 + n) = R12b.atClock (rearmDelivered merge) (2 + n) ∧
    (goodRun merge).sender (37 + n) = rearmMail ∧ (goodRun merge).owner (37 + n) = .daemon ∧
    (goodRun merge).event (37 + n) = .fleet .tick ∧ (goodRun merge).senderEvent (37 + n) = none ∧
    (goodRun merge).policy (37 + n) = Original :=
  ⟨(goodPrefix merge).joinStateAtTail (goodTail merge) rfl rfl rfl n,
    (goodPrefix merge).joinSenderAtTail (goodTail merge) rfl rfl rfl n,
    (goodPrefix merge).joinOwnerAtTail (goodTail merge) rfl rfl rfl n,
    (goodPrefix merge).joinEventAtTail (goodTail merge) rfl rfl rfl n,
    (goodPrefix merge).joinSenderEventAtTail (goodTail merge) rfl rfl rfl n,
    ite_self _⟩

theorem goodPrefixShared (merge : OpaqueMerge.State) :
    (∀ n ≤ 31, (goodPrefix merge).state n = (sharedPrefix merge).state n ∧
      (goodPrefix merge).sender n = (sharedPrefix merge).sender n) ∧
    (∀ n < 31, (goodPrefix merge).owner n = (sharedPrefix merge).owner n ∧
      (goodPrefix merge).event n = (sharedPrefix merge).event n ∧
      (goodPrefix merge).senderEvent n = (sharedPrefix merge).senderEvent n) :=
  appendBefore (sharedPrefix merge) (forkSuffix merge) rfl rfl

theorem badRunBefore (merge : OpaqueMerge.State) :
    (∀ n ≤ 31, (badRun merge).state n = (sharedPrefix merge).state n ∧
      (badRun merge).sender n = (sharedPrefix merge).sender n) ∧
    (∀ n < 31, (badRun merge).owner n = (sharedPrefix merge).owner n ∧
      (badRun merge).event n = (sharedPrefix merge).event n ∧
      (badRun merge).senderEvent n = (sharedPrefix merge).senderEvent n) :=
  mixedJoinBefore (sharedPrefix merge) (badTail merge) rfl rfl rfl

theorem badRunAfter (merge : OpaqueMerge.State) (n : Nat) :
    (badRun merge).state (31 + n) = R12b.atClock (applied merge) (2 + n / 2) ∧
    (badRun merge).sender (31 + n) = parentTailMail false ∧ (badRun merge).owner (31 + n) = .daemon ∧
    (badRun merge).event (31 + n) = (if n % 2 = 0 then .fleet rearmEnqueue else .fleet .tick) ∧
    (badRun merge).senderEvent (31 + n) = none ∧ (badRun merge).policy (31 + n) = Mutant := by
  obtain ⟨state, sender, owner, event, signal, policy⟩ :=
    mixedJoinAtTail (sharedPrefix merge) (badTail merge) rfl rfl rfl n
  refine ⟨state, sender, owner.trans ?_, event, signal, policy.trans ?_⟩
  · change (if n % 2 = 0 then Part.daemon else .daemon) = .daemon
    exact ite_self _
  · change (if n < 0 then Original else Mutant) = Mutant
    exact ite_eq_right (Nat.not_lt_zero n)

theorem badRunOriginalUntil (merge : OpaqueMerge.State) : (badRun merge).originalUntil = 31 := rfl

theorem runsMatch (merge : OpaqueMerge.State) :
    (∀ m ≤ 31, (goodRun merge).state m = (badRun merge).state m ∧
      (goodRun merge).sender m = (badRun merge).sender m) ∧
    (∀ m < 31, (goodRun merge).owner m = (badRun merge).owner m ∧
      (goodRun merge).event m = (badRun merge).event m ∧
      (goodRun merge).senderEvent m = (badRun merge).senderEvent m) := by
  constructor
  · intro m early
    have g := (goodRunBefore merge).1 m (by omega)
    have s := (goodPrefixShared merge).1 m early
    have b := (badRunBefore merge).1 m early
    exact ⟨g.1.trans (s.1.trans b.1.symm), g.2.trans (s.2.trans b.2.symm)⟩
  · intro m early
    have g := (goodRunBefore merge).2 m (by omega)
    have s := (goodPrefixShared merge).2 m early
    have b := (badRunBefore merge).2 m early
    exact ⟨g.1.trans (s.1.trans b.1.symm), g.2.1.trans (s.2.1.trans b.2.1.symm),
      g.2.2.trans (s.2.2.trans b.2.2.symm)⟩

theorem goodAtCut (merge : OpaqueMerge.State) : (goodRun merge).state 31 = rearmCut merge := rfl

theorem badAtCut (merge : OpaqueMerge.State) : (badRun merge).state 31 = rearmCut merge := rfl

theorem goodOwesRearm (merge : OpaqueMerge.State) :
    (fleet ((goodRun merge).state 33)).engine.owed rearmKey = some rearmEntry := rfl

/-- After the cut the mutant leaves episode 1 current and never owes it. -/
theorem badOmitsRearm (merge : OpaqueMerge.State) :
    ∀ k ≥ 31, rearmKey.current (world ((badRun merge).state k)) ∧
      (fleet ((badRun merge).state k)).engine.owed rearmKey = none := by
  intro k later
  obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
  rw [(badRunAfter merge j).1]
  exact (rearmEnqueueFork merge (j / 2)).2.2

theorem goodBoots (merge : OpaqueMerge.State) : Boots (goodRun merge) := by
  unfold Boots
  have state0 : (goodRun merge).state 0 = (parentMatchedPrefix merge false).state 0 := rfl
  have sender0 : (goodRun merge).sender 0 = (parentMatchedPrefix merge false).sender 0 := rfl
  rw [state0, sender0]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

theorem badBoots (merge : OpaqueMerge.State) : Boots (badRun merge) := by
  unfold Boots
  have state0 : (badRun merge).state 0 = (parentMatchedPrefix merge false).state 0 := rfl
  have sender0 : (badRun merge).sender 0 = (parentMatchedPrefix merge false).sender 0 := rfl
  rw [state0, sender0]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

#print axioms goodRunBefore
#print axioms goodRunAfter
#print axioms goodPrefixShared
#print axioms badRunBefore
#print axioms badRunAfter
#print axioms badRunOriginalUntil
#print axioms runsMatch
#print axioms goodAtCut
#print axioms badAtCut
#print axioms goodOwesRearm
#print axioms badOmitsRearm
#print axioms goodBoots
#print axioms badBoots

end Engine.V7.Proofs.R12_20.Rearm
