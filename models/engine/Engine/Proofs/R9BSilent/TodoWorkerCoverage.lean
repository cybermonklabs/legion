import Engine.Proofs.R9BSilent.CommittedWorkerSource
import Engine.Proofs.R9BSilent.WorkerCutHistory
import Engine.Proofs.R9.WakeCurrentFrame
import Engine.Proofs.Outbox.IssueBasis

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem currentAtMatchingLaterRow (r : Runner Original) (start finish : Nat) (key : EscalationKey)
    (first : (timed (r.state start)).current key) (later : start ≤ finish) (row : Issue)
    (found : (world (r.state finish)).dispatch.issues key.issue = some row) (same : key = row.key key.issue) :
    row.active := by
  have rolls (k : Nat) : (timed (r.state (start+k))).current key ∨
      ∃ row, (world (r.state (start+k))).dispatch.issues key.issue = some row ∧ key.epoch < row.row.basis.epoch := by
    induction k with
    | zero => exact Or.inl first
    | succ k prior =>
      rcases prior with current | ⟨row, visible, earlier⟩
      · exact R9.currentOrLaterRunEpoch r (start+k) key current
      · obtain ⟨next, saved, order⟩ := Outbox.issueRunEpochAdvances r (start+k) key.issue row visible
          (start+k+1) (Nat.le_succ _)
        exact Or.inr ⟨next, saved, Nat.lt_of_lt_of_le earlier order⟩
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  rcases rolls k with ⟨other, visible, _, active⟩ | ⟨other, visible, gone⟩
  · have sameRow := Option.some.inj (visible.symm.trans found)
    subst other
    exact active
  · have sameRow := Option.some.inj (visible.symm.trans found)
    subst other
    exact ((Nat.ne_of_lt gone) (congrArg EscalationKey.epoch same)).elim

private theorem noCommittedWorkerOnTodoRun (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n issue : Nat) (row : Issue)
    (found : (world (r.state n)).dispatch.issues issue = some row) (todo : row.row.status = .todo)
    (worker : NativeDrain.CommittedWorker) (member : worker ∈ (r.state n).native.drain.committedWorkers)
    (key : worker.decision.key = row.key issue) : False := by
  obtain ⟨m, earlier, current⟩ := committedWorkerHasCurrentOrigin r boot limits configured n worker member
  have scope : worker.decision.key.issue = issue := congrArg EscalationKey.issue key
  have active := currentAtMatchingLaterRow r m n worker.decision.key current (Nat.le_of_lt earlier) row
    (by simpa [scope] using found) (by simpa [scope] using key)
  simp [Issue.active, todo] at active

private theorem freezeWorkerTableUnchangedAtTodo (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n issue targetEpoch : Nat)
    (row : Issue) (found : (world (r.state n)).dispatch.issues issue = some row) (todo : row.row.status = .todo) :
    ((r.state n).native.drain.freezeWorkers (timed (r.state n)) issue targetEpoch).workerCuts =
      (r.state n).native.drain.workerCuts := by
  let s := (r.state n).native.drain
  let keep := fun w : NativeDrain.CommittedWorker =>
    let d := w.decision
    decide (d.key.issue = issue ∧ d.modeEpoch + 1 = targetEpoch) &&
      ((NativeDrain.world (timed (r.state n))).dispatch.issues issue).any (fun x => decide (x.key issue = d.key)) &&
      ((timed (r.state n)).starts d.work.worker).isNone &&
      ((world (r.state n)).daemon.attempts d.work.worker).isNone && (s.workerCancellations d.work.worker).isNone
  have nobody : s.committedWorkers.filter keep = [] := by
    cases listed : s.committedWorkers.filter keep with
    | nil => rfl
    | cons worker tail =>
      have member : worker ∈ s.committedWorkers.filter keep := by rw [listed]; exact List.mem_cons_self ..
      obtain ⟨stored, saved⟩ := List.mem_filter.mp member
      have visible : (NativeDrain.world (timed (r.state n))).dispatch.issues issue = some row := found
      simp only [keep, Bool.and_eq_true, visible, Option.any_some, decide_eq_true_eq] at saved
      exact (noCommittedWorkerOnTodoRun r boot limits configured n issue row found todo worker stored saved.1.1.1.2.symm).elim
  change (if (s.committedWorkers.filter keep).isEmpty then s.workerCuts else
    put s.workerCuts (issue, targetEpoch) (some (s.committedWorkers.filter keep))) = s.workerCuts
  rw [nobody]
  rfl

