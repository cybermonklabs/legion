import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

/-- At the lost-reply cut, the mutant leaves only input-triggered replay.
Normal publish is closed and receive has no wire copy to consume. -/
theorem noRetryPermitsOnlyRetainedReplay {s : TimedFleet.State} {c t : RequestTransport.Cursor}
    {p : Part} {e : RequestTransport.Event}
    (timedOut : c.timedOut = true) (offWire : c.wire = none)
    (move : RequestTransport.Step .dropsTimedOutRetry s c p e t) :
    ∃ reply, e = .replay c.id reply ∧ c.retained = some reply := by
  cases move
  case publish =>
    have idle : c.timedOut = false := by assumption
    rw [timedOut] at idle
    cases idle
  case replay => exact ⟨_, rfl, by assumption⟩
  case lose =>
    have sent : ∃ reply, c.wire = some reply := ⟨_, by assumption⟩
    obtain ⟨_, found⟩ := sent
    rw [offWire] at found
    cases found
  case silence =>
    have idle : c.timedOut = false := by assumption
    rw [timedOut] at idle
    cases idle
  case receive =>
    have sent : ∃ reply, c.wire = some reply := ⟨_, by assumption⟩
    obtain ⟨_, found⟩ := sent
    rw [offWire] at found
    cases found
  case retry =>
    expose_names
    exact allowed.elim (fun h => (h.2 rfl).elim) (fun h => by cases h.1)

/-- The comparison from a single genuine loss leaves original recovery
available and cannot silently manufacture an answer on the mutant wire. -/
theorem lostWorkReplyRetryCut :
    let c := RequestTransport.lost
    let s := RequestTransport.accepted
    RequestTransport.Step .original s (RequestTransport.onWire .committed)
      .daemon (.lose 5) c ∧
    RequestTransport.Step .dropsTimedOutRetry s (RequestTransport.onWire .committed)
      .daemon (.lose 5) c ∧
    RequestTransport.Step .original s c .daemon (.retry 5) RequestTransport.retried ∧
    RequestTransport.Step .original s RequestTransport.resent .daemon (.receive 5)
      (RequestTransport.seen .committed) ∧
    (∀ p e t, RequestTransport.Step .dropsTimedOutRetry s c p e t → e = .replay 5 .committed) := by
  obtain ⟨_, lose, retry, _, receive, _⟩ := RequestTransport.lostAnswerRetriesSameId
  refine ⟨lose, .lose _ _ rfl rfl, retry, receive, ?_⟩
  intro p e t step
  obtain ⟨reply, taken, same⟩ := noRetryPermitsOnlyRetainedReplay rfl rfl step
  have sameReply : WorkReply.committed = reply := Option.some.inj same
  subst reply
  exact taken

/-- A run with the actual timed-out request but no corresponding receipt
contradicts the original theorem's retry progress clause. -/
theorem noWireReceiptRefutesRequests {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id : Nat} {c : RequestTransport.Cursor} {duty : DispatchDuty}
    (cursor : (r.state n).request = some c) (same : c.id = id)
    (pending : (fleet (r.state n)).workRequests id = some duty)
    (timedOut : c.timedOut = true) (unseen : c.receipt = none)
    (noReceipt : ∀ k ≥ n, r.event k ≠ .request (.receive id)) : ¬ Requests r b := by
  intro correct
  obtain ⟨k, later, received, _⟩ := correct.2.2.2.1 n id c duty cursor same pending timedOut unseen
  exact noReceipt k later received

private theorem noReplayKeepsCursor {rules : Rules} {s t : RuleRunner.State} {p e c}
    (selected : rules.request = .dropsTimedOutRetry)
    (atCut : s.request = some c) (timedOut : c.timedOut = true) (offWire : c.wire = none)
    (noReplay : ∀ id reply, e ≠ .request (.replay id reply))
    (move : RuleRunner.Step rules s p e t) : t.request = some c := by
  cases move <;> try exact atCut
  case request =>
    expose_names
    have same := Option.some.inj (atCut.symm.trans tracked)
    subst cursor
    rw [selected] at move
    obtain ⟨reply, label, _⟩ := noRetryPermitsOnlyRetainedReplay timedOut offWire move
    exact (noReplay _ reply (congrArg RuleRunner.Event.request label)).elim

