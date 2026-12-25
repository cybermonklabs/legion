import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def TableExtends {κ ν : Type} (s t : Table κ ν) : Prop :=
  ∀ id row, s id = some row → t id = some row

private theorem extendsSelf {κ ν : Type} (s : Table κ ν) : TableExtends s s :=
  fun _ _ found => found

private theorem extendsFresh {κ ν : Type} [DecidableEq κ] {s : Table κ ν} {id : κ} {row : ν}
    (fresh : s id = none) : TableExtends s (put s id (some row)) := by
  intro key prior found
  by_cases same : key = id
  · subst key
    rw [fresh] at found
    cases found
  · simpa only [put, ite_eq_right same] using found

private def WakeRowsExtend (s t : World) : Prop :=
  TableExtends s.dispatch.personAsks t.dispatch.personAsks ∧
  TableExtends s.agents.personAskIntents t.agents.personAskIntents ∧
  TableExtends s.dispatch.obligations t.dispatch.obligations ∧
  TableExtends s.dispatch.decided t.dispatch.decided ∧
  (∀ id ask, t.dispatch.personAsks id = some ask →
    s.dispatch.personAsks id = some ask ∨ t.agents.personAskIntents id = some ask)

private theorem sameWakeRows {s t : World}
    (asks : t.dispatch.personAsks = s.dispatch.personAsks)
    (intent : t.agents.personAskIntents = s.agents.personAskIntents)
    (debt : t.dispatch.obligations = s.dispatch.obligations)
    (decisions : t.dispatch.decided = s.dispatch.decided := by rfl) : WakeRowsExtend s t := by
  unfold WakeRowsExtend
  rw [asks, intent, debt, decisions]
  exact ⟨extendsSelf _, extendsSelf _, extendsSelf _, extendsSelf _, fun _ _ found => Or.inl found⟩

private theorem moveExtendsWakeRows {s t : World} {p e} (step : Move s p e t) : WakeRowsExtend s t := by
  cases step <;> refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;>
    first | exact extendsSelf _ | exact extendsFresh (by assumption) | exact fun _ _ found => Or.inl found | skip
  case commitAsk id payload row authored stored belongs fresh =>
    intro query ask found
    by_cases same : query = id
    · subst query
      have saved : some payload = some ask := by simpa [put] using found
      have exactPayload := Option.some.inj saved
      subst ask
      exact Or.inr authored
    · exact Or.inl (by simpa only [put, ite_eq_right same] using found)

