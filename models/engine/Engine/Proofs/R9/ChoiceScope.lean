import Engine.Proofs.R9.ChoiceHistory

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def IdleSame (s t : TimedFleet.State) : Prop :=
  ∀ key, NativeChoice.idleScope s key ↔ NativeChoice.idleScope t key

private def editIssue (f : TimedFleet.State) (issue : Nat) (row : Issue) : TimedFleet.State :=
  let w := NativeDrain.world f
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world := { w with
    dispatch := { w.dispatch with issues := put w.dispatch.issues issue (some row) } } } } }

private theorem idleMetadataEdit (f : TimedFleet.State) (issue : Nat) (before after : Issue)
    (known : (NativeDrain.world f).dispatch.issues issue = some before) (same : after.row = before.row) :
    IdleSame f (editIssue f issue after) := by
  let t := editIssue f issue after
  have forward i x (found : (NativeDrain.world f).dispatch.issues i = some x) :
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.row = x.row := by
    by_cases scope : i = issue
    · subst i
      have equals := Option.some.inj (known.symm.trans found)
      subst x
      exact ⟨after, by simp [t, editIssue, put], same⟩
    · exact ⟨x, by simpa [t, editIssue, put, scope] using found, rfl⟩
  have backward i y (found : (NativeDrain.world t).dispatch.issues i = some y) :
      ∃ x, (NativeDrain.world f).dispatch.issues i = some x ∧ x.row = y.row := by
    by_cases scope : i = issue
    · subst i
      have equals : after = y := Option.some.inj (by simpa [t, editIssue, put] using found)
      subst y
      exact ⟨before, known, same.symm⟩
    · exact ⟨y, by simpa [t, editIssue, put, scope] using found, rfl⟩
  have forwardCurrent key (current : f.current key) : t.current key := by
    obtain ⟨x, found, keyed, active⟩ := current
    obtain ⟨y, stored, operational⟩ := forward key.issue x found
    exact ⟨y, stored, by simpa [Issue.key, operational] using keyed,
      by simpa [Issue.active, operational] using active⟩
  have backwardCurrent key (current : t.current key) : f.current key := by
    obtain ⟨y, found, keyed, active⟩ := current
    obtain ⟨x, stored, operational⟩ := backward key.issue y found
    exact ⟨x, stored, by simpa [Issue.key, operational] using keyed,
      by simpa [Issue.active, operational] using active⟩
  have forwardParent (key : ParentDutyKey) (parent : key.current (NativeDrain.world f)) :
      key.current (NativeDrain.world t) := by
    obtain ⟨linked, p, c, pStored, cStored, pKey, cKey, pLive, slots⟩ := parent
    obtain ⟨p', pNew, pRow⟩ := forward _ p pStored
    obtain ⟨c', cNew, cRow⟩ := forward _ c cStored
    exact ⟨linked, p', c', pNew, cNew, by simpa [Issue.key, pRow] using pKey,
      by simpa [Issue.key, cRow] using cKey, by simpa [Issue.active, pRow] using pLive, slots⟩
  have backwardParent (key : ParentDutyKey) (parent : key.current (NativeDrain.world t)) :
      key.current (NativeDrain.world f) := by
    obtain ⟨linked, p, c, pStored, cStored, pKey, cKey, pLive, slots⟩ := parent
    obtain ⟨p', pNew, pRow⟩ := backward _ p pStored
    obtain ⟨c', cNew, cRow⟩ := backward _ c cStored
    exact ⟨linked, p', c', pNew, cNew, by simpa [Issue.key, pRow] using pKey,
      by simpa [Issue.key, cRow] using cKey, by simpa [Issue.active, pRow] using pLive, slots⟩
  intro key
  constructor
  · rintro ⟨live, admitted, waits, terminal, duties⟩
    refine ⟨forwardCurrent key live, admitted, waits, terminal, ?_⟩
    intro duty opened
    apply duties duty
    cases duty with
    | work id => exact opened
    | refusal id => exact opened
    | parent id => exact ⟨opened.1, backwardParent id opened.2.1, opened.2.2⟩
  · rintro ⟨live, admitted, waits, terminal, duties⟩
    refine ⟨backwardCurrent key live, admitted, waits, terminal, ?_⟩
    intro duty opened
    apply duties duty
    cases duty with
    | work id => exact opened
    | refusal id => exact opened
    | parent id => exact ⟨opened.1, forwardParent id opened.2.1, opened.2.2⟩

