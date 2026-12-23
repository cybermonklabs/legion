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
    let s := ended merge
    let t := complete s grant
    let u := complete t start
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 grant)) t ∧
    RuleRunner.Step Original t .dispatch (.drain (.complete 0 start)) u ∧
    RuleRunner.Step Original u .dispatch (.drain (.complete 0 exec)) (settled merge) := by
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
  exact ⟨grantDone, startDone, execDone⟩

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
      cases stored
    case admissionGrant =>
      change (if decide (3 = id ∧ _) && _ && _ then _ else none).orElse _ = some e at stored
      simp [Ne.symm different] at stored
      cases stored
    case executionGrant =>
      change (if id = 3 then _ else none).orElse _ = some e at stored
      simp [different] at stored
      cases stored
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
      cases stored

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

private theorem switchCoverage (merge : OpaqueMerge.State) :
    (settled merge).native.drain.coveredAtSwitch (settled merge).fleet 0 1 := by
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ _ (noPendingGrant merge)
  intro a e stored
  rcases effectsOnlyThree merge a e stored with rfl | rfl | rfl <;> exact ⟨.completed, rfl⟩

private theorem switchEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (settled merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (switched merge) := by
  let checked : Issue := {fencedRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}
  exact .drain _ rfl (.finishSwitch _ _ 0 checked .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (switchCoverage merge))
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
  ⟨ended merge, settled merge, switched merge, endEdge merge,
    .next (.next (.next .initial (settlesOldEffects merge).1) (settlesOldEffects merge).2.1)
      (settlesOldEffects merge).2.2,
    switchEdge merge, ⟨_, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩

private def tick (s : RuleRunner.State) : RuleRunner.State :=
  let f := {s.fleet with now := s.fleet.now + 1}
  {s with fleet := f, native := s.native.captureFleet s.fleet .tick f}

private theorem clockEdge (s : RuleRunner.State) {limits : Limits}
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none) (ungapped : s.gap = none)
    (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (tick s) := by
  refine .fleet s (.native (.tick s.fleet)) (by intro i h; rw [unattached] at h; cases h) ungapped
    trivial (Or.inl rfl) ?_ ?_
  · simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet]
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ _ h
      cases kind <;> cases h
    · rintro _ ⟨kind, id⟩ h
      cases kind <;> cases h

