import Engine.Proofs.R9.ParentEnqueue
import Engine.Proofs.R9.ParentOutbox
import Engine.Proofs.R12a2.ChildFailureBoot
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12b.Quiet

namespace Engine.V7.Contracts.Proofs.R12a2.ChildFailure

open Engine.V6 TimedFleet RuleRunner
open Engine.V7.Proofs.R12b (atClock settledClockStep)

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

theorem childOriginalCommits (s : RuleRunner.State) (key : ParentDutyKey) (record : ParentDuty)
    (pending : (fleet s).engine.pending key = some record) (unowed : (fleet s).engine.owed key = none)
    (unrefused : (fleet s).engine.refused key = none) (current : key.current (world s))
    (quiet : s.native.pendingInput = none) (detached : s.modeIssue = none) :
    ∃ e t, timedEvent e = some (.base (.engine (.commit key))) ∧ RuleRunner.Step Original s .dispatch e t ∧
      RuleRunner.NativeUrgency.permits Original s e ∧ (fleet t).engine.owed key = some record := by
  have mode : s.keepsMode s.fleet := by
    intro i attached
    rw [detached] at attached
    cases attached
  obtain ⟨e, t, step, urgency, selected⟩ := R9.exactParentHandlerEnabled s key record pending unowed unrefused quiet mode
  rcases selected with ⟨hit, owed⟩ | ⟨_, _, stale⟩
  · exact ⟨e, t, hit, step, urgency, owed⟩
  · exact (stale current).elim

private def parentRead (s : RuleRunner.State) (key : ParentDutyKey) (id : SessionId) : RuleRunner.State :=
  let kind : NativeDuties.Duty := .parent key
  let next := { s.native.duties with reads := put s.native.duties.reads (kind, id) (some key.parent) }
  { s with fleet := NativeDuties.deliver s.fleet kind id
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
  simp only [Rules.permitsNativeFleet, ParentCapacityControls.enqueueEvent, cut.configured]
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
  rcases (show j = 3 ∨ j = 4 ∨ j = 5 ∨ j = 6 ∨ (j ≠ 3 ∧ j ≠ 4 ∧ j ≠ 5 ∧ j ≠ 6) from by omega)
    with rfl | rfl | rfl | rfl | ⟨notThree, notFour, notFive, notSix⟩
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

#print axioms failureWaitArms

#print axioms childOriginalCommits
#print axioms readCommittedChildFailure

#print axioms bootFailureCut

#print axioms failureTail
#print axioms failureTailServesEnqueue
#print axioms failureTailNeverOwes

#print axioms configuredChildFailureFork
#print axioms missedChildDebtRefutesRecovery

end Engine.V7.Contracts.Proofs.R12a2.ChildFailure
