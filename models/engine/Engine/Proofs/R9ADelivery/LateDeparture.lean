import Engine.DeparturePrefix
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.FairContinuation.Script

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
  refine ⟨0, 9, 10, 15, slot, clock, false, by decide, by decide, by decide, ⟨rfl, rfl, .a1, Or.inl rfl⟩,
    ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, ?_, rfl, rfl, rfl, ?_, ?_,
    coveredLegacyFinish merge, ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl, ⟨_, rfl, rfl, rfl, rfl⟩⟩
  · rintro ⟨_, absent, _⟩
    cases absent
  · intro k lower upper
    have point : k = 10 ∨ k = 11 ∨ k = 12 ∨ k = 13 ∨ k = 14 ∨ k = 15 := by omega
    rcases point with rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, ⟨rfl, .a1, rfl⟩, rfl, rfl, rfl⟩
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
    let s := late merge
    let t := complete s grant
    let u := complete t start
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 grant)) t ∧
    RuleRunner.Step Original t .dispatch (.drain (.complete 0 start)) u ∧
    RuleRunner.Step Original u .dispatch (.drain (.complete 0 exec)) (settleLive merge) := by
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
  exact ⟨g, a, x⟩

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

private theorem cannotRetireAtSameRun {s t : RuleRunner.State} {id : Nat}
    {a : Attempt} {x : Issue}
    (attempt : (world s).daemon.attempts id = some a)
    (issue : (world s).dispatch.issues a.key.issue = some x) (same : a.key = x.key a.key.issue) :
    ¬ RuleRunner.Step Original s .daemon (.retireOlder id) t := by
  intro edge
  obtain ⟨_, other, row, found, current, older, _, _⟩ := edge.retireOlderEffect
  have aEq := Option.some.inj (found.symm.trans attempt)
  subst other
  have rowEq := Option.some.inj (current.symm.trans issue)
  subst row
  exact (Nat.ne_of_lt older) (congrArg EscalationKey.epoch same)

/-- Actual abort to A2 retains the unread duty and an incumbent stamped at
epoch zero. The issue has gone to mode epoch two but not to a new run:
the incumbent blocks allocation and is neither an active reader nor a
candidate for the older-run retirement handler. -/
theorem abortWithStaleIncumbentBlocksNativeResume (merge : OpaqueMerge.State) :
    ∃ before settled after,
      RuleRunner.Step Original (fenced merge) .dispatch (.duties (.check key subject (some .holds) 4)) before ∧
      RuleRunner.Path Original before settled ∧
      RuleRunner.Step Original settled .dispatch (.drain (.abortSwitch 0 1)) after ∧
      DutyOpen after key duty ∧ DutyClock after duty = DutyClock before duty ∧
      (world after).currentArchitect key 3 ∧ ¬ ActiveDeliveryReader after key 3 ∧
      ¬ ArchitectOwed after key ∧ (∀ next, ¬ RuleRunner.Step Original after .daemon (.retireOlder 3) next) := by
  let s := abortLive merge
  have incumbent : (world s).currentArchitect key 3 := ⟨rfl, rfl⟩
  have ⟨g, a, x⟩ := completeLiveEffects merge
  refine ⟨late merge, settleLive merge, s, lateEdge merge, .next (.next (.next .initial g) a) x,
    abortLiveEdge merge, ⟨_, rfl, rfl, rfl⟩, rfl, incumbent, ?_, ?_, ?_⟩
  · rintro (unconfigured | ⟨_, stamped | unrecorded⟩)
    · cases unconfigured
    · change (s.native.drain.rows 0).effects start = some ⟨3, .start, .a2, 2⟩ at stamped
      cases (abortKeepsStartStamp merge).symm.trans stamped
    · cases unrecorded.1
  · intro owed
    exact owed.2.1 ⟨3, ⟨key, .architect, .running⟩, incumbent.2, rfl, rfl, Or.inl rfl⟩
  · intro next
    exact cannotRetireAtSameRun (a := ⟨key, .architect, .running⟩)
      (x := {checkedRow with modeEpoch := 2}) incumbent.2 rfl rfl

#print axioms abortWithStaleIncumbentBlocksNativeResume

private abbrev nudgeLabel : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 4)))