private theorem fleetExtendsWakeRows {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    WakeRowsExtend s.engine.world t.engine.world := by
  cases step <;> try exact sameWakeRows rfl rfl rfl
  case engine => exact moveExtendsWakeRows (V7.projectsWorldStep (by assumption))
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact sameWakeRows rfl rfl rfl | contradiction |
      exact moveExtendsWakeRows (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact sameWakeRows rfl rfl rfl | contradiction |
      exact moveExtendsWakeRows (TerminalCommit.worldMove (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact sameWakeRows rfl rfl rfl | contradiction | skip
    case answer =>
      unfold Admission.State.answer
      split <;> try exact sameWakeRows rfl rfl rfl
      split <;> try exact sameWakeRows rfl rfl rfl
      split <;> exact sameWakeRows rfl rfl rfl

private theorem timedExtendsWakeRows {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    WakeRowsExtend (NativeDuties.world s) (NativeDuties.world t) := fleetExtendsWakeRows (TimedFleet.projectsFleet step)

private theorem finalizationExtendsWakeRows {allow} {s t : NativeFinalization.State} {a b p e}
    (step : NativeFinalization.StepWith allow s a p e t b) :
    WakeRowsExtend (NativeDuties.world a) (NativeDuties.world b) := by
  cases step <;> try exact sameWakeRows rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact sameWakeRows rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact sameWakeRows rfl rfl rfl

private theorem dutyExtendsWakeRows {s t : NativeDuties.State} {a b za zb p e}
    (step : NativeDuties.Step s a za p e t b zb) : WakeRowsExtend (NativeDuties.world a) (NativeDuties.world b) := by
  cases step <;> try exact sameWakeRows rfl rfl rfl
  case delivery => expose_names; cases duty <;> exact sameWakeRows rfl rfl rfl
  case finalized =>
    expose_names
    obtain ⟨asks, intent, debt, decisions, origin⟩ := finalizationExtendsWakeRows recorded
    have unchanged (id : Nat) : (NativeDuties.world t).dispatch.obligations id =
        (NativeDuties.world a).dispatch.obligations id := by
      cases recorded
      unfold NativeFinalization.recordFleet
      split <;> rfl
    have unused : (NativeDuties.world t).dispatch.obligations owed = none :=
      (unchanged owed).trans fresh.2
    exact ⟨asks, intent, fun id row stored => extendsFresh unused id row (debt id row stored), decisions, origin⟩
  all_goals
    expose_names
    exact ⟨extendsSelf _, extendsSelf _, extendsFresh fresh.2, extendsSelf _, fun _ _ found => Or.inl found⟩

private theorem observedExtendsWakeRows {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) : WakeRowsExtend (NativeDuties.world s) (NativeDuties.world t) := by
  cases step <;> exact sameWakeRows rfl rfl rfl

private theorem nativeExtendsWakeRows {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : WakeRowsExtend (world s) (world t) := by
  cases step <;> try exact sameWakeRows rfl rfl rfl
  case fleet => exact timedExtendsWakeRows (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedExtendsWakeRows (by assumption)
      | exact observedExtendsWakeRows (by assumption)
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedExtendsWakeRows native
    · exact observedExtendsWakeRows observed
  case gap => expose_names; cases move <;> first | exact sameWakeRows rfl rfl rfl | exact timedExtendsWakeRows (by assumption)
  case acceptReady | recoverReady =>
    expose_names
    cases receives
    change WakeRowsExtend (NativeDuties.world s.fleet) (NativeDuties.world (NativeTiming.acceptReady s.fleet _ _ _))
    unfold NativeDuties.world NativeTiming.acceptReady
    split <;> exact sameWakeRows rfl rfl rfl
  case workerClock => expose_names; cases move <;> exact sameWakeRows rfl rfl rfl
  case workerDueSource =>
    expose_names
    cases move
    exact ⟨extendsSelf _, extendsSelf _, extendsFresh (by assumption), extendsSelf _, fun _ _ found => Or.inl found⟩
  case drain =>
    expose_names
    cases move <;> first | exact sameWakeRows rfl rfl rfl | contradiction | skip
    case transfer =>
      exact ⟨extendsSelf _, extendsSelf _, extendsFresh (by assumption), extendsSelf _, fun _ _ found => Or.inl found⟩
    case cancelWorkerReservation i attempt source successor allowed =>
      cases successor with
      | none => exact sameWakeRows rfl rfl rfl
      | some owed =>
        obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, unused, _, _⟩ := allowed
        exact ⟨extendsSelf _, extendsSelf _, extendsFresh unused, extendsSelf _, fun _ _ found => Or.inl found⟩
  case dutyInput => expose_names; cases move <;> first | exact sameWakeRows rfl rfl rfl | exact dutyExtendsWakeRows (by assumption)
  case trainInput => expose_names; cases move <;> first | exact sameWakeRows rfl rfl rfl | exact finalizationExtendsWakeRows (by assumption)
  case duties => exact dutyExtendsWakeRows (by assumption)
  case finalization => exact finalizationExtendsWakeRows (by assumption)
  case openChoice =>
    expose_names
    exact ⟨extendsSelf _, extendsSelf _, extendsFresh fresh.2, extendsSelf _, fun _ _ found => Or.inl found⟩
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedExtendsWakeRows (Audit.originalStep publish)
    · exact sameWakeRows rfl rfl rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem wakeRowsExtendAt (r : Runner Original) (n : Nat) :
    WakeRowsExtend (world (r.state n)) (world (r.state (n + 1))) := by
  cases sender : r.senderEvent n with
  | none =>
    have actual := r.valid n
    rw [sender] at actual
    have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (actual.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact nativeExtendsWakeRows step
  | some a =>
    rw [((r.senderMoveAt n a).mp sender).2.1]
    exact sameWakeRows rfl rfl rfl

/-- Dispatch keeps the ask payload keyed by the accepted ID, and the agent
keeps that ask's authored payload even if it declares another wait. New
obligations can add a row but cannot reset an existing obligation's clock. -/
theorem recordedWakeRowsPersist (r : Runner Original) (n m : Nat) (later : n ≤ m) :
    (∀ id ask, (world (r.state n)).dispatch.personAsks id = some ask →
      (world (r.state m)).dispatch.personAsks id = some ask) ∧
    (∀ id ask, (world (r.state n)).agents.personAskIntents id = some ask →
      (world (r.state m)).agents.personAskIntents id = some ask) ∧
    (∀ id debt, (world (r.state n)).dispatch.obligations id = some debt →
      (world (r.state m)).dispatch.obligations id = some debt) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ⟨extendsSelf _, extendsSelf _, extendsSelf _⟩
  | succ k ih =>
    obtain ⟨asks, intent, debt, _, _⟩ := wakeRowsExtendAt r (n + k)
    exact ⟨fun id row found => asks id row (ih.1 id row found),
      fun id row found => intent id row (ih.2.1 id row found),
      fun id row found => debt id row (ih.2.2 id row found)⟩

/-- Recorded decisions are durable through all composed transitions. -/
theorem recordedDecisionPersists (r : Runner Original) (n m id : Nat) (later : n ≤ m)
    (decision : V3.WorkRequest) (saved : (world (r.state n)).dispatch.decided id = some decision) :
    (world (r.state m)).dispatch.decided id = some decision := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact saved
  | succ k prior => exact (wakeRowsExtendAt r (n + k)).2.2.2.1 id decision prior

/-- A committed ask keeps its exact authored payload by ID, independently
of which ask the architect has most recently declared an intent to wait on. -/
theorem committedAskIsAuthored (r : Runner Original) (boot : Boots r) (n id : Nat) (ask : PersonAsk)
    (committed : (world (r.state n)).dispatch.personAsks id = some ask) :
    (world (r.state n)).agents.personAskIntents id = some ask := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (NativeDuties.world (r.state 0).fleet).dispatch.personAsks id = _ at committed
    rw [empty] at committed
    cases committed
  | succ n prior =>
    have frame := wakeRowsExtendAt r n
    rcases frame.2.2.2.2 id ask committed with older | authored
    · exact frame.2.1 id ask (prior older)
    · exact authored

#print axioms recordedDecisionPersists
#print axioms committedAskIsAuthored

#print axioms recordedWakeRowsPersist

end Engine.V7.Contracts.Proofs.R9
