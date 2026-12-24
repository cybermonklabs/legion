import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Proofs.R12b.Settled

open Engine.V6 Contracts TimedFleet

/-- A settled policy retains the complete cut and advances only its clock. -/
def atClock (s : RuleRunner.State) (now : Nat) : RuleRunner.State :=
  { s with fleet := { s.fleet with now } }

private theorem tickDoesNotQueue (s : NativeDrain.State) (f t : TimedFleet.State)
    (i : IssueId) (address : NativeDrain.Addr) : NativeDrain.captureQueue s f t .tick i address = none := by
  rcases address with ⟨kind, id⟩
  cases kind <;> rfl

private theorem tickDoesNotCommit (f t : TimedFleet.State) (i : IssueId) (address : NativeDrain.Addr) :
    NativeDrain.captureCommit f t .tick i address = false := by
  rcases address with ⟨kind, id⟩
  cases kind <;> rfl

private theorem quietWorkerSpend (s : RuleRunner.State) (n : Nat)
    (ended : ∀ id a, (world s).daemon.attempts id = some a → a.phase = .ended) :
    NativeTiming.meters (atClock s n).fleet s.native.spent (n + 1) = s.native.spent := by
  funext id
  unfold NativeTiming.meters
  change s.native.spent id + (match (world s).daemon.attempts id with
    | some ⟨_, .worker, .running⟩ => (n + 1) - n
    | _ => 0) = s.native.spent id
  cases present : (world s).daemon.attempts id with
  | none => rfl
  | some a =>
    obtain ⟨key, role, phase⟩ := a
    have finished := ended id _ present
    change phase = .ended at finished
    subst phase
    cases role <;> rfl

private theorem capturedClock (s : RuleRunner.State) (n : Nat)
    (noQueuedRelease : s.native.pendingRelease = none)
    (ended : ∀ id a, (world s).daemon.attempts id = some a → a.phase = .ended) :
    s.native.captureFleet (atClock s n).fleet .tick (atClock s (n + 1)).fleet = s.native := by
  have metering : NativeTiming.meters (atClock s n).fleet s.native.spent (atClock s (n + 1)).fleet.now =
      s.native.spent := quietWorkerSpend s n ended
  have drainFrame : s.native.drain.afterFleet (atClock s n).fleet .tick (atClock s (n + 1)).fleet = s.native.drain :=
    NativeDrain.afterFleetUnchanged (fun i a => ⟨tickDoesNotQueue _ _ _ i a, tickDoesNotCommit _ _ i a⟩)
  cases configured : s.native.limits.isSome <;>
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, configured,
      Bool.false_eq_true, ite_false, ite_true, NativeDuties.State.captureFleet,
      RuleRunner.NativeState.captureReleasePendingTick, RuleRunner.NativeState.captureReleaseDebtTick,
      RuleRunner.NativeState.captureWorkerEndTick, NativeChoice.observesFleet, Bool.and_false,
      metering, drainFrame, noQueuedRelease]
  all_goals
    change { s.native with pendingRelease := none } = s.native
    generalize s.native = previous at noQueuedRelease ⊢
    cases previous
    cases noQueuedRelease
    rfl

/-- A clock edge at a settled cut leaves the durable runtime state intact. -/
theorem nextClock (s : RuleRunner.State) (rules : Rules) (n : Nat)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (noQueuedRelease : s.native.pendingRelease = none)
    (ended : ∀ id a, (world s).daemon.attempts id = some a → a.phase = .ended) :
    RuleRunner.Step rules (atClock s n) .daemon (.fleet .tick) (atClock s (n + 1)) := by
  let before := atClock s n
  let after := atClock s (n + 1)
  have drain : rules.permitsDrainFleet before .tick after.fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · intro i address _ queued
        rw [tickDoesNotQueue] at queued
        cases queued
      · intro i address committed
        rw [tickDoesNotCommit] at committed
        cases committed
  have timing : rules.permitsNativeFleet before .tick after.fleet := by
    cases configured : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, before, atClock, configured, RuleRunner.Rules.allowsNormal, unbuffered]
  let next : RuleRunner.State := {
    before with fleet := after.fleet, native := s.native.captureFleet before.fleet .tick after.fleet }
  have actual : RuleRunner.Step rules before .daemon (.fleet .tick) next :=
    .fleet _ (.native (.tick _))
      (by intro _ attached; change s.modeIssue = _ at attached; rw [unattached] at attached; cases attached)
      ungapped trivial (Or.inr (by cases rules.parent <;> simp [ParentCapacityControls.removedRule])) timing drain
  have frame : s.native.captureFleet before.fleet .tick after.fleet = s.native :=
    capturedClock s n noQueuedRelease ended
  have equal : next = atClock s (n + 1) := by unfold next; rw [frame] <;> rfl
  exact equal ▸ actual

