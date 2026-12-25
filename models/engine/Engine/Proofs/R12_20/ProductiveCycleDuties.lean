import Engine.Proofs.R12_20.ProductiveCycleFleet
import Engine.Proofs.R12_20.ProductiveCycleWorker

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

set_option maxHeartbeats 2000000

theorem cycleOmitStep {m c}
    (h : NativeShape true c 4 (tailState m true c 4).native) :
    RuleRunner.Step (rulesOf true) (tailState m true c 4) .daemon (.fleet enqueueLabel) (tailState m true c 5) := by
  let s := tailState m true c 4
  let t : TimedFleet.State := { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with
    pending := put s.fleet.fleet.engine.pending duty (some ⟨c + 2, c + 2 + 1⟩) } } }
  have unadmitted : childKey.issue ∉ s.fleet.fleet.engine.world.daemon.slots :=
    show 1 ∉ ([2, 0] : List Nat) from by decide
  have current : duty.current (world s) :=
    ⟨rfl, activeIssue, todoIssue, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => unadmitted⟩
  have due : 0 + 1 ≤ s.fleet.now := by change 0 + 1 ≤ c + 2; omega
  have actual : TimedFleet.Step s.fleet .daemon enqueueLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ duty 0 (c + 2) 1 (c + 2 + 1)
      rfl current rfl unadmitted due (Or.inl rfl) rfl) trivial trivial) trivial trivial
  refine .parent s (.dropsOverdueChildDuty _ t duty rfl rfl actual) (by intro _ h; cases h) rfl trivial ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    refine ⟨cycleNormal h, ?_⟩
    intro entry _ found
    change (none : Option ParentDuty) = some entry at found
    cases found
  · refine cycleDrain (q := 4) h ?_ ?_
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote

theorem cycleRepeatStep {m c}
    (h : NativeShape false c 4 (tailState m false c 4).native) :
    RuleRunner.Step (rulesOf false) (tailState m false c 4) .daemon (.dutyInput (.parent duty) 3)
      (tailState m false c 5) := by
  let s := tailState m false c 4
  have recorded : s.native.duties.reads (.parent duty, 3) = some parentKey := by
    rw [h.reads]
    rfl
  refine .dutyInput s (.ignore _ _ _ _ _ ?_) (by intro _ h; cases h) (s.unchangedDutyIntake _ _)
  rintro ⟨next, t, z, step⟩
  obtain ⟨_, _, _, _, _, _, fresh, _⟩ := step.deliveryExactly
  have absent := fresh.1
  rw [recorded] at absent
  cases absent

theorem cycleSessionStep {m faulty c}
    (h : NativeShape faulty c 8 (tailState m faulty c 8).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 8) .dispatch (.duties (sessionEvent c))
      (tailState m faulty c 9) := by
  let s := tailState m faulty c 8
  have failure : s.native.duties.failures (worker c) = some ⟨holderKey, c⟩ := by
    rw [h.failures]
    have sub : worker c - 10 = c := by change (10 + c : Nat) - 10 = c; omega
    simp [failuresSpec, sub]
  have unused : s.native.duties.consumedFailures (worker c) = none := by
    rw [h.consumed]
    simp [consumedSpec, cycleNoEarlierWorker]
  have fresh : NativeDuties.FreshOwed s.native.duties s.fleet (owed (c + 1)) := by
    constructor
    · rw [h.sources]
      have bound : ¬ owed (c + 1) < 21 + c := by unfold owed; omega
      simp [sourcesSpec, bound]
    · change obligationsBase c (owed (c + 1)) = none
      have bound : ¬ owed (c + 1) ≤ 20 + c := by unfold owed; omega
      simp [obligationsBase, bound]
  have step : NativeDuties.Step s.native.duties s.fleet s.native.finalization .dispatch (sessionEvent c)
      (sessionDuties s.native.duties c) (fleetAt faulty c 9) s.native.finalization := by
    apply NativeDuties.Step.session _ _ _ _ _ _ holderKey failure unused (cycleHolderCurrent faulty c 8) fresh
  exact .duties s trivial step (by intro _ h; cases h)

theorem cycleDeliveryStep {m faulty c}
    (h : NativeShape faulty c 9 (tailState m faulty c 9).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 9) .daemon (.dutyInput (.work (owed (c + 1))) 4)
      (tailState m faulty (c + 1) 0) := by
  let s := tailState m faulty c 9
  let d : NativeDuties.Duty := .work (owed (c + 1))
  have openDuty : NativeDuties.Open s.fleet holderKey d := by
    refine ⟨owedRecord (c + 1), ?_, rfl, ?_⟩
    · change obligationsAt c 9 (owed (c + 1)) = _
      simp [obligationsAt, put]
    · change decidedAt c 9 (owed (c + 1)) = none
      have diff : owed (c + 1) ≠ owed c := by unfold owed; omega
      have bound : ¬ owed (c + 1) < 20 + c := by unfold owed; omega
      simp [decidedAt, decidedBase, put, diff, bound]
  have fresh : NativeDuties.Intake s.native.duties s.fleet d 4 := by
    refine ⟨?_, trivial⟩
    rw [h.reads]
    have bound : ¬ owed (c + 1) ≤ 20 + c := by unfold owed; omega
    simp [d, readsSpec, bound]
  have architect : (NativeDuties.world s.fleet).currentArchitect holderKey 4 := by
    refine ⟨rfl, ?_⟩
    change attemptsAt c 9 4 = some runningHolder
    simp [attemptsAt, attemptsBase, put, Ne.symm (cycleWorkerOther c).2]
  have step : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery d 4)
      (readWork s.native.duties c) s.fleet s.native.finalization :=
    .delivery _ _ _ _ _ holderKey openDuty (cycleHolderCurrent faulty c 9) architect fresh
  have reader : s.nativeDutyReader holderKey d 4 := by
    have epoch : (s.native.drain.ledger s.fleet holderKey.issue).epoch = 0 := (cycleActiveAt h 4 .start).2.2.1
    refine Or.inl ⟨cycleHolderNative h, Or.inl ?_⟩
    rw [epoch]
    exact h.holderStart
  simp only [tailState, ← fleetWrap faulty c]
  exact .dutyInput s (.deliver step) (by intro _ h; cases h) (s.intakeOfReader d 4 holderKey reader)

#print axioms cycleOmitStep
#print axioms cycleRepeatStep
#print axioms cycleSessionStep
#print axioms cycleDeliveryStep

end Engine.V7.Proofs.R12_20.Productive
