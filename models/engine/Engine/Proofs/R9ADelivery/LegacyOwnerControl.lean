import Engine.Proofs.R9ADelivery.DivergentWait
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.FairContinuation.ModelSchedule
import Engine.Proofs.FairContinuation.Script
import Engine.Proofs.R9.DrainConclusionFrame

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open FairContinuation

noncomputable section

private def tick (s : RuleRunner.State) : RuleRunner.State :=
  let f := {s.fleet with now := s.fleet.now + 1}
  {s with fleet := f, native := s.native.captureFleet s.fleet .tick f}

private theorem clockEdge (s : RuleRunner.State) {limits : Limits}
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (ungapped : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (tick s) := by
  refine .fleet s (.native (.tick s.fleet)) (by intro i h; rw [unattached] at h; cases h) ungapped
    trivial (Or.inl rfl) ?_ ?_
  · simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet]
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ _ h
      cases kind <;> cases h
    · rintro _ ⟨kind, id⟩ h
      cases kind <;> cases h

private theorem tickDrainKeepsRows (d : NativeDrain.State) (f t : TimedFleet.State) :
    d.afterFleet f .tick t = d := by
  apply NativeDrain.afterFleetUnchanged
  rintro issue ⟨kind, id⟩
  cases kind <;> exact ⟨rfl, rfl⟩

private theorem tickNativeStable (s : RuleRunner.State)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩)
    (noRelease : s.native.pendingRelease = none) : (tick s).native = s.native := by
  have meters : NativeTiming.meters s.fleet s.native.spent (s.fleet.now + 1) = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    cases found : (world s).daemon.attempts id with
    | none => rfl
    | some a =>
      obtain ⟨key, role, phase⟩ := a
      cases role <;> cases phase <;> first | exact (noWorker id key found).elim | rfl
  simp [tick, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, tickDrainKeepsRows,
    NativeDuties.State.captureFleet, NativeChoice.observesFleet, noRelease, meters]
  generalize s.native = native at noRelease ⊢
  cases native
  simp_all

private def sample (s : RuleRunner.State) (n : Nat) : RuleRunner.State :=
  {s with fleet := {s.fleet with now := s.fleet.now + n}}

private theorem sampleZero (s : RuleRunner.State) : sample s 0 = s := rfl

private theorem sampleGap (s : RuleRunner.State) (n : Nat) : (sample s n).gap = s.gap := rfl

private theorem sampleStep (base : RuleRunner.State) (n : Nat) {limits : Limits}
    (configured : base.native.limits = some limits) (quiet : base.native.pendingInput = none)
    (noRelease : base.native.pendingRelease = none) (gap : base.gap = none) (mode : base.modeIssue = none)
    (noWorker : ∀ id key, (world base).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    RuleRunner.Step Original (sample base n) .daemon (.fleet .tick) (sample base (n + 1)) := by
  let s := sample base n
  have step := clockEdge s configured quiet gap mode
  have exactNative := tickNativeStable s noWorker noRelease
  have same : tick s = sample base (n + 1) := by
    change ({s with fleet := {s.fleet with now := s.fleet.now + 1}, native := (tick s).native} :
      RuleRunner.State) = sample base (n + 1)
    rw [exactNative]
    rfl
  rwa [same] at step

/-- An actual clock continuation from a state with no pending urgent
input, release, or running worker. This does not assert service fairness. -/
def fixedNativeClockContinuation (base : RuleRunner.State) (transport : RuleRunner.SenderState)
    {limits : Limits} (configured : base.native.limits = some limits) (quiet : base.native.pendingInput = none)
    (noRelease : base.native.pendingRelease = none) (gap : base.gap = none) (mode : base.modeIssue = none)
    (noWorker : ∀ id key, (world base).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) : Runner Original where
  state := sample base
  owner _ := .daemon
  event _ := .fleet .tick
  sender _ := transport
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact ⟨sampleStep base n configured quiet noRelease gap mode noWorker, rfl,
      Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, sample, quiet]))⟩

theorem fixedNativeClockStartsAt (base : RuleRunner.State) (transport : RuleRunner.SenderState)
    {limits : Limits} (configured : base.native.limits = some limits) (quiet : base.native.pendingInput = none)
    (noRelease : base.native.pendingRelease = none) (gap : base.gap = none) (mode : base.modeIssue = none)
    (noWorker : ∀ id key, (world base).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    (fixedNativeClockContinuation base transport configured quiet noRelease gap mode noWorker).state 0 = base :=
  sampleZero base

#print axioms fixedNativeClockContinuation
#print axioms fixedNativeClockStartsAt

/-- This continuation takes actual clock edges from the checked abort
state. Temporal fairness is a separate obligation from these edges. -/
def lateReverseLegacyClockTail (merge : OpaqueMerge.State) (transport : RuleRunner.SenderState) : Runner Original where
  state := sample (lateReverseAborted merge)
  owner _ := .daemon
  event _ := .fleet .tick
  sender _ := transport
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    obtain ⟨configured, quiet, noRelease, gap, mode, _, noWorker⟩ := lateReverseAbortedCanIdle merge
    exact ⟨sampleStep (lateReverseAborted merge) n configured quiet noRelease gap mode noWorker, rfl,
      Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, sample, quiet]))⟩


private abbrev grant : RuleRunner.RequestRef := .grant 3
private theorem grantIsNotWork (id : Nat) : grant ≠ .work id := by intro h; cases h

private def offeredGrant : RuleRunner.SenderState := {offered := put (fun _ => none) grant (some ())}
private def arrivedGrant : RuleRunner.SenderState := {offeredGrant with arrived := put (fun _ => none) grant (some ())}
private def receivedGrant : RuleRunner.SenderState := {
  arrivedGrant with
  reply := put arrivedGrant.reply grant (some (.grant (.committed ⟨0, 2⟩)))
  offered := put arrivedGrant.offered grant none
  arrived := put arrivedGrant.arrived grant none
  expired := put arrivedGrant.expired grant none }

private def prefixEvent : Nat → RuleRunner.Event
  | 31 => .sender (.offer grant)
  | 32 => .sender (.arrive grant)
  | 33 => .sender (.receive grant)
  | n => lateReverseTapeEvent n

private def prefixOwner : Nat → Part
  | 31 => .dispatch
  | 32 | 33 => .daemon
  | n => lateReverseTapeOwner n

private def prefixSender : Nat → RuleRunner.SenderState
  | 32 => offeredGrant
  | 33 => arrivedGrant
  | n => if 34 ≤ n then receivedGrant else {}

private def prefixSenderEvent : Nat → Option RuleRunner.SenderAction
  | 31 => some (.offer grant)
  | 32 => some (.arrive grant)
  | 33 => some (.receive grant)
  | _ => none

private theorem prefixEdge (merge : OpaqueMerge.State) (n : Nat) (within : n < 34) :
    ComposedStep Original (lateReverseTapeState merge n) (prefixSender n) (prefixOwner n)
      (prefixEvent n) (prefixSenderEvent n) (lateReverseTapeState merge (n + 1)) (prefixSender (n + 1)) := by
  by_cases native : n < 31
  · have beforeSender (m : Nat) (early : m ≤ 31) : prefixSender m = {} := by
      unfold prefixSender
      split <;> try omega
      simp [show ¬ 34 ≤ m by omega]
    have sameEvent : prefixEvent n = lateReverseTapeEvent n := by unfold prefixEvent; split <;> first | rfl | omega
    have sameOwner : prefixOwner n = lateReverseTapeOwner n := by unfold prefixOwner; split <;> first | rfl | omega
    have noSender : prefixSenderEvent n = none := by unfold prefixSenderEvent; split <;> first | rfl | omega
    rw [sameEvent, sameOwner, noSender, beforeSender n (by omega), beforeSender (n + 1) (by omega)]
    exact lateReverseTapeEdge merge n native
  have lower : 31 ≤ n := by omega
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le lower
  rcases offset with _ | _ | _ | offset
  · refine ⟨rfl, ⟨rfl, .offer {} grant grantIsNotWork ?_ ?_ rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    · intro h; cases h
    · intro h; cases h
  · exact ⟨rfl, ⟨rfl, .arrive offeredGrant grant grantIsNotWork rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
  · refine ⟨rfl, ⟨rfl, .receive arrivedGrant grant (.grant (.committed ⟨0, 2⟩))
      grantIsNotWork ?_ rfl rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    intro h; cases h
  · omega

def lateReversePrefix (merge : OpaqueMerge.State) : Prefix Original 34 where
  state := lateReverseTapeState merge
  sender := prefixSender
  event := prefixEvent
  owner := prefixOwner
  senderEvent := prefixSenderEvent
  valid := prefixEdge merge

private theorem clockTailStartsAtAbort (merge : OpaqueMerge.State) :
    (lateReverseLegacyClockTail merge receivedGrant).state 0 = lateReverseAborted merge :=
  sampleZero (lateReverseAborted merge)

private theorem tapeEndsAtAbort (merge : OpaqueMerge.State) :
    (lateReversePrefix merge).state 34 = lateReverseAborted merge := rfl

private theorem clockTailJoinsTape (merge : OpaqueMerge.State) :
    (lateReverseLegacyClockTail merge receivedGrant).state 0 = (lateReversePrefix merge).state 34 :=
  (clockTailStartsAtAbort merge).trans (tapeEndsAtAbort merge).symm

def lateReverseRun (merge : OpaqueMerge.State) : Runner Original :=
  (lateReversePrefix merge).join (lateReverseLegacyClockTail merge receivedGrant) rfl
    (clockTailJoinsTape merge) rfl

