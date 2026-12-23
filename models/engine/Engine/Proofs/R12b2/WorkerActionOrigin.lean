import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

private theorem writeWorkKeepsEarlier {row authority writer key req old next}
    (written : V3.writeWork row authority writer key req old = some next) :
    ∀ k work, old k = some work → next k = some work := by
  intro k work known
  unfold V3.writeWork at written
  split at written
  · split at written
    · rename_i absent
      cases Option.some.inj written
      by_cases same : k = key
      · subst k
        rw [absent] at known
        cases known
      · rw [put, ite_eq_right same]
        exact known
    · split at written
      · cases Option.some.inj written
        exact known
      · cases written
  · cases written

/-- Committing new work never changes the payload at a previously written
request key: in particular that key cannot be assigned to a second worker. -/
theorem worldOriginalWorkAssignmentPersists {before after : World} {p e}
    (step : Move before p e after) (issue : IssueId) (key : V3.RequestKey) (work : V3.WorkRequest)
    (known : before.dispatch.work issue key = some work) : after.dispatch.work issue key = some work := by
  cases step <;> try exact known
  case commitWork =>
    expose_names
    change (if issue = owed.key.issue then record else s.dispatch.work issue) key = some work
    by_cases same : issue = owed.key.issue
    · subst issue
      rw [ite_eq_left rfl]
      exact writeWorkKeepsEarlier check _ _ known
    · rw [ite_eq_right same]
      exact known

def ExactWorkerTickets (w : World) : Prop :=
  ∀ id turn, w.daemon.workerTickets id = some turn → turn.attempt = id ∧
    turn.work.worker = id ∧ turn.request.runEpoch = turn.key.epoch ∧
    w.dispatch.work turn.key.issue turn.request = some turn.work

/-- The only core writer of a ticket stamps the exact already committed
request. Other core moves preserve that ticket's original assignment. -/
theorem coreKeepsExactWorkerTickets {before after : World} {p e}
    (step : Move before p e after) (precise : ExactWorkerTickets before) : ExactWorkerTickets after := by
  have assignment := worldOriginalWorkAssignmentPersists step
  cases step <;> try (intro id turn stored; obtain ⟨a, b, c, work⟩ := precise id turn stored;
    exact ⟨a, b, c, assignment _ _ _ work⟩)
  case intentWorker =>
    expose_names
    intro i turn stored
    change put s.daemon.workerTickets id (some ⟨key, request, work, id, x.modeEpoch⟩) i = some turn at stored
    by_cases same : i = id
    · subst i
      rw [put, ite_eq_left rfl] at stored
      cases Option.some.inj stored
      exact ⟨rfl, attemptId, runEpoch, committed⟩
    · rw [put, ite_eq_right same] at stored
      obtain ⟨a, b, c, work⟩ := precise i turn stored
      exact ⟨a, b, c, assignment _ _ _ work⟩

/-- A core worker receipt is a real first turn, with the same committed
request and worker who made its pending-to-running transition. -/
theorem coreDispatchUsesPendingWorker {before after : World} {p e issue request}
    (step : Move before p e after) (precise : ExactWorkerTickets before)
    (receipt : before.workerDispatchAt after issue request) :
    ∃ a : Attempt, ∃ turn : WorkerTurn, e = .receiveRunning turn.attempt ∧
      turn.key = ⟨issue, request.runEpoch⟩ ∧ turn.request = request ∧
      before.dispatch.work issue request = some turn.work ∧ turn.work.worker = turn.attempt ∧
      before.daemon.attempts turn.attempt = some a ∧ a.role = .worker ∧ a.phase = .pending ∧
      after.daemon.attempts turn.attempt = some { a with phase := .running } := by
  obtain ⟨turn, scoped, req, wrote⟩ := receipt
  cases step <;> try (have wrong := congrArg List.length wrote; simp at wrong)
  case receiveRunning =>
    expose_names
    cases role : a.role with
    | architect =>
      simp [Daemon.emitWorkerTurn, role] at wrote
      have wrong := congrArg List.length wrote
      simp at wrong
    | worker =>
      cases found : s.daemon.workerTickets id with
      | none =>
        simp [Daemon.emitWorkerTurn, role, found] at wrote
        have wrong := congrArg List.length wrote
        simp at wrong
      | some stamped =>
        have same : stamped = turn := (List.cons.inj (by simpa [Daemon.emitWorkerTurn, role, found] using wrote)).1
        subst stamped
        obtain ⟨idEq, workerEq, _, assigned⟩ := precise id turn found
        have sameIssue : turn.key.issue = issue := congrArg EscalationKey.issue scoped
        refine ⟨a, turn, congrArg V6.Event.receiveRunning idEq.symm, scoped, req, ?_, workerEq.trans idEq.symm,
          ?_, role, pending, ?_⟩
        · simpa only [sameIssue, req] using assigned
        · simpa only [idEq] using intent
        · rw [idEq]
          simp [put]

#print axioms worldOriginalWorkAssignmentPersists
#print axioms coreKeepsExactWorkerTickets
#print axioms coreDispatchUsesPendingWorker

end Engine.V7.Proofs.R12b2
