import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private abbrev askCommit (id : Nat) : TimedFleet.Event := .base (.engine (.engine (.commitAsk id)))

private theorem askRoute {event : RuleRunner.Event} {id : Nat}
    (seen : timedEvent event = some (askCommit id)) :
    event = .fleet (askCommit id) ∨ event = .gap (.fleet (askCommit id)) := by
  cases event <;> try contradiction
  case fleet exactEvent => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap exactEvent =>
    cases exactEvent <;> try contradiction
    exact Or.inr (congrArg (fun e => RuleRunner.Event.gap (.fleet e)) (Option.some.inj seen))
  case acceptReady => cases seen
  case recoverReady => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  case duties event =>
    cases event <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event, askCommit] at seen

private theorem selectedTimedAsk {s t : RuleRunner.State} {p event id}
    (step : RuleRunner.Step Original s p event t) (seen : timedEvent event = some (askCommit id)) :
    TimedFleet.Step s.fleet p (askCommit id) t.fleet := by
  rcases askRoute seen with rfl | rfl
  · cases step with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact actual
      | observed actual => cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
      · exact actual
      · cases observed
  · cases step
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem askWriteCore {s t : World} {p id}
    (step : Move s p (.commitAsk id) t) :
    ∃ ask, s.agents.personAskIntents id = some ask ∧ s.dispatch.personAsks id = none ∧
      t.dispatch.personAsks id = some ask := by
  cases step
  exact ⟨_, by assumption, by assumption, by simp [put]⟩

private theorem timedAskWrite {s t : TimedFleet.State} {p id}
    (step : TimedFleet.Step s p (askCommit id) t) :
    ∃ ask, (NativeDuties.world s).agents.personAskIntents id = some ask ∧
      (NativeDuties.world s).dispatch.personAsks id = none ∧
      (NativeDuties.world t).dispatch.personAsks id = some ask := by
  cases step
  cases ‹Fleet.Step _ _ _ _›
  cases ‹Engine.V7.Step _ _ _ _›
  exact askWriteCore (‹Move _ _ _ _›)

/-- Selected ask service publishes the exact authored ask under that ID.
Reading some unrelated ask with the same issue cannot witness the receipt. -/
theorem selectedAskServiceRecordsExactPublication (r : Runner Original) (input : InputTrace)
    (n id : Nat) (ask : PersonAsk) (authored : (world (r.state n)).agents.personAskIntents id = some ask)
    (label : Seen r n (askCommit id)) :
    (project r input).actionReceipt n ask.key.issue (.ask id) := by
  have move := r.nativeStepAt n _ rfl (by
    intro action wrong
    change timedEvent (r.event n) = _ at label
    rw [wrong] at label
    cases label)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  obtain ⟨written, origin, absent, found⟩ := timedAskWrite (selectedTimedAsk move label)
  have same := Option.some.inj (origin.symm.trans authored)
  subst written
  exact ⟨ask, absent, found, rfl⟩

/-- If actual lawful service opportunities recur for the same authored ask,
Dispatch's fairness selects its publication, not another ask's reply. -/
theorem recurringAskPublicationIsServiced (r : Runner Original) (input : InputTrace)
    (service : DispatchService r) (n id : Nat) (ask : PersonAsk)
    (persist : ∀ m ≥ n, (world (r.state m)).agents.personAskIntents id = some ask)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, ∃ event next, timedEvent event = some (askCommit id) ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event) :
    ∃ m ≥ n, (project r input).actionReceipt m ask.key.issue (.ask id) := by
  obtain ⟨m, after, _, chosen⟩ := service.2.1 id n recurs
  exact ⟨m, after, selectedAskServiceRecordsExactPublication r input m id ask (persist m after) chosen⟩

#print axioms selectedAskServiceRecordsExactPublication
#print axioms recurringAskPublicationIsServiced

private theorem bufferedHandlingClears {s t : RuleRunner.State} {p event item}
    (move : RuleRunner.Step Original s p event t) (handled : RuleRunner.NativeUrgency.handles item event) :
    t.native.pendingInput = none := by
  cases item with
  | ready id =>
    rcases handled with rfl | rfl | rfl <;> cases move <;> rfl
  | stopFeed stop =>
    change event = .applyStop stop at handled
    subst event
    cases move
    rfl

private theorem handlingIsNotSender {e : RuleRunner.Event} {item : RuleRunner.Ingress}
    (handled : RuleRunner.NativeUrgency.handles item e) :
    ∀ action, e ≠ .sender action := by
  intro action label
  subst e
  cases item with
  | ready _ => rcases handled with impossible | impossible | impossible <;> cases impossible
  | stopFeed _ => cases handled

/-- In configured original runs an incoming microstep cannot mask all
ordinary service opportunities: at most one more edge empties its buffer. -/
theorem ordinaryServiceCutWithinOneEdge (r : Runner Original) (n : Nat) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) :
    ∃ m, n ≤ m ∧ m ≤ n+1 ∧ (r.state m).native.pendingInput = none := by
  cases pending : (r.state n).native.pendingInput with
  | none => exact ⟨n, Nat.le_refl _, by omega, pending⟩
  | some item =>
    have valid := r.valid n
    have policy : r.policy n = Original := by simp [Runner.policy]
    have urgent : RuleRunner.NativeUrgency.permits Original (r.state n) (r.event n) := by
      cases tag : r.senderEvent n <;> rw [tag, policy] at valid <;> exact valid.2.2
    have localConfig := (r.configurationIsImmutable n).trans configured
    have handling := (RuleRunner.NativeUrgency.originalSelectsBuffered localConfig pending).mp urgent
    have move := r.nativeStepAt n _ rfl (handlingIsNotSender handling)
    rw [policy] at move
    exact ⟨n+1, by omega, Nat.le_refl _, bufferedHandlingClears move handling⟩

#print axioms ordinaryServiceCutWithinOneEdge

end Engine.V7.Contracts.Proofs.R9ARecovery
