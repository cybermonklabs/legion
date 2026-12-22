import Engine.Model

namespace Engine

structure Run where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Action
  valid : ∀ n, Step (state n) (owner n) (event n) (state (n + 1))

/-- Each live assignment eventually has a report present. An earlier report
    can satisfy this predicate; it promises neither a new event nor receipt. -/
def SessionReportEventuallyPresent (run : Run) : Prop :=
  ∀ n a i role, (run.state n).daemon.sessions a = some ⟨i, role, .running⟩ →
    ∃ m ≥ n, ∃ r, (run.state m).agent.reports a = some r

/-- Every committed Dispatch change eventually belongs to the published prefix. -/
def DispatchEventuallyPublishes (run : Run) : Prop :=
  ∀ n k, k < (run.state n).dispatch.changes.length →
    ∃ m ≥ n, k < (run.state m).dispatch.published

/-- No admission premise. A status must actually change, not merely be proposed. -/
def Progress (run : Run) : Prop :=
  ∀ n i v, (run.state n).dispatch.status i = some v → (run.state n).eligible i →
    (run.state n).toldPersonWait i = false →
    ∃ m > n, ∃ w, (run.state m).dispatch.status i = some w ∧ w ≠ v

/-- Draft v2's stronger goal; the same trace refutes this as well. -/
def DoneOrToldPerson (run : Run) : Prop :=
  ∀ n i, (run.state n).eligible i →
    ∃ m ≥ n, (run.state m).dispatch.status i = some .done ∨
      (run.state m).toldPersonWait i = true

/-- Either requester gets a correlated committed or reasoned refusal event. -/
def StatusRequestsEventuallyAnswered (run : Run) : Prop :=
  ∀ n id r, run.event n = .requestStatus id r →
    ∃ m > n, ∃ reply, run.event m = .statusAnswer id r reply

def StableStatus (run : Run) (n : Nat) (i : IssueId) (v : IssueStatus) : Prop :=
  ∀ m ≥ n, (run.state m).dispatch.status i = some v

def MatchingRequest (run : Run) (n : Nat) (i : IssueId) (v : IssueStatus)
    (m : Nat) (id : RequestId) (r : StatusRequest) : Prop :=
  n ≤ m ∧ run.event m = .requestStatus id r ∧ r.issue = i ∧ r.expected = v ∧ r.next ≠ v

/-- Only a status that would otherwise stay put needs a request for this claim. -/
def StationaryIssueEventuallyGetsRequest (run : Run) : Prop :=
  ∀ n i v, (run.state n).eligible i → (run.state n).toldPersonWait i = false →
    StableStatus run n i v → ∃ m id r, MatchingRequest run n i v m id r

/-- A matching non-close request needs no check. If only close requests are
    available, some matching attempt gets its answer while the checks hold.
    No assumption that Dispatch accepts the attempt: the receiver rule proves it. -/
def BlockingChecksEventuallyHoldAtAnswer (run : Run) : Prop :=
  ∀ n i v, StableStatus run n i v →
    (∃ m id r, MatchingRequest run n i v m id r) →
    (¬ ∃ m id r, MatchingRequest run n i v m id r ∧ r.next ≠ .done) →
    ∃ m id r t reply, MatchingRequest run n i v m id r ∧
      m < t ∧ run.event t = .statusAnswer id r reply ∧ (run.state t).dispatch.checksHold i

private theorem applyChangeKeepsStatus {d : DispatchFacts} {i : IssueId} {c : DispatchChange}
    (present : d.status i ≠ none) : (d.applyChange c).status i ≠ none := by
  cases c with
  | status j v =>
    by_cases same : i = j
    · simp [DispatchFacts.applyChange, put, same]
    · simpa [DispatchFacts.applyChange, put, same] using present
  | _ => exact present

private theorem answerKeepsStatus (d : DispatchFacts) (id : RequestId) (r : StatusRequest)
    (reply : StatusReply) (i : IssueId) (present : d.status i ≠ none) :
    (d.answer id r reply).status i ≠ none := by
  cases reply with
  | committed =>
    change (d.applyChange (.status r.issue r.next)).status i ≠ none
    exact applyChangeKeepsStatus present
  | refused => exact present

