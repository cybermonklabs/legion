import Engine.Proofs.Outbox.DrainProgress
import Engine.Proofs.Outbox.GrantDrainCoverage
import Engine.Proofs.Outbox.StartDrainProgress
import Engine.Proofs.Outbox.TodoDrainCoverage
import Engine.Proofs.Outbox.WorkProgress
import Engine.Proofs.R9.ParentOutbox
import Engine.Proofs.Outbox.Witness
import Engine.Proofs.Outbox.TodoTicketProgress

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem permanentGrantDrainImpossible (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input)
    (dispatch : DispatchService r) (daemon : DaemonService r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (res : Admission.Reservation)
    {id fence epoch : Nat} {old target : OpaqueModeDrain.Mode} (drain : PermanentGrantDrain r res id fence epoch old target) : False := by
  have startSettlement (a : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect) (start : a.1 = .start)
      (saved : ((r.state fence).native.drain.rows res.key.issue).effects a = some effect) :
      ∃ n ≥ fence+1, ∀ m ≥ n, ∃ d, ((r.state m).native.drain.rows res.key.issue).dispositions a = some d := by
    obtain ⟨kind, attempt⟩ := a
    change kind = .start at start
    subst kind
    exact permanentDrainSettlesStart r input boot causal dispatch daemon limits configured res drain drain.keepsMode attempt effect saved
  obtain ⟨covered, after, coverage⟩ := grantDrainCoverageFromStartSettlement r boot dispatch limits configured res
    drain drain.keepsMode startSettlement (fun attempt _ _ =>
      todoAddressEventuallyHasNoLiveStart r boot daemon limits configured (fence+1) res.key.issue
        (.executionGrant, attempt) drain.todo)
  have typed := todoDrainTypedCoverage r boot limits configured res drain
  obtain ⟨n, later, _, selected⟩ := coveredDrainGetsConclusion r boot dispatch limits configured covered res.key.issue epoch old target
    (fun m past => ⟨drain.phase m (Nat.le_trans after past), drain.epochAt m (Nat.le_trans after past)⟩)
    (fun m past => drain.rowEpochAt m (Nat.le_trans after past)) coverage
    (fun m past => typed m (Nat.le_trans after past)) (fun m past => drain.keepsMode m (Nat.le_trans after past))
  exact drain.noExit n (Nat.le_trans after later) selected

theorem grantRepliesProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (dispatch : DispatchService r) (daemon : DaemonService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits) (n id : Nat) (res : Admission.Reservation)
    (sent : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (pending : (fleet (r.state n)).grantReplies id = none) :
    ∃ m ≥ n, (fleet (r.state m)).grantReplies id = none ∧
      (fleet (r.state (m+1))).grantReplies id = some ((fleet (r.state m)).admission.answer res).1 := by
  obtain ⟨m, later, _, _, unanswered, reply⟩ := R9.fairPendingGrantReply r dispatch n id res sent pending (by
    intro k lower neverReplied
    change ∃ m ≥ k, GrantAnswerOffered r m id
    apply Classical.byContradiction
    intro none
    have absent : ∀ m ≥ k, ¬ GrantAnswerOffered r m id := fun m after offered => none ⟨m, after, offered⟩
    obtain ⟨fence, epoch, old, target, drain⟩ := grantStarvationTracesToTodoFence r boot dispatch limits configured n id k lower
      res sent route neverReplied absent
    exact permanentGrantDrainImpossible r input boot causal dispatch daemon limits configured res drain)
  exact ⟨m, later, unanswered, reply⟩

/-- Dispatch writes the exact original reply for a work request or grant;
parent replies preserve the submitted duty or refuse an outdated key. -/
theorem outboxProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (dispatch : DispatchService r) (daemon : DaemonService r)
    (limits : Limits) (initial : (r.state 0).native.limits = some limits) : OutboxProgress r := by
  have configured (n : Nat) : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans initial
  exact ⟨workRepliesProgress r boot dispatch limits configured, R9.parentOutboxProgress r input boot causal dispatch,
    grantRepliesProgress r input boot causal dispatch daemon limits configured⟩

theorem outboxProgressWitness :
    ∃ (r : Runner Original) (input : InputTrace) (limits : Limits) (res : Admission.Reservation),
      Boots r ∧ CausalInputs r input ∧ DispatchService r ∧ DaemonService r ∧
      (r.state 0).native.limits = some limits ∧
      (fleet (r.state 3)).grants 3 = some res ∧ res.route = .needsGrant ∧
      (fleet (r.state 3)).grantReplies 3 = none ∧
      (fleet (r.state 4)).grantReplies 3 = some ((fleet (r.state 3)).admission.answer res).1 ∧ OutboxProgress r := by
  obtain ⟨r, input, limits, res, boot, causal, dispatch, daemon, initial, grant, route, pending, reply⟩ :=
    configuredOutboxPremises
  exact ⟨r, input, limits, res, boot, causal, dispatch, daemon, initial, grant, route, pending, reply,
    outboxProgress r input boot causal dispatch daemon limits initial⟩

#print axioms outboxProgressWitness
#print axioms grantRepliesProgress
#print axioms outboxProgress

end Engine.V7.Contracts.Proofs.Outbox