private def clockTail (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => switched merge
  | n + 1 => tick (clockTail merge n)

private theorem clockConditions (merge : OpaqueMerge.State) (n : Nat) :
    (clockTail merge n).native.limits = some {} ∧ (clockTail merge n).native.pendingInput = none ∧
    (clockTail merge n).gap = none ∧ (clockTail merge n).modeIssue = none := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl⟩
  | succ n before => exact before

private def tape (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 16 then match n with
    | 10 => fenced merge
    | 11 => late merge
    | 12 => ended merge
    | 13 => complete (ended merge) grant
    | 14 => complete (complete (ended merge) grant) start
    | 15 => settled merge
    | _ => R9.dutyDepartureState merge n
  else clockTail merge (n - 16)

private def tapeEvent (n : Nat) : RuleRunner.Event :=
  if n < 16 then match n with
    | 9 => .drain (.fence 0 .a1)
    | 10 => .duties (.check key subject (some .holds) 4)
    | 11 => .fleet endEvent
    | 12 => .drain (.complete 0 grant)
    | 13 => .drain (.complete 0 start)
    | 14 => .drain (.complete 0 exec)
    | 15 => .drain (.finishSwitch 0 1 .a1)
    | _ => R9.dutyDepartureEvent n
  else .fleet .tick

private def tapeOwner (n : Nat) : Part :=
  if n < 9 then R9.dutyDepartureOwner n
  else if n = 11 ∨ 16 ≤ n then .daemon else .dispatch

private theorem initialEdges (merge : OpaqueMerge.State) (n : Nat) (before : n < 16) :
    ComposedStep Original (tape merge n) {} (tapeOwner n) (tapeEvent n) none (tape merge (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact R9.dutyDeparturePrefixEdge merge 0 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 1 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 2 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 3 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 4 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 5 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 6 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 7 (by decide)
  · exact R9.dutyDeparturePrefixEdge merge 8 (by decide)
  · exact ⟨fenceEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨lateEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨endEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(settlesOldEffects merge).1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(settlesOldEffects merge).2.1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(settlesOldEffects merge).2.2, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨switchEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · omega

private theorem clockEdges (merge : OpaqueMerge.State) (n : Nat) (later : 16 ≤ n) :
    ComposedStep Original (tape merge n) {} (tapeOwner n) (tapeEvent n) none (tape merge (n + 1)) {} := by
  have atN : ¬ n < 16 := by omega
  have atNext : ¬ n + 1 < 16 := by omega
  have notEarly : ¬ n < 9 := by omega
  have next : n + 1 - 16 = (n - 16) + 1 := by omega
  have ⟨configured, quiet, gap, unattached⟩ := clockConditions merge (n - 16)
  have step := clockEdge (clockTail merge (n - 16)) configured quiet gap unattached
  have valid : ComposedStep Original (clockTail merge (n - 16)) {} .daemon (.fleet .tick) none
      (clockTail merge (n - 16 + 1)) {} :=
    ⟨step, rfl, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩
  simpa only [tape, tapeOwner, tapeEvent, atN, atNext, later, notEarly, ite_false, ite_true, next, or_true] using valid

private def execution (merge : OpaqueMerge.State) : Runner Original where
  state := tape merge
  event := tapeEvent
  owner := tapeOwner
  sender := fun _ => {}
  senderEvent := fun _ => none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    by_cases before : n < 16
    · exact initialEdges merge n before
    · exact clockEdges merge n (Nat.le_of_not_gt before)

private theorem firstAtLateCheck (merge : OpaqueMerge.State) :
    FirstExecutable (execution merge) 11 key duty := by
  let checked : Issue := {fencedRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}
  refine ⟨⟨⟨_, rfl, rfl, rfl⟩, ⟨checked, rfl, rfl, Or.inl rfl⟩,
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩, ?_⟩
  · rintro ⟨_, _, absent, _⟩
    cases absent
  · intro m early opened
    obtain ⟨_, absent, _⟩ := opened.1
    rcases m with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | m <;> first | cases absent | omega

/-- The exact premise holds at the first open cut, before the real departure
and A1 installation. The clock tail supplies valid steps, not a fairness claim. -/
theorem firstLateCheckBeforeLegacyInstall (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, FirstExecutable r 11 key duty ∧
      (world (r.state 11)).currentArchitect key 3 ∧ r.event 11 = .fleet endEvent ∧
      ¬ (world (r.state 12)).currentArchitect key 3 ∧ r.event 15 = .drain (.finishSwitch 0 1 .a1) ∧
      DutyOpen (r.state 16) key duty ∧ DutyClock (r.state 16) duty = DutyClock (r.state 11) duty :=
  ⟨execution merge, firstAtLateCheck merge, ⟨rfl, rfl⟩, rfl, (by intro h; cases h.2),
    rfl, ⟨_, rfl, rfl, rfl⟩, rfl⟩

private def slot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
private def clock : NativeDutyDrain.Debt := ⟨key, 0, 1, none⟩

private theorem coveredLegacyFinish (merge : OpaqueMerge.State) :
    CutoverConclusion (execution merge) 15 0 1 .a2 .a1 false :=
  ⟨rfl, Or.inl rfl, rfl, rfl, switchCoverage merge, rfl, rfl, rfl, rfl, rfl,
    fun id held => (noPendingGrant merge id held).elim⟩

private theorem lateExit (merge : OpaqueMerge.State) (b : Boundary) :
    LateDutyCutover (execution merge) b 11 key duty := by
  refine ⟨0, 9, 10, 15, slot, clock, false, .a2, .a1, by decide, by decide, by decide, ⟨rfl, rfl, Or.inl rfl⟩,
    ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, ?_, rfl, rfl, rfl, ?_, ?_,
    coveredLegacyFinish merge, ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩⟩
  · rintro ⟨_, absent, _⟩
    cases absent
  · intro k lower upper
    have point : k = 10 ∨ k = 11 ∨ k = 12 ∨ k = 13 ∨ k = 14 ∨ k = 15 := by omega
    rcases point with rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl, rfl, rfl, rfl⟩
  · intro k lower upper
    have point : k = 11 ∨ k = 12 ∨ k = 13 ∨ k = 14 ∨ k = 15 ∨ k = 16 := by omega
    rcases point with rfl | rfl | rfl | rfl | rfl | rfl <;> exact ⟨⟨_, rfl, rfl, rfl⟩, rfl⟩

/-- The approved late-source exit applies to the exact first delivery trigger
and its covered A1 installation. It does not credit an old reader or claim an A1 receipt. -/
theorem lateSourceExitsThroughExactLegacyCAS (merge : OpaqueMerge.State) (b : Boundary) :
    ∃ r : Runner Original, FirstExecutable r 11 key duty ∧
      (world (r.state 11)).currentArchitect key 3 ∧ LateDutyCutover r b 11 key duty :=
  ⟨execution merge, firstAtLateCheck merge, ⟨rfl, rfl⟩, lateExit merge b⟩

private theorem clockWorld (merge : OpaqueMerge.State) (n : Nat) :
    world (clockTail merge n) = world (switched merge) := by
  induction n with
  | zero => rfl
  | succ n same => exact same

private theorem noDutyInput (n attempt : Nat) : tapeEvent n ≠ .dutyInput duty.native attempt := by
  by_cases early : n < 16
  · rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | (intro known; cases known) | omega
  · simp [tapeEvent, early]

private theorem noDutyDrain (n old : Nat) (record : NativeDutyDrain.Disposition) :
    tapeEvent n ≠ .dutyDrain key.issue old duty.native record := by
  by_cases early : n < 16
  · rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | (intro known; cases known) | omega
  · simp [tapeEvent, early]

private theorem noReplacement (merge : OpaqueMerge.State) (n : Nat) (later : 11 ≤ n) :
    DutyOpen (tape merge n) key duty ∧
      ∃ x, (world (tape merge n)).dispatch.issues 0 = some x ∧
        x.key 0 = key ∧ x.closed = none ∧ x.stopped = none := by
  by_cases early : n < 16
  · have cut : n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 := by omega
    rcases cut with rfl | rfl | rfl | rfl | rfl <;> exact ⟨⟨_, rfl, rfl, rfl⟩, _, rfl, rfl, rfl, rfl⟩
  · have same : world (tape merge n) = world (switched merge) := by
      unfold tape
      rw [ite_eq_right early, clockWorld]
    change (∃ d, (world (tape merge n)).dispatch.obligations 4 = some d ∧ d.key = key ∧
      (world (tape merge n)).dispatch.decided 4 = none) ∧ _
    rw [same]
    exact ⟨⟨_, rfl, rfl, rfl⟩, _, rfl, rfl, rfl, rfl⟩

private theorem readerEndsOnce (merge : OpaqueMerge.State) (n : Nat) (later : 12 ≤ n) :
    ¬ (world (tape merge n)).currentArchitect key 3 := by
  have same : (world (tape merge n)).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ := by
    by_cases early : n < 16
    · have cut : n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 := by omega
      rcases cut with rfl | rfl | rfl | rfl <;> rfl
    · unfold tape
      rw [ite_eq_right early, clockWorld]
      rfl
  intro active
  cases same.symm.trans active.2

/-- None of the old three outcomes describes this installed duty. The new
branch recognizes the actual covered installation. This is a statement
control, not a refutation of the fair-run theorem. -/
theorem lateSourceRejectsOldDeliveryOutcomes (merge : OpaqueMerge.State) (input : InputTrace) :
    let r := execution merge
    let b := project r input
    ¬ DeliveryOutcome r b 11 key duty ∧ ¬ DepartedDuty r b 11 key duty 3 ∧
      ¬ DutyModeDisposition r 11 key duty := by
  let r := execution merge
  let b := project r input
  have noRead (m attempt : Nat) : ¬ ReadDuty r b m duty key attempt :=
    fun read => noDutyInput m attempt read.2.2.1
  refine ⟨?_, ?_, ?_⟩
  · rintro (⟨h, _, attempt, approved, _⟩ | ⟨m, later, receipt | replaced | closed⟩)
    · exact noRead h attempt approved.1
    · obtain ⟨attempt, _, accounted⟩ := receipt
      exact noRead m attempt accounted.1
    · obtain ⟨x, stored, invalid⟩ := replaced
      obtain ⟨_, y, found, same, notClosed, notStopped⟩ := noReplacement merge m later
      have exactRow := Option.some.inj (found.symm.trans stored)
      subst x
      rcases invalid with closed | ⟨stop, stopped, _⟩ | changed
      · cases notClosed.symm.trans closed
      · cases notStopped.symm.trans stopped
      · exact changed same.symm
    · exact closed (noReplacement merge m later).1
  · rintro ⟨m, later, reader, _, _, _, _, owes | ⟨fresh, _, reader'⟩ | ⟨ask, registration, _⟩⟩
    all_goals
      have exactCut : m = 11 := by
        apply Classical.byContradiction
        intro different
        exact readerEndsOnce merge m (by omega) reader
      subst m
    · obtain ⟨_, _, _, _, inactive, _⟩ := owes.2.2
      cases inactive
    · have same : 3 = fresh := Option.some.inj reader'.1
      subst fresh
      cases reader'.2
    · obtain ⟨_, _, _, absent, _⟩ := registration
      cases absent
  · rintro ⟨old, _, _, m, _, _, _, record, taken, _⟩
    exact noDutyDrain m old record taken

#print axioms lateSourceRejectsOldDeliveryOutcomes

#print axioms lateSourceExitsThroughExactLegacyCAS

#print axioms firstLateCheckBeforeLegacyInstall

#print axioms finishAfterLateDepartureKeepsUnrecordedDuty
#print axioms bootToLateUndeliveredDeparture

private def settleLive (merge : OpaqueMerge.State) : RuleRunner.State :=
  complete (complete (complete (late merge) grant) start) exec

private theorem completeLiveEffects (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (late merge) (settleLive merge) := by
  let s := late merge
  let t := complete s grant
  let u := complete t start
  have g := completes s grant ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  have a := completes t start ⟨3, .start, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  have x := completes u exec ⟨3, .executionGrant, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  exact .next (.next (.next .initial g) a) x

private theorem sameCoveredRows (merge : OpaqueMerge.State) (a : NativeDrain.Addr) :
    ((settleLive merge).native.drain.rows 0).effects a = ((settled merge).native.drain.rows 0).effects a := by
  obtain ⟨kind, id⟩ := a
  cases kind <;> rfl

private theorem livePendingGrantAbsent (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (settleLive merge).fleet 0 id := by
  rintro ⟨res, held, exactId, _, _, _, unanswered, _⟩
  change res ∈ [slot] at held
  have same : res = slot := List.mem_singleton.mp held
  subst res
  change 3 = id at exactId
  subst id
  cases unanswered

private def checkedRow : Issue :=
  {fencedRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}

private def abortLive (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := settleLive merge
  let f := NativeDrain.reflect s.fleet 0 checkedRow .a2 2
  let d := (s.native.drain.handoverGrants s.fleet 0 .a2 2).setControl 0 {phase := .active .a2, epoch := 2}
  let duties := Original.afterNativeDutyDrain s 0 f (.abortSwitch 0 1)
  {s with fleet := f, native := {s.native with drain := d, dutyDrain := duties}}

private theorem abortLiveEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (settleLive merge) .dispatch (.drain (.abortSwitch 0 1)) (abortLive merge) := by
  let s := settleLive merge
  have covered : (s.native.drain.ledger s.fleet 0).covered := by
    intro a e opened
    have recorded := effectsOnlyThree merge a e ((sameCoveredRows merge a).symm.trans opened)
    rcases recorded with rfl | rfl | rfl <;> exact ⟨.completed, rfl⟩
  have frozen : s.native.dutyDrain.covered s.fleet 0 .a2 0 := by
    constructor
    · intro selected debt found
      rw [NativeDutyDrain.State.frozenCut rfl] at found
      cases selected <;> cases found
    · intro selected record found
      cases found
  exact .drain _ rfl (.abortSwitch _ _ 0 checkedRow .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ covered (livePendingGrantAbsent merge)))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr frozen))

private theorem abortKeepsStartStamp (merge : OpaqueMerge.State) :
    ((abortLive merge).native.drain.rows 0).effects start = some ⟨3, .start, .a2, 0⟩ := by
  let s := settleLive merge
  have eq := NativeDrain.State.handoverGrantsNoneHeld s.native.drain s.fleet 0 .a2 2 (livePendingGrantAbsent merge)
  change ((s.native.drain.handoverGrants s.fleet 0 .a2 2).rows 0).effects start = _
  rw [eq]
  rfl

private abbrev nudgeLabel : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 4)))
private def incumbent : Attempt := ⟨key, .architect, .running⟩
private def resumedRow : Issue := {checkedRow with modeEpoch := 2}

private def postAbortNudged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := tick (abortLive merge)
  let f := NativeTiming.mapDaemon s.fleet fun d => {d with nudged := put d.nudged 4 (some s.fleet.now)}
  {s with fleet := f, native := s.native.captureFleet s.fleet nudgeLabel f}

private theorem postAbortNudgeEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (tick (abortLive merge)) .daemon (.fleet nudgeLabel) (postAbortNudged merge) := by
  let s := tick (abortLive merge)
  let f := (postAbortNudged merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon nudgeLabel f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 4 1 ⟨key, 0, 1⟩ 3 rfl rfl (Nat.le_refl 1) rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s nudgeLabel f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet s (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def retiredIncumbent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := postAbortNudged merge
  {s with fleet := NativeTiming.retireOlder s.fleet 3 incumbent}

private theorem retiresPostAbortIncumbent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (postAbortNudged merge) .daemon (.retireOlder 3) (retiredIncumbent merge) := by
  let s := postAbortNudged merge
  have stale : s.staleNativeIncumbent 3 incumbent :=
    ⟨rfl, rfl, ⟨resumedRow, rfl, rfl, rfl, rfl, rfl⟩, ⟨key, .architect, 1⟩, 0, rfl, rfl, rfl,
      abortKeepsStartStamp merge, by change 0 < 2; decide⟩
  exact .retireOlder s 3 incumbent resumedRow rfl rfl (Or.inr stale) (by decide)

private theorem nextArchitectOwed (merge : OpaqueMerge.State) :
    ArchitectOwed (retiredIncumbent merge) key := by
  let s := retiredIncumbent merge
  refine ⟨⟨resumedRow, slot, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl, ?_, Or.inr ⟨_, rfl⟩⟩,
    ?_, ⟨resumedRow, rfl, rfl, rfl, rfl, rfl⟩⟩
  · rintro ⟨_, _, absent, _⟩
    cases absent
  · rintro ⟨id, a, found, _, _, phase⟩
    by_cases same : id = 3
    · subst id
      have exactAttempt : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj found
      subst a
      rcases phase with running | pending <;> contradiction
    · change put (put (put (fun _ => none) 3 (some (⟨key, .architect, .pending⟩ : Attempt)))
        3 (some ⟨key, .architect, .running⟩)) 3 (some ⟨key, .architect, .ended⟩) id = some a at found
      simp [put, same] at found

/-- The same actual abort cut that stranded work on the old rule can now
retire its old-mode incumbent. The exact run, slot, recorded result, native
receipt history, duty clock and prior nudge survive; a new architect is owed. -/
theorem retireOldModeAfterActualAbort (merge : OpaqueMerge.State) :
    ∃ drained returned due after,
      RuleRunner.Path Original (late merge) drained ∧
      RuleRunner.Step Original drained .dispatch (.drain (.abortSwitch 0 1)) returned ∧
      RuleRunner.Path Original returned due ∧
      (world due).currentArchitect key 3 ∧ RuleRunner.Step Original due .daemon (.retireOlder 3) after ∧
      (world after).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ ∧
      (timed after).results = (timed due).results ∧ after.native = due.native ∧
      (after.native.drain.ledger after.fleet 0).epoch = 2 ∧
      (fleet after).occupied = (fleet due).occupied ∧ slot ∈ (fleet after).occupied ∧
      DutyOpen after key duty ∧ DutyClock after duty = DutyClock (late merge) duty ∧
      (world after).daemon.nudged 4 = some 1 ∧ ArchitectOwed after key := by
  refine ⟨settleLive merge, abortLive merge, postAbortNudged merge, retiredIncumbent merge,
    completeLiveEffects merge, abortLiveEdge merge, ?_, ⟨rfl, rfl⟩, retiresPostAbortIncumbent merge,
    rfl, rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl, rfl⟩, rfl, rfl, nextArchitectOwed merge⟩
  exact .next (.next .initial (clockEdge (abortLive merge) (limits := {}) rfl rfl rfl rfl)) (postAbortNudgeEdge merge)

private theorem cannotRetireCurrentGeneration {s t : RuleRunner.State} {id modeEpoch : Nat} {a : Attempt} {x : Issue}
    (found : (world s).daemon.attempts id = some a)
    (issue : (world s).dispatch.issues a.key.issue = some x)
    (sameRun : a.key.epoch = x.row.basis.epoch)
    (mode : (s.native.drain.ledger s.fleet a.key.issue).epoch = modeEpoch)
    (stamp : (s.native.drain.rows a.key.issue).effects (.start, id) = some ⟨id, .start, .a2, modeEpoch⟩) :
    ¬ RuleRunner.Step Original s .daemon (.retireOlder id) t := by
  intro edge
  obtain ⟨_, actual, row, stored, read, older, _, _⟩ := edge.retireOlderEffect
  have aEq := Option.some.inj (stored.symm.trans found)
  subst actual
  have rowEq := Option.some.inj (read.symm.trans issue)
  subst row
  rcases older with run | ⟨_, _, _, _, old, _, _, _, stamped, earlier⟩
  · exact (Nat.ne_of_lt run) sameRun
  · have eq := congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj (stamped.symm.trans stamp))
    exact (Nat.ne_of_lt earlier) (eq.trans mode.symm)

/-- The same genuine start before the fence does not retire: neither its
pending nor its running current-generation sample qualifies. -/
theorem currentNativeAttemptIsNotRetired (merge : OpaqueMerge.State) (t : RuleRunner.State) :
    (¬ RuleRunner.Step Original (RuleRunner.grantLaunchState merge 5) .daemon (.retireOlder 3) t) ∧
    ¬ RuleRunner.Step Original (R9.dutyDepartureState merge 8) .daemon (.retireOlder 3) t := by
  exact ⟨cannotRetireCurrentGeneration (a := ⟨key, .architect, .pending⟩) rfl rfl rfl rfl rfl,
    cannotRetireCurrentGeneration (a := incumbent) rfl rfl rfl rfl rfl⟩

/-- If no later switch removes the exact attempt's native retirement
eligibility, a recurring quiet sample suffices. Fairness is on the
retirement selector, not on an assumed change to the attempt table. -/
theorem stableStaleIncumbentEventuallyLeaves (r : Runner Original) (n id : Nat) (attempt : Attempt)
    (daemon : DaemonService r)
    (stableWhileRunning : ∀ m ≥ n, (world (r.state m)).daemon.attempts id = some attempt →
      (r.state m).staleNativeIncumbent id attempt)
    (quietRecurs : ∀ k ≥ n, ∃ m ≥ k, (r.state m).native.pendingInput = none) :
    ∃ m ≥ n, (world (r.state m)).daemon.attempts id ≠ some attempt := by
  apply Classical.byContradiction
  intro denied
  have stays (m : Nat) (later : n ≤ m) : (world (r.state m)).daemon.attempts id = some attempt := by
    apply Classical.byContradiction
    intro h
    exact denied ⟨m, later, h⟩
  obtain ⟨m, later, _, other, found, ended⟩ := r.retireWhenRecurring n id daemon (by
    intro k after
    obtain ⟨m, moved, clear⟩ := quietRecurs k after
    have stored := stays m (Nat.le_trans after moved)
    have stale := stableWhileRunning m (Nat.le_trans after moved) stored
    obtain ⟨x, issue, _⟩ := stale.2.2.1
    have uniform : r.policy m = Original := by simp [Runner.policy]
    let next := {r.state m with fleet := NativeTiming.retireOlder (timed (r.state m)) id attempt}
    refine ⟨m, moved, next, ?_, ?_⟩
    · rw [uniform]
      exact .retireOlder _ id attempt x stored issue (Or.inr stale) (by rw [stale.2.1]; decide)
    · rw [uniform]
      exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, clear])))
  have same := Option.some.inj (found.symm.trans (stays m later))
  subst other
  have phase := (stableWhileRunning m later found).2.1
  have contradiction := congrArg Attempt.phase (Option.some.inj (ended.symm.trans (stays (m + 1) (by omega))))
  exact (by rw [phase] at contradiction; cases contradiction)

