import Engine.Proofs.Ownership.FiniteRows
import Engine.Proofs.R9BSilent.FrozenWorkers
import Engine.Proofs.R9ARecovery.FrozenWorkerSource
import Engine.Proofs.R9ARecovery.PreTicketWindow

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem frozenSourceFilter {d : NativeDrain.State} {f : TimedFleet.State} {issue generation : Nat}
    {worker : NativeDrain.CommittedWorker} (fresh : d.workerCuts (issue, generation) = none)
    (member : worker ∈ ((d.freezeWorkers f issue generation).workerCuts (issue, generation)).getD []) :
    worker.decision.key.issue = issue ∧ worker.decision.modeEpoch+1 = generation ∧
    (∃ row, (NativeDrain.world f).dispatch.issues issue = some row ∧ row.key issue = worker.decision.key) ∧
    f.starts worker.decision.work.worker = none ∧ d.workerCancellations worker.decision.work.worker = none := by
  rw [workerCutReadsFrozenList] at member
  split at member
  · rw [fresh] at member
    cases member
  · simp only [put] at member
    have matched := (List.mem_filter.mp member).2
    simp only [Bool.and_eq_true, decide_eq_true_eq, and_assoc] at matched
    obtain ⟨scope, epoch, found, unissued, _, absent⟩ := matched
    have blankStart : f.starts worker.decision.work.worker = none := by
      cases h : f.starts worker.decision.work.worker <;> simp [h] at unissued ⊢
    have blankCancel : d.workerCancellations worker.decision.work.worker = none := by
      cases h : d.workerCancellations worker.decision.work.worker <;> simp [h] at absent ⊢
    refine ⟨scope, epoch, ?_, blankStart, blankCancel⟩
    cases stored : (NativeDrain.world f).dispatch.issues issue with
    | none => simp [stored] at found
    | some row => exact ⟨row, rfl, of_decide_eq_true (by simpa only [stored, Option.any_some] using found)⟩

private theorem fenceLeavesStartTable (r : Runner Original) (fence issue : Nat) (target : OpaqueModeDrain.Mode)
    (label : r.event fence = .drain (.fence issue target) ∨
      ((r.state fence).modeIssue = some issue ∧ r.event fence = .mode (.fence target))) (id : Nat) :
    (timed (r.state (fence+1))).starts id = (timed (r.state fence)).starts id := by
  have native {s t : NativeDrain.State} {f g : TimedFleet.State} {p}
      (move : NativeDrain.Step s f p (.fence issue target) t g) : g.starts id = f.starts id := by cases move; rfl
  have attached {s t : RuleRunner.State} {p}
      (move : RuleRunner.Step (r.policy fence) s p (.mode (.fence target)) t) :
      (timed t).starts id = (timed s).starts id := by cases move; rfl
  rcases label with selected | ⟨_, selected⟩
  · exact native (r.nativeStepAt fence _ selected (by intro _ impossible; cases impossible)).drainEffect
  · exact attached (r.nativeStepAt fence _ selected (by intro _ impossible; cases impossible))

