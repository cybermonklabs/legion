import Cores.Workflow.RejoinRound
import Cores.Workflow.ReviewHandler

/-!
# The engine's rejoin clears the round it enters (INFRA-6532, #10082)

LEGION's ruling of 2026-12-19 11:30:16Z and its ruling (A) of 12:50:38Z, over a rejoin function
(`RejoinRound.RejoinClears`): a rejoin leaves the row of the step it enters with no report, its completion's time and
verdict as they were, and no decision but a person's approval held on an `unreported` reviewer's row; at a reviewer's
step no linked pull request holds a decision. The core's rejoin meets it (`RejoinRound.rejoin_clears`), and so does the
engine's rejoin of an attester whose own work is on main, in the review handler's rejection (`engineRejoinAttester`,
`ReviewHandler.lean`; LEGION 2026-12-19 01:28:29Z): `engineRejoin_clears`.

The plant, the engine's rejoin without that clear, is `Faults/EngineRejoinKeepsRound.lean`: on the handler's case 9
the request for changes it keeps still fails the attester's step, so the core refuses the new join's report.
-/

namespace Workflow
namespace EngineRejoinRound

open SettleAttest RejoinRound

theorem engineRejoin_rows (st : Stepping) (ti : Nat) (hi : implements (st.s.tasks.getD ti default) = false)
    (hok : (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true) :
    (engineRejoinAttester st ti).s.rows = st.s.rows.map (fun row =>
      if row.task == (st.s.tasks.getD ti default).id && row.place == firstAttesting (st.s.tasks.getD ti default) &&
        row.role == (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).1.role
      then rejoinedRow row else row) ∧
    (engineRejoinAttester st ti).s.linked =
      if (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).1.role == Reviewer
      then withoutLinkedDecisions st.s.linked else st.s.linked := by
  unfold engineRejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize st.s.tasks.getD ti default = T at hi hok ⊢
  generalize stepAt T (firstAttesting T) = p at hok ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at hok ⊢
  subst hok
  simp only [hi, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte, clearRejoinedRound_eq, engineTell,
    arrived]
  exact ⟨trivial, trivial⟩

/-- The row of the entered step after the engine's rejoin: the `rejoinedRow` of the row found there, else the row of no
completion `rowAt` answers. -/
theorem engineRejoin_rowAt (st : Stepping) (ti : Nat) (hi : implements (st.s.tasks.getD ti default) = false)
    (hok : (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true) :
    let T := st.s.tasks.getD ti default
    let place := firstAttesting T
    let role := (stepAt T place).1.role
    rowAt (engineRejoinAttester st ti).s.rows T.id place role =
      if (rowOf st.s.rows T.id place role).2 then rejoinedRow (rowAt st.s.rows T.id place role)
      else rowAt st.s.rows T.id place role := by
  dsimp only
  rw [(engineRejoin_rows st ti hi hok).1]
  generalize st.s.tasks.getD ti default = T
  generalize firstAttesting T = place
  generalize (stepAt T place).1.role = role
  by_cases h : (rowOf st.s.rows T.id place role).2 = true
  · have hk := rowOf_key h
    have hm : (rowOf (st.s.rows.map fun row =>
        if row.task == T.id && row.place == place && row.role == role then rejoinedRow row else row)
        T.id place role).2 = true := by
      rw [rowOf_map _ (fun r => by split <;> exact ⟨rfl, rfl, rfl⟩), if_pos h]
    rw [rowAt_found hm, rowAt_found h, if_pos h, rowOf_map _ (fun r => by split <;> exact ⟨rfl, rfl, rfl⟩), if_pos h]
    obtain ⟨k1, k2, k3⟩ := hk
    simp [k1, k2, k3]
  · have hm : ¬ (rowOf (st.s.rows.map fun row =>
        if row.task == T.id && row.place == place && row.role == role then rejoinedRow row else row)
        T.id place role).2 = true := by
      rw [rowOf_map _ (fun r => by split <;> exact ⟨rfl, rfl, rfl⟩), if_neg h]
      exact h
    rw [rowAt_missing hm, if_neg h, rowAt_missing h]

/-- **The engine's rejoin clears the round it enters**, as the core's does (LEGION 2026-12-19 11:30:16Z, ruling (A) at
12:50:38Z): no report, the completion's time and verdict kept, no decision but a person's approval held on an
`unreported` row, and at a reviewer's step no linked pull request holding a decision. -/
theorem engineRejoin_clears : RejoinClears engineRejoinAttester := by
  intro st ti hi hok
  have hrow := engineRejoin_rowAt st ti hi hok
  have hl := (engineRejoin_rows st ti hi hok).2
  dsimp only at hrow hl ⊢
  generalize st.s.tasks.getD ti default = T at hi hok hrow hl ⊢
  generalize firstAttesting T = place at hok hrow hl ⊢
  generalize (stepAt T place).1.role = role at hrow hl ⊢
  rw [hrow]
  have hlinked : role = Reviewer → ∀ pr ∈ (engineRejoinAttester st ti).s.linked, decisionHeld pr.decision = false := by
    intro hr
    rw [hl, hr]
    exact withoutLinkedDecisions_holds_none _
  by_cases h : (rowOf st.s.rows T.id place role).2 = true
  · rw [if_pos h]
    exact ⟨rfl, rfl, rfl, rfl, rfl, hlinked⟩
  · rw [if_neg h, rowAt_missing h]
    exact ⟨rfl, rfl, by unfold heldDecision; split <;> rfl, rfl, rfl, hlinked⟩

end EngineRejoinRound
end Workflow

/-- info: 'Workflow.EngineRejoinRound.engineRejoin_clears' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.EngineRejoinRound.engineRejoin_clears
