import Engine.Proofs.R12b.AdmissionEligibility
import Engine.Proofs.R12b.AdmissionRetention
import Engine.Proofs.R9.OutboxFrames

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private theorem disappearance (present : Nat → Prop) {first last : Nat}
    (ordered : first ≤ last) (before : present first) (absent : ¬ present last) :
    ∃ m, first ≤ m ∧ m < last ∧ present m ∧ ¬ present (m + 1) := by
  classical
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le ordered
  clear ordered
  induction k with
  | zero => exact (absent before).elim
  | succ k prior =>
    by_cases still : present (first + k)
    · exact ⟨first + k, Nat.le_add_right .., Nat.lt_succ_self _, still, absent⟩
    · obtain ⟨m, after, early, old, missing⟩ := prior still
      exact ⟨m, after, Nat.lt_trans early (Nat.lt_succ_self _), old, missing⟩

private theorem holdUntilAnswer (r : Runner Original) (boot : Boots r) {n id : Nat} {res : Admission.Reservation}
    {row : Issue} (sent : (fleet (r.state n)).grants id = some res) (sameId : res.id = id)
    (pending : (fleet (r.state n)).grantReplies id = none)
    (current : (world (r.state n)).dispatch.issues res.key.issue = some row) (basis : res.basis = row.row.basis) :
    res ∈ (fleet (r.state n)).occupied ∧ row.key res.key.issue = res.key := by
  obtain ⟨start, early, held, oldRow, _, oldKey, oldBasis⟩ := originalRequestBornHeld r boot n id res sent
  have fromBirth : oldRow.row.basis.epoch = res.key.epoch := congrArg EscalationKey.epoch oldKey
  have asIssued : res.key.epoch = res.basis.epoch := fromBirth.symm.trans (congrArg V3.Basis.epoch oldBasis.symm)
  have epoch : res.key.epoch = row.row.basis.epoch := asIssued.trans (congrArg V3.Basis.epoch basis)
  have sameKey : row.key res.key.issue = res.key := by
    cases explicit : res.key with
    | mk issue number =>
      rw [explicit] at epoch
      change number = row.row.basis.epoch at epoch
      simp [Issue.key, epoch]
  refine ⟨?_, sameKey⟩
  apply Classical.byContradiction
  intro missing
  obtain ⟨m, _, later, occupied, removed⟩ := disappearance (fun k => res ∈ (fleet (r.state k)).occupied) early held missing
  rcases originalReleaseObsoletesEpoch r boot m res occupied removed with ⟨why, refused⟩ | ⟨old, found, obsolete⟩
  · rw [sameId] at refused
    have neverReset := originalGrantRepliesPersist r (Nat.le_of_lt later) refused
    rw [pending] at neverReset
    cases neverReset
  · obtain ⟨next, saved, advances⟩ := IssueRows.originalIssueRowAdvances r (Nat.le_of_lt later) found
    have equal := Option.some.inj (saved.symm.trans current)
    subst next
    have inherited := advances.epoch
    omega

/-- Issuance and release history guarantee a successful reply still owns
its reservation; the typed cache proof identifies Dispatch's current verdict. -/
theorem originalGrantSafe (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) : GrantSafe r (project r input) := by
  refine ⟨fun n => (originalAdmissionLedger r boot n).1, ?_⟩
  intro n id grant pending written
  obtain ⟨_, res, row, sent, sameId, route, current, todo, basis, managed, cached⟩ :=
    originalGrantCommitHasBasis r boot pending written
  obtain ⟨held, key⟩ := holdUntilAnswer r boot sent sameId pending current basis
  have durable : (fleet (r.state (n + 1))).grantReplies id ≠ none := by
    rw [written]; intro impossible; cases impossible
  have handler := (R9.grantReplyHasExactHandler r n id res sent pending durable).1
  have notPublication (q : RuleRunner.EligibilityVerdict) (taken : r.event n = .eligibility q) : False := by
    change timedEvent (r.event n) = some (.base (.admission (.reply id))) at handler
    rw [taken] at handler
    cases handler
  have blockers := originalBlockerCacheBefore r boot input fits n res.key.issue notPublication
  change (fleet (r.state n)).eligibility res.key.issue = some ⟨row.row.basis, true⟩ at cached
  rw [cached] at blockers
  exact ⟨res, row, sent, held, sameId, route, todo, basis, key, ⟨current, managed, blockers⟩, cached⟩

#print axioms originalGrantSafe

end Engine.V7.Proofs.R12b
