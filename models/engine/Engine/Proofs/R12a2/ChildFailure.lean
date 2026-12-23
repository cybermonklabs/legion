import Engine.Proofs.R9.ParentEnqueue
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

#print axioms bootFailureCut

#print axioms failureTail
#print axioms failureTailServesEnqueue
#print axioms failureTailNeverOwes

#print axioms configuredChildFailureFork
#print axioms missedChildDebtRefutesRecovery

end Engine.V7.Contracts.Proofs.R12a2.ChildFailure
