import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private structure TimerFrame (s t : V7.State) : Prop where
  queued : ∀ key atTime, s.eligibleSince key = some atTime → t.eligibleSince key = some atTime
  decided : ∀ key decision, s.decisions key = some decision → t.decisions key = some decision
  failed : ∀ key retry, s.retries key = some retry →
    ∃ next, t.retries key = some next ∧ retry.consecutive ≤ next.consecutive

private theorem keepEntry {κ α : Type} [DecidableEq κ] {rows : Table κ α} {key other : κ} {value : α}
    (known : rows key = some value) (fresh : rows other = none) (write : Option α) :
    put rows other write key = some value := by
  by_cases same : key = other
  · subst other
    rw [fresh] at known
    cases known
  · simpa only [put, ite_eq_right same] using known

private theorem retryStillKnown (rows : Table EscalationKey Retry) (atKey : EscalationKey)
    (now cap : Nat) (role : Role) (key : EscalationKey) (retry : Retry) (known : rows key = some retry) :
    ∃ next, (if role = .architect then put rows atKey (some (((rows atKey).getD {}).failed now cap))
      else rows) key = some next ∧ retry.consecutive ≤ next.consecutive := by
  split
  · by_cases same : key = atKey
    · subst atKey
      refine ⟨retry.failed now cap, ?_, Nat.le_succ _⟩
      simp [put, known]
    · exact ⟨retry, by simpa only [put, ite_eq_right same] using known, Nat.le_refl _⟩
  · exact ⟨retry, known, Nat.le_refl _⟩

private theorem unchangedTimers {s t : V7.State} (queued : t.eligibleSince = s.eligibleSince)
    (decisions : t.decisions = s.decisions) (retries : t.retries = s.retries) : TimerFrame s t :=
  ⟨fun key _ known => (congrFun queued key).trans known, fun key _ known => (congrFun decisions key).trans known,
    fun key retry known => ⟨retry, (congrFun retries key).trans known, Nat.le_refl _⟩⟩

private theorem coreTimers {s t : V7.State} {p e} (move : V7.Step s p e t) : TimerFrame s t := by
  cases move <;> try exact unchangedTimers rfl rfl rfl
  case eligibleChild key now _ _ _ _ _ fresh =>
    exact ⟨fun _ _ known => keepEntry known fresh (some now), fun _ _ h => h, fun _ r h => ⟨r, h, Nat.le_refl _⟩⟩
  case commitParentChoice key choice _ _ _ _ _ _ _ fresh _ _ =>
    exact ⟨fun _ _ h => h, fun _ _ known => keepEntry known fresh (some choice.choice),
      fun _ r h => ⟨r, h, Nat.le_refl _⟩⟩
  case stopForChild key _ _ _ _ _ _ _ _ _ _ fresh _ _ =>
    exact ⟨fun _ _ h => h, fun _ _ known => keepEntry known fresh (some .stopParent),
      fun _ r h => ⟨r, h, Nat.le_refl _⟩⟩
  case failAttempt aId a now cap _ _ _ =>
    exact ⟨fun _ _ h => h, fun _ _ h => h, fun _ _ known => retryStillKnown _ a.key now cap a.role _ _ known⟩

private theorem fleetTimers {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) : TimerFrame s.engine t.engine := by
  cases move <;> try exact unchangedTimers rfl rfl rfl
  case engine => exact coreTimers (by assumption)
  case work => cases ‹WorkStep _ _ _ _› <;> first | exact unchangedTimers rfl rfl rfl | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | exact unchangedTimers rfl rfl rfl | contradiction

