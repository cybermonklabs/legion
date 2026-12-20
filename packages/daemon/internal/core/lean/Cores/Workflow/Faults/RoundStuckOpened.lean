import Cores.Workflow.Proofs

/-!
# RoundStuckOpened: a review round read open where the rule finds it stuck

`opened` is the copy's `reviewRound` except that a stuck round comes out open. On `Witness.reviewing` with the
reviewer's approval of `h1` while the pull request is at `h2`, doc.go line 718 makes the round stuck (approved other
code), which `roundRule` gives and the copy agrees with (`controls`); so `reviewRound_rule` stated over `opened` is
false (`refutes`).
-/

namespace Workflow.Faults.RoundStuckOpened

open Workflow Workflow.Witness Workflow.RoundRules

def s0 : State := reviewing { approved with head := "h1" }

def opened (s : State) (T : Task) (row : Row) (t : Core.Time) : Round :=
  if (reviewRound s T row t).outcome = .roundStuck then { reviewRound s T row t with outcome := .roundOpen }
  else reviewRound s T row t

theorem controls :
    roundRule s0 (Case.task s0 reviewer) (completedRow s0 200 reviewer) 200 = (.roundStuck, .stuckApprovedOtherCode, 0) ∧
    Stuck s0 200 reviewer := by
  decide +kernel

theorem refutes : ¬ ∀ (s : State) (T : Task) (row : Row) (t : Core.Time),
    judged (opened s T row t) = roundRule s T row t := by
  intro h
  have h1 := h s0 (Case.task s0 reviewer) (completedRow s0 200 reviewer) 200
  revert h1
  decide +kernel

/-- info: 'Workflow.Faults.RoundStuckOpened.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.RoundStuckOpened.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RoundStuckOpened
