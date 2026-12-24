import Engine.Proofs.R9.ParentEnqueue
import Engine.Proofs.R12a2.ChildFailureBoot
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12b.Quiet
import Engine.Proofs.R12a2.SettledTail

namespace Engine.V7.Contracts.Proofs.R12a2.ChildFailure

open Engine.V6 TimedFleet RuleRunner
open Engine.V7.Proofs.R12b (atClock settledClockStep daemonSelected)

abbrev fault : Rules := { parent := .dropsChildFailureDuty }
abbrev enqueue (key : ParentDutyKey) : TimedFleet.Event := ParentCapacityControls.enqueueEvent key

private theorem dutyCannotEnqueue (e : NativeDuties.Event) (key : ParentDutyKey) :
    e.timedEvent ≠ some (enqueue key) := by
  intro seen
  cases e with
  | delivery duty attempt =>
    cases duty with
    | parent id =>
      have h : some (.parentDelivered id attempt) = some (enqueue key) := seen
      cases h
    | work | refusal =>
      have h : none = some (enqueue key) := seen
      cases h
  | answer ask _ =>
    have h : some (.base (.engine (.engine (.answerAsk ask)))) = some (enqueue key) := seen
    cases h
  | check subject _ _ _ =>
    have h : some (.base (.engine (.engine (.basisRecorded subject.issue)))) = some (enqueue key) := seen
    cases h
  | finalized | session =>
    have h : none = some (enqueue key) := seen
    cases h

private theorem enqueueRouting {e : RuleRunner.Event} {key : ParentDutyKey}
    (seen : timedEvent e = some (enqueue key)) :
    e = .fleet (enqueue key) ∨ e = .gap (.fleet (enqueue key)) := by
  cases e <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case fleet => exact .inl (congrArg RuleRunner.Event.fleet seen)
  case gap event =>
    cases event <;> simp at seen
    exact .inr (congrArg (fun x => RuleRunner.Event.gap (.fleet x)) seen)
  case eligibility => cases seen
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> cases seen
  case duties event => exact (dutyCannotEnqueue event key seen).elim

private theorem plainDrop {s good : RuleRunner.State} {key : ParentDutyKey}
    (cause : key.cause = .childArchitectFailed) (configured : s.native.limits.isSome = true)
    (move : RuleRunner.Step Original s .daemon (.fleet (enqueue key)) good) :
    RuleRunner.Step fault s .daemon (.fleet (enqueue key)) s := by
  cases move with
  | fleet actual mode gap permits parent native drain =>
    exact .dropChildFailureDuty s key gap (Audit.originalStep actual)
      ⟨rfl, cause, configured, mode, permits, native, drain⟩
  | admission actual mode gap permits parent native drain =>
    cases actual with
    | native raw =>
      exact .dropChildFailureDuty s key gap raw
        ⟨rfl, cause, configured, State.keepsModeAtOfKeepsMode mode, permits, native, drain⟩
    | _ => contradiction
  | parent actual mode gap permits native drain =>
    cases actual with
    | native raw _ =>
      exact .dropChildFailureDuty s key gap raw
        ⟨rfl, cause, configured, State.keepsModeAtOfKeepsMode mode, permits, native, drain⟩
    | _ => contradiction
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

/-- Take exactly the same eligible daemon event in both arms. The mutant
checks the real original successor, but leaves the precise debt unqueued. -/
theorem configuredChildFailureFork (s : RuleRunner.State) (limits : Limits) (key : ParentDutyKey)
    (cause : key.cause = .childArchitectFailed) (configured : s.native.limits = some limits)
    (due : NativeTiming.parentDue limits s.fleet key)
    (unwritten : (fleet s).engine.pending key = none) (quiet : s.native.pendingInput = none)
    (detached : s.modeIssue = none) (untracked : s.gap = none) :
    ∃ good, RuleRunner.Step Original s .daemon (.fleet (enqueue key)) good ∧
      RuleRunner.Step fault s .daemon (.fleet (enqueue key)) s ∧
      (fleet good).engine.pending key = some ⟨s.fleet.now, s.fleet.now + limits.replace key.parent.issue⟩ := by
  have mode : s.keepsMode s.fleet := by
    intro issue attached
    rw [detached] at attached
    cases attached
  have replay : ∀ cursor, s.gap = some cursor → (cursor.withFleet s.fleet).connected = true := by
    intro cursor attached
    rw [untracked] at attached
    cases attached
  obtain ⟨event, good, selected, step, _, pending⟩ :=
    R9.dueParentEnqueueEnabled s limits key configured due unwritten quiet mode replay
  rcases enqueueRouting selected with rfl | rfl
  · exact ⟨good, step, plainDrop cause (by simp [configured]) step, pending⟩
  · cases step <;> expose_names <;> rw [untracked] at tracked <;> cases tracked

/-- A trace can repeatedly choose the exact enqueue and still fail. The
refutation uses the unchanged current keys and missing owed row, not the
absence of a particular event label. -/
theorem missedChildDebtRefutesRecovery {rules : Rules} {r : Runner rules} {b : Boundary} {n : Nat}
    {key : ParentDutyKey} (due : ParentDue (r.state n) b key)
    (misses : ∀ m ≥ n, key.current (world (r.state m)) ∧ (fleet (r.state m)).engine.owed key = none) :
    ¬ SessionRecovery r b := by
  intro recovery
  obtain ⟨m, after, written | stale⟩ := recovery.2.2.2.1 n key due (misses n (Nat.le_refl _)).2
  · obtain ⟨record, found⟩ := written
    have missing := (misses (m + 1) (Nat.le_trans after (Nat.le_succ _))).2
    rw [missing] at found
    cases found
  · exact stale (misses m after).1

/-- Episode zero remains due at each fresh clock sample. The cut keeps the
actual failure history and the same parent and child run keys. -/
structure RecurrentCut (s : RuleRunner.State) (limits : Limits) (key : ParentDutyKey) : Prop where
  failure : key.cause = .childArchitectFailed
  configured : s.native.limits = some limits
  due : NativeTiming.parentDue limits s.fleet key
  firstEpisode : key.episode = 0
  unwritten : (fleet s).engine.pending key = none
  unowed : (fleet s).engine.owed key = none
  quiet : s.native.pendingInput = none
  detached : s.modeIssue = none
  untracked : s.gap = none
  unqueued : s.native.pendingRelease = none
  noWorker : ∀ id subject, (world s).daemon.attempts id ≠ some ⟨subject, .worker, .running⟩

private theorem missedAtClock {s : RuleRunner.State} {limits key} (cut : RecurrentCut s limits key) (time : Nat) :
    RuleRunner.Step fault (atClock s time) .daemon (.fleet (enqueue key)) (atClock s time) := by
  obtain ⟨current, held, _, failed⟩ := cut.due
  have due : NativeTiming.parentDue limits (atClock s time).fleet key :=
    ⟨current, held, .inl cut.firstEpisode, by
      rw [cut.failure] at failed ⊢
      exact failed⟩
  obtain ⟨_, _, missed, _⟩ := configuredChildFailureFork (atClock s time) limits key cut.failure cut.configured
    due cut.unwritten cut.quiet cut.detached cut.untracked
  exact missed

/-- Choose the enabled failure enqueue at every even index and advance the
real clock at every odd index, retaining the exact unowed debt. -/
def failureTail {s : RuleRunner.State} {limits key} (cut : RecurrentCut s limits key) (mail : SenderState) :
    Runner fault where
  state n := atClock s (s.fleet.now + n / 2)
  event n := if n % 2 = 0 then .fleet (enqueue key) else .fleet .tick
  owner _ := .daemon
  sender _ := mail
  senderEvent _ := none
  valid n := by
    have quiet (time : Nat) : fault.allowsNormal (atClock s time).native := by
      simp [atClock, Rules.allowsNormal, cut.quiet]
    by_cases even : n % 2 = 0
    · have sample : (n + 1) / 2 = n / 2 := by omega
      simpa only [even, ite_true, sample, Nat.not_lt_zero, ite_false] using
        CloseMail.normalLocalStep (mail := mail) (missedAtClock cut (s.fleet.now + n / 2)) (quiet _)
    · have sample : s.fleet.now + (n + 1) / 2 = (s.fleet.now + n / 2) + 1 := by omega
      have tick := settledClockStep (rules := fault) s (s.fleet.now + n / 2)
        cut.detached cut.untracked cut.quiet cut.unqueued cut.noWorker
      simpa only [even, ite_false, sample, Nat.not_lt_zero] using
        CloseMail.normalLocalStep (mail := mail) tick (quiet _)

theorem failureTailServesEnqueue {s : RuleRunner.State} {limits key} (cut : RecurrentCut s limits key) (mail) :
    Services (failureTail cut mail) .daemon (fun label => timedEvent label = some (enqueue key)) := by
  intro n _
  refine ⟨2 * n, by omega, rfl, ?_⟩
  have even : (2 * n) % 2 = 0 := by omega
  change timedEvent (if (2 * n) % 2 = 0 then .fleet (enqueue key) else .fleet .tick) = _
  rw [ite_eq_left even]
  rfl

theorem failureTailNeverOwes {s : RuleRunner.State} {limits key} (cut : RecurrentCut s limits key) (mail) :
    ∀ m, key.current (world ((failureTail cut mail).state m)) ∧
      (fleet ((failureTail cut mail).state m)).engine.owed key = none :=
  fun _ => ⟨cut.due.1, cut.unowed⟩

theorem bootFailureCut (merge : OpaqueMerge.State) :
    RecurrentCut (ChildFailureBoot.failedSample merge) {} ChildFailureBoot.failedDuty := by
  obtain ⟨_, _, _, _, due, unwritten, unowed⟩ := ChildFailureBoot.repeatedChildFailureFromBoot merge
  obtain ⟨configured, quiet, detached, untracked, idle, noWorker⟩ := ChildFailureBoot.failedSampleShape merge
  exact ⟨rfl, configured, due, rfl, unwritten, unowed, quiet, detached, untracked, idle, noWorker⟩

private def parentRead (s : RuleRunner.State) (key : ParentDutyKey) (id : SessionId) : RuleRunner.State :=
  let kind : NativeDuties.Duty := .parent key
  let next := { s.native.duties with reads := put s.native.duties.reads (kind, id) (some key.parent) }
  { s with
    fleet := NativeDuties.deliver s.fleet kind id
    native := s.native.captureDutyInput next s.native.finalization kind id s.fleet.now }

