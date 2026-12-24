import Engine.Proofs.R9A.ArchitectUniqueness

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def ReaderFrame (s t : World) : Prop :=
  ∀ id key, t.daemon.attempts id = some ⟨key, .architect, .running⟩ →
    (s.daemon.attempts id = some ⟨key, .architect, .running⟩ ∧ t.daemon.architectAuthority key = s.daemon.architectAuthority key) ∨
      ∃ writer, t.currentArchitect key writer

private theorem sameReaderTables {s t : World} (attempts : t.daemon.attempts = s.daemon.attempts)
    (authority : t.daemon.architectAuthority = s.daemon.architectAuthority) : ReaderFrame s t := by
  intro id key running
  exact Or.inl ⟨(congrFun attempts id).symm.trans running, congrFun authority key⟩

private theorem readerAfterInactivePut {s t : World} {id : SessionId} {changed : Attempt}
    (notRunning : changed.phase ≠ .running)
    (attempts : t.daemon.attempts = put s.daemon.attempts id (some changed))
    (authority : t.daemon.architectAuthority = s.daemon.architectAuthority) : ReaderFrame s t := by
  intro query key running
  rw [attempts] at running
  by_cases same : query = id
  · subst query
    rw [put, ite_eq_left rfl] at running
    exact (notRunning (congrArg Attempt.phase (Option.some.inj running))).elim
  · rw [put, ite_eq_right same] at running
    exact Or.inl ⟨running, congrFun authority key⟩

private theorem worldReaders {s t : World} {p e} (move : Move s p e t) : ReaderFrame s t := by
  cases move <;> try exact sameReaderTables rfl rfl
  all_goals try exact readerAfterInactivePut (by intro impossible; cases impossible) rfl rfl
  case receiveRunning =>
    expose_names
    intro query key running
    by_cases sameId : query = id
    · subst query
      change put s.daemon.attempts id (some { a with phase := .running }) id = _ at running
      rw [put, ite_eq_left rfl] at running
      have equal := Option.some.inj running
      have role := congrArg Attempt.role equal
      have keyEq := congrArg Attempt.key equal
      refine Or.inr ⟨id, ?_, ?_⟩
      · change (if a.role = .architect then put s.daemon.architectAuthority a.key (some id)
          else s.daemon.architectAuthority) key = some id
        rw [ite_eq_left role, keyEq, put, ite_eq_left rfl]
      · change put s.daemon.attempts id (some { a with phase := .running }) id = _
        rw [put, ite_eq_left rfl]
        exact running
    · change put s.daemon.attempts id (some { a with phase := .running }) query = _ at running
      rw [put, ite_eq_right sameId] at running
      by_cases writer : a.role = .architect
      · by_cases sameKey : key = a.key
        · subst key
          exact Or.inr ⟨id, by simp [writer, put], by simp [writer, put]⟩
        · exact Or.inl ⟨running, by simp [writer, put, sameKey]⟩
      · exact Or.inl ⟨running, by simp [writer]⟩

