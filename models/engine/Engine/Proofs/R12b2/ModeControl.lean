import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

private theorem capturedStartSend {f t : TimedFleet.State} {i id : Nat}
    (commit : NativeDrain.captureCommit f t (.send id) i (.start, id) = true) :
    t.sent id = some () ∧
      ∃ a, (NativeDrain.world f).daemon.attempts id = some a ∧ a.key.issue = i := by
  cases found : (NativeDrain.world f).daemon.attempts id with
  | none => simp [NativeDrain.captureCommit, found] at commit
  | some a =>
    simp [NativeDrain.captureCommit, found] at commit
    exact ⟨commit.1, a, rfl, commit.2.1⟩

/-- An actual send also authors an execution-grant row from its start's stamp.
If that queue uses the original active-mode check, the stale start cannot
commit even when the commit check alone is turned off. -/
theorem staleStartBlockedByGrantQueue {s : NativeDrain.State} {f t : TimedFleet.State}
    {i : IssueId} {effect : OpaqueModeDrain.Effect} {row : Issue}
    (start : effect.kind = .start)
    (queued : (s.rows i).effects (.start, effect.id) = some effect)
    (current : (NativeDrain.world f).dispatch.issues i = some row)
    (old : effect.epoch < row.modeEpoch)
    (fired : NativeDrain.captureCommit f t (.send effect.id) i (NativeDrain.address effect) = true)
    (queueGuard : ∀ address entry, NativeDrain.captureQueue s f t (.send effect.id) i address = some entry →
      ∃ x, (NativeDrain.world f).dispatch.issues i = some x ∧ (s.ledger f i).activeAt x entry) : False := by
  rw [show NativeDrain.address effect = (.start, effect.id) from congrArg (fun k => (k, effect.id)) start] at fired
  obtain ⟨sent, attempt, found, owner⟩ := capturedStartSend fired
  let grant : OpaqueModeDrain.Effect := { effect with kind := .executionGrant }
  have authors : NativeDrain.captureQueue s f t (.send effect.id) i (.executionGrant, effect.id) = some grant := by
    simp [NativeDrain.captureQueue, found, queued, owner, sent, grant]
  obtain ⟨x, existsAt, active⟩ := queueGuard _ _ authors
  have same := Option.some.inj (existsAt.symm.trans current)
  have eq : row.modeEpoch = effect.epoch := same ▸ active.2.2.2.1
  exact (Nat.ne_of_lt old) eq.symm

/-- The configured original rejects the stale start at its associated grant queue. -/
theorem configuredStaleStartCannotCommit {r : Runner Original} {n i effect row}
    (configured : (r.state n).native.limits.isSome = true)
    (start : effect.kind = .start) (current : (world (r.state n)).dispatch.issues i = some row)
    (old : effect.epoch < row.modeEpoch) (input : InputTrace)
    (label : (r.event n).capturedFleet = some (.send effect.id)) : ¬ (project r input).effectAt n i effect := by
  intro receipt
  obtain ⟨queued, fired⟩ := (projectedModeReceipt r input n i _ effect configured label).mp receipt
  have valid := r.nativeStepAt n _ rfl (by intro a tag; rw [tag] at label; cases label)
  have gate := (valid.captureEdge configured label).1
  simp only [Runner.policy, ite_self] at gate
  have address : NativeDrain.address effect = (.start, effect.id) :=
    congrArg (fun k => (k, effect.id)) start
  rw [address] at queued
  exact staleStartBlockedByGrantQueue start queued current old fired
    (fun address entry capture => (gate.2.1 i address entry capture).2.2)

#print axioms staleStartBlockedByGrantQueue
#print axioms configuredStaleStartCannotCommit

end Engine.V7.Proofs.R12b2
