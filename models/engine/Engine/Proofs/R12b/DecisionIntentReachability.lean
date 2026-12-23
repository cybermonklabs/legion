import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private structure DecisionFrame (s t : World) : Prop where
  keepsAuthor : ∀ id d, s.agents.decisions id = some d → t.agents.decisions id = some d
  firstDecision : ∀ id, s.dispatch.decided id = none → t.dispatch.decided id ≠ none →
    ∃ d, t.agents.decisions id = some d ∧ s.dispatch.work d.key.issue d.request = none ∧
      t.dispatch.work d.key.issue d.request ≠ none

private theorem unchanged {s t : World} (authored : t.agents.decisions = s.agents.decisions)
    (decided : t.dispatch.decided = s.dispatch.decided) : DecisionFrame s t :=
  ⟨fun id _ found => (congrFun authored id).trans found,
    fun id fresh wrote => (wrote ((congrFun decided id).trans fresh)).elim⟩

private theorem moveFrame {s t : World} {p e} (move : Move s p e t) : DecisionFrame s t := by
  cases move <;> try exact unchanged rfl rfl
  case decideWork =>
    expose_names
    refine ⟨?_, fun _ fresh wrote => (wrote fresh).elim⟩
    intro asked priorDecision prior
    by_cases same : asked = id
    · subst asked; rw [fresh] at prior; cases prior
    · simpa [put, same] using prior
  case commitWork =>
    expose_names
    refine ⟨fun _ _ found => found, ?_⟩
    intro asked before wrote
    by_cases same : asked = id
    · subst asked
      obtain ⟨_, _, _, _, _, _, freshWork, _⟩ := authority
      have stores : record d.request = some d.work := by
        unfold V3.writeWork at check
        rw [answers, freshWork] at check
        split at check
        · have same := Option.some.inj check
          subst record
          simp [put]
        · cases check
      refine ⟨d, decision, freshWork, ?_⟩
      simpa [answers] using (show record d.request ≠ none from by rw [stores]; intro h; cases h)
    · exact (wrote (by simpa [put, same] using before)).elim

private theorem wideFrame {s t : V7.State} {p a} (step : V7.Step s p a t) : DecisionFrame s.world t.world := by
  cases step <;> first | exact unchanged rfl rfl | exact moveFrame (by assumption)

private theorem workFrame {s t : WorkState} {p a} (step : WorkStep s p a t) (allowed : Fleet.allowWork a) :
    DecisionFrame s.engine.world t.engine.world := by
  cases step <;> first | exact unchanged rfl rfl | exact allowed.elim | exact moveFrame (by assumption)

private theorem fleetFrame {s t : Fleet.State} {p a} (step : Fleet.Step s p a t) :
    DecisionFrame s.engine.world t.engine.world := by
  cases step <;> try exact unchanged rfl rfl
  case engine => exact wideFrame (by assumption)
  case admission =>
    expose_names
    cases move <;> first | exact unchanged rfl rfl | exact False.elim allowed | skip
    case answer =>
      unfold Fleet.State.applyAdmission Admission.State.answer
      split <;> try exact unchanged rfl rfl
      split <;> try exact unchanged rfl rfl
      split <;> exact unchanged rfl rfl
  case work => exact workFrame (by assumption) (by assumption)
  case terminal =>
    expose_names
    cases move <;> first | exact unchanged rfl rfl | exact allowed.elim | skip
    case accept =>
      cases ‹TerminalCommit _ _ _› <;> exact unchanged rfl rfl