#print axioms stableStaleIncumbentEventuallyLeaves

#print axioms retireOldModeAfterActualAbort
#print axioms currentNativeAttemptIsNotRetired

private def completedEmptyCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  complete (complete (complete (fenced merge) grant) start) exec

private theorem completeEmptyCut (merge : OpaqueMerge.State) :
    let s := fenced merge
    let t := complete s grant
    let u := complete t start
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 grant)) t ∧
    RuleRunner.Step Original t .dispatch (.drain (.complete 0 start)) u ∧
    RuleRunner.Step Original u .dispatch (.drain (.complete 0 exec)) (completedEmptyCut merge) := by
  let s := fenced merge
  let t := complete s grant
  let u := complete t start
  have g := completes s grant ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  have a := completes t start ⟨3, .start, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  have e := completes u exec ⟨3, .executionGrant, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (by change 0 < 1; decide)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
  exact ⟨g, a, e⟩

private theorem noEmptyCutPendingGrant (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (completedEmptyCut merge).fleet 0 id := by
  rintro ⟨res, held, exactId, _, _, _, unanswered, _⟩
  change res ∈ [slot] at held
  have same := List.mem_singleton.mp held
  subst res
  change 3 = id at exactId
  subst id
  cases unanswered

private theorem emptyAndLiveEffects (merge : OpaqueMerge.State) (addr : NativeDrain.Addr) :
    ((completedEmptyCut merge).native.drain.rows 0).effects addr =
      ((settleLive merge).native.drain.rows 0).effects addr := rfl

private theorem emptyCutCovered (merge : OpaqueMerge.State) :
    (completedEmptyCut merge).native.drain.coveredAtSwitch (completedEmptyCut merge).fleet 0 1 := by
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ _ (noEmptyCutPendingGrant merge)
  intro addr effect found
  have seen := (sameCoveredRows merge addr).symm.trans
    ((emptyAndLiveEffects merge addr).symm.trans found)
  rcases effectsOnlyThree merge addr effect seen with rfl | rfl | rfl <;> exact ⟨.completed, rfl⟩

private def legacyInstalled (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := completedEmptyCut merge
  let f := NativeDrain.reflect s.fleet 0 fencedRow .a1 1
  let d := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 {phase := .active .a1, epoch := 1}
  let debts := Original.afterNativeDutyDrain s 0 f (.finishSwitch 0 1 .a1)
  {s with fleet := f, native := {s.native with drain := d, dutyDrain := debts}}

private theorem legacyInstallEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (completedEmptyCut merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (legacyInstalled merge) := by
  let s := completedEmptyCut merge
  have frozen : s.native.dutyDrain.covered s.fleet 0 .a2 0 := by
    constructor
    · intro selected debt stored
      rw [NativeDutyDrain.State.frozenCut rfl] at stored
      cases selected <;> cases stored
    · intro selected record stored
      cases stored
  exact .drain _ rfl (.finishSwitch _ _ 0 fencedRow .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (emptyCutCovered merge)) (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr frozen))

private def legacyRow : Issue := {fencedRow with stepless := false}
private abbrev legacyWork : DutyId := .work 7
private abbrev legacyCheck : RuleRunner.Event := .duties (.check key subject (some .holds) 7)

private def afterLegacyCheck (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyInstalled merge
  let f := NativeDuties.recordCheck s.fleet key legacyRow subject (some .holds) 7
  let d := s.native.duties.markSource (.check subject) key 7
  {s with fleet := f, native := {s.native with duties := d, choice := s.native.captureChoice s.fleet f}}

private theorem legacyCheckEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyInstalled merge) .dispatch legacyCheck (afterLegacyCheck merge) :=
  .duties _ trivial (.check _ _ _ key subject (some .holds) 7 legacyRow rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl⟩) (by intro i h; cases h)

private def legacyClockTail (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => afterLegacyCheck merge
  | n + 1 => tick (legacyClockTail merge n)

private theorem legacyClockConditions (merge : OpaqueMerge.State) (n : Nat) :
    (legacyClockTail merge n).native.limits = some {} ∧ (legacyClockTail merge n).native.pendingInput = none ∧
    (legacyClockTail merge n).gap = none ∧ (legacyClockTail merge n).modeIssue = none := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl⟩
  | succ n same => exact same

private def legacyTape (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 15 then match n with
    | 11 => complete (fenced merge) grant
    | 12 => complete (complete (fenced merge) grant) start
    | 13 => completedEmptyCut merge
    | 14 => legacyInstalled merge
    | _ => tape merge n
  else legacyClockTail merge (n - 15)

private def legacyTapeEvent (n : Nat) : RuleRunner.Event :=
  if n < 15 then match n with
    | 10 => .drain (.complete 0 grant)
    | 11 => .drain (.complete 0 start)
    | 12 => .drain (.complete 0 exec)
    | 13 => .drain (.finishSwitch 0 1 .a1)
    | 14 => legacyCheck
    | _ => tapeEvent n
  else .fleet .tick

private def legacyTapeOwner (n : Nat) : Part :=
  if n < 9 then tapeOwner n else if n < 15 then .dispatch else .daemon

private theorem legacyBeforeTick (merge : OpaqueMerge.State) (n : Nat) (early : n < 15) :
    ComposedStep Original (legacyTape merge n) {} (legacyTapeOwner n) (legacyTapeEvent n) none
      (legacyTape merge (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact initialEdges merge 0 (by decide)
  · exact initialEdges merge 1 (by decide)
  · exact initialEdges merge 2 (by decide)
  · exact initialEdges merge 3 (by decide)
  · exact initialEdges merge 4 (by decide)
  · exact initialEdges merge 5 (by decide)
  · exact initialEdges merge 6 (by decide)
  · exact initialEdges merge 7 (by decide)
  · exact initialEdges merge 8 (by decide)
  · exact initialEdges merge 9 (by decide)
  · exact ⟨(completeEmptyCut merge).1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(completeEmptyCut merge).2.1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(completeEmptyCut merge).2.2, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨legacyInstallEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨legacyCheckEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · omega

private theorem legacyTailTicks (merge : OpaqueMerge.State) (n : Nat) (later : 15 ≤ n) :
    ComposedStep Original (legacyTape merge n) {} (legacyTapeOwner n) (legacyTapeEvent n) none
      (legacyTape merge (n + 1)) {} := by
  have atN : ¬ n < 15 := by omega
  have atNext : ¬ n + 1 < 15 := by omega
  have notEarly : ¬ n < 9 := by omega
  have next : n + 1 - 15 = (n - 15) + 1 := by omega
  have ⟨config, quiet, gap, unattached⟩ := legacyClockConditions merge (n - 15)
  have valid : ComposedStep Original (legacyClockTail merge (n - 15)) {} .daemon (.fleet .tick) none
      (legacyClockTail merge (n - 15 + 1)) {} :=
    ⟨clockEdge _ config quiet gap unattached, rfl, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩
  simpa only [legacyTape, legacyTapeOwner, legacyTapeEvent, atN, atNext, notEarly, ite_false, next] using valid

private def legacyRun (merge : OpaqueMerge.State) : Runner Original where
  state := legacyTape merge
  event := legacyTapeEvent
  owner := legacyTapeOwner
  sender := fun _ => {}
  senderEvent := fun _ => none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    by_cases before : n < 15
    · exact legacyBeforeTick merge n before
    · exact legacyTailTicks merge n (Nat.le_of_not_gt before)

private theorem exactInstalledLegacy (merge : OpaqueMerge.State) :
    LegacyDeciderOwns (legacyRun merge) 15 key (some 14) := by
  let r := legacyRun merge
  have concluded : CutoverConclusion r 13 0 1 .a2 .a1 false :=
    ⟨rfl, Or.inl rfl, rfl, rfl, emptyCutCovered merge, rfl, rfl, rfl, rfl, rfl,
      fun id held => (noEmptyCutPendingGrant merge id held).elim⟩
  refine ⟨_, slot, rfl, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, 13, by decide,
    1, .a2, .a1, false, ⟨concluded, rfl, rfl⟩, by decide, by decide, ?_⟩
  intro k installed known
  have point : k = 14 ∨ k = 15 := by omega
  rcases point with rfl | rfl <;> exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl⟩

/-- The same actual A2 start and covered A1 cutover precede the exact work-7
source. The old reader makes the original delivery trigger executable, but
the new trigger excludes the duty that Dispatch opened under A1. -/
theorem postCASWorkSevenIsLegacy (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, r.event 13 = .drain (.finishSwitch 0 1 .a1) ∧ r.event 14 = legacyCheck ∧
      FirstExecutable r 15 key legacyWork ∧ (world (r.state 15)).currentArchitect key 3 ∧
      LegacyDutySource r 15 key legacyWork := by
  let r := legacyRun merge
  refine ⟨r, rfl, rfl, ?_, ⟨rfl, rfl⟩,
    ⟨14, by decide, ⟨key, 0, 1, none⟩, rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, rfl⟩, rfl, exactInstalledLegacy merge⟩⟩
  refine ⟨⟨⟨_, rfl, rfl, rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩,
    ⟨slot, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩, ?_⟩
  · rintro ⟨_, _, unregistered, _⟩
    cases unregistered
  · intro m before present
    obtain ⟨_, missing, _⟩ := present.1
    rcases m with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | m <;>
      first | cases missing | omega

/-- A proper legacy installation does not retroactively own a source
opened before its CAS. The original late-before-install trace is excluded
from this new source classification, not from native responsibility. -/
theorem preCASWorkDoesNotUseLegacySource (merge : OpaqueMerge.State) :
    ¬ LegacyDutySource (execution merge) 16 key duty := by
  rintro ⟨source, before, debt, _, _, absent, stored, _, _, owns⟩
  have exactSource : source = 10 := by
    rcases source with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | rfl | (cases stored <;> contradiction) | (cases absent <;> contradiction) | omega
  subst source
  obtain ⟨row, res, _, _, _, _, _, _, _, m, _, epoch, old, target, abort, installed, beforeSource, _⟩ := owns
  obtain ⟨_, label, _⟩ := installed.1
  rcases label with label | ⟨_, label⟩ <;> cases abort <;>
    rcases m with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | m <;> first | cases label | omega

#print axioms postCASWorkSevenIsLegacy
#print axioms preCASWorkDoesNotUseLegacySource

private def legacyFenceAgain (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyInstalled merge
  let f := NativeDrain.reflect s.fleet 0 legacyRow .a1 2
  let d := s.native.drain.setControl 0 {phase := .draining .a1 .a2, epoch := 2}
  let debts := Original.afterNativeDutyDrain s 0 f (.fence 0 .a2)
  {s with fleet := f, native := {s.native with drain := d, dutyDrain := debts}}

private theorem legacyFenceAgainEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyInstalled merge) .dispatch (.drain (.fence 0 .a2)) (legacyFenceAgain merge) :=
  .drain _ rfl (.fence _ _ 0 legacyRow .a1 .a2 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def legacyDrainingRow : Issue := {legacyRow with modeEpoch := 2}

private def legacyDrainingCheck (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyFenceAgain merge
  let f := NativeDuties.recordCheck s.fleet key legacyDrainingRow subject (some .holds) 7
  let d := s.native.duties.markSource (.check subject) key 7
  {s with fleet := f, native := {s.native with duties := d, choice := s.native.captureChoice s.fleet f}}

private theorem legacyDrainingCheckEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyFenceAgain merge) .dispatch legacyCheck (legacyDrainingCheck merge) :=
  .duties _ trivial (.check _ _ _ key subject (some .holds) 7 legacyDrainingRow rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl⟩) (by intro i h; cases h)

private theorem noGrantAfterLegacyCheck (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (legacyDrainingCheck merge).fleet 0 id := by
  rintro ⟨res, held, exactId, _, _, _, unanswered, _⟩
  change res ∈ [slot] at held
  have same := List.mem_singleton.mp held
  subst res
  change 3 = id at exactId
  subst id
  cases unanswered

private theorem legacyReturnCoverage (merge : OpaqueMerge.State) (generation : Nat) :
    (legacyDrainingCheck merge).native.drain.coveredAtSwitch (legacyDrainingCheck merge).fleet 0 generation := by
  let s := completedEmptyCut merge
  have noHandover := NativeDrain.State.handoverGrantsNoneHeld s.native.drain s.fleet 0 .a1 1
    (noEmptyCutPendingGrant merge)
  have rows : ((legacyDrainingCheck merge).native.drain.rows 0) = s.native.drain.rows 0 := by
    change ((s.native.drain.handoverGrants s.fleet 0 .a1 1).rows 0) = _
    rw [noHandover]
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ _ (noGrantAfterLegacyCheck merge)
  intro addr effect stored
  change ((legacyDrainingCheck merge).native.drain.rows 0).effects addr = some effect at stored
  change ∃ d, ((legacyDrainingCheck merge).native.drain.rows 0).dispositions addr = some d
  rw [rows] at stored ⊢
  have found := (sameCoveredRows merge addr).symm.trans
    ((emptyAndLiveEffects merge addr).symm.trans stored)
  rcases effectsOnlyThree merge addr effect found with rfl | rfl | rfl <;> exact ⟨.completed, rfl⟩

private def legacyDrainingCheckedRow : Issue :=
  {legacyDrainingRow with closeBasis := {basis with results := put basis.results subject (some .holds)}}

private def legacyAbortAgain (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyDrainingCheck merge
  let f := NativeDrain.reflect s.fleet 0 legacyDrainingCheckedRow .a1 3
  let d := (s.native.drain.handoverGrants s.fleet 0 .a1 3).setControl 0 {phase := .active .a1, epoch := 3}
  let debts := Original.afterNativeDutyDrain s 0 f (.abortSwitch 0 2)
  {s with fleet := f, native := {s.native with drain := d, dutyDrain := debts}}

private theorem legacyAbortAgainEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyDrainingCheck merge) .dispatch (.drain (.abortSwitch 0 2)) (legacyAbortAgain merge) := by
  have cover : (legacyDrainingCheck merge).native.dutyDrain.covered (legacyDrainingCheck merge).fleet 0 .a1 1 := trivial
  exact .drain _ rfl (.abortSwitch _ _ 0 legacyDrainingCheckedRow .a1 .a2 2 rfl (by intro h; cases h) rfl rfl rfl
    (legacyReturnCoverage merge 3)) (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr cover))

/-- The old decider can open a new source during its own drain and then
abort back to A1. This does not meet the active-A1 trigger exclusion at
the check cut, and the drain is not the A2-origin late-duty cut. -/
theorem legacyOriginDrainCanOpenThenReturn (merge : OpaqueMerge.State) :
    ∃ installed fenced cut restored,
      RuleRunner.Step Original (completedEmptyCut merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) installed ∧
      RuleRunner.Step Original installed .dispatch (.drain (.fence 0 .a2)) fenced ∧
      RuleRunner.Step Original fenced .dispatch legacyCheck cut ∧
      DutyExecutable cut key legacyWork ∧ (world cut).currentArchitect key 3 ∧
      ((cut.native.drain.ledger cut.fleet 0).phase = .draining .a1 .a2) ∧
      (∀ old, ¬ DutyDrainAt cut 0 old) ∧
      RuleRunner.Step Original cut .dispatch (.drain (.abortSwitch 0 2)) restored ∧
      (restored.native.drain.ledger restored.fleet 0).phase = .active .a1 ∧
      DutyOpen restored key legacyWork ∧ DutyClock restored legacyWork = DutyClock cut legacyWork ∧
      (world restored).currentArchitect key 3 ∧ ¬ ActiveDeliveryReader restored key 3 := by
  refine ⟨legacyInstalled merge, legacyFenceAgain merge, legacyDrainingCheck merge, legacyAbortAgain merge,
    legacyInstallEdge merge, legacyFenceAgainEdge merge, legacyDrainingCheckEdge merge, ?_,
    ⟨rfl, rfl⟩, rfl, ?_, legacyAbortAgainEdge merge, rfl, ⟨_, rfl, rfl, rfl⟩, rfl, ⟨rfl, rfl⟩, ?_⟩
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩,
      ⟨slot, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨_, _, unregistered, _⟩
    cases unregistered
  · rintro _ ⟨_, _, phase⟩
    cases phase
  · rintro (unconfigured | ⟨⟨_, _, _, _, notA1, _⟩, _⟩)
    · cases unconfigured
    · cases notA1

#print axioms legacyOriginDrainCanOpenThenReturn

private def legacyFinishAgain (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyDrainingCheck merge
  let f := NativeDrain.reflect s.fleet 0 legacyDrainingCheckedRow .a2 2
  let d := (s.native.drain.handoverGrants s.fleet 0 .a2 2).setControl 0 {phase := .active .a2, epoch := 2}
  let debts := Original.afterNativeDutyDrain s 0 f (.finishSwitch 0 2 .a2)
  {s with fleet := f, native := {s.native with drain := d, dutyDrain := debts}}

private theorem legacyFinishAgainEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyDrainingCheck merge) .dispatch (.drain (.finishSwitch 0 2 .a2)) (legacyFinishAgain merge) :=
  .drain _ rfl (.finishSwitch _ _ 0 legacyDrainingCheckedRow .a1 .a2 2 rfl (by intro h; cases h) rfl rfl rfl
    (legacyReturnCoverage merge 2)) (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr trivial))

private def returnedRow : Issue := {legacyDrainingCheckedRow with stepless := true}

private def retiredAfterLegacy (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyFinishAgain merge
  {s with fleet := NativeTiming.retireOlder s.fleet 3 incumbent}

private theorem retireAfterLegacyEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyFinishAgain merge) .daemon (.retireOlder 3) (retiredAfterLegacy merge) := by
  let s := legacyFinishAgain merge
  have stampEq : (s.native.drain.rows 0).effects start = some ⟨3, .start, .a2, 0⟩ := by
    let d := (legacyDrainingCheck merge).native.drain
    let f := (legacyDrainingCheck merge).fleet
    have second := NativeDrain.State.handoverGrantsNoneHeld d f 0 .a2 2 (noGrantAfterLegacyCheck merge)
    change ((d.handoverGrants f 0 .a2 2).rows 0).effects start = _
    rw [second]
    let earlier := completedEmptyCut merge
    have first := NativeDrain.State.handoverGrantsNoneHeld earlier.native.drain earlier.fleet 0 .a1 1
      (noEmptyCutPendingGrant merge)
    change (((earlier.native.drain.handoverGrants earlier.fleet 0 .a1 1).rows 0).effects start) = _
    rw [first]
    rfl
  exact .retireOlder s 3 incumbent returnedRow rfl rfl (Or.inr
    ⟨rfl, rfl, ⟨returnedRow, rfl, rfl, rfl, rfl, rfl⟩, ⟨key, .architect, 1⟩, 0, rfl, rfl, rfl,
      stampEq, by change 0 < 2; decide⟩) (by decide)

private theorem architectOwedAfterLegacy (merge : OpaqueMerge.State) :
    ArchitectOwed (retiredAfterLegacy merge) key := by
  refine ⟨⟨returnedRow, slot, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl, ?_, Or.inr ⟨_, rfl⟩⟩,
    ?_, ⟨returnedRow, rfl, rfl, rfl, rfl, rfl⟩⟩
  · rintro ⟨_, _, absent, _⟩
    cases absent
  · rintro ⟨id, a, found, _, _, phase⟩
    by_cases same : id = 3
    · subst id
      have exactAttempt : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj found
      subst a
      rcases phase with running | pending <;> contradiction
    · change put (put (put (fun _ => none) 3 (some (⟨key, .architect, .pending⟩ : Attempt)))
        3 (some ⟨key, .architect, .running⟩)) 3 (some ⟨key, .architect, .ended⟩) id = some a at found
      simp [put, same] at found

private def reverseSettled (merge : OpaqueMerge.State) (abort : Bool) :=
  if abort then tick (legacyAbortAgain merge) else retiredAfterLegacy merge

private def reverseTail (merge : OpaqueMerge.State) (abort : Bool) : Nat → RuleRunner.State
  | 0 => reverseSettled merge abort
  | n + 1 => tick (reverseTail merge abort n)

private theorem reverseTick (merge : OpaqueMerge.State) (abort : Bool) (n : Nat) :
    (reverseTail merge abort n).native.limits = some {} ∧ (reverseTail merge abort n).native.pendingInput = none ∧
    (reverseTail merge abort n).gap = none ∧ (reverseTail merge abort n).modeIssue = none := by
  induction n with
  | zero => cases abort <;> exact ⟨rfl, rfl, rfl, rfl⟩
  | succ n same => exact same

private def reverseTape (merge : OpaqueMerge.State) (abort : Bool) (n : Nat) : RuleRunner.State :=
  match n with
  | 15 => legacyFenceAgain merge
  | 16 => legacyDrainingCheck merge
  | 17 => if abort then legacyAbortAgain merge else legacyFinishAgain merge
  | _ => if n < 15 then legacyTape merge n else reverseTail merge abort (n - 18)

private def reverseEvent (abort : Bool) (n : Nat) : RuleRunner.Event :=
  match n with
  | 14 => .drain (.fence 0 .a2)
  | 15 => legacyCheck
  | 16 => if abort then .drain (.abortSwitch 0 2) else .drain (.finishSwitch 0 2 .a2)
  | 17 => if abort then .fleet .tick else .retireOlder 3
  | _ => if n < 14 then legacyTapeEvent n else .fleet .tick

private def reverseOwner (n : Nat) : Part :=
  if n < 14 then legacyTapeOwner n else if n < 17 then .dispatch else .daemon

private theorem reversePrefix (merge : OpaqueMerge.State) (abort : Bool) (n : Nat) (early : n < 18) :
    ComposedStep Original (reverseTape merge abort n) {} (reverseOwner n) (reverseEvent abort n) none
      (reverseTape merge abort (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact legacyBeforeTick merge 0 (by decide)
  · exact legacyBeforeTick merge 1 (by decide)
  · exact legacyBeforeTick merge 2 (by decide)
  · exact legacyBeforeTick merge 3 (by decide)
  · exact legacyBeforeTick merge 4 (by decide)
  · exact legacyBeforeTick merge 5 (by decide)
  · exact legacyBeforeTick merge 6 (by decide)
  · exact legacyBeforeTick merge 7 (by decide)
  · exact legacyBeforeTick merge 8 (by decide)
  · exact legacyBeforeTick merge 9 (by decide)
  · exact legacyBeforeTick merge 10 (by decide)
  · exact legacyBeforeTick merge 11 (by decide)
  · exact legacyBeforeTick merge 12 (by decide)
  · exact legacyBeforeTick merge 13 (by decide)
  · exact ⟨legacyFenceAgainEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨legacyDrainingCheckEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · cases abort
    · exact ⟨legacyFinishAgainEdge merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨legacyAbortAgainEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · cases abort
    · exact ⟨retireAfterLegacyEdge merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨clockEdge _ (limits := {}) rfl rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩
  · omega

private theorem reverseAfterPrefix (merge : OpaqueMerge.State) (abort : Bool) (n : Nat) (late : 18 ≤ n) :
    ComposedStep Original (reverseTape merge abort n) {} (reverseOwner n) (reverseEvent abort n) none
      (reverseTape merge abort (n + 1)) {} := by
  have atN : reverseTape merge abort n = reverseTail merge abort (n - 18) := by
    unfold reverseTape
    split <;> first | omega | rw [ite_eq_right (by omega)]
  have atNext : reverseTape merge abort (n + 1) = reverseTail merge abort (n + 1 - 18) := by
    unfold reverseTape
    split <;> first | omega | rw [ite_eq_right (by omega)]
  have label : reverseEvent abort n = .fleet .tick := by
    unfold reverseEvent
    split <;> first | omega | rw [ite_eq_right (by omega)]
  have actor : reverseOwner n = .daemon := by
    simp [reverseOwner, show ¬ n < 14 by omega, show ¬ n < 17 by omega]
  have next : n + 1 - 18 = n - 18 + 1 := by omega
  have ⟨config, quiet, gap, untracked⟩ := reverseTick merge abort (n - 18)
  rw [atN, atNext, label, actor, next]
  exact ⟨clockEdge _ config quiet gap untracked, rfl,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

private def reverseRun (merge : OpaqueMerge.State) (abort : Bool) : Runner Original where
  state := reverseTape merge abort
  event := reverseEvent abort
  owner := reverseOwner
  sender := fun _ => {}
  senderEvent := fun _ => none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    by_cases early : n < 18
    · exact reversePrefix merge abort n early
    · exact reverseAfterPrefix merge abort n (Nat.le_of_not_gt early)

private theorem reverseCAS (merge : OpaqueMerge.State) (abort : Bool) :
    CutoverConclusion (reverseRun merge abort) 16 0 2 .a1 .a2 abort := by
  cases abort
  · exact ⟨rfl, Or.inl rfl, rfl, rfl, legacyReturnCoverage merge 2, rfl, rfl, rfl, rfl, rfl,
      fun id held => (noGrantAfterLegacyCheck merge id held).elim⟩
  · exact ⟨rfl, Or.inl rfl, rfl, rfl, legacyReturnCoverage merge 3, rfl, rfl, rfl, rfl, rfl,
      fun id held => (noGrantAfterLegacyCheck merge id held).elim⟩

private theorem reverseNativeSettlement (merge : OpaqueMerge.State) (b : Boundary) :
    InstalledNativeDutySettlement (reverseRun merge false) b 17 key legacyWork 2 slot clock := by
  refine ⟨18, by decide, ?_, Or.inl ⟨(architectOwedAfterLegacy merge).2.2,
    Or.inr (Or.inl (architectOwedAfterLegacy merge))⟩⟩
  intro t start finish
  have atCut : t = 17 ∨ t = 18 := by omega
  rcases atCut with rfl | rfl <;>
    exact ⟨⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl⟩, ⟨_, rfl, rfl, rfl⟩, rfl⟩

private theorem reverseLateExit (merge : OpaqueMerge.State) (b : Boundary) (abort : Bool) :
    LateDutyCutover (reverseRun merge abort) b 16 key legacyWork := by
  have installed : let generation := if abort then 3 else 2
      CutoverRunAt ((reverseRun merge abort).state 17) key generation slot := by
    cases abort <;> exact ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩
  refine ⟨1, 14, 15, 16, slot, clock, abort, .a1, .a2, by decide, by decide, by decide,
    ⟨rfl, rfl, Or.inl rfl⟩, ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, ?_, rfl, rfl, rfl,
    ?_, ?_, reverseCAS merge abort, installed, ?_, ?_, ?_⟩
  · rintro ⟨_, absent, _⟩
    cases absent
  · intro t start finish
    have atCut : t = 15 ∨ t = 16 := by omega
    rcases atCut with rfl | rfl <;>
      exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl, rfl, rfl, rfl⟩
  · intro t start finish
    have atCut : t = 16 ∨ t = 17 := by omega
    cases abort <;> rcases atCut with rfl | rfl <;> exact ⟨⟨_, rfl, rfl, rfl⟩, rfl⟩
  · cases abort <;> rfl
  · cases abort <;> rfl
  · cases abort
    · exact reverseNativeSettlement merge b
    · exact ⟨_, rfl, rfl, rfl, rfl⟩

/-- Both actual conclusions of the same A1-origin drain settle its late
source. Native finish must then retire the old architect before retry is owed. -/
theorem reverseSwitchSettlesExactLateSource (merge : OpaqueMerge.State) (b : Boundary) (abort : Bool) :
    ∃ r : Runner Original, FirstExecutable r 16 key legacyWork ∧
      (world (r.state 16)).currentArchitect key 3 ∧ LateDutyCutover r b 16 key legacyWork ∧
      (abort = false → r.event 17 = .retireOlder 3 ∧ ArchitectOwed (r.state 18) key) := by
  refine ⟨reverseRun merge abort, ⟨?_, ?_⟩, ⟨rfl, rfl⟩, reverseLateExit merge b abort, ?_⟩
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩,
      ⟨slot, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨_, _, missing, _⟩
    cases missing
  · intro t early executable
    obtain ⟨_, absent, _⟩ := executable.1
    rcases t with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | t <;>
      first | cases absent | omega
  · rintro rfl
    exact ⟨rfl, architectOwedAfterLegacy merge⟩

/-- A real native installation and owed retry in epoch two cannot
settle the same duty as though it belonged to epoch one. -/
theorem reverseFinishDoesNotSettleOlderGeneration (merge : OpaqueMerge.State) (b : Boundary) :
    ¬ InstalledNativeDutySettlement (reverseRun merge false) b 17 key legacyWork 1 slot clock := by
  rintro ⟨n, after, lineage, _⟩
  have epoch := (lineage 17 (Nat.le_refl _) after).1.2.2
  change 2 = 1 at epoch
  cases epoch

#print axioms reverseSwitchSettlesExactLateSource
#print axioms reverseFinishDoesNotSettleOlderGeneration

end
end Engine.V7.Contracts.Proofs.R9ADelivery