/-- Credit the exact committed failure debt only when the live parent's
own addressed input writes its first receipt. -/
theorem readCommittedChildFailure (s : RuleRunner.State) (key : ParentDutyKey) (id : SessionId) (record : ParentDuty)
    (current : key.current (world s)) (recorded : (fleet s).engine.owed key = some record)
    (undecided : (fleet s).engine.decisions key = none) (uncancelled : (fleet s).engine.cancelledChoices key = none)
    (currentParent : s.fleet.current key.parent) (active : s.nativeActiveReader key.parent id)
    (reader : (world s).currentArchitect key.parent id)
    (freshRead : s.native.duties.reads (.parent key, id) = none) (freshDelivery : s.fleet.deliveries (key, id) = none)
    (quiet : s.native.pendingInput = none) (detached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.dutyInput (.parent key) id) (parentRead s key id) ∧
    RuleRunner.NativeUrgency.permits Original s (.dutyInput (.parent key) id) ∧
    (world (parentRead s key id)).currentArchitect key.parent id ∧
    (parentRead s key id).fleet.current key.parent ∧
    (parentRead s key id).fleet.deliveries (key, id) = some () := by
  have openDuty : NativeDuties.Open s.fleet key.parent (.parent key) :=
    ⟨rfl, current, ⟨record, recorded⟩, undecided, uncancelled⟩
  have read := NativeDuties.Step.delivery s.native.duties s.fleet s.native.finalization (.parent key) id
    key.parent openDuty currentParent reader ⟨freshRead, freshDelivery⟩
  refine ⟨.dutyInput s (.deliver read) (by intro i attached; rw [detached] at attached; cases attached)
    (s.intakeOfReader (.parent key) id key.parent (.inl active)), ?_, reader, currentParent, ?_⟩
  · exact .inr (.inl (by simp [Rules.allowsNormal, quiet]))
  · change put s.fleet.deliveries (key, id) (some ()) (key, id) = some ()
    simp [put]

private def recordNotice (s : RuleRunner.State) (key : ParentDutyKey) (record : ParentDuty) (commit : Bool) :
    RuleRunner.State :=
  let e := if commit then V7.Action.commit key else V7.Action.enqueue key
  let before := fleet s
  let after := if commit then
    { before with engine := { before.engine with owed := put before.engine.owed key (some record) } }
  else { before with engine := { before.engine with pending := put before.engine.pending key (some record) } }
  let t := s.fleet.afterBase (.engine e) after
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base (.engine e)) t }

private theorem noticeDrain (s : RuleRunner.State) (key : ParentDutyKey) (record : ParentDuty) (commit : Bool)
    (configured : s.native.limits = some {}) :
    Original.permitsDrainFleet s (.base (.engine (if commit then .commit key else .enqueue key)))
      (recordNotice s key record commit).fleet := by
  rw [Rules.permitsDrainFleet, configured]
  refine ⟨?_, ?_, ?_⟩
  · intro i row known
    refine ⟨row, ?_, rfl, rfl⟩
    cases commit <;> exact known
  · rintro i ⟨kind, j⟩ effect queued
    cases commit <;> cases kind <;> cases queued
  · rintro i ⟨kind, j⟩ received
    cases commit <;> cases kind <;> cases received

private theorem exactOriginalEnqueue {s : RuleRunner.State} {key : ParentDutyKey}
    (cut : RecurrentCut s {} key) :
    let record : ParentDuty := ⟨s.fleet.now, s.fleet.now + 1⟩
    RuleRunner.Step Original s .daemon (.fleet (enqueue key)) (recordNotice s key record false) := by
  let record : ParentDuty := ⟨s.fleet.now, s.fleet.now + 1⟩
  let t := recordNotice s key record false
  obtain ⟨current, _, _, failures⟩ := cut.due
  rw [cut.failure] at failures
  obtain ⟨retry, found, positive, enough⟩ := failures
  have raw : TimedFleet.Step s.fleet .daemon (enqueue key) t.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.reportRepeatedFailure _ key s.fleet.now 1 (s.fleet.now + 1) retry
      cut.failure current found enough cut.unwritten) trivial trivial) trivial trivial
  refine .fleet _ (.native raw) (by intro i attached; rw [cut.detached] at attached; cases attached)
    cut.untracked trivial (.inl rfl) ?_ (noticeDrain s key record false cut.configured)
  simp only [Rules.permitsNativeFleet, cut.configured]
  refine ⟨by simp [Rules.allowsNormal, cut.quiet], fun owed _ recorded => ?_⟩
  have exactPending : (fleet t).engine.pending key = some record := by
    change put (fleet s).engine.pending key (some record) key = some record
    simp [put]
  have same := Option.some.inj (exactPending.symm.trans recorded)
  subst owed
  exact ⟨cut.due, rfl, rfl⟩

private theorem exactOriginalCommit {s : RuleRunner.State} {key : ParentDutyKey} {record : ParentDuty}
    (pending : (fleet s).engine.pending key = some record) (current : key.current (world s))
    (fresh : (fleet s).engine.owed key = none) (unrefused : (fleet s).engine.refused key = none)
    (cfg : s.native.limits = some {}) (quiet : s.native.pendingInput = none)
    (detached : s.modeIssue = none) (ungapped : s.gap = none) :
    RuleRunner.Step Original s .dispatch (.fleet (.base (.engine (.commit key)))) (recordNotice s key record true) := by
  have raw : TimedFleet.Step s.fleet .dispatch (.base (.engine (.commit key))) (recordNotice s key record true).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ key record pending current fresh unrefused) trivial trivial)
      trivial trivial
  refine .fleet _ (.native raw) (by intro i attached; rw [detached] at attached; cases attached)
    ungapped trivial (.inl rfl) ?_ (noticeDrain s key record true cfg)
  simp only [Rules.permitsNativeFleet, cfg]
  exact ⟨by simp [Rules.allowsNormal, quiet], trivial⟩

private def subjectDuty := ChildFailureBoot.failedDuty
private def waitingFork := ChildFailureBoot.bothWaiting
private def waitingNotice (merge : OpaqueMerge.State) : ParentDuty :=
  ⟨(waitingFork merge).fleet.now, (waitingFork merge).fleet.now + 1⟩
private def noticeQueued (merge : OpaqueMerge.State) :=
  recordNotice (waitingFork merge) subjectDuty (waitingNotice merge) false
private def noticeOwed (merge : OpaqueMerge.State) :=
  recordNotice (noticeQueued merge) subjectDuty (waitingNotice merge) true
private def noticeRead (merge : OpaqueMerge.State) :=
  parentRead (noticeOwed merge) subjectDuty 5

private theorem waitingNoWorker (merge : OpaqueMerge.State) (j : SessionId) (key : EscalationKey) :
    (world (waitingFork merge)).daemon.attempts j ≠ some ⟨key, .worker, .running⟩ := by
  intro seen
  have finite : j = 3 ∨ j = 4 ∨ j = 5 ∨ j = 6 ∨ (j ≠ 3 ∧ j ≠ 4 ∧ j ≠ 5 ∧ j ≠ 6) := by
    by_cases a : j = 3
    · exact .inl a
    by_cases b : j = 4
    · exact .inr (.inl b)
    by_cases c : j = 5
    · exact .inr (.inr (.inl c))
    by_cases d : j = 6
    · exact .inr (.inr (.inr (.inl d)))
    · exact .inr (.inr (.inr (.inr ⟨a, b, c, d⟩)))
  rcases finite with rfl | rfl | rfl | rfl | ⟨notThree, notFour, notFive, notSix⟩
  · cases congrArg Attempt.role (Option.some.inj seen)
  · cases congrArg Attempt.role (Option.some.inj seen)
  · cases congrArg Attempt.role (Option.some.inj seen)
  · cases congrArg Attempt.role (Option.some.inj seen)
  · change put (put (put (put (put (put (put (put (fun _ : SessionId => none)
      3 (some _)) 3 (some _)) 4 (some _)) 4 (some _)) 5 (some _)) 5 (some _))
      6 (some _)) 6 (some _) j = some _ at seen
    simp [put, notThree, notFour, notFive, notSix] at seen

private theorem failureWaitCut (merge : OpaqueMerge.State) : RecurrentCut (waitingFork merge) {} subjectDuty :=
  ⟨rfl, rfl, (ChildFailureBoot.failureStillDueDuringWaits merge).1, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    waitingNoWorker merge⟩

/-- The fault and the original take the same failure notice. The original
writes the debt and routes its receipt to the still-current parent. -/
theorem failureWaitArms (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (waitingFork merge) .daemon (.fleet (enqueue subjectDuty)) (noticeQueued merge) ∧
    RuleRunner.Step fault (waitingFork merge) .daemon (.fleet (enqueue subjectDuty)) (waitingFork merge) ∧
    RuleRunner.Step Original (noticeQueued merge) .dispatch (.fleet (.base (.engine (.commit subjectDuty)))) (noticeOwed merge) ∧
    RuleRunner.Step Original (noticeOwed merge) .daemon (.dutyInput (.parent subjectDuty) 5) (noticeRead merge) ∧
    (fleet (noticeOwed merge)).engine.owed subjectDuty = some (waitingNotice merge) ∧
    (noticeOwed merge).fleet.deliveries (subjectDuty, 5) = none ∧
    (noticeRead merge).fleet.deliveries (subjectDuty, 5) = some () := by
  have cut := failureWaitCut merge
  have enqueueEdge := exactOriginalEnqueue cut
  have commitEdge := exactOriginalCommit (s := noticeQueued merge) (key := subjectDuty) (record := waitingNotice merge)
    rfl cut.due.1 rfl rfl rfl rfl rfl rfl
  have reader : (noticeOwed merge).nativeActiveReader subjectDuty.parent 5 := by
    exact ⟨⟨_, rfl, rfl, rfl, rfl, rfl⟩, .inl rfl⟩
  have intake := readCommittedChildFailure (noticeOwed merge) subjectDuty 5 (waitingNotice merge)
    cut.due.1 rfl rfl rfl ⟨_, rfl, rfl, .inl rfl⟩ reader
    (ChildFailureBoot.failureStillDueDuringWaits merge).2.2.2 rfl rfl rfl rfl
  exact ⟨enqueueEdge, plainDrop rfl rfl enqueueEdge, commitEdge, intake.1, rfl, rfl, intake.2.2.2.2⟩

private def endEvent (id : SessionId) : TimedFleet.Event := .base (.engine (.engine (.attemptEnded id)))

private def endReader (s : RuleRunner.State) (id : SessionId) (key : EscalationKey) : RuleRunner.State :=
  let w := world s
  let daemon := { w.daemon with attempts := put w.daemon.attempts id (some ⟨key, .architect, .ended⟩) }
  let t := { s.fleet with fleet := { s.fleet.fleet with engine := { (fleet s).engine with world := { w with daemon } } } }
  { s with fleet := t, native := s.native.captureFleet s.fleet (endEvent id) t }

private theorem endReaderStep {rules : Rules} {s : RuleRunner.State} {id : SessionId} {key : EscalationKey}
    (live : (world s).daemon.attempts id = some ⟨key, .architect, .running⟩)
    (cfg : s.native.limits = some {}) (unbuffered : s.native.pendingInput = none)
    (untracked : s.gap = none) (detached : s.modeIssue = none) (mode : rules.mode = .original)
    (parent : rules.parent.keeps (endEvent id)) :
    RuleRunner.Step rules s .daemon (.fleet (endEvent id)) (endReader s id key) := by
  have ending : TimedFleet.Step s.fleet .daemon (endEvent id) (endReader s id key).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.endAttempt _ id ⟨key, .architect, .running⟩ live (by intro impossible; cases impossible)) rfl)
      trivial trivial) trivial ⟨_, live, rfl⟩
  refine .fleet _ (.native ending) (by intro i attached; rw [detached] at attached; cases attached)
    untracked trivial parent ?_ ?_
  · simp only [Rules.permitsNativeFleet, cfg, endEvent]
    exact ⟨by simp [Rules.allowsNormal, unbuffered], trivial⟩
  · rw [Rules.permitsDrainFleet, cfg, mode]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ authored
      cases kind <;> cases authored
    · rintro _ ⟨kind, _⟩ received
      cases kind <;> cases received