private def nudged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := tick (abortLive merge)
  let f := NativeTiming.mapDaemon s.fleet fun d => {d with nudged := put d.nudged 4 (some s.fleet.now)}
  {s with fleet := f, native := s.native.captureFleet s.fleet nudgeLabel f}

private theorem nudgeEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (tick (abortLive merge)) .daemon (.fleet nudgeLabel) (nudged merge) := by
  let s := tick (abortLive merge)
  let f := (nudged merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon nudgeLabel f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 4 1 ⟨key, 0, 1⟩ 3 rfl rfl (Nat.le_refl 1) rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s nudgeLabel f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet s (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private abbrev grantRef : RuleRunner.RequestRef := .grant 3
private theorem grantIsNotWork (id : Nat) : grantRef ≠ .work id := by intro h; cases h
private def offeredGrant : RuleRunner.SenderState := {offered := put (fun _ => none) grantRef (some ())}
private def arrivedGrant : RuleRunner.SenderState := {offeredGrant with arrived := put (fun _ => none) grantRef (some ())}
private def receivedGrant : RuleRunner.SenderState := {
  arrivedGrant with
    reply := put arrivedGrant.reply grantRef (some (.grant (.committed ⟨0, 2⟩)))
    offered := put arrivedGrant.offered grantRef none
    arrived := put arrivedGrant.arrived grantRef none
    expired := put arrivedGrant.expired grantRef none }

private def abortPrefixState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 12 => complete (late merge) grant
  | 13 => complete (complete (late merge) grant) start
  | 14 => settleLive merge
  | 15 => abortLive merge
  | 16 => tick (abortLive merge)
  | n => if n ≤ 11 then tape merge n else nudged merge

private def abortPrefixEvent : Nat → RuleRunner.Event
  | 11 => .drain (.complete 0 grant)
  | 12 => .drain (.complete 0 start)
  | 13 => .drain (.complete 0 exec)
  | 14 => .drain (.abortSwitch 0 1)
  | 15 => .fleet .tick
  | 16 => .fleet nudgeLabel
  | 17 => .sender (.offer grantRef)
  | 18 => .sender (.arrive grantRef)
  | 19 => .sender (.receive grantRef)
  | n => tapeEvent n

private def abortPrefixOwner : Nat → Part
  | 11 | 12 | 13 | 14 | 17 => .dispatch
  | 15 | 16 | 18 | 19 => .daemon
  | n => tapeOwner n

private def abortPrefixSender : Nat → RuleRunner.SenderState
  | 18 => offeredGrant
  | 19 => arrivedGrant
  | n => if 20 ≤ n then receivedGrant else {}

private def abortPrefixSenderEvent : Nat → Option RuleRunner.SenderAction
  | 17 => some (.offer grantRef)
  | 18 => some (.arrive grantRef)
  | 19 => some (.receive grantRef)
  | _ => none

private theorem abortPrefixEdges (merge : OpaqueMerge.State) (n : Nat) (within : n < 20) :
    ComposedStep Original (abortPrefixState merge n) (abortPrefixSender n) (abortPrefixOwner n)
      (abortPrefixEvent n) (abortPrefixSenderEvent n) (abortPrefixState merge (n + 1)) (abortPrefixSender (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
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
  · exact initialEdges merge 10 (by decide)
  · exact ⟨(completeLiveEffects merge).1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(completeLiveEffects merge).2.1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(completeLiveEffects merge).2.2, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨abortLiveEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨clockEdge (abortLive merge) (limits := {}) rfl rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨nudgeEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · refine ⟨rfl, ⟨rfl, .offer {} grantRef grantIsNotWork ?_ ?_ rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    · intro h; cases h
    · intro h; cases h
  · exact ⟨rfl, ⟨rfl, .arrive offeredGrant grantRef grantIsNotWork rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
  · refine ⟨rfl, ⟨rfl, .receive arrivedGrant grantRef (.grant (.committed ⟨0, 2⟩))
      grantIsNotWork ?_ rfl rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    intro h; cases h
  · omega

/-- The finite prefix ends with the repeated nudge and transport selectors
disabled by their own durable receipts, not by suppressing fair actions. -/
def staleAbortPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 20 where
  state := abortPrefixState merge
  sender := abortPrefixSender
  owner := abortPrefixOwner
  event := abortPrefixEvent
  senderEvent := abortPrefixSenderEvent
  valid := abortPrefixEdges merge

#print axioms staleAbortPrefix

private theorem tickDrainKeepsRows (d : NativeDrain.State) (f t : TimedFleet.State) :
    d.afterFleet f .tick t = d := by
  have rows : (d.afterFleet f .tick t).rows = d.rows := by
    funext i
    let r := d.rows i
    have effects : (fun a => (NativeDrain.captureQueue d f t .tick i a).orElse (fun _ => r.effects a)) =
        r.effects := by
      funext a
      obtain ⟨kind, id⟩ := a
      cases kind <;> rfl
    have receipts : (fun a => if NativeDrain.captureCommit f t .tick i a then
        (r.effects a).map OpaqueModeDrain.Effect.epoch else r.receipts a) = r.receipts := by
      funext a
      obtain ⟨kind, id⟩ := a
      cases kind <;> rfl
    change {r with effects := _, receipts := _} = r
    rw [effects, receipts]
  cases d
  exact congrArg (NativeDrain.State.mk _) rows

private theorem tickNativeStable (s : RuleRunner.State)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩)
    (noRelease : s.native.pendingRelease = none) :
    (tick s).native = s.native := by
  have meters : NativeTiming.meters s.fleet s.native.spent (s.fleet.now + 1) = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    cases found : (world s).daemon.attempts id with
    | none => change s.fleet.fleet.engine.world.daemon.attempts id = none at found; simp [found]
    | some a =>
      obtain ⟨key, role, phase⟩ := a
      cases role <;> cases phase <;> first
      | exact (noWorker id key found).elim
      | change s.fleet.fleet.engine.world.daemon.attempts id = some _ at found; simp [found]
  simp [tick, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet,
    tickDrainKeepsRows, NativeDuties.State.captureFleet, NativeChoice.observesFleet, noRelease, meters]
  generalize s.native = native at noRelease ⊢
  cases native
  simp_all

private def clockSample (s : RuleRunner.State) (n : Nat) : RuleRunner.State :=
  {s with fleet := {s.fleet with now := n + 1}}

private theorem idleClockEdge (base : RuleRunner.State) (n : Nat) {limits : Limits}
    (configured : base.native.limits = some limits)
    (noWorker : ∀ id key, (world base).daemon.attempts id ≠ some ⟨key, .worker, .running⟩)
    (noRelease : base.native.pendingRelease = none) (quiet : base.native.pendingInput = none)
    (gap : base.gap = none) (mode : base.modeIssue = none) :
    RuleRunner.Step Original (clockSample base n) .daemon (.fleet .tick) (clockSample base (n + 1)) := by
  let s := clockSample base n
  have step := clockEdge s configured quiet gap mode
  have nEq := tickNativeStable s noWorker noRelease
  have same : tick s = clockSample base (n + 1) := by
    change ({s with fleet := {s.fleet with now := s.fleet.now + 1}, native := (tick s).native} :
      RuleRunner.State) = clockSample base (n + 1)
    rw [nEq]
    rfl
  rwa [same] at step

private def staleAbortSample (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State := clockSample (nudged merge) n

private theorem nudgedHasNoWorker (merge : OpaqueMerge.State) (id : Nat) (other : EscalationKey) :
    (world (nudged merge)).daemon.attempts id ≠ some ⟨other, .worker, .running⟩ := by
  intro found
  by_cases same : id = 3
  · subst id
    change some (⟨key, .architect, .running⟩ : Attempt) = some ⟨other, .worker, .running⟩ at found
    cases found
  · change put (put (fun _ => none) 3 (some (⟨key, .architect, .pending⟩ : Attempt)))
      3 (some ⟨key, .architect, .running⟩) id = some ⟨other, .worker, .running⟩ at found
    simp [put, same] at found

private theorem tailStep (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (staleAbortSample merge n) .daemon (.fleet .tick) (staleAbortSample merge (n + 1)) :=
  idleClockEdge (nudged merge) n (limits := {}) rfl (nudgedHasNoWorker merge) rfl rfl rfl rfl

/-- After all the genuinely enabled one-shot services, the clock keeps
running without changing the issue, duty, incumbent, or transport state. -/
def staleAbortTail (merge : OpaqueMerge.State) : Runner Original where
  state := staleAbortSample merge
  owner _ := .daemon
  event _ := .fleet .tick
  sender _ := receivedGrant
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact ⟨tailStep merge n, rfl, Or.inr (Or.inl trivial)⟩

theorem staleAbortJoinState (merge : OpaqueMerge.State) :
    (staleAbortTail merge).state 0 = (staleAbortPrefix merge).state 20 := by
  change clockSample (nudged merge) 0 = nudged merge
  have ticked : (nudged merge).fleet.now = 1 := rfl
  generalize nudged merge = s at ticked ⊢
  change {s with fleet := {s.fleet with now := 1}} = s
  rw [← ticked]
  rfl

def staleAbortRun (merge : OpaqueMerge.State) : Runner Original :=
  (staleAbortPrefix merge).join (staleAbortTail merge) rfl (staleAbortJoinState merge) rfl

theorem abortTailOldStartStamp (merge : OpaqueMerge.State) (n : Nat) :
    (((staleAbortTail merge).state n).native.drain.rows 0).effects (.start, 3) = some ⟨3, .start, .a2, 0⟩ :=
  abortKeepsStartStamp merge

#print axioms staleAbortTail
#print axioms staleAbortRun
#print axioms abortTailOldStartStamp

private theorem abortAtPrefix (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 20) :
    (staleAbortRun merge).state n = abortPrefixState merge n :=
  ((staleAbortPrefix merge).joinBefore (staleAbortTail merge) rfl (staleAbortJoinState merge) rfl).1 n early |>.1

private theorem abortLabelBefore (merge : OpaqueMerge.State) (n : Nat) (early : n < 20) :
    (staleAbortRun merge).event n = abortPrefixEvent n :=
  ((staleAbortPrefix merge).joinBefore (staleAbortTail merge) rfl (staleAbortJoinState merge) rfl).2 n early |>.2.1

private theorem abortEventAfter (merge : OpaqueMerge.State) (n : Nat) (late : 20 ≤ n) :
    (staleAbortRun merge).event n = .fleet .tick := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le late
  exact (staleAbortPrefix merge).joinEventAtTail (staleAbortTail merge) rfl (staleAbortJoinState merge) rfl k

private theorem abortStateAfter (merge : OpaqueMerge.State) (n : Nat) (late : 20 ≤ n) :
    (staleAbortRun merge).state n = staleAbortSample merge (n - 20) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le late
  have same : 20 + k - 20 = k := by omega
  rw [same]
  exact (staleAbortPrefix merge).joinStateAtTail (staleAbortTail merge) rfl (staleAbortJoinState merge) rfl k

private theorem firstAtAbortCheck (merge : OpaqueMerge.State) :
    FirstExecutable (staleAbortRun merge) 11 key duty := by
  have same (n : Nat) (early : n ≤ 11) :
      (staleAbortRun merge).state n = (execution merge).state n := by
    rw [abortAtPrefix merge n (by omega)]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
  obtain ⟨ready, first⟩ := firstAtLateCheck merge
  refine ⟨?_, ?_⟩
  · rwa [same 11 (by decide)]
  · intro m earlier
    rw [same m (by omega)]
    exact first m earlier

private theorem disableAtAbort (merge : OpaqueMerge.State) :
    ¬ ActiveDeliveryReader ((staleAbortRun merge).state 15) key 3 := by
  rw [abortAtPrefix merge 15 (by decide)]
  rintro (unconfigured | ⟨_, stamped | absent⟩)
  · cases unconfigured
  · change (((abortLive merge).native.drain.rows 0).effects start) = some ⟨3, .start, .a2, 2⟩ at stamped
    cases (abortKeepsStartStamp merge).symm.trans stamped
  · cases absent.1

private theorem noAbortReadLabel (merge : OpaqueMerge.State) (n attempt : Nat) :
    (staleAbortRun merge).event n ≠ .dutyInput duty.native attempt := by
  by_cases early : n < 20
  · rw [abortLabelBefore merge n early]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | (intro h; cases h) | omega
  · rw [abortEventAfter merge n (by omega)]
    intro h
    cases h

private theorem noAbortRecordLabel (merge : OpaqueMerge.State) (n old : Nat)
    (record : NativeDutyDrain.Disposition) : (staleAbortRun merge).event n ≠ .dutyDrain key.issue old duty.native record := by
  by_cases early : n < 20
  · rw [abortLabelBefore merge n early]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | (intro h; cases h) | omega
  · rw [abortEventAfter merge n (by omega)]
    intro h
    cases h

private theorem onlyAbortConclusion (merge : OpaqueMerge.State) {n old : Nat} {aborted : Bool}
    (concludes : CutoverConclusion (staleAbortRun merge) n key.issue (old + 1) .a2 .a1 aborted) :
    aborted = true ∧ n = 14 := by
  obtain ⟨_, taken, _⟩ := concludes
  cases aborted <;> by_cases early : n < 20
  all_goals
    rcases taken with taken | ⟨_, taken⟩
    all_goals try (rw [abortLabelBefore merge n early] at taken)
    all_goals try (rw [abortEventAfter merge n (by omega)] at taken; cases taken)
    all_goals
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | exact ⟨rfl, rfl⟩ | cases taken | omega

private theorem abortKeepsOpenReader (merge : OpaqueMerge.State) (n : Nat) (later : 11 ≤ n) :
    DutyOpen ((staleAbortRun merge).state n) key duty ∧
      (world ((staleAbortRun merge).state n)).currentArchitect key 3 ∧
      ¬ IssueReplaced (staleAbortRun merge) n key := by
  suffices h : DutyOpen ((staleAbortRun merge).state n) key duty ∧
      (world ((staleAbortRun merge).state n)).currentArchitect key 3 ∧
      ∃ row, (world ((staleAbortRun merge).state n)).dispatch.issues 0 = some row ∧
        row.key 0 = key ∧ row.closed = none ∧ row.stopped = none by
    obtain ⟨openDuty, reader, row, found, same, closed, stopped⟩ := h
    refine ⟨openDuty, reader, ?_⟩
    rintro ⟨other, stored, exit⟩
    have eq := Option.some.inj (stored.symm.trans found)
    subst other
    rcases exit with close | ⟨_, stop, _⟩ | replaced
    · cases closed.symm.trans close
    · cases stopped.symm.trans stop
    · exact replaced same.symm
  by_cases early : n < 20
  · rw [abortAtPrefix merge n (by omega)]
    have cut : n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 := by omega
    rcases cut with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact ⟨⟨_, rfl, rfl, rfl⟩, ⟨rfl, rfl⟩, _, rfl, rfl, rfl, rfl⟩
  · rw [abortStateAfter merge n (by omega)]
    exact ⟨⟨_, rfl, rfl, rfl⟩, ⟨rfl, rfl⟩, _, rfl, rfl, rfl, rfl⟩

private theorem abortNoOutcome (merge : OpaqueMerge.State) (input : InputTrace) {first : Nat} (later : 11 ≤ first) :
    ¬ DeliveryOutcome (staleAbortRun merge) (project (staleAbortRun merge) input) first key duty := by
  let r := staleAbortRun merge
  have noRead (m attempt : Nat) : ¬ ReadDuty r (project r input) m duty key attempt :=
    fun read => noAbortReadLabel merge m attempt read.2.2.1
  rintro (⟨h, _, a, read, _⟩ | ⟨m, after, receipt | replaced | closed⟩)
  · exact noRead h a read.1
  · obtain ⟨attempt, _, read⟩ := receipt
    exact noRead m attempt read.1
  · exact (abortKeepsOpenReader merge m (Nat.le_trans later after)).2.2 replaced
  · exact closed (abortKeepsOpenReader merge m (Nat.le_trans later after)).1

private theorem abortNoDisposition (merge : OpaqueMerge.State) (n : Nat) :
    ¬ DutyModeDisposition (staleAbortRun merge) n key duty := by
  rintro ⟨old, _, _, m, _, _, _, record, taken, _⟩
  exact noAbortRecordLabel merge m old record taken

private theorem abortNoResume (merge : OpaqueMerge.State) (input : InputTrace) :
    ¬ ResumedNativeDelivery (staleAbortRun merge) (project (staleAbortRun merge) input) 15 key duty := by
  rintro ⟨_, outcome | ⟨id, reader, active, _⟩ | ⟨old, fence, _, disposed⟩ | owed | ⟨ask, waiting, _⟩⟩
  · exact abortNoOutcome merge input (by decide) outcome
  · have same : 3 = id := Option.some.inj reader.1
    subst id
    exact disableAtAbort merge active
  · exact abortNoDisposition merge 15 ⟨old, fence, disposed⟩
  · exact owed.2.1 ⟨3, ⟨key, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩
  · obtain ⟨_, _, _, absent, _⟩ := waiting
    cases absent

/-- On this composed abort tape the new cutover arm cannot use the abort as
delivery: its installed A2 execution never regains a responsible reader. -/
theorem staleAbortRefutesLiveDelivery (merge : OpaqueMerge.State) (input : InputTrace) :
    ¬ LiveDelivery (staleAbortRun merge) (project (staleAbortRun merge) input) := by
  intro guaranteed
  have current : (world ((staleAbortRun merge).state 11)).currentArchitect key 3 := ⟨rfl, rfl⟩
  rcases guaranteed 11 key duty 3 (firstAtAbortCheck merge) current with outcome | departed | disposed | late
  · exact abortNoOutcome merge input (by decide) outcome
  · obtain ⟨m, after, _, gone, _⟩ := departed
    exact gone (abortKeepsOpenReader merge (m + 1) (by omega)).2.1
  · exact abortNoDisposition merge 11 disposed
  · obtain ⟨old, fence, source, settled, res, debt, aborted, _, _, _, _, _, _, _, _, _, _, _, concludes, _, _, _, exit⟩ := late
    obtain ⟨rfl, rfl⟩ := onlyAbortConclusion merge concludes
    exact abortNoResume merge input exit

#print axioms staleAbortRefutesLiveDelivery

private inductive AbortFixtureLabel : Part → RuleRunner.Event → Option RuleRunner.SenderAction → Prop where
  | create : AbortFixtureLabel .dispatch (.fleet (.base (.engine (.engine (.create 0))))) none
  | eligible verdict : AbortFixtureLabel .dispatch (.eligibility verdict) none
  | reserve : AbortFixtureLabel .daemon (.fleet (.base (.admission (.reserve 3)))) none
  | grant : AbortFixtureLabel .dispatch (.fleet (.base (.admission (.reply 3)))) none
  | start : AbortFixtureLabel .daemon (.fleet (.start key 3)) none
  | send : AbortFixtureLabel .daemon (.fleet (.send 3)) none
  | ready : AbortFixtureLabel .daemon (.ingress (.ready 3)) none
  | connect : AbortFixtureLabel .daemon (.acceptReady 3) none
  | basis : AbortFixtureLabel .dispatch (.fleet (.base (.engine (.engine (.basisRecorded 0))))) none
  | fence : AbortFixtureLabel .dispatch (.drain (.fence 0 .a1)) none
  | check : AbortFixtureLabel .dispatch (.duties (.check key subject (some .holds) 4)) none
  | complete addr : AbortFixtureLabel .dispatch (.drain (.complete 0 addr)) none
  | abort : AbortFixtureLabel .dispatch (.drain (.abortSwitch 0 1)) none
  | tick : AbortFixtureLabel .daemon (.fleet .tick) none
  | nudge : AbortFixtureLabel .daemon (.fleet nudgeLabel) none
  | offer : AbortFixtureLabel .dispatch (.sender (.offer grantRef)) (some (.offer grantRef))
  | arrive : AbortFixtureLabel .daemon (.sender (.arrive grantRef)) (some (.arrive grantRef))
  | receive : AbortFixtureLabel .daemon (.sender (.receive grantRef)) (some (.receive grantRef))

private theorem abortFixtureLabel (merge : OpaqueMerge.State) (n : Nat) :
    let r := staleAbortRun merge
    AbortFixtureLabel (r.owner n) (r.event n) (r.senderEvent n) := by
  let p := staleAbortPrefix merge
  let t := staleAbortTail merge
  let agrees := staleAbortJoinState merge
  change AbortFixtureLabel ((p.join t rfl agrees rfl).owner n) ((p.join t rfl agrees rfl).event n)
    ((p.join t rfl agrees rfl).senderEvent n)
  by_cases early : n < 20
  · obtain ⟨owner, event, sender⟩ := (p.joinBefore t rfl agrees rfl).2 n early
    rw [owner, event, sender]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    · exact .create
    · exact .eligible _
    · exact .reserve
    · exact .grant
    · exact .start
    · exact .send
    · exact .ready
    · exact .connect
    · exact .basis
    · exact .fence
    · exact .check
    · exact .complete _
    · exact .complete _
    · exact .complete _
    · exact .abort
    · exact .tick
    · exact .nudge
    · exact .offer
    · exact .arrive
    · exact .receive
    · omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinOwnerAtTail t rfl agrees rfl k, p.joinEventAtTail t rfl agrees rfl k, p.joinSenderEventAtTail t rfl agrees rfl k]
    exact .tick

private def entryForAbort : RuleRunner.Event → Option Input
  | .fleet (.base (.engine (.engine (.create id)))) => some (.dispatch (.base (.engine (.engine (.create id)))))
  | .ingress (.ready id) => some (.ready id)
  | .sender (.arrive req) => some (.senderAccepted req)
  | e => nativeInputAt e

private structure AbortBoundaryFacts (p : Part) (event : RuleRunner.Event)
    (tag : Option RuleRunner.SenderAction) : Prop where
  nativeRead : ∀ i, nativeInputAt event = some i → entryForAbort event = some i
  nativeWrite : ∀ i, i.isNativeIntake → entryForAbort event = some i → nativeInputAt event = some i
  ready : ∀ id, entryForAbort event = some (.ready id) ↔ event = .ingress (.ready id)
  noStop : ∀ stop, entryForAbort event ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  connects : ∀ id, timedEvent event = some (.connected id) → event = .acceptReady id
  noAsk : ∀ id, timedEvent event ≠ some (.base (.engine (.engine (.answerAsk id))))
  noBegin : ∀ id, timedEvent event ≠ some (.beginRelease id)
  noEnd : ∀ id, entryForAbort event ≠ some (.releaseEnd id) ∧ event ≠ .releaseEndInput id
  noLoss : ∀ id, event ≠ .request (.lose id)
  noDisconnect : event ≠ .gap .disconnect
  notAgent : p ≠ .agent
  arrive : ∀ ref, tag = some (.arrive ref) → entryForAbort event = some (.senderAccepted ref)
  arriveOnly : ∀ ref, entryForAbort event = some (.senderAccepted ref) → tag = some (.arrive ref)
  noReplyLoss : ∀ ref, tag ≠ some (.lose ref)
  noSilence : ∀ ref, tag ≠ some (.silence ref)
  notController : p ≠ .controller
  dispatchRecorded : ∀ e, p = .dispatch → timedEvent event = some e → DispatchCommand e →
    entryForAbort event = some (.dispatch e)

private theorem abortFixtureBoundary {p event tag} (label : AbortFixtureLabel p event tag) :
    AbortBoundaryFacts p event tag := by
  cases label <;> constructor <;>
    simp [entryForAbort, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
      RuleRunner.EligibilityVerdict.event, DispatchCommand, NativeDuties.Event.timedEvent]
  all_goals intro i native equal; cases equal; cases native

private theorem abortReadyAtSix (merge : OpaqueMerge.State) {n id : Nat}
    (label : (staleAbortRun merge).event n = .ingress (.ready id)) : n = 6 ∧ id = 3 := by
  by_cases early : n < 20
  · rw [abortLabelBefore merge n early] at label
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | (cases label; exact ⟨rfl, rfl⟩) | omega
  · rw [abortEventAfter merge n (by omega)] at label
    cases label

private theorem abortConnectAtSeven (merge : OpaqueMerge.State) {n id : Nat}
    (label : (staleAbortRun merge).event n = .acceptReady id) : n = 7 ∧ id = 3 := by
  by_cases early : n < 20
  · rw [abortLabelBefore merge n early] at label
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | (cases label; exact ⟨rfl, rfl⟩) | omega
  · rw [abortEventAfter merge n (by omega)] at label
    cases label

private theorem abortArriveAtEighteen (merge : OpaqueMerge.State) {n : Nat} {req : RuleRunner.RequestRef}
    (label : (staleAbortRun merge).senderEvent n = some (.arrive req)) : n = 18 ∧ req = grantRef := by
  let p := staleAbortPrefix merge
  let t := staleAbortTail merge
  let agrees := staleAbortJoinState merge
  change (p.join t rfl agrees rfl).senderEvent n = _ at label
  by_cases early : n < 20
  · rw [((p.joinBefore t rfl agrees rfl).2 n early).2.2] at label
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | (cases label; exact ⟨rfl, rfl⟩) | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [p.joinSenderEventAtTail t rfl agrees rfl k] at label
    cases label

def staleAbortInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript (fun n => entryForAbort ((staleAbortRun merge).event n)) (fun _ => true) {}

theorem staleAbortBoots (merge : OpaqueMerge.State) : Boots (staleAbortRun merge) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro c h; cases h
  · intro c h; cases h

theorem staleAbortInputFits (merge : OpaqueMerge.State) :
    CausalInputs (staleAbortRun merge) (staleAbortInputs merge) := by
  let r := staleAbortRun merge
  let input := staleAbortInputs merge
  have atEntry (n : Nat) : input.at n = entryForAbort (r.event n) := by simp [input, staleAbortInputs, r]
  have fact (n : Nat) := abortFixtureBoundary (abortFixtureLabel merge n)
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (by intro _ _ _ _; rfl),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, rfl⟩, ?_, ?_, ?_⟩
  · intro n entry seen; rw [atEntry]; exact (fact n).nativeRead entry seen
  · intro n entry typed seen; rw [atEntry] at seen; exact (fact n).nativeWrite entry typed seen
  · intro n id; rw [atEntry]; exact (fact n).ready id
  · intro n stop; rw [atEntry]; exact ⟨fun h => ((fact n).noStop stop).1 h |>.elim,
      fun h => ((fact n).noStop stop).2 h |>.elim⟩
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := abortConnectAtSeven merge ((fact n).connects id seen)
    exact ⟨6, by decide, rfl⟩
  · intro n ask seen; exact ((fact n).noAsk ask seen).elim
  · intro n id taken; exact ((fact n).noBegin id taken).elim
  · intro n id; rw [atEntry]; exact ⟨fun h => ((fact n).noEnd id).1 h |>.elim,
      fun h => ((fact n).noEnd id).2 h |>.elim⟩
  · intro n id lost; exact ((fact n).noLoss id lost).elim
  · intro n disconnect; exact ((fact n).noDisconnect disconnect).elim
  · intro n _ _ byAgent _; exact ((fact n).notAgent byAgent).elim
  · intro n req seen; rw [atEntry]; exact (fact n).arrive req seen
  · intro n req seen; exact ((fact n).noReplyLoss req seen).elim
  · intro n req seen; exact ((fact n).noSilence req seen).elim
  · intro n _ byController _; exact ((fact n).notController byController).elim
  · intro n e owner seen tagged; rw [atEntry]; exact (fact n).dispatchRecorded e owner seen tagged
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := abortReadyAtSix merge seen
    exact ⟨5, by decide, key, rfl, rfl, rfl⟩
  · intro n stop seen; exact ((fact n).noStop stop).2 seen |>.elim
  · intro n req seen
    rw [atEntry] at seen
    obtain ⟨rfl, rfl⟩ := abortArriveAtEighteen merge ((fact n).arriveOnly req seen)
    refine ⟨18, Nat.le_refl _, ?_⟩
    intro h
    cases h

theorem staleAbortPrefixCarriesRelease (merge : OpaqueMerge.State) : (staleAbortPrefix merge).ReleaseCarry := by
  intro n early episode active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | cases active | omega

#print axioms staleAbortInputs
#print axioms staleAbortBoots
#print axioms staleAbortInputFits
#print axioms staleAbortPrefixCarriesRelease

end
end Engine.V7.Contracts.Proofs.R9ADelivery
