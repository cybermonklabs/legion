import Engine.Proofs.R12a2.RetryCompletes

namespace Engine.V7.Contracts.Proofs.R12a2.ReplyTransport

open Engine.V6 TimedFleet RuleRunner

private theorem workReceiptObserved (r : Runner Original) (k id : Nat)
    (selected : r.event k = .request (.receive id)) (c : RequestTransport.Cursor) (reply : WorkReply)
    (seen : (r.state (k + 1)).request = some c) (identity : c.id = id) (accepted : c.receipt = some reply) :
    ActualSenderReceipt r k (.work id) = some (.work reply) := by
  simp [ActualSenderReceipt, selected, seen, identity, accepted]

private theorem workReceiptLabel (r : Runner Original) (k id : Nat) (reply : ReplyPayload)
    (observed : ActualSenderReceipt r k (.work id) = some reply) : r.event k = .request (.receive id) := by
  unfold ActualSenderReceipt at observed
  generalize r.event k = event at observed ⊢
  generalize (r.state (k + 1)).request = current at observed
  cases event <;> cases current <;> simp at observed
  case request.some action c =>
    cases action <;> simp at observed
    case receive got =>
      by_cases same : got = id
      · rw [same]
      · simp [same] at observed

theorem workReceiptCorrect (r : Runner Original) (boot : Boots r) (n id : Nat) (reply : ReplyPayload)
    (observed : ActualSenderReceipt r n (.work id) = some reply) : DurableReply (r.state n) (.work id) = some reply := by
  have label := workReceiptLabel r n id reply observed
  obtain ⟨payload, c, seen, same, accepted, authority⟩ := RetryCompletes.firedReceive r boot n id label
  have receipt := workReceiptObserved r n id label c payload seen same accepted
  have equality := Option.some.inj (receipt.symm.trans observed)
  subst reply
  change ((fleet (r.state n)).workReplies id).map ReplyPayload.work = _
  rw [authority]
  rfl

private theorem workMoveHistory {f before after p action}
    (edge : RequestTransport.Step .original f before p action after) :
    after.id = before.id ∧
      (after.receipt = none → before.receipt = none ∧ action ≠ .receive after.id) ∧
      (after.timedOut = true → before.timedOut = true ∨ action = .lose after.id ∨ action = .silence after.id) := by
  cases edge <;> simp

private theorem workHistory (r : Runner Original) (boot : Boots r) (n : Nat)
    (c : RequestTransport.Cursor) (atC : (r.state n).request = some c) :
    (c.timedOut = true → ∃ k < n, r.event k = .request (.lose c.id) ∨ r.event k = .request (.silence c.id)) ∧
    (c.receipt = none → ∀ k < n, r.event k ≠ .request (.receive c.id)) := by
  induction n generalizing c with
  | zero =>
    have init := boot.2.2.2.1 c atC
    refine ⟨?_, fun _ _ early => (Nat.not_lt_zero _ early).elim⟩
    rw [init]
    intro impossible
    cases impossible
  | succ n ih =>
    rcases RetryCompletes.cursorEdge r n with same | ⟨before, after, action, pre, post, label, move⟩
    · have past := ih c (same.symm.trans atC)
      refine ⟨?_, ?_⟩
      · intro expired
        obtain ⟨k, earlier, observed⟩ := past.1 expired
        exact ⟨k, by omega, observed⟩
      · intro blank k earlier selected
        by_cases atEdge : k = n
        · subst k
          obtain ⟨reply, next, seen, _, accepted, _⟩ := RetryCompletes.firedReceive r boot n c.id selected
          have sameCursor := Option.some.inj (seen.symm.trans atC)
          subst next
          rw [blank] at accepted
          cases accepted
        · exact past.2 blank k (by omega) selected
    · have same := Option.some.inj (post.symm.trans atC)
      subst c
      obtain ⟨identity, notReceived, expired⟩ := workMoveHistory move
      have past := ih before pre
      refine ⟨?_, ?_⟩
      · intro isExpired
        rcases expired isExpired with already | lost | silent
        · obtain ⟨k, earlier, observed⟩ := past.1 already
          exact ⟨k, by omega, by simpa only [identity] using observed⟩
        · exact ⟨n, Nat.lt_succ_self _, .inl (lost ▸ label)⟩
        · exact ⟨n, Nat.lt_succ_self _, .inr (silent ▸ label)⟩
      · intro blank k earlier selected
        obtain ⟨wasBlank, noEdge⟩ := notReceived blank
        by_cases same : k = n
        · subst k
          exact noEdge (RuleRunner.Event.request.inj (label.symm.trans selected))
        · exact past.2 wasBlank k (by omega) (by simpa only [identity] using selected)