private theorem fleetReaders {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) : ReaderFrame s.engine.world t.engine.world := by
  cases move <;> try exact sameReaderTables rfl rfl
  case engine => exact worldReaders (V7.projectsWorldStep (by assumption))
  case work => cases ‹WorkStep _ _ _ _› <;> first | exact sameReaderTables rfl rfl | contradiction | exact worldReaders (by assumption)
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first
    | exact sameReaderTables rfl rfl | contradiction | exact worldReaders (TerminalCommit.worldMove (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact sameReaderTables rfl rfl | contradiction | skip
    case answer =>
      unfold Admission.State.answer
      split <;> try exact sameReaderTables rfl rfl
      split <;> try exact sameReaderTables rfl rfl
      split <;> exact sameReaderTables rfl rfl

private theorem timedReaders {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    ReaderFrame (NativeDuties.world s) (NativeDuties.world t) := fleetReaders (TimedFleet.projectsFleet move)

private theorem readyReaders {s : TimedFleet.State} {id ticket next}
    (move : Move (NativeDuties.world s) .daemon (.receiveRunning id) next) :
    ReaderFrame (NativeDuties.world s) (NativeDuties.world (NativeTiming.acceptReady s id ticket next)) := by
  have prior := worldReaders move
  unfold NativeDuties.world NativeTiming.acceptReady
  split <;> exact prior

private theorem stopReaders (s : TimedFleet.State) (stop : StopReceipt) :
    ReaderFrame (NativeDuties.world s) (NativeDuties.world (NativeTiming.applyStop s stop)) := by
  intro id key running
  cases found : (NativeDuties.world s).daemon.attempts id with
  | none =>
    change ((NativeDuties.world s).daemon.attempts id).map _ = _ at running
    rw [found] at running
    cases running
  | some attempt =>
    rw [NativeTiming.applyStopExactly s stop id attempt found] at running
    by_cases retires : NativeTiming.retires stop attempt
    · rw [ite_eq_left retires] at running
      cases (congrArg Attempt.phase (Option.some.inj running) : AttemptPhase.ended = .running)
    · rw [ite_eq_right retires] at running
      exact Or.inl ⟨running, rfl⟩

private theorem observedReaders {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    ReaderFrame (NativeDuties.world s) (NativeDuties.world t) := by
  cases move <;> exact sameReaderTables rfl rfl

private theorem trainReaders {flag s t f g p e} (move : NativeFinalization.StepWith flag s f p e t g) :
    ReaderFrame (NativeDuties.world f) (NativeDuties.world g) := by
  cases move <;> try exact sameReaderTables rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact sameReaderTables rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact sameReaderTables rfl rfl

private theorem typedReaders {s t f g z z' p e} (move : NativeDuties.Step s f z p e t g z') :
    ReaderFrame (NativeDuties.world f) (NativeDuties.world g) := by
  cases move <;> try exact sameReaderTables rfl rfl
  case delivery => expose_names; cases duty <;> exact sameReaderTables rfl rfl
  case finalized => expose_names; have frame := trainReaders recorded; exact frame

private theorem nativeReaders {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    ReaderFrame (world s) (world t) := by
  cases move <;> try exact sameReaderTables rfl rfl
  case fleet => exact timedReaders (Audit.originalStep (by assumption))
  case admission => cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedReaders (by assumption) | exact observedReaders (by assumption) | (expose_names; cases mutant)
  case gap => expose_names; cases move <;> first | exact sameReaderTables rfl rfl | exact timedReaders (by assumption)
  case parent => rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
                 · exact timedReaders actual
                 · exact observedReaders observed
  case acceptReady | recoverReady => exact readyReaders (by assumption)
  case applyStop => exact stopReaders _ _
  case expireQueue => exact readerAfterInactivePut (by intro impossible; cases impossible) rfl rfl
  case workerClock => expose_names; cases move <;> first
    | exact sameReaderTables rfl rfl | exact readerAfterInactivePut (by intro impossible; cases impossible) rfl rfl
  case workerDueSource => expose_names; cases move <;> exact sameReaderTables rfl rfl
  case replaceSilent => exact readerAfterInactivePut (by intro impossible; cases impossible) rfl rfl
  case drain =>
    expose_names
    cases move <;> first
      | exact sameReaderTables rfl rfl
      | contradiction
      | exact readerAfterInactivePut (by intro impossible; cases impossible) rfl rfl
      | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact sameReaderTables rfl rfl
  case dutyInput => expose_names; cases move <;> first | exact sameReaderTables rfl rfl | exact typedReaders (by assumption)
  case trainInput => expose_names; cases move <;> first | exact sameReaderTables rfl rfl | exact trainReaders (by assumption)
  case duties => exact typedReaders (by assumption)
  case finalization => exact trainReaders (by assumption)
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedReaders (Audit.originalStep publish)
    · exact sameReaderTables rfl rfl
  case retireOlder => exact readerAfterInactivePut (by intro impossible; cases impossible) rfl rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem readerFrameAt (r : Runner Original) (n : Nat) : ReaderFrame (world (r.state n)) (world (r.state (n + 1))) := by
  cases tag : r.senderEvent n with
  | none =>
    have actual := r.valid n
    rw [tag] at actual
    exact nativeReaders (by simpa only [Runner.policy, ite_self] using actual.1)
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact sameReaderTables rfl rfl

/-- A running architect is the exact current authority for that run. The
only authority write installs a real running attempt; starter uniqueness
rules out overwriting it with a competing live writer on the same run. -/
theorem runningArchitectBearsAuthority (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (n id : Nat) (key : EscalationKey)
    (running : (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .running⟩) :
    (world (r.state n)).currentArchitect key id := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (NativeDuties.world (r.state 0).fleet).daemon.attempts id = _ at running
    rw [empty] at running
    cases running
  | succ n prior =>
    rcases readerFrameAt r n id key running with ⟨still, sameOwner⟩ | ⟨writer, owner, other⟩
    · exact ⟨sameOwner.trans (prior still).1, running⟩
    · have same := R9A.liveArchitectUnique r input boot configured (n + 1) id writer key
        ⟨key, .architect, .running⟩ ⟨key, .architect, .running⟩ running other rfl rfl rfl rfl
        (by intro no; cases no) (by intro no; cases no)
      subst writer
      exact ⟨owner, other⟩

#print axioms runningArchitectBearsAuthority

end Engine.V7.Contracts.Proofs.R9
