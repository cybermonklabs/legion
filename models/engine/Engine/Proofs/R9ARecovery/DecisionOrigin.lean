import Engine.Proofs.Outbox.WorkAuthorStamp
import Engine.Proofs.R9ARecovery.ActionHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- A historical work decision names a single authoring edge and its
exact native stamp. The result reads that edge even when the query lands
after a mode cutover. -/
theorem authoredDecisionOpensExactNativeWindow (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (d : AuthoredDecision)
    (stored : (world (r.state n)).agents.decisions id = some d) :
    ∃ origin < n, ∃ prior row,
      (world (r.state origin)).agents.decisions id = none ∧
      (world (r.state (origin+1))).agents.decisions id = some d ∧
      (world (r.state origin)).dispatch.issues d.key.issue = some prior ∧
      (world (r.state origin)).decisionMayCommit d prior ∧
      (world (r.state (origin+1))).dispatch.issues d.key.issue = some row ∧
      Outbox.WorkWindowAt (r.state (origin+1)) d.key.issue (.workDecision, id) row
        ⟨id, .workDecision, .a2, d.modeEpoch⟩ := by
  obtain ⟨origin, before, _, prior, absent, authored, _, _, known, authority⟩ :=
    storedDecisionHasExactAuthoredDebt r boot n id d stored
  obtain ⟨seenAt, _, candidate, label, found, fresh, written⟩ := Ownership.workDecisionHistory r boot n id d stored
  have sameEdge : seenAt = origin := by
    apply Nat.le_antisymm
    · apply Classical.byContradiction
      intro notBefore
      have impossible := authoredDecisionPersists r (origin+1) seenAt id (by omega) d authored
      rw [fresh] at impossible
      cases impossible
    · apply Classical.byContradiction
      intro notAfter
      have impossible := authoredDecisionPersists r (seenAt+1) origin id (by omega) d written
      rw [absent] at impossible
      cases impossible
  subst seenAt
  have exactRow := Option.some.inj (known.symm.trans found)
  subst candidate
  let stamp : OpaqueModeDrain.Effect := ⟨id, .workDecision, .a2, d.modeEpoch⟩
  have queued : NativeDrain.captureQueue (r.state origin).native.drain (timed (r.state origin))
      (timed (r.state (origin+1))) (.base (.engine (.engine (.workDecided id)))) d.key.issue (.workDecision, id) = some stamp := by
    change (if decide (id = id ∧ (world (r.state origin)).agents.decisions id = none) &&
      ((world (r.state (origin+1))).agents.decisions id).any (fun a => decide (a.key.issue = d.key.issue)) then
        ((world (r.state origin)).dispatch.issues d.key.issue).map (fun x =>
          (⟨id, .workDecision, NativeDrain.issueMode x,
            ((world (r.state (origin+1))).agents.decisions id |>.map AuthoredDecision.modeEpoch).getD x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = _
    simp [stamp, known, absent, authored, NativeDrain.issueMode, authority.2.2.1]
  obtain ⟨row, present, window⟩ := Outbox.authorOpensWindow r boot limits configured origin d.key.issue
    (.workDecision, id) stamp _ label queued
  exact ⟨origin, before, prior, row, absent, authored, known, authority, present, window⟩

#print axioms authoredDecisionOpensExactNativeWindow

end Engine.V7.Contracts.Proofs.R9ARecovery
