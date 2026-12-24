import Engine.Proofs.R9ARecovery.DecisionService
import Engine.Proofs.R9ARecovery.DecisionCurrency
import Engine.Proofs.R9ARecovery.RefusalHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- An unchanged native authoring window cannot leave its decision both
unsubmitted and unrefused. Readiness may give way to a deterministic
rejection, but a concrete rejection reason cannot disappear in that window. -/
theorem stableAuthoredDecisionSubmitsOrRecordsRefusal (r : Runner Original) (boot : Boots r)
    (temporal : Temporal r) (limits : Limits) (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (d : AuthoredDecision) (owed : OwedRecord) (bound : owed.key = d.key)
    (kept : ∀ m ≥ n, let s := r.state m; let w := world s
      s.keepsMode s.fleet ∧ RuleRunner.nativeDeciderOwns s.native.drain s.fleet d.key ∧
      (s.native.drain.rows d.key.issue).dispositions (.workDecision, id) = none ∧
      w.agents.decisions id = some d ∧ w.dispatch.obligations id = some owed ∧
      w.dispatch.decided id = none ∧ w.dispatch.workRejections id = none ∧
      ∃ row, w.dispatch.issues d.key.issue = some row ∧ d.key = row.key d.key.issue ∧
        row.active ∧ row.stepless = true ∧ row.modeEpoch = d.modeEpoch) :
    ∃ m ≥ n, (∃ transport, (fleet (r.state m)).workRequests transport = some (.commit id d)) ∨
      ((world (r.state m)).agents.decisions id = some d ∧
        ∃ transport next, (world (r.state m)).dispatch.workRejections id = some ⟨transport, d⟩ ∧
          (fleet (r.state m)).workReplies transport = some .preconditionFailed ∧
          (timed (r.state m)).refusalDuties (.work transport) = some next ∧ next.key = d.key) := by
  let duty : DispatchDuty := .commit id d
  by_cases submitted : ∃ m ≥ n, ∃ transport, (fleet (r.state m)).workRequests transport = some duty
  · obtain ⟨m, later, request⟩ := submitted
    exact ⟨m, later, Or.inl request⟩
  · by_cases bad : ∃ m ≥ n, ∃ row, (world (r.state m)).dispatch.issues d.key.issue = some row ∧
      (world (r.state m)).workDecisionInvalid d row
    · obtain ⟨cut, later, row, found, invalid⟩ := bad
      obtain ⟨_, _, _, authored, _, _, _, initial, known, _, active, _, epoch⟩ := kept cut later
      have same := Option.some.inj (known.symm.trans found)
      subst initial
      obtain ⟨m, after, transport, next, saved, envelope, reply, refusal, key⟩ :=
        stableNativeInvalidDecisionGetsRefused r boot temporal.2.1 limits cfg cut id d (by
          intro j laterCut
          have afterOrigin := Nat.le_trans later laterCut
          obtain ⟨coherent, owns, unsettled, author, debt, undecided, unrejected, current, present,
            scope, live, native, mode⟩ := kept j afterOrigin
          have reject := activeDecisionInvalidityPersists r boot cut j id laterCut d row current
            authored found active present (mode.trans epoch.symm) invalid
          have offer : (fleet (r.state j)).work.mayRejectDecision id d :=
            ⟨⟨owed, current, debt, bound, present, scope, live, native, reject⟩, author, undecided, unrejected,
              fun request queued => submitted ⟨j, afterOrigin, request, queued⟩⟩
          exact ⟨coherent, offer, owns, unsettled⟩)
      exact ⟨m+1, by omega, Or.inr ⟨saved, transport, next, envelope, reply, refusal, key⟩⟩
    · have ready (m : Nat) (later : n ≤ m) : duty.effect.ready (world (r.state m)) := by
        obtain ⟨_, _, _, authored, debt, undecided, unrefused, row, known, same, active, native, _⟩ := kept m later
        rcases readyOrDeterministicallyInvalid (world (r.state m)) id d owed row debt bound known same active
          native authored undecided unrefused (storedDecisionHasDurableAuthority r boot m id d authored) with ok | blocked
        · exact ok
        · exact (bad ⟨m, later, row, known, blocked⟩).elim
      obtain ⟨m, later, queued | committed | invalid⟩ :=
        R9A.workSubmission r boot temporal limits cfg n duty (ready n (Nat.le_refl n))
      · exact ⟨m, later, Or.inl queued⟩
      · have undecided := (kept m later).2.2.2.2.2.1
        have written : (world (r.state m)).dispatch.decided id = some d.work := committed.2
        rw [undecided] at written
        cases written
      · exact (invalid (ready m later)).elim

#print axioms stableAuthoredDecisionSubmitsOrRecordsRefusal

/-- A work request already present at the recovery query may already have
been answered. Start at its exact pending birth and retain that outcome
through the query; do not require or fabricate a second reply. -/
theorem storedNativeDecisionHasDurableOutcome (r : Runner Original) (boot : Boots r)
    (service : DispatchService r) (limits : Limits) (cfg : (r.state 0).native.limits = some limits)
    (origin n id transport : Nat) (d : AuthoredDecision)
    (beforeAuthor : (world (r.state origin)).agents.decisions id = none)
    (authored : (world (r.state (origin+1))).agents.decisions id = some d)
    (registered : (fleet (r.state n)).workRequests transport = some (.commit id d))
    (window : ∀ m ≥ origin+1, (timed (r.state m)).current d.key ∧
      ∀ row, (world (r.state m)).dispatch.issues d.key.issue = some row → row.stepless = true) :
    ∃ m ≥ n, (world (r.state m)).dispatch.decided id = some d.work ∨ AuthoredDecisionRefused (r.state m) id d := by
  obtain ⟨birth, _, _, pending, waiting, ready⟩ :=
    storedWorkRequestHasPendingBirth r boot n transport (.commit id d) registered
  have signed : (world (r.state birth)).agents.decisions id = some d := by
    obtain ⟨_, _, _, _, _, _, stored, _⟩ := ready
    exact stored
  have afterAuthor : origin < birth := Classical.byContradiction fun tooEarly => by
    have impossible := authoredDecisionPersists r birth origin id (by omega) d signed
    rw [beforeAuthor] at impossible
    cases impossible
  obtain ⟨m, lower, outcome⟩ := queuedNativeDecisionEventuallyRecordsOutcome r boot service limits
    (fun cut => (r.configurationIsImmutable cut).trans cfg) (birth+1) id transport d pending waiting (by
      intro cut past
      have after : origin+1 ≤ cut := by omega
      exact ⟨authoredDecisionPersists r (origin+1) cut id after d authored, window cut after⟩)
  refine ⟨max n m, Nat.le_max_left _ _, ?_⟩
  rcases outcome with committed | ⟨_, exactRequest, reply, duty, recorded, key⟩
  · have authorAt := authoredDecisionPersists r (origin+1) m id (by omega) d authored
    exact Or.inl ((authoredDecidedPersists r id m d authorAt committed (max n m) (Nat.le_max_right _ _)).2)
  · have authorAt := authoredDecisionPersists r (origin+1) m id (by omega) d authored
    have refused : AuthoredDecisionRefused (r.state m) id d :=
      ⟨authorAt, transport, Or.inl exactRequest, reply, duty, recorded, key⟩
    exact Or.inr (authoredDecisionRefusalPersists r m (max n m) id d (Nat.le_max_right _ _) refused)

#print axioms storedNativeDecisionHasDurableOutcome

end Engine.V7.Contracts.Proofs.R9ARecovery