private def afterReadOrMiss (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then waitingFork merge else noticeRead merge

private def parentDeparted (merge : OpaqueMerge.State) (bad : Bool) :=
  endReader (afterReadOrMiss merge bad) 5 subjectDuty.parent

private def readersDeparted (merge : OpaqueMerge.State) (bad : Bool) :=
  endReader (parentDeparted merge bad) 6 subjectDuty.child

theorem waitReadersEndOnBothArms (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (ChildFailureBoot.bootPolicy bad) (afterReadOrMiss merge bad) .daemon
      (.fleet (endEvent 5)) (parentDeparted merge bad) ∧
    RuleRunner.Step (ChildFailureBoot.bootPolicy bad) (parentDeparted merge bad) .daemon
      (.fleet (endEvent 6)) (readersDeparted merge bad) ∧
    (world (readersDeparted merge bad)).openPersonWait subjectDuty.parent ∧
    (world (readersDeparted merge bad)).openPersonWait subjectDuty.child ∧
    subjectDuty.current (world (readersDeparted merge bad)) := by
  obtain ⟨due, parentWait, childWait, _⟩ := ChildFailureBoot.failureStillDueDuringWaits merge
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · cases bad
    · exact endReaderStep rfl rfl rfl rfl rfl rfl (.inl rfl)
    · exact endReaderStep rfl rfl rfl rfl rfl rfl (.inr (by intro wrong; cases wrong))
  · cases bad
    · exact endReaderStep rfl rfl rfl rfl rfl rfl (.inl rfl)
    · exact endReaderStep rfl rfl rfl rfl rfl rfl (.inr (by intro wrong; cases wrong))
  · cases bad <;> exact parentWait
  · cases bad <;> exact childWait
  · cases bad <;> exact due.1

private def parentGrantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def grantMailOne : SenderState := CloseMail.received {} (.grant 8) parentGrantReply
private def grantMailBoth : SenderState := CloseMail.received grantMailOne (.grant 9) parentGrantReply
private def noticeReply (merge : OpaqueMerge.State) : ReplyPayload := .parentCommitted (waitingNotice merge)
private def childEndMail (merge : OpaqueMerge.State) (bad : Bool) : SenderState :=
  if bad then grantMailBoth else CloseMail.received grantMailBoth (.parent subjectDuty) (noticeReply merge)

private abbrev ChildExchange (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (request : RequestRef) (reply : ReplyPayload) : Prop :=
  ComposedStep rules s before .dispatch (.sender (.offer request)) (some (.offer request)) s
    (CloseMail.offered before request) ∧
  ComposedStep rules s (CloseMail.offered before request) (SenderOwner request) (.sender (.arrive request))
    (some (.arrive request)) s (CloseMail.arrived before request) ∧
  ComposedStep rules s (CloseMail.arrived before request) (SenderOwner request) (.sender (.receive request))
    (some (.receive request)) s (CloseMail.received before request reply)

private theorem waitingGrantsSettle (merge : OpaqueMerge.State) (bad : Bool) :
    ChildExchange (ChildFailureBoot.bootPolicy bad) (waitingFork merge) {} (.grant 8) parentGrantReply ∧
    ChildExchange (ChildFailureBoot.bootPolicy bad) (waitingFork merge) grantMailOne (.grant 9) parentGrantReply := by
  constructor
  · exact CloseMail.exchange (by intro _ impossible; cases impossible)
      (by intro impossible; cases impossible) rfl ⟨rfl, rfl, rfl⟩ rfl
  · exact CloseMail.exchange (by intro _ impossible; cases impossible)
      (by intro impossible; cases impossible) rfl ⟨rfl, rfl, rfl⟩ rfl

private theorem waitingNoticeSettles (merge : OpaqueMerge.State) :
    ChildExchange Original (readersDeparted merge false) grantMailBoth (.parent subjectDuty) (noticeReply merge) ∧
    DurableReply (readersDeparted merge true) (.parent subjectDuty) = none := by
  exact ⟨CloseMail.exchange (by intro _ impossible; cases impossible)
    (by intro impossible; cases impossible) rfl ⟨rfl, rfl, rfl⟩ rfl, rfl⟩

private def noticeSample (merge : OpaqueMerge.State) (bad : Bool) : Nat → RuleRunner.State
  | 7 => if bad then waitingFork merge else noticeQueued merge
  | 8 => if bad then waitingFork merge else noticeOwed merge
  | 9 => afterReadOrMiss merge bad
  | 10 => parentDeparted merge bad
  | 11 | 12 | 13 | 14 => readersDeparted merge bad
  | _ => waitingFork merge

private def noticeWire (bad : Bool) : Nat → Option SenderAction
  | 0 => some (.offer (.grant 8))
  | 1 => some (.arrive (.grant 8))
  | 2 => some (.receive (.grant 8))
  | 3 => some (.offer (.grant 9))
  | 4 => some (.arrive (.grant 9))
  | 5 => some (.receive (.grant 9))
  | 11 => if bad then none else some (.offer (.parent subjectDuty))
  | 12 => if bad then none else some (.arrive (.parent subjectDuty))
  | 13 => if bad then none else some (.receive (.parent subjectDuty))
  | _ => none

private def noticeSender (merge : OpaqueMerge.State) (bad : Bool) : Nat → SenderState
  | 0 => {}
  | 1 => CloseMail.offered {} (.grant 8)
  | 2 => CloseMail.arrived {} (.grant 8)
  | 3 => grantMailOne
  | 4 => CloseMail.offered grantMailOne (.grant 9)
  | 5 => CloseMail.arrived grantMailOne (.grant 9)
  | 12 => if bad then grantMailBoth else CloseMail.offered grantMailBoth (.parent subjectDuty)
  | 13 => if bad then grantMailBoth else CloseMail.arrived grantMailBoth (.parent subjectDuty)
  | 14 => childEndMail merge bad
  | _ => grantMailBoth

private def noticeOwner (bad : Bool) : Nat → Part
  | 0 | 3 => .dispatch
  | 7 | 11 => if bad then .daemon else .dispatch
  | _ => .daemon

private def noticeEvent (bad : Bool) : Nat → RuleRunner.Event
  | 6 => .fleet (enqueue subjectDuty)
  | 7 => if bad then .fleet releaseSample else .fleet (.base (.engine (.commit subjectDuty)))
  | 8 => if bad then .fleet releaseSample else .dutyInput (.parent subjectDuty) 5
  | 9 => .fleet (endEvent 5)
  | 10 => .fleet (endEvent 6)
  | n => ((noticeWire bad n).map RuleRunner.Event.sender).getD (.fleet releaseSample)

private theorem sampleInBoth {s : RuleRunner.State} (bad : Bool)
    (untracked : s.gap = none) (unattached : s.modeIssue = none) (quiet : s.native.pendingInput = none) :
    RuleRunner.Step (ChildFailureBoot.bootPolicy bad) s .daemon (.fleet releaseSample) s := by
  cases bad
  · exact releaseSampleStep rfl untracked unattached quiet
  · exact ChildFailureBoot.baseFleetKeepsChildPolicy (releaseSampleStep rfl untracked unattached quiet)
      (by intro impossible; cases impossible)

private theorem noticeFollows (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 14) :
    ComposedStep (ChildFailureBoot.bootPolicy bad) (noticeSample merge bad n) (noticeSender merge bad n)
      (noticeOwner bad n) (noticeEvent bad n) (noticeWire bad n)
      (noticeSample merge bad (n + 1)) (noticeSender merge bad (n + 1)) := by
  have grants := waitingGrantsSettle merge bad
  have starts := failureWaitArms merge
  have endings := waitReadersEndOnBothArms merge bad
  have quiet {s t : RuleRunner.State} {p e mail}
      (step : RuleRunner.Step (ChildFailureBoot.bootPolicy bad) s p e t)
      (ready : s.native.pendingInput = none) :
      ComposedStep (ChildFailureBoot.bootPolicy bad) s mail p e none t mail :=
    CloseMail.normalLocalStep step (by simp [Rules.allowsNormal, ready])
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact grants.1.1
  · exact grants.1.2.1
  · exact grants.1.2.2
  · exact grants.2.1
  · exact grants.2.2.1
  · exact grants.2.2.2
  · cases bad
    · exact quiet starts.1 rfl
    · exact quiet starts.2.1 rfl
  · cases bad
    · exact quiet starts.2.2.1 rfl
    · exact quiet (sampleInBoth true rfl rfl rfl) rfl
  · cases bad
    · exact quiet starts.2.2.2.1 rfl
    · exact quiet (sampleInBoth true rfl rfl rfl) rfl
  · exact quiet endings.1 (by cases bad <;> rfl)
  · exact quiet endings.2.1 (by cases bad <;> rfl)
  · cases bad
    · exact (waitingNoticeSettles merge).1.1
    · exact quiet (sampleInBoth true rfl rfl rfl) rfl
  · cases bad
    · exact (waitingNoticeSettles merge).1.2.1
    · exact quiet (sampleInBoth true rfl rfl rfl) rfl
  · cases bad
    · exact (waitingNoticeSettles merge).1.2.2
    · exact quiet (sampleInBoth true rfl rfl rfl) rfl
  · omega

private def noticePrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (ChildFailureBoot.bootPolicy bad) 14 where
  state := noticeSample merge bad
  sender := noticeSender merge bad
  owner := noticeOwner bad
  event := noticeEvent bad
  senderEvent := noticeWire bad
  valid := noticeFollows merge bad

private def failurePrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (ChildFailureBoot.bootPolicy bad) 48 := by
  let boot := ChildFailureBoot.failureBootPrefix merge bad
  let notice := noticePrefix merge bad
  have initialState : notice.state 0 = boot.state 34 := rfl
  have initialSender : notice.sender 0 = boot.sender 34 := rfl
  let sample {α : Type} (early later : Nat → α) (n : Nat) : α :=
    if n < 34 then early n else later (n - 34)
  refine ⟨sample boot.state notice.state, sample boot.sender notice.sender, sample boot.owner notice.owner,
    sample boot.event notice.event, sample boot.senderEvent notice.senderEvent, ?_⟩
  intro n inside
  have shared {α : Type} {early later : Nat → α} (atCut : later 0 = early 34) (m : Nat) (within : m ≤ 34) :
      sample early later m = early m := by
    by_cases before : m < 34
    · exact ite_eq_left before
    · have cut : m = 34 := by omega
      subst m
      exact (ite_eq_right (Nat.lt_irrefl 34)).trans atCut
  by_cases before : n < 34
  · rw [shared initialState n (by omega), shared initialState (n + 1) (by omega),
      shared initialSender n (by omega), shared initialSender (n + 1) (by omega)]
    simpa only [sample, before, ite_true] using boot.valid n before
  · have next : ¬ n + 1 < 34 := by omega
    have index : n + 1 - 34 = n - 34 + 1 := by omega
    simpa only [sample, before, next, ite_false, index] using notice.valid (n - 34) (by omega)

private theorem departedNoWorker (merge : OpaqueMerge.State) (bad : Bool) :
    ∀ id key, (world (readersDeparted merge bad)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  have old (id key) : (world (afterReadOrMiss merge bad)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
    cases bad <;> exact waitingNoWorker merge id key
  intro id key found
  change put (put (world (afterReadOrMiss merge bad)).daemon.attempts 5 (some ⟨subjectDuty.parent, .architect, .ended⟩))
    6 (some ⟨subjectDuty.child, .architect, .ended⟩) id = some _ at found
  by_cases child : id = 6
  · simp [put, child] at found
  · by_cases parent : id = 5
    · simp [put, parent] at found
    · simp only [put, ite_eq_right child, ite_eq_right parent] at found
      exact old _ _ found

private theorem failureAfterDepartures (merge : OpaqueMerge.State) :
    RecurrentCut (readersDeparted merge true) {} subjectDuty := by
  have initial := failureWaitCut merge
  exact ⟨rfl, rfl, initial.due, rfl, rfl, rfl, rfl, rfl, rfl, rfl, departedNoWorker merge true⟩

private def missedTail (merge : OpaqueMerge.State) : Runner fault :=
  failureTail (failureAfterDepartures merge) (childEndMail merge true)

private theorem missedTailClock (merge : OpaqueMerge.State) : ClockRuns (missedTail merge) := by
  intro n deadline
  let bound := max n deadline
  have step : n ≤ bound := Nat.le_max_left ..
  have reached : deadline ≤ bound := Nat.le_max_right ..
  refine ⟨2 * bound, by omega, ?_⟩
  change deadline ≤ (readersDeparted merge true).fleet.now + (2 * bound) / 2
  omega

private def missedRun (merge : OpaqueMerge.State) : Runner fault :=
  (failurePrefix merge true).join (missedTail merge) rfl rfl rfl

private def readTail (merge : OpaqueMerge.State) : Runner Original where
  state n := atClock (readersDeparted merge false) ((readersDeparted merge false).fleet.now + n)
  owner _ := .daemon
  event _ := .fleet .tick
  sender _ := childEndMail merge false
  senderEvent _ := none
  valid n := by
    have tick := settledClockStep (rules := Original) (readersDeparted merge false)
      ((readersDeparted merge false).fleet.now + n) rfl rfl rfl rfl (departedNoWorker merge false)
    exact CloseMail.normalLocalStep tick trivial

private def readRun (merge : OpaqueMerge.State) : Runner Original :=
  (failurePrefix merge false).join (readTail merge) rfl rfl rfl

private theorem readOutcome (merge : OpaqueMerge.State) (b : Boundary) :
    ∃ m ≥ 40, (fleet ((readRun merge).state m)).engine.owed subjectDuty ≠ none ∧
      ∃ k ≥ m, ∃ id, ReadDuty (readRun merge) b k (.parent subjectDuty) subjectDuty.parent id := by
  let same := ((failurePrefix merge false).joinBefore (readTail merge) rfl rfl rfl).1
  have owed : (readRun merge).state 42 = noticeOwed merge := (same 42 (by decide)).1
  have read : (readRun merge).state 43 = noticeRead merge := (same 43 (by decide)).1
  have edges := failureWaitArms merge
  refine ⟨42, by decide, ?_, 42, Nat.le_refl _, 5, ?_⟩
  · rw [owed, edges.2.2.2.2.1]
    intro impossible
    cases impossible
  · unfold ReadDuty
    rw [owed, read]
    exact ⟨⟨rfl, rfl⟩, ⟨_, rfl, rfl, .inl rfl⟩, edges.2.2.2.2.2.1, edges.2.2.2.2.2.2⟩

private theorem missedOutcome (merge : OpaqueMerge.State) :
    ∀ m ≥ 40, subjectDuty.current (world ((missedRun merge).state m)) ∧
      (fleet ((missedRun merge).state m)).engine.owed subjectDuty = none := by
  intro m after
  let p := failurePrefix merge true
  let t := missedTail merge
  by_cases late : 48 ≤ m
  · let j := m - 48
    have index : m = 48 + j := by dsimp [j]; omega
    have headed : (missedRun merge).state m = t.state j :=
      (congrArg (missedRun merge).state index).trans (p.joinStateAtTail t rfl rfl rfl j)
    rw [headed]
    exact failureTailNeverOwes (failureAfterDepartures merge) _ j
  · have same : (missedRun merge).state m = p.state m := ((p.joinBefore t rfl rfl rfl).1 m (by omega)).1
    rw [same]
    have exactIndex : m = 40 ∨ m = 41 ∨ m = 42 ∨ m = 43 ∨ m = 44 ∨ m = 45 ∨ m = 46 ∨ m = 47 := by omega
    rcases exactIndex with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact ⟨(failureWaitCut merge).due.1, rfl⟩

private theorem failureAtFork (merge : OpaqueMerge.State) (b : Boundary)
    (limits : ∀ i, b.failureLimit i = ({} : Limits).failure i) :
    ParentDue ((readRun merge).state 40) b subjectDuty ∧
      ParentDue ((missedRun merge).state 40) b subjectDuty := by
  have fromWait := (failureWaitCut merge).due
  have localDue : ParentDue (waitingFork merge) b subjectDuty := by
    refine ⟨fromWait.1, fromWait.2.1, fromWait.2.2.1, ?_⟩
    change ∃ retry, (fleet (waitingFork merge)).engine.retries subjectDuty.child = some retry ∧
      0 < b.failureLimit subjectDuty.child.issue ∧ b.failureLimit subjectDuty.child.issue ≤ retry.consecutive
    rw [limits]
    exact fromWait.2.2.2
  have good : (readRun merge).state 40 = waitingFork merge :=
    (((failurePrefix merge false).joinBefore (readTail merge) rfl rfl rfl).1 40 (by decide)).1
  have bad : (missedRun merge).state 40 = waitingFork merge :=
    (((failurePrefix merge true).joinBefore (missedTail merge) rfl rfl rfl).1 40 (by decide)).1
  exact ⟨good ▸ localDue, bad ▸ localDue⟩

#print axioms missedOutcome
#print axioms failureAtFork

#print axioms readOutcome

#print axioms failurePrefix
#print axioms missedTailClock
private def failureScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 1)))))
  | 1 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 2 => some (.eligibility (ChildFailureBoot.verdict 1))
  | 5 => some (.eligibility (ChildFailureBoot.verdict 0))
  | 20 => some (.ready 5)
  | 22 => some (.agent (.base (.engine (.engine (.authorAsk 40 5)))))
  | 24 => some (.agent (.base (.engine (.engine (.declarePersonWait 1 40 5)))))
  | 28 => some (.ready 6)
  | 30 => some (.agent (.base (.engine (.engine (.authorAsk 41 6)))))
  | 32 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 41 6)))))
  | 35 => some (.senderAccepted (.grant 8))
  | 38 => some (.senderAccepted (.grant 9))
  | 42 => some (.dutyTaken (.parent subjectDuty) 5)
  | 46 => some (.senderAccepted (.parent subjectDuty))
  | _ => none

