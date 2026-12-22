import Cores.Acceptance.Settle.Common

/-!
# A pass that makes a task done mid-loop with its attestation incomplete is no settle

doc.go "To settle the attestations" makes done "each task whose attestation is complete"; doc.go "To move on" makes a
task done past its last place by its own move; doc.go "The merge's gate opens" makes done, before the merge's gate is
read at a task's move, each task whose attestation is then complete. `AttestRule`'s last clause states that bound for
every task of the output (`SettleAttest.DoneOrigin`): a task done at the end and not in the input was made done in one
of those three ways.

`midCase`: `x` passed, its own head not proved by a read, so its attestation is not complete; `y` waits for
attestation at its last place, its row completed at no commit, on a line with no merge, so it moves on and no gate is
read. The copy moves `y`, which passed at no commit, so the settle's next pass finishes it, and leaves `x` passed
(`mid_facts`, the control). `midOut` is the copy's output with `x` made done, as if `y`'s move had made it done.
`midOut_is_not_a_settle` refutes it by `AttestRule`'s last clause alone: `x`'s attestation is not complete by the
rounds' reading, `x` does not move, and the one other task's move reads no gate.
-/

namespace Workflow.Acceptance.Settle.DoneMidLoop

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def midCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "x", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h", joinedHead := "h" },
        { dupTask with id := "y", wait := WaitAttestation }],
      rows := [{ (default : Row) with task := "y", place := 1, role := Implementer, completed := 1 }] },
    effects := [], «at» := 0 }

/-- The copy's output with `x` made done. -/
def midOut : Stepping :=
  { settleAttestations midCase with
    s.tasks := [{ midCase.s.tasks.getD 0 default with state := TaskDone, wait := "" },
                (settleAttestations midCase).s.tasks.getD 1 default] }

/-- `x`'s attestation is not complete, `y` moves on and reads no gate, and the copy leaves `x` passed and `y`, passed at
no commit, done. -/
theorem mid_facts :
    ¬ AttestationComplete midCase.s (midCase.s.tasks.getD 0 default) ∧
    ((finishedTasks midCase.s).getD 0 default).state = TaskPassed ∧
    SettleAttest.MovesOn midCase.s (midCase.s.tasks.getD 1 default) ∧
    ¬ GateRead (midCase.s.tasks.getD 1 default) ∧
    ((settleAttestations midCase).s.tasks.getD 0 default).state = TaskPassed ∧
    ((settleAttestations midCase).s.tasks.getD 1 default).state = TaskDone ∧
    (midOut.s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- `x` has no `DoneOrigin`. -/
theorem no_origin : ¬ DoneOrigin midCase 0 := by
  rintro (h | h | ⟨n, hn, hne, -, hg, -⟩)
  · exact absurd h (by decide +kernel)
  · exact absurd h (by decide +kernel)
  · have h1 : n = 1 := by
      have : midCase.s.tasks.length = 2 := rfl
      omega
    subst h1
    exact absurd hg (by decide +kernel)

/-- `AttestRule`'s last clause refuses `midOut`'s `x`. -/
theorem rule_refuses (m : List Effect) (h : AttestRule midCase 0 (midOut.s.tasks.getD 0 default) m) : False := by
  unfold AttestRule at h
  obtain ⟨-, -, -, -, -, -, h7⟩ := h
  exact no_origin (h7 (by decide +kernel) (by decide +kernel))

/-- `midOut` fails the rule of `x`, so the first pass of a `Settle` and `settle_moves`' statement with it. -/
theorem midOut_is_not_a_settle :
    ¬ AttestationsSettled midCase midOut ∧ ¬ SettleMovesFor (patched midCase midOut) := by
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact rule_refuses m ((hr rfl rfl).1 0 (by decide))
  · have hb := h midCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact rule_refuses m ((hr rfl rfl).1 0 (by decide))

/--
info: 'Workflow.Acceptance.Settle.DoneMidLoop.midOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms midOut_is_not_a_settle

end Workflow.Acceptance.Settle.DoneMidLoop