private theorem timedTimers {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    TimerFrame s.fleet.engine t.fleet.engine := fleetTimers (TimedFleet.projectsFleet move)

private theorem observedTimers {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) : TimerFrame s.fleet.engine t.fleet.engine := by
  cases move <;> exact unchangedTimers rfl rfl rfl

private theorem finalizationTimers {rules} {s t : NativeFinalization.State} {f next p e}
    (move : NativeFinalization.StepWith rules s f p e t next) : TimerFrame f.fleet.engine next.fleet.engine := by
  cases move <;> try exact unchangedTimers rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchangedTimers rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchangedTimers rfl rfl rfl

private theorem dutyTimers {s t : NativeDuties.State} {f next zi zt p e}
    (move : NativeDuties.Step s f zi p e t next zt) : TimerFrame f.fleet.engine next.fleet.engine := by
  cases move <;> try exact unchangedTimers rfl rfl rfl
  case delivery => expose_names; cases duty <;> exact unchangedTimers rfl rfl rfl
  case finalized =>
    expose_names
    have frame := finalizationTimers recorded
    exact ⟨frame.queued, frame.decided, frame.failed⟩

private theorem nativeTimers {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    TimerFrame s.fleet.fleet.engine t.fleet.fleet.engine := by
  cases step <;> try exact unchangedTimers rfl rfl rfl
  case fleet => exact timedTimers (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedTimers (by assumption)
      | exact observedTimers (by assumption)
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedTimers actual
    · exact observedTimers observed
  case gap => expose_names; cases move <;> first | exact timedTimers (by assumption) | exact unchangedTimers rfl rfl rfl
  case expireQueue =>
    expose_names
    exact ⟨fun _ _ h => h, fun _ _ h => h, fun _ _ known =>
      retryStillKnown _ ticket.key s.fleet.now s.fleet.backoffCap ticket.role _ _ known⟩
  case replaceSilent =>
    expose_names
    exact ⟨fun _ _ h => h, fun _ _ h => h, fun _ _ known =>
      retryStillKnown _ owed.key s.fleet.now s.fleet.backoffCap .architect _ _ known⟩
  case workerClock => expose_names; cases move <;> exact unchangedTimers rfl rfl rfl
  case workerDueSource => expose_names; cases move <;> exact unchangedTimers rfl rfl rfl
  case drain =>
    expose_names
    cases move <;> first | exact unchangedTimers rfl rfl rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact unchangedTimers rfl rfl rfl
  case dutyInput => expose_names; cases move <;> first | exact unchangedTimers rfl rfl rfl | exact dutyTimers (by assumption)
  case trainInput => expose_names; cases move <;> first | exact unchangedTimers rfl rfl rfl | exact finalizationTimers (by assumption)
  case duties => exact dutyTimers (by assumption)
  case finalization => exact finalizationTimers (by assumption)
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedTimers (Audit.originalStep publish)
    · exact unchangedTimers rfl rfl rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem timerFrameAt (r : Runner Original) (n : Nat) :
    TimerFrame (fleet (r.state n)).engine (fleet (r.state (n + 1))).engine := by
  cases sender : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact nativeTimers move
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact unchangedTimers rfl rfl rfl

/-- Until its authoritative parent/child premise changes, a due episode
cannot lose its timer to a reset or to another parent's work. Slot and clock
facts are supplied by the independent admission and clock frames. -/
theorem parentDueFrame (r : Runner Original) (n : Nat) (b : Boundary) (key : ParentDutyKey)
    (due : ParentDue (r.state n) b key) (current : key.current (world (r.state (n + 1))))
    (held : (fleet (r.state (n + 1))).hasAdmittedSlot key.parent)
    (clock : (timed (r.state n)).now ≤ (timed (r.state (n + 1))).now) : ParentDue (r.state (n + 1)) b key := by
  have frame := timerFrameAt r n
  refine ⟨current, held, ?_, ?_⟩
  · rcases due.2.2.1 with first | ⟨previous, before, episode, recorded, reached⟩
    · exact Or.inl first
    · exact Or.inr ⟨previous, before, episode, frame.decided _ _ recorded, Nat.le_trans reached clock⟩
  · have source := due.2.2.2
    cases cause : key.cause with
    | childOverdue =>
      rw [cause] at source
      obtain ⟨entered, queued, expired⟩ := source
      exact ⟨entered, frame.queued _ _ queued, Nat.le_trans expired clock⟩
    | childArchitectFailed =>
      rw [cause] at source
      obtain ⟨retry, found, threshold, enough⟩ := source
      obtain ⟨next, nextFound, more⟩ := frame.failed _ _ found
      exact ⟨next, nextFound, threshold, Nat.le_trans enough more⟩

#print axioms parentDueFrame

end Engine.V7.Contracts.Proofs.R9