private def takesFailureInput (bad : Bool) (n : Nat) : Bool :=
  !bad || decide (n ≠ 42 ∧ n ≠ 46)

private def failureInputs (bad : Bool) : InputTrace :=
  FairContinuation.sampleScript failureScript (takesFailureInput bad) {}

private theorem takesFailureCommand (bad : Bool) (n : Nat) (entry : Input)
    (found : failureScript n = some entry) (mandatory : ¬ ResponseInput entry) :
    takesFailureInput bad n = true := by
  by_cases receipt : n = 42
  · subst n
    have same : Input.dutyTaken (.parent subjectDuty) 5 = entry := Option.some.inj found
    subst entry
    exact (mandatory trivial).elim
  · by_cases reply : n = 46
    · subst n
      have same : Input.senderAccepted (.parent subjectDuty) = entry := Option.some.inj found
      subst entry
      exact (mandatory trivial).elim
    · simp [takesFailureInput, receipt, reply]

private theorem matchedFailureScript :
    MatchedArrivals (failureInputs false) (failureInputs true) 40 true := by
  apply FairContinuation.sampleScriptMatches
  · intro n early
    have duty : n ≠ 42 := by omega
    have reply : n ≠ 46 := by omega
    simp [takesFailureInput, duty, reply]
  · intro n entry found mandatory
    rw [takesFailureCommand false n entry found mandatory, takesFailureCommand true n entry found mandatory]

private def failureArm (merge : OpaqueMerge.State) (bad : Bool) : Runner (ChildFailureBoot.bootPolicy bad) := by
  cases bad
  · exact readRun merge
  · exact missedRun merge

private theorem failureBefore (merge : OpaqueMerge.State) (bad : Bool) :
    (∀ n ≤ 48, (failureArm merge bad).state n = (failurePrefix merge bad).state n ∧
      (failureArm merge bad).sender n = (failurePrefix merge bad).sender n) ∧
    (∀ n < 48, (failureArm merge bad).owner n = (failurePrefix merge bad).owner n ∧
      (failureArm merge bad).event n = (failurePrefix merge bad).event n ∧
      (failureArm merge bad).senderEvent n = (failurePrefix merge bad).senderEvent n) := by
  cases bad
  · exact (failurePrefix merge false).joinBefore (readTail merge) rfl rfl rfl
  · exact (failurePrefix merge true).joinBefore (missedTail merge) rfl rfl rfl

private def FailureTailLabel (e : RuleRunner.Event) : Prop :=
  e = .fleet .tick ∨ e = .fleet (enqueue subjectDuty)

