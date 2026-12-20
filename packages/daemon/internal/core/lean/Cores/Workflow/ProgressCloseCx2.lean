import Cores.Workflow.ProgressCloseCx

/-!
# A configuration the close leaves with no next move, on #10082's core (INFRA-6532)

b66fed97's `ProgressCloseCx2.lean`, read over #10082's copy. The counterexample has the close's shape (`Cx.CloseCx`):
the state keeps the invariant, the close with no engine acts keeps it and meets its contract, its result keeps `Kept`
and holds the configuration named, and the issue does not progress there. It is not an ordering inside the settle: no
pass of the settle handles it, and the close changes no task (`close_static`). Its state is a control of
`ProgressStalls.lean`.

* `cx_mergeMissingAttestationHead`: the merge task, which implements nothing, holds in its read no head a tester read
  (`MergeMissingAttestationHead`; `Stalls.mergeMissingHead_stalls`; `Witnesses/ReachMergeMissing.lean` reaches it by
  facts).

A need passed at no commit is no stall: it finished with no work, so its dependent's join takes no head of it and the
settle moves the dependent (`Faults.EmptyPassJoin.sE_moves`).

On #10082's copy the merge task's read must stand for the state to stay (`readCompared`, main's #9982 rule): with no
read standing and no run, `returnLacking` rejoins the merge task as unreadable, which b66fed97's state lacked.

The ordering configurations b66fed97 planted against the settle's old single pass (`Faults/FinishOwed.lean`,
`Faults/StaleJoinUnrejoined.lean`, `Faults/AttestationReleasable.lean`) are #10082's own settle: its one pass is the
stall `SettleUnfixed` (`Stalls.settleFixpoint_stalls`). b66fed97's `cx_missingAttestationHead` (a tester's join lacks
another attester's head) is the stall `TesterMissingAttestationHead` on #10082, whose fence reads every task
(`Stalls.attestHeadScope_stalls`). b66fed97's `closeProgress_false_heads` read `ProgressWhole.CloseProgress`, which the
close's guarantee no longer is; `Cx.factKeepsProgress_false` refutes the guarantee itself.
-/

namespace Workflow
namespace Progress
namespace Close
namespace CxOrdering

open Stalls Cx

/-- **Stall `MergeMissingAttestationHead`, at the close.** `Stalls.sM`: the merge task `t` implements nothing and
passed; its read stands, having compared `v`'s attestation of `w` at `r`, which its join does not hold. The finish and
the gate wait for the fence (`containsAttestationHeads`), `returnLacking` returns only a task that implements, and the
settle rejoins a passed task only where its join is stale. `w` and `v` are done, so `t` waits for no task, and its read
stands. -/
theorem cx_mergeMissingAttestationHead : CloseCx sM 5 MergeMissingAttestationHead := by
  obtain ⟨h, hc, hK, hX⟩ := mergeMissingHead_stalls
  have hc' : closeFact step sM 5 [] [] = sM := hc
  refine closeCx_static hc' h.inv (by decide +kernel) (by decide +kernel) hK hX ?_
  exact not_progressing_of (t := tM) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- **The configuration is static: the close changes no task.** -/
theorem close_static : (closeFact step sM 5 [] []).tasks = sM.tasks := by
  decide +kernel

/--
info: 'Workflow.Progress.Close.CxOrdering.cx_mergeMissingAttestationHead' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms cx_mergeMissingAttestationHead

/-- info: 'Workflow.Progress.Close.CxOrdering.close_static' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_static

end CxOrdering
end Close
end Progress
end Workflow
