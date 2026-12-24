import Engine.Proofs.R9.ChoiceHistory
import Engine.Proofs.R9.WorkingChoice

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
      refine ⟨after, ?_, same⟩
      change put (NativeDrain.world f).dispatch.issues issue (some after) issue = some after
      simp [put]
    · refine ⟨x, ?_, rfl⟩
      change put (NativeDrain.world f).dispatch.issues issue (some after) i = some x
      rwa [put, ite_eq_right scope]
  have backward i y (found : (NativeDrain.world t).dispatch.issues i = some y) :
      ∃ x, (NativeDrain.world f).dispatch.issues i = some x ∧ x.row = y.row := by
    change put (NativeDrain.world f).dispatch.issues issue (some after) i = some y at found
    by_cases scope : i = issue
    · subst i
      have equals : after = y := Option.some.inj (by simpa [put] using found)
      subst y
      exact ⟨before, known, same.symm⟩
    · rw [put, ite_eq_right scope] at found
      exact ⟨y, found, rfl⟩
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
    obtain ⟨linked, p, c, pStored, cStored, pKey, cKey, pLive, slots, generation⟩ := parent
    obtain ⟨p', pNew, pRow⟩ := forward _ p pStored
    obtain ⟨c', cNew, cRow⟩ := forward _ c cStored
    exact ⟨linked, p', c', pNew, cNew, by simpa [Issue.key, pRow] using pKey,
      by simpa [Issue.key, cRow] using cKey, by simpa [Issue.active, pRow] using pLive, slots, generation⟩
  have backwardParent (key : ParentDutyKey) (parent : key.current (NativeDrain.world t)) :
      key.current (NativeDrain.world f) := by
    obtain ⟨linked, p, c, pStored, cStored, pKey, cKey, pLive, slots, generation⟩ := parent
    obtain ⟨p', pNew, pRow⟩ := backward _ p pStored
    obtain ⟨c', cNew, cRow⟩ := backward _ c cStored
    exact ⟨linked, p', c', pNew, cNew, by simpa [Issue.key, pRow] using pKey,
      by simpa [Issue.key, cRow] using cKey, by simpa [Issue.active, pRow] using pLive, slots, generation⟩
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
    cases e <;> try solve | cases unobserved | cases allowed
    case clock => cases move; exact ⟨fun _ => Iff.rfl, fun _ h => h⟩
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
          change (NativeDrain.world f).dispatch.obligations owed = some _ at old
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
    simp only [Bool.and_false, Bool.false_eq_true, ite_false]
    obtain ⟨idle, back⟩ := unobservedTimingFrame move observes
    exact unchangedTracksIdle previous idle back
  | true =>
    simpa [configured, observes] using capturedTracksIdle (t := t) previous

private theorem fleetObservationTracksIdle {s : RuleRunner.NativeState} {f t : TimedFleet.State} {event limits}
    (configured : s.limits = some limits) (move : AdmissionControls.DispatchObservation f event t)
    (previous : ChoiceTracksIdle s.choice f) :
    ChoiceTracksIdle (s.captureFleet f event t).choice t := by
  cases move <;> simp [RuleRunner.NativeState.captureFleet, configured, NativeChoice.observesFleet] <;>
    exact capturedTracksIdle previous

private theorem gapTracksIdle {s : RuleRunner.NativeState} {f t : GapControls.State} {p event limits}
    (configured : s.limits = some limits) (move : GapControls.Step .original f p event t)
    (previous : ChoiceTracksIdle s.choice f.fleet) :
    ChoiceTracksIdle (s.captureGap f.fleet event t.fleet).choice t.fleet := by
  unfold RuleRunner.NativeState.captureGap
  rw [configured]
  cases move <;> try exact previous
  case native => exact fleetTracksIdle configured (by assumption) previous
  case retire =>
    cases ‹TimedFleet.Step _ _ _ _›
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    exact unchangedTracksIdle previous (fun _ => Iff.rfl)
      (readyBackOfReader (fun _ => Iff.rfl) (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h)))

private theorem applyStopTracksIdle (s : NativeChoice.State) (f : TimedFleet.State) (stop : StopReceipt)
    (previous : ChoiceTracksIdle s f) : ChoiceTracksIdle s (NativeTiming.applyStop f stop) := by
  apply unchangedTracksIdle (t := NativeTiming.applyStop f stop) previous (fun _ => Iff.rfl)
  apply readyBackOfReader (s := f) (t := NativeTiming.applyStop f stop) (fun _ => Iff.rfl)
  intro key attempt ⟨authority, running⟩
  cases found : (NativeDrain.world f).daemon.attempts attempt with
  | none =>
    change ((NativeDrain.world f).daemon.attempts attempt).map _ = some _ at running
    rw [found] at running
    cases running
  | some row =>
    change (NativeTiming.applyStop f stop).fleet.engine.world.daemon.attempts attempt = _ at running
    rw [NativeTiming.applyStopExactly f stop attempt row found] at running
    split at running
    · cases congrArg Attempt.phase (Option.some.inj running)
    · exact ⟨authority, found.trans running⟩