private theorem failureAfter (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (late : 48 ≤ n) :
    (failureArm merge bad).owner n = .daemon ∧
    (failureArm merge bad).senderEvent n = none ∧ FailureTailLabel ((failureArm merge bad).event n) := by
  let j := n - 48
  have index : n = 48 + j := by dsimp [j]; omega
  rw [index]
  cases bad
  · let p := failurePrefix merge false
    let t := readTail merge
    exact ⟨p.joinOwnerAtTail t rfl rfl rfl j, p.joinSenderEventAtTail t rfl rfl rfl j,
      .inl (p.joinEventAtTail t rfl rfl rfl j)⟩
  · let p := failurePrefix merge true
    let t := missedTail merge
    refine ⟨p.joinOwnerAtTail t rfl rfl rfl j, p.joinSenderEventAtTail t rfl rfl rfl j, ?_⟩
    have eq : (failureArm merge true).event (48 + j) = t.event j := p.joinEventAtTail t rfl rfl rfl j
    rw [eq]
    change FailureTailLabel (if j % 2 = 0 then .fleet (enqueue subjectDuty) else .fleet .tick)
    by_cases even : j % 2 = 0
    · exact .inr (ite_eq_left even)
    · exact .inl (ite_eq_right even)

@[local simp] private theorem failureInputAt (bad : Bool) (n : Nat) :
    (failureInputs bad).at n = if takesFailureInput bad n then failureScript n else none := by
  simp [failureInputs]

private theorem failureInputCommon (n : Nat) (notDuty : n ≠ 42) (notReply : n ≠ 46) :
    (failureInputs false).at n = (failureInputs true).at n := by
  simp [takesFailureInput, notDuty, notReply]

private theorem failureInputPast (bad : Bool) (n : Nat) (late : 48 ≤ n) : (failureInputs bad).at n = none := by
  have script : failureScript n = none := by
    have n' : ∃ rest, n = rest + 48 := ⟨n - 48, by omega⟩
    obtain ⟨rest, rfl⟩ := n'
    rfl
  simp [script]

private theorem mutantHasNoFailureNotice (merge : OpaqueMerge.State) (n : Nat) (throughReply : n ≤ 46) :
    let s := (failureArm merge true).state n
    (fleet s).engine.owed subjectDuty = none ∧ (fleet s).engine.refused subjectDuty = none := by
  have state := ((failureBefore merge true).1 n (by omega)).1
  dsimp only
  rw [state]
  by_cases first : n < 34
  · have boot : (failurePrefix merge true).state n = (ChildFailureBoot.failureBootPrefix merge true).state n :=
      ite_eq_left first
    rw [boot]
    exact ChildFailureBoot.bootHasNoFailureNotice merge true n first
  · have notice : (failurePrefix merge true).state n = noticeSample merge true (n - 34) := ite_eq_right first
    rw [notice]
    let j := n - 34
    have upper : j ≤ 12 := by dsimp [j]; omega
    change (fleet (noticeSample merge true j)).engine.owed subjectDuty = none ∧
      (fleet (noticeSample merge true j)).engine.refused subjectDuty = none
    rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | j <;>
      first | exact ⟨rfl, rfl⟩ | omega

private theorem matchFailureResponses (merge : OpaqueMerge.State) :
    CausalArrivals (failureArm merge false) (failureArm merge true) (failureInputs false) (failureInputs true) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id seen _
    by_cases duty : n = 42
    · subst n; cases seen
    by_cases reply : n = 46
    · subst n; cases seen
    exact (failureInputCommon n duty reply).symm
  · intro n id seen _
    by_cases duty : n = 42
    · subst n; cases seen
    by_cases reply : n = 46
    · subst n; cases seen
    exact failureInputCommon n duty reply
  · intro n req seen caused
    by_cases duty : n = 42
    · subst n; cases seen
    by_cases reply : n = 46
    · subst n
      have fixed : RequestRef.parent subjectDuty = req := Input.senderAccepted.inj (Option.some.inj seen)
      subst req
      obtain ⟨m, earlier, present⟩ := caused
      have vacant := mutantHasNoFailureNotice merge m earlier
      change (match (fleet ((failureArm merge true).state m)).engine.refused subjectDuty with
        | some () => some ReplyPayload.parentRefused
        | none => ((fleet ((failureArm merge true).state m)).engine.owed subjectDuty).map ReplyPayload.parentCommitted) ≠
          none at present
      rw [vacant.1, vacant.2] at present
      exact (present rfl).elim
    · exact (failureInputCommon n duty reply).symm
  · intro n req seen _
    by_cases duty : n = 42
    · subst n; cases seen
    by_cases reply : n = 46
    · subst n; cases seen
    exact failureInputCommon n duty reply
  · intro n stop seen _
    by_cases duty : n = 42
    · subst n; cases seen
    by_cases reply : n = 46
    · subst n; cases seen
    exact (failureInputCommon n duty reply).symm
  · intro n stop seen _
    by_cases duty : n = 42
    · subst n; cases seen
    by_cases reply : n = 46
    · subst n; cases seen
    exact failureInputCommon n duty reply
  · intro n duty id seen offered
    by_cases receipt : n = 42
    · subst n
      have fixed : Input.dutyTaken (.parent subjectDuty) 5 = Input.dutyTaken duty id := Option.some.inj seen
      cases fixed
      obtain ⟨_, _, _, _, _, ⟨record, found⟩, _, _⟩ := offered
      rw [(mutantHasNoFailureNotice merge 42 (by decide)).1] at found
      cases found
    · by_cases reply : n = 46
      · subst n; cases seen
      exact (failureInputCommon n receipt reply).symm
  · intro n duty id seen _
    by_cases receipt : n = 42
    · subst n; cases seen
    by_cases reply : n = 46
    · subst n; cases seen
    exact failureInputCommon n receipt reply

private structure FailureInputPoint (n : Nat) (label : RuleRunner.Event) (owner : Part)
    (wire : Option SenderAction) (input : Option Input) : Prop where
  native : ∀ entry, nativeInputAt label = some entry → input = some entry
  reverseNative : ∀ entry, entry.isNativeIntake → input = some entry → nativeInputAt label = some entry
  ready : ∀ id, input = some (.ready id) ↔ label = .ingress (.ready id)
  stop : ∀ receipt, input = some (.stopFeed receipt) ↔ label = .ingress (.stopFeed receipt)
  connected : ∀ id, timedEvent label = some (.connected id) → (n = 21 ∧ id = 5) ∨ (n = 29 ∧ id = 6)
  noAnswer : ∀ ask, timedEvent label ≠ some (.base (.engine (.engine (.answerAsk ask))))
  noBegin : ∀ ep, timedEvent label ≠ some (.beginRelease ep)
  endRelease : ∀ ep, input = some (.releaseEnd ep) ↔ label = .releaseEndInput ep
  noLoss : ∀ id, label ≠ .request (.lose id)
  noDisconnect : label ≠ .gap .disconnect
  agent : ∀ e, wire = none → owner = .agent → timedEvent label = some e → input = some (.agent e)
  arrive : ∀ req, wire = some (.arrive req) → input = some (.senderAccepted req)
  noReplyLoss : ∀ req, wire ≠ some (.lose req)
  noSilence : ∀ req, wire ≠ some (.silence req)
  controller : ∀ e, owner = .controller → timedEvent label = some e → input = some (.controller e)
  dispatch : ∀ e, owner = .dispatch → timedEvent label = some e → DispatchCommand e → input = some (.dispatch e)

private abbrev BootInputPoint (bad : Bool) (n : Nat) :=
  FailureInputPoint n (ChildFailureBoot.bootEvent n) (ChildFailureBoot.bootOwner n) none ((failureInputs bad).at n)

private abbrev NoticeInputPoint (bad : Bool) (n : Nat) :=
  FailureInputPoint (34 + n) (noticeEvent bad n) (noticeOwner bad n) (noticeWire bad n)
    ((failureInputs bad).at (34 + n))

attribute [local simp] failureScript takesFailureInput timedEvent RuleRunner.Event.capturedFleet
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand RuleRunner.EligibilityVerdict.event
attribute [local simp] noticeEvent noticeOwner noticeWire ChildFailureBoot.bootEvent ChildFailureBoot.bootOwner
attribute [local simp] WaitRegistration.event WaitRegistration.owner
attribute [local simp] releaseSample endEvent ParentCapacityControls.enqueueEvent
attribute [local simp] grantAnswerEvent NativeDuties.Event.timedEvent

local macro "failure_indices " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | tail)

local macro "prove_failure_points " n:Lean.Parser.Tactic.elimTarget "," b:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| failure_indices $n <;> first | omega |
    (cases $b <;> constructor <;> intros <;> simp_all <;> (subst_vars; simp_all)))

private theorem firstBootInputs (bad : Bool) (n : Nat) (early : n < 8) : BootInputPoint bad n := by
  prove_failure_points n, bad

private theorem firstTrialBeforeTick (bad : Bool) (n : Nat) (lower : 8 ≤ n) (upper : n < 13) :
    BootInputPoint bad n := by
  prove_failure_points n, bad

private theorem secondTrialBeforeRetry (bad : Bool) (n : Nat) (lower : 13 ≤ n) (upper : n < 18) :
    BootInputPoint bad n := by
  prove_failure_points n, bad

private theorem firstTrialInputs (bad : Bool) (n : Nat) (lower : 8 ≤ n) (upper : n < 18) : BootInputPoint bad n := by
  by_cases first : n < 13
  · exact firstTrialBeforeTick bad n lower first
  · exact secondTrialBeforeRetry bad n (by omega) upper

private theorem parentReadyInputs (bad : Bool) (n : Nat) (lower : 18 ≤ n) (upper : n < 26) : BootInputPoint bad n := by
  prove_failure_points n, bad

private theorem childConnectInputs (bad : Bool) (n : Nat) (lower : 26 ≤ n) (upper : n < 30) :
    BootInputPoint bad n := by
  prove_failure_points n, bad

private theorem childWaitInputs (bad : Bool) (n : Nat) (lower : 30 ≤ n) (upper : n < 34) :
    BootInputPoint bad n := by
  prove_failure_points n, bad

private theorem childReadyInputs (bad : Bool) (n : Nat) (lower : 26 ≤ n) (upper : n < 34) : BootInputPoint bad n := by
  by_cases connects : n < 30
  · exact childConnectInputs bad n lower connects
  · exact childWaitInputs bad n (by omega) upper

private theorem grantNoticeInputs (bad : Bool) (n : Nat) (upper : n < 7) : NoticeInputPoint bad n := by
  prove_failure_points n, bad

private theorem parentNoticeInputs (bad : Bool) (n : Nat) (lower : 7 ≤ n) (upper : n < 14) : NoticeInputPoint bad n := by
  prove_failure_points n, bad

