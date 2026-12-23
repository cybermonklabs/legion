import Engine.Contracts
import Engine.Proofs.R9A.DrainBootService
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.Ownership.AuthorHistory
import Engine.Proofs.Outbox.WorkReceipts
import Engine.Proofs.R9.TerminalLifetime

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
      let stamp : OpaqueModeDrain.Effect := ⟨id, .personAsk, NativeDrain.issueMode prior, prior.modeEpoch⟩
      ((r.state n).native.drain.rows issue).effects (.personAsk, id) = none ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) issue).activeAt prior stamp ∧
      ((r.state (n+1)).native.drain.rows issue).effects (.personAsk, id) = some stamp := by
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
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at step
  obtain ⟨permits, effect, _⟩ := step.captureEdge configured selected
  obtain ⟨_, empty, prior, known, active⟩ := permits.2.1 issue (.personAsk, id) mark captured
  have exactRow := Option.some.inj (found.symm.trans known)
  subst prior
  refine ⟨ask, row, authored, scope, found, empty, active, ?_⟩
  rw [effect]
  change (NativeDrain.captureQueue _ _ _ event issue (.personAsk, id)).orElse _ = some mark
  rw [captured]
  rfl

#print axioms askIntentCapturesExactNativeStamp

private theorem unpublishedAskCannotCaptureReceipt (f g : TimedFleet.State) (event : TimedFleet.Event)
    (issue id : Nat) (missing : (NativeDrain.world g).dispatch.personAsks id = none) :
    NativeDrain.captureCommit f g event issue (.personAsk, id) = false := by
  cases event <;> try rfl
  case base action =>
    cases action <;> try rfl
    case admission | work | terminal =>
      rename_i action
      cases action <;> rfl
    case engine action =>
      cases action <;> try rfl
      case engine action =>
        cases action <;> try rfl
        case commitAsk => simp [NativeDrain.captureCommit, missing]

/-- The receipt cannot appear from authored intent, replay or another
kind's outcome. It requires an actual publication in the history. -/
theorem unpublishedAskHasNoReceipt (r : Runner Original) (boot : Boots r) (n issue id : Nat)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (unpublished : ∀ m ≤ n, (world (r.state m)).dispatch.personAsks id = none) :
    ((r.state n).native.drain.rows issue).receipts (.personAsk, id) = none := by
  induction n with
  | zero =>
    exact congrArg (fun s : RuleRunner.NativeState => (s.drain.rows issue).receipts (.personAsk, id))
      boot.2.2.2.2.2
  | succ n prior =>
    have previous := prior (fun m before => unpublished m (Nat.le_succ_of_le before))
    have valid := r.valid n
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1]
      exact previous
    | none =>
      rw [sender] at valid
      have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := valid.1
      have policy : r.policy n = Original := by simp [Runner.policy]
      rw [policy] at move
      cases seen : (r.event n).capturedFleet with
      | none =>
        rw [Outbox.uncapturedKeepsReceipts move seen issue]
        exact previous
      | some event =>
        have sampled : (r.state n).native.limits.isSome = true := by
          rw [r.configurationIsImmutable, configured]
          rfl
        rw [(move.captureEdge sampled seen).2.1]
        have noWrite := unpublishedAskCannotCaptureReceipt (timed (r.state n)) (timed (r.state (n+1)))
          event issue id (unpublished (n+1) (Nat.le_refl _))
        simpa [NativeDrain.State.afterFleet, noWrite] using previous

#print axioms unpublishedAskHasNoReceipt

