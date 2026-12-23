import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

private def key : EscalationKey := ⟨0, 0⟩
private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def active : Issue := { todo with row := todo.row.edit .in_progress false }
private def verdict : EligibilityVerdict := { issue := 0, eligibility := ⟨active.row.basis, true⟩,
  source := .other, ordinal := 1 }
private def directEvent : TimedFleet.Event := .base (.admission .external)
private def mutant : Rules := { admission := .startsWithoutReservation }
private def attempt : Attempt := ⟨key, .architect, .pending⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }
private def working (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 1
  let f := s.fleet.fleet
  let w := world s
  let d := { w.dispatch with issues := put w.dispatch.issues 0 (some active) }
  let toWorking := { s.fleet with fleet := { f with engine := { f.engine with world := { w with dispatch := d } } } }
  capture s directEvent toWorking
private def eligibleFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := working merge
  let f := { s.fleet.fleet with eligibility := put s.fleet.fleet.eligibility 0 (some verdict.eligibility) }
  { s.fleet with fleet := f }
private def offered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := working merge
  let t := eligibleFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet verdict.event t with
    blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict 0 (some 1) } }

private theorem noAuthoring {d : NativeDrain.State} {s t : TimedFleet.State} {e : TimedFleet.Event}
    (quiet : e = directEvent ∨ e = verdict.event)
    (modes : ∀ i x, (NativeDrain.world s).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    d.permitsFleet s e t .original := by
  refine ⟨modes, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    rcases quiet with rfl | rfl <;> cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    rcases quiet with rfl | rfl <;> cases kind <;> cases impossible

private theorem editStatus (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantLaunchState merge 1) .dispatch (.fleet directEvent) (working merge) := by
  have authored : AdmissionControls.DispatchObservation (grantLaunchState merge 1).fleet directEvent
      (working merge).fleet := .directWorking _ 0 todo 0 rfl rfl rfl
  refine .admission _ (.observed authored) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ (noAuthoring (.inl rfl) ?_)
  intro i x found
  by_cases same : i = 0
  · subst i
    have eq : todo = x := Option.some.inj found
    subst x
    exact ⟨active, rfl, rfl, rfl⟩
  · refine ⟨x, ?_, rfl, rfl⟩
    change put (world (grantLaunchState merge 1)).dispatch.issues 0 (some active) i = some x
    rw [put, ite_eq_right same]
    exact found

private theorem publish (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (working merge) .dispatch (.eligibility verdict) (offered merge) := by
  let s := working merge
  let t := eligibleFleet merge
  have authorized : verdict.authorized s := by
    refine ⟨rfl, ?_, active, rfl, rfl, trivial⟩
    change true = true ↔ ∀ b ∈ ([] : List IssueId), _
    simp
  have step : TimedFleet.Step s.fleet .dispatch verdict.event t :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 0 active true rfl) trivial trivial) trivial trivial
  exact .eligibility _ _ authorized (.native step) rfl (.inl ⟨id, rfl⟩) (by intro _ impossible; cases impossible)
    (noAuthoring (s := s.fleet) (t := t) (.inr rfl) (fun _ x found => ⟨x, found, rfl, rfl⟩))

private def stagedEarly (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := offered merge
  let w := world s
  let w := { w with daemon := { w.daemon with attempts := put w.daemon.attempts 8 (some attempt) } }
  let f := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := w } }
  let t := { s.fleet with fleet := f, starts := put s.fleet.starts 8 (some ticket) }
  capture s (.start key 8) t

private theorem unreservedIntent (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (offered merge) .daemon (.fleet (.start key 8)) (stagedEarly merge) := by
  let s := offered merge
  have noWait : ¬ (world s).openPersonWait key := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  have noLive : ¬ LiveOrReplacing (world s) key := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  have stage : AdmissionControls.MoveWith mutant.admission s.fleet .daemon (.start key 8) (stagedEarly merge).fleet :=
    .startsWithoutReservation _ key 8 active rfl rfl rfl rfl (Or.inl rfl) (fun _ impossible => by cases impossible)
      ⟨0, rfl⟩ rfl noWait (Nat.le_refl 0) noLive rfl rfl
  exact .admission _ stage (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl⟩
    (NativeDrain.permitsBlankIntent (fun _ x found => ⟨x, found, rfl, rfl⟩))

/-- The direct status change and the fresh Dispatch verdict occur before the
fork. The removed reservation check then allows a real pending intent. This
prefix does not yet claim a connected first turn. -/
theorem configuredUnreservedStartPrefix (merge : OpaqueMerge.State) :
    ∃ before current pendingState : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      (world before).dispatch.issues 0 = some todo ∧ ¬ todo.active ∧
      RuleRunner.Step Original before .dispatch (.fleet directEvent) (working merge) ∧
      RuleRunner.Step Original (working merge) .dispatch (.eligibility verdict) current ∧
      (timed current).current key ∧ ¬ Working current key ∧
      (world current).daemon.attempts 8 = none ∧
      RuleRunner.Step mutant current .daemon (.fleet (.start key 8)) pendingState ∧
      PendingStart pendingState 8 ticket := by
  refine ⟨grantLaunchState merge 1, offered merge, stagedEarly merge,
    .next .initial (grantLaunchStep merge 0 (by decide)), rfl, ?_, editStatus merge, publish merge,
    ⟨active, rfl, rfl, Or.inl rfl⟩, ?_, rfl, unreservedIntent merge, ⟨rfl, rfl, rfl, rfl⟩⟩
  · intro h
    rcases h with h | h | h | h <;> cases h
  · rintro (⟨_, impossible, _⟩ | ⟨_, impossible, _⟩) <;> cases impossible

#print axioms configuredUnreservedStartPrefix

end Engine.V7.Contracts.Proofs.R12a2
