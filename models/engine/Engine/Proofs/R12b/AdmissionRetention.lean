import Engine.Proofs.R12b.AdmissionLedger
import Engine.Proofs.R12b.IssueRows

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts IssueRows

private theorem routeStatus {row : Issue} {route : Admission.Route} (legal : Admission.Issue.route row route) :
    AdmissibleStatus row.row := by
  cases route
  · exact Or.inl legal
  · exact Or.inr legal

private theorem newbornMatchesRow {s t : Admission.State} {id res}
    (edge : Admission.Step s .daemon (.reserve id) t) (added : res ∈ t.occupied) (fresh : res ∉ s.occupied) :
    ∃ row, t.world.dispatch.issues res.key.issue = some row ∧ res.key.epoch = row.row.basis.epoch ∧
      res.basis = row.row.basis ∧ AdmissibleStatus row.row := by
  cases edge
  expose_names
  rcases List.mem_cons.mp added with same | old
  · subst res
    exact ⟨x, eligible.1.1, rfl, rfl, routeStatus eligible.2.1⟩
  · exact (fresh old).elim

/-- A currently occupied slot never names an epoch newer than its issue.
At the same epoch its issue must still be waiting or working. -/
theorem originalOccupiedIssue (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∀ res ∈ (fleet (r.state n)).occupied, ∃ row,
      (world (r.state n)).dispatch.issues res.key.issue = some row ∧
      res.key.epoch ≤ row.row.basis.epoch ∧
      (res.key.epoch = row.row.basis.epoch → AdmissibleStatus row.row) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    intro res held
    change res ∈ (r.state 0).fleet.fleet.occupied at held
    rw [empty] at held
    cases held
  | succ n prior =>
    intro res current
    by_cases old : res ∈ (fleet (r.state n)).occupied
    · obtain ⟨before, found, earlier, allowed⟩ := prior res old
      obtain ⟨after, present, advanced⟩ := originalIssueRowAdvances r (Nat.le_succ n) found
      refine ⟨after, present, Nat.le_trans earlier advanced.epoch, ?_⟩
      intro same
      have stepEpoch := advanced.epoch
      have exactBefore : res.key.epoch = before.row.basis.epoch := by omega
      have exactAfter : before.row.basis.epoch = after.row.basis.epoch := by omega
      exact advanced.keepsStatus exactAfter (allowed exactBefore)
    · have native := originalReservationUsesNativeReserve r n res ⟨current, old⟩
      obtain ⟨row, found, epoch, _, allowed⟩ := newbornMatchesRow native current old
      exact ⟨row, found, Nat.le_of_eq epoch, fun _ => allowed⟩

theorem originalReleaseObsoletesEpoch (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (held : res ∈ (fleet (r.state n)).occupied)
    (removed : res ∉ (fleet (r.state (n + 1))).occupied) :
    (∃ why, (fleet (r.state n)).grantReplies res.id = some (.refused why)) ∨
      ∃ row, (world (r.state n)).dispatch.issues res.key.issue = some row ∧ res.key.epoch < row.row.basis.epoch := by
  rcases originalReleaseHasNativeReason r boot n res held removed with refused | ⟨row, known, reason⟩
  · exact Or.inl refused
  · obtain ⟨existing, present, le, live⟩ := originalOccupiedIssue r boot n res held
    have equal := Option.some.inj (present.symm.trans known)
    subst existing
    refine Or.inr ⟨row, known, Nat.lt_of_le_of_ne le ?_⟩
    intro epoch
    have same : res.key = row.key res.key.issue := by
      cases explicit : res.key with
      | mk issue number =>
        rw [explicit] at epoch
        change number = row.row.basis.epoch at epoch
        simp [Issue.key, epoch]
    have status := live epoch
    rcases reason with stale | done | backlog | icebox | triage
    · exact stale same.symm
    all_goals simp [AdmissibleStatus, *] at status

/-- The original release path removes only an issue whose exact grant was
refused or whose reservation binds an obsolete run epoch. -/
theorem originalSlotRetention (r : Runner Original) (boot : Boots r) : SlotRetention r := by
  intro n res held removed
  rcases originalReleaseObsoletesEpoch r boot n res held removed with refused | ⟨row, known, later⟩
  · exact Or.inl refused
  · exact Or.inr ⟨row, known, Or.inr (Or.inr (fun same =>
      (Nat.ne_of_lt later) (congrArg EscalationKey.epoch same)))⟩

#print axioms originalOccupiedIssue
#print axioms originalReleaseObsoletesEpoch
#print axioms originalSlotRetention

end Engine.V7.Proofs.R12b