/-- In a run with no replay arrival, the expired cursor stays off the wire.
The selected omission therefore disables the service opportunity rather
than asking fairness to ignore an enabled retry. -/
theorem noRetryCursorPersists {r : Runner { request := .dropsTimedOutRetry }} {n : Nat}
    {c : RequestTransport.Cursor} (tracked : (r.state n).request = some c)
    (timedOut : c.timedOut = true) (offWire : c.wire = none)
    (selected : ∀ k ≥ n, (r.policy k).request = .dropsTimedOutRetry)
    (noReplay : ∀ k ≥ n, ∀ id reply, r.event k ≠ .request (.replay id reply)) :
    ∀ k ≥ n, (r.state k).request = some c := by
  intro k later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  induction d with
  | zero => exact tracked
  | succ d ih =>
    have past : n ≤ n + d := Nat.le_add_right .. 
    have composed := r.valid (n + d)
    cases tag : r.senderEvent (n + d) with
    | none =>
      rw [tag] at composed
      exact noReplayKeepsCursor (selected _ past) (ih past) timedOut offWire (noReplay _ past) composed.1
    | some action =>
      rw [tag] at composed
      exact (congrArg RuleRunner.State.request composed.2.1.1).trans (ih past)

#print axioms noRetryCursorPersists

#print axioms noRetryPermitsOnlyRetainedReplay
#print axioms lostWorkReplyRetryCut
#print axioms noWireReceiptRefutesRequests

/-- Lifts the actual work request wire edge without changing the fleet,
possibly empty mailbox, or any part of the execution that authored the reply. -/
theorem rawReplyStepComposes {rules : Rules} {s : RuleRunner.State}
    {before after : RequestTransport.Cursor} {owner : Part} {e : RequestTransport.Event}
    (cursor : s.request = some before) (unbuffered : s.native.pendingInput = none)
    (wire : RequestTransport.Step rules.request s.fleet before owner e after)
    (sender : RuleRunner.SenderState) :
    ComposedStep rules s sender owner (.request e) none { s with request := some after } sender := by
  refine ⟨.request _ cursor wire, rfl, ?_⟩
  simp [RuleRunner.NativeUrgency.permits, RuleRunner.Rules.allowsNormal, unbuffered]

/-- The concrete in-flight committed reply is lost on the identical edge
under either policy. At the resulting cut the exact original retry is
enabled and the selected mutant only permits the separately scripted replay. -/
theorem configuredLostReplyFork (s : RuleRunner.State)
    (accepted : s.fleet = RequestTransport.accepted)
    (mounted : s.request = some (RequestTransport.onWire .committed))
    (unbuffered : s.native.pendingInput = none) (sender : RuleRunner.SenderState) :
    let lost := { s with request := some RequestTransport.lost }
    ComposedStep Original s sender .daemon (.request (.lose 5)) none lost sender ∧
    ComposedStep { request := .dropsTimedOutRetry } s sender .daemon (.request (.lose 5)) none lost sender ∧
    ComposedStep Original lost sender .daemon (.request (.retry 5)) none
      { lost with request := some RequestTransport.retried } sender ∧
    (∀ owner event t, RuleRunner.Step { request := .dropsTimedOutRetry } lost owner (.request event) t →
      event = .replay 5 .committed) := by
  intro lost
  obtain ⟨original, bad, retry, _, stuck⟩ := lostWorkReplyRetryCut
  have exactOriginal : RequestTransport.Step .original s.fleet (RequestTransport.onWire .committed)
      .daemon (.lose 5) RequestTransport.lost := accepted.symm ▸ original
  have exactBad : RequestTransport.Step .dropsTimedOutRetry s.fleet (RequestTransport.onWire .committed)
      .daemon (.lose 5) RequestTransport.lost := accepted.symm ▸ bad
  have exactRetry : RequestTransport.Step .original lost.fleet RequestTransport.lost
      .daemon (.retry 5) RequestTransport.retried := accepted.symm ▸ retry
  refine ⟨rawReplyStepComposes (rules := Original) mounted unbuffered exactOriginal sender,
    rawReplyStepComposes (rules := { request := .dropsTimedOutRetry }) mounted unbuffered exactBad sender,
    rawReplyStepComposes (rules := Original) (s := lost) rfl unbuffered exactRetry sender, ?_⟩
  intro owner event t step
  have requestStep {before after : RuleRunner.State} {part action}
      (move : RuleRunner.Step { request := .dropsTimedOutRetry } before part (.request action) after) :
      ∃ c d, before.request = some c ∧ RequestTransport.Step .dropsTimedOutRetry before.fleet c part action d := by
    cases move
    exact ⟨_, _, by assumption, by assumption⟩
  obtain ⟨c, d, before, edge⟩ := requestStep step
  have same : RequestTransport.lost = c := Option.some.inj before
  subst c
  exact stuck owner event d (accepted ▸ edge)

#print axioms rawReplyStepComposes
#print axioms configuredLostReplyFork

