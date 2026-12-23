import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts OpaqueModeDrain

private theorem noEligibleFromNoSource {fleet : TimedFleet.State} {issue : IssueId} {duty : NativeDuties.Duty}
    (absent : NativeDutyDrain.source fleet duty = none) : NativeDutyDrain.eligible fleet issue duty = none := by
  unfold NativeDutyDrain.eligible
  rw [absent]
  rfl

/-- A fixture without any work/refusal/parent source at the fence carries no
new typed debt. This proof concerns every address, not a sampled duty. -/
theorem emptyDutyFence (fleet : TimedFleet.State) (issue epoch : Nat)
    (absent : ∀ duty, NativeDutyDrain.source fleet duty = none) :
    ({} : NativeDutyDrain.State).fence fleet issue .a2 epoch = {} := by
  have candidates : ∀ duty, NativeDutyDrain.eligible fleet issue duty = none := fun duty =>
    noEligibleFromNoSource (absent duty)
  have snapshots : (({} : NativeDutyDrain.State).fence fleet issue .a2 epoch).snapshots = fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.fence, candidates]
  have readers : (({} : NativeDutyDrain.State).fence fleet issue .a2 epoch).readers = fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.fence, candidates]
  let set (a : Table NativeDutyDrain.Address NativeDutyDrain.Debt)
      (b : Table NativeDutyDrain.Address SessionId) : NativeDutyDrain.State :=
    { snapshots := a, readers := b }
  exact (congrArg (fun a => set a _) snapshots).trans (congrArg (set (fun _ => none)) readers)

/-- Both frozen and late typed sources must be absent to use this empty
fixture. The ordinary typed coverage gate remains unchanged. -/
theorem emptyDutyCoverage (fleet : TimedFleet.State) (issue epoch : Nat)
    (_absent : ∀ duty, NativeDutyDrain.source fleet duty = none) :
    ({} : NativeDutyDrain.State).covered fleet issue .a2 epoch := by
  constructor
  · intro duty debt found
    simp [NativeDutyDrain.State.cut] at found
  · intro duty record found
    cases found

/-- Empty carries make a phase conclusion change no typed-duty field. -/
theorem emptyDutyConclusion (fleet : TimedFleet.State) (issue epoch installed : Nat) (target : Mode) :
    ({} : NativeDutyDrain.State).conclude fleet issue .a2 epoch target installed = {} := by
  have resolves (i stamp : Nat) (duty : NativeDuties.Duty) :
      ({} : NativeDutyDrain.State).resolve fleet i stamp duty = none :=
    NativeDutyDrain.State.resolveWithoutProposal rfl rfl
  have dispositions : (({} : NativeDutyDrain.State).conclude fleet issue .a2 epoch target installed).dispositions =
      fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.conclude, resolves]
  have successors : (({} : NativeDutyDrain.State).conclude fleet issue .a2 epoch target installed).successors =
      fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.conclude, resolves]
  let set (a : Table NativeDutyDrain.Address NativeDutyDrain.Disposition)
      (b : Table NativeDutyDrain.Address NativeDutyDrain.Successor) : NativeDutyDrain.State :=
    { dispositions := a, successors := b }
  exact (congrArg (fun a => set a _) dispositions).trans (congrArg (set (fun _ => none)) successors)

theorem emptyWorkerNudgeInstall (fleet : TimedFleet.State) (issue fence epoch : Nat) :
    ({} : NativeDutyDrain.State).installWorkerNudges {} fleet issue fence epoch = {} := by
  have blank : (({} : NativeDutyDrain.State).installWorkerNudges {} fleet issue fence epoch).workerNudges =
      fun _ => none := by
    funext key
    obtain ⟨i, owed⟩ := key
    change (if i ≠ issue then (none : Option NativeDutyDrain.InheritedWorkerNudge) else none) = none
    split <;> rfl
  exact congrArg (fun rows => ({ workerNudges := rows } : NativeDutyDrain.State)) blank

#print axioms emptyWorkerNudgeInstall

theorem clockNativeMeter (s : RuleRunner.State) (n : Nat) {limits : NativeTiming.Limits}
    (configured : s.native.limits = some limits) (pending : s.native.pendingRelease = none) :
    s.native.captureFleet s.fleet .tick { s.fleet with now := n } =
      { s.native with spent := NativeTiming.meters s.fleet s.native.spent n } := by
  let f := { s.fleet with now := n }
  have drain : s.native.drain.afterFleet s.fleet .tick f = s.native.drain := by
    exact NativeDrain.afterFleetUnchanged (fun _ ⟨kind, _⟩ => by cases kind <;> exact ⟨rfl, rfl⟩)
  change s.native.captureFleet s.fleet .tick f = _
  unfold RuleRunner.NativeState.captureFleet RuleRunner.NativeState.afterFleet
  rw [configured, drain, RuleRunner.NativeState.captureReleasePendingTick,
    RuleRunner.NativeState.captureReleaseDebtTick, RuleRunner.NativeState.captureWorkerEndTick]
  simp only [Option.isSome_some, ite_true, NativeDuties.State.captureFleet,
    NativeChoice.observesFleet, Bool.and_false, Bool.false_eq_true, ite_false]
  rw [← configured]
  let setPending (value : Option (Nat × TimedFleet.ReleaseActor)) : RuleRunner.NativeState :=
    { s.native with pendingRelease := value, spent := NativeTiming.meters s.fleet s.native.spent n }
  change setPending _ = setPending s.native.pendingRelease
  apply congrArg setPending
  rw [pending]
  rfl

theorem clockNativeFrame (s : RuleRunner.State) (n : Nat) {limits : NativeTiming.Limits}
    (configured : s.native.limits = some limits) (pending : s.native.pendingRelease = none)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    s.native.captureFleet s.fleet .tick { s.fleet with now := n } = s.native := by
  have meter : NativeTiming.meters s.fleet s.native.spent n = s.native.spent := by
    funext id
    cases h : (world s).daemon.attempts id with
    | none => simp [NativeTiming.meters, show s.fleet.fleet.engine.world.daemon.attempts id = none from h]
    | some a =>
      obtain ⟨key, role, phase⟩ := a
      cases role <;> cases phase <;>
        first | exact (noWorker id key h).elim | simp [NativeTiming.meters,
          show s.fleet.fleet.engine.world.daemon.attempts id = some _ from h]
  rw [clockNativeMeter s n configured pending, meter]

#print axioms clockNativeMeter

#print axioms clockNativeFrame
#print axioms emptyDutyFence
#print axioms emptyDutyCoverage
#print axioms emptyDutyConclusion

end Engine.V7.Proofs.R12b2
