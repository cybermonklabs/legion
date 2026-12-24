import Engine.Proofs.R12b.AdmissionEligibility
import Engine.Proofs.R12b.AdmissionRetention
import Engine.Proofs.R9.OutboxFrames

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet
open Engine.V7.Contracts.Proofs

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
  exact ⟨res, row, sent, held, sameId, route, todo, basis, key.symm, ⟨current, managed, blockers⟩, cached⟩

/-- A ticket created under a valid slot cannot lose that slot while its
exact run remains current. An already-working allocation cannot be refused,
and a committed grant cannot be changed to refusal. -/
theorem originalAdmittedSlotPersists (r : Runner Original) (boot : Boots r) {first last : Nat}
    {key : EscalationKey} (later : first ≤ last) (admitted : (fleet (r.state first)).hasAdmittedSlot key)
    (current : (timed (r.state last)).current key) : (fleet (r.state last)).hasAdmittedSlot key := by
  obtain ⟨res, held, resKey, licensed⟩ := admitted
  have initial := (originalAdmissionLedger r boot first).2.1 res held
  have durable := (R9.canonicalRequestsPersist r first).1 res.id res initial
  have stillHeld : res ∈ (fleet (r.state last)).occupied := by
    apply Classical.byContradiction
    intro absent
    obtain ⟨m, after, before, old, removed⟩ :=
      disappearance (fun i => res ∈ (fleet (r.state i)).occupied) later held absent
    rcases originalReleaseObsoletesEpoch r boot m res old removed with ⟨why, refused⟩ | ⟨row, found, obsolete⟩
    · rcases licensed with working | ⟨grant, committed⟩
      · obtain ⟨issued, remembered, needsGrant⟩ := originalGrantReplyWasRequested r boot m res.id refused
        have same := Option.some.inj ((durable m after).symm.trans remembered)
        subst issued
        rw [working] at needsGrant
        cases needsGrant
      · have persistent := originalGrantRepliesPersist r after committed
        rw [refused] at persistent
        cases persistent
    · obtain ⟨currentRow, visible, progress⟩ := IssueRows.originalIssueRowAdvances r (Nat.le_of_lt before) found
      obtain ⟨actual, known, matched, _⟩ := current
      rw [resKey] at visible
      have same := Option.some.inj (visible.symm.trans known)
      subst currentRow
      have oldEpoch := congrArg EscalationKey.epoch resKey
      have nowEpoch : key.epoch = actual.row.basis.epoch := congrArg EscalationKey.epoch matched
      have onward := progress.epoch
      omega
  refine ⟨res, stillHeld, resKey, ?_⟩
  rcases licensed with older | ⟨grant, committed⟩
  · exact Or.inl older
  · exact Or.inr ⟨grant, originalGrantRepliesPersist r later committed⟩

#print axioms originalAdmittedSlotPersists

#print axioms originalGrantSafe

end Engine.V7.Proofs.R12b