theorem lateReverseRunFirstExecutable (merge : OpaqueMerge.State) :
    FirstExecutable (lateReverseRun merge) 30 ⟨0, 0⟩ (.work 9) := by
  unfold lateReverseRun
  have shares := ((lateReversePrefix merge).joinBefore (lateReverseLegacyClockTail merge receivedGrant) rfl
    (clockTailJoinsTape merge) rfl).1
  obtain ⟨first, earlier⟩ := lateReverseTapeFirstExecutable merge
  refine ⟨?_, ?_⟩
  · rw [(shares 30 (by decide)).1]
    exact first
  · intro j before
    rw [(shares j (by omega)).1]
    exact earlier j before

#print axioms lateReversePrefix
#print axioms lateReverseRun
#print axioms lateReverseRunFirstExecutable
#print axioms lateReverseLegacyClockTail

private def root : EscalationKey := ⟨0, 0⟩
private def heldSlot : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
private def finalIssue : Issue :=
  { row := ⟨.in_progress, true, ⟨2, 0⟩⟩, modeEpoch := 3, stepless := false,
    closeBasis := {issueRevision := 2, results := put (put (fun _ => none) ⟨0, 2⟩ (some .holds)) ⟨0, 2⟩ none} }

private theorem absent {α : Type} {entry : Option α} (empty : entry = none) {x : α} (someEntry : entry = some x) : False := by
  rw [empty] at someEntry
  cases someEntry

private theorem putOnly {α : Type} {rows : Table Nat α} {key id : Nat} {value found : α}
    (single : rows = put (fun _ => none) key (some value)) (present : rows id = some found) : id = key := by
  by_cases same : id = key
  · exact same
  · rw [single] at present
    simp [put, same] at present

structure IdleFleet (f : TimedFleet.State) : Prop where
  full : f.fleet.occupied.length = f.fleet.engine.capacity
  occupied : f.fleet.occupied = [heldSlot]
  grant : f.fleet.grants = put (fun _ => none) 3 (some heldSlot)
  reply : f.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩)
  keptIssue : ∃ row, (NativeDuties.world f).dispatch.issues 0 = some row ∧ row.key 0 = root ∧ row.active
  release : f.fleet.release = .ready 0
  starts : f.starts = put (fun _ => none) 3 (some ⟨root, .architect, 1⟩)
  running : f.results 3 = some (.running 0)
  work : ∀ i req, (NativeDuties.world f).dispatch.work i req = none
  workRequests : ∀ id, f.fleet.workRequests id = none
  terminal : ∀ id, f.fleet.finalRequests id = none
  reports : ∀ id, (NativeDuties.world f).agents.reports id = none
  decisions : ∀ id, (NativeDuties.world f).agents.decisions id = none
  asked : ∀ id ask, (NativeDuties.world f).agents.personAskIntents id = some ask →
    (NativeDuties.world f).dispatch.personAsks id = some ask
  noOverdueQueue : ∀ key now, key.cause = .childOverdue → key.current (NativeDuties.world f) →
    f.fleet.engine.firstOrRearmed key now → f.fleet.engine.pending key ≠ none
  noRepeatedFailure : ∀ key, f.fleet.engine.retries key = none
  pendingAlreadyWritten : ∀ key d, f.fleet.engine.pending key = some d → f.fleet.engine.owed key ≠ none
  choices : ∀ k, f.fleet.engine.parentChoices k = none
  parentDecisions : ∀ k, f.fleet.engine.decisions k = none
  owedCurrent : ∀ key, (f.fleet.engine.owed key).isSome → key.current (NativeDuties.world f)

private theorem idleIssues (merge : OpaqueMerge.State) (n : Nat) :
    (NativeDuties.world (sample (lateReverseAborted merge) n).fleet).dispatch.issues =
      put (fun _ => none) 0 (some finalIssue) := by
  funext i
  by_cases same : i = 0
  · subst i; rfl
  · rw [show put (fun _ => none) 0 (some finalIssue) i = none by simp [put, same]]
    exact lateReverseAbortedHasNoOtherIssue merge i same

private theorem idleFleet (merge : OpaqueMerge.State) (n : Nat) :
    IdleFleet (sample (lateReverseAborted merge) n).fleet := by
  constructor <;> try (intros; rfl)
  case keptIssue => exact ⟨finalIssue, rfl, rfl, Or.inl rfl⟩
  case asked =>
    intro id ask authored
    have matched :
        (world (lateReverseAborted merge)).agents.personAskIntents id =
          (world (lateReverseAborted merge)).dispatch.personAsks id := by rfl
    exact matched.symm.trans authored
  case noOverdueQueue =>
    intro key _ _ current
    have link := current.1
    have parentMissing (i : Nat) : (world (lateReverseAborted merge)).dispatch.parents i = none := by
      change put (fun _ => none) 0 none i = none
      by_cases same : i = 0 <;> simp [put, same]
    change (world (lateReverseAborted merge)).dispatch.parents key.child.issue = some key.parent.issue at link
    rw [parentMissing] at link
    cases link
  case pendingAlreadyWritten => intro key d found; cases found
  case owedCurrent => intro key found; cases found

private theorem idleNoNativeOwner (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey) :
    ¬ RuleRunner.nativeDeciderOwns (sample (lateReverseAborted merge) n).native.drain
      (sample (lateReverseAborted merge) n).fleet key := by
  rintro ⟨row, found, _, native, _⟩
  change (NativeDuties.world (sample (lateReverseAborted merge) n).fleet).dispatch.issues key.issue = some row at found
  have issue : key.issue = 0 := putOnly (idleIssues merge n) found
  rw [issue, idleIssues merge n] at found
  have same : finalIssue = row := Option.some.inj found
  subst row
  cases native

def TimedNeed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ DispatchHandler e ∨ (∃ key id, e = .start key id) ∨
  (∃ id, e = .base (.engine (.engine (.commitAsk id)))) ∨
  (∃ id duty, e = .base (.work (.enqueue id duty)))

private theorem labelRoutes {label : RuleRunner.Event} {e : TimedFleet.Event}
    (actual : timedEvent label = some e) (service : TimedNeed e) :
    label = .fleet e ∨ label = .gap (.fleet e) := by
  cases label <;> try contradiction
  case fleet e' => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj actual))
  case gap actualEvent =>
    cases actualEvent <;> try contradiction
    exact Or.inr (congrArg (fun x => RuleRunner.Event.gap (.fleet x)) (Option.some.inj actual))
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at actual
    subst e
    simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case dutyInput selected _ =>
    cases selected <;> try contradiction
    have same := Option.some.inj actual
    subst e
    simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case duties actualEvent =>
    cases actualEvent <;> try contradiction
    all_goals try (cases ‹NativeDuties.Duty› <;> try contradiction)
    all_goals
      have same := Option.some.inj actual
      subst e
      simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  all_goals
    have same := Option.some.inj actual
    subst e
    simp [TimedNeed, DaemonHandler, DispatchHandler] at service

private theorem noAdmission {f : TimedFleet.State} {part : Part} {e : Admission.Action} {t : Admission.State}
    (idle : IdleFleet f) (service : TimedNeed (.base (.admission e)))
    (move : Admission.Step f.fleet.admission part e t) : False := by
  cases move <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case reserve =>
    have room : f.fleet.occupied.length < f.fleet.engine.capacity := by assumption
    exact (Nat.lt_irrefl _) (idle.full ▸ room)
  case answer =>
    expose_names
    have same := putOnly idle.grant sent
    subst id
    cases idle.reply.symm.trans unanswered
  case release =>
    expose_names
    change r ∈ f.fleet.occupied at held
    rw [idle.occupied] at held
    have same := List.mem_singleton.mp held
    subst r
    rcases reason with ⟨why, refused⟩ | ⟨row, atIssue, bad⟩
    · cases idle.reply.symm.trans refused
    · obtain ⟨known, stored, key, active⟩ := idle.keptIssue
      have same := Option.some.inj (stored.symm.trans atIssue)
      subst known
      rcases bad with different | done | backlog | icebox | triage
      · exact different key
      all_goals
        rcases active with active | active | active | active <;>
          first | exact IssueStatus.noConfusion (done.symm.trans active)
                | exact IssueStatus.noConfusion (backlog.symm.trans active)
                | exact IssueStatus.noConfusion (icebox.symm.trans active)
                | exact IssueStatus.noConfusion (triage.symm.trans active)