private theorem timedFrame {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    DecisionFrame s.fleet.engine.world t.fleet.engine.world := fleetFrame (TimedFleet.projectsFleet step)

private theorem admissionFrame {s t : TimedFleet.State} {p e}
    (step : AdmissionControls.MoveWith .original s p e t) :
    DecisionFrame s.fleet.engine.world t.fleet.engine.world := by
  cases step <;> first
  | exact timedFrame (by assumption)
  | contradiction
  | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact unchanged rfl rfl

private theorem gapFrame {s t : GapControls.State} {p e} (step : GapControls.Step .original s p e t) :
    DecisionFrame s.fleet.fleet.engine.world t.fleet.fleet.engine.world := by
  cases step <;> first | exact unchanged rfl rfl | exact timedFrame (by assumption)

private theorem finalizationFrame {allow} {s t : TimedFleet.State} {p e a b}
    (step : NativeFinalization.StepWith allow a s p e b t) :
    DecisionFrame s.fleet.engine.world t.fleet.engine.world := by
  cases step <;> try exact unchanged rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchanged rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchanged rfl rfl

private theorem dutyFrame {s t : TimedFleet.State} {p e a b z z'} (step : NativeDuties.Step a s z p e b t z') :
    DecisionFrame s.fleet.engine.world t.fleet.engine.world := by
  cases step <;> try exact unchanged rfl rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact unchanged rfl rfl
  case finalized =>
    expose_names
    have frame := finalizationFrame recorded
    exact ⟨frame.keepsAuthor, frame.firstDecision⟩

private theorem runnerFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    DecisionFrame (world s) (world t) := by
  cases step <;> try exact unchanged rfl rfl
  case fleet => exact timedFrame (Audit.originalStep (by assumption))
  case admission => exact admissionFrame (by assumption)
  case parent =>
    expose_names
    rcases ParentCapacityControls.originalMoves move with native | ⟨_, observed⟩
    · exact timedFrame native
    · cases observed <;> exact unchanged rfl rfl
  case gap => exact gapFrame (by assumption)
  case acceptReady =>
    expose_names
    cases receives
    unfold world NativeTiming.acceptReady
    split <;> exact unchanged rfl rfl
  case recoverReady =>
    expose_names
    cases receives
    unfold world NativeTiming.acceptReady
    split <;> exact unchanged rfl rfl
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedFrame (Audit.originalStep (by assumption))
    · exact unchanged rfl rfl
  case workerClock =>
    expose_names
    cases move <;> exact unchanged rfl rfl
  case workerDueSource =>
    expose_names
    cases move <;> exact unchanged rfl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first | exact unchanged rfl rfl | contradiction | skip
    case cancelWorkerReservation => unfold NativeDrain.writeWorkerRedecision; split <;> exact unchanged rfl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact unchanged rfl rfl
    | exact dutyFrame (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
    | exact unchanged rfl rfl
    | exact finalizationFrame (by assumption)
  case duties => exact dutyFrame (by assumption)
  case finalization => exact finalizationFrame (by assumption)
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem frameAt (r : Runner Original) (n : Nat) : DecisionFrame (world (r.state n)) (world (r.state (n + 1))) := by
  have edge := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at edge
    have original : r.policy n = Original := by simp [Runner.policy]
    have move := edge.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at move
    rw [original] at move
    exact runnerFrame move
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact unchanged rfl rfl

private theorem authoredPersists (r : Runner Original) {n m id d} (later : n ≤ m)
    (written : (world (r.state n)).agents.decisions id = some d) :
    (world (r.state m)).agents.decisions id = some d := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact written
  | succ k previous => exact (frameAt r (n + k)).keepsAuthor id d previous

private theorem decidedHasIntent (r : Runner Original) (boot : Boots r) (n id : Nat)
    (decided : (world (r.state n)).dispatch.decided id ≠ none) :
    ∃ m < n, ∃ d, (world (r.state (m + 1))).agents.decisions id = some d ∧
      ActionIntentAt r m d.key.issue (.worker d.request) := by
  induction n with
  | zero =>
    obtain ⟨⟨capacity, limit, cap, empty⟩, _⟩ := boot
    have absent : (world (r.state 0)).dispatch.decided id = none := by
      change (r.state 0).fleet.fleet.engine.world.dispatch.decided id = none
      rw [empty]
    exact (decided absent).elim
  | succ n previous =>
    by_cases pending : (world (r.state n)).dispatch.decided id = none
    · obtain ⟨d, author, absent, present⟩ := (frameAt r n).firstDecision id pending decided
      exact ⟨n, Nat.lt_succ_self _, d, author, absent, present⟩
    · obtain ⟨m, earlier, d, author, intent⟩ := previous pending
      exact ⟨m, Nat.lt_trans earlier (Nat.lt_succ_self _), d, author, intent⟩

/-- The old worker trigger is impossible: in the original, a committed
architect decision and its exact worker action imply an earlier intent. -/
theorem originalDecidedWorkerAlreadyIntended (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (n id issue : Nat) (req : V3.RequestKey)
    (decided : (world (r.state n)).dispatch.decided id ≠ none)
    (action : (project r input).actionOf issue id (.worker req)) :
    ∃ m < n, (project r input).actionIntent m issue (.worker req) := by
  obtain ⟨j, observed, authored, issueMatches, requestMatches⟩ := action
  obtain ⟨m, early, written, author, intent⟩ := decidedHasIntent r boot n id decided
  have same : written = observed := by
    rcases Nat.le_total (m + 1) j with later | earlier
    · exact Option.some.inj ((authoredPersists r later author).symm.trans authored)
    · exact Option.some.inj (author.symm.trans (authoredPersists r earlier authored))
  subst observed
  exact ⟨m, early, issueMatches ▸ requestMatches ▸ intent⟩

#print axioms originalDecidedWorkerAlreadyIntended

end Engine.V7.Proofs.R12b