private theorem failurePoint (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let r := failureArm merge bad
    FailureInputPoint n (r.event n) (r.owner n) (r.senderEvent n) ((failureInputs bad).at n) := by
  dsimp only
  by_cases early : n < 48
  · obtain ⟨owner, event, wire⟩ := (failureBefore merge bad).2 n early
    rw [owner, event, wire]
    by_cases boot : n < 34
    · have raw : BootInputPoint bad n := by
        by_cases first : n < 8
        · exact firstBootInputs bad n first
        by_cases trials : n < 18
        · exact firstTrialInputs bad n (by omega) trials
        by_cases parent : n < 26
        · exact parentReadyInputs bad n (by omega) parent
        · exact childReadyInputs bad n (by omega) boot
      simpa only [failurePrefix, boot, ite_true, ChildFailureBoot.failureBootPrefix] using raw
    · have atIndex : 34 + (n - 34) = n := by omega
      have raw : NoticeInputPoint bad (n - 34) := by
        by_cases grants : n - 34 < 7
        · exact grantNoticeInputs bad _ grants
        · exact parentNoticeInputs bad _ (by omega) (by omega)
      change FailureInputPoint (34 + (n - 34)) (noticeEvent bad (n - 34)) (noticeOwner bad (n - 34))
        (noticeWire bad (n - 34)) ((failureInputs bad).at (34 + (n - 34))) at raw
      rw [atIndex] at raw
      simpa only [failurePrefix, boot, ite_false, noticePrefix] using raw
  · obtain ⟨owner, wire, event | event⟩ := failureAfter merge bad n (by omega)
    all_goals
      rw [owner, wire, event, failureInputPast bad n (by omega)]
      constructor <;> simp

private theorem failureFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (failureArm merge bad) (failureInputs bad) := by
  let sample := failurePoint merge bad
  refine ⟨⟨fun n => (sample n).native, fun n => (sample n).reverseNative⟩,
    fun n => (sample n).ready, fun n => (sample n).stop, ?_,
    fun n ask h => ((sample n).noAnswer ask h).elim,
    fun n ep h => ((sample n).noBegin ep h).elim,
    fun n => (sample n).endRelease, fun n id h => ((sample n).noLoss id h).elim,
    fun n h => ((sample n).noDisconnect h).elim,
    fun n => (sample n).agent, fun n => (sample n).arrive,
    fun n req h => ((sample n).noReplyLoss req h).elim, fun n req h => ((sample n).noSilence req h).elim,
    fun n => (sample n).controller, fun n => (sample n).dispatch,
    FairContinuation.sampleScriptDelivers (takesFailureCommand bad),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, ?_⟩
  · intro n id event
    rcases (sample n).connected id event with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨20, by decide, by cases bad <;> rfl⟩
    · exact ⟨28, by decide, by cases bad <;> rfl⟩
  · rw [((failureBefore merge bad).1 0 (by decide)).1]
    rfl

private theorem failureReadyOrder (bad : Bool) (n id : Nat) (ready : (failureInputs bad).at n = some (.ready id)) :
    (n = 20 ∧ id = 5) ∨ (n = 28 ∧ id = 6) := by
  by_cases early : n < 48
  · failure_indices n <;> first | omega | (cases bad <;> cases ready <;> decide)
  · rw [failureInputPast bad n (by omega)] at ready
    cases ready

private theorem failureAcceptedOrder (bad : Bool) (n : Nat) (request : RequestRef)
    (accepted : (failureInputs bad).at n = some (.senderAccepted request)) :
    (n = 35 ∧ request = .grant 8) ∨ (n = 38 ∧ request = .grant 9) ∨
      (n = 46 ∧ request = .parent subjectDuty ∧ bad = false) := by
  by_cases early : n < 48
  · failure_indices n <;> first | omega | (cases bad <;> cases accepted <;> exact
      (by first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr (.inl ⟨rfl, rfl⟩) |
        exact Or.inr (.inr ⟨rfl, rfl, rfl⟩)))
  · rw [failureInputPast bad n (by omega)] at accepted
    cases accepted

private theorem failureArmsCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (failureArm merge bad) (failureInputs bad) := by
  have before := failureBefore merge bad
  refine ⟨failureFits merge bad, ?_, ?_, ?_⟩
  · intro n id event
    have ready := ((failurePoint merge bad n).ready id).mpr event
    rcases failureReadyOrder bad n id ready with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨19, by decide, subjectDuty.parent, ?_⟩
      unfold StartSent Seen
      rw [(before.2 19 (by decide)).2.1, (before.1 20 (by decide)).1]
      exact ⟨rfl, rfl, rfl⟩
    · refine ⟨27, by decide, subjectDuty.child, ?_⟩
      unfold StartSent Seen
      rw [(before.2 27 (by decide)).2.1, (before.1 28 (by decide)).1]
      exact ⟨rfl, rfl, rfl⟩
  · intro n receipt event
    have impossible := ((failurePoint merge bad n).stop receipt).mpr event
    by_cases early : n < 48
    · failure_indices n <;> first | omega | (cases bad <;> cases impossible)
    · rw [failureInputPast bad n (by omega)] at impossible
      cases impossible
  · intro n request accepted
    rcases failureAcceptedOrder bad n request accepted with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl, rfl⟩
    · refine ⟨35, Nat.le_refl _, ?_⟩
      rw [(before.1 35 (by decide)).1]
      intro impossible
      cases impossible
    · refine ⟨38, Nat.le_refl _, ?_⟩
      rw [(before.1 38 (by decide)).1]
      intro impossible
      cases impossible
    · refine ⟨46, Nat.le_refl _, ?_⟩
      rw [(before.1 46 (by decide)).1]
      intro impossible
      cases impossible

private theorem failureArmsBoot (merge : OpaqueMerge.State) (bad : Bool) :
    Boots (failureArm merge bad) := by
  obtain ⟨state, sender⟩ := (failureBefore merge bad).1 0 (by decide)
  unfold Boots
  dsimp only
  rw [state, sender]
  exact ⟨⟨2, 1, 1, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

private theorem failureSharedHistory (merge : OpaqueMerge.State) :
    (∀ n ≤ 40, (readRun merge).state n = (missedRun merge).state n ∧
      (readRun merge).sender n = (missedRun merge).sender n) ∧
    (∀ n < 40, (readRun merge).owner n = (missedRun merge).owner n ∧
      (readRun merge).event n = (missedRun merge).event n ∧
      (readRun merge).senderEvent n = (missedRun merge).senderEvent n) := by
  constructor
  · intro n early
    obtain ⟨g, gs⟩ := (failureBefore merge false).1 n (by omega)
    obtain ⟨b, bs⟩ := (failureBefore merge true).1 n (by omega)
    change (failureArm merge false).state n = (failureArm merge true).state n ∧
      (failureArm merge false).sender n = (failureArm merge true).sender n
    rw [g, gs, b, bs]
    by_cases boot : n < 34
    · simp only [failurePrefix, boot, ite_true, ChildFailureBoot.failureBootPrefix, and_self]
    · simp only [failurePrefix, boot, ite_false, noticePrefix]
      let k := n - 34
      have index : k ≤ 6 := by dsimp [k]; omega
      change noticeSample merge false k = noticeSample merge true k ∧ noticeSender merge false k = noticeSender merge true k
      rcases k with _ | _ | _ | _ | _ | _ | _ | k <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n early
    obtain ⟨g, ge, gs⟩ := (failureBefore merge false).2 n (by omega)
    obtain ⟨b, be, bs⟩ := (failureBefore merge true).2 n (by omega)
    change (failureArm merge false).owner n = (failureArm merge true).owner n ∧
      (failureArm merge false).event n = (failureArm merge true).event n ∧
      (failureArm merge false).senderEvent n = (failureArm merge true).senderEvent n
    rw [g, ge, gs, b, be, bs]
    by_cases boot : n < 34
    · simp only [failurePrefix, boot, ite_true, ChildFailureBoot.failureBootPrefix, and_self]
    · simp only [failurePrefix, boot, ite_false, noticePrefix]
      let k := n - 34
      have index : k < 6 := by dsimp [k]; omega
      change noticeOwner false k = noticeOwner true k ∧ noticeEvent false k = noticeEvent true k ∧
        noticeWire false k = noticeWire true k
      rcases k with _ | _ | _ | _ | _ | _ | k <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem departedHeldKeys (merge : OpaqueMerge.State) (bad : Bool) (key : EscalationKey)
    (held : (fleet (readersDeparted merge bad)).hasAdmittedSlot key) :
    key = subjectDuty.parent ∨ key = subjectDuty.child := by
  obtain ⟨reservation, present, address, _⟩ := held
  have choices : reservation ∈
      ([⟨9, subjectDuty.child, ⟨1, 0⟩, .needsGrant⟩,
        ⟨8, subjectDuty.parent, ⟨1, 0⟩, .needsGrant⟩] : List Admission.Reservation) :=
    by cases bad <;> exact present
  simp only [List.mem_cons, List.not_mem_nil, or_false] at choices
  rcases choices with rfl | rfl
  · exact .inr address.symm
  · exact .inl address.symm

private theorem departedWaits (merge : OpaqueMerge.State) (bad : Bool) (key : EscalationKey)
    (held : (fleet (readersDeparted merge bad)).hasAdmittedSlot key) :
    (world (readersDeparted merge bad)).openPersonWait key := by
  obtain ⟨_, _, first, second, _⟩ := waitReadersEndOnBothArms merge bad
  rcases departedHeldKeys merge bad key held with rfl | rfl
  · exact first
  · exact second

private theorem departedCannotRetry (merge : OpaqueMerge.State) (bad : Bool) (time : Nat)
    (key : EscalationKey) (id : SessionId) (next : TimedFleet.State) :
    ¬ TimedFleet.Step (atClock (readersDeparted merge bad) time).fleet .daemon (.start key id) next := by
  intro step
  cases step
  cases ‹Fleet.Step _ _ (.engine (.retryArchitect _ _)) _›
  have eligible : (fleet (readersDeparted merge bad)).startsOpen ∧
      (fleet (readersDeparted merge bad)).hasAdmittedSlot key := by assumption
  have waiting := departedWaits merge bad key eligible.2
  cases ‹V7.Step _ _ (.retryArchitect _ _) _›
  exact (by assumption : ¬ (world (readersDeparted merge bad)).openPersonWait key) waiting

private theorem departedCannotOpenChoice (merge : OpaqueMerge.State) (bad : Bool) (time : Nat)
    (key : EscalationKey) : ¬ NativeChoice.idleScope (atClock (readersDeparted merge bad) time).fleet key := by
  intro scope
  obtain ⟨id, ask, registered, stored, keyMatches, _⟩ := departedWaits merge bad key scope.2.1
  exact (scope.2.2.1 id ask registered stored) keyMatches

private theorem departedCannotWake (merge : OpaqueMerge.State) (bad : Bool) (time : Nat) (issue : IssueId) :
    ¬ (atClock (readersDeparted merge bad) time).fleet.wakeReady issue := by
  rintro ⟨id, _, _, _, answered, _⟩
  cases bad <;> cases answered

private theorem departedOnlyFailureDue (merge : OpaqueMerge.State) (bad : Bool) (time : Nat) (key : ParentDutyKey)
    (due : NativeTiming.parentDue {} (atClock (readersDeparted merge bad) time).fleet key) :
    key = subjectDuty := by
  obtain ⟨⟨related, parent, child, parentFound, childFound, parentKey, childKey, _, childNotAdmitted, generation⟩,
    _, episode, _⟩ := due
  have links : (world (atClock (readersDeparted merge bad) time)).dispatch.parents =
      put (fun _ : IssueId => none) 0 (some 1) := by
    cases bad <;> funext i <;>
      change put (put (fun _ : IssueId => none) 1 none) 0 (some 1) i =
        put (fun _ : IssueId => none) 0 (some 1) i <;> by_cases zero : i = 0 <;> simp [put, zero]
  rw [links] at related
  have childAddress : key.child.issue = 0 := by
    by_cases here : key.child.issue = 0
    · exact here
    · simp [put, here] at related
  have parentAddress : key.parent.issue = 1 := by
    simp [put, childAddress] at related
    exact related.symm
  have parentAt : (world (atClock (readersDeparted merge bad) time)).dispatch.issues 1 =
      some { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ } := by cases bad <;> rfl
  have childAt : (world (atClock (readersDeparted merge bad) time)).dispatch.issues 0 =
      some { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ } := by cases bad <;> rfl
  rw [parentAddress, parentAt] at parentFound
  rw [childAddress, childAt] at childFound
  have sameParent := Option.some.inj parentFound
  have sameChild := Option.some.inj childFound
  subst parent
  subst child
  have atParent : key.parent = subjectDuty.parent := by rw [← parentKey, parentAddress]; rfl
  have atChild : key.child = subjectDuty.child := by rw [← childKey, childAddress]; rfl
  have failure : key.cause = .childArchitectFailed := by
    cases found : key.cause
    · have held : key.child.issue ∈ (world (atClock (readersDeparted merge bad) time)).daemon.slots := by
        rw [childAddress]
        cases bad <;> exact List.mem_cons_self ..
      exact (childNotAdmitted found held).elim
    · rfl
  have firstEpisode : key.episode = 0 := by
    rcases episode with zero | ⟨_, _, _, recorded, _⟩
    · exact zero
    · cases bad <;> cases recorded
  have firstGeneration : key.linkGeneration = 0 := by
    rw [generation, childAddress]
    cases bad <;> rfl
  obtain ⟨p, c, reason, ep, gen⟩ := key
  change p = subjectDuty.parent at atParent
  change c = subjectDuty.child at atChild
  change reason = .childArchitectFailed at failure
  change ep = 0 at firstEpisode
  change gen = 0 at firstGeneration
  subst p
  subst c
  subst reason
  subst ep
  subst gen
  rfl

private theorem enqueueWritesRaw {s t : TimedFleet.State} {key : ParentDutyKey}
    (raw : TimedFleet.Step s .daemon (enqueue key) t) :
    s.fleet.engine.pending key = none ∧ ∃ owed, t.fleet.engine.pending key = some owed := by
  cases raw
  cases ‹Fleet.Step _ _ (.engine (.enqueue _)) _›
  cases ‹V7.Step _ _ (.enqueue _) _›
  all_goals
    refine ⟨by assumption, ?_⟩
    simp [TimedFleet.State.afterBase, put]

private theorem enqueueAccepted {rules : Rules} {s : RuleRunner.State} {after : TimedFleet.State} {key : ParentDutyKey}
    (cfg : s.native.limits = some {}) (raw : TimedFleet.Step s.fleet .daemon (enqueue key) after)
    (allowed : rules.permitsNativeFleet s (enqueue key) after) :
    NativeTiming.parentDue {} s.fleet key ∧ s.fleet.fleet.engine.pending key = none := by
  obtain ⟨fresh, owed, written⟩ := enqueueWritesRaw raw
  have envelope : rules.allowsNormal s.native ∧ NativeTiming.parentEnvelope s.fleet after key {} := by
    simp only [Rules.permitsNativeFleet, cfg, ParentCapacityControls.enqueueEvent] at allowed
    refine ⟨allowed.1, ?_⟩
    have guard := allowed.2
    split at guard
    · exact guard.1
    · exact guard
  exact ⟨(envelope.2 owed fresh written).1, fresh⟩

private theorem enqueueEnabledOnlyByCurrentFailure {rules : Rules} {s t : RuleRunner.State}
    {key : ParentDutyKey} {e : RuleRunner.Event} (fleetRule : rules.fleet = .original)
    (keepsOverdue : rules.parent ≠ .dropsOverdueChildDuty)
    (cfg : s.native.limits = some {}) (ungapped : s.gap = none)
    (seen : timedEvent e = some (enqueue key)) (move : RuleRunner.Step rules s .daemon e t) :
    NativeTiming.parentDue {} s.fleet key ∧ s.fleet.fleet.engine.pending key = none := by
  rcases enqueueRouting seen with rfl | rfl
  · cases move with
    | fleet raw _ _ _ _ allowed _ => exact enqueueAccepted cfg (Audit.originalStep (fleetRule ▸ raw)) allowed
    | admission actual _ _ _ _ allowed _ =>
      cases actual with
      | native raw => exact enqueueAccepted cfg raw allowed
      | _ => contradiction
    | parent actual _ _ _ allowed _ =>
      cases actual with
      | native raw _ => exact enqueueAccepted cfg raw allowed
      | dropsOverdueChildDuty => exact (keepsOverdue (by assumption)).elim
    | dropChildFailureDuty _ _ raw lawful => exact enqueueAccepted cfg raw lawful.native
  · cases move <;> expose_names <;> rw [ungapped] at tracked <;> cases tracked

private theorem departedOnlyEnqueue (merge : OpaqueMerge.State) (bad : Bool) (time : Nat)
    (key : ParentDutyKey) (event : RuleRunner.Event) (t : RuleRunner.State)
    (seen : timedEvent event = some (enqueue key))
    (move : RuleRunner.Step (ChildFailureBoot.bootPolicy bad) (atClock (readersDeparted merge bad) time)
      .daemon event t) : bad = true ∧ key = subjectDuty := by
  have fleetMode : (ChildFailureBoot.bootPolicy bad).fleet = .original := by cases bad <;> rfl
  have cfg : (atClock (readersDeparted merge bad) time).native.limits = some {} := by cases bad <;> rfl
  have detached : (atClock (readersDeparted merge bad) time).gap = none := by cases bad <;> rfl
  have keepsOverdue : (ChildFailureBoot.bootPolicy bad).parent ≠ .dropsOverdueChildDuty := by
    cases bad <;> decide
  have ⟨due, fresh⟩ := enqueueEnabledOnlyByCurrentFailure fleetMode keepsOverdue cfg detached seen move
  have same := departedOnlyFailureDue merge bad time key due
  subst key
  cases bad
  · have wrote : (fleet (readersDeparted merge false)).engine.pending subjectDuty = some (waitingNotice merge) := rfl
    change (fleet (readersDeparted merge false)).engine.pending subjectDuty = none at fresh
    rw [wrote] at fresh
    cases fresh
  · exact ⟨rfl, rfl⟩

private abbrev parentReservation : Admission.Reservation := ⟨8, subjectDuty.parent, ⟨1, 0⟩, .needsGrant⟩
private abbrev childReservation : Admission.Reservation := ⟨9, subjectDuty.child, ⟨1, 0⟩, .needsGrant⟩
private abbrev waitedIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

private theorem departedRow (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (row : Issue)
    (known : (world (readersDeparted merge bad)).dispatch.issues i = some row) :
    (i = 0 ∨ i = 1) ∧ row = waitedIssue := by
  by_cases child : i = 0
  · subst i
    have fixed : (world (readersDeparted merge bad)).dispatch.issues 0 = some waitedIssue := by cases bad <;> rfl
    exact ⟨.inl rfl, Option.some.inj (known.symm.trans fixed)⟩
  · by_cases parent : i = 1
    · subst i
      have fixed : (world (readersDeparted merge bad)).dispatch.issues 1 = some waitedIssue := by cases bad <;> rfl
      exact ⟨.inr rfl, Option.some.inj (known.symm.trans fixed)⟩
    · cases bad <;>
        change put (put (put (put (fun _ : IssueId => none) 1 (some _)) 0 (some _)) 1 (some waitedIssue))
          0 (some waitedIssue) i = some row at known <;>
        simp [put, parent, child] at known

private theorem departedAttempt (merge : OpaqueMerge.State) (bad : Bool) (id : SessionId) (a : Attempt)
    (found : (world (readersDeparted merge bad)).daemon.attempts id = some a) : a.phase = .ended := by
  by_cases child : id = 6
  · subst id
    cases bad <;> exact (congrArg Attempt.phase (Option.some.inj found)).symm
  · by_cases parent : id = 5
    · subst id
      cases bad <;> exact (congrArg Attempt.phase (Option.some.inj found)).symm
    · by_cases second : id = 4
      · subst id
        cases bad <;> exact (congrArg Attempt.phase (Option.some.inj found)).symm
      · by_cases first : id = 3
        · subst id
          cases bad <;> exact (congrArg Attempt.phase (Option.some.inj found)).symm
        · cases bad <;>
            change put (put (put (put (put (put (put (put (put (put (fun _ : SessionId => none)
              3 (some _)) 3 (some _)) 4 (some _)) 4 (some _)) 5 (some _)) 5 (some _))
              6 (some _)) 6 (some _)) 5 (some _)) 6 (some _) id = some a at found <;>
            simp [put, first, second, parent, child] at found

private theorem departedNoCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (row : Issue)
    (route : Admission.Route) : ¬ (fleet (readersDeparted merge bad)).admission.candidate i row route := by
  rintro ⟨⟨known, _⟩, _, fresh⟩
  change (world (readersDeparted merge bad)).dispatch.issues i = some row at known
  rcases (departedRow merge bad i row known).1 with rfl | rfl
  · exact fresh childReservation (by cases bad <;> exact List.mem_cons_self ..) rfl
  · exact fresh parentReservation (by cases bad <;> exact List.mem_cons_of_mem _ (List.mem_cons_self ..)) rfl

private theorem departedSlots (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.SlotGuards (readersDeparted merge bad) := by
  refine ⟨?_, ?_, fun n key since candidate => departedCannotOpenChoice merge bad n key⟩
  · intro reservation present reason
    have members : reservation ∈ [childReservation, parentReservation] := by cases bad <;> exact present
    simp only [List.mem_cons, List.not_mem_nil, or_false] at members
    rcases members with rfl | rfl
    all_goals
      rcases reason with ⟨why, refused⟩ | ⟨x, found, stale | done | backlog | icebox | triage⟩
      · cases bad <;> cases refused
      all_goals
        have fixed := (departedRow merge bad _ x found).2
        subst x
        first | exact stale rfl | contradiction
  · intro key id next move
    cases move
    cases ‹V7.Step _ _ (.workerIntent _ _) _›
    have work : ∃ req payload, (world (readersDeparted merge bad)).dispatch.work key.issue req = some payload :=
      ⟨_, _, by assumption⟩
    obtain ⟨_, _, existsWork⟩ := work
    cases bad <;> cases existsWork

private theorem departedDutyGuards (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.DutyGuards (readersDeparted merge bad) := by
  refine ⟨departedCannotWake merge bad 0, ?_, ?_, ?_⟩
  · intro id ask authored
    by_cases first : id = 40
    · subst id; cases bad <;> intro impossible <;> cases impossible
    · by_cases second : id = 41
      · subst id; cases bad <;> intro impossible <;> cases impossible
      · cases bad <;>
          change put (put (fun _ : Nat => none) 40 (some _)) 41 (some _) id = some ask at authored <;>
          simp [put, first, second] at authored
  · intro key record pending
    cases bad
    · by_cases same : key = subjectDuty
      · subst key; intro impossible; cases impossible
      · change put (fun _ : ParentDutyKey => none) subjectDuty (some (waitingNotice merge)) key = some record at pending
        simp [put, same] at pending
    · cases pending
  · intro key owed
    cases bad
    · by_cases same : key = subjectDuty
      · subst key; exact (waitReadersEndOnBothArms merge false).2.2.2.2
      · change put (fun _ : ParentDutyKey => none) subjectDuty (some (waitingNotice merge)) key ≠ none at owed
        exact (owed (by simp [put, same])).elim
    · exact (owed rfl).elim

private theorem departedCalmFrame (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.CalmFrame (readersDeparted merge bad) (childEndMail merge bad) := by
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_,
    noReleaseActor := ?_, noSavedReady := (by intro; cases bad <;> rfl), ready := ⟨0, ?_⟩,
    attemptsEnded := departedAttempt merge bad,
    noCandidates := departedNoCandidate merge bad, noEligibleAge := ?_,
    noReport := ?_, noWorkChoice := ?_, noWorkRequests := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_,
    drainControlEmpty := ?_, grantAnswered := ?_, terminalAnswered := ?_, mailReceived := ?_,
    mailNotOffered := ?_, mailNotExpired := ?_,
    noWorkerCancellation := (by intro; cases bad <;> rfl) }
  all_goals try (cases bad <;> rfl)
  all_goals try (intro k; cases bad <;> rfl)
  all_goals try (intro k since; cases bad <;> rfl)
  · intro _ _ found; cases bad <;> cases found
  · intro _ _ found; cases bad <;> cases found
  · intro id reservation recorded _ unanswered
    by_cases first : id = 8
    · subst id; cases bad <;> cases unanswered
    · by_cases second : id = 9
      · subst id; cases bad <;> cases unanswered
      · cases bad <;>
          change put (put (fun _ : Nat => none) 8 (some parentReservation))
            9 (some childReservation) id = some reservation at recorded <;>
          simp [put, first, second] at recorded
  · intro _ _ found; cases bad <;> cases found
  · intro request durable
    cases request with
    | work | terminal => exact (durable (by cases bad <;> rfl)).elim
    | grant id =>
      by_cases first : id = 8
      · subst id; cases bad <;> intro impossible <;> cases impossible
      · by_cases second : id = 9
        · subst id; cases bad <;> intro impossible <;> cases impossible
        · cases bad <;>
            change (put (put (fun _ : Nat => none) 8 (some (.committed ⟨0, 2⟩ : Admission.Reply)))
              9 (some (.committed ⟨0, 2⟩)) id).map _ ≠ none at durable <;>
            exact (durable (by simp [put, first, second])).elim
    | parent key =>
      cases bad
      · by_cases same : key = subjectDuty
        · subst key; intro impossible; cases impossible
        · change (put (fun _ : ParentDutyKey => none) subjectDuty (some (waitingNotice merge)) key).map _ ≠ none at durable
          exact (durable (by simp [put, same])).elim
      · exact (durable rfl).elim
  · cases bad
    · exact CloseMail.receivedClearsOffers
        (CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)))
    · exact CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl))
  · cases bad
    · exact CloseMail.receivedClearsExpirations
        (CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)))
    · exact CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl))

