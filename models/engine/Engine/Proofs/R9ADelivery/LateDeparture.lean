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
    have source : ∃ debt, (ended merge).native.dutyDrain.cut (ended merge).fleet 0 .a2 0 duty.native =
        some debt := by
      cases can <;> exact ⟨_, by assumption⟩
    obtain ⟨debt, found⟩ := source
    rw [NativeDutyDrain.State.frozenCut rfl] at found
    change (none : Option NativeDutyDrain.Debt) = some debt at found
    cases found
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
  have throughBasis (n : Nat) (bound : n ≤ 9) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n prior => exact (prior (by omega)).next (R9.dutyDeparturePrefixEdge merge n (by omega)).1
  let checked : Issue := {fencedRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}
  have openLive : DutyOpen (late merge) key duty := ⟨_, rfl, rfl, rfl⟩
  have live : (world (late merge)).currentArchitect key 3 := ⟨rfl, rfl⟩
  refine ⟨fenced merge, late merge, ended merge, (throughBasis 9 (by decide)).next (fenceEdge merge), ?_, lateEdge merge,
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


private abbrev grant : NativeDrain.Addr := (.admissionGrant 0, 3)
private abbrev start : NativeDrain.Addr := (.start, 3)
private abbrev exec : NativeDrain.Addr := (.executionGrant, 3)

private def complete (s : RuleRunner.State) (a : NativeDrain.Addr) : RuleRunner.State :=
  let d := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose a .completed)
  {s with native := {s.native with drain := d}}

private theorem completes (s : RuleRunner.State) (a : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (gap : s.gap = none) (unattached : s.modeIssue = none)
    (draining : NativeDrain.InDrain s.native.drain s.fleet 0)
    (earlier : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (opened : NativeDrain.Open s.native.drain 0 a effect)
    (receipt : (s.native.drain.rows 0).receipts a = some 0) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 a)) (complete s a) := by
  have edge := NativeDrain.Step.complete s.native.drain s.fleet 0 a effect 0 draining opened receipt earlier
  have agrees : s.keepsMode s.fleet := by intro i h; rw [unattached] at h; cases h
  simpa only [complete, gap, Option.map_none, RuleRunner.Rules.afterNativeDutyDrain] using
    (RuleRunner.Step.drain (rules := Original) s rfl edge agrees (Or.inr (Or.inl rfl)) trivial)

private def settled (merge : OpaqueMerge.State) : RuleRunner.State :=
  complete (complete (complete (ended merge) grant) start) exec

private theorem settlesOldEffects (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (ended merge) (settled merge) := by
  let s := ended merge
  let t := complete s grant
  let u := complete t start
  have grantDone := completes s grant ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  have startDone := completes t start ⟨3, .start, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  have execDone := completes u exec ⟨3, .executionGrant, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  exact .next (.next (.next .initial grantDone) startDone) execDone

private theorem noPendingGrant (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (settled merge).fleet 0 id := by
  rintro ⟨res, held, exactId, _, _, _, unanswered, _⟩
  change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
  have same : res = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := by simpa using held
  subst res
  change 3 = id at exactId
  subst id
  cases unanswered

private theorem effectsOnlyThree (merge : OpaqueMerge.State) (a : NativeDrain.Addr)
    (e : OpaqueModeDrain.Effect) (stored : ((settled merge).native.drain.rows 0).effects a = some e) :
    a = grant ∨ a = start ∨ a = exec := by
  obtain ⟨kind, id⟩ := a
  have exactId : id = 3 := by
    apply Classical.byContradiction
    intro different
    cases kind <;> try cases stored
    case start =>
      change (if decide (3 = id ∧ _) && _ then _ else none).orElse _ = some e at stored
      simp [Ne.symm different] at stored
    case admissionGrant =>
      change (if decide (3 = id ∧ _) && _ && _ then _ else none).orElse _ = some e at stored
      simp [Ne.symm different] at stored
    case executionGrant =>
      change (if id = 3 then _ else none).orElse _ = some e at stored
      simp [different] at stored
  subst id
  cases kind <;> try cases stored
  case start => exact Or.inr (Or.inl rfl)
  case executionGrant => exact Or.inr (Or.inr rfl)
  case admissionGrant generation =>
    by_cases same : generation = 0
    · subst generation
      exact Or.inl rfl
    · change (if decide (0 = generation) then _ else none).orElse _ = some e at stored
      simp [Ne.symm same] at stored

private theorem frozenCoverage (merge : OpaqueMerge.State) :
    (settled merge).native.dutyDrain.covered (settled merge).fleet 0 .a2 0 := by
  constructor
  · intro selected debt found
    rw [NativeDutyDrain.State.frozenCut rfl] at found
    cases selected <;> cases found
  · intro selected record found
    cases found

private def switched (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := settled merge
  let checked : Issue := {fencedRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}
  let f := NativeDrain.reflect s.fleet 0 checked .a1 1
  let d := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 {phase := .active .a1, epoch := 1}
  let duties := Original.afterNativeDutyDrain s 0 f (.finishSwitch 0 1 .a1)
  {s with fleet := f, native := {s.native with drain := d, dutyDrain := duties}}

private theorem switchEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (settled merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (switched merge) := by
  let s := settled merge
  have covered : (s.native.drain.ledger s.fleet 0).covered := by
    intro a e stored
    rcases effectsOnlyThree merge a e stored with rfl | rfl | rfl <;> exact ⟨.completed, rfl⟩
  let checked : Issue := {fencedRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}
  exact .drain _ rfl (.finishSwitch _ _ 0 checked .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ covered (noPendingGrant merge)))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (frozenCoverage merge)))

/-- Concluding the old cut installs A1 without adding a fabricated old disposition
for a check published after the freeze. Its actual source and original clock stay open. -/
theorem finishAfterLateDepartureKeepsUnrecordedDuty (merge : OpaqueMerge.State) :
    ∃ gone ready after,
      RuleRunner.Step Original (late merge) .daemon (.fleet endEvent) gone ∧
      RuleRunner.Path Original gone ready ∧
      RuleRunner.Step Original ready .dispatch (.drain (.finishSwitch 0 1 .a1)) after ∧
      DutyOpen after key duty ∧ DutyClock after duty = DutyClock (late merge) duty ∧
      (after.native.drain.ledger after.fleet 0).phase = .active .a1 ∧
      after.native.dutyDrain.dispositions (0, 0, duty.native) = none ∧
      after.native.dutyDrain.successors (0, 0, duty.native) = none :=
  ⟨ended merge, settled merge, switched merge, endEdge merge, settlesOldEffects merge, switchEdge merge,
    ⟨_, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩

#print axioms finishAfterLateDepartureKeepsUnrecordedDuty
#print axioms bootToLateUndeliveredDeparture

end
end Engine.V7.Contracts.Proofs.R9ADelivery
