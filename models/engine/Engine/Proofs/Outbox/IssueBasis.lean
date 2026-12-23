import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

/-- Keeping a revision keeps the entire operational row; an edit advances it
strictly. Close evidence and native-mode metadata are not part of this row. -/
def RowAdvance (old new : Issue) : Prop :=
  old.row = new.row ∨ old.row.basis.revision < new.row.basis.revision

def IssueBasisFrame (s t : World) : Prop :=
  ∀ i old, s.dispatch.issues i = some old → ∃ new, t.dispatch.issues i = some new ∧ RowAdvance old new

theorem RowAdvance.trans {a b c : Issue} (ab : RowAdvance a b) (bc : RowAdvance b c) : RowAdvance a c := by
  rcases ab with sameAB | newerAB <;> rcases bc with sameBC | newerBC
  · exact Or.inl (sameAB.trans sameBC)
  · exact Or.inr (by rwa [sameAB])
  · exact Or.inr (by rwa [← sameBC])
  · exact Or.inr (Nat.lt_trans newerAB newerBC)

private theorem issueTableUnchanged {s t : World} (same : t.dispatch.issues = s.dispatch.issues) : IssueBasisFrame s t :=
  fun i old found => ⟨old, (congrFun same i).trans found, Or.inl rfl⟩

private theorem issuePutAdvances {s t : World} {i : IssueId} {before after : Issue}
    (found : s.dispatch.issues i = some before)
    (putRow : t.dispatch.issues = put s.dispatch.issues i (some after))
    (advances : RowAdvance before after) : IssueBasisFrame s t := by
  intro j old stored
  rw [putRow]
  by_cases owns : j = i
  · subst j
    have equal := Option.some.inj (found.symm.trans stored)
    subst old
    exact ⟨after, by simp [put], advances⟩
  · exact ⟨old, by simpa only [put, ite_eq_right owns] using stored, Or.inl rfl⟩

private theorem issueCreateKeepsOtherRows {s t : World} {i : IssueId} {after : Issue}
    (absent : s.dispatch.issues i = none)
    (putRow : t.dispatch.issues = put s.dispatch.issues i (some after)) : IssueBasisFrame s t := by
  intro j old stored
  have other : j ≠ i := by
    rintro rfl
    rw [absent] at stored
    cases stored
  exact ⟨old, by rwa [putRow, put, ite_eq_right other], Or.inl rfl⟩

private theorem grantAdvancesRow {row after : V3.IssueRow} {read : V3.Basis} {grant : V3.Grant}
    (granted : V3.grantAdmission row read true = some (after, grant)) :
    row.basis.revision < after.basis.revision := by
  unfold V3.grantAdmission at granted
  split at granted
  · cases granted
    exact Nat.lt_succ_self _
  · cases granted

theorem stopFamilyAdvancesBasis (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor)
    (parent : s.dispatch.issues key.issue = some row) : IssueBasisFrame s (s.stopFamily key row actor) := by
  intro i old found
  by_cases root : i = key.issue
  · subst i
    have equal := Option.some.inj (parent.symm.trans found)
    subst old
    exact ⟨row.withStop key actor, by simp [World.stopFamily, put], Or.inr (Nat.lt_succ_self _)⟩
  · by_cases affected : s.stopDescendant key.issue i
    · by_cases done : old.row.status = .done
      · exact ⟨old, by simp [World.stopFamily, put, root, affected, found, done], Or.inl rfl⟩
      · exact ⟨old.withStop (old.key i) actor, by simp [World.stopFamily, put, root, affected, found, done],
          Or.inr (Nat.lt_succ_self _)⟩
    · exact ⟨old, by simp [World.stopFamily, put, root, affected, found], Or.inl rfl⟩

theorem worldStepAdvancesBasis {s t : World} {p e} (move : Move s p e t) : IssueBasisFrame s t := by
  cases move <;> try exact issueTableUnchanged rfl
  case create => exact issueCreateKeepsOtherRows (by assumption) rfl
  case admit => exact issuePutAdvances (by assumption) rfl (Or.inr (grantAdvancesRow (by assumption)))
  case resume => exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))
  case reparent => exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))
  case recordBasis => exact issuePutAdvances (by assumption) rfl (Or.inl rfl)
  case close => exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))
  case stop =>
    expose_names
    have seen : s.dispatch.issues key.issue = some x := by rw [epoch]; exact current
    exact stopFamilyAdvancesBasis s key x actor seen
  case fenceMode => exact issuePutAdvances (by assumption) rfl (Or.inl rfl)

#print axioms stopFamilyAdvancesBasis
#print axioms worldStepAdvancesBasis

end Engine.V7.Contracts.Proofs.Outbox