theorem workRetryHistory (r : Runner Original) (boot : Boots r) (n id : Nat)
    (selected : r.event n = .request (.retry id)) :
    (∃ k < n, r.event k = .request (.lose id) ∨ r.event k = .request (.silence id)) ∧
    ∀ k ≤ n, ActualSenderReceipt r k (.work id) = none := by
  obtain ⟨c, next, found, _, move⟩ := r.requestMoveAt n selected
  have original : RequestTransport.Step .original (r.state n).fleet c (r.owner n) (.retry id) next := by
    simpa [Runner.policy] using move
  obtain ⟨blank, expired, identity⟩ := RequestTransport.originalRetryUsesUnansweredSameId original
  subst id
  have history := workHistory r boot n c found
  refine ⟨history.1 expired, ?_⟩
  intro k before
  cases receipt : ActualSenderReceipt r k (.work c.id) with
  | none => rfl
  | some reply =>
    have observed := workReceiptLabel r k c.id reply receipt
    by_cases same : k = n
    · subst k; rw [selected] at observed; cases observed
    · exact (history.2 blank k (by omega) observed).elim

private theorem workExpires {v f before after p action id}
    (move : RequestTransport.Step v f before p action after) (label : action = .lose id ∨ action = .silence id) :
    after.id = id ∧ after.timedOut = true ∧ after.receipt = none := by
  rcases label with rfl | rfl <;> cases move <;> exact ⟨rfl, rfl, by assumption⟩

theorem observedWorkEventuallyReceived (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) (n id : Nat)
    (label : r.event n = .request (.lose id) ∨ r.event n = .request (.silence id))
    (recorded : RequestRecorded (r.state n) (.work id)) :
    ∃ k ≥ n, ∃ reply, ActualSenderReceipt r k (.work id) = some reply ∧ DurableReply (r.state k) (.work id) = some reply := by
  have expires : ∃ c, (r.state (n + 1)).request = some c ∧ c.id = id ∧ c.timedOut = true ∧ c.receipt = none := by
    rcases label with lose | silence
    · obtain ⟨_, c, _, post, move⟩ := r.requestMoveAt n lose
      exact ⟨c, post, workExpires move (.inl rfl)⟩
    · obtain ⟨_, c, _, post, move⟩ := r.requestMoveAt n silence
      exact ⟨c, post, workExpires move (.inr rfl)⟩
  obtain ⟨c, found, same, timeout, blank⟩ := expires
  change (fleet (r.state n)).workRequests id ≠ none at recorded
  cases record : (fleet (r.state n)).workRequests id with
  | none => exact (recorded record).elim
  | some duty =>
    have stored := (R9.canonicalRequestsPersist r n).2 id duty record (n + 1) (Nat.le_succ _)
    obtain ⟨k, later, selected, reply, next, atNext, identity, got, durable, _⟩ :=
      RetryCompletes.certifiedRetryCompletes r input boot causal fair (n + 1) id c duty found same stored timeout blank
    exact ⟨k, by omega, .work reply, workReceiptObserved r k id selected next reply atNext identity got,
      by change ((fleet (r.state k)).workReplies id).map ReplyPayload.work = _; rw [durable]; rfl⟩

#print axioms workReceiptCorrect
#print axioms workRetryHistory
#print axioms observedWorkEventuallyReceived

end Engine.V7.Contracts.Proofs.R12a2.ReplyTransport
