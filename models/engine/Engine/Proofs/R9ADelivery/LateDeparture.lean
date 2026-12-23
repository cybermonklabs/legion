import Engine.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def basis : CloseBasis := { ({} : CloseBasis) with issueRevision := 2 }
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩, closeBasis := basis }
private def fencedRow : Issue := { row with modeEpoch := 1 }
private def duty : DutyId := .work 4
private def subject : CheckSubject := ⟨0, 2⟩
private abbrev endEvent : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 3)))

private def beforeFence (merge : OpaqueMerge.State) := R9.dutyDepartureState merge 9

private def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := beforeFence merge
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  {s with fleet := f, native := {s.native with
    drain := s.native.drain.setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1)}}

private theorem fenceEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (beforeFence merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def late (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := fenced merge
  let f := NativeDuties.recordCheck s.fleet key fencedRow subject (some .holds) 4
  {s with fleet := f, native := {s.native with
    duties := s.native.duties.markSource (.check subject) key 4
    choice := s.native.captureChoice s.fleet f}}

private theorem lateEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fenced merge) .dispatch (.duties (.check key subject (some .holds) 4)) (late merge) :=
  .duties _ trivial (.check _ _ _ key subject (some .holds) 4 fencedRow
    rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl⟩) (by intro i h; cases h)

private def ended (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := late merge
  let w := world s
  let after := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .ended⟩) } }
  let f := {s.fleet with fleet := {fleet s with engine := {(fleet s).engine with world := after}}}
  {s with fleet := f, native := s.native.captureFleet s.fleet endEvent f}

private theorem endEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (late merge) .daemon (.fleet endEvent) (ended merge) := by
  let s := late merge
  let f := (ended merge).fleet
  have move : TimedFleet.Step s.fleet .daemon endEvent f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.endAttempt _ 3 ⟨key, .architect, .running⟩
      rfl (by decide)) rfl) trivial trivial) trivial ⟨_, rfl, rfl⟩
  have gate : Original.permitsDrainFleet s endEvent f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ x impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native move) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ gate

private theorem noReaderAtLate (merge : OpaqueMerge.State) :
    ¬ (late merge).nativeDutyReader key duty.native 3 := by
  intro reader
  rcases reader with reader | ⟨_, epoch, debt, _, ep, _, found, _, _, _⟩
  · obtain ⟨_, _, _, _, impossible, _⟩ := reader.1
    cases impossible
  · change 1 = epoch + 1 at ep
    have zero : epoch = 0 := by omega
    subst epoch
    change (none : Option NativeDutyDrain.Debt) = some debt at found
    cases found

private theorem noOldEntry (merge : OpaqueMerge.State) :
    ∀ record, ¬ (ended merge).dutyDrainMayRecord 0 0 duty.native record := by
  intro record offered
  obtain ⟨_, _, _, _, _, _, fresh | staged⟩ := offered
  · obtain ⟨_, can⟩ := fresh
    cases can <;> rename_i debt _ found <;>
      rw [NativeDutyDrain.State.frozenCut rfl] at found <;>
      change (none : Option NativeDutyDrain.Debt) = some debt at found <;> cases found
  · obtain ⟨_, absent, _, _⟩ := staged
    cases absent

/-- The snapshot is taken before this exact work duty exists. The still-running old architect
cannot read the new duty, and actually ends while it is still open at the same clock. No
replacement is owed by A2 at that cut and no old drain record can be written for this duty. -/
theorem bootToLateUndeliveredDeparture (merge : OpaqueMerge.State) :
    ∃ fenced live gone,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) fenced ∧
      ¬ DutyOpen fenced key duty ∧
      RuleRunner.Step Original fenced .dispatch (.duties (.check key subject (some .holds) 4)) live ∧
      DutyExecutable live key duty ∧ (world live).currentArchitect key 3 ∧
      ¬ live.nativeDutyReader key duty.native 3 ∧
      RuleRunner.Step Original live .daemon (.fleet endEvent) gone ∧
      ¬ (world gone).currentArchitect key 3 ∧
      DutyOpen gone key duty ∧ DutyClock gone duty = DutyClock live duty ∧
      ¬ ArchitectOwed gone key ∧ (∀ fresh, ¬ (world gone).currentArchitect key fresh) ∧
      (∀ ask, ¬ CurrentWait gone key ask) ∧
      (∀ record, ¬ gone.dutyDrainMayRecord 0 0 duty.native record) := by
  have prefix (n : Nat) (bound : n ≤ 9) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n prior => exact (prior (by omega)).next (R9.dutyDeparturePrefixEdge merge n (by omega)).1
  let checked : Issue := {fencedRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}
  have openLive : DutyOpen (late merge) key duty := ⟨_, rfl, rfl, rfl⟩
  have live : (world (late merge)).currentArchitect key 3 := ⟨rfl, rfl⟩
  refine ⟨fenced merge, late merge, ended merge, (prefix 9 (by decide)).next (fenceEdge merge), ?_, lateEdge merge,
    ⟨openLive, ⟨checked, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      ?_, Or.inl ⟨3, live⟩⟩, live, noReaderAtLate merge, endEdge merge, ?_, ⟨_, rfl, rfl, rfl⟩,
    rfl, ?_, ?_, ?_, noOldEntry merge⟩
  · rintro ⟨_, absent, _⟩
    cases absent
  · rintro ⟨_, _, absent, _⟩
    cases absent
  · intro running
    cases running.2
  · intro owed
    obtain ⟨_, _, _, _, absent, _⟩ := owed.2.2
    cases absent
  · intro fresh running
    have same : 3 = fresh := Option.some.inj running.1
    subst fresh
    cases running.2
  · rintro _ ⟨_, _, _, absent, _⟩
    cases absent

#print axioms bootToLateUndeliveredDeparture

end
end Engine.V7.Contracts.Proofs.R9ADelivery
