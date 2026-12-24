import Engine.Proofs.Outbox.IssueBasis
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R9.WakeCurrentFrame
import Engine.Proofs.R9.TerminalEnable
import Engine.Proofs.R9A.AttemptDebt

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem currentOrOlderRun (r : Runner Original) (start finish : Nat) (key : EscalationKey)
    (current : (timed (r.state start)).current key) (after : start ≤ finish) :
    (timed (r.state finish)).current key ∨ ∃ row,
      (world (r.state finish)).dispatch.issues key.issue = some row ∧ key.epoch < row.row.basis.epoch := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d with
  | zero => exact Or.inl current
  | succ d prior =>
    rw [← Nat.add_assoc]
    rcases prior with still | ⟨x, stored, older⟩
    · exact R9.currentOrLaterRunEpoch r (start+d) key still
    · obtain ⟨y, later, grows⟩ := issueRunEpochAdvances r (start+d) key.issue x stored (start+d+1) (Nat.le_succ _)
      exact Or.inr ⟨y, later, Nat.lt_of_lt_of_le older grows⟩

private theorem authoredTicketOlderAtTodo (r : Runner Original) (boot : Boots r)
    (n id : Nat) (ticket : StartClock) (stored : (timed (r.state n)).starts id = some ticket)
    (x : Issue) (row : (world (r.state n)).dispatch.issues ticket.key.issue = some x) (todo : x.row.status = .todo) :
    ticket.key.epoch < x.row.basis.epoch := by
  obtain ⟨j, earlier, written⟩ := R9A.startTicketOrigin r boot n id ticket stored
  have current := Ownership.startIntentCurrent r j id ticket.key (R9A.startWrittenHasLabel r j id ticket written)
  rcases currentOrOlderRun r j n ticket.key current (Nat.le_of_lt earlier) with ⟨found, actual, _, active⟩ | ⟨found, actual, older⟩
  · cases Option.some.inj (actual.symm.trans row)
    simp [Issue.active, todo] at active
  · cases Option.some.inj (actual.symm.trans row)
    exact older

/-- Once an issue is permanently todo, an earlier ticket for it cannot
remain pending. The older-attempt retirement service only needs a quiet
native cut, not Envoy connectivity, a running process, or the clock. -/
theorem todoTicketEventuallyNonpending (r : Runner Original) (boot : Boots r) (daemon : DaemonService r)
    (limits : Limits) (config : ∀ n, (r.state n).native.limits = some limits)
    (begin id : Nat) (ticket : StartClock) (original : (timed (r.state begin)).starts id = some ticket)
    (todo : ∀ m ≥ begin, ∃ x, (world (r.state m)).dispatch.issues ticket.key.issue = some x ∧ x.row.status = .todo) :
    ∃ n ≥ begin, ∃ attempt, (world (r.state n)).daemon.attempts id = some attempt ∧ attempt.phase ≠ .pending := by
  apply Classical.byContradiction
  intro never
  have forever (m : Nat) (later : begin ≤ m) :
      (world (r.state m)).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ := by
    obtain ⟨attempt, saved, key, role⟩ := R9A.storedStartHasExactAttempt r boot m id ticket
      (R9A.startTicketPersists r begin id ticket original m later)
    have pending : attempt.phase = .pending := Classical.byContradiction fun notPending =>
      never ⟨m, later, attempt, saved, notPending⟩
    obtain ⟨ak, ar, ap⟩ := attempt
    change ak = ticket.key at key
    change ar = ticket.role at role
    change ap = .pending at pending
    rw [← key, ← role, ← pending]
    exact saved
  have offers (k : Nat) (later : begin ≤ k) : ∃ m ≥ k, ∃ attempt row,
      (world (r.state m)).daemon.attempts id = some attempt ∧
      (world (r.state m)).dispatch.issues attempt.key.issue = some row ∧
      attempt.key.epoch < row.row.basis.epoch ∧ attempt.phase ≠ .ended ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.retireOlder id) := by
    obtain ⟨m, after, quiet⟩ := R9.nextQuietSample r limits k config
    have past := Nat.le_trans later after
    obtain ⟨row, found, ready⟩ := todo m past
    have older := authoredTicketOlderAtTodo r boot m id ticket
      (R9A.startTicketPersists r begin id ticket original m past) row found ready
    have urgency : RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.retireOlder id) := by
      rw [show r.policy m = Original by simp [Runner.policy]]
      exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
    exact ⟨m, after, ⟨ticket.key, ticket.role, .pending⟩, row, forever m past, found, older,
      (by intro impossible; cases impossible), urgency⟩
  obtain ⟨m, later, _, attempt, _, ended⟩ := r.retireOlderWhenRecurring begin id daemon offers
  exact never ⟨m+1, Nat.le_succ_of_le later, { attempt with phase := .ended }, ended, by intro bad; cases bad⟩
theorem todoAddressEventuallyHasNoLiveStart (r : Runner Original) (boot : Boots r) (daemon : DaemonService r)
    (limits : Limits) (config : ∀ n, (r.state n).native.limits = some limits) (begin issue : Nat)
    (addr : NativeDrain.Addr)
    (todo : ∀ m ≥ begin, ∃ x, (world (r.state m)).dispatch.issues issue = some x ∧ x.row.status = .todo) :
    ∃ n ≥ begin, ∀ m ≥ n, NativeDrain.NoLiveStart (timed (r.state m)) issue addr := by
  by_cases live : ∃ m ≥ begin, ∃ ticket, (timed (r.state m)).pending addr.2 ticket ∧ ticket.key.issue = issue
  · obtain ⟨m, later, ticket, pending, scope⟩ := live
    obtain ⟨n, after, attempt, recorded, left⟩ := todoTicketEventuallyNonpending r boot daemon limits config
      m addr.2 ticket pending.1 (fun k past => scope ▸ todo k (Nat.le_trans later past))
    refine ⟨n, Nat.le_trans later after, ?_⟩
    intro k past _ candidate still _
    obtain ⟨a, slot, noPending⟩ := R9A.nonpendingAttemptNeverPending r n addr.2 attempt recorded left k past
    cases Option.some.inj (slot.symm.trans still.2.2)
    exact noPending rfl
  · exact ⟨begin, Nat.le_refl _, fun m later _ ticket pending scope => live ⟨m, later, ticket, pending, scope⟩⟩

#print axioms todoAddressEventuallyHasNoLiveStart


#print axioms todoTicketEventuallyNonpending

end Engine.V7.Contracts.Proofs.Outbox
