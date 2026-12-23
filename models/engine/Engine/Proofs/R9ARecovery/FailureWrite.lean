import Engine.Proofs.R9ARecovery.FailureHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem sentFailureRoute {label : RuleRunner.Event} {e : TimedFleet.Event} {id : SessionId}
    (failure : e = .timeout id ∨ e = .runtimeRefused id) (seen : timedEvent label = some e) :
    label = .fleet e ∨ label = .gap (.fleet e) := by
  cases label <;> try contradiction
  case fleet actual => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap actual =>
    cases actual <;> try contradiction
    exact Or.inr (congrArg (fun event => RuleRunner.Event.gap (.fleet event)) (Option.some.inj seen))
  case acceptReady => rcases failure with rfl | rfl <;> cases seen
  case recoverReady => rcases failure with rfl | rfl <;> cases seen
  case dutyInput duty _ => rcases failure with rfl | rfl <;> cases duty <;> cases seen
  case duties event =>
    rcases failure with rfl | rfl <;> cases event <;> try cases seen
    all_goals cases ‹NativeDuties.Duty› <;> cases seen
  case eligibility =>
    rcases failure with rfl | rfl <;>
      simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem sentFailureTimed {s t : RuleRunner.State} {p label event} {id : SessionId}
    (move : RuleRunner.Step Original s p label t) (failure : event = .timeout id ∨ event = .runtimeRefused id)
    (seen : timedEvent label = some event) : TimedFleet.Step s.fleet p event t.fleet := by
  rcases sentFailureRoute failure seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact actual
      | observed actual => rcases failure with rfl | rfl <;> cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
      · exact actual
      · rcases failure with rfl | rfl <;> cases observed
    | dropChildFailureDuty => rcases failure with impossible | impossible <;> cases impossible
  · cases move
    case gapDropChildFailureDuty => rcases failure with impossible | impossible <;> cases impossible
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem timeoutCut {s t : TimedFleet.State} {p id}
    (move : TimedFleet.Step s p (.timeout id) t) :
    ∃ ticket, s.pending id ticket ∧ t.results id = some (.timedOut s.now) := by
  cases move
  exact ⟨_, by assumption, by simp [put]⟩

private theorem refusalCut {s t : TimedFleet.State} {p id}
    (move : TimedFleet.Step s p (.runtimeRefused id) t) :
    ∃ ticket, s.pending id ticket ∧ t.results id = some (.runtimeRefused s.now) := by
  cases move
  exact ⟨_, by assumption, by simp [put]⟩

private theorem observeFailure {s t : TimedFleet.State} {id ticket edge}
    (known : s.starts id = some ticket) (worker : ticket.role = .worker)
    (missing : s.results id = none) (sent : s.sent id = edge.sent)
    (pending : (NativeDuties.world s).daemon.attempts id = some ⟨ticket.key, .worker, .pending⟩)
    (ended : (NativeDuties.world t).daemon.attempts id = some ⟨ticket.key, .worker, .ended⟩)
    (result : t.results id = some (edge.receipt s.now))
    (cause : t.fleet.engine.failures id = some edge.cause) :
    NativeDuties.failedWorker s t edge id = some ticket.key := by
  have good : ticket.role = .worker ∧ s.results id = none ∧ s.sent id = edge.sent ∧
      (NativeDuties.world s).daemon.attempts id = some ⟨ticket.key, .worker, .pending⟩ ∧
      (NativeDuties.world t).daemon.attempts id = some ⟨ticket.key, .worker, .ended⟩ ∧
      t.results id = some (edge.receipt s.now) ∧ t.fleet.engine.failures id = some edge.cause :=
    ⟨worker, missing, sent, pending, ended, result, cause⟩
  simp only [NativeDuties.failedWorker, known, ite_eq_left good]

private theorem captureSequence (s : NativeDuties.State) {f g : TimedFleet.State} {edge id key}
    (observed : NativeDuties.failedWorker f g edge id = some key) (fresh : s.failures id = none) :
    (s.captureFailedWorker f g edge id).failures id = some ⟨key, s.nextSequence⟩ ∧
    NativeDuties.failureSequenceAt s (s.captureFailedWorker f g edge id) id = some s.nextSequence ∧
    (s.captureFailedWorker f g edge id).consumedFailures id = s.consumedFailures id := by
  simpa only [NativeDuties.State.captureFailedWorker, observed, Option.map_some, Option.getD_some] using
    And.intro (NativeDuties.recordWorkerFailureExactly s id key fresh).1
      (And.intro (NativeDuties.recordWorkerFailureExactly s id key fresh).2.1
        (congrFun (NativeDuties.recordWorkerFailureExactly s id key fresh).2.2.2.2.2 id))

