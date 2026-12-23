import Engine.RuleRunner

namespace Engine.V7.RuleRunner.RetentionNudgeControl

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def owed : OwedRecord := ⟨key, 0, 1⟩
private def retention : NativeTiming.RetentionRecord := ⟨4, 7, 1, "worker is still running"⟩
private def limits : NativeTiming.Limits := { workerBudget := fun _ => 4 }
private def nudge : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 9)))
private def repeatRules : Rules := { fleet := .renudgesAfterRetention }

private def source (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := {
    limits := some limits
    workerSources := ({} : WorkerDueSource.State).record (7, 0) key 9
    drain := ({} : NativeDrain.State).setRows 0 {
      effects := put (fun _ => none) (.start, 4) (some ⟨4, .start, .a2, 0⟩) } }
  fleet := {
    now := 1
    fleet := { engine := { world := {
      dispatch := { issues := put (fun _ => none) 0 (some row), obligations := put (fun _ => none) 9 (some owed) }
      daemon := {
        architectAuthority := put (fun _ => none) key (some 4)
        attempts := put (put (fun _ => none) 4 (some ⟨key, .architect, .running⟩)) 7 (some ⟨key, .worker, .running⟩) }
    } } } } }

private def recordNudge (s : TimedFleet.State) : TimedFleet.State :=
  NativeTiming.mapDaemon s fun d => { d with nudged := put d.nudged 9 (some s.now) }

private def captured (s : State) (e : TimedFleet.Event) (next : TimedFleet.State) : State :=
  { s with fleet := next, native := s.native.captureFleet s.fleet e next }

private def first (merge : OpaqueMerge.State) : State :=
  let s := source merge
  captured s nudge (recordNudge s.fleet)

private def kept (merge : OpaqueMerge.State) : State :=
  let s := first merge
  { s with native := { s.native with workers := {
    s.native.workers with retained := put s.native.workers.retained (9, 1) (some retention) } } }

private def advanced (merge : OpaqueMerge.State) : State :=
  let s := kept merge
  captured s .tick { s.fleet with now := s.fleet.now + 1 }

private def twice (merge : OpaqueMerge.State) : State :=
  let s := advanced merge
  captured s nudge (recordNudge (Audit.withNudgeCleared s.fleet 9))

private theorem timedNudge {s : TimedFleet.State}
    (known : (NativeDuties.world s).dispatch.obligations 9 = some owed)
    (openAct : (NativeDuties.world s).dispatch.decided 9 = none)
    (due : owed.deadline ≤ s.now) (fresh : (NativeDuties.world s).daemon.nudged 9 = none)
    (live : (NativeDuties.world s).daemon.attempts 4 = some ⟨key, .architect, .running⟩) :
    TimedFleet.Step s .daemon nudge (recordNudge s) :=
  .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
    (.nudgeArchitect _ 9 s.now owed 4 known openAct due fresh live) rfl) trivial trivial) trivial trivial

private theorem firstStep (merge : OpaqueMerge.State) :
    Step {} (source merge) .daemon (.fleet nudge) (first merge) := by
  let s := source merge
  have drain : ({} : Rules).permitsDrainFleet s nudge (recordNudge s.fleet) := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have owner : s.nativeStampedArchitect key 4 := ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩
  have gate : ({} : Rules).permitsNativeFleet s nudge (recordNudge s.fleet) :=
    ⟨trivial, ⟨owed, 4, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩, owner⟩, rfl,
      (by rintro ⟨_, _, _, impossible, _⟩; cases impossible), trivial⟩
  exact .fleet _ (.native (timedNudge rfl rfl (Nat.le_refl 1) rfl rfl))
    (by intro i h; cases h) rfl trivial (Or.inl rfl) gate drain

private theorem keepStep (merge : OpaqueMerge.State) :
    Step {} (first merge) .dispatch (.workerClock (.retain 9 retention)) (kept merge) :=
  .workerClock _ limits rfl
    (.retain _ _ 9 retention owed 1 0 rfl rfl ⟨rfl, rfl⟩ rfl (by decide) rfl rfl rfl
      (by decide : 0 < 4) rfl)
    (by intro i h; cases h)