/-- A native fence, finish or abort rewrites only the issue's mode
metadata, not the conditions that made the reader idle. -/
theorem nativeReflectKeepsIdleScope (f : TimedFleet.State) (issue : Nat) (row : Issue)
    (mode : OpaqueModeDrain.Mode) (epoch : Nat)
    (known : (NativeDrain.world f).dispatch.issues issue = some row) :
    ∀ key, NativeChoice.idleScope f key ↔ NativeChoice.idleScope (NativeDrain.reflect f issue row mode epoch) key :=
  idleMetadataEdit f issue row { row with modeEpoch := epoch, stepless := decide (mode = .a2) } known rfl

private def ReadyBack (s t : TimedFleet.State) : Prop :=
  ∀ key, NativeChoice.ready t key → NativeChoice.ready s key

private theorem readyBackOfReader {s t : TimedFleet.State} (idle : IdleSame s t)
    (reader : ∀ key attempt, (NativeDrain.world t).currentArchitect key attempt →
      (NativeDrain.world s).currentArchitect key attempt) : ReadyBack s t := by
  intro key ⟨scope, attempt, active⟩
  exact ⟨(idle key).mpr scope, attempt, reader key attempt active⟩

private theorem readerBeforeNonRunningWrite {s t : TimedFleet.State} {id : Nat} {saved : Attempt}
    (authority : (NativeDrain.world t).daemon.architectAuthority = (NativeDrain.world s).daemon.architectAuthority)
    (attempts : (NativeDrain.world t).daemon.attempts = put (NativeDrain.world s).daemon.attempts id (some saved))
    (phase : saved.phase ≠ .running) :
    ∀ key attempt, (NativeDrain.world t).currentArchitect key attempt →
      (NativeDrain.world s).currentArchitect key attempt := by
  intro key attempt ⟨owns, running⟩
  rw [authority] at owns
  rw [attempts] at running
  by_cases equal : attempt = id
  · subst attempt
    have same : saved = ⟨key, .architect, .running⟩ := Option.some.inj (by simpa [put] using running)
    exact (phase (congrArg Attempt.phase same)).elim
  · exact ⟨owns, by simpa [put, equal] using running⟩

private theorem unobservedTimingFrame {s t : TimedFleet.State} {p event}
    (step : TimedFleet.Step s p event t) (unobserved : NativeChoice.observesFleet event = false) :
    IdleSame s t ∧ ReadyBack s t := by
  cases step <;> try exact ⟨fun _ => Iff.rfl, fun _ h => h⟩
  all_goals try solve | cases unobserved
  case base =>
    expose_names
    cases e <;> try solve | cases unobserved
    case engine e =>
      cases e <;> try solve | cases unobserved
      case engine e =>
        cases e <;> try solve | cases unobserved
        cases move
        cases ‹V7.Step _ _ _ _›
        cases ‹Move _ _ _ _›
        exact ⟨fun _ => Iff.rfl, fun _ h => h⟩
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    exact ⟨fun _ => Iff.rfl, readyBackOfReader (fun _ => Iff.rfl)
      (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h))⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    exact ⟨fun _ => Iff.rfl, readyBackOfReader (fun _ => Iff.rfl)
      (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h))⟩
  case send =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    exact ⟨fun _ => Iff.rfl, fun _ h => h⟩
  case timeout | runtimeRefused =>
    exact ⟨fun _ => Iff.rfl, readyBackOfReader (fun _ => Iff.rfl)
      (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h))⟩
  case retire =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    exact ⟨fun _ => Iff.rfl, readyBackOfReader (fun _ => Iff.rfl)
      (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h))⟩
  case beginRelease | finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    exact ⟨fun _ => Iff.rfl, fun _ h => h⟩

