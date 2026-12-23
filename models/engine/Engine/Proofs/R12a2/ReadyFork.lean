import Engine.NativeTimingControls
import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects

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
    (.inr (by simp [ParentCapacityControls.removedRule])) ⟨rfl, trivial⟩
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
    ⟨rfl, rfl⟩ (noQueueOrReceipt (.inr rfl) rfl)

private def discarded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := failed merge
  { s with native := { s.native with pendingInput := none } }

private theorem discardAfterTimeout (merge : OpaqueMerge.State) :
    RuleRunner.Step earlyTimeout (failed merge) .daemon (.discardReady 3) (discarded merge) := by
  refine .discardReady _ _ rfl ?_
  rintro ⟨_, _, pending, _⟩
  have answered := pending.2.1
  change some (StartResult.timedOut 1) = none at answered
  cases answered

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

end Engine.V7.Contracts.Proofs.R12a2