/-- An omitted retry cannot be hidden by a copied or unsolicited reply:
on a fitted script with no retained-replay arrival, neither retry nor
receive can occur on the selected lost cursor at any later sample. -/
theorem fittedLossWithoutReplayRefutesRequests
    (r : Runner { request := .dropsTimedOutRetry }) (input : InputTrace)
    (fits : FitsInputs r input) (n : Nat) (c : RequestTransport.Cursor) (duty : DispatchDuty)
    (cursor : (r.state n).request = some c) (timedOut : c.timedOut = true)
    (offWire : c.wire = none) (unseen : c.receipt = none)
    (pending : (fleet (r.state n)).workRequests c.id = some duty)
    (mutated : r.originalUntil ≤ n)
    (script : ∀ k ≥ n, ∀ id reply, input.at k ≠ some (.workReplyReplay id reply)) :
    (∀ k ≥ n, r.event k ≠ .request (.retry c.id) ∧ r.event k ≠ .request (.receive c.id)) ∧
      ¬ Requests r (project r input) := by
  have selected (k : Nat) (later : n ≤ k) : (r.policy k).request = .dropsTimedOutRetry := by
    have active : ¬ k < r.originalUntil := Nat.not_lt_of_ge (Nat.le_trans mutated later)
    simp [Runner.policy, active]
  have noReplay (k : Nat) (later : n ≤ k) (id : Nat) (reply : WorkReply) :
      r.event k ≠ .request (.replay id reply) :=
    fun fired => script k later id reply ((fittedWorkReplyReplay r input fits k id reply).mpr fired)
  have stable := noRetryCursorPersists cursor timedOut offWire selected noReplay
  have selectedEdge (k : Nat) (later : n ≤ k) (act : RequestTransport.Event)
      (taken : r.event k = .request act) : ∃ reply, act = .replay c.id reply := by
    obtain ⟨before, after, found, _, step⟩ := r.requestMoveAt k taken
    have same : c = before := Option.some.inj ((stable k later).symm.trans found)
    subst before
    rw [selected k later] at step
    obtain ⟨reply, label, _⟩ := noRetryPermitsOnlyRetainedReplay timedOut offWire step
    exact ⟨reply, label⟩
  have noLater (k : Nat) (later : n ≤ k) :
      r.event k ≠ .request (.retry c.id) ∧ r.event k ≠ .request (.receive c.id) := by
    constructor
    · intro taken
      obtain ⟨_, label⟩ := selectedEdge k later _ taken
      cases label
    · intro taken
      obtain ⟨_, label⟩ := selectedEdge k later _ taken
      cases label
  exact ⟨noLater, noWireReceiptRefutesRequests cursor rfl pending timedOut unseen
    (fun k later => (noLater k later).2)⟩

#print axioms fittedLossWithoutReplayRefutesRequests

/-- Once the original sender has accepted its reply, no tracked operation
on that cursor is eligible. This also excludes a late retained replay. -/
theorem originalReceiptClosesTransport {s t : RuleRunner.State} {p event}
    {c : RequestTransport.Cursor} {reply : WorkReply} (cursor : s.request = some c)
    (received : c.receipt = some reply) :
    ¬ RuleRunner.Step Original s p (.request event) t := by
  intro edge
  cases edge
  expose_names
  have exactCursor := Option.some.inj (cursor.symm.trans tracked)
  cases exactCursor
  have unanswered : c.receipt = none := by
    cases move <;> try assumption
    case retry =>
      expose_names
      exact (allowed.resolve_right (by intro fault; cases fault.1)).1.1
  cases received.symm.trans unanswered

/-- The weakened retry permits the exact already-answered request to be
resubmitted after its durable refusal has been consumed. -/
theorem retainedRefusalCanBeRetried {s : RuleRunner.State} {c : RequestTransport.Cursor}
    {duty : DispatchDuty} (cursor : s.request = some c)
    (pending : (fleet s).workRequests c.id = some duty) (refused : c.receipt = some .preconditionFailed) :
    RuleRunner.Step { request := .removesRetryContract } s .daemon (.request (.retry c.id))
      { s with request := some { c with timedOut := false } } :=
  .request _ cursor (.retry _ c.id duty pending (Or.inr ⟨rfl, Or.inl ⟨refused, rfl⟩⟩))

theorem invalidRetryRefutesRequests {rules : Rules} (r : Runner rules) (b : Boundary)
    (n id : Nat) {c : RequestTransport.Cursor} (cursor : (r.state n).request = some c)
    (retry : r.event n = .request (.retry id)) (invalid : ¬ c.retryValid id) : ¬ Requests r b := by
  intro property
  obtain ⟨other, found, eq, unseen, timed⟩ := property.2.2.1 n id retry
  have exactCursor := Option.some.inj (cursor.symm.trans found)
  subst other
  exact invalid ⟨unseen, timed, eq.symm⟩

#print axioms originalReceiptClosesTransport
#print axioms retainedRefusalCanBeRetried
#print axioms invalidRetryRefutesRequests

end Engine.V7.Proofs.R12b
