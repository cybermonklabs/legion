import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

private theorem capturedStartSend {f t : TimedFleet.State} {e : TimedFleet.Event} {i id : Nat}
    (commit : NativeDrain.captureCommit f t e i (.start, id) = true) :
    e = .send id ∧ t.sent id = some () ∧
      ∃ a, (NativeDrain.world f).daemon.attempts id = some a ∧ a.key.issue = i := by
  cases e <;> try (cases commit)
  case send sent =>
    unfold NativeDrain.captureCommit at commit
    cases found : (NativeDrain.world f).daemon.attempts id with
    | none => simp [found] at commit
    | some a =>
      simp [found] at commit
      exact ⟨congrArg TimedFleet.Event.send commit.1.1, commit.1.2, a, rfl, commit.2.1⟩
  case base action =>
    cases action <;> try (cases commit)
    all_goals
      first
      | (cases ‹Admission.Action› <;> cases commit)
      | (cases ‹WorkAction› <;> cases commit)
      | (cases ‹TerminalAction› <;> cases commit)
      | (cases ‹V7.Action› <;> try (cases commit); cases ‹Engine.V6.Event› <;> cases commit)

/-- An actual send also authors an execution-grant row from its start's stamp.
If that queue uses the original active-mode check, the stale start cannot
commit even when the commit check alone is turned off. -/
theorem staleStartBlockedByGrantQueue {s : NativeDrain.State} {f t : TimedFleet.State}
    {e : TimedFleet.Event} {i : IssueId} {effect : OpaqueModeDrain.Effect} {row : Issue}
    (start : effect.kind = .start)
    (queued : (s.rows i).effects (.start, effect.id) = some effect)
    (current : (NativeDrain.world f).dispatch.issues i = some row)
    (old : effect.epoch < row.modeEpoch)
    (fired : NativeDrain.captureCommit f t e i (NativeDrain.address effect) = true)
    (queueGuard : ∀ address entry, NativeDrain.captureQueue s f t e i address = some entry →
      ∃ x, (NativeDrain.world f).dispatch.issues i = some x ∧ (s.ledger f i).activeAt x entry) : False := by
  rw [show NativeDrain.address effect = (.start, effect.id) from congrArg (fun k => (k, effect.id)) start] at fired
  obtain ⟨rfl, sent, attempt, found, owner⟩ := capturedStartSend fired
  let grant : OpaqueModeDrain.Effect := { effect with kind := .executionGrant }
  have authors : NativeDrain.captureQueue s f t (.send effect.id) i (.executionGrant, effect.id) = some grant := by
    simp [NativeDrain.captureQueue, found, queued, owner, sent, grant]
  obtain ⟨x, existsAt, active⟩ := queueGuard _ _ authors
  have same := Option.some.inj (existsAt.symm.trans current)
  have eq : row.modeEpoch = effect.epoch := same ▸ active.2.2.2.1
  exact (Nat.ne_of_lt old) eq.symm

/-- On the original shared runner, even the stale-epoch profile cannot take
the native fault edge: it does not bypass the associated queue guard. -/
theorem configuredStaleStartCannotCommit {rules : Rules} {r : Runner rules} {n i effect row}
    (configured : (r.state n).native.limits.isSome = true)
    (start : effect.kind = .start) (current : (world (r.state n)).dispatch.issues i = some row)
    (old : effect.epoch < row.modeEpoch) (input : InputTrace) : ¬ (project r input).effectAt n i effect := by
  intro receipt
  change (if (r.state n).native.limits.isSome then CapturedModeCommit r n i effect
    else ModeCommitAt r n i effect) at receipt
  rw [ite_eq_left configured] at receipt
  obtain ⟨⟨event, label, fired⟩, queued, _, _⟩ := receipt
  have valid := r.nativeStepAt n _ rfl (by intro a tag; rw [tag] at label; cases label)
  have gate := (valid.captureEdge configured label).1
  have address : NativeDrain.address effect = (.start, effect.id) :=
    congrArg (fun k => (k, effect.id)) start
  change ((r.state n).native.drain.rows i).effects (NativeDrain.address effect) = some effect at queued
  rw [address] at queued
  exact staleStartBlockedByGrantQueue start queued current old fired
    (fun address entry capture => (gate.2.1 i address entry capture).2.2)

#print axioms staleStartBlockedByGrantQueue
#print axioms configuredStaleStartCannotCommit

end Engine.V7.Proofs.R12b2