/-- The only state written by a settled reboot is the common snapshot. -/
def afterSettledReboot (s : RuleRunner.State) : RuleRunner.State :=
  { s with fleet := { s.fleet with recoverySnapshot := some s.fleet.fleet } }

theorem settledRebootUpdatesSnapshot (s : RuleRunner.State)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (noQueuedRelease : s.native.pendingRelease = none)
    (configured : s.native.limits.isSome = true) :
    RuleRunner.Step Original s .daemon (.fleet (.base (.engine (.engine .reboot)))) (afterSettledReboot s) := by
  let e : TimedFleet.Event := .base (.engine (.engine .reboot))
  let f := (afterSettledReboot s).fleet
  have queues (i) (addr : NativeDrain.Addr) : NativeDrain.captureQueue s.native.drain s.fleet f e i addr = none := by
    obtain ⟨kind, id⟩ := addr
    cases kind <;> rfl
  have commits (i) (addr : NativeDrain.Addr) : NativeDrain.captureCommit s.fleet f e i addr = false := by
    obtain ⟨kind, id⟩ := addr
    cases kind <;> rfl
  have meter : NativeTiming.meters s.fleet s.native.spent f.now = s.native.spent := by
    change NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have drainFrame : s.native.drain.afterFleet s.fleet e f = s.native.drain :=
    NativeDrain.afterFleetUnchanged (fun i addr => ⟨queues i addr, commits i addr⟩)
  generalize cfg : s.native.limits = limits at configured
  cases limits with
  | none => cases configured
  | some limits =>
    have frame : s.native.captureFleet s.fleet e f = s.native := by
      simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, cfg, Option.isSome,
        ite_true, meter, drainFrame, noQueuedRelease, e, NativeChoice.observesFleet, Bool.and_false,
        Bool.false_eq_true, ite_false, NativeDuties.State.captureFleet]
      generalize s.native = previous at cfg noQueuedRelease ⊢
      cases previous
      cases cfg
      cases noQueuedRelease
      rfl
    have fleetStep : TimedFleet.Step s.fleet .daemon e f :=
      .base s.fleet .daemon (.engine (.engine .reboot)) s.fleet.fleet
        (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial) trivial trivial
    have native : Original.permitsNativeFleet s e f := by
      simp only [RuleRunner.Rules.permitsNativeFleet, cfg, e, RuleRunner.Rules.allowsNormal, unbuffered]
      exact ⟨trivial, trivial⟩
    have drain : Original.permitsDrainFleet s e f := by
      simp only [RuleRunner.Rules.permitsDrainFleet, cfg]
      refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
      · intro i addr _ seen; rw [queues] at seen; cases seen
      · intro i addr seen; rw [commits] at seen; cases seen
    have step := RuleRunner.Step.fleet (rules := Original) s (.native fleetStep)
      (by intro _ attached; rw [unattached] at attached; cases attached) ungapped
      trivial (Or.inl rfl) native drain
    rw [frame] at step
    exact step

theorem settledReboot (s : RuleRunner.State)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (noQueuedRelease : s.native.pendingRelease = none)
    (configured : s.native.limits.isSome = true) (recorded : s.fleet.recoverySnapshot = some s.fleet.fleet) :
    RuleRunner.Step Original s .daemon (.fleet (.base (.engine (.engine .reboot)))) s := by
  have same : afterSettledReboot s = s := by
    unfold afterSettledReboot
    rw [← recorded]
  have edge := settledRebootUpdatesSnapshot s unattached ungapped unbuffered noQueuedRelease configured
  simpa only [same] using edge

#print axioms afterSettledReboot
#print axioms settledRebootUpdatesSnapshot

#print axioms settledReboot

#print axioms nextClock

end Engine.V7.Proofs.R12b.Settled
