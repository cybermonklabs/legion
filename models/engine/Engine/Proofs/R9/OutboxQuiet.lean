import Engine.Proofs.R9.OutboxEnable
import Engine.Proofs.R9.OutboxFrames
import Engine.Proofs.R9.OutboxMode

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A permanently unanswered work request must eventually need a fresh
commit on every quiet cut. A quiet replay or refusal is a real enabled
Dispatch answer even when no author stamp is current. -/
theorem quietWorkMustNeedFreshCommit (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (n id : Nat) (duty : DispatchDuty) (stored : (fleet (r.state n)).workRequests id = some duty)
    (unanswered : ∀ m ≥ n, (fleet (r.state m)).workReplies id = none) :
    ∃ k ≥ n, ∀ m ≥ k, (r.state m).native.pendingInput = none →
      duty.effect.ready (world (r.state m)) ∧ ¬ duty.effect.completed (world (r.state m)) := by
  have mode := bootedOutboxMode r boot (.work id duty) n stored
  apply Classical.byContradiction
  intro noTail
  have forever (k : Nat) (later : n ≤ k) :
      ∃ m ≥ k, (r.state m).native.pendingInput = none ∧
        (duty.effect.completed (world (r.state m)) ∨
          (¬ duty.effect.ready (world (r.state m)) ∧ ¬ duty.effect.completed (world (r.state m)))) := by
    apply Classical.byContradiction
    intro absent
    apply noTail
    refine ⟨k, later, fun m after quiet => ⟨?_, ?_⟩⟩
    · apply Classical.byContradiction
      intro invalid
      exact absent ⟨m, after, quiet, by
        by_cases completed : duty.effect.completed (world (r.state m))
        · exact Or.inl completed
        · exact Or.inr ⟨invalid, completed⟩⟩
    · intro done
      exact absent ⟨m, after, quiet, Or.inl done⟩
  have selected := fairPendingWorkReply r dispatch n id duty stored (unanswered n (Nat.le_refl _)) (by
    intro k later _
    obtain ⟨m, after, quiet, replayOrRefuse⟩ := forever k later
    have atLeast := Nat.le_trans later after
    have sent := (canonicalRequestsPersist r n).2 id duty stored m atLeast
    have kept := modeFramePersists r n mode m atLeast
    have pinned : r.policy m = Original := by simp [Runner.policy]
    obtain ⟨e, t, _, label, actual, urgency, _⟩ :=
      settledWorkReplyEnabled (r.state m) id duty sent (unanswered m atLeast) quiet kept replayOrRefuse
    exact ⟨m, after, e, t, label, pinned.symm ▸ actual, pinned.symm ▸ urgency⟩)
  obtain ⟨m, later, _, _, _, reply, written, _⟩ := selected
  rw [unanswered (m + 1) (Nat.le_trans later (Nat.le_succ m))] at written
  cases written

/-- A permanently unanswered grant must eventually have a committed
canonical answer on every quiet cut. A correlated refusal needs no live
admission stamp and cannot be starved by the issue's drain state. -/
theorem quietGrantMustBeCommitIfUnanswered (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (n id : Nat) (res : Admission.Reservation) (stored : (fleet (r.state n)).grants id = some res)
    (route : res.route = .needsGrant) (unanswered : ∀ m ≥ n, (fleet (r.state m)).grantReplies id = none) :
    ∃ k ≥ n, ∀ m ≥ k, (r.state m).native.pendingInput = none →
      ∃ grant, ((fleet (r.state m)).admission.answer res).1 = .committed grant := by
  have mode := bootedOutboxMode r boot (.grant id res) n stored
  apply Classical.byContradiction
  intro noTail
  have forever (k : Nat) (later : n ≤ k) :
      ∃ m ≥ k, (r.state m).native.pendingInput = none ∧
        ∃ reason, ((fleet (r.state m)).admission.answer res).1 = .refused reason := by
    apply Classical.byContradiction
    intro absent
    apply noTail
    refine ⟨k, later, fun m after quiet => ?_⟩
    cases decision : ((fleet (r.state m)).admission.answer res).1 with
    | committed grant => exact ⟨grant, rfl⟩
    | refused reason => exact (absent ⟨m, after, quiet, reason, decision⟩).elim
  have selected := fairPendingGrantReply r dispatch n id res stored (unanswered n (Nat.le_refl _)) (by
    intro k later _
    obtain ⟨m, after, quiet, reason, refusal⟩ := forever k later
    have atLeast := Nat.le_trans later after
    have sent := (canonicalRequestsPersist r n).1 id res stored m atLeast
    have kept := modeFramePersists r n mode m atLeast
    have pinned : r.policy m = Original := by simp [Runner.policy]
    obtain ⟨e, t, label, actual, urgency, _⟩ := refusedGrantReplyEnabled (r.state m) id res sent
      route (unanswered m atLeast) quiet kept reason refusal
    exact ⟨m, after, e, t, label, pinned.symm ▸ actual, pinned.symm ▸ urgency⟩)
  obtain ⟨m, later, _, _, _, written⟩ := selected
  rw [unanswered (m + 1) (Nat.le_trans later (Nat.le_succ m))] at written
  cases written

#print axioms quietWorkMustNeedFreshCommit
#print axioms quietGrantMustBeCommitIfUnanswered

end Engine.V7.Contracts.Proofs.R9
