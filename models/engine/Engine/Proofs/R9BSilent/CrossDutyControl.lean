import Engine.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private abbrev key : EscalationKey := ⟨0, 0⟩
private abbrev duty : OwedRecord := ⟨key, 0, 1⟩
private abbrev subject : CheckSubject := ⟨0, 2⟩
private abbrev fallback : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev nudgeLabel : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 4)))

private def twoDuties (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := R9.dutyDepartureState merge 10
  let row := ((world s).dispatch.issues 0).getD fallback
  let f := NativeDuties.recordCheck s.fleet key row subject none 5
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.check subject) key 5
    choice := s.native.captureChoice s.fleet f } }

private theorem addDuty (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (R9.dutyDepartureState merge 10) .dispatch (.duties (.check key subject none 5))
      (twoDuties merge) := by
  let s := R9.dutyDepartureState merge 10
  let row := ((world s).dispatch.issues 0).getD fallback
  exact .duties _ trivial (.check _ _ _ key subject none 5 row rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl⟩)
    (by intro _ absent; cases absent)

private def readFirst (s : RuleRunner.State) : RuleRunner.State :=
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 4, 3) (some key) }
  { s with native := s.native.captureDutyInput next s.native.finalization (.work 4) 3 s.fleet.now }

private theorem readFirstEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (twoDuties merge) .daemon (.dutyInput (.work 4) 3) (readFirst (twoDuties merge)) := by
  let s := twoDuties merge
  let row := ((world s).dispatch.issues 0).getD fallback
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 4, 3) (some key) }
  have move : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery (.work 4) 3)
      next s.fleet s.native.finalization :=
    .delivery _ _ _ _ _ key ⟨duty, rfl, rfl, rfl⟩ ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, trivial⟩
  refine .dutyInput s (.deliver move) (by intro _ absent; cases absent) (Or.inr ?_)
  intro other found _
  have same : key = other := Option.some.inj found
  subst other
  exact Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩

private def tick (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem tickEdge (s : RuleRunner.State) (config : s.native.limits = some ({} : Limits))
    (quiet : s.native.pendingInput = none) (untracked : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (tick s) := by
  have mode : s.keepsMode (tick s).fleet := by intro _ absent; rw [unattached] at absent; cases absent
  have permit : Original.permitsNativeFleet s .tick (tick s).fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, config, RuleRunner.Rules.allowsNormal, quiet]
  have drain : Original.permitsDrainFleet s .tick (tick s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [config]
    refine ⟨fun _ row known => ⟨row, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode mode)
    untracked trivial (Or.inl rfl) permit drain

private def ready (merge : OpaqueMerge.State) : RuleRunner.State := tick (readFirst (twoDuties merge))

private def nudgedFirst (s : RuleRunner.State) : RuleRunner.State :=
  let f := NativeTiming.mapDaemon s.fleet fun daemon => { daemon with nudged := put daemon.nudged 4 (some s.fleet.now) }
  { s with fleet := f, native := s.native.captureFleet s.fleet nudgeLabel f }

private theorem nudgeFirstEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (ready merge) .daemon (.fleet nudgeLabel) (nudgedFirst (ready merge)) := by
  let s := ready merge
  let row := ((world s).dispatch.issues 0).getD fallback
  let t := (nudgedFirst s).fleet
  have actual : TimedFleet.Step s.fleet .daemon nudgeLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 4 s.fleet.now duty 3 rfl rfl (Nat.le_refl 1) rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s nudgeLabel t := by
    refine ⟨fun _ row known => ⟨row, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have noInherited : ¬ s.pendingInheritedWorkerNudge 4 := by
    rintro ⟨_, _, _, missing, _⟩
    cases missing
  exact .fleet s (.native actual) (by intro _ absent; cases absent) rfl trivial (Or.inl rfl)
    ⟨trivial, ⟨duty, 3, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩,
      ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩, rfl, noInherited, trivial⟩ drain

private def qualified (merge : OpaqueMerge.State) : RuleRunner.State := tick (nudgedFirst (ready merge))
private def removed (s : RuleRunner.State) : RuleRunner.State :=
  { s with fleet := { s.fleet with fleet := s.fleet.afterFailure 3 ⟨key, .architect, s.fleet.now⟩ .endedWithoutAct } }

private theorem replaceFirstEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (qualified merge) .daemon (.replaceSilent 4 3) (removed (qualified merge)) := by
  let s := qualified merge
  let row := ((world s).dispatch.issues 0).getD fallback
  have noWait : ¬ (world s).openPersonWait key := by rintro ⟨_, _, absent, _⟩; cases absent
  have noInherited : ¬ s.pendingInheritedWorkerNudge 4 := by
    rintro ⟨_, _, _, missing, _⟩
    cases missing
  exact .replaceSilent _ 4 3 duty {} 1 rfl rfl rfl ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ rfl
    noWait (Or.inl ⟨0, rfl, rfl, show max 1 0 + 1 ≤ 2 by decide⟩) rfl
    (Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩) noInherited

private theorem bootedPrefix (merge : OpaqueMerge.State) (n : Nat) (bound : n ≤ 10) :
    RuleRunner.Path Original (R9.dutyDepartureState merge 0) (R9.dutyDepartureState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n prior => exact .next (prior (by omega)) (R9.dutyDeparturePrefixEdge merge n (by omega)).1

/-- Another authorized due duty can retire the exact native reader before
this due duty has ever been nudged. Both queries remain distinct durable rows. -/
theorem replacementForOtherDutyKeepsOpenSilenceDebt (merge : OpaqueMerge.State) :
    ∃ before after : RuleRunner.State,
      RuleRunner.Path Original (R9.dutyDepartureState merge 0) before ∧
      NativeSilentArchitect before key 3 ∧
      (world before).dispatch.obligations 5 = some duty ∧ (world before).dispatch.decided 5 = none ∧
      duty.deadline ≤ (timed before).now ∧
      RuleRunner.Step Original before .daemon (.replaceSilent 4 3) after ∧
      (world after).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ ∧
      DutyOpen after key (.work 5) ∧
      (world before).daemon.nudged 5 = none ∧ (world after).daemon.nudged 5 = none ∧
      (fleet after).occupied = (fleet before).occupied := by
  let s := qualified merge
  let row := ((world s).dispatch.issues 0).getD fallback
  have start := bootedPrefix merge 10 (by decide)
  have two : RuleRunner.Path Original (R9.dutyDepartureState merge 0) (twoDuties merge) := .next start (addDuty merge)
  have read : RuleRunner.Path Original (R9.dutyDepartureState merge 0) (readFirst (twoDuties merge)) :=
    .next two (readFirstEdge merge)
  have elapsed : RuleRunner.Path Original (R9.dutyDepartureState merge 0) (ready merge) :=
    .next read (tickEdge _ rfl rfl rfl rfl)
  have nudge : RuleRunner.Path Original (R9.dutyDepartureState merge 0) (nudgedFirst (ready merge)) :=
    .next elapsed (nudgeFirstEdge merge)
  have before : RuleRunner.Path Original (R9.dutyDepartureState merge 0) s :=
    .next nudge (tickEdge _ rfl rfl rfl rfl)
  refine ⟨s, removed s, before, ⟨⟨rfl, rfl⟩, ⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩,
    rfl, rfl, (show 1 ≤ 2 by decide), replaceFirstEdge merge, ?_, ⟨duty, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  change put (world s).daemon.attempts 3 (some (⟨key, .architect, .ended⟩ : Attempt)) 3 = _
  simp [put]

#print axioms replacementForOtherDutyKeepsOpenSilenceDebt

/-- Factoring reader currency does not change the delivery departure.
In particular it still requires the queried duty to have stayed unread. -/
theorem deliveryDepartureUnchanged {rules : Rules} (r : Runner rules) (b : Boundary) (n m : Nat)
    (key : EscalationKey) (duty : DutyId) (attempt : SessionId) :
    DepartedDutyAt r b n m key duty attempt ↔
      (world (r.state m)).currentArchitect key attempt ∧
      ¬ (world (r.state (m+1))).currentArchitect key attempt ∧
      (∀ h, n ≤ h → h ≤ m → ¬ ReadDuty r b h duty key attempt) ∧
      DutyOpen (r.state (m+1)) key duty ∧ DutyClock (r.state (m+1)) duty = DutyClock (r.state n) duty ∧
      (ArchitectOwed (r.state (m+1)) key ∨
        (∃ fresh, fresh ≠ attempt ∧ (world (r.state (m+1))).currentArchitect key fresh) ∨
        ∃ ask, RegisteredWait (r.state (m+1)) key ask ∧
          (world (r.state (m+1))).dispatch.personAnswers ask = none ∧
          (fleet (r.state (m+1))).hasAdmittedSlot key ∧ WaitDeliveryDebt r b (m+1) key duty) := by
  simp only [DepartedDutyAt, ReaderDepartsAt, and_assoc]

/-- This exact edge satisfies the new departure observation for duty 5.
It does not count as an other-duty departure for duty 4 itself. -/
theorem competingReplacementMatchesDeparture (merge : OpaqueMerge.State) :
    ∃ before after : RuleRunner.State,
      RuleRunner.Path Original (R9.dutyDepartureState merge 0) before ∧
      RuleRunner.Step Original before .daemon (.replaceSilent 4 3) after ∧
      ReaderDepartsAt before after key 3 ∧
      SilenceDepartureAction (.replaceSilent 4 3) 5 3 ∧
      ¬ SilenceDepartureAction (.replaceSilent 4 3) 4 3 ∧
      DutyOpen after key (.work 5) ∧
      (world after).daemon.nudged 5 = (world before).daemon.nudged 5 := by
  obtain ⟨before, after, prefix, reader, _, _, _, step, ended, openAfter, noBefore, noAfter, _⟩ :=
    replacementForOtherDutyKeepsOpenSilenceDebt merge
  refine ⟨before, after, prefix, step, ⟨reader.1, ?_⟩, Or.inr (Or.inr ⟨4, by decide, rfl⟩), ?_,
    openAfter, noAfter.trans noBefore.symm⟩
  · intro still
    have wrong := ended.symm.trans still.2
    cases wrong
  · rintro (ordinary | failure | ⟨other, different, labelled⟩)
    · cases ordinary
    · cases failure
    · cases labelled
      exact different rfl

#print axioms deliveryDepartureUnchanged
#print axioms competingReplacementMatchesDeparture

end Engine.V7.Contracts.Proofs.R9BSilent