private theorem metadataTracksIdle (native : NativeChoice.State) (f : TimedFleet.State)
    (issue : Nat) (before after : Issue)
    (known : (NativeDrain.world f).dispatch.issues issue = some before) (same : after.row = before.row)
    (previous : ChoiceTracksIdle native f) : ChoiceTracksIdle native (editIssue f issue after) := by
  have idle := idleMetadataEdit f issue before after known same
  exact unchangedTracksIdle previous idle (readyBackOfReader idle (fun _ _ h => h))

private theorem nativeReflectTracksIdle (native : NativeChoice.State) (f : TimedFleet.State)
    (issue : Nat) (row : Issue) (mode : OpaqueModeDrain.Mode) (epoch : Nat)
    (shown : (NativeDrain.world f).dispatch.issues issue = some row) (previous : ChoiceTracksIdle native f) :
    ChoiceTracksIdle native (NativeDrain.reflect f issue row mode epoch) :=
  metadataTracksIdle native f issue row { row with modeEpoch := epoch, stepless := decide (mode = .a2) } shown rfl previous

private theorem attachedReflectTracksIdle (native : NativeChoice.State) (f : TimedFleet.State)
    (issue : Nat) (old next : OpaqueModeDrain.State) (visible : RuleRunner.observeMode f issue old)
    (previous : ChoiceTracksIdle native f) : ChoiceTracksIdle native (RuleRunner.reflectMode f issue next) := by
  obtain ⟨row, found, _, _⟩ := visible
  change (NativeDrain.world f).dispatch.issues issue = some row at found
  have reflected : RuleRunner.reflectMode f issue next =
      editIssue f issue { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next } := by
    let rows := (NativeDrain.world f).dispatch.issues
    let replace (table : Table IssueId Issue) : TimedFleet.State :=
      { f with fleet := { f.fleet with engine := { f.fleet.engine with world := { NativeDrain.world f with
        dispatch := { (NativeDrain.world f).dispatch with issues := table } } } } }
    change replace (put rows issue ((rows issue).map (fun x =>
      { x with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next }))) =
      replace (put rows issue (some { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next }))
    rw [show rows issue = some row from found]
    rfl
  rw [reflected]
  exact metadataTracksIdle native f issue row _ found rfl previous

private theorem finalizationTracksIdle {flag s t f g p e}
    (step : NativeFinalization.StepWith flag s f p e t g) (native : NativeChoice.State)
    (previous : ChoiceTracksIdle native f) : ChoiceTracksIdle native g := by
  cases step <;> try exact previous
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split
    · exact metadataTracksIdle native f _ x _ found rfl previous
    · exact previous
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split
    · exact metadataTracksIdle native f _ x _ found rfl previous
    · exact previous
  all_goals expose_names; exact metadataTracksIdle native f _ x _ found rfl previous

private theorem nativeDrainTracksIdle {s t : NativeDrain.State} {f g p e bound}
    (step : NativeDrain.Step s f p e t g) (addressed : e.cutoverIssue = some bound)
    (native : RuleRunner.NativeState) {limits : Limits} (config : native.limits = some limits)
    (previous : ChoiceTracksIdle native.choice f) :
    ChoiceTracksIdle (match e with
      | .transfer .. | .cancelWorkerReservation .. => native.captureChoice f g
      | _ => native.choice) g := by
  cases step <;> try exact previous
  case fleet => cases addressed
  case fence | finishSwitch | abortSwitch =>
    exact nativeReflectTracksIdle native.choice f _ _ _ _ (by assumption) previous
  case transfer | cancelWorkerReservation =>
    unfold RuleRunner.NativeState.captureChoice
    simp only [config, Option.isSome_some, ite_true]
    exact capturedTracksIdle previous
  case cancelStart =>
    exact unchangedTracksIdle previous (fun _ => Iff.rfl)
      (readyBackOfReader (fun _ => Iff.rfl) (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h)))

