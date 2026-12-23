import Engine.NativeTimingControls
import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects
import Engine.Proofs.R12a2.StopCleanup
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.GrantMailbox
import Engine.Proofs.R12a2.ReleaseSample
import Engine.Proofs.R12a2.SettledTail
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

private def subject : EscalationKey := ⟨0, 0⟩
private def ticket : StartClock := ⟨subject, .architect, 1⟩
private def pendingAttempt : Attempt := ⟨subject, .architect, .pending⟩
private def active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def earlyTimeout : Rules := { fleet := .ignoresReadyPriority }

private def sent (merge : OpaqueMerge.State) := grantLaunchState merge 6
private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  { s with native := s.native.ingest s.fleet.now (.ready 3) }
private def workingWorld (merge : OpaqueMerge.State) : World :=
  let w := world (buffered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some { pendingAttempt with phase := .running })
    architectAuthority := put w.daemon.architectAuthority subject (some 3) } }
private def acceptedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  NativeTiming.acceptReady (buffered merge).fleet 3 ticket (workingWorld merge)
def accepted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let t := acceptedFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 3) t with pendingInput := none } }

private theorem readyDrain (merge : OpaqueMerge.State) :
    (buffered merge).native.drain.permitsFleet (buffered merge).fleet (.connected 3)
      (acceptedFleet merge) .original := by
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      have result : (acceptedFleet merge).results 3 = some (.running (buffered merge).fleet.now) := rfl
      have pending : (NativeDrain.world (buffered merge).fleet).daemon.attempts 3 = some pendingAttempt := rfl
      have running : (NativeDrain.world (acceptedFleet merge)).daemon.attempts 3 =
          some { pendingAttempt with phase := .running } := rfl
      simpa [NativeDrain.captureCommit, result, pending, running, pendingAttempt, subject, eq_comm] using recorded
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect captured
    have same : (⟨3, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
    subst effect
    exact ⟨active, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

private theorem connected (merge : OpaqueMerge.State) (rules : Rules := Original)
    (mode : rules.mode = .original := by rfl) :
    RuleRunner.Step rules (buffered merge) .daemon (.acceptReady 3) (accepted merge) := by
  let s := buffered merge
  have running : Move (world s) .daemon (.receiveRunning 3) (workingWorld merge) :=
    .receiveRunning _ 3 pendingAttempt active rfl rfl rfl rfl rfl
  have current : s.fleet.current subject := ⟨active, rfl, rfl, .inl rfl⟩
  refine .acceptReady _ _ ticket _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨.inl current, .inr (Rules.permitsEpochZero _ _ _ rfl)⟩ (Nat.zero_lt_succ 0) running
    (by intro _ impossible; cases impossible) ?_
  have cfg : (buffered merge).native.limits = some {} := rfl
  rw [Rules.permitsDrainFleet, cfg, mode]
  exact readyDrain merge

def configuredReadyBuffer (merge : OpaqueMerge.State) : RuleRunner.State := buffered merge

theorem configuredReadyIngress (merge : OpaqueMerge.State) (rules : Rules) :
    RuleRunner.Step rules (grantLaunchState merge 6) .daemon (.ingress (.ready 3)) (configuredReadyBuffer merge) :=
  .ingress _ _

theorem configuredReadyHandler (merge : OpaqueMerge.State) (rules : Rules) (mode : rules.mode = .original) :
    RuleRunner.Step rules (configuredReadyBuffer merge) .daemon (.acceptReady 3) (accepted merge) :=
  connected merge rules mode

#print axioms configuredReadyBuffer
#print axioms configuredReadyIngress
#print axioms configuredReadyHandler

/-- Configured boot to a live architect, with the native execution-grant
receipt consumed by the exact ready frame. -/
theorem configuredReadyPrefix (merge : OpaqueMerge.State) :
    ∃ s r : RuleRunner.State,
      let live := accepted merge
      RuleRunner.Path Original (grantLaunchState merge 0) s ∧
      RuleRunner.Step Original s .daemon (.ingress (.ready 3)) r ∧
      RuleRunner.Step Original r .daemon (.acceptReady 3) live ∧
      (world live).currentArchitect subject 3 ∧
      (timed r).starts 3 = some ticket ∧ (timed r).now + 1 = ticket.dueAt ∧
      (live.native.drain.rows 0).receipts (.executionGrant, 3) = some 0 := by
  refine ⟨sent merge, buffered merge, ?_, .ingress _ _, connected merge,
    ⟨rfl, rfl⟩, rfl, rfl, rfl⟩
  exact .next (.next (.next (.next (.next (.next .initial
    (grantLaunchStep merge 0 (by decide))) (grantLaunchStep merge 1 (by decide)))
    (grantLaunchStep merge 2 (by decide))) (grantLaunchStep merge 3 (by decide)))
    (grantLaunchStep merge 4 (by decide))) (grantLaunchStep merge 5 (by decide))

private theorem noQueueOrReceipt {d : NativeDrain.State} {s t : TimedFleet.State} {e : TimedFleet.Event}
    (quiet : e = .tick ∨ e = .timeout 3)
    (dispatchSame : (NativeDrain.world t).dispatch = (NativeDrain.world s).dispatch) :
    d.permitsFleet s e t .original := by
  refine ⟨fun i x found => ⟨x, (congrArg (fun q : Dispatch => q.issues i) dispatchSame).trans found, rfl, rfl⟩,
    ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    rcases quiet with rfl | rfl <;> cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    rcases quiet with rfl | rfl <;> cases kind <;> cases impossible

private def bumped (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let t := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := t, native := s.native.captureFleet s.fleet .tick t }

private theorem tickEarly (merge : OpaqueMerge.State) :
    RuleRunner.Step earlyTimeout (buffered merge) .daemon (.fleet .tick) (bumped merge) :=
  .fleet _ (.native (.tick _)) (by intro _ impossible; cases impossible) rfl trivial
    (.inl rfl) ⟨rfl, trivial⟩
    (noQueueOrReceipt (.inl rfl) rfl)

private def failedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let f := (bumped merge).fleet
  { f with
    fleet := f.afterFailure 3 ticket .firstTurnTimedOut
    results := put f.results 3 (some (.timedOut f.now)) }

private def failed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := bumped merge
  let f := failedFleet merge
  { s with fleet := f, native := s.native.captureFleet s.fleet (.timeout 3) f }

private theorem expireReadyFirst (merge : OpaqueMerge.State) :
    RuleRunner.Step earlyTimeout (bumped merge) .daemon (.fleet (.timeout 3)) (failed merge) := by
  have move : TimedFleet.Step (bumped merge).fleet .daemon (.timeout 3) (failedFleet merge) :=
    .timeout _ _ ticket ⟨rfl, rfl, rfl⟩ (Nat.le_refl 1)
  exact .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨rfl, rfl, State.noProtectedReady rfl⟩ (noQueueOrReceipt (.inr rfl) rfl)

private def discarded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := failed merge
  { s with native := { s.native with pendingInput := none } }

private theorem discardAfterTimeout (merge : OpaqueMerge.State) :
    RuleRunner.Step earlyTimeout (failed merge) .daemon (.discardReady 3) (discarded merge) := by
  have invalid {clock : StartClock} (pending : (failed merge).fleet.pending 3 clock) : False := by
    have answered := pending.2.1
    change some (StartResult.timedOut 1) = none at answered
    cases answered
  refine .discardReady _ _ rfl ?_ ?_
  · rintro ⟨_, _, pending, _⟩
    exact invalid pending
  · rintro ⟨frame, _, _, _, _, live, _⟩
    exact invalid (clock := frame.ticket) live.1

/-- The mutant clears the same ingress via a real discard, after storing the
timeout. Neither arm starts its continuation with a fabricated empty buffer. -/
theorem configuredTimeoutClearsIngress (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (buffered merge) .daemon (.acceptReady 3) (accepted merge) ∧
    RuleRunner.Step earlyTimeout (buffered merge) .daemon (.fleet .tick) (bumped merge) ∧
    RuleRunner.Step earlyTimeout (bumped merge) .daemon (.fleet (.timeout 3)) (failed merge) ∧
    RuleRunner.Step earlyTimeout (failed merge) .daemon (.discardReady 3) (discarded merge) ∧
    (accepted merge).native.pendingInput = none ∧ (discarded merge).native.pendingInput = none ∧
    (timed (discarded merge)).results 3 = some (.timedOut ticket.dueAt) :=
  ⟨connected merge, tickEarly merge, expireReadyFirst merge, discardAfterTimeout merge, rfl, rfl, rfl⟩

#print axioms configuredTimeoutClearsIngress

/-- With the ready frame at the same sample in both arms, removing the
priority rule permits the exact sent ticket to time out instead of running. -/
theorem configuredReadyThenTimeout (merge : OpaqueMerge.State) :
    ∃ sentState input live later timeout : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) sentState ∧
      RuleRunner.Step Original sentState .daemon (.ingress (.ready 3)) input ∧
      RuleRunner.Step earlyTimeout sentState .daemon (.ingress (.ready 3)) input ∧
      (timed input).now + 1 = ticket.dueAt ∧
      RuleRunner.Step Original input .daemon (.acceptReady 3) live ∧
      RuleRunner.Step earlyTimeout input .daemon (.fleet .tick) later ∧
      RuleRunner.Step earlyTimeout later .daemon (.fleet (.timeout 3)) timeout ∧
      (timed live).results 3 = some (.running (timed input).now) ∧
      (timed timeout).results 3 = some (.timedOut ticket.dueAt) := by
  refine ⟨sent merge, buffered merge, accepted merge, bumped merge, failed merge, ?_, .ingress _ _,
    .ingress _ _, rfl, connected merge, tickEarly merge, expireReadyFirst merge, rfl, rfl⟩
  exact .next (.next (.next (.next (.next (.next .initial
    (grantLaunchStep merge 0 (by decide))) (grantLaunchStep merge 1 (by decide)))
    (grantLaunchStep merge 2 (by decide))) (grantLaunchStep merge 3 (by decide)))
    (grantLaunchStep merge 4 (by decide))) (grantLaunchStep merge 5 (by decide))

#print axioms accepted
#print axioms configuredReadyPrefix
#print axioms configuredReadyThenTimeout

private def readyPolicy (bad : Bool) : Rules := if bad then earlyTimeout else Original
private def afterIngress (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then discarded merge else accepted merge
private def queuedStop (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.submitted (afterIngress merge bad)
private noncomputable def committedStop (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.stopped (queuedStop merge bad) active
private noncomputable def endedAtStop (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then committedStop merge bad else CloseCleanup.retired (committedStop merge bad)
private noncomputable def cleared (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  CloseCleanup.released (endedAtStop merge bad)

private theorem timeoutStopSubmit (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (readyPolicy bad) (afterIngress merge bad) .agent (.fleet StopCleanup.submit)
      (queuedStop merge bad) := by
  apply StopCleanup.submitStop (x := active)
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;> exact ⟨active, rfl, rfl, rfl, rfl, by intro _ impossible; cases impossible⟩
  · cases bad <;> rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl

private theorem timeoutStopCommit (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (readyPolicy bad) (queuedStop merge bad) .dispatch (.fleet StopCleanup.answer)
      (committedStop merge bad) := by
  apply StopCleanup.commitStop
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · rfl
  · exact .inl rfl
  · rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · cases bad <;> rfl

private def reconcileLabel (bad : Bool) : RuleRunner.Event :=
  if bad then .fleet releaseSample else .retireOlder 3

private theorem timeoutReconcile (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (readyPolicy bad) (committedStop merge bad) .daemon (reconcileLabel bad) (endedAtStop merge bad) ∧
    RuleRunner.Step (readyPolicy bad) (endedAtStop merge bad) .daemon (.fleet CloseCleanup.releaseEvent)
      (cleared merge bad) := by
  cases bad
  · exact CloseCleanup.retireAndRelease (row := active.withStop subject (.person 0)) rfl rfl rfl rfl rfl rfl
      (Nat.zero_lt_succ 0) rfl rfl rfl
  · refine ⟨releaseSampleStep rfl rfl rfl rfl, ?_⟩
    exact CloseCleanup.releaseEdge (row := active.withStop subject (.person 0))
      rfl rfl rfl rfl rfl rfl (by decide) rfl rfl

private def readyGrantMail : SenderState := GrantMailbox.received 3 (.committed ⟨0, 2⟩)
private def readyStopMail : SenderState := CloseMail.received readyGrantMail (.terminal 8) (.terminal .committed)
private def readyStopOffer : SenderState := CloseMail.offered readyGrantMail (.terminal 8)
private def readyStopArrival : SenderState := CloseMail.arrived readyGrantMail (.terminal 8)

private theorem timeoutStopExchange (merge : OpaqueMerge.State) (bad : Bool) :
    let s := cleared merge bad
    let r := readyPolicy bad
    ComposedStep r s readyGrantMail .dispatch (.sender (.offer (.terminal 8))) (some (.offer (.terminal 8)))
      s readyStopOffer ∧
    ComposedStep r s readyStopOffer .agent (.sender (.arrive (.terminal 8))) (some (.arrive (.terminal 8)))
      s readyStopArrival ∧
    ComposedStep r s readyStopArrival .agent (.sender (.receive (.terminal 8))) (some (.receive (.terminal 8)))
      s readyStopMail := by
  refine CloseMail.exchange (by intro _ impossible; cases impossible) ?_ ?_ ⟨rfl, rfl, rfl⟩ ?_
  · cases bad <;> intro impossible <;> cases impossible
  · cases bad <;> rfl
  · cases bad <;> rfl

theorem readyTimeoutStopsBothArms (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Path (readyPolicy bad) (afterIngress merge bad) (cleared merge bad) ∧
    (fleet (cleared merge bad)).occupied = [] ∧
    (fleet (cleared merge bad)).finalReplies 8 = some .committed ∧
    readyStopMail.reply (.terminal 8) = some (.terminal .committed) := by
  have reconciles := timeoutReconcile merge bad
  refine ⟨.next (.next (.next (.next .initial (timeoutStopSubmit merge bad))
    (timeoutStopCommit merge bad)) reconciles.1) reconciles.2, ?_, ?_, rfl⟩ <;>
    cases bad <;> rfl

#print axioms readyTimeoutStopsBothArms

private theorem keepReadyOrdinary {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t)
    (allowed : ∀ f, Original.permitsNativeFleet s e f → earlyTimeout.permitsNativeFleet s e f) :
    RuleRunner.Step earlyTimeout s p (.fleet e) t := by
  cases move with
  | fleet actual mode gap permit parent native drain =>
    exact .fleet _ (.native (Audit.originalStep actual)) mode gap permit parent (allowed _ native) drain
  | admission actual mode gap permit parent native drain =>
    exact .admission _ actual mode gap permit parent (allowed _ native) drain
  | parent actual mode gap permit native drain =>
    exact .parent _ actual mode gap permit (allowed _ native) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem timeoutBootGrant (merge : OpaqueMerge.State) (n : Nat) (before : n < 5) :
    RuleRunner.Step earlyTimeout (grantLaunchState merge n) (grantLaunchOwner n) (grantLaunchEvent n)
      (grantLaunchState merge (n + 1)) := by
  have edge := grantLaunchStep merge n (by omega)
  rcases n with _ | _ | _ | _ | _ | n
  · exact keepReadyOrdinary edge (fun _ h => h)
  · cases edge
    exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
      (by assumption) (by assumption) (by assumption) (by assumption)
  · exact keepReadyOrdinary edge (fun _ h => h)
  · exact keepReadyOrdinary edge (fun _ h => h)
  · exact keepReadyOrdinary edge (fun _ h => h)
  · omega

private theorem readyComposed {rules : Rules} {s t : RuleRunner.State} {p e mail}
    (step : RuleRunner.Step rules s p e t)
    (priority : rules.allowsNormal s.native) : ComposedStep rules s mail p e none t mail :=
  CloseMail.normalLocalStep step priority

private noncomputable def readyControlState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 5 then grantLaunchState merge n else
  match n with
  | 6 | 7 | 8 => grantLaunchState merge 5
  | 9 => sent merge
  | 10 => buffered merge
  | 11 => if bad then bumped merge else accepted merge
  | 12 => if bad then failed merge else accepted merge
  | 13 => afterIngress merge bad
  | 14 => queuedStop merge bad
  | 15 => committedStop merge bad
  | 16 => endedAtStop merge bad
  | _ => cleared merge bad

private def readyControlEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 5 then grantLaunchEvent n else
  match n with
  | 5 => .sender (.offer (.grant 3))
  | 6 => .sender (.arrive (.grant 3))
  | 7 => .sender (.receive (.grant 3))
  | 8 => .fleet (.send 3)
  | 9 => .ingress (.ready 3)
  | 10 => if bad then .fleet .tick else .acceptReady 3
  | 11 => if bad then .fleet (.timeout 3) else .fleet releaseSample
  | 12 => if bad then .discardReady 3 else .fleet releaseSample
  | 13 => .fleet StopCleanup.submit
  | 14 => .fleet StopCleanup.answer
  | 15 => reconcileLabel bad
  | 16 => .fleet CloseCleanup.releaseEvent
  | 17 => .sender (.offer (.terminal 8))
  | 18 => .sender (.arrive (.terminal 8))
  | _ => .sender (.receive (.terminal 8))

private def readyControlSender (n : Nat) : SenderState :=
  if n ≤ 5 then {} else
  match n with
  | 6 => GrantMailbox.offered 3
  | 7 => GrantMailbox.arrived 3
  | 18 => readyStopOffer
  | 19 => readyStopArrival
  | n => if n ≥ 20 then readyStopMail else readyGrantMail

private def readyControlSenderEvent : Nat → Option SenderAction
  | 5 => some (.offer (.grant 3))
  | 6 => some (.arrive (.grant 3))
  | 7 => some (.receive (.grant 3))
  | 17 => some (.offer (.terminal 8))
  | 18 => some (.arrive (.terminal 8))
  | 19 => some (.receive (.terminal 8))
  | _ => none

private def readyControlOwner (n : Nat) : Part :=
  if n < 5 then grantLaunchOwner n else
  match n with
  | 5 | 14 | 17 => .dispatch
  | 13 | 18 | 19 => .agent
  | _ => .daemon

private theorem readyControlStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 20) :
    ComposedStep (readyPolicy bad) (readyControlState merge bad n) (readyControlSender n)
      (readyControlOwner n) (readyControlEvent bad n) (readyControlSenderEvent n)
      (readyControlState merge bad (n + 1)) (readyControlSender (n + 1)) := by
  by_cases boot : n < 5
  · have here : n ≤ 5 := by omega
    have next : n + 1 ≤ 5 := by omega
    have noSender : readyControlSenderEvent n = none := by
      rcases n with _ | _ | _ | _ | _ | n <;> first | rfl | omega
    have quiet : (grantLaunchState merge n).native.pendingInput = none := by
      rcases n with _ | _ | _ | _ | _ | n <;> first | rfl | omega
    simp only [readyControlState, here, next, ite_true, readyControlSender, readyControlOwner, readyControlEvent,
      boot, noSender]
    cases bad
    · exact readyComposed (grantLaunchStep merge n (by omega)) (by simp [Rules.allowsNormal, quiet])
    · exact readyComposed (timeoutBootGrant merge n boot) (by simp [Rules.allowsNormal, quiet])
  have later : n = 5 ∨ n = 6 ∨ n = 7 ∨ n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨
      n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 := by omega
  rcases later with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact (GrantMailbox.settleConfiguredGrant merge (readyPolicy bad)).1
  · exact (GrantMailbox.settleConfiguredGrant merge (readyPolicy bad)).2.1
  · exact (GrantMailbox.settleConfiguredGrant merge (readyPolicy bad)).2.2
  · cases bad
    · exact readyComposed (grantLaunchStep merge 5 (by decide)) trivial
    · apply readyComposed (keepReadyOrdinary (grantLaunchStep merge 5 (by decide)) ?_) trivial
      intro f native
      refine ⟨trivial, trivial, ?_⟩
      intro a found
      obtain ⟨authority, epoch⟩ := native.2.2 a found
      rcases authority with current | wrong
      · exact ⟨.inl current, epoch⟩
      · cases wrong.1
  · exact readyComposed (configuredReadyIngress merge (readyPolicy bad)) trivial
  · cases bad
    · exact ⟨connected merge, rfl, .inr (.inr ⟨.ready 3, rfl,
        (show NativeUrgency.handles (.ready 3) (.acceptReady 3) from .inl rfl)⟩)⟩
    · exact readyComposed (tickEarly merge) rfl
  · cases bad
    · exact readyComposed (releaseSampleStep rfl rfl rfl rfl) trivial
    · exact readyComposed (expireReadyFirst merge) rfl
  · cases bad
    · exact readyComposed (releaseSampleStep rfl rfl rfl rfl) trivial
    · exact readyComposed (discardAfterTimeout merge) rfl
  · exact readyComposed (timeoutStopSubmit merge bad) (by cases bad <;> trivial)
  · exact readyComposed (timeoutStopCommit merge bad) (by cases bad <;> trivial)
  · exact readyComposed (timeoutReconcile merge bad).1 (by cases bad <;> trivial)
  · exact readyComposed (timeoutReconcile merge bad).2 (by cases bad <;> trivial)
  · exact (timeoutStopExchange merge bad).1
  · exact (timeoutStopExchange merge bad).2.1
  · exact (timeoutStopExchange merge bad).2.2

private noncomputable def readyControlPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (readyPolicy bad) 20 where
  state := readyControlState merge bad
  sender := readyControlSender
  owner := readyControlOwner
  event := readyControlEvent bad
  senderEvent := readyControlSenderEvent
  valid := readyControlStep merge bad

#print axioms readyControlPrefix

private theorem readyOnlyIssue (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) :
    (world (cleared merge bad)).dispatch.issues i =
      if i = 0 then some (active.withStop subject (.person 0)) else none := by
  by_cases root : i = 0
  · subst i
    cases bad <;> rfl
  · rw [ite_eq_right root]
    have absent : (world (queuedStop merge bad)).dispatch.issues i = none := by
      cases bad <;>
        change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some active) i = none <;>
        simp only [put, ite_eq_right root]
    have frame : (world (cleared merge bad)).dispatch.issues =
        ((world (queuedStop merge bad)).stopFamily subject active (.person 0)).dispatch.issues := by
      cases bad <;> rfl
    rw [frame]
    simp [World.stopFamily, subject, put, root, absent]

private theorem inactiveAfterStop (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId)
    (x : Issue) (route : Admission.Route) :
    ¬ (fleet (cleared merge bad)).admission.candidate i x route := by
  rintro ⟨⟨found, _, _⟩, launch, _⟩
  change (world (cleared merge bad)).dispatch.issues i = some x at found
  rw [readyOnlyIssue] at found
  by_cases root : i = 0
  · subst i
    have only : active.withStop subject (.person 0) = x := Option.some.inj found
    subst x
    cases route with
    | needsGrant => cases launch
    | alreadyWorking => rcases launch with h | h | h | h <;> cases h
  · rw [ite_eq_right root] at found
    cases found

private theorem readyReplyFrame (merge : OpaqueMerge.State) (bad : Bool) (id : Nat) :
    (fleet (cleared merge bad)).grants id = put (fun _ : Nat => none) 3 (some CloseCleanup.reservation) id ∧
    (fleet (cleared merge bad)).grantReplies id = put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩)) id ∧
    (fleet (cleared merge bad)).finalRequests id = put (fun _ : Nat => none) 8 (some StopCleanup.request) id ∧
    (fleet (cleared merge bad)).finalReplies id = put (fun _ : Nat => none) 8 (some .committed) id := by
  cases bad <;> exact ⟨rfl, rfl, rfl, rfl⟩

private theorem readyMailSettled (merge : OpaqueMerge.State) (bad : Bool) (req : RequestRef)
    (durable : DurableReply (cleared merge bad) req ≠ none) : readyStopMail.reply req ≠ none := by
  cases req with
  | work id => cases bad <;> exact (durable rfl).elim
  | parent key => cases bad <;> exact (durable rfl).elim
  | grant id =>
    by_cases root : id = 3
    · subst id; intro impossible; cases impossible
    · change ((fleet (cleared merge bad)).grantReplies id).map ReplyPayload.grant ≠ none at durable
      rw [(readyReplyFrame merge bad id).2.1] at durable
      exact (durable (by simp [put, root])).elim
  | terminal id =>
    by_cases stop : id = 8
    · subst id; intro impossible; cases impossible
    · change ((fleet (cleared merge bad)).finalReplies id).map ReplyPayload.terminal ≠ none at durable
      rw [(readyReplyFrame merge bad id).2.2.2] at durable
      exact (durable (by simp [put, stop])).elim

private theorem readySettled (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.Settled (cleared merge bad) readyStopMail := by
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_
    noReleaseActor := ?_, ready := ⟨0, ?_⟩, attemptsEnded := ?_
    noCandidates := inactiveAfterStop merge bad
    noSlots := ?_, noEligibleAge := ?_, noRetry := ?_, noPersonWait := ?_
    noAskIntent := ?_, noReport := ?_, noWorkChoice := ?_, noWorkRequests := ?_
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_
    noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_
    noSavedReady := (by intro; cases bad <;> rfl)
    drainControlEmpty := (by intro; cases bad <;> rfl)
    noWorkerCancellation := (by intro; cases bad <;> rfl)
    grantAnswered := ?_, terminalAnswered := ?_
    mailReceived := readyMailSettled merge bad, mailNotOffered := ?_, mailNotExpired := ?_ }
  all_goals try (cases bad <;> rfl)
  all_goals try (intro k; cases bad <;> rfl)
  all_goals try (intro k since; cases bad <;> rfl)
  · intro id a found
    by_cases same : id = 3
    · subst id
      cases bad <;>
        exact (congrArg Attempt.phase
          (Option.some.inj (show some ⟨subject, .architect, .ended⟩ = some a from found))).symm
    · cases bad
      · change put (put (put (fun _ : SessionId => none) 3 (some pendingAttempt)) 3 (some CloseCleanup.architect))
          3 (some ⟨subject, .architect, .ended⟩) id = some a at found
        simp [put, same] at found
      · change put (put (fun _ : SessionId => none) 3 (some pendingAttempt))
          3 (some ⟨subject, .architect, .ended⟩) id = some a at found
        simp [put, same] at found
  · intro key
    right
    intro parent
    have found := parent.1
    cases bad <;>
      change put (fun _ : IssueId => none) 0 none key.child.issue = some key.parent.issue at found <;>
      by_cases root : key.child.issue = 0 <;> simp [put, root] at found
  · intro _ _ h; cases bad <;> cases h
  · intro _ _ h; cases bad <;> cases h
  · intro id _ held _ missing
    rw [(readyReplyFrame merge bad id).1] at held
    rw [(readyReplyFrame merge bad id).2.1] at missing
    by_cases same : id = 3
    · subst id; cases missing
    · simp [put, same] at held
  · intro id _ held missing
    rw [(readyReplyFrame merge bad id).2.2.1] at held
    rw [(readyReplyFrame merge bad id).2.2.2] at missing
    by_cases same : id = 8
    · subst id; cases missing
    · simp [put, same] at held
  · apply CloseMail.receivedClearsOffers
    intro req
    change put (put (fun _ : RequestRef => none) (.grant 3) (some ())) (.grant 3) none req = none
    by_cases same : req = .grant 3 <;> simp [put, same]
  · apply CloseMail.receivedClearsExpirations
    intro req
    change put (fun _ : RequestRef => none) (.grant 3) none req = none
    by_cases same : req = .grant 3 <;> simp [put, same]

private noncomputable def readyControlTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (readyPolicy bad) := by
  cases bad
  · exact SettledTail.quietRun (readySettled merge false) .original
  · exact SettledTail.quietRun (readySettled merge true) .readyPriority

private theorem readyControlTailInitial (merge : OpaqueMerge.State) (bad : Bool) :
    (readyControlTail merge bad).originalUntil = 0 ∧
    (readyControlTail merge bad).state 0 = (readyControlPrefix merge bad).state 20 ∧
    (readyControlTail merge bad).sender 0 = (readyControlPrefix merge bad).sender 20 := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

private noncomputable def readyControlRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (readyPolicy bad) :=
  let init := readyControlTailInitial merge bad
  (readyControlPrefix merge bad).join (readyControlTail merge bad) init.1 init.2.1 init.2.2

private theorem readyControlCarry (merge : OpaqueMerge.State) (bad : Bool) :
    (readyControlPrefix merge bad).ReleaseCarry := by
  intro n before ep active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | omega | (cases bad <;> cases active)

theorem readyTimeoutArmsTemporal (merge : OpaqueMerge.State) (bad : Bool) :
    Temporal (readyControlRun merge bad) := by
  let init := readyControlTailInitial merge bad
  have tail : Temporal (readyControlTail merge bad) := by
    cases bad
    · exact SettledTail.quietRunTemporal (readySettled merge false) .original
    · exact SettledTail.quietRunTemporal (readySettled merge true) .readyPriority
  exact (readyControlPrefix merge bad).temporalJoin (readyControlTail merge bad) init.1 init.2.1 init.2.2
    (readyControlCarry merge bad) tail

#print axioms readyTimeoutArmsTemporal

private theorem readyBefore (merge : OpaqueMerge.State) (bad : Bool) :
    (∀ n ≤ 20, (readyControlRun merge bad).state n = readyControlState merge bad n ∧
      (readyControlRun merge bad).sender n = readyControlSender n) ∧
    (∀ n < 20, (readyControlRun merge bad).owner n = readyControlOwner n ∧
      (readyControlRun merge bad).event n = readyControlEvent bad n ∧
      (readyControlRun merge bad).senderEvent n = readyControlSenderEvent n) :=
  let init := readyControlTailInitial merge bad
  (readyControlPrefix merge bad).joinBefore (readyControlTail merge bad) init.1 init.2.1 init.2.2

private theorem readyAfter (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (after : 20 ≤ n) :
    (readyControlRun merge bad).owner n = .daemon ∧ (readyControlRun merge bad).event n = .fleet .tick ∧
    (readyControlRun merge bad).senderEvent n = none := by
  let p := readyControlPrefix merge bad
  let t := readyControlTail merge bad
  let init := readyControlTailInitial merge bad
  let k := n - 20
  have shift : n = 20 + k := by dsimp [k]; omega
  rw [shift]
  exact ⟨(p.joinOwnerAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl),
    (p.joinEventAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl),
    (p.joinSenderEventAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl)⟩

@[local simp] private theorem readyOwner (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (readyControlRun merge bad).owner n = if n < 20 then readyControlOwner n else .daemon := by
  split
  · exact ((readyBefore merge bad).2 n (by assumption)).1
  · exact (readyAfter merge bad n (by omega)).1

@[local simp] private theorem readyEvent (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (readyControlRun merge bad).event n = if n < 20 then readyControlEvent bad n else .fleet .tick := by
  split
  · exact ((readyBefore merge bad).2 n (by assumption)).2.1
  · exact (readyAfter merge bad n (by omega)).2.1

@[local simp] private theorem readyWire (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (readyControlRun merge bad).senderEvent n = if n < 20 then readyControlSenderEvent n else none := by
  split
  · exact ((readyBefore merge bad).2 n (by assumption)).2.2
  · exact (readyAfter merge bad n (by omega)).2.2

private def readyCommands : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 6 => some (.senderAccepted (.grant 3))
  | 9 => some (.ready 3)
  | 13 => some (.agent StopCleanup.submit)
  | 18 => some (.senderAccepted (.terminal 8))
  | _ => none

private def readyInput : InputTrace := FairContinuation.sampleScript readyCommands (fun _ => true) {}

@[local simp] private theorem readyInputAt (n : Nat) : readyInput.at n = readyCommands n := by
  simp [readyInput]

attribute [local simp] readyControlOwner readyControlEvent readyControlSenderEvent readyCommands
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc
attribute [local simp] RuleRunner.EligibilityVerdict.event grantLaunchOwner reconcileLabel
attribute [local simp] releaseSample StopCleanup.submit StopCleanup.answer CloseCleanup.releaseEvent

@[local simp] private theorem readyCreate : grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[local simp] private theorem readyEligibility : grantLaunchEvent 1 = .eligibility grantLaunchVerdict := rfl
@[local simp] private theorem readyReserve : grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[local simp] private theorem readyGrant : grantLaunchEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
@[local simp] private theorem readyIntent : grantLaunchEvent 4 = .fleet (.start subject 3) := rfl
@[local simp] private theorem readyPast (n : Nat) : ¬ n + 20 < 20 := by omega

local macro "ready_index " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | beyond)

local macro "ready_outside " n:Lean.Parser.Tactic.elimTarget "," b:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| ready_index $n <;> cases $b <;> simp (disch := omega))

private theorem readyLimits (merge : OpaqueMerge.State) (bad : Bool) :
    ((readyControlRun merge bad).state 0).native.limits = some readyInput.limits := by
  rw [((readyBefore merge bad).1 0 (by decide)).1]
  rfl

set_option maxHeartbeats 1000000 in
private theorem readyFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (readyControlRun merge bad) readyInput := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, readyLimits merge bad⟩
  · intro n entry; ready_outside n, bad
  · intro n entry; ready_outside n, bad <;> (intro _ h; cases h <;> simp_all)
  · intro n id; ready_outside n, bad
  · intro n stop; ready_outside n, bad
  · intro n id
    ready_outside n, bad
    intro same
    subst id
    exact ⟨9, by decide, rfl⟩
  · intro n ask; ready_outside n, bad
  · intro n ep; ready_outside n, bad
  · intro n ep; ready_outside n, bad
  · intro n id; ready_outside n, bad
  · intro n; ready_outside n, bad
  · intro n e; ready_outside n, bad
  · intro n req; ready_outside n, bad
  · intro n req; ready_outside n, bad
  · intro n req; ready_outside n, bad
  · intro n e; ready_outside n, bad
  · intro n e; ready_outside n, bad <;> (intro same; cases same; trivial)

theorem readyTimeoutArmsCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (readyControlRun merge bad) readyInput := by
  refine ⟨readyFits merge bad, ?_, ?_, ?_⟩
  · intro n id
    ready_outside n, bad
    all_goals
      intro hit
      subst id
      exact ⟨8, by decide, subject, rfl, rfl, rfl⟩
  · intro n stop; ready_outside n, bad
  · intro n req
    ready_outside n, bad
    all_goals
      intro hit
      subst req
      first
      | exact ⟨6, Nat.le_refl _, by intro impossible; cases impossible⟩
      | exact ⟨18, Nat.le_refl _, by intro impossible; cases impossible⟩

private theorem readyBoot (merge : OpaqueMerge.State) (bad : Bool) : Boots (readyControlRun merge bad) := by
  have start := (readyBefore merge bad).1 0 (by decide)
  unfold Boots
  dsimp only
  rw [start.1, start.2]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

#print axioms readyTimeoutArmsCausal

private theorem readyFault : SingleFault earlyTimeout := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst property <;> exact fun mismatch => mismatch rfl

private def readyMerge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private noncomputable def goodReady : Runner Original := readyControlRun readyMerge false
private noncomputable def badReady : Runner earlyTimeout := readyControlRun readyMerge true
private def readyProbe : SessionId × StartClock := (3, ticket)

private theorem readyOrigin (n : Nat) (clock : StartClock) (written : StartWritten badReady n 3 clock) :
    n = 4 := by
  have missing := written.1
  have allocated := written.2.1
  by_cases before : n < 20
  · change (timed ((readyControlRun readyMerge true).state n)).starts 3 = none at missing
    change (timed ((readyControlRun readyMerge true).state (n + 1))).starts 3 = some clock at allocated
    rw [((readyBefore readyMerge true).1 n (by omega)).1] at missing
    rw [((readyBefore readyMerge true).1 (n + 1) (by omega)).1] at allocated
    ready_index n
    all_goals first
      | rfl
      | omega
      | (exfalso; change (none : Option StartClock) = some clock at allocated; cases allocated)
      | (exfalso; change some ticket = none at missing; cases missing)
  · let idx := n - 20
    have shift : n = 20 + idx := by dsimp [idx]; omega
    let init := readyControlTailInitial readyMerge true
    have frame := (readyControlPrefix readyMerge true).joinStateAtTail (readyControlTail readyMerge true)
      init.1 init.2.1 init.2.2 idx
    change (readyControlRun readyMerge true).state (20 + idx) = (readyControlTail readyMerge true).state idx at frame
    change (timed ((readyControlRun readyMerge true).state n)).starts 3 = none at missing
    rw [shift, frame] at missing
    change some ticket = none at missing
    cases missing

private theorem readyMode : (project badReady readyInput).attemptMode 3 = 0 := by
  let observed := fun epoch => ∃ n candidate x, StartWritten badReady n 3 candidate ∧
    (world (badReady.state n)).dispatch.issues candidate.key.issue = some x ∧ x.modeEpoch = epoch
  classical
  change (if h : ∃ epoch, observed epoch then some (Classical.choose h) else none).getD 0 = 0
  split
  · rename_i origins
    obtain ⟨n, candidate, row, written, found, stamp⟩ := Classical.choose_spec origins
    have edge := readyOrigin n candidate written
    subst n
    have stored := written.2.1
    change some ticket = some candidate at stored
    have same := Option.some.inj stored
    subst candidate
    change some active = some row at found
    have fixed := Option.some.inj found
    subst row
    exact stamp.symm
  · rfl

private theorem stillOwedAfterEarlyTimeout (n : Nat) (first : 9 ≤ n) (last : n ≤ 11) :
    ¬ StartNoLongerOwed badReady (project badReady readyInput) n 3 subject := by
  have sample : n = 9 ∨ n = 10 ∨ n = 11 := by omega
  have sameIssue : (world (badReady.state n)).dispatch.issues 0 = some active := by
    rcases sample with rfl | rfl | rfl <;> rfl
  rintro (notCurrent | ⟨row, seen, mismatch⟩ | ⟨i, cancelled⟩)
  · exact notCurrent ⟨active, sameIssue, rfl, .inl rfl⟩
  · have fixed := Option.some.inj (sameIssue.symm.trans seen)
    subst row
    exact mismatch readyMode.symm
  · rcases sample with rfl | rfl | rfl <;> cases cancelled

private theorem badReadyWindow (n : Nat) (first : 9 ≤ n) (last : n ≤ 11) :
    ¬ Seen badReady n (.connected 3) ∧ ¬ StartNoLongerOwed badReady (project badReady readyInput) n 3 subject := by
  refine ⟨?_, stillOwedAfterEarlyTimeout n first last⟩
  intro actual
  have sample : n = 9 ∨ n = 10 ∨ n = 11 := by omega
  rcases sample with rfl | rfl | rfl <;> cases actual

private theorem readyTrigger {bad : Bool} :
    let r := readyControlRun readyMerge bad
    (project r readyInput).runtimeReady 9 3 ∧
      (timed (r.state 9)).now + 1 = ticket.dueAt ∧ (timed (r.state 9)).results 3 = none ∧
      (timed (r.state 9)).current subject ∧ ∃ send < 9,
        (timed (r.state send)).starts 3 = some ticket ∧ StartSent r send 3 subject := by
  cases bad <;>
    exact ⟨rfl, rfl, rfl, ⟨active, rfl, rfl, .inl rfl⟩, 8, by decide, rfl, rfl, rfl, rfl⟩

/-- The original ready-control arm supplies one common witness for all of
the service premises and the actual timely Ready arrival. -/
theorem configuredTimelyReadyWitness :
    ∃ (r : Runner Original) (input : InputTrace) (send id : Nat) (clock : StartClock),
      Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      (timed (r.state send)).starts id = some clock ∧ StartSent r send id clock.key ∧
      ∃ arrival > send, (project r input).runtimeReady arrival id ∧
        (timed (r.state arrival)).now < clock.dueAt ∧ (timed (r.state arrival)).results id = none ∧
        (timed (r.state arrival)).current clock.key := by
  obtain ⟨arrived, deadline, pending, current, send, earlier, written, sent⟩ := readyTrigger (bad := false)
  exact ⟨goodReady, readyInput, send, 3, ticket, readyBoot readyMerge false,
    readyTimeoutArmsCausal readyMerge false, readyTimeoutArmsTemporal readyMerge false, written, sent,
    9, earlier, arrived, Nat.lt_of_succ_le (Nat.le_of_eq deadline), pending, current⟩

#print axioms configuredTimelyReadyWitness

private theorem readyRejectsRecovery : ¬ SessionRecovery badReady (project badReady readyInput) :=
  prematureTimeoutBreaksReadyService (r := badReady) (b := project badReady readyInput)
    (send := 8) (arrival := 9) (timeout := 11) (ticket := ticket) (id := 3)
    rfl ⟨rfl, rfl, rfl⟩ (by decide) rfl (by decide) rfl ⟨active, rfl, rfl, .inl rfl⟩
    (by decide) rfl badReadyWindow

private theorem readySharedStates :
    ∀ n ≤ 9, goodReady.state n = badReady.state n ∧ goodReady.sender n = badReady.sender n := by
  intro n before
  have within : n ≤ 20 := by omega
  obtain ⟨a, c⟩ := (readyBefore readyMerge false).1 n within
  obtain ⟨b, d⟩ := (readyBefore readyMerge true).1 n within
  change (readyControlRun readyMerge false).state n = (readyControlRun readyMerge true).state n ∧
    (readyControlRun readyMerge false).sender n = (readyControlRun readyMerge true).sender n
  rw [a, b, c, d]
  ready_index n <;> first | exact ⟨rfl, rfl⟩ | omega

private theorem readySharedEvents :
    ∀ n < 9, goodReady.owner n = badReady.owner n ∧ goodReady.event n = badReady.event n ∧
      goodReady.senderEvent n = badReady.senderEvent n := by
  intro n before
  have within : n < 20 := by omega
  obtain ⟨o, e, s⟩ := (readyBefore readyMerge false).2 n within
  obtain ⟨o', e', s'⟩ := (readyBefore readyMerge true).2 n within
  have same : readyControlEvent false n = readyControlEvent true n := by
    ready_index n <;> first | rfl | omega
  exact ⟨o.trans o'.symm, e.trans (same.trans e'.symm), s.trans s'.symm⟩

theorem readyThenTimeoutOfSessionRecovery (original : CertifiedOriginal Temporal SessionRecovery) :
    r12_11_readyThenTimeout earlyTimeout := by
  have goodBoot := readyBoot readyMerge false
  have badBoot := readyBoot readyMerge true
  have goodCausal := readyTimeoutArmsCausal readyMerge false
  have badCausal := readyTimeoutArmsCausal readyMerge true
  have goodFair := readyTimeoutArmsTemporal readyMerge false
  have badFair := readyTimeoutArmsTemporal readyMerge true
  have arrive : CausalArrivals goodReady badReady readyInput readyInput :=
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  exact ⟨readyFault, original, goodReady, badReady, readyInput, readyInput, 9, readyProbe,
    goodBoot, badBoot, goodCausal, badCausal, rfl, ⟨rfl, rfl, fun _ _ => rfl, fun _ _ _ _ _ _ => Iff.rfl⟩,
    arrive, readySharedStates, readySharedEvents, goodFair, badFair,
    readyTrigger (bad := false), readyTrigger (bad := true),
    ⟨10, by decide, rfl, by decide⟩, ⟨11, by decide, rfl, badReadyWindow⟩,
    original goodReady readyInput goodBoot goodCausal goodFair, readyRejectsRecovery⟩

#print axioms readyThenTimeoutOfSessionRecovery

end Engine.V7.Contracts.Proofs.R12a2
