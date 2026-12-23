import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9BSilent.NudgeRecords
import Engine.Proofs.R9ARecovery.DecisionService
import Engine.Proofs.R9ARecovery.FrozenWorkerHistory
import Engine.Proofs.R9A.WorkerClaimFrame
import Engine.Proofs.R9A.NativeStampFrame

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem nudgeRequiresOpenDebt (r : Runner Original) (n id : Nat) (limits : Limits)
    (configured : (r.state n).native.limits = some limits)
    (changed : (world (r.state (n+1))).daemon.nudged id ≠ (world (r.state n)).daemon.nudged id) :
    ∃ debt, (world (r.state n)).dispatch.obligations id = some debt ∧ (world (r.state n)).dispatch.decided id = none := by
  rcases R9BSilent.workNudgeChangeHasWriter r n id changed with selected | ⟨attempt, selected⟩
  · obtain ⟨_, debt, _, owed, waiting, _⟩ := R9BSilent.selectedNudgeUsesSample r n id limits configured selected
    exact ⟨debt, owed, waiting⟩
  · obtain ⟨stamp, enabled, _⟩ := R9BSilent.selectedInheritedNudgeRestoresStamp r n attempt id selected
    obtain ⟨record, _, _, _, owed, waiting, _⟩ := enabled
    exact ⟨record.source.clock, owed, waiting⟩

/-- A fresh obligation ID has no daemon nudge: every nudge writer requires
that obligation and the obligation table never clears a recorded ID. -/
theorem unusedObligationHasNoNudge (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id : Nat)
    (unused : (world (r.state n)).dispatch.obligations id = none) : (world (r.state n)).daemon.nudged id = none := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, initial⟩ := boot.1
    exact congrArg (fun f : TimedFleet.State => (NativeDuties.world f).daemon.nudged id) initial
  | succ n previous =>
    have never : (world (r.state n)).dispatch.obligations id = none := by
      cases stored : (world (r.state n)).dispatch.obligations id with
      | none => rfl
      | some debt =>
        have kept := R9A.workDeadlineStable r n id debt stored
        rw [unused] at kept
        cases kept
    by_cases same : (world (r.state (n+1))).daemon.nudged id = (world (r.state n)).daemon.nudged id
    · exact same.trans (previous never)
    · obtain ⟨_, owes, _⟩ := nudgeRequiresOpenDebt r n id limits ((r.configurationIsImmutable n).trans configured) same
      rw [never] at owes
      cases owes

private theorem committedNudgeIsFixed (r : Runner Original) (n m id : Nat) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (work : V3.WorkRequest)
    (stored : (world (r.state n)).dispatch.decided id = some work) (later : n ≤ m) :
    (world (r.state m)).daemon.nudged id = (world (r.state n)).daemon.nudged id := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => rfl
  | succ k prior =>
    have same : (world (r.state (n+k+1))).daemon.nudged id = (world (r.state (n+k))).daemon.nudged id := by
      apply Classical.byContradiction
      intro changed
      obtain ⟨_, _, waiting⟩ := nudgeRequiresOpenDebt r (n+k) id limits
        ((r.configurationIsImmutable (n+k)).trans configured) changed
      rw [recordedDecisionPersists r n (n+k) id (by omega) work stored] at waiting
      cases waiting
    exact same.trans prior

private theorem exactCommitKeepsNudge (r : Runner Original) (n id transport : Nat)
    (label : (r.event n).capturedFleet = some (.base (.work (.answer transport)))) :
    (world (r.state (n+1))).daemon.nudged id = (world (r.state n)).daemon.nudged id := by
  apply Classical.byContradiction
  intro different
  rcases R9BSilent.workNudgeChangeHasWriter r n id different with nudged | ⟨_, applied⟩
  · have seen : timedEvent (r.event n) = some (.base (.work (.answer transport))) := by
      generalize r.event n = event at label ⊢
      cases event <;> first | exact label | cases label
    change timedEvent (r.event n) = some (.base (.engine (.engine (.nudgeArchitect id)))) at nudged
    cases seen.symm.trans nudged
  · rw [applied] at label
    cases label

