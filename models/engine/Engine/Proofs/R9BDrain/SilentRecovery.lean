import Engine.Proofs.R9BDrain.AbortFrame
import Engine.Proofs.R9.WorkerNudgeFrame

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem nativeFenceChangesOwner {s t : NativeDrain.State} {f g p issue target owner}
    (step : NativeDrain.Step s f p (.fence issue target) t g)
    (prior : (s.ledger f issue).phase = .active owner) : target ≠ owner := by
  cases step
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans prior)
  subst owner
  exact different

private theorem attachedFenceChangesOwner {rules : Rules} {s t : RuleRunner.State} {p issue limits target owner}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (attached : s.modeIssue = some issue) (configured : s.native.limits = some limits)
    (prior : (s.native.drain.ledger s.fleet issue).phase = .active owner) : target ≠ owner := by
  have agree := step.attachedControlAgreesAtPhaseEdge configured attached rfl
  have phase := agree.1.symm.trans prior
  cases step
  expose_names
  have sameIssue := Option.some.inj (bound.symm.trans attached)
  subst issue
  cases move
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans phase)
  subst owner
  exact different

private theorem nativeFenceTargetsLegacy (r : Runner Original) (limits : Limits) (m issue epoch : Nat)
    (configured : (r.state m).native.limits = some limits) (target : Mode)
    (fenced : IssueFenceAt r issue epoch m .a2 target) : target = .a1 := by
  cases target with
  | a1 => rfl
  | a2 =>
    rcases fenced.2.2 with actual | ⟨bound, label⟩
    · have step := (r.nativeStepAt m _ actual (by intro _ bad; cases bad)).drainEffect
      exact (nativeFenceChangesOwner step fenced.1 rfl).elim
    · have step := r.nativeStepAt m _ label (by intro _ bad; cases bad)
      exact (attachedFenceChangesOwner step bound configured fenced.1 rfl).elim

/-- Coverage and exact carry already close a finish and an idle abort.
The remaining case has one identified stale reader, not an arbitrary gap
in progress. Its continuation may select a later actual fence. -/
theorem silentCutoverUnlessRestoredReader (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (fence old id : Nat) (owed : OwedRecord) (res : Admission.Reservation) (target : Mode)
    (fenced : IssueFenceAt r owed.key.issue old fence .a2 target)
    (current : (timed (r.state fence)).current owed.key)
    (held : res ∈ (fleet (r.state fence)).occupied) (belongs : res.key = owed.key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state fence)).grantReplies res.id = some (.committed grant))
    (stored : (world (r.state fence)).dispatch.obligations id = some owed)
    (survives : ∀ k ≥ fence, ¬ IssueReplaced r k owed.key ∧ (world (r.state k)).dispatch.decided id = none ∧
      ¬ (world (r.state k)).openPersonWait owed.key)
    (covers : (∀ j ≥ fence+1, (timed (r.state j)).current owed.key) →
      (∀ j ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) owed.key.issue) →
      ∃ k ≥ fence+1, ∀ j ≥ k,
        (r.state j).native.drain.coveredAtSwitch (timed (r.state j)) owed.key.issue (old+2) ∧
        (r.state j).native.dutyDrain.covered (timed (r.state j)) owed.key.issue .a2 old) :
    SilentDutyCutover r fence owed.key id owed ∨
      ∃ a : WorkAbortFrame r fence id owed res, a.fence = fence ∧ a.old = old ∧
        ∃ reader stamp ticket, (world (r.state (a.atAbort+1))).currentArchitect owed.key reader ∧
          (timed (r.state (a.atAbort+1))).starts reader = some ticket ∧ ticket.key = owed.key ∧ ticket.role = .architect ∧
          ((r.state (a.atAbort+1)).native.drain.rows owed.key.issue).effects (.start, reader) = some ⟨reader, .start, .a2, stamp⟩ ∧
          stamp < a.old+2 := by
  have sameTarget := nativeFenceTargetsLegacy r limits fence owed.key.issue old (config fence) target fenced
  subst target
  obtain ⟨before, m, later, abort, debt, snapshot, key, since, deadline, nudged, window, concluded, installed, successor, work⟩ :=
    survivingWorkFenceInstallsExactCarry r boot service limits config fence old id owed res fenced current held belongs admitted stored
      (fun j a => ⟨(survives j a).1, (survives j a).2.1⟩) covers
  by_cases aborted : abort = true
  · subst abort
    have currentAt (j : Nat) (after : fence ≤ j) : (timed (r.state j)).current owed.key := by
      obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
      clear after
      induction d with
      | zero => exact current
      | succ d prior =>
        rcases R9.currentOrLaterRunEpoch r (fence+d) owed.key prior with live | ⟨row, found, newer⟩
        · exact live
        · exact ((survives (fence+d+1) (by omega)).1 ⟨row, found, Or.inr (Or.inr
            (fun eq => by rw [← eq] at newer; omega))⟩).elim
    have grantAt (j : Nat) (after : fence ≤ j) : res ∈ (fleet (r.state j)).occupied ∧
        (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state j)).grantReplies res.id = some (.committed grant)) := by
      obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
      clear after
      induction d with
      | zero => exact ⟨held, admitted⟩
      | succ d prior =>
        exact R9.currentAdmittedReservationStays r boot (fence+d) owed.key res
          (currentAt (fence+d) (by omega)) belongs prior.1 prior.2
    have afterCut := grantAt (m+1) (by omega)
    rcases actualAbortRestoresIdleOrStaleReader r input boot limits config m (old+1) owed.key .a1 concluded
      (currentAt m (by omega)) (currentAt (m+1) (by omega)) ⟨res, afterCut.1, belongs, afterCut.2⟩
      (survives (m+1) (by omega)).2.2 with idle | stale
    · apply Or.inl
      refine exactCarryAndRestorationGiveSilentCutover r fence fence m old id owed res debt true (Nat.le_refl _) later
        fenced before snapshot key since deadline nudged window concluded installed successor work ?_
      intro _
      refine ⟨m+1, Nat.lt_succ_self _, ?_, ⟨owed, work, rfl, (survives (m+1) (by omega)).2.1⟩, Or.inl idle⟩
      intro t after through
      have same : t = m+1 := by omega
      subst t
      refine ⟨installed, concluded.2.2.2.2.2.2.1, work, (survives (m+1) (by omega)).2.1, ?_⟩
      intro stamp saved
      exact R9.recordedNudgePersists r fence id stamp (nudged.symm.trans saved) (m+1) (by omega)
    · exact Or.inr ⟨⟨fence, old, m, debt, Nat.le_refl _, later, fenced, before, snapshot, key, since, deadline, nudged,
        window, concluded, installed, successor, work⟩, rfl, rfl, stale⟩
  · cases abort with
    | true => exact (aborted rfl).elim
    | false => exact Or.inl (exactCarryAndRestorationGiveSilentCutover r fence fence m old id owed res debt false
        (Nat.le_refl _) later fenced before snapshot key since deadline nudged window concluded installed successor work
        (fun impossible => by cases impossible))

#print axioms silentCutoverUnlessRestoredReader

end Engine.V7.Contracts.Proofs.R9BDrain