/-- The finite frozen-worker service is fed actual recurring legal offers,
not a premise that workers finish while waiting without a ticket. -/
theorem admittedFenceFrozenWorkersAreCovered (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (dispatch : DispatchService r) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (fence epoch : Nat) (key : EscalationKey) (old target : OpaqueModeDrain.Mode)
    (active : ActiveStampWindow (r.state fence) key.issue epoch old)
    (fenced : StartsExactFence r fence key.issue epoch old target)
    (survives : ∀ n ≥ fence, (timed (r.state n)).current key)
    (stays : ∀ n ≥ fence+1, IssueDrainPhase (r.state n) key.issue old target ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch+1)
    (keeps : ∀ n ≥ fence+1, (r.state n).keepsMode (timed (r.state n)))
    (noExit : ∀ n ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state n) (r.event n) key.issue) :
    ∃ cut ≥ fence+1, ∀ n ≥ cut, (r.state n).native.drain.workerCovered (timed (r.state n)) key.issue := by
  let issue := key.issue
  let gen := epoch+1
  let rows := ((r.state (fence+1)).native.drain.workerCuts (issue, gen)).getD []
  have cfg (n : Nat) : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans configured
  have frozen (n : Nat) (later : fence+1 ≤ n) : ((r.state n).native.drain.workerCuts (issue, gen)).getD [] = rows := by
    have equal := R9BSilent.workerCutStaysAtSameEpoch r limits cfg (fence+1) n issue gen later (by
      intro j after before
      exact drainingRowKeepsFenceBeforeExit r limits configured (fence+1) j issue gen old target after
        fenced.2.2.2 fenced.2.1 fenced.2.2.1 (fun k lower _ => noExit k lower))
    rw [equal]
  have fresh : (r.state fence).native.drain.workerCuts (issue, gen) = none := by
    cases stored : (r.state fence).native.drain.workerCuts (issue, gen) with
    | none => rfl
    | some prior =>
      obtain ⟨row, seen, older⟩ := R9BSilent.workerCutHasInstalledFence r boot limits configured fence issue gen prior stored
      obtain ⟨_, _, actual, found, atEpoch, _⟩ := active
      have same := Option.some.inj (found.symm.trans seen)
      subst row
      change epoch+1 ≤ actual.modeEpoch at older
      omega
  have service := dispatch.2.2.2.2.2.2.2.2.2.2.2.1
  refine R9BSilent.finiteFrozenWorkersCovered r service (fence+1) issue gen rows
    (fun n later => (stays n later).2) frozen ?_
  intro worker member noRecord k later
  let d := worker.decision
  let id := d.work.worker
  have written := fenceWritesExactWorkerCut r fence issue epoch old target (cfg fence) active fenced
  have captured : worker ∈ (((r.state fence).native.drain.freezeWorkers (timed (r.state fence)) issue gen).workerCuts (issue, gen)).getD [] := by
    change worker ∈ ((r.state (fence+1)).native.drain.workerCuts (issue, gen)).getD [] at member
    simpa only [written] using member
  obtain ⟨scope, era, ⟨row, known, named⟩, unissued, uncancelled⟩ := frozenSourceFilter fresh captured
  have exactKey : d.key = key := by
    obtain ⟨actual, found, same, _⟩ := survives fence (Nat.le_refl _)
    have equal := Option.some.inj (found.symm.trans known)
    subst actual
    exact named.symm.trans same.symm
  have committed := frozenWorkerCutContainsCommittedSource r boot configured (fence+1) issue gen worker member
  obtain ⟨m, quietAfter, quiet, live⟩ := R9A.eventuallyQuietLiveDrain r boot dispatch configured k issue
    (fun j after => keeps j (Nat.le_trans later after))
  have inDrain := Nat.le_trans later quietAfter
  have openRow : (r.state m).native.drain.workerCancellations id = none := by
    cases seen : (r.state m).native.drain.workerCancellations id with
    | none => rfl
    | some record =>
      obtain ⟨atWrite, earlier, ⟨label, writerEpoch, allowed⟩, saved⟩ :=
        workerCancellationHasWrittenSample r boot configured m id record seen
      have laterThanFence : fence+1 ≤ atWrite := by
        by_cases old : atWrite < fence
        · have unchanged := R9BSilent.recordedWorkerCancellationPersists r (atWrite+1) id record saved fence (by omega)
          rw [uncancelled] at unchanged
          exact Option.noConfusion unchanged
        · by_cases exact : atWrite = fence
          · subst atWrite
            rcases fenced.1 with native | ⟨_, attached⟩
            · cases native.symm.trans label
            · cases attached.symm.trans label
          · omega
      let stampedIssue := record.source.decision.key.issue
      have comesFromCut : record.source ∈ ((r.state atWrite).native.drain.workerCuts
          (stampedIssue, ((r.state atWrite).native.drain.ledger (timed (r.state atWrite)) stampedIssue).epoch)).getD [] :=
        allowed.2.1
      have actualSource := frozenWorkerCutContainsCommittedSource r boot configured atWrite stampedIssue _ record.source comesFromCut
      have same := committedWorkerSourceUnique r boot configured atWrite (fence+1) record.source worker
        actualSource committed allowed.2.2.2.1
      have stamped : record.fence = gen := by
        rw [← writerEpoch]
        change ((r.state atWrite).native.drain.ledger (timed (r.state atWrite)) record.source.decision.key.issue).epoch = gen
        rw [same, scope]
        exact (stays atWrite laterThanFence).2
      have exactRecord : record = ⟨worker, gen, record.successor⟩ := by cases record; simp_all
      exact (noRecord m inDrain record.successor (seen.trans (congrArg some exactRecord))).elim
  obtain ⟨signed, decided, work, receipt, bound, stored, nudge⟩ := committedWorkerKeepsCancellationFacts r boot limits
    configured (fence+1) m inDrain worker committed
  have workAtFence := (committedWorkerKeepsCancellationFacts r boot limits configured (fence+1) (fence+1) (Nat.le_refl _)
    worker committed).2.2.1
  have reserve : (world (r.state (fence+1))).dispatch.work issue d.request = some d.work := by simpa only [scope] using workAtFence
  have noTicket : (timed (r.state (fence+1))).starts id = none := (fenceLeavesStartTable r fence issue target fenced.1 id).trans unissued
  obtain ⟨stillNoTicket, vacant⟩ := undischargedWorkerClaimStaysUnallocatedInDrain r input boot limits configured
    (fence+1) m issue d.request d.work reserve noTicket (fun j after _ => ⟨old, target, (stays j after).1⟩)
  obtain ⟨successor, freshId, undecided⟩ := Ownership.freshUndecidedOwedAt r boot m
  have distinct : successor ≠ worker.obligation := by
    intro same
    have blank := freshId.2
    rw [same, stored] at blank
    cases blank
  have whenCurrent : (timed (r.state m)).current d.key := exactKey.symm ▸ (survives m (by omega))
  have memberNow : worker ∈ ((r.state m).native.drain.workerCuts (issue, gen)).getD [] := by rw [frozen m inDrain]; exact member
  have offer : (r.state m).native.drain.workerCancellationEnabled (timed (r.state m)) issue id worker (some successor) := by
    refine ⟨⟨live, old, target, (stays m inDrain).1⟩, ?_, scope, rfl, ?_, stillNoTicket, vacant, openRow,
      signed, decided, ?_, ?_, bound, stored, nudge, whenCurrent, distinct, freshId.2, undecided, ?_⟩
    · rw [(stays m inDrain).2]; exact memberNow
    · exact era.trans (stays m inDrain).2.symm
    · change (world (r.state m)).dispatch.work issue d.request = some d.work
      rw [← scope]
      exact work
    · simpa only [scope] using receipt
    · exact unusedObligationHasNoNudge r boot configured m successor freshId.2
  exact ⟨m, quietAfter, some successor, offer, keeps m inDrain, quiet⟩

#print axioms admittedFenceFrozenWorkersAreCovered

end Engine.V7.Contracts.Proofs.R9ARecovery