private theorem noEngine {s : RuleRunner.State} {part : Part} {e : Engine.V7.Action} {t : Engine.V7.State}
    {after : TimedFleet.State} (cfg : s.native.limits = some {})
    (noAdmittedOwner : ∀ key, s.fleet.fleet.hasAdmittedSlot key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (noCurrentOwner : ∀ key, s.fleet.current key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (idle : IdleFleet s.fleet) (service : TimedNeed (.base (.engine e)))
    (move : Engine.V7.Step s.fleet.fleet.engine part e t)
    (permit : Original.permitsNativeFleet s (.base (.engine e)) after) :
    False := by
  cases move <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case engine =>
    cases ‹Move _ _ _ _› <;> try solve | simp at service
    case wakePersonWait =>
      simp [RuleRunner.Rules.permitsNativeFleet, cfg] at permit
      obtain ⟨_, _, ask, _, _, _, _, held, owner | mutant⟩ := permit
      · exact noAdmittedOwner ask.key held owner
      · cases mutant
    case nudgeArchitect =>
      simp only [RuleRunner.Rules.permitsNativeFleet, cfg] at permit
      obtain ⟨_, ⟨owed, _, _, _, current, _, native⟩, _⟩ := permit
      exact noCurrentOwner owed.key current native.1
    case commitAsk =>
      expose_names
      exact absent fresh (idle.asked id ask authored)
  case overdueChild =>
    exact idle.noOverdueQueue _ _ (by assumption) (by assumption) (by assumption) (by assumption)
  case reportRepeatedFailure => exact absent (idle.noRepeatedFailure _) (by assumption)
  case commitDuty => exact idle.pendingAlreadyWritten _ _ (by assumption) (by assumption)
  case refuseStaleDuty => exact idle.pendingAlreadyWritten _ _ (by assumption) (by assumption)
  case rearmDuty => exact idle.pendingAlreadyWritten _ _ (by assumption) (by assumption)
  case commitParentChoice => exact absent (idle.choices _) (by assumption)
  case cancelParentChoice =>
    exact ‹¬ ParentDutyKey.current _ _› (idle.owedCurrent _ (by assumption))
  case commitParentEffect => exact absent (idle.parentDecisions _) (by assumption)
  case stopForChild => exact absent (idle.choices _) (by assumption)

private theorem noWork {f : TimedFleet.State} {part : Part} {e : WorkAction} {t : WorkState}
    (idle : IdleFleet f) (service : TimedNeed (.base (.work e))) (move : WorkStep f.fleet.work part e t) : False := by
  cases move <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case enqueue =>
    expose_names
    cases duty with
    | deliver report =>
      obtain ⟨_, _, present, _⟩ := ‹(DispatchDuty.deliver report).effect.ready _›
      exact absent (idle.reports report) present
    | commit issue k =>
      obtain ⟨_, _, _, _, _, _, authored, _⟩ := ‹(DispatchDuty.commit issue k).effect.ready _›
      exact absent (idle.decisions issue) authored
  all_goals exact absent (idle.workRequests _) (by assumption)

private theorem notPending {s : TimedFleet.State} {id : Nat} {ticket : StartClock}
    (idle : IdleFleet s) (pending : s.pending id ticket) : False := by
  have same := putOnly idle.starts pending.1
  subst id
  cases idle.running.symm.trans pending.2.1

private theorem startHasSlot {s t : Fleet.State} {p : Part} {k : EscalationKey} {id : SessionId}
    (step : Fleet.Step s p (.engine (.retryArchitect k id)) t) : s.hasAdmittedSlot k := by
  cases step
  exact (‹s.engineGate (.retryArchitect k id)›).2

private theorem workerHasSlot {s t : Fleet.State} {p : Part} {k : EscalationKey} {id : SessionId}
    (step : Fleet.Step s p (.engine (.workerIntent k id)) t) : s.hasAdmittedSlot k := by
  cases step
  exact (‹s.engineGate (.workerIntent k id)›).2

private theorem noTimed {s : RuleRunner.State} {t : TimedFleet.State} {part : Part} {e : TimedFleet.Event}
    (cfg : s.native.limits = some {}) (idle : IdleFleet s.fleet) (service : TimedNeed e)
    (noAdmittedOwner : ∀ key, s.fleet.fleet.hasAdmittedSlot key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (noCurrentOwner : ∀ key, s.fleet.current key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (step : TimedFleet.Step s.fleet part e t) (permit : Original.permitsNativeFleet s e t) : False := by
  have aux {f g : TimedFleet.State} {p ev} (step : TimedFleet.Step f p ev g)
      (pre : f = s.fleet) (idle : IdleFleet f) (service : TimedNeed ev)
      (permit : Original.permitsNativeFleet s ev g) : False := by
    cases step <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at service
    case base =>
      cases ‹Fleet.Step _ _ _ _› <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at service
      case admission => exact noAdmission idle service (by assumption)
      case engine =>
        subst f
        exact noEngine cfg noAdmittedOwner noCurrentOwner idle service (by assumption) permit
      case work => exact noWork idle service (by assumption)
      case terminal =>
        cases ‹TerminalStep _ _ _ _› <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at service
        all_goals exact absent (idle.terminal _) (by assumption)
    case start =>
      simp [RuleRunner.Rules.permitsNativeFleet, cfg] at permit
      exact noAdmittedOwner _ (pre ▸ startHasSlot (by assumption)) permit.2.2.2.1
    case worker =>
      simp [RuleRunner.Rules.permitsNativeFleet, cfg] at permit
      exact noAdmittedOwner _ (pre ▸ workerHasSlot (by assumption)) permit.2.2.2.1
    case send => exact notPending idle (by assumption)
    case timeout => exact notPending idle (by assumption)
    case retire => exact notPending idle (by assumption)
    case finishRelease =>
      cases ‹Fleet.Step _ _ _ _›
      cases idle.release.symm.trans (by assumption : _ = .active _)
  exact aux step rfl idle service permit

private theorem noPlain {s t : RuleRunner.State} {part : Part} {e : TimedFleet.Event}
    (cfg : s.native.limits = some {}) (idle : IdleFleet s.fleet) (service : TimedNeed e)
    (noAdmittedOwner : ∀ key, s.fleet.fleet.hasAdmittedSlot key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (noCurrentOwner : ∀ key, s.fleet.current key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (step : RuleRunner.Step Original s part (.fleet e) t) : False := by
  cases step
  case fleet => exact noTimed cfg idle service noAdmittedOwner noCurrentOwner (Audit.originalStep (by assumption)) (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact noTimed cfg idle service noAdmittedOwner noCurrentOwner (by assumption) (by assumption)
    | contradiction
    | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at service)
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with raw | ⟨_, observed⟩
    · exact noTimed cfg idle service noAdmittedOwner noCurrentOwner raw (by assumption)
    · cases observed <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem stepGap {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.gap e) t) :
    ∃ cursor, s.gap = some cursor := by
  cases step <;> exact ⟨_, by assumption⟩

theorem quietFleetHasNoTimedOffer {s t : RuleRunner.State} {p e label}
    (configured : s.native.limits = some {}) (gap : s.gap = none) (idle : IdleFleet s.fleet)
    (noAdmittedOwner : ∀ key, s.fleet.fleet.hasAdmittedSlot key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (noCurrentOwner : ∀ key, s.fleet.current key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (need : TimedNeed e) (selected : timedEvent label = some e)
    (step : RuleRunner.Step Original s p label t) : False := by
  rcases labelRoutes selected need with rfl | rfl
  · exact noPlain configured idle need noAdmittedOwner noCurrentOwner step
  · obtain ⟨_, found⟩ := stepGap step
    cases gap.symm.trans found

#print axioms IdleFleet
#print axioms TimedNeed
#print axioms quietFleetHasNoTimedOffer

private abbrev sealedTail (merge : OpaqueMerge.State) := lateReverseLegacyClockTail merge receivedGrant
private abbrev sealedSample (merge : OpaqueMerge.State) (n : Nat) := sample (lateReverseAborted merge) n

private theorem onlyAttempt (merge : OpaqueMerge.State) (n id : Nat) {a : Attempt}
    (found : (world (sealedSample merge n)).daemon.attempts id = some a) :
    id = 3 ∧ a = ⟨root, .architect, .running⟩ := by
  by_cases same : id = 3
  · subst id
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · change put (put (fun _ => none) 3 (some (⟨root, .architect, .pending⟩ : Attempt)))
      3 (some ⟨root, .architect, .running⟩) id = some a at found
    simp [put, same] at found

private theorem control (merge : OpaqueMerge.State) (n issue : Nat) :
    ((sealedSample merge n).native.drain.ledger (sealedSample merge n).fleet issue).toControl =
      (if issue = 0 then {phase := .active .a1, epoch := 3} else {}) := by
  by_cases same : issue = 0
  · subst issue
    rfl
  · have absent : (sealedSample merge n).native.drain.control issue = none := by
      change put (put (put (put (fun _ => none) 0 (some _)) 0 (some _)) 0 (some _))
        0 (some _) issue = none
      simp [put, same]
    have missing : (world (sealedSample merge n)).dispatch.issues issue = none := by
      rw [idleIssues merge n]
      simp [put, same]
    change ((sealedSample merge n).native.drain.control issue).getD
      ((((world (sealedSample merge n)).dispatch.issues issue).map _).getD _) = _
    rw [absent, missing]
    simp [same]

private theorem notDraining (merge : OpaqueMerge.State) (n issue : Nat) {old target : OpaqueModeDrain.Mode}
    (phase : IssueDrainPhase (sealedSample merge n) issue old target) : False := by
  have active := congrArg NativeDrain.Control.phase (control merge n issue)
  split at active <;> cases active.symm.trans phase

private theorem notDown (merge : OpaqueMerge.State) (n issue : Nat)
    (down : ((sealedSample merge n).native.drain.ledger (sealedSample merge n).fleet issue).process = .crashed) : False := by
  have running := congrArg NativeDrain.Control.process (control merge n issue)
  split at running <;> cases running.symm.trans down

private theorem stepRequest {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.request e) t) :
    ∃ c, s.request = some c := by cases step; exact ⟨_, by assumption⟩
private theorem stepMode {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.mode e) t) :
    ∃ i, s.modeIssue = some i := by cases step; exact ⟨_, by assumption⟩
private theorem recoverSaved {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.recoverReady id) t) : ∃ frame, s.native.savedReady id = some frame := by
  cases step; exact ⟨_, by assumption⟩
private theorem retireSaved {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.retireReady id) t) : ∃ frame, s.native.savedReady id = some frame := by
  cases step; exact ⟨_, by assumption⟩
private theorem workerDueRunning {s t : RuleRunner.State} {p id since}
    (step : RuleRunner.Step Original s p (.workerClock (.due id since)) t) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem workerExhaustRunning {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.workerClock (.exhaust id)) t) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem workerSourceRunning {s t : RuleRunner.State} {p id since owed}
    (step : RuleRunner.Step Original s p (.workerDueSource (.commit id since owed)) t) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem sessionFailure {s t : RuleRunner.State} {p id seq owed}
    (step : RuleRunner.Step Original s p (.duties (.session id seq owed)) t) :
    ∃ key, s.native.duties.failures id = some ⟨key, seq⟩ := by
  cases step
  cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem finalizedOutcome {s t : RuleRunner.State} {p key result owed}
    (step : RuleRunner.Step Original s p (.duties (.finalized key result owed)) t) :
    s.native.finalization.outcomes key = some result := by
  cases step
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeFinalization.Step _ _ _ _ _ _›
    assumption
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case dropFinalization => cases ‹Original.fleet = .dropsFinalizationRecord›
private theorem publishRecorded {s t : RuleRunner.State} {p key result}
    (step : RuleRunner.Step Original s p (.finalization (.publish key result)) t) :
    s.native.finalization.recorded key = some result := by
  cases step
  cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
  assumption

private theorem noIdleChoice (merge : OpaqueMerge.State) (n : Nat) {s : RuleRunner.State} {p key owed}
    (step : RuleRunner.Step Original (sealedSample merge n) p (.openChoice key owed) s) : False := by
  have idle : NativeChoice.idleScope (sealedSample merge n).fleet key := by
    cases step <;> first | assumption | contradiction
  obtain ⟨row, found, same, _⟩ := idle.1
  have issue : key.issue = 0 := putOnly (idleIssues merge n) found
  have recorded : (world (sealedSample merge n)).dispatch.issues key.issue = some finalIssue := by
    rw [issue, idleIssues merge n]
    rfl
  have exactRow := Option.some.inj (recorded.symm.trans found)
  subst row
  have sameRoot : key = root := same.trans (by rw [issue]; rfl)
  subst key
  exact idle.2.2.2.2 (.work 9) ⟨_, rfl, rfl, rfl⟩

private theorem noSilentReplace (merge : OpaqueMerge.State) (n id attempt : Nat) {t : RuleRunner.State}
    (step : RuleRunner.Step Original (sealedSample merge n) .daemon (.replaceSilent id attempt) t) : False := by
  obtain ⟨owed, _, _, _, _, _, _, _, _, read, _, _⟩ := step.replacedDeliveredDuty
  change (none : Option EscalationKey) = some owed.key at read
  cases read

private theorem noOlderRetirement (merge : OpaqueMerge.State) (n id : Nat) {t : RuleRunner.State}
    (step : RuleRunner.Step Original (sealedSample merge n) .daemon (.retireOlder id) t) : False := by
  obtain ⟨_, attempt, row, found, current, older, _, _⟩ := step.retireOlderEffect
  have same := (onlyAttempt merge n id found).2
  subst attempt
  have actual : (world (sealedSample merge n)).dispatch.issues 0 = some finalIssue := by
    rw [idleIssues merge n]
    rfl
  have exactRow := Option.some.inj (current.symm.trans actual)
  subst row
  rcases older with earlier | stale
  · exact (Nat.lt_irrefl 0) earlier
  · exact idleNoNativeOwner merge n root stale.2.2.1

private theorem drainGuard {s t : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (step : NativeDrain.Step s f p e t g) :
    match e with
    | .cancelStart issue _ | .authorizeStartCancellation issue _ => NativeDrain.InDrain s f issue
    | .finishSwitch issue _ owner => ∃ old, (s.ledger f issue).phase = .draining old owner
    | .abortSwitch issue _ => ∃ old target, (s.ledger f issue).phase = .draining old target
    | .boot issue => (s.ledger f issue).process = .crashed
    | _ => True := by
  cases step <;> first | exact True.intro | assumption | exact ⟨_, by assumption⟩ | exact ⟨_, _, by assumption⟩

structure QuietLegacyState (s : RuleRunner.State) : Prop where
  configured : s.native.limits = some {}
  gap : s.gap = none
  request : s.request = none
  attachment : s.modeIssue = none
  idle : IdleFleet s.fleet
  noAdmittedOwner : ∀ key, s.fleet.fleet.hasAdmittedSlot key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key
  noCurrentOwner : ∀ key, s.fleet.current key → ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key
  noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩
  noFailure : ∀ id, s.native.duties.failures id = none
  noNudge : ∀ id attempt next, ¬ RuleRunner.Step Original s .daemon (.replaceSilent id attempt) next
  noDrain : ∀ issue owner target, ¬ IssueDrainPhase s issue owner target
  noRetirement : ∀ id next, ¬ RuleRunner.Step Original s .daemon (.retireOlder id) next
  noSaved : ∀ id, s.native.savedReady id = none
  noCancelled : ∀ id, s.native.drain.workerCancellations id = none
  noOutcome : ∀ key, s.native.finalization.outcomes key = none
  noFinalReply : ∀ key, s.native.finalization.recorded key = none
  up : ∀ issue, (s.native.drain.ledger s.fleet issue).process ≠ .crashed
  noChoice : ∀ key owed next, ¬ RuleRunner.Step Original s .dispatch (.openChoice key owed) next

#print axioms QuietLegacyState

private theorem legacyNoNativeOffer {s : RuleRunner.State} (quiet : QuietLegacyState s) {part selects}
    (need : NativeNeed part selects) {e next} (selected : selects e)
    (step : RuleRunner.Step Original s part e next) : False := by
  have noTimed {ev lbl p t} (needed : TimedNeed ev) (label : timedEvent lbl = some ev)
      (actual : RuleRunner.Step Original s p lbl t) :=
    quietFleetHasNoTimedOffer quiet.configured quiet.gap quiet.idle quiet.noAdmittedOwner quiet.noCurrentOwner needed label actual
  cases need with
  | daemonTimed e tagged => exact noTimed (Or.inl tagged) selected step
  | dispatchTimed e tagged => exact noTimed (Or.inr (Or.inl tagged)) selected step
  | start key =>
    obtain ⟨id, label⟩ := selected
    exact noTimed (Or.inr (Or.inr (Or.inl ⟨key, id, rfl⟩))) label step
  | enqueue duty =>
    obtain ⟨id, label⟩ := selected
    exact noTimed (Or.inr (Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩)))) label step
  | commitAsk id => exact noTimed (Or.inr (Or.inr (Or.inr (Or.inl ⟨id, rfl⟩)))) selected step
  | endObsolete id => subst e; obtain ⟨_, found⟩ := stepGap step; cases quiet.gap.symm.trans found
  | retry id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases quiet.request.symm.trans found
  | receive id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases quiet.request.symm.trans found
  | publishReply id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases quiet.request.symm.trans found
  | reconnect => obtain ⟨mark, rfl⟩ := selected; obtain ⟨_, found⟩ := stepGap step; cases quiet.gap.symm.trans found
  | expire id =>
    subst e
    obtain ⟨_, _, pending, _, _, _⟩ := step.queueExpiry
    exact notPending quiet.idle pending
  | workerDue id since =>
    subst e
    obtain ⟨key, running⟩ := workerDueRunning step
    exact quiet.noWorker id key running
  | workerExhaust id =>
    subst e
    obtain ⟨key, running⟩ := workerExhaustRunning step
    exact quiet.noWorker id key running
  | workerSource id since =>
    obtain ⟨_, rfl⟩ := selected
    obtain ⟨key, running⟩ := workerSourceRunning step
    exact quiet.noWorker id key running
  | session id seq => obtain ⟨_, rfl⟩ := selected; obtain ⟨_, found⟩ := sessionFailure step; cases (quiet.noFailure id).symm.trans found
  | silent id attempt => subst e; exact quiet.noNudge id attempt next step
  | cancel issue id =>
    subst e
    obtain ⟨_, old, target, phase⟩ := drainGuard step.drainEffect
    exact quiet.noDrain issue old target phase
  | authorizeCancel issue id =>
    subst e
    obtain ⟨_, old, target, phase⟩ := drainGuard step.drainEffect
    exact quiet.noDrain issue old target phase
  | retire id => subst e; exact quiet.noRetirement id next step
  | recoverReady id => subst e; obtain ⟨_, found⟩ := recoverSaved step; cases (quiet.noSaved id).symm.trans found
  | retireReady id => subst e; obtain ⟨_, found⟩ := retireSaved step; cases (quiet.noSaved id).symm.trans found
  | carriedWorkerNudge attempt owed =>
    subst e
    have enabled (move : RuleRunner.Step Original s .daemon (.applyCarriedWorkerNudge attempt owed) next) :
        ∃ stamp, s.carriedWorkerNudgeEnabled attempt owed stamp := by cases move; exact ⟨_, by assumption⟩
    obtain ⟨_, _, found, _⟩ := enabled step
    cases (quiet.noCancelled attempt).symm.trans found
  | finalized key result => obtain ⟨_, rfl⟩ := selected; cases (quiet.noOutcome key).symm.trans (finalizedOutcome step)
  | publishFinal key result => subst e; cases (quiet.noFinalReply key).symm.trans (publishRecorded step)
  | drainBoot issue => subst e; exact quiet.up issue (drainGuard step.drainEffect)
  | attachedBoot => subst e; obtain ⟨_, found⟩ := stepMode step; cases quiet.attachment.symm.trans found
  | choice key => obtain ⟨owed, rfl⟩ := selected; exact quiet.noChoice key owed next step

private theorem sealedQuiet (merge : OpaqueMerge.State) (n : Nat) : QuietLegacyState (sealedSample merge n) := by
  have configured : (sealedSample merge n).native.limits = some {} := (lateReverseAbortedCanIdle merge).1
  have gap : (sealedSample merge n).gap = none :=
    (sampleGap _ n).trans (lateReverseAbortedCanIdle merge).2.2.2.1
  have noWorker (id : Nat) (key : EscalationKey)
      (running : (world (sealedSample merge n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False := by
    cases (onlyAttempt merge n id running).2
  exact ⟨configured, gap, rfl, rfl,
    idleFleet merge n, (fun key _ => idleNoNativeOwner merge n key), (fun key _ => idleNoNativeOwner merge n key),
    noWorker, (by intro; rfl), noSilentReplace merge n, (fun i _ _ => notDraining merge n i),
    (fun id _ => noOlderRetirement merge n id), (by intro; rfl), (by intro; rfl),
    (by intro; rfl), (by intro; rfl), notDown merge n, (fun _ _ _ => noIdleChoice merge n)⟩

private theorem noNativeOffer (merge : OpaqueMerge.State) (n : Nat) {part selects}
    (need : NativeNeed part selects) {e next} (selected : selects e)
    (step : RuleRunner.Step Original (sealedSample merge n) part e next) : False :=
  legacyNoNativeOffer (sealedQuiet merge n) need selected step

private theorem legacyNoScopedOffer {s : RuleRunner.State} (quiet : QuietLegacyState s) {selects}
    (need : ScopedNeed selects) {e next} (selected : selects s e)
    (step : RuleRunner.Step Original s .dispatch e next) : False := by
  cases need with
  | conclusion issue epoch =>
    change (∃ target, e = .drain (.finishSwitch issue epoch target)) ∨ e = .drain (.abortSwitch issue epoch) ∨ _ at selected
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · obtain ⟨old, phase⟩ := drainGuard step.drainEffect
      exact quiet.noDrain issue old _ phase
    · obtain ⟨old, target, phase⟩ := drainGuard step.drainEffect
      exact quiet.noDrain issue old target phase
    · cases quiet.attachment.symm.trans attached
  | nativeDisposition issue epoch address source =>
    obtain ⟨⟨old, target, phase⟩, _⟩ := selected
    exact quiet.noDrain issue old target phase
  | attachedDisposition issue epoch source => cases quiet.attachment.symm.trans selected.1
  | dutyDisposition issue epoch duty =>
    obtain ⟨_, _, _, _, _, _, target, phase, _⟩ := selected
    exact quiet.noDrain issue .a2 target phase
  | preTicketCancellation issue attempt source =>
    obtain ⟨_, _, ⟨_, old, target, phase⟩, _⟩ := selected
    exact quiet.noDrain issue old target phase
  | rejectDecision obligation decision =>
    exact absent (quiet.idle.decisions obligation) selected.1.2.1

private theorem noScopedOffer (merge : OpaqueMerge.State) (n : Nat) {selects}
    (need : ScopedNeed selects) {e next} (selected : selects (sealedSample merge n) e)
    (step : RuleRunner.Step Original (sealedSample merge n) .dispatch e next) : False :=
  legacyNoScopedOffer (sealedQuiet merge n) need selected step

private theorem noRunnableSettledSender {s : RuleRunner.State} {before next : RuleRunner.SenderState}
    {p action} (step : RuleRunner.SenderStep s before p action next)
    (idle : ∀ req, before.offered req = none) (noneExpired : ∀ req, before.expired req = none)
    (received : ∀ req, (∀ id, req ≠ .work id) → RuleRunner.RequestRecorded s req → before.reply req ≠ none) :
    match action with
    | .offer _ | .arrive _ | .receive _ | .retry _ => False
    | _ => True := by
  cases step <;> try exact True.intro
  case offer => expose_names; exact received req nonWork recorded fresh
  case arrive => expose_names; cases (idle req).symm.trans offered
  case receive => expose_names; cases (idle req).symm.trans offered
  case retry => expose_names; cases (noneExpired req).symm.trans expired

private theorem noSenderOffer (merge : OpaqueMerge.State) (n : Nat) {p action}
    (need : SenderNeed p action) {next}
    (step : RuleRunner.SenderStep (sealedSample merge n) receivedGrant p action next) : False := by
  have idle (req : RuleRunner.RequestRef) : receivedGrant.offered req = none := by
    by_cases same : req = grant <;> simp [receivedGrant, offeredGrant, arrivedGrant, put, same]
  have noneExpired (req : RuleRunner.RequestRef) : receivedGrant.expired req = none := by
    by_cases same : req = grant <;> simp [receivedGrant, offeredGrant, arrivedGrant, put, same]
  have hasReply (req : RuleRunner.RequestRef) (nonWork : ∀ id, req ≠ .work id)
      (recorded : RuleRunner.RequestRecorded (sealedSample merge n) req) : receivedGrant.reply req ≠ none := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | terminal id => exact (recorded ((idleFleet merge n).terminal id)).elim
    | parent id => exact (recorded rfl).elim
    | grant id =>
      by_cases same : id = 3
      · subst id
        intro fresh
        cases fresh
      · exfalso; apply recorded
        change (fleet (sealedSample merge n)).grants id = none
        rw [(idleFleet merge n).grant]
        simp [put, same]
  cases need <;> exact noRunnableSettledSender step idle noneExpired hasReply

private theorem noDeliveryOffer (merge : OpaqueMerge.State) (n : Nat) (duty : NativeDuties.Duty) (id : Nat) :
    ¬ DutyDeliveryEnabled (sealedTail merge) n duty id := by
  rintro ⟨⟨_, _, _, step, _, active⟩, _⟩
  obtain ⟨_, _, key, _, _, _, _, read, _, _⟩ := step.deliveryExactly
  have accountable := active key (by rw [read]; simp [put])
  rcases accountable with unconfigured | ⟨owned, _⟩
  · cases unconfigured
  · exact idleNoNativeOwner merge n key owned

/-- To check a clock-only suffix, rule out each recurring service on its
actual state and sender lane. The configuration and work rows remain real. -/
theorem quietLegacyClockTemporal (r : Runner Original) (uniform : r.originalUntil = 0)
    (quiet : ∀ n, QuietLegacyState (r.state n))
    (offered : ∀ n req, (r.sender n).offered req = none)
    (expired : ∀ n req, (r.sender n).expired req = none)
    (replied : ∀ n req, (∀ id, req ≠ .work id) → RuleRunner.RequestRecorded (r.state n) req →
      (r.sender n).reply req ≠ none)
    (clock : ClockRuns r) : Temporal r := by
  have policy (k : Nat) : r.policy k = Original := by simp [Runner.policy, uniform]
  apply temporalOfServices
  · intro part selects need n repeats
    obtain ⟨m, _, label, next, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    rw [policy] at actual
    exact (legacyNoNativeOffer (quiet m) need picked actual).elim
  · intro selects need n repeats
    obtain ⟨m, _, label, next, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    rw [policy] at actual
    exact (legacyNoScopedOffer (quiet m) need picked actual).elim
  · intro part action need n repeats
    obtain ⟨m, _, next, actual, _⟩ := repeats n (Nat.le_refl _)
    have absent := noRunnableSettledSender actual (offered m) (expired m) (replied m)
    cases need <;> exact absent.elim
  · intro duty id n repeats
    obtain ⟨m, _, ⟨⟨_, _, _, step, _, active⟩, _⟩⟩ := repeats n (Nat.le_refl _)
    obtain ⟨_, _, key, _, current, _, _, read, rfl, _⟩ := step.deliveryExactly
    have currentBefore : (timed (r.state m)).current key := by cases duty <;> exact current
    have accountable := active key (by rw [read]; simp [put])
    rcases accountable with unconfigured | ⟨owned, _⟩
    · cases (quiet m).configured.symm.trans unconfigured
    · exact ((quiet m).noCurrentOwner key currentBefore owned).elim
  · intro n; exact (quiet n).attachment.trans (quiet 0).attachment.symm
  · exact clock
  · intro n episode active _
    cases (quiet n).idle.release.symm.trans active

#print axioms quietLegacyClockTemporal

/-- Every recurring service is checked against its actual selection
guard. The clock diverges; legacy ownership is not a fairness exemption. -/
theorem lateReverseLegacyTailTemporal (merge : OpaqueMerge.State) : Temporal (sealedTail merge) := by
  apply temporalOfServices
  · intro part selects need n repeats
    obtain ⟨m, _, label, next, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    have uniform : (sealedTail merge).policy m = Original := by simp [Runner.policy]
    rw [uniform] at actual
    exact (noNativeOffer merge m need picked actual).elim
  · intro selects need n repeats
    obtain ⟨m, _, label, next, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    have uniform : (sealedTail merge).policy m = Original := by simp [Runner.policy]
    rw [uniform] at actual
    exact (noScopedOffer merge m need picked actual).elim
  · intro part action need n repeats
    obtain ⟨m, _, next, actual, _⟩ := repeats n (Nat.le_refl _)
    exact (noSenderOffer merge m need actual).elim
  · intro duty id n repeats
    obtain ⟨m, _, enabled⟩ := repeats n (Nat.le_refl _)
    exact (noDeliveryOffer merge m duty id enabled).elim
  · intro n; rfl
  · intro n deadline
    refine ⟨n + deadline, Nat.le_add_right .., ?_⟩
    change deadline ≤ (lateReverseAborted merge).fleet.now + (n + deadline)
    omega
  · intro n episode active _
    have ready := (idleFleet merge n).release
    cases ready.symm.trans active

#print axioms lateReverseLegacyTailTemporal

private theorem joinedBefore (merge : OpaqueMerge.State) :
    (∀ n ≤ 34, (lateReverseRun merge).state n = lateReverseTapeState merge n ∧
      (lateReverseRun merge).sender n = prefixSender n) ∧
    (∀ n < 34, (lateReverseRun merge).owner n = prefixOwner n ∧
      (lateReverseRun merge).event n = prefixEvent n ∧
      (lateReverseRun merge).senderEvent n = prefixSenderEvent n) :=
  (lateReversePrefix merge).joinBefore (sealedTail merge) rfl (clockTailJoinsTape merge) rfl

private theorem joinedAfter (merge : OpaqueMerge.State) (n : Nat) (later : 34 ≤ n) :
    (lateReverseRun merge).state n = sealedSample merge (n - 34) ∧
    (lateReverseRun merge).owner n = .daemon ∧ (lateReverseRun merge).event n = .fleet .tick ∧
    (lateReverseRun merge).senderEvent n = none := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  unfold lateReverseRun
  let p := lateReversePrefix merge
  let agrees := clockTailJoinsTape merge
  refine ⟨?_, p.joinOwnerAtTail (sealedTail merge) rfl agrees rfl offset,
    p.joinEventAtTail (sealedTail merge) rfl agrees rfl offset,
    p.joinSenderEventAtTail (sealedTail merge) rfl agrees rfl offset⟩
  rw [p.joinStateAtTail (sealedTail merge) rfl agrees rfl offset]
  simp only [Nat.add_sub_cancel_left] <;> rfl

private theorem prefixRelease (merge : OpaqueMerge.State) : (lateReversePrefix merge).ReleaseCarry := by
  intro n early episode active _
  change (fleet (lateReverseTapeState merge n)).release = .active episode at active
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | omega | cases active

/-- The clock continuation is attached to the actual original prefix,
after the finite grant exchange has completed. -/
theorem lateReverseRunTemporal (merge : OpaqueMerge.State) : Temporal (lateReverseRun merge) :=
  (lateReversePrefix merge).temporalJoin (sealedTail merge) rfl (clockTailJoinsTape merge) rfl
    (prefixRelease merge) (lateReverseLegacyTailTemporal merge)

private def entryFor (owner : Part) : RuleRunner.Event → Option Input
  | .fleet (.base (.engine (.engine (.create id)))) => some (.dispatch (.base (.engine (.engine (.create id)))))
  | .ingress (.ready id) => some (.ready id)
  | .sender (.arrive req) => some (.senderAccepted req)
  | .duties (.answer id _) => some (.personAnswer id 4)
  | .fleet e => if owner = .agent then some (.agent e) else none
  | e => nativeInputAt e

private structure BoundaryFacts (n : Nat) (p : Part) (event : RuleRunner.Event)
    (tag : Option RuleRunner.SenderAction) : Prop where
  nativeRead : ∀ i, nativeInputAt event = some i → entryFor p event = some i
  nativeWrite : ∀ i, i.isNativeIntake → entryFor p event = some i → nativeInputAt event = some i
  ready : ∀ id, entryFor p event = some (.ready id) ↔ event = .ingress (.ready id)
  readyAt : ∀ id, event = .ingress (.ready id) → n = 6 ∧ id = 3
  noStop : ∀ stop, entryFor p event ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  connects : ∀ id, timedEvent event = some (.connected id) → n = 7 ∧ id = 3
  answers : ∀ id, timedEvent event = some (.base (.engine (.engine (.answerAsk id)))) →
    (n = 17 ∧ id = 6) ∨ (n = 29 ∧ id = 5)
  noBegin : ∀ id, timedEvent event ≠ some (.beginRelease id)
  noEnd : ∀ id, entryFor p event ≠ some (.releaseEnd id) ∧ event ≠ .releaseEndInput id
  noLoss : ∀ id, event ≠ .request (.lose id)
  noDisconnect : event ≠ .gap .disconnect
  agentRecorded : ∀ e, p = .agent → timedEvent event = some e → entryFor p event = some (.agent e)
  arrive : ∀ ref, tag = some (.arrive ref) → entryFor p event = some (.senderAccepted ref)
  arriveAt : ∀ ref, entryFor p event = some (.senderAccepted ref) → n = 32 ∧ ref = grant
  noReplyLoss : ∀ ref, tag ≠ some (.lose ref)
  noSilence : ∀ ref, tag ≠ some (.silence ref)
  notController : p ≠ .controller
  dispatchRecorded : ∀ e, p = .dispatch → timedEvent event = some e → DispatchCommand e →
    entryFor p event = some (.dispatch e)

private abbrev PrefixBoundary (n : Nat) :=
  BoundaryFacts n (prefixOwner n) (prefixEvent n) (prefixSenderEvent n)

private theorem bootBoundary (n : Nat) (bound : n < 8) : PrefixBoundary n := by
  have reserve : prefixEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
  have reply : prefixEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
  change BoundaryFacts n (prefixOwner n) (prefixEvent n) (prefixSenderEvent n)
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals try rw [reserve]
  all_goals try rw [reply]
  all_goals constructor
  all_goals simp [prefixOwner, prefixEvent, prefixSenderEvent, lateReverseTapeOwner, lateReverseTapeEvent,
    R9.dutyDepartureEvent, R9.dutyDepartureOwner, RuleRunner.grantLaunchEvent, RuleRunner.grantLaunchOwner,
    entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
    RuleRunner.EligibilityVerdict.event, DispatchCommand]
  all_goals intro i native equal; cases equal <;> cases native

private theorem askBoundary (n : Nat) (afterBoot : 8 ≤ n) (bound : n < 17) : PrefixBoundary n := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le afterBoot
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | constructor
  all_goals simp [prefixOwner, prefixEvent, prefixSenderEvent, lateReverseTapeOwner, lateReverseTapeEvent,
    R9.dutyDepartureEvent, R9.dutyDepartureOwner, entryFor, nativeInputAt, Input.isNativeIntake,
    timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand, NativeDuties.Event.timedEvent]
  all_goals intro i native equal; cases equal; cases native

private theorem nativeFenceBoundary (n : Nat) (afterAsks : 17 ≤ n) (bound : n < 26) : PrefixBoundary n := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le afterAsks
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | constructor
  all_goals simp [prefixOwner, prefixEvent, prefixSenderEvent, lateReverseTapeOwner, lateReverseTapeEvent,
    entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
    DispatchCommand, NativeDuties.Event.timedEvent]
  all_goals intro i native equal; cases equal; cases native

private theorem reverseBoundary (n : Nat) (afterNativeFence : 26 ≤ n) (bound : n < 34) : PrefixBoundary n := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le afterNativeFence
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | constructor
  all_goals simp [prefixOwner, prefixEvent, prefixSenderEvent, lateReverseTapeOwner, lateReverseTapeEvent,
    entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
    DispatchCommand, NativeDuties.Event.timedEvent]
  all_goals intro i native equal; cases equal; cases native

private theorem tapeBoundary (merge : OpaqueMerge.State) (n : Nat) :
    BoundaryFacts n ((lateReverseRun merge).owner n) ((lateReverseRun merge).event n) ((lateReverseRun merge).senderEvent n) := by
  by_cases early : n < 34
  · obtain ⟨owner, label, tag⟩ := (joinedBefore merge).2 n early
    rw [owner, label, tag]
    by_cases boot : n < 8
    · exact bootBoundary n boot
    by_cases asks : n < 17
    · exact askBoundary n (by omega) asks
    by_cases native : n < 26
    · exact nativeFenceBoundary n (by omega) native
    exact reverseBoundary n (by omega) early
  · obtain ⟨_, owner, label, tag⟩ := joinedAfter merge n (by omega)
    rw [owner, label, tag]
    constructor <;> simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]

def lateReverseInputs (merge : OpaqueMerge.State) : InputTrace :=
  sampleScript (fun n => entryFor ((lateReverseRun merge).owner n) ((lateReverseRun merge).event n)) (fun _ => true) {}

theorem lateReverseRunBoots (merge : OpaqueMerge.State) : Boots (lateReverseRun merge) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro c h; cases h
  · intro c h; cases h

theorem lateReverseRunCausal (merge : OpaqueMerge.State) :
    CausalInputs (lateReverseRun merge) (lateReverseInputs merge) := by
  let r := lateReverseRun merge
  let input := lateReverseInputs merge
  have entry (n : Nat) : input.at n = entryFor (r.owner n) (r.event n) := by simp [input, lateReverseInputs, r]
  have fact (n : Nat) := tapeBoundary merge n
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (by intro _ _ _ _; rfl), sampleScriptListed, sampleScriptOrdered, rfl⟩, ?_, ?_, ?_⟩
  · intro n value seen; rw [entry]; exact (fact n).nativeRead value seen
  · intro n value typed seen; rw [entry] at seen; exact (fact n).nativeWrite value typed seen
  · intro n id; rw [entry]; exact (fact n).ready id
  · intro n stop; rw [entry]; exact ⟨fun h => ((fact n).noStop stop).1 h |>.elim,
      fun h => ((fact n).noStop stop).2 h |>.elim⟩
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).connects id seen
    exact ⟨6, by decide, rfl⟩
  · intro n ask seen
    rcases (fact n).answers ask seen with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨_, rfl, rfl⟩
    · exact ⟨_, rfl, rfl⟩
  · intro n id taken; exact ((fact n).noBegin id taken).elim
  · intro n id; rw [entry]; exact ⟨fun h => ((fact n).noEnd id).1 h |>.elim,
      fun h => ((fact n).noEnd id).2 h |>.elim⟩
  · intro n id lost; exact ((fact n).noLoss id lost).elim
  · intro n disconnected; exact ((fact n).noDisconnect disconnected).elim
  · intro n e _ owner seen; rw [entry]; exact (fact n).agentRecorded e owner seen
  · intro n ref seen; rw [entry]; exact (fact n).arrive ref seen
  · intro n ref seen; exact ((fact n).noReplyLoss ref seen).elim
  · intro n ref seen; exact ((fact n).noSilence ref seen).elim
  · intro n _ byController _; exact ((fact n).notController byController).elim
  · intro n e owner seen tagged; rw [entry]; exact (fact n).dispatchRecorded e owner seen tagged
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).readyAt id seen
    exact ⟨5, by decide, ⟨0, 0⟩, rfl, rfl, rfl⟩
  · intro n stop seen; exact ((fact n).noStop stop).2 seen |>.elim
  · intro n ref seen
    rw [entry] at seen
    obtain ⟨rfl, rfl⟩ := (fact n).arriveAt ref seen
    refine ⟨32, Nat.le_refl _, ?_⟩
    intro h
    cases h

#print axioms lateReverseRunTemporal
#print axioms lateReverseRunBoots
#print axioms lateReverseRunCausal

private theorem runStateBefore (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 34) :
    (lateReverseRun merge).state n = lateReverseTapeState merge n :=
  ((joinedBefore merge).1 n early).1

private theorem runEventBefore (merge : OpaqueMerge.State) (n : Nat) (early : n < 34) :
    (lateReverseRun merge).event n = prefixEvent n :=
  ((joinedBefore merge).2 n early).2.1

private theorem noTypedWorkEvent (merge : OpaqueMerge.State) (n : Nat) :
    (∀ attempt, (lateReverseRun merge).event n ≠ .dutyInput (.work 9) attempt) ∧
    (∀ old record, (lateReverseRun merge).event n ≠ .dutyDrain 0 old (.work 9) record) := by
  by_cases early : n < 34
  · rw [runEventBefore merge n early]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals
      first
      | omega
      | exact ⟨(by intro _ eq; cases eq), (by intro _ _ eq; cases eq)⟩
  · rw [(joinedAfter merge n (by omega)).2.2.1]
    constructor
    · intro id eq; cases eq
    · intro old record eq; cases eq

private theorem fenceOnly (merge : OpaqueMerge.State) {n : Nat} {target : OpaqueModeDrain.Mode}
    (label : IssueFenceEvent (lateReverseRun merge) 0 n target) : n = 18 ∨ n = 28 := by
  rcases label with label | ⟨_, label⟩
  · by_cases early : n < 34
    · rw [runEventBefore merge n early] at label
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | omega | cases label
    · rw [(joinedAfter merge n (by omega)).2.2.1] at label
      cases label
  · by_cases early : n < 34
    · rw [runEventBefore merge n early] at label
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | omega | cases label
    · rw [(joinedAfter merge n (by omega)).2.2.1] at label
      cases label

private theorem currentReaderFromObservation (merge : OpaqueMerge.State) (n : Nat) (later : 30 ≤ n) :
    (world ((lateReverseRun merge).state n)).currentArchitect root 3 := by
  by_cases tail : 34 ≤ n
  · rw [(joinedAfter merge n tail).1]
    exact lateReverseAbortedReader merge
  · rw [runStateBefore merge n (by omega)]
    have casesN : n = 30 ∨ n = 31 ∨ n = 32 ∨ n = 33 := by omega
    rcases casesN with rfl | rfl | rfl | rfl <;> exact ⟨rfl, rfl⟩

private theorem workAndRunRemain (merge : OpaqueMerge.State) (n : Nat) (later : 30 ≤ n) :
    DutyOpen ((lateReverseRun merge).state n) root (.work 9) ∧
    ¬ IssueReplaced (lateReverseRun merge) n root := by
  have preserved (s : RuleRunner.State)
      (work : DutyOpen s root (.work 9))
      {row : Issue} (present : (world s).dispatch.issues 0 = some row)
      (run : row.key 0 = root) (closed : row.closed = none) (stopped : row.stopped = none) :
      DutyOpen s root (.work 9) ∧
        ¬ ∃ x, (world s).dispatch.issues 0 = some x ∧ (x.closed = some root ∨
          (∃ stop, x.stopped = some stop ∧ stop.stopped = root) ∨ root ≠ x.key 0) := by
    refine ⟨work, ?_⟩
    rintro ⟨x, found, ended⟩
    have same := Option.some.inj (found.symm.trans present)
    subst x
    rcases ended with done | ⟨stop, halted, _⟩ | replaced
    · rw [closed] at done; cases done
    · rw [stopped] at halted; cases halted
    · exact replaced run.symm
  unfold IssueReplaced
  change DutyOpen ((lateReverseRun merge).state n) root (.work 9) ∧
    ¬ ∃ x, (world ((lateReverseRun merge).state n)).dispatch.issues 0 = some x ∧ _
  by_cases tail : 34 ≤ n
  · rw [(joinedAfter merge n tail).1]
    exact preserved _ ⟨_, rfl, rfl, rfl⟩ rfl rfl rfl rfl
  · rw [runStateBefore merge n (by omega)]
    have casesN : n = 30 ∨ n = 31 ∨ n = 32 ∨ n = 33 := by omega
    rcases casesN with rfl | rfl | rfl | rfl <;>
      exact preserved _ ⟨_, rfl, rfl, rfl⟩ rfl rfl rfl rfl

private theorem observationNotLegacyActive (merge : OpaqueMerge.State) (authored : Option Nat) :
    ¬ LegacyDeciderOwns (lateReverseRun merge) 30 root authored := by
  rintro ⟨_, _, _, _, _, _, _, active, _⟩
  rw [runStateBefore merge 30 (by decide)] at active
  cases active

private theorem oldSourceExclusionFails (merge : OpaqueMerge.State) :
    ¬ LegacyDutySource (lateReverseRun merge) 30 root (.work 9) := by
  rintro ⟨source, _, _, _, _, _, _, _, _, direct | late⟩
  · exact observationNotLegacyActive merge _ direct
  · rcases late with ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, active⟩
    exact observationNotLegacyActive merge _ active

private theorem noLateCutover (merge : OpaqueMerge.State) :
    ¬ LateDutyCutover (lateReverseRun merge) (project (lateReverseRun merge) (lateReverseInputs merge))
      30 root (.work 9) := by
  rintro ⟨old, fence, source, settled, _, _, _, owner, target, ordered, before, endAt,
    exactFence, _, _, _, _, absentBefore, _, window, _⟩
  rcases fenceOnly merge exactFence.2.2 with rfl | rfl
  · have ownerIsNative : owner = .a2 := by
      have active := exactFence.1
      rw [runStateBefore merge 18 (by decide)] at active
      cases active
      rfl
    subst owner
    have draining := (window 30 (by decide) endAt).2.1
    unfold IssueDrainPhase at draining
    rw [runStateBefore merge 30 (by decide)] at draining
    cases draining
  · have actual : source = 29 := by omega
    subst source
    rw [runStateBefore merge 29 (by decide)] at absentBefore
    cases absentBefore

private theorem noLegacyCarry (merge : OpaqueMerge.State) :
    ¬ LegacyCarriedDuty (lateReverseRun merge) (project (lateReverseRun merge) (lateReverseInputs merge))
      30 root (.work 9) := by
  rintro ⟨fence, _, old, _, _, _, _, _, exactFence, _, snapshot, _⟩
  rcases fenceOnly merge exactFence.2.2 with rfl | rfl
  · have epoch := exactFence.2.1
    rw [runStateBefore merge 18 (by decide)] at epoch
    have exactOld : old = 0 := epoch.symm
    subst old
    rw [runStateBefore merge 19 (by decide)] at snapshot
    exact absent (lateReverseTapeNoOldSnapshot merge 19 (by decide) (by decide)) snapshot
  · have active := exactFence.1
    rw [runStateBefore merge 28 (by decide)] at active
    cases active

/-- The old statement is false for this booted, causal, fair reverse-abort run. -/
theorem lateReverseRefutesOldLiveDelivery (merge : OpaqueMerge.State) :
    let r := lateReverseRun merge
    let b := project r (lateReverseInputs merge)
    ¬ (∀ n key duty attempt, FirstExecutable r n key duty → (world (r.state n)).currentArchitect key attempt →
      ¬ LegacyDutySource r n key duty →
      DeliveryOutcome r b n key duty ∨ DepartedDuty r b n key duty attempt ∨ DutyModeDisposition r n key duty ∨
        LateDutyCutover r b n key duty ∨ LegacyCarriedDuty r b n key duty) := by
  dsimp only
  intro live
  have noRead (m attempt : Nat) :
      ¬ AccountableReadDuty (lateReverseRun merge) (project (lateReverseRun merge) (lateReverseInputs merge))
        m (.work 9) root attempt := fun read => (noTypedWorkEvent merge m).1 attempt read.1.2.2.1
  rcases live 30 root (.work 9) 3 (lateReverseRunFirstExecutable merge)
    (currentReaderFromObservation merge 30 (by decide)) (oldSourceExclusionFails merge) with
    outcome | departed | typed | late | carried
  · rcases outcome with ⟨cut, _, attempt, read, _⟩ | ⟨cut, later, ex⟩
    · exact noRead cut attempt read
    · have remains := workAndRunRemain merge cut later
      rcases ex with ⟨attempt, _, read⟩ | replaced | closed
      · exact noRead cut attempt read
      · exact remains.2 replaced
      · exact closed remains.1
  · obtain ⟨cut, later, ⟨_, leaves⟩, _⟩ := departed
    exact leaves (currentReaderFromObservation merge (cut + 1) (by omega))
  · obtain ⟨old, _, _, cut, _, _, record, label, _⟩ := typed
    exact (noTypedWorkEvent merge cut).2 old record label
  · exact noLateCutover merge late
  · exact noLegacyCarry merge carried

#print axioms lateReverseRefutesOldLiveDelivery

private theorem firstFenceExact (merge : OpaqueMerge.State) :
    IssueFenceAt (lateReverseRun merge) 0 0 18 .a2 .a1 :=
  ⟨rfl, rfl, Or.inl rfl⟩

private theorem reverseFenceExact (merge : OpaqueMerge.State) :
    IssueFenceAt (lateReverseRun merge) 0 1 28 .a1 .a2 :=
  ⟨rfl, rfl, Or.inl rfl⟩

private theorem firstFinishExact (merge : OpaqueMerge.State) :
    CutoverConclusion (lateReverseRun merge) 27 0 1 .a2 .a1 false :=
  R9.nativeSelectedCutoverRecords _ (lateReverseRunBoots merge) 27 0 1 .a2 .a1 false rfl rfl rfl

private theorem reverseAbortExact (merge : OpaqueMerge.State) :
    CutoverConclusion (lateReverseRun merge) 30 0 2 .a1 .a2 true :=
  R9.nativeSelectedCutoverRecords _ (lateReverseRunBoots merge) 30 0 2 .a1 .a2 true rfl rfl rfl

private theorem activeLegacyAtEntry (merge : OpaqueMerge.State) :
    LegacyDeciderOwns (lateReverseRun merge) 28 root :=
  ⟨_, heldSlot, rfl, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl,
    27, by decide, 1, .a2, .a1, false, firstFinishExact merge, rfl, rfl⟩

private theorem activeLegacyAfterAbort (merge : OpaqueMerge.State) :
    LegacyDeciderOwns (lateReverseRun merge) 31 root :=
  ⟨_, heldSlot, rfl, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl,
    30, by decide, 2, .a1, .a2, true, reverseAbortExact merge, rfl, rfl⟩

private abbrev workNineDebt : NativeDutyDrain.Debt := ⟨root, 0, 1, none⟩

private theorem legacyEntryHasWorkNine (merge : OpaqueMerge.State) :
    LateSourceInstalledInLegacy (lateReverseRun merge) 26 28 root (.work 9) workNineDebt := by
  let r := lateReverseRun merge
  have before : CutoverRunAt (r.state 18) root 0 heldSlot :=
    ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩
  have installed : CutoverRunAt (r.state 28) root 1 heldSlot :=
    ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩
  have empty := lateReverseTapeInstallNoTypedRows merge
  refine ⟨18, 27, 0, .a2, .a1, false, heldSlot, by decide, by decide, by decide,
    firstFenceExact merge, before, ?_, firstFinishExact merge, rfl, installed, rfl, empty.1,
    empty.2, ?_, activeLegacyAtEntry merge⟩
  · intro n afterFence beforeFinish
    rw [runStateBefore merge n (by omega)]
    have snapshots := lateReverseTapeNoOldSnapshot merge n afterFence beforeFinish
    obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 19 ≤ n by omega)
    rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | offset <;>
      first | omega | exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩,
        rfl, rfl, snapshots, rfl, rfl⟩
  · intro n afterFinish beforeObservation
    have same : n = 28 := by omega
    subst n
    exact ⟨List.mem_cons_self .., ⟨_, rfl, rfl, Or.inl rfl⟩, by intro wrong; cases wrong⟩