private theorem capturedSentFailure {r : Runner Original} {m id : Nat} {e : TimedFleet.Event}
    {edge : NativeDuties.FailureEdge}
    (configured : (r.state m).native.limits.isSome = true) (seen : Seen r m e)
    (kind : (e = .timeout id ∧ edge = .timeout) ∨ (e = .runtimeRefused id ∧ edge = .runtimeRefusal)) :
    (r.state (m+1)).native.duties = (r.state m).native.duties.captureFailedWorker
      (timed (r.state m)) (timed (r.state (m+1))) edge id ∧
    TimedFleet.Step (timed (r.state m)) (r.owner m) e (timed (r.state (m+1))) := by
  have failed : e = .timeout id ∨ e = .runtimeRefused id := kind.imp And.left And.left
  have route := sentFailureRoute failed seen
  have captured : (r.event m).capturedFleet = some e := by
    rcases route with route | route <;> rw [route] <;> rfl
  have move := r.nativeStepAt m _ rfl (by intro action impossible; rw [impossible] at captured; cases captured)
  have writes := (move.captureEdge configured captured).2.2
  have original : r.policy m = Original := by simp [Runner.policy]
  rw [original] at move
  refine ⟨?_, sentFailureTimed move failed seen⟩
  rcases kind with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ <;> exact writes

/-- All three start-failure outcomes in the contract create one fresh native
sequence at the exact edge, whether the start had been sent or not. -/
theorem configuredWorkerFailureWritesExactSequence (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (origin n issue attempt : Nat) (req : V3.RequestKey)
    (configured : (r.state n).native.limits.isSome = true)
    (failed : WorkerFailureAt r (project r input) origin n issue req attempt) :
    ∃ sequence, (project r input).failureSequence n attempt = some sequence ∧
      (r.state (n+1)).native.duties.failures attempt = some ⟨⟨issue, req.runEpoch⟩, sequence⟩ ∧
      (r.state (n+1)).native.duties.consumedFailures attempt = (r.state n).native.duties.consumedFailures attempt := by
  obtain ⟨_, ticket, _, _, known, key, worker, missing, ended, reason⟩ := failed
  have fresh := missingStartResultHasNoFailureRow r boot attempt n missing
  let s := r.state n
  let t := r.state (n+1)
  have assemble (edge : NativeDuties.FailureEdge)
      (writes : t.native.duties = s.native.duties.captureFailedWorker s.fleet t.fleet edge attempt)
      (observed : NativeDuties.failedWorker s.fleet t.fleet edge attempt = some ticket.key) :
      ∃ sequence, (project r input).failureSequence n attempt = some sequence ∧
        t.native.duties.failures attempt = some ⟨⟨issue, req.runEpoch⟩, sequence⟩ ∧
        t.native.duties.consumedFailures attempt = s.native.duties.consumedFailures attempt := by
    obtain ⟨row, seq, consumed⟩ := captureSequence s.native.duties observed fresh
    refine ⟨s.native.duties.nextSequence, ?_, ?_, ?_⟩
    · change NativeDuties.failureSequenceAt s.native.duties t.native.duties attempt = _
      rw [writes]
      exact seq
    · rw [writes, ← key]
      exact row
    · rw [writes]
      exact consumed
  rcases reason with ⟨expired, sent, _⟩ | ⟨sent, timedOut | refused⟩
  · obtain ⟨_, move⟩ := (projectedQueueExpiry r input n attempt).mp expired
    obtain ⟨_, actual, pending, _, _, after⟩ := move.queueExpiry
    have same := Option.some.inj (known.symm.trans pending.1)
    subst actual
    obtain ⟨result, cause, _⟩ := NativeTiming.queueExpiryEffects s.fleet attempt ticket
    have live : (NativeDuties.world s.fleet).daemon.attempts attempt = some ⟨ticket.key, .worker, .pending⟩ := by
      simpa only [worker] using pending.2.2
    exact assemble .queueExpiry move.expiryFailureRecord (observeFailure known worker missing sent live ended
      (after.symm ▸ result) (after.symm ▸ cause))
  · obtain ⟨seen, cause⟩ := timedOut
    obtain ⟨writes, edge⟩ := capturedSentFailure configured seen (Or.inl ⟨rfl, rfl⟩)
    obtain ⟨actual, pending, result⟩ := timeoutCut edge
    have same := Option.some.inj (known.symm.trans pending.1)
    subst actual
    have live : (NativeDuties.world s.fleet).daemon.attempts attempt = some ⟨ticket.key, .worker, .pending⟩ := by
      simpa only [worker] using pending.2.2
    exact assemble .timeout writes (observeFailure known worker missing sent live ended result cause)
  · obtain ⟨seen, cause⟩ := refused
    obtain ⟨writes, edge⟩ := capturedSentFailure configured seen (Or.inr ⟨rfl, rfl⟩)
    obtain ⟨actual, pending, result⟩ := refusalCut edge
    have same := Option.some.inj (known.symm.trans pending.1)
    subst actual
    have live : (NativeDuties.world s.fleet).daemon.attempts attempt = some ⟨ticket.key, .worker, .pending⟩ := by
      simpa only [worker] using pending.2.2
    exact assemble .runtimeRefusal writes (observeFailure known worker missing sent live ended result cause)

#print axioms configuredWorkerFailureWritesExactSequence

end Engine.V7.Contracts.Proofs.R9ARecovery
