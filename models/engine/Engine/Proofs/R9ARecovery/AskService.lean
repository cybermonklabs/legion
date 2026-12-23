import Engine.Contracts
import Engine.Proofs.R9A.DrainBootService
import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.Ownership.AuthorHistory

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
    have policy : r.policy n = Original := by simp [Runner.policy]
    have observed : RuleRunner.NativeUrgency.permits (r.policy n) (r.state n) (r.event n) := by
      have valid := r.valid n
      change ComposedStep (r.policy n) _ _ _ _ _ _ _ at valid
      unfold ComposedStep at valid
      split at valid <;> exact valid.2.2
    have urgent : RuleRunner.NativeUrgency.permits Original (r.state n) (r.event n) :=
      by simpa only [policy] using observed
    have localConfig := (r.configurationIsImmutable n).trans configured
    have handling := (RuleRunner.NativeUrgency.originalSelectsBuffered localConfig pending).mp urgent
    have move := r.nativeStepAt n _ rfl (handlingIsNotSender handling)
    rw [policy] at move
    exact ⟨n+1, by omega, Nat.le_refl _, bufferedHandlingClears move handling⟩

#print axioms ordinaryServiceCutWithinOneEdge

/-- The dispatch handler is enabled for this unpublished ask while the exact
source stamp is active and intact, even when the daemon's feed has a gap. -/
theorem activeNativeAskCommitEnabled (s : RuleRunner.State) (limits : Limits) (id : Nat)
    (ask : PersonAsk) (row : Issue) (stamp : OpaqueModeDrain.Effect)
    (configured : s.native.limits = some limits) (unbuffered : s.native.pendingInput = none)
    (coherent : s.keepsMode s.fleet) (authored : (world s).agents.personAskIntents id = some ask)
    (fresh : (world s).dispatch.personAsks id = none)
    (found : (world s).dispatch.issues ask.key.issue = some row) (key : ask.key = row.key ask.key.issue)
    (captured : (s.native.drain.rows ask.key.issue).effects (.personAsk, id) = some stamp)
    (active : (s.native.drain.ledger s.fleet ask.key.issue).activeAt row stamp)
    (unanswered : (s.native.drain.rows ask.key.issue).receipts (.personAsk, id) = none)
    (undisposed : (s.native.drain.rows ask.key.issue).dispositions (.personAsk, id) = none) :
    ∃ event t, timedEvent event = some (askCommit id) ∧
      RuleRunner.Step Original s .dispatch event t ∧ RuleRunner.NativeUrgency.permits Original s event := by
  let w := world s
  let after := { w with dispatch := { w.dispatch with personAsks := put w.dispatch.personAsks id (some ask) } }
  let action : Fleet.Action := .engine (.engine (.commitAsk id))
  let f := s.fleet.afterBase action { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := after } }
  have worldMove : Move w .dispatch (.commitAsk id) after := .commitAsk w id ask row authored found key fresh
  have timedMove : TimedFleet.Step s.fleet .dispatch (askCommit id) f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ worldMove rfl) trivial trivial) trivial trivial
  have kept : s.keepsMode f := coherent
  have native : Original.permitsNativeFleet s (askCommit id) f :=
    by simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, unbuffered]
  have drain : Original.permitsDrainFleet s (askCommit id) f := by
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ x existsRow => ⟨x, existsRow, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro issue ⟨kind, request⟩ wrote
      cases kind <;> try cases wrote
      change (decide (id = request ∧ (world s).dispatch.personAsks request = none) &&
        ((put (world s).dispatch.personAsks id (some ask)) request).any (fun a => decide (a.key.issue = issue))) =
        true at wrote
      by_cases same : id = request
      · subst request
        have scope : ask.key.issue = issue := by simpa [put, fresh] using wrote
        subst issue
        refine ⟨?_, fun absent => by rw [captured] at absent; cases absent⟩
        intro actual seen
        have sameEffect := Option.some.inj (captured.symm.trans seen)
        subst actual
        exact ⟨row, found, Or.inl active, unanswered, undisposed, trivial⟩
      · simp [same] at wrote
  have urgent : ∀ e, RuleRunner.NativeUrgency.permits Original s e :=
    fun _ => Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, unbuffered]))
  cases route : s.gap with
  | none =>
    exact ⟨.fleet (askCommit id), _, rfl,
      .fleet s (.native timedMove) (RuleRunner.State.keepsModeAtOfKeepsMode kept) route
        trivial (Or.inl rfl) native drain, urgent _⟩
  | some cursor =>
    have edge : GapControls.Step Original.gap (cursor.withFleet s.fleet) .dispatch
        (.fleet (askCommit id)) ((cursor.withFleet s.fleet).afterFleet .dispatch f) :=
      .native _ timedMove (Or.inl (by decide)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet (askCommit id)) f :=
      by simpa [RuleRunner.Rules.permitsNativeGap, configured] using native
    have drainGap : Original.permitsDrainGap s (.fleet (askCommit id)) f :=
      by simpa [RuleRunner.Rules.permitsDrainGap, configured] using drain
    exact ⟨.gap (.fleet (askCommit id)), _, rfl,
      .gap s route edge (RuleRunner.State.keepsModeAtOfKeepsMode kept)
        (Or.inl rfl) nativeGap drainGap, urgent _⟩

