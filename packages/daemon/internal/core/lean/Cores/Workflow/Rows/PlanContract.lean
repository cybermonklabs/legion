import Cores.Workflow.Rows.HeadFailed

/-!
# The plan's contract on a task's line, and where a task that implements returns

The plan validator's sources: `plan/validate.go:912-924` refuses a task with no step of the role implementer that
needs no task, or that names a step of the type implementation; `plan/validate.go:930-940` refuses a step of a role
that reads the pull request (`readsPullRequest`, `plan/validate.go:855-867`: tester, reviewer, acceptance) before the
task's implementer step; and `plan.Line` (`plan/plan.go:537-545`) puts the retro and the merge after the plan's steps.
So in a task that implements, every acceptance, retro and merge step stands after a step of the type implementation
(`ImplFirst`). `ImplFirst` is a weaker consequence of those checks, not a restatement of them: it asks for some
earlier step of the type implementation, where the validator asks for the builtin implementer before each step that
reads the pull request. `PlanContract` adds it to `Contract`.

`returnsToStep_of_contract` derives from it that a task that implements, standing at a step place, returns
to a working step: an implementation step before it, or its own step where that is a working one.
-/

namespace Workflow.Rows

open Workflow Workflow.Rows.HeadFailed

/-- In a task that implements, each acceptance, retro and merge step stands after a step of the type
implementation. -/
def ImplFirst (u : Task) : Prop :=
  implements u = true → ∀ j < u.line.length,
    ((u.line.getD j default).phase = Accepting ∨ (u.line.getD j default).phase = Retro ∨
      (u.line.getD j default).phase = Merging) →
    ∃ i < j, (u.line.getD i default).implements = true

instance (u : Task) : Decidable (ImplFirst u) := by unfold ImplFirst; infer_instance

/-- `Contract`, and the plan's order of a line (`ImplFirst`). -/
def PlanContract (s : State) : Prop := Contract s ∧ ∀ u ∈ s.tasks, ImplFirst u

/-- A step place of a line of fewer than `2 ^ 62` steps is place `j + 1` of some step `j`. -/
theorem stepAt_ok_place (t : Task) (p : Int64) (hN : t.line.length < 2 ^ 62) (h : (stepAt t p).2 = true) :
    ∃ j, j < t.line.length ∧ p = Int64.ofNat (j + 1) := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hp
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hp
    obtain ⟨h1, h2⟩ := hp
    rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
    have h2' : ¬ Int64.ofNat t.line.length < p := h2
    rw [Int64.lt_iff_toInt_lt, ofNat_toInt (by omega)] at h2'
    refine ⟨(p.toInt - 1).toNat, by omega, ?_⟩
    apply Int64.toInt_inj.mp
    rw [ofNat_toInt (by omega)]
    omega

theorem returnsToStep_of_contract (T : Task) (hT : ImplementsAtSteps T) (hF : ImplFirst T)
    (himp : implements T = true) (hN : T.line.length < 2 ^ 62) (hok : (stepAt T T.«at»).2 = true) :
    ReturnsToStep T := by
  obtain ⟨j, hj, hat⟩ := stepAt_ok_place T T.«at» hN hok
  have hs : stepAt T T.«at» = (T.line.getD j default, true) := by rw [hat]; exact stepAt_place T hj hN
  by_cases hp : (T.line.getD j default).phase = Accepting ∨ (T.line.getD j default).phase = Retro ∨
      (T.line.getD j default).phase = Merging
  · obtain ⟨i, hij, himpi⟩ := hF himp j hj hp
    obtain ⟨-, hr, hm⟩ := hT _ (mem_of_getD_implements himpi) himpi
    refine Or.inl ⟨i, by omega, ?_, himpi, hr, hm⟩
    rw [hat, ofNat_toInt (by omega)]
    push_cast
    omega
  · simp only [not_or] at hp
    exact Or.inr (by rw [hs]; exact hp)

/-- info: 'Workflow.Rows.returnsToStep_of_contract' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms returnsToStep_of_contract

end Workflow.Rows