private def ChoiceTracksIdle (s : NativeChoice.State) (f : TimedFleet.State) : Prop :=
  (∀ key since, s.candidate key since → NativeChoice.idleScope f key) ∧
    ∀ key, NativeChoice.ready f key → ∃ since, s.candidate key since

private theorem unchangedTracksIdle {s : NativeChoice.State} {f t : TimedFleet.State}
    (previous : ChoiceTracksIdle s f) (idle : IdleSame f t) (ready : ReadyBack f t) :
    ChoiceTracksIdle s t :=
  ⟨fun key since has => (idle key).mp (previous.1 key since has),
    fun key holds => previous.2 key (ready key holds)⟩

private theorem capturedTracksIdle {s : NativeChoice.State} {f t : TimedFleet.State}
    (previous : ChoiceTracksIdle s f) : ChoiceTracksIdle (s.capture f t) t := by
  refine ⟨?_, ?_⟩
  · rintro key since (⟨_, idle⟩ | ⟨ready, _, _, _⟩)
    · exact idle
    · exact ready.1
  · intro key ready
    classical
    by_cases has : ∃ since, s.candidate key since
    · obtain ⟨since, found⟩ := has
      exact ⟨since, Or.inl ⟨found, ready.1⟩⟩
    · exact ⟨t.now, Or.inr ⟨ready, (fun old => has (previous.2 key old)), (fun since found => has ⟨since, found⟩), rfl⟩⟩

private theorem openingTracksIdle {s : NativeChoice.State} {f : TimedFleet.State}
    (key : EscalationKey) (owed since limit : Nat)
    (empty : (NativeDrain.world f).dispatch.obligations owed = none)
    (undecided : (NativeDrain.world f).dispatch.decided owed = none)
    (previous : ChoiceTracksIdle s f) :
    ChoiceTracksIdle (s.openChoice key owed) (NativeChoice.openOwed f key owed since limit) := by
  let t := NativeChoice.openOwed f key owed since limit
  have noneOthers (other : EscalationKey) (different : other ≠ key) (duty : NativeDuties.Duty) :
      NativeDuties.Open f other duty ↔ NativeDuties.Open t other duty := by
    cases duty with
    | parent id => rfl
    | refusal id => rfl
    | work id =>
      by_cases same : id = owed
      · subst id
        have absent : ¬ NativeDuties.Open f other (.work owed) := by
          rintro ⟨_, old, _, _⟩
          rw [empty] at old
          cases old
        have thisOnly : ¬ NativeDuties.Open t other (.work owed) := by
          rintro ⟨row, stored, belongs, _⟩
          have exactRow : (⟨key, since, since + limit⟩ : OwedRecord) = row := Option.some.inj
            (by simpa [t, NativeChoice.openOwed, NativeDuties.world, put] using stored)
          subst row
          exact different belongs.symm
        exact ⟨fun openOld => (absent openOld).elim, fun openNew => (thisOnly openNew).elim⟩
      · unfold NativeDuties.Open
        simp [t, NativeChoice.openOwed, NativeDuties.world, put, same]
  have idleOthers (other : EscalationKey) (different : other ≠ key) :
      NativeChoice.idleScope f other ↔ NativeChoice.idleScope t other := by
    constructor <;> rintro ⟨current, held, waits, terminal, duties⟩
    · exact ⟨current, held, waits, terminal, fun duty opened => duties duty ((noneOthers other different duty).mpr opened)⟩
    · exact ⟨current, held, waits, terminal, fun duty opened => duties duty ((noneOthers other different duty).mp opened)⟩
  have notIdle : ¬ NativeChoice.idleScope t key := by
    intro idle
    exact idle.2.2.2.2 (.work owed) ⟨⟨key, since, since + limit⟩,
      by simp [t, NativeChoice.openOwed, NativeDuties.world, put], rfl, undecided⟩
  refine ⟨?_, ?_⟩
  · rintro other clock ⟨different, old⟩
    exact (idleOthers other different).mp (previous.1 other clock old)
  · rintro other ⟨idle, reader, live⟩
    have different : other ≠ key := fun same => notIdle (same ▸ idle)
    obtain ⟨clock, found⟩ := previous.2 other ⟨(idleOthers other different).mpr idle, reader, live⟩
    exact ⟨clock, different, found⟩