/-- Every current frozen source retains its exact decision, work, receipt,
obligation clock, and the daemon nudge sampled at the original work answer. -/
theorem committedWorkerKeepsCancellationFacts (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n m : Nat) (later : n ≤ m)
    (worker : NativeDrain.CommittedWorker) (member : worker ∈ (r.state n).native.drain.committedWorkers) :
    let d := worker.decision
    let id := worker.obligation
    (world (r.state m)).agents.decisions id = some d ∧ (world (r.state m)).dispatch.decided id = some d.work ∧
    (world (r.state m)).dispatch.work d.key.issue d.request = some d.work ∧
    ((r.state m).native.drain.rows d.key.issue).receipts (.workDecision, id) = some d.modeEpoch ∧
    worker.clock.key = d.key ∧ (world (r.state m)).dispatch.obligations id = some worker.clock ∧
    (world (r.state m)).daemon.nudged id = worker.nudge := by
  obtain ⟨cut, earlier, transport, label, _, authored, pending, committed, debt, nudge, exactStamp, receipt⟩ :=
    committedWorkerHasExactCapture r boot configured n worker member
  obtain ⟨work, _, exactDebt, stored, scope⟩ := firstDecisionCommitsExactWorker r cut worker.obligation worker.decision
    authored pending committed
  have same := Option.some.inj (stored.symm.trans debt)
  subst exactDebt
  refine ⟨authoredDecisionPersists r cut m worker.obligation (by omega) worker.decision authored,
    recordedDecisionPersists r (cut+1) m worker.obligation (by omega) worker.decision.work committed,
    R9A.committedWorkerClaimPersists r (cut+1) worker.decision.key.issue worker.decision.request worker.decision.work work m (by omega),
    ?_, scope, decisionDebtPersists r cut m worker.obligation (by omega) worker.clock debt, ?_⟩
  · exact (R9A.nativeAddressPersists r (cut+1) m worker.decision.key.issue (.workDecision, worker.obligation)
      (by omega) (by intro generation impossible; cases impossible)).2.1 _ _ exactStamp receipt
  · exact (committedNudgeIsFixed r (cut+1) m worker.obligation configured worker.decision.work committed (by omega)).trans
      ((exactCommitKeepsNudge r cut worker.obligation transport label).trans nudge)

/-- Distinct committed sources cannot reserve the same attempt. Different
capture times violate exclusive claiming; equal capture times read the
same canonical transport, obligation, and nudge sample. -/
theorem committedWorkerSourceUnique (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n m : Nat)
    (a b : NativeDrain.CommittedWorker) (first : a ∈ (r.state n).native.drain.committedWorkers)
    (second : b ∈ (r.state m).native.drain.committedWorkers) (sameWorker : a.decision.work.worker = b.decision.work.worker) : a = b := by
  obtain ⟨i, _, transportA, eventA, requestA, signedA, pendingA, doneA, debtA, nudgeA, _⟩ :=
    committedWorkerHasExactCapture r boot configured n a first
  obtain ⟨j, _, transportB, eventB, requestB, signedB, pendingB, doneB, debtB, nudgeB, _⟩ :=
    committedWorkerHasExactCapture r boot configured m b second
  obtain ⟨workA, freeA, _⟩ := firstDecisionCommitsExactWorker r i a.obligation a.decision signedA pendingA doneA
  obtain ⟨workB, freeB, _⟩ := firstDecisionCommitsExactWorker r j b.obligation b.decision signedB pendingB doneB
  rcases Nat.lt_trichotomy i j with earlier | same | later
  · exact (freeB.2.2 _ _ _ (R9A.committedWorkerClaimPersists r (i+1) _ _ _ workA j (by omega)) sameWorker).elim
  · subst j
    have exactTransport := eventA.symm.trans eventB
    simp only [Option.some.injEq, TimedFleet.Event.base.injEq, Fleet.Action.work.injEq, WorkAction.answer.injEq] at exactTransport
    subst transportB
    have exactRequest := Option.some.inj (requestA.symm.trans requestB)
    obtain ⟨id, decision⟩ := DispatchDuty.commit.inj exactRequest
    rw [id] at debtA nudgeA
    have clock := Option.some.inj (debtA.symm.trans debtB)
    have sample := nudgeA.symm.trans nudgeB
    cases a
    cases b
    cases id
    cases decision
    cases clock
    cases sample
    rfl
  · exact (freeA.2.2 _ _ _ (R9A.committedWorkerClaimPersists r (j+1) _ _ _ workB i (by omega)) sameWorker.symm).elim

#print axioms unusedObligationHasNoNudge
#print axioms committedWorkerKeepsCancellationFacts
#print axioms committedWorkerSourceUnique

end Engine.V7.Contracts.Proofs.R9ARecovery