private theorem reverseOwnerKeepsWorkNine (merge : OpaqueMerge.State) :
    ∀ k, 28 ≤ k → k ≤ 31 →
      heldSlot ∈ (fleet ((lateReverseRun merge).state k)).occupied ∧
      (timed ((lateReverseRun merge).state k)).current root ∧
      (((lateReverseRun merge).state k).native.drain.ledger (timed ((lateReverseRun merge).state k)) 0).phase ≠ .active .a2 ∧
      DutyClock ((lateReverseRun merge).state k) (.work 9) = some (0, 1) := by
  intro k afterEntry beforeAbort
  have cuts : k = 28 ∨ k = 29 ∨ k = 30 ∨ k = 31 := by omega
  rcases cuts with rfl | rfl | rfl | rfl <;>
    exact ⟨List.mem_cons_self .., ⟨_, rfl, rfl, Or.inl rfl⟩, (by intro wrong; cases wrong), rfl⟩

/-- Birth and switch certificates for the same duty used by the old-statement control. -/
theorem lateReverseLegacyOwnershipEvidence (merge : OpaqueMerge.State) :
    let r := lateReverseRun merge
    LegacyDeciderOwns r 28 root ∧ LateSourceInstalledInLegacy r 26 28 root (.work 9) workNineDebt ∧
    LegacyDeciderOwns r 31 root ∧
    IssueFenceAt r 0 1 28 .a1 .a2 ∧ CutoverRunAt (r.state 28) root 1 heldSlot ∧
    (∀ k, 28 < k → k ≤ 30 →
      CutoverRunAt (r.state k) root 2 heldSlot ∧ IssueDrainPhase (r.state k) 0 .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) 0).epoch = 2) ∧
    CutoverConclusion r 30 0 2 .a1 .a2 true ∧ CutoverRunAt (r.state 31) root 3 heldSlot ∧
    NativeDutyDrain.source (timed (r.state 30)) (.work 9) = some workNineDebt ∧
    NativeDutyDrain.source (timed (r.state 31)) (.work 9) = some workNineDebt ∧
    (∀ k, 28 ≤ k → k ≤ 31 →
      heldSlot ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current root ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) 0).phase ≠ .active .a2 ∧
      DutyClock (r.state k) (.work 9) = some (0, 1)) := by
  refine ⟨activeLegacyAtEntry merge, legacyEntryHasWorkNine merge, activeLegacyAfterAbort merge,
    reverseFenceExact merge, ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, ?_,
    reverseAbortExact merge, ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩,
    rfl, rfl, reverseOwnerKeepsWorkNine merge⟩
  intro k afterFence beforeAbort
  have cuts : k = 29 ∨ k = 30 := by omega
  rcases cuts with rfl | rfl <;> exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl⟩