private def departureProfile (bad : Bool) : SettledTail.Profile :=
  if bad then .childFailure else .original

private def departureTail (merge : OpaqueMerge.State) (bad : Bool) :
    Runner (departureProfile bad).rules := by
  cases bad
  · exact readTail merge
  · exact missedTail merge

private theorem departureTailStates (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    ∃ time, (departureTail merge bad).state n = atClock (readersDeparted merge bad) time := by
  cases bad
  · exact ⟨(readersDeparted merge false).fleet.now + n, rfl⟩
  · exact ⟨(readersDeparted merge true).fleet.now + n / 2, rfl⟩

private theorem departedNoAllocation (merge : OpaqueMerge.State) (bad : Bool) (time : Nat)
    (key : EscalationKey) (id : SessionId) (next : Fleet.State) :
    ¬ Fleet.Step (fleet (atClock (readersDeparted merge bad) time)) .daemon (.engine (.retryArchitect key id)) next := by
  intro move
  cases move
  have eligible : (fleet (readersDeparted merge bad)).startsOpen ∧
      (fleet (readersDeparted merge bad)).hasAdmittedSlot key := by assumption
  have waiting := departedWaits merge bad key eligible.2
  cases ‹V7.Step _ _ (.retryArchitect _ _) _›
  exact (by assumption : ¬ (world (readersDeparted merge bad)).openPersonWait key) waiting

private theorem departureDaemons (merge : OpaqueMerge.State) (bad : Bool) {selects : RuleRunner.Event → Prop}
    (need : FairContinuation.NativeNeed .daemon selects) : Services (departureTail merge bad) .daemon selects := by
  have quiet {select : RuleRunner.Event → Prop}
      (handler : ∀ event, select event → daemonSelected event)
      (other : ∀ event, select event → ¬ (bad = true ∧ timedEvent event = some (enqueue subjectDuty))) :
      Services (departureTail merge bad) .daemon select := by
    intro n recurs
    obtain ⟨m, _, e, t, selected, offered, _⟩ := recurs n (Nat.le_refl _)
    obtain ⟨time, state⟩ := departureTailStates merge bad m
    have policy : (departureTail merge bad).policy m = (departureProfile bad).rules := by
      have uniform : (departureTail merge bad).originalUntil = 0 := by cases bad <;> rfl
      simp [Runner.policy, uniform]
    rw [state, policy] at offered
    have variant : (departureProfile bad).rules = ChildFailureBoot.bootPolicy bad := by cases bad <;> rfl
    have frame := departedCalmFrame merge bad
    refine (SettledTail.daemonQuiet frame.toServiceFrame (departedDutyGuards merge bad)
      (departedSlots merge bad) (by cases bad <;> intro impossible <;> cases impossible)
      (SettledTail.calmAttempts frame time e)
      (fun key id next _ => departedNoAllocation merge bad time key id next) ?_ offered
      (handler e selected)).elim
    intro key seen retry present current
    rw [variant] at offered
    obtain ⟨changed, rfl⟩ := departedOnlyEnqueue merge bad time key e t seen offered
    exact other e selected ⟨changed, seen⟩
  cases need with
  | daemonTimed event handler =>
    by_cases taken : bad = true ∧ event = enqueue subjectDuty
    · obtain ⟨rfl, rfl⟩ := taken
      exact failureTailServesEnqueue (failureAfterDepartures merge) (childEndMail merge true)
    · apply quiet (fun _ hit => Or.inl ⟨event, hit, handler⟩)
      intro e hit ⟨changed, notice⟩
      exact taken ⟨changed, Option.some.inj (hit.symm.trans notice)⟩
  | start key =>
    apply quiet (fun _ ⟨id, hit⟩ => Or.inr (Or.inl ⟨key, id, hit⟩))
    intro e ⟨id, hit⟩ ⟨_, notice⟩
    cases Option.some.inj (hit.symm.trans notice)
  | enqueue work =>
    apply quiet (fun _ ⟨id, hit⟩ => Or.inr (Or.inr (Or.inl ⟨id, work, hit⟩)))
    intro e ⟨id, hit⟩ ⟨_, notice⟩
    cases Option.some.inj (hit.symm.trans notice)
  | reconnect =>
    exact quiet (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
      (by rintro _ ⟨_, rfl⟩ ⟨_, notice⟩; cases notice)
  | _ =>
    exact quiet (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
      (by rintro _ rfl ⟨_, notice⟩; cases notice)

private theorem departureTailTemporal (merge : OpaqueMerge.State) (bad : Bool) :
    Temporal (departureTail merge bad) := by
  apply SettledTail.temporalAtClocks (departedCalmFrame merge bad) (departedDutyGuards merge bad)
    (departedSlots merge bad) (departureProfile bad) (by cases bad <;> intro impossible <;> cases impossible)
    (departureTail merge bad) (by cases bad <;> rfl) (departureTailStates merge bad)
    (fun _ => by cases bad <;> rfl) (departureDaemons merge bad)
  cases bad
  · intro n deadline
    exact ⟨max n deadline, Nat.le_max_left .., by
      change deadline ≤ (readersDeparted merge false).fleet.now + max n deadline
      omega⟩
  · exact missedTailClock merge

private theorem childReleaseCarry (merge : OpaqueMerge.State) (bad : Bool) :
    (failurePrefix merge bad).ReleaseCarry := by
  intro n before episode active _
  failure_indices n <;> first | omega | (cases bad <;> cases active)

private theorem childFailureArmsTemporal (merge : OpaqueMerge.State) (bad : Bool) :
    Temporal (failureArm merge bad) := by
  cases bad
  · exact (failurePrefix merge false).temporalJoin (readTail merge) rfl rfl rfl
      (childReleaseCarry merge false) (departureTailTemporal merge false)
  · exact (failurePrefix merge true).temporalJoin (missedTail merge) rfl rfl rfl
      (childReleaseCarry merge true) (departureTailTemporal merge true)

private theorem childOnlyFault : SingleFault fault := by
  unfold SingleFault
  iterate 7 (right; refine ⟨fun impossible => impossible rfl, ?_⟩)
  left
  refine ⟨by decide, ?_⟩
  intro p member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h <;> subst p <;> exact fun impossible => impossible rfl

theorem childFailureOfOriginal (original : CertifiedOriginal Temporal SessionRecovery) : r12_11_childFailure fault := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := readRun merge
  let bad := missedRun merge
  let i := failureInputs false
  let j := failureInputs true
  have bootGood := failureArmsBoot merge false
  have bootBad := failureArmsBoot merge true
  have causalGood := failureArmsCausal merge false
  have causalBad := failureArmsCausal merge true
  have fairGood := childFailureArmsTemporal merge false
  have fairBad := childFailureArmsTemporal merge true
  have goodDue := (failureAtFork merge (project good i) (fun _ => rfl)).1
  have badDue := (failureAtFork merge (project bad j) (fun _ => rfl)).2
  have badMisses := missedOutcome merge
  obtain ⟨states, events⟩ := failureSharedHistory merge
  refine ⟨childOnlyFault, original, good, bad, i, j, 40, subjectDuty, bootGood, bootBad, causalGood, causalBad,
    rfl, matchedFailureScript, matchFailureResponses merge, states, events, fairGood, fairBad, ?_, ?_,
    readOutcome merge (project good i), badMisses, original good i bootGood causalGood fairGood,
    missedChildDebtRefutesRecovery badDue badMisses⟩
  · have first := ((failureBefore merge false).1 40 (by decide)).1
    refine ⟨rfl, goodDue, ?_⟩
    change (fleet ((failureArm merge false).state 40)).engine.owed subjectDuty = none
    rw [first]
    rfl
  · exact ⟨rfl, badDue, (badMisses 40 (Nat.le_refl _)).2⟩

#print axioms childFailureOfOriginal

#print axioms departureTailTemporal

#print axioms departedCalmFrame
#print axioms departedDutyGuards
#print axioms departedSlots

#print axioms departedOnlyEnqueue

#print axioms departedOnlyFailureDue

#print axioms departedCannotRetry
#print axioms departedCannotOpenChoice
#print axioms departedCannotWake

#print axioms failureArmsCausal
#print axioms failureArmsBoot
#print axioms failureSharedHistory

#print axioms failureFits

#print axioms matchFailureResponses

#print axioms failureBefore
#print axioms failureAfter
#print axioms failureInputPast

#print axioms matchedFailureScript

#print axioms missedRun

#print axioms noticePrefix

#print axioms waitReadersEndOnBothArms

#print axioms failureWaitArms

#print axioms readCommittedChildFailure

#print axioms bootFailureCut

#print axioms failureTail
#print axioms failureTailServesEnqueue
#print axioms failureTailNeverOwes

#print axioms configuredChildFailureFork
#print axioms missedChildDebtRefutesRecovery

end Engine.V7.Contracts.Proofs.R12a2.ChildFailure