set_option maxHeartbeats 1000000 in
private theorem originalChoiceTracksIdle {s t : RuleRunner.State} {p event limits}
    (step : RuleRunner.Step Original s p event t) (config : s.native.limits = some limits)
    (prior : ChoiceTracksIdle s.native.choice s.fleet) : ChoiceTracksIdle t.native.choice t.fleet := by
  cases step <;> try exact prior
  case fleet => exact fleetTracksIdle config (Audit.originalStep (by assumption)) prior
  case mode => exact attachedReflectTracksIdle _ _ _ _ _ (by assumption) prior
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact fleetTracksIdle config (by assumption) prior
      | exact fleetObservationTracksIdle config (by assumption) prior
      | (expose_names; cases mutant)
  case gap => exact gapTracksIdle config (by assumption) prior
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with move | ⟨_, observed⟩
    · exact fleetTracksIdle config move prior
    · exact fleetObservationTracksIdle config observed prior
  case ingress => cases ‹RuleRunner.Ingress› <;> exact prior
  case acceptReady | recoverReady =>
    change ChoiceTracksIdle (if s.native.limits.isSome && true then s.native.choice.capture s.fleet _ else s.native.choice) _
    simp only [config, Option.isSome_some, Bool.and_true, ite_true]
    exact capturedTracksIdle prior
  case applyStop => exact applyStopTracksIdle _ _ _ prior
  case expireQueue | replaceSilent | retireOlder =>
    exact unchangedTracksIdle prior (fun _ => Iff.rfl)
      (readyBackOfReader (fun _ => Iff.rfl) (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h)))
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try exact prior
    exact unchangedTracksIdle prior (fun _ => Iff.rfl)
      (readyBackOfReader (fun _ => Iff.rfl) (readerBeforeNonRunningWrite rfl rfl (by intro h; cases h)))
  case workerDueSource | duties | creditWrongDelivery =>
    unfold RuleRunner.NativeState.captureChoice
    simp only [config, Option.isSome_some, ite_true]
    exact capturedTracksIdle prior
  case drain =>
    expose_names
    have tracks := nativeDrainTracksIdle move identified s.native config prior
    cases e <;> exact tracks
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact prior
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact prior
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with move | ⟨_, same⟩
    · exact finalizationTracksIdle move _ prior
    · rw [same]
      exact prior
  case finalization => exact finalizationTracksIdle (by assumption) _ prior
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact prior
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact fleetTracksIdle config (Audit.originalStep publish) prior
    · change ChoiceTracksIdle
        (if s.native.limits.isSome && NativeChoice.observesFleet verdict.event then s.native.choice.capture s.fleet s.fleet
          else s.native.choice) s.fleet
      split
      · exact capturedTracksIdle prior
      · exact prior
  case openChoice =>
    expose_names
    exact openingTracksIdle key owed since _ fresh.2 undecided prior

private theorem bootedChoiceTracksIdle (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) :
    ChoiceTracksIdle (r.state n).native.choice (timed (r.state n)) := by
  induction n with
  | zero =>
    refine ⟨?_, ?_⟩
    · rw [boot.2.2.2.2.2]
      intro _ _ impossible
      exact impossible.elim
    · rintro key ⟨⟨⟨row, found, _, _⟩, _, _, _, _⟩, _, _⟩
      obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
      change (r.state 0).fleet.fleet.engine.world.dispatch.issues key.issue = some row at found
      rw [empty] at found
      cases found
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some action => rwa [((r.senderMoveAt n action).mp sender).2.1]
    | none =>
      have actual := r.valid n
      rw [sender] at actual
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
        simpa only [Runner.policy, ite_self] using actual.1
      exact originalChoiceTracksIdle move ((r.configurationIsImmutable n).trans config) prior

/-- A configured, idle running reader has the current choice candidate.
The same candidate still denotes its idle scope at every cut where it
exists, even if the reader itself later departs. -/
theorem currentIdleChoiceCandidate (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) :
    (∀ since, (r.state n).native.choice.candidate key since → NativeChoice.idleScope (timed (r.state n)) key) ∧
      (NativeChoice.ready (timed (r.state n)) key → ∃ since, (r.state n).native.choice.candidate key since) :=
  ⟨(bootedChoiceTracksIdle r boot config n).1 key, (bootedChoiceTracksIdle r boot config n).2 key⟩

/-- Dispatch serves the tracked idle choice at its original onset or
records the exact same candidate's authorized supersession. -/
theorem admittedIdleChoiceProgress (r : Runner Original) (boot : Boots r) (service : Temporal r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (idle : NativeChoice.ready (timed (r.state n)) key) :
    PendingChoice r n key := by
  obtain ⟨since, tracked⟩ := (currentIdleChoiceCandidate r boot config n key).2 idle
  exact pendingChoiceOfObservedSupersession r boot service limits
    (fun j => (r.configurationIsImmutable j).trans config) n key since tracked
    (fun j _ => (currentIdleChoiceCandidate r boot config j key).1 since)

#print axioms admittedIdleChoiceProgress

#print axioms currentIdleChoiceCandidate

#print axioms nativeDrainTracksIdle

#print axioms nativeReflectKeepsIdleScope

end Engine.V7.Contracts.Proofs.R9
