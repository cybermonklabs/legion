import Cores.Acceptance.Settle.Common

/-!
# A settle that makes done only the tasks complete before it starts is no settle

The copy's `finishAttested` (Go `attest.go:873-907`, Lean `Attest.lean:623-631`) makes done "until a round makes none":
a task whose attestation becomes complete once a task it needs is made done is made done in the same settle. At
`e6eeae09` `AttestRule` read `AttestationComplete` in the settle's input only, so `oneRoundOut` (one round of
`finishPass`) met `settle_moves` and `settle_passes`. `AttestRule`'s last clause now reads the rounds of
doc.go "To settle the attestations" repeated until a round makes none (`finishedTasks`), which make `x` done.

`chainCase`: `y` passed and complete; `x` passed, needs `y`, and is complete once `y` is done. The copy makes both
done (`chain_facts`, the control); `oneRoundOut_is_not_a_settle` states that `oneRoundOut` fails the rule.
-/

namespace Workflow.Acceptance.Settle.OneRound

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def chainCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "y", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "hy",
          joinedHead := "hy", joinedInputs := [{ key := "head:y", head := "hy" }], readComparedKnown := true },
        { (default : Task) with
          id := "x", needs := ["y"], line := [dupStep], «at» := 1, state := TaskPassed,
          passedHead := "hx", joinedHead := "hx",
          joinedInputs := [{ key := "head:x", head := "hx" }, { key := "y", head := "hy" }],
          readCompared := [{ key := "y", head := "hy" }], readComparedKnown := true }] },
    effects := [], «at» := 0 }

def oneRoundOut : Stepping :=
  { chainCase with
    s.tasks := [{ chainCase.s.tasks.getD 0 default with state := TaskDone, wait := "" }, chainCase.s.tasks.getD 1 default] }

theorem chain_facts :
    AttestationComplete chainCase.s (chainCase.s.tasks.getD 0 default) ∧
    ¬ AttestationComplete chainCase.s (chainCase.s.tasks.getD 1 default) ∧
    AttestationComplete oneRoundOut.s (oneRoundOut.s.tasks.getD 1 default) ∧
    (finishPass chainCase).s.tasks = oneRoundOut.s.tasks ∧ (finishPass chainCase).effects = [] ∧
    ((settleAttestations chainCase).s.tasks.getD 1 default).state = TaskDone ∧
    (oneRoundOut.s.tasks.getD 1 default).state = TaskPassed := by
  decide +kernel

theorem not_one_round (out : Stepping) (m : List Effect) (h : AttestRule chainCase 1 (out.s.tasks.getD 1 default) m)
    (ho : (out.s.tasks.getD 1 default).state = TaskPassed) : False := by
  unfold AttestRule at h
  obtain ⟨-, -, -, -, h5, -⟩ := h
  have hd : ((finishedTasks chainCase.s).getD 1 default).state = TaskDone := by decide +kernel
  have h6 := congrArg Task.state (h5 hd)
  rw [hd, ho] at h6
  exact absurd h6 (by decide)

/-- `oneRoundOut` fails the rule of `x`, so the first pass of a `Settle` and `settle_moves`' statement with it. -/
theorem oneRoundOut_is_not_a_settle :
    ¬ AttestationsSettled chainCase oneRoundOut ∧ ¬ SettleMovesFor (patched chainCase oneRoundOut) := by
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact not_one_round oneRoundOut m ((hr rfl rfl rfl).1 1 (by decide)) (by decide +kernel)
  · have hb := h chainCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact not_one_round oneRoundOut m ((hr rfl rfl rfl).1 1 (by decide)) (by decide +kernel)

/--
info: 'Workflow.Acceptance.Settle.OneRound.oneRoundOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms oneRoundOut_is_not_a_settle

end Workflow.Acceptance.Settle.OneRound