private theorem fleetTracksIdle {s : RuleRunner.NativeState} {f t : TimedFleet.State} {p event limits}
    (configured : s.limits = some limits) (move : TimedFleet.Step f p event t)
    (previous : ChoiceTracksIdle s.choice f) :
    ChoiceTracksIdle (s.captureFleet f event t).choice t := by
  change ChoiceTracksIdle (if s.limits.isSome && NativeChoice.observesFleet event then s.choice.capture f t else s.choice) t
  cases observes : NativeChoice.observesFleet event with
  | false =>
    simp only [observes, Bool.and_false, Bool.false_eq_true, if_false]
    obtain ⟨idle, back⟩ := unobservedTimingFrame move observes
    exact unchangedTracksIdle previous idle back
  | true =>
    simpa [configured, observes] using capturedTracksIdle (t := t) previous

private theorem fleetObservationTracksIdle {s : RuleRunner.NativeState} {f t : TimedFleet.State} {event limits}
    (configured : s.limits = some limits) (move : AdmissionControls.DispatchObservation f event t)
    (previous : ChoiceTracksIdle s.choice f) :
    ChoiceTracksIdle (s.captureFleet f event t).choice t := by
  cases move <;> simpa [RuleRunner.NativeState.captureFleet, configured, NativeChoice.observesFleet]
    using capturedTracksIdle (t := t) previous

private theorem gapTracksIdle {s : RuleRunner.NativeState} {f t : GapControls.State} {p event limits}
    (configured : s.limits = some limits) (move : GapControls.Step .original f p event t)
    (previous : ChoiceTracksIdle s.choice f.fleet) :
    ChoiceTracksIdle (s.captureGap f.fleet event t.fleet).choice t.fleet := by
  unfold RuleRunner.NativeState.captureGap
  rw [configured]
  cases move <;> try exact previous
  case native f p e t actual online allowed => exact fleetTracksIdle configured actual previous
  case retire =>
    cases ‹TimedFleet.Step _ _ _ _›
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    exact unchangedTracksIdle previous (fun _ => Iff.rfl)
      (readyBackOfReader (fun _ => Iff.rfl) (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h)))

private theorem applyStopTracksIdle (s : NativeChoice.State) (f : TimedFleet.State) (stop : StopReceipt)
    (previous : ChoiceTracksIdle s f) : ChoiceTracksIdle s (NativeTiming.applyStop f stop) := by
  apply unchangedTracksIdle previous (fun _ => Iff.rfl)
  apply readyBackOfReader (fun _ => Iff.rfl)
  intro key attempt ⟨authority, running⟩
  cases found : (NativeDrain.world f).daemon.attempts attempt with
  | none =>
    change ((NativeDrain.world f).daemon.attempts attempt).map _ = some _ at running
    rw [found] at running
    cases running
  | some row =>
    rw [NativeTiming.applyStopExactly f stop attempt row found] at running
    split at running
    · cases congrArg Attempt.phase (Option.some.inj running)
    · exact ⟨authority, found.trans running⟩

#print axioms nativeReflectKeepsIdleScope

end Engine.V7.Contracts.Proofs.R9
