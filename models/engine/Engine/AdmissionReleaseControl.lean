import Engine.NativeDrainControls

namespace Engine.V7.RuleRunner.AdmissionReleaseControl

open Engine.V6 TimedFleet

private def mutant : Rules := { admission := .dropsStoppedSlotRelease }
private def releaseEvent (id : Nat) : TimedFleet.Event := .base (.admission (.release id))

/-- The selected gate cannot run this ordinary release, even after a later
stale-grant refusal. The dormant original rule still permits it. -/
theorem exactStoppedReservationKeepsOnlyMutantSlot
    (s : State) (next : TimedFleet.State) {limits : NativeTiming.Limits}
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (id : Nat) (res : Admission.Reservation) (row : Issue) (stop : StopReceipt)
    (issued : s.fleet.fleet.grants id = some res) (occupied : res ∈ s.fleet.fleet.occupied)
    (seen : s.fleet.fleet.engine.world.dispatch.issues res.key.issue = some row)
    (marked : row.stopped = some stop) (sameRun : stop.stopped = res.key) :
    ({} : Rules).permitsNativeFleet s (releaseEvent id) next ∧
    ¬ mutant.permitsNativeFleet s (releaseEvent id) next ∧
    ¬ mutant.permitsNativeGap s (.fleet (releaseEvent id)) next := by
  have blocked : ¬ mutant.permitsNativeFleet s (releaseEvent id) next := by
    intro enabled
    simp only [Rules.permitsNativeFleet, releaseEvent, configured] at enabled
    exact enabled.2 ⟨res, row, stop, issued, occupied, seen, marked, sameRun⟩
  exact ⟨by simp [Rules.permitsNativeFleet, releaseEvent, configured, Rules.allowsNormal, quiet], blocked,
    by simpa only [Rules.permitsNativeGap, configured] using blocked⟩

theorem noPlainOrTrackedStoppedRelease
    {s t : State} {limits : NativeTiming.Limits} (configured : s.native.limits = some limits)
    (quiet : s.native.pendingInput = none) {id : Nat} {res : Admission.Reservation} {row : Issue} {stop : StopReceipt}
    (issued : s.fleet.fleet.grants id = some res) (occupied : res ∈ s.fleet.fleet.occupied)
    (seen : s.fleet.fleet.engine.world.dispatch.issues res.key.issue = some row)
    (marked : row.stopped = some stop) (sameRun : stop.stopped = res.key) :
    ¬ Step mutant s .daemon (.fleet (releaseEvent id)) t ∧
    ¬ Step mutant s .daemon (.gap (.fleet (releaseEvent id))) t := by
  constructor
  · intro actual
    cases actual <;>
      exact (exactStoppedReservationKeepsOnlyMutantSlot s _ configured quiet id res row stop issued occupied
        seen marked sameRun).2.1 (by assumption)
  · intro actual
    cases actual
    exact (exactStoppedReservationKeepsOnlyMutantSlot s _ configured quiet id res row stop issued occupied
      seen marked sameRun).2.2 (by assumption)

/-- A stop for another run does not block a release, and neither does a
missing stop marker. This tests that the gate is not a global release mask. -/
theorem onlyMatchingStopBlocksRelease (s : State) (next : TimedFleet.State)
    {limits : NativeTiming.Limits} (configured : s.native.limits = some limits)
    (quiet : s.native.pendingInput = none) (id : Nat)
    (unrelated : ∀ res row stop, s.fleet.fleet.grants id = some res → res ∈ s.fleet.fleet.occupied →
      s.fleet.fleet.engine.world.dispatch.issues res.key.issue = some row → row.stopped = some stop →
      stop.stopped ≠ res.key) :
    mutant.permitsNativeFleet s (releaseEvent id) next := by
  simp only [Rules.permitsNativeFleet, releaseEvent, configured]
  refine ⟨by simp [Rules.allowsNormal, quiet], ?_⟩
  rintro ⟨res, row, stop, issued, occupied, seen, marked, sameRun⟩
  exact unrelated res row stop issued occupied seen marked sameRun