private theorem tickStep (merge : OpaqueMerge.State) :
    Step {} (kept merge) .daemon (.fleet .tick) (advanced merge) := by
  let s := kept merge
  have drain : ({} : Rules).permitsDrainFleet s .tick (advanced merge).fleet := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet _ (.native (.tick _)) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem repeats (merge : OpaqueMerge.State) :
    Step repeatRules (advanced merge) .daemon (.fleet nudge) (twice merge) := by
  let s := advanced merge
  let next := (twice merge).fleet
  have move : TimedFleet.Step (Audit.withNudgeCleared s.fleet 9) .daemon nudge next :=
    timedNudge rfl rfl (by decide : 1 ≤ 2) rfl rfl
  have drain : repeatRules.permitsDrainFleet s nudge next := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have owner : s.nativeStampedArchitect key 4 := ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩
  have current : s.fleet.current key := ⟨row, rfl, rfl, Or.inl rfl⟩
  have mode : repeatRules.permitsNativeFleet s nudge next :=
    ⟨trivial, ⟨owed, 4, rfl, rfl, current, ⟨rfl, rfl⟩, owner⟩, rfl,
      (by rintro ⟨_, _, _, impossible, _⟩; cases impossible),
      Or.inr ⟨owed, retention, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩, current, rfl, (by decide : 1 < 4)⟩⟩
  exact .fleet _ (.renudgesAfterRetention _ _ 9 1 rfl rfl (Nat.lt_succ_self 1) move rfl)
    (by intro i h; cases h) rfl trivial (Or.inl rfl) mode drain

private theorem freshTimedNudge {s t : TimedFleet.State} {p}
    (move : TimedFleet.Step s p nudge t) : (NativeDuties.world s).daemon.nudged 9 = none := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  cases ‹Engine.V6.Move _ _ _ _›
  assumption

private theorem freshNudge {s t : State} {p}
    (move : Step {} s p (.fleet nudge) t) : (NativeDuties.world s.fleet).daemon.nudged 9 = none := by
  cases move with
  | fleet actual _ _ _ _ _ _ => exact freshTimedNudge (Audit.originalStep actual)
  | admission actual _ _ _ _ _ _ =>
    cases actual with
    | native step => exact freshTimedNudge step
    | observed observation => cases observation
  | parent actual _ _ _ _ _ =>
    rcases ParentCapacityControls.originalMoves actual with step | ⟨_, observation⟩
    · exact freshTimedNudge step
    · cases observation

/-- After a real nudge and retention, the original cannot nudge the same
unchanged obligation again. The fault sends that nudge one sample later. -/
theorem retainedDutyRenudged (merge : OpaqueMerge.State) :
    ∃ firstCut keptCut cut next,
      Step {} (source merge) .daemon (.fleet nudge) firstCut ∧
      Step {} firstCut .dispatch (.workerClock (.retain 9 retention)) keptCut ∧
      Step {} keptCut .daemon (.fleet .tick) cut ∧
      (∀ p out, ¬ Step {} cut p (.fleet nudge) out) ∧
      Step repeatRules cut .daemon (.fleet nudge) next ∧
      (NativeDuties.world cut.fleet).daemon.nudged 9 = some 1 ∧
      (NativeDuties.world next.fleet).daemon.nudged 9 = some 2 ∧
      (NativeDuties.world cut.fleet).dispatch.obligations 9 = some owed ∧
      (NativeDuties.world next.fleet).dispatch.obligations 9 = some owed ∧
      next.native.spent 7 = cut.native.spent 7 ∧
      next.native.workers.retained (9, owed.deadline) = some retention := by
  refine ⟨first merge, kept merge, advanced merge, twice merge, firstStep merge, keepStep merge, tickStep merge,
    ?_, repeats merge, rfl, rfl, rfl, rfl, rfl, rfl⟩
  intro p out move
  have invalid : (some 1 : Option Nat) = none := freshNudge move
  cases invalid

#print axioms retainedDutyRenudged

end Engine.V7.RuleRunner.RetentionNudgeControl