private theorem nativeFenceWorkerTable {s t : RuleRunner.State} {p issue target} (row : Issue)
    (visible : (world s).dispatch.issues issue = some row)
    (step : RuleRunner.Step Original s p (.drain (.fence issue target)) t) :
    t.native.drain.workerCuts = (s.native.drain.freezeWorkers s.fleet issue (row.modeEpoch+1)).workerCuts := by
  cases step
  expose_names
  cases move
  expose_names
  cases identified
  have same := Option.some.inj (found.symm.trans visible)
  subst row
  rfl

private theorem attachedFenceWorkerTable {s t : RuleRunner.State} {p issue target limits} (row : Issue)
    (found : (world s).dispatch.issues issue = some row) (scope : s.modeIssue = some issue)
    (configured : s.native.limits = some limits) (step : RuleRunner.Step Original s p (.mode (.fence target)) t) :
    t.native.drain.workerCuts = (s.native.drain.freezeWorkers s.fleet issue (row.modeEpoch+1)).workerCuts := by
  cases step
  expose_names
  have sameScope := Option.some.inj (scope.symm.trans bound)
  subst issue
  obtain ⟨other, visible, stamp, _⟩ := observes
  have same := Option.some.inj (visible.symm.trans found)
  subst other
  cases move
  simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.switchAttachedGrants,
    NativeDrain.State.followAttached, NativeDrain.State.setControl, NativeDrain.mirrorsControl,
    OpaqueModeDrain.State.fence, configured, stamp]

/-- The actual todo fence freezes no such worker, and the exact old cut
stays empty while its issue remains at the installed draining epoch. -/
theorem todoFenceWorkersRemainCovered (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ n, (r.state n).native.limits = some limits) (fence issue : Nat) (target : OpaqueModeDrain.Mode)
    (row : Issue) (found : (world (r.state fence)).dispatch.issues issue = some row) (todo : row.row.status = .todo)
    (selected : IssueFenceEvent r issue fence target)
    (generation : ∀ m ≥ fence+1, ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = row.modeEpoch+1)
    (rows : ∀ m ≥ fence+1, ∃ next, (world (r.state m)).dispatch.issues issue = some next ∧ next.modeEpoch = row.modeEpoch+1) :
    ∀ m ≥ fence+1, (r.state m).native.drain.workerCovered (timed (r.state m)) issue := by
  let epoch := row.modeEpoch + 1
  have prior : (r.state fence).native.drain.workerCuts (issue, epoch) = none := by
    cases cut : (r.state fence).native.drain.workerCuts (issue, epoch) with
    | none => rfl
    | some workers =>
      obtain ⟨other, visible, earlier⟩ := workerCutHasInstalledFence r boot limits (config 0) fence issue epoch workers cut
      have same := Option.some.inj (visible.symm.trans found)
      subst other
      dsimp [epoch] at earlier
      omega
  have table : (r.state (fence+1)).native.drain.workerCuts = (r.state fence).native.drain.workerCuts := by
    have original : r.policy fence = Original := by simp [Runner.policy]
    rcases selected with native | ⟨bound, attached⟩
    · have step := r.nativeStepAt fence _ native (by intro _ impossible; cases impossible)
      rw [original] at step
      exact (nativeFenceWorkerTable row found step).trans
        (freezeWorkerTableUnchangedAtTodo r boot limits config fence issue epoch row found todo)
    · have step := r.nativeStepAt fence _ attached (by intro _ impossible; cases impossible)
      rw [original] at step
      exact (attachedFenceWorkerTable row found bound (config fence) step).trans
        (freezeWorkerTableUnchangedAtTodo r boot limits config fence issue epoch row found todo)
  intro m after
  unfold NativeDrain.State.workerCovered
  dsimp only
  rw [generation m after, workerCutStaysAtSameEpoch r limits config (fence+1) m issue epoch after
    (fun k lower _ => rows k lower), table, prior]
  intro worker impossible
  cases impossible

#print axioms todoFenceWorkersRemainCovered

end Engine.V7.Contracts.Proofs.R9BSilent