#print axioms activeNativeAskCommitEnabled

/-- Even reconnects and urgent buffered inputs cannot indefinitely defer an
unpublished ask whose exact source remains active. -/
theorem stableNativeAskPublishes (r : Runner Original) (input : InputTrace) (boot : Boots r) (bootLimits : Limits)
    (configured : (r.state 0).native.limits = some bootLimits) (service : DispatchService r)
    (n id : Nat) (ask : PersonAsk) (stamp : OpaqueModeDrain.Effect)
    (kept : ∀ m ≥ n,
      let s := r.state m
      s.keepsMode s.fleet ∧ (world s).agents.personAskIntents id = some ask ∧
        (world s).dispatch.personAsks id = none ∧
        (s.native.drain.rows ask.key.issue).effects (.personAsk, id) = some stamp ∧
        (s.native.drain.rows ask.key.issue).receipts (.personAsk, id) = none ∧
        (s.native.drain.rows ask.key.issue).dispositions (.personAsk, id) = none ∧
        ∃ row, (world s).dispatch.issues ask.key.issue = some row ∧ ask.key = row.key ask.key.issue ∧
          let ledger := s.native.drain.ledger s.fleet ask.key.issue
          ledger.phase = .active stamp.mode ∧ ledger.epoch = stamp.epoch ∧
            row.modeEpoch = stamp.epoch ∧ NativeDrain.issueMode row = stamp.mode) :
    ∃ m ≥ n, (project r input).actionReceipt m ask.key.issue (.ask id) := by
  refine recurringAskPublicationIsServiced r input service n id ask (fun m later => (kept m later).2.1) ?_
  intro k after
  obtain ⟨m, later, quiet, live⟩ := R9A.eventuallyQuietLiveDrain r boot service configured k ask.key.issue
    (fun j later => (kept j (Nat.le_trans after later)).1)
  obtain ⟨coherent, authored, fresh, captured, unanswered, undisposed, row, found, key, active⟩ :=
    kept m (Nat.le_trans after later)
  have fixed := (r.configurationIsImmutable m).trans configured
  obtain ⟨event, t, label, move, urgent⟩ :=
    activeNativeAskCommitEnabled (r.state m) bootLimits id ask row stamp fixed quiet
      coherent authored fresh found key captured ⟨live, active⟩ unanswered undisposed
  have policy : r.policy m = Original := by simp [Runner.policy]
  exact ⟨m, later, event, t, label,
    by simpa only [policy] using move, by simpa only [policy] using urgent⟩

#print axioms stableNativeAskPublishes

/-- The projected ask intent is the actual authoring edge. On a configured
run that same edge saves its typed native stamp before any later fence. -/
theorem askIntentCapturesExactNativeStamp (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n issue id : Nat) (configured : (r.state n).native.limits.isSome = true)
    (intent : (project r input).actionIntent n issue (.ask id)) :
    ∃ ask prior, (world (r.state (n+1))).agents.personAskIntents id = some ask ∧ ask.key.issue = issue ∧
      (world (r.state n)).dispatch.issues issue = some prior ∧
      ((r.state (n+1)).native.drain.rows issue).effects (.personAsk, id) =
        some ⟨id, .personAsk, NativeDrain.issueMode prior, prior.modeEpoch⟩ := by
  change (world (r.state n)).agents.personAskIntents id = none ∧
    ∃ ask, (world (r.state (n+1))).agents.personAskIntents id = some ask ∧ ask.key.issue = issue at intent
  obtain ⟨absent, ask, authored, scope⟩ := intent
  obtain ⟨j, prior, actor, row, selected, found, fresh, wrote⟩ :=
    Ownership.askHistory r boot (n+1) id ask authored
  have exactEdge : j = n := by
    by_cases same : j = n
    · exact same
    · have old := authoredAskPersists r (j+1) n id (by omega) ask wrote
      rw [absent] at old
      cases old
  subst j
  rw [scope] at found
  let mark : OpaqueModeDrain.Effect := ⟨id, .personAsk, NativeDrain.issueMode row, row.modeEpoch⟩
  let event : TimedFleet.Event := .base (.engine (.engine (.authorAsk id actor)))
  have captured : NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n))
      (timed (r.state (n+1))) event issue (.personAsk, id) = some mark := by
    change (if decide (id = id ∧ (world (r.state n)).agents.personAskIntents id = none) &&
      ((world (r.state (n+1))).agents.personAskIntents id).any (fun a => decide (a.key.issue = issue)) then
        ((world (r.state n)).dispatch.issues issue).map
          (fun x => (⟨id, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = _
    simp [absent, authored, scope, found, mark]
  have step := r.nativeStepAt n _ rfl (by intro a wrong; rw [wrong] at selected; cases selected)
  have effect := (step.captureEdge configured selected).2.1
  refine ⟨ask, row, authored, scope, found, ?_⟩
  rw [effect]
  change (NativeDrain.captureQueue _ _ _ event issue (.personAsk, id)).orElse _ = some mark
  rw [captured]
  rfl

#print axioms askIntentCapturesExactNativeStamp

end Engine.V7.Contracts.Proofs.R9ARecovery