/-- For a surviving active authoring window, a published row either already
has its exact receipt or the real Dispatch handler must write it. This
separates publication progress from the distinct cutover outcomes. -/
theorem survivingAskWindowHasDisposition (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (service : DispatchService r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (ask : PersonAsk) (stamp : OpaqueModeDrain.Effect)
    (intent : (project r input).actionIntent n issue (.ask id))
    (origin : (world (r.state (n+1))).agents.personAskIntents id = some ask)
    (window : ∀ m ≥ n+1,
      let s := r.state m
      (s.native.drain.rows ask.key.issue).effects (.personAsk, id) = some stamp ∧
        (s.native.drain.rows ask.key.issue).dispositions (.personAsk, id) = none ∧
        ∃ row, (world s).dispatch.issues ask.key.issue = some row ∧ ask.key = row.key ask.key.issue ∧
          let ledger := s.native.drain.ledger s.fleet ask.key.issue
          ledger.phase = .active stamp.mode ∧ ledger.epoch = stamp.epoch ∧
            row.modeEpoch = stamp.epoch ∧ NativeDrain.issueMode row = stamp.mode) :
    ∃ m ≥ n, DispositionAt r (project r input) (n+1) m issue (.ask id) .committed := by
  by_cases published : ∃ m, (world (r.state m)).dispatch.personAsks id ≠ none
  · obtain ⟨atSample, recorded⟩ := published
    obtain ⟨m, later, _, receipt⟩ := publishedAskHasExactReceipt r input boot n atSample issue id intent recorded
    exact ⟨m, Nat.le_of_lt later, receipt⟩
  · have absent (m : Nat) : (world (r.state m)).dispatch.personAsks id = none :=
      Classical.byContradiction fun written => published ⟨m, written⟩
    have scope : ask.key.issue = issue := by
      change _ ∧ ∃ a, (world (r.state (n+1))).agents.personAskIntents id = some a ∧ a.key.issue = issue at intent
      obtain ⟨_, a, stored, sameIssue⟩ := intent
      have exactAsk : ask = a := Option.some.inj (origin.symm.trans stored)
      subst a
      exact sameIssue
    obtain ⟨m, later, receipt⟩ := stableNativeAskPublishes r input boot limits configured service (n+1) id ask stamp (by
      intro m after
      obtain ⟨captured, undisposed, row, found, key, active⟩ := window m after
      exact ⟨R9A.existingIssueKeepsMode r boot m ask.key.issue row found,
        authoredAskPersists r (n+1) m id after ask origin, absent m, captured,
        unpublishedAskHasNoReceipt r boot m ask.key.issue id configured (fun k _ => absent k),
        undisposed, row, found, key, active⟩)
    rw [scope] at receipt
    exact ⟨m, Nat.le_trans (Nat.le_succ n) later, receipt⟩

#print axioms survivingAskWindowHasDisposition

/-- Without a mode-epoch change, the issued native stamp remains serviceable.
A real run replacement is credited separately from ask publication. -/
theorem askRecordsOutcomeWithoutFence (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (service : DispatchService r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat) (initial : Issue)
    (intent : (project r input).actionIntent n issue (.ask id))
    (known : (world (r.state n)).dispatch.issues issue = some initial)
    (sameEpoch : ∀ m ≥ n, ∀ row, (world (r.state m)).dispatch.issues issue = some row →
      row.modeEpoch = initial.modeEpoch) :
    ∃ m ≥ n, ∃ disposition, DispositionAt r (project r input) (n+1) m issue (.ask id) disposition := by
  have cfg : (r.state n).native.limits.isSome = true := by
    rw [r.configurationIsImmutable, configured]
    rfl
  obtain ⟨ask, prior, authored, scope, original, empty, active, written⟩ :=
    askIntentCapturesExactNativeStamp r input boot n issue id cfg intent
  have same := Option.some.inj (known.symm.trans original)
  subst prior
  by_cases replaced : ∃ m ≥ n+1, IssueReplaced r m ask.key
  · obtain ⟨m, later, moved⟩ := replaced
    exact ⟨m, by omega, .obsolete, ask.key, ⟨ask, authored, rfl, scope⟩, moved⟩
  · let stamp : OpaqueModeDrain.Effect := ⟨id, .personAsk, NativeDrain.issueMode initial, initial.modeEpoch⟩
    let address : NativeDrain.Addr := (.personAsk, id)
    have rowAt (m : Nat) (later : n ≤ m) :
        ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧ row.modeEpoch = stamp.epoch := by
      obtain ⟨row, present, _⟩ :=
        R9.issueModeEpochNeverBackwards r limits configured n issue initial known m later
      exact ⟨row, present, sameEpoch m later row present⟩
    have untouched := (R9.nativeRowsHaveProvenance r boot n issue address empty).2
    have window (k : Nat) :
        let s := r.state (n+k)
        (s.native.drain.rows issue).dispositions address = none ∧
        (s.native.drain.ledger s.fleet issue).phase = .active stamp.mode ∧
        (s.native.drain.ledger s.fleet issue).epoch = stamp.epoch ∧
        ∃ row, (world s).dispatch.issues issue = some row ∧ row.modeEpoch = stamp.epoch ∧
          NativeDrain.issueMode row = stamp.mode := by
      induction k with
      | zero => exact ⟨untouched, active.2.1, active.2.2.1, initial, known, rfl, rfl⟩
      | succ k previous =>
        obtain ⟨missing, phase, epoch, row, before, modeEpoch, mode⟩ := previous
        obtain ⟨next, after, same⟩ := rowAt (n+(k+1)) (by omega)
        have equal : next.modeEpoch = row.modeEpoch := same.trans modeEpoch.symm
        have step := R9.composedWindow configured address stamp.mode (by intro _ impossible; cases impossible)
          phase before after equal
        exact ⟨step.1.2.2.trans missing, step.1.1.trans phase, step.1.2.1.trans epoch,
          next, after, same, step.2.trans mode⟩
    obtain ⟨m, later, disposition⟩ := survivingAskWindowHasDisposition r input boot service limits
      configured n issue id ask stamp intent authored (by
        intro cut after
        obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show n ≤ cut by omega)
        obtain ⟨missing, phase, epoch, row, present, rowEpoch, mode⟩ := window k
        have rowKey : ask.key = row.key ask.key.issue := Classical.byContradiction fun different => by
          apply replaced
          refine ⟨n+k, after, row, ?_, Or.inr (Or.inr different)⟩
          simpa only [scope] using present
        have saved := R9.queuedEffectPersists r (n+1) issue address stamp written (n+k) after
        rw [scope]
        exact ⟨saved, missing, row, present, by simpa only [scope] using rowKey, phase, epoch, rowEpoch, mode⟩)
    exact ⟨m, later, .committed, disposition⟩

#print axioms askRecordsOutcomeWithoutFence

end Engine.V7.Contracts.Proofs.R9ARecovery