private def key : EscalationKey := ⟨0, 0⟩
private def waiting : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def stopped := waiting.withStop key .controller
private def reservation : Admission.Reservation := ⟨3, key, waiting.row.basis, .needsGrant⟩
private def stop : StopReceipt := ⟨key, .controller, 1⟩
private def stopEvent : TimedFleet.Event := .base (.admission (.stopWaiting 0))

private noncomputable def afterStop (s : State) : State :=
  let world := s.fleet.fleet.engine.world.stopFamily key waiting .controller
  let f := { s.fleet with fleet := { s.fleet.fleet with
    engine := { s.fleet.fleet.engine with world } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet stopEvent f }

private theorem takesStop (merge : OpaqueMerge.State) (rules : Rules)
    (parent : rules.parent.keeps stopEvent) :
    Step rules (grantLaunchState merge 3) .dispatch (.fleet stopEvent) (afterStop (grantLaunchState merge 3)) := by
  let s := grantLaunchState merge 3
  let f := (afterStop s).fleet
  have native : TimedFleet.Step s.fleet .dispatch stopEvent f :=
    .base s.fleet .dispatch (.admission (.stopWaiting 0)) f.fleet
      (.admission s.fleet.fleet .dispatch (.stopWaiting 0) _
        (.stopWaiting _ 0 waiting .controller rfl rfl trivial) trivial trivial) trivial trivial
  have drain : rules.permitsDrainFleet s stopEvent f := by
    refine ⟨?_, ?_, ?_⟩
    · intro i row found
      by_cases root : i = 0
      · subst i
        have equal : waiting = row := Option.some.inj found
        subst row
        exact ⟨stopped, rfl, rfl, rfl⟩
      · change put (fun _ : IssueId => (none : Option Issue)) 0 (some waiting) i = some row at found
        simp [put, root] at found
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  exact .fleet s (.native native) (by intro _ impossible; cases impossible) rfl trivial parent ⟨trivial, trivial⟩ drain

/-- Dispatch stops the waiting issue after reserve and before grant. At
the same configured cut the original can release, but the mutant cannot. -/
theorem stoppedSlotReleaseWitness (merge : OpaqueMerge.State) :
    ∃ held free,
      Step {} (grantLaunchState merge 3) .dispatch (.fleet stopEvent) held ∧
      Step mutant (grantLaunchState merge 3) .dispatch (.fleet stopEvent) held ∧
      held.fleet.fleet.grantReplies 3 = none ∧
      Step {} held .daemon (.fleet (releaseEvent 3)) free ∧ free.fleet.fleet.occupied = [] ∧
      ∀ t, ¬ Step mutant held .daemon (.fleet (releaseEvent 3)) t ∧
        ¬ Step mutant held .daemon (.gap (.fleet (releaseEvent 3))) t := by
  let held := afterStop (grantLaunchState merge 3)
  let before := held.fleet.fleet
  let world := { before.engine.world with daemon := { before.engine.world.daemon with slots := [] } }
  let f : TimedFleet.State := { held.fleet with fleet := { before with
    engine := { before.engine with world }, occupied := [] } }
  have actual : TimedFleet.Step held.fleet .daemon (releaseEvent 3) f :=
    .base held.fleet .daemon (.admission (.release 3)) f.fleet
      (.admission before .daemon (.release 3) _
        (.release before.admission reservation (List.mem_cons_self ..)
          (Or.inr ⟨stopped, rfl, Or.inl (by decide)⟩)) trivial trivial)
      trivial trivial
  have drain : ({} : Rules).permitsDrainFleet held (releaseEvent 3) f := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  exact ⟨held, _, takesStop merge {} (Or.inl rfl), takesStop merge mutant (Or.inl rfl), rfl,
    .fleet held (.native actual) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
      ⟨trivial, trivial⟩ drain,
    rfl, fun _ => noPlainOrTrackedStoppedRelease rfl rfl rfl (List.mem_cons_self ..)
      (show held.fleet.fleet.engine.world.dispatch.issues 0 = some stopped from rfl)
      (show stopped.stopped = some stop from rfl) rfl⟩

#print axioms stoppedSlotReleaseWitness

#print axioms noPlainOrTrackedStoppedRelease
#print axioms onlyMatchingStopBlocksRelease

#print axioms exactStoppedReservationKeepsOnlyMutantSlot

end Engine.V7.RuleRunner.AdmissionReleaseControl
