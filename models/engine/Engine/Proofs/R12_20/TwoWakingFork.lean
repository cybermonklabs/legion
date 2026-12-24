import Engine.Proofs.R12_20.TwoWakingAsk
import Engine.Proofs.R12b.ParentHistory

/-! Row 20 `twoWakingParents`, part 4: the overdue-child fork and both runs.

At the common cut the target parent holds the only slot, waits on an
unanswered person, and its child is overdue. The original daemon opens the
parent duty, Dispatch commits it and the architect reads it; the selected
fault takes the same enqueue label without opening it. Both runs then
continue on clock samples, the mutant also re-taking the enqueue label. -/

namespace Engine.V7.Proofs.R12_20.TwoWaking

open Engine.V6 Contracts TimedFleet FairContinuation
open Engine.V7.Contracts.Proofs.R12a2
open Engine.V7.Proofs.R12b (atClock settledClockStep pulseTail pulseTailScheduled appendPrefix
  appendPrefixEnd parentEnqueueState nativeParentEnqueueExact)

noncomputable section

local macro "plainKept" : term =>
  `(keepsOrdinary _ _ (fun h => h) (fun h => h) (Or.inr trivial))

def duty : ParentDutyKey := ⟨pKey, childKey, .childOverdue, 0⟩
def enqueueLabel : TimedFleet.Event := .base (.engine (.enqueue duty))
def commitDutyLabel : TimedFleet.Event := .base (.engine (.commit duty))

/-! ### Tables at the cut -/

theorem cutAttempts (id : SessionId) :
    (world pNudged).daemon.attempts id =
      put (put (world rootReleased).daemon.attempts 5 (some pAttempt)) 5
        (some ⟨pKey, .architect, .running⟩) id := rfl

theorem cutAttemptCases {id : SessionId} {a : Attempt}
    (found : (world pNudged).daemon.attempts id = some a) :
    (id = 5 ∧ a = ⟨pKey, .architect, .running⟩) ∨ (id = 3 ∧ a = ⟨rootKey, .architect, .ended⟩) := by
  rw [cutAttempts] at found
  by_cases atP : id = 5
  · subst id
    simp [put] at found
    exact Or.inl ⟨rfl, found.symm⟩
  · by_cases atRoot : id = 3
    · subst id
      simp [put] at found
      rw [rootReleasedAttemptRoot] at found
      exact Or.inr ⟨rfl, (Option.some.inj found).symm⟩
    · simp [put, atP] at found
      rw [rootReleasedAttemptOther id atRoot] at found
      cases found

theorem cutNoWorker (id : SessionId) (key : EscalationKey) :
    (world pNudged).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  intro found
  rcases cutAttemptCases found with ⟨_, shape⟩ | ⟨_, shape⟩ <;> cases shape

theorem cutUnheld : duty.child.issue ∉ (world pNudged).daemon.slots := by
  change 2 ∉ [1]
  decide

theorem cutCurrent : duty.current (world pNudged) :=
  ⟨rfl, pWorking, childTodo, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => cutUnheld⟩

theorem cutSlot : (fleet pNudged).hasAdmittedSlot pKey :=
  ⟨pRes, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

/-! ### Clock samples at the cut and the enqueue fork -/

def forkClock (n : Nat) : RuleRunner.State := atClock pNudged (1 + n)

theorem forkClockStep (v : ParentCapacityControls.Variant) (n : Nat) :
    RuleRunner.Step (rules v) (forkClock n) .daemon (.fleet .tick) (forkClock (n + 1)) :=
  settledClockStep (rules := rules v) pNudged (1 + n) rfl rfl rfl rfl cutNoWorker

theorem clockDue (n : Nat) : NativeTiming.parentDue {} (forkClock n).fleet duty :=
  ⟨cutCurrent, cutSlot, Or.inl rfl, 0, rfl, Nat.le_add_right 1 n⟩

def forkQueued (n : Nat) : TimedFleet.State :=
  let s := forkClock n
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    pending := put (fleet s).engine.pending duty (some ⟨1 + n, 1 + n + 1⟩) } } }

theorem clockEnqueueFork (n : Nat) :
    RuleRunner.Step Original (forkClock n) .daemon (.fleet enqueueLabel)
      (parentEnqueueState (forkClock n) duty (forkQueued n)) ∧
    RuleRunner.Step (rules .dropsOverdueChildDuty) (forkClock n) .daemon (.fleet enqueueLabel)
      (parentEnqueueState (forkClock n) duty (forkClock n).fleet) := by
  let s := forkClock n
  have nowDue := clockDue n
  have actual : TimedFleet.Step s.fleet .daemon enqueueLabel (forkQueued n) :=
    .base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ duty 0 (1 + n) 1 (1 + n + 1)
      rfl nowDue.1 rfl cutUnheld (Nat.le_add_right 1 n) (Or.inl rfl) rfl) trivial trivial) trivial trivial
  have envelope : NativeTiming.parentEnvelope s.fleet (forkQueued n) duty {} := by
    intro entry _ found
    have equal : (⟨1 + n, 1 + n + 1⟩ : ParentDuty) = entry := Option.some.inj found
    subst entry
    exact ⟨nowDue, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s enqueueLabel (forkQueued n) := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  obtain ⟨good, bad, _⟩ := nativeParentEnqueueExact duty rfl rfl rfl rfl {} rfl actual envelope drain
  exact ⟨good, bad⟩

/-! ### The selected fault stutters on the enqueue label -/

theorem idleBlocked (f : TimedFleet.State) (k : EscalationKey)
    (slots : f.fleet.occupied = [pRes]) (waiting : (NativeChoice.world f).daemon.personWaits 1 = some 8)
    (asked : (NativeChoice.world f).dispatch.personAsks 8 = some pAsk) :
    ¬ NativeChoice.idleScope f k := by
  intro idle
  obtain ⟨res, member, belongs, _⟩ := idle.2.1
  rw [slots] at member
  have only := List.mem_singleton.mp member
  subst res
  have same : pKey = k := belongs
  subst k
  exact idle.2.2.1 8 pAsk waiting asked rfl

theorem cutIdleBlocked (n : Nat) (k : EscalationKey) : ¬ NativeChoice.idleScope (forkClock n).fleet k :=
  idleBlocked (forkClock n).fleet k rfl rfl rfl

theorem cutCandidateEmpty (k : EscalationKey) (m : Nat) : ¬ pNudged.native.choice.candidate k m := by
  rintro (⟨_, idle⟩ | ⟨ready, _⟩)
  · exact idleBlocked pNudged.fleet k rfl rfl rfl idle
  · exact idleBlocked pNudged.fleet k rfl rfl rfl ready.1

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

set_option maxHeartbeats 1000000 in
theorem mutantStutters (n : Nat) :
    RuleRunner.Step (rules .dropsOverdueChildDuty) (forkClock n) .daemon (.fleet enqueueLabel) (forkClock n) := by
  let s := forkClock n
  have choice : s.native.choice.capture s.fleet s.fleet = s.native.choice :=
    captureKeepsBlockedChoice _ _ (cutIdleBlocked n) cutCandidateEmpty
  have drain : s.native.drain.afterFleet s.fleet enqueueLabel s.fleet = s.native.drain := by
    apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, id⟩
    cases kind <;> exact ⟨rfl, rfl⟩
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have config : s.native.limits = some {} := rfl
  have pending : s.native.pendingRelease = none := rfl
  have observes : NativeChoice.observesFleet enqueueLabel = true := rfl
  have duties : s.native.duties.captureFleet s.fleet s.fleet enqueueLabel = s.native.duties := rfl
  have frame : s.native.captureFleet s.fleet enqueueLabel s.fleet = s.native := by
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, config,
      Option.isSome, ite_true, drain, meter, pending, observes, Bool.and_true, duties, choice]
    generalize s.native = prior at config pending ⊢
    cases prior
    cases config
    cases pending
    rfl
  have step := (clockEnqueueFork n).2
  change RuleRunner.Step _ s .daemon (.fleet enqueueLabel)
    { s with native := s.native.captureFleet s.fleet enqueueLabel s.fleet } at step
  rw [frame] at step
  exact step

/-! ### The original pays and reads; the fault ignores the same input -/

def forkPending : RuleRunner.State := parentEnqueueState (forkClock 0) duty (forkQueued 0)

def forkOwed : RuleRunner.State :=
  let s := forkPending
  capture s commitDutyLabel { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    owed := put (fleet s).engine.owed duty (some ⟨1, 2⟩) } } }

theorem commitsDuty : RuleRunner.Step Original forkPending .dispatch (.fleet commitDutyLabel) forkOwed := by
  let s := forkPending
  let t := forkOwed.fleet
  have commit : TimedFleet.Step s.fleet .dispatch commitDutyLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ duty ⟨1, 2⟩ rfl cutCurrent rfl rfl) trivial trivial)
      trivial trivial
  have drain : Original.permitsDrainFleet s commitDutyLabel t := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  exact liftNative .original commit rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ drain

def parentIntake : NativeDuties.State :=
  { forkOwed.native.duties with reads := put forkOwed.native.duties.reads (.parent duty, 5) (some pKey) }

def forkDelivered : RuleRunner.State :=
  let s := forkOwed
  { s with
    fleet := NativeDuties.deliver s.fleet (.parent duty) 5
    native := s.native.captureDutyInput parentIntake s.native.finalization (.parent duty) 5 s.fleet.now }

set_option maxHeartbeats 1200000 in
theorem readsParent : RuleRunner.Step Original forkOwed .daemon (.dutyInput (.parent duty) 5) forkDelivered := by
  let s := forkOwed
  have edge : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery (.parent duty) 5) parentIntake (NativeDuties.deliver s.fleet (.parent duty) 5)
        s.native.finalization :=
    .delivery _ _ _ _ _ pKey ⟨rfl, cutCurrent, ⟨⟨1, 2⟩, rfl⟩, rfl, rfl⟩
      ⟨pWorking, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
  have reader : s.nativeDutyReader pKey (.parent duty) 5 :=
    Or.inl ⟨⟨pWorking, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact RuleRunner.Step.dutyInput (rules := Original) s (.deliver edge) (by intro _ h; cases h)
    (s.intakeOfReader _ _ _ reader)

theorem captureNoNewReader (s : RuleRunner.NativeState) (d : NativeDuties.Duty) (id now : Nat) :
    s.captureDutyInput s.duties s.finalization d id now = s := by
  cases read : s.duties.reads (d, id) <;> simp only [RuleRunner.NativeState.captureDutyInput,
    read, Option.isNone, Option.isSome, Bool.and_true, Bool.and_false, Bool.false_and, Bool.false_eq_true, ite_false]

set_option maxHeartbeats 1000000 in
theorem ignoresParent :
    RuleRunner.Step (rules .dropsOverdueChildDuty) (forkClock 0) .daemon (.dutyInput (.parent duty) 5)
      (forkClock 0) := by
  let bad := forkClock 0
  have unavailable : ¬ ∃ next t z, NativeDuties.Step bad.native.duties bad.fleet bad.native.finalization
      .daemon (.delivery (.parent duty) 5) next t z := by
    rintro ⟨next, t, z, offered⟩
    obtain ⟨_, _, _, opened, _⟩ := offered.deliveryExactly
    obtain ⟨_, _, ⟨_, impossible⟩, _, _⟩ := opened
    change (none : Option ParentDuty) = some _ at impossible
    cases impossible
  have ignored := RuleRunner.Step.dutyInput (rules := rules .dropsOverdueChildDuty) bad
    (.ignore _ _ _ (.parent duty) 5 unavailable) (by intro _ h; cases h) (bad.unchangedDutyIntake _ _)
  rw [captureNoNewReader] at ignored
  exact ignored

/-! ### The post-fork prefixes -/

abbrev arm (faulty : Bool) : ParentCapacityControls.Variant :=
  if faulty then .dropsOverdueChildDuty else .original

def afterDelivery (faulty : Bool) : RuleRunner.State := if faulty then forkClock 0 else forkDelivered

def parentRef : RuleRunner.RequestRef := .parent duty
def parentReply : RuleRunner.ReplyPayload := .parentCommitted ⟨1, 2⟩

def tailMail (faulty : Bool) : RuleRunner.SenderState :=
  if faulty then mailAll else CloseMail.received mailAll parentRef parentReply

def paysAndReads (faulty : Bool) : Prefix (rules (arm faulty)) 3 where
  state
    | 0 => forkClock 0
    | 1 => if faulty then forkClock 0 else forkPending
    | 2 => if faulty then forkClock 0 else forkOwed
    | _ => afterDelivery faulty
  sender _ := mailAll
  owner
    | 1 => if faulty then .daemon else .dispatch
    | _ => .daemon
  event
    | 0 => .fleet enqueueLabel
    | 1 => .fleet (if faulty then enqueueLabel else commitDutyLabel)
    | _ => .dutyInput (.parent duty) 5
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | _ | later
    · cases faulty
      · exact CloseMail.normalLocalStep (clockEnqueueFork 0).1 trivial
      · exact CloseMail.normalLocalStep (mutantStutters 0) trivial
    · cases faulty
      · exact CloseMail.normalLocalStep commitsDuty trivial
      · exact CloseMail.normalLocalStep (mutantStutters 0) trivial
    · cases faulty
      · exact CloseMail.normalLocalStep readsParent trivial
      · exact CloseMail.normalLocalStep ignoresParent trivial
    · omega

private theorem parentVacant : CloseMail.vacant mailAll parentRef :=
  CloseMail.receivedKeepsVacant (req := grant5) (reply := grantReply) (by decide)
    (CloseMail.receivedKeepsVacant (req := stop4) (reply := stopReply) (by decide)
      (CloseMail.receivedKeepsVacant (req := grant3) (reply := grantReply) (by decide)
        (CloseMail.vacantEmpty parentRef)))

def settlesParentReply (faulty : Bool) : Prefix (rules (arm faulty)) 3 where
  state _ := afterDelivery faulty
  sender n := if faulty then mailAll else
    match n with
    | 0 => mailAll
    | 1 => CloseMail.offered mailAll parentRef
    | 2 => CloseMail.arrived mailAll parentRef
    | _ => tailMail false
  owner n := if faulty then .daemon else if n = 0 then .dispatch else .daemon
  event n := if faulty then .fleet enqueueLabel else
    match n with
    | 0 => .sender (.offer parentRef)
    | 1 => .sender (.arrive parentRef)
    | _ => .sender (.receive parentRef)
  senderEvent n := if faulty then none else
    match n with
    | 0 => some (.offer parentRef)
    | 1 => some (.arrive parentRef)
    | _ => some (.receive parentRef)
  valid n before := by
    cases faulty
    · obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := Original)
        (s := forkDelivered) (before := mailAll) (req := parentRef) (reply := parentReply)
        (fun _ h => by cases h) (by intro h; cases h) rfl parentVacant rfl
      rcases n with _ | _ | _ | later
      · exact offer
      · exact arrive
      · exact receive
      · omega
    · exact CloseMail.normalLocalStep (mutantStutters 0) trivial

def forkPrefix (faulty : Bool) : Prefix (rules (arm faulty)) 6 :=
  appendPrefix (paysAndReads faulty) (settlesParentReply faulty) rfl (by cases faulty <;> rfl)

theorem forkPrefixEnds (faulty : Bool) :
    (forkPrefix faulty).state 0 = forkClock 0 ∧ (forkPrefix faulty).sender 0 = mailAll ∧
    (forkPrefix faulty).state 6 = afterDelivery faulty ∧ (forkPrefix faulty).sender 6 = tailMail faulty := by
  refine ⟨rfl, rfl, ?_, ?_⟩
  · have ends := (appendPrefixEnd (paysAndReads faulty) (settlesParentReply faulty) rfl
      (by cases faulty <;> rfl)).1
    exact ends
  · have ends := (appendPrefixEnd (paysAndReads faulty) (settlesParentReply faulty) rfl
      (by cases faulty <;> rfl)).2
    cases faulty <;> exact ends

/-! ### The common history and both runs -/

def rootLaunchPrefix (v : ParentCapacityControls.Variant) : Prefix (rules v) 27 :=
  appendPrefix (rootPrefix v) (launchPrefix v) rfl rfl

theorem rootLaunchEnds (v : ParentCapacityControls.Variant) :
    (askPrefix v).state 0 = (rootLaunchPrefix v).state 27 ∧
    (askPrefix v).sender 0 = (rootLaunchPrefix v).sender 27 :=
  ⟨(appendPrefixEnd (rootPrefix v) (launchPrefix v) rfl rfl).1.symm,
    (appendPrefixEnd (rootPrefix v) (launchPrefix v) rfl rfl).2.symm⟩

def commonPrefix (v : ParentCapacityControls.Variant) : Prefix (rules v) 51 :=
  appendPrefix (rootLaunchPrefix v) (askPrefix v) (rootLaunchEnds v).1 (rootLaunchEnds v).2

theorem commonPrefixEnds (v : ParentCapacityControls.Variant) :
    (commonPrefix v).state 51 = pNudged ∧ (commonPrefix v).sender 51 = mailAll :=
  appendPrefixEnd (rootLaunchPrefix v) (askPrefix v) (rootLaunchEnds v).1 (rootLaunchEnds v).2

def fullPrefix (faulty : Bool) : Prefix (rules (arm faulty)) 57 :=
  appendPrefix (commonPrefix (arm faulty)) (forkPrefix faulty)
    (commonPrefixEnds (arm faulty)).1.symm (commonPrefixEnds (arm faulty)).2.symm

theorem fullPrefixEnds (faulty : Bool) :
    (fullPrefix faulty).state 57 = afterDelivery faulty ∧
    (fullPrefix faulty).sender 57 = tailMail faulty := by
  have ends := appendPrefixEnd (commonPrefix (arm faulty)) (forkPrefix faulty)
    (commonPrefixEnds (arm faulty)).1.symm (commonPrefixEnds (arm faulty)).2.symm
  exact ⟨ends.1.trans (forkPrefixEnds faulty).2.2.1, ends.2.trans (forkPrefixEnds faulty).2.2.2⟩

theorem deliveredNoWorker (id : SessionId) (key : EscalationKey) :
    (world forkDelivered).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ :=
  cutNoWorker id key

def originalTail : Runner Original where
  state n := atClock forkDelivered (1 + n)
  sender _ := tailMail false
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact CloseMail.normalLocalStep (settledClockStep (rules := Original) forkDelivered
      (1 + n) rfl rfl rfl rfl deliveredNoWorker) trivial

def mutantTail : Runner (rules .dropsOverdueChildDuty) :=
  pulseTail pNudged (tailMail true) 1 (.fleet enqueueLabel)
    (fun n => ⟨mutantStutters n, rfl, Or.inr (Or.inl trivial)⟩)
    (fun n => ⟨forkClockStep .dropsOverdueChildDuty n, rfl, Or.inr (Or.inl trivial)⟩)

theorem originalTailStarts :
    originalTail.state 0 = (fullPrefix false).state 57 := (fullPrefixEnds false).1.symm

theorem mutantTailStarts :
    mutantTail.state 0 = (fullPrefix true).state 57 := (fullPrefixEnds true).1.symm

def originalRun : Runner Original :=
  (fullPrefix false).join originalTail rfl originalTailStarts (fullPrefixEnds false).2.symm

def mutantRun : Runner (rules .dropsOverdueChildDuty) :=
  (fullPrefix true).join mutantTail rfl mutantTailStarts (fullPrefixEnds true).2.symm

#print axioms cutAttemptCases
#print axioms cutNoWorker
#print axioms cutCurrent
#print axioms forkClockStep
#print axioms clockEnqueueFork
#print axioms idleBlocked
#print axioms cutCandidateEmpty
#print axioms captureKeepsBlockedChoice
#print axioms mutantStutters
#print axioms commitsDuty
#print axioms readsParent
#print axioms ignoresParent
#print axioms paysAndReads
#print axioms settlesParentReply
#print axioms forkPrefix
#print axioms forkPrefixEnds
#print axioms commonPrefix
#print axioms commonPrefixEnds
#print axioms fullPrefix
#print axioms fullPrefixEnds
#print axioms originalTail
#print axioms mutantTail
#print axioms originalRun
#print axioms mutantRun

end

end Engine.V7.Proofs.R12_20.TwoWaking