private theorem stepKeepsStatus {s t : State} {p : Part} {e : Action} {i : IssueId}
    (transition : Step s p e t) (present : s.dispatch.status i ≠ none) :
    t.dispatch.status i ≠ none := by
  cases transition <;> try exact present
  · exact applyChangeKeepsStatus present
  · apply answerKeepsStatus
    exact present

private theorem statusRemainsPresent (run : Run) {n m : Nat} {i : IssueId}
    (initial : (run.state n).dispatch.status i ≠ none) (later : n ≤ m) :
    (run.state m).dispatch.status i ≠ none := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact initial
  | succ k ih => exact stepKeepsStatus (run.valid (n + k)) ih

private theorem matchingAnswerWritesStatus {s t : State} {p : Part} {id : RequestId}
    {r : StatusRequest} {reply : StatusReply}
    (transition : Step s p (.statusAnswer id r reply) t)
    (expected : s.dispatch.status r.issue = some r.expected)
    (checks : r.next = .done → s.dispatch.checksHold r.issue) :
    t.dispatch.status r.issue = some r.next := by
  cases transition
  have valid : s.dispatch.validReply r reply := by assumption
  cases reply with
  | committed => simp [DispatchFacts.answer, DispatchFacts.applyChange, put]
  | refused reason =>
    cases reason with
    | staleStatus => exact (valid expected).elim
    | checksNotHolding => exact (valid.2 (checks valid.1)).elim

/-- The extra premises constrain which events eventually happen, not who writes what.
    Report and publication fairness alone do not establish any of these premises. -/
theorem progressWithObligations (run : Run)
    (answers : StatusRequestsEventuallyAnswered run)
    (requests : StationaryIssueEventuallyGetsRequest run)
    (checks : BlockingChecksEventuallyHoldAtAnswer run) : Progress run := by
  intro n i v initial openIssue noWait
  apply Classical.byContradiction
  intro noChange
  have stable : StableStatus run n i v := by
    intro m later
    by_cases sameTime : m = n
    · simpa [sameTime] using initial
    · have strict : n < m := by omega
      have present := statusRemainsPresent run (n := n) (i := i) (by simp [initial]) later
      cases value : (run.state m).dispatch.status i with
      | none => exact (present value).elim
      | some w =>
        by_cases sameValue : w = v
        · exact congrArg some sameValue
        · exact (noChange ⟨m, strict, w, value, sameValue⟩).elim
  have candidate := requests n i v openIssue noWait stable
  have contradictionAt (sent t : Nat) (id : RequestId) (r : StatusRequest) (reply : StatusReply)
      (matchReq : MatchingRequest run n i v sent id r) (later : sent < t)
      (replyEvent : run.event t = .statusAnswer id r reply)
      (checksAt : r.next = .done → (run.state t).dispatch.checksHold i) : False := by
    obtain ⟨leSent, _, issue, expected, different⟩ := matchReq
    have leTime : n ≤ t := by omega
    have current : (run.state t).dispatch.status r.issue = some r.expected := by
      simpa [issue, expected] using stable t leTime
    have transition := run.valid t
    rw [replyEvent] at transition
    have changed := matchingAnswerWritesStatus transition current (by simpa [issue] using checksAt)
    have newValue : (run.state (t + 1)).dispatch.status i = some r.next := by
      simpa [issue] using changed
    exact noChange ⟨t + 1, by omega, r.next, newValue, different⟩
  by_cases nonClose : ∃ m id r, MatchingRequest run n i v m id r ∧ r.next ≠ .done
  · obtain ⟨m, id, r, matchReq, notDone⟩ := nonClose
    obtain ⟨t, later, reply, replyEvent⟩ := answers m id r matchReq.2.1
    exact contradictionAt m t id r reply matchReq later replyEvent (fun h => (notDone h).elim)
  · obtain ⟨m, id, r, t, reply, matchReq, later, replyEvent, ready⟩ :=
      checks n i v stable candidate nonClose
    exact contradictionAt m t id r reply matchReq later replyEvent (fun _ => ready)

end Engine