#print axioms lateReverseLegacyOwnershipEvidence

/-- On the same run and observation, the proposed premise excludes the
duty because the covered reverse abort retains it under A1. -/
theorem lateReverseMeetsOwnerExclusion (merge : OpaqueMerge.State) :
    LegacyOwnsDeliveryDuty (lateReverseRun merge) (project (lateReverseRun merge) (lateReverseInputs merge))
      30 root (.work 9) := by
  obtain ⟨entry, authored, afterAbort, fence, atFence, within, abort, installed, source, retained, continuity⟩ :=
    lateReverseLegacyOwnershipEvidence merge
  refine ⟨28, 31, heldSlot, workNineDebt, 26, workNineDebt, by decide, by decide, by decide, entry, ?_,
    Or.inr (Or.inl authored), ?_, source, rfl, rfl, ?_, workNineDebt, retained, rfl, rfl, rfl, fun _ h => h⟩
  · refine ⟨by decide, ?_, rfl, rfl, ?_⟩
    · intro opened
      obtain ⟨_, present, _⟩ := opened
      change (none : Option OwedRecord) = some _ at present
      cases present
    · intro k lo hi
      have cuts : k = 27 ∨ k = 28 ∨ k = 29 ∨ k = 30 ∨ k = 31 := by omega
      rcases cuts with rfl | rfl | rfl | rfl | rfl <;> exact ⟨⟨_, rfl, rfl, rfl⟩, rfl⟩
  · exact ⟨afterAbort, Or.inr ⟨28, 30, 1, .a1, .a2, true, by decide, by decide, rfl,
      fence, atFence, within, abort, rfl, installed⟩⟩
  · intro k lo hi
    exact ⟨(continuity k lo hi).1, (continuity k lo hi).2.1, (continuity k lo hi).2.2.1⟩

#print axioms lateReverseMeetsOwnerExclusion

/-- The comparison uses the same booted causal and temporal run, not a
new trace chosen to satisfy the owner predicate. -/
theorem lateReverseFairOwnerControl (merge : OpaqueMerge.State) :
    let r := lateReverseRun merge
    let input := lateReverseInputs merge
    Boots r ∧ CausalInputs r input ∧ Temporal r ∧ FirstExecutable r 30 root (.work 9) ∧
    (world (r.state 30)).currentArchitect root 3 ∧
    LegacyOwnsDeliveryDuty r (project r input) 30 root (.work 9) :=
  ⟨lateReverseRunBoots merge, lateReverseRunCausal merge, lateReverseRunTemporal merge,
    lateReverseRunFirstExecutable merge, currentReaderFromObservation merge 30 (by decide),
    lateReverseMeetsOwnerExclusion merge⟩

#print axioms lateReverseFairOwnerControl

end
end Engine.V7.Contracts.Proofs.R9ADelivery
