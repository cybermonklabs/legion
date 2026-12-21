import Cores.Workflow.ProgressCloseCx

/-!
# The stale and failed own evidence #10082's close leaves (INFRA-6532)

b66fed97's `ProgressCloseCx3.lean`, read over #10082's copy, whose settle runs no attesting step again of a task that
implements and whose merge's gate does not open on main first.

* `cx_selfFail` (`FailedAtHead`, the gap `SelfCovered`): one task that implements and attests itself, its own evidence a
  fail of itself at its current passed head. #10082's settle never runs its attesting step again (`rejoinAttester`
  returns at once for a task that implements). The close leaves it as it is (`selfFail_close`).
* `noReadHead_control`: the merge task `m` at its gate, its evidence a current pass of `t` that records no read head.
  The close leaves it as it is and no task has a next move, while the result holds none of the stall configurations
  (`Excluded`): it is `Kept` (`PassReadHead`) that excludes it, which every fact keeps (`ProgressPassHead.lean`).
  `readHead_control`: the same pass with a read head is no finding, and `m` covers `t`.

Dropped from b66fed97: `mainGate_control` and `mainFail_control`, the controls of the merge's gate on main (LEGION
2026-12-18 15:49Z), a SHARED fix #10082 lacks. The copy's gate waits for `t` first on main too, but its settle rejoins
the merge task on main whose own evidence for `t` is stale (`Stalls.mainGate_stalls`, `mainGate`, b66fed97's own
state); `mainFail`, its evidence a fail of `t` at `h1`, is rejoined the same way, as `ownEvidenceStaleAt` reads a
verdict other than a pass as stale.
-/

namespace Workflow
namespace Progress
namespace Close
namespace Cx

open Stalls

/-! ## An attester that implements failed itself at its current head (`FailedAtHead`) -/

/-- `PullMovedAfterPass` reads an open attesting task, a task of the state, so it is decided over the state's tasks. -/
instance (s : State) : Decidable (PullMovedAfterPass s) :=
  decidable_of_iff (∃ t ∈ s.tasks, OpenAttesting s t ∧ onMain t = false ∧
      (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) ∧
      readStands s t = true ∧ t.pullState ≠ "" ∧ t.pullHead ≠ t.joinedHead)
    ⟨fun ⟨t, _, h⟩ => ⟨t, h⟩, fun ⟨t, h⟩ => ⟨t, h.1.1, h⟩⟩

/-- `selfStale`, its test's evidence a fail of `a` at `h1`, `a`'s passed head. -/
def selfFail : State :=
  { selfStale with
    evidence := [{ (default : Attestation) with
      task := "a", attester := "a", position := 2, sourceHead := "h1", readHead := "r0", verdict := VerdictFail }] }

/-- The close leaves `selfFail` as it is. -/
theorem selfFail_close : closeFact step selfFail 300 [] [] = selfFail := by decide +kernel

/-- **Gap `SelfCovered` (an attester that implements failed itself at its current head).** Task `a` passed at `h1`,
its read standing, while its own test's evidence is a fail of `a` at `h1`. The close changes nothing
(`selfFail_close`): `finishAttested` skips `a` (its own attestation is not covered), `rejoinAttester` returns at once
for a task that implements, and `returnLacking` does not return it. The invariant that excludes it is `SelfCovered`
(`ProgressSelfCovered.lean`), proved over every engine write on `infra-6532/progress` (05e22ad4:
`ProgressSelfCoveredStep10.runFacts_selfCovered`, with `KeptAll.frame` in `ProgressKeptAll.lean`), to be ported to
#10082 after the cutover. -/
theorem cx_selfFail :
    CloseCx selfFail 300 FailedAtHead ∧ ¬ OwnAttestationStale (closeFact step selfFail 300 [] []) := by
  refine ⟨closeCx_static selfFail_close (by inv_dec (fun _ => 0)) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) ?_, by rw [selfFail_close]; decide +kernel⟩
  exact not_progressing_of (t := staleSelf) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## A current pass with no read head: `Kept` excludes it -/

/-- `Stalls.gateDeadlock` with `m`'s evidence a pass of `t` at `h1`, `t`'s current passed head, that records no read
head. -/
def noReadHead : State :=
  { gateDeadlock with
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "", verdict := VerdictPass }] }

/-- The close leaves `noReadHead` as it is. -/
theorem noReadHead_close : closeFact step noReadHead 300 [] [] = noReadHead := by decide +kernel

/-- **The control that `Kept` is needed: a current pass with no read head.** As `Stalls.gateDeadlock`, with `m`'s
evidence a pass of `t` at `h1` that records no read head. The close changes nothing (`noReadHead_close`):
`attesterCovered` needs a read head, so `finishAttested` skips `t` and `m`'s gate stays shut on `t`; neither task has a
next move. The result holds none of the stall configurations (`Excluded`), and `m`'s evidence is current and a pass, so
the settle's stale-evidence rejoin does not take `m` either. It is not `Kept`: its pass records no read head
(`PassReadHead`), so the guarantee excludes it through `Kept`, which every fact keeps (`ProgressPassHead.lean`,
`factOf_kept`). -/
theorem noReadHead_control :
    Inv noReadHead ∧ Inv (closeFact step noReadHead 300 [] []) ∧ CloseOK step 300 [] [] noReadHead ∧
      Excluded (closeFact step noReadHead 300 [] []) ∧ ¬ Kept (closeFact step noReadHead 300 [] []) ∧
      ¬ Progressing (fun _ => True) (closeFact step noReadHead 300 [] []) := by
  rw [noReadHead_close]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, closeOK_nil (by decide +kernel) (by decide +kernel), ?_,
    by decide +kernel, ?_⟩
  · constructor <;> first
      | decide +kernel
      | exact not_finishedAttesterUncovered (by decide +kernel)
  · exact not_progressing_of (t := gateInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- **The control of the narrowing**: the same pass with a read head is no finding: `m` covers `t`, its own evidence is
not stale (`ownEvidenceStale`), and `FailedAtHead` does not hold. -/
theorem readHead_control :
    ownEvidenceStale { noReadHead with evidence := noReadHead.evidence.map fun a => { a with readHead := "hm" } }
        gateMerge = false ∧
      ¬ FailedAtHead { noReadHead with evidence := noReadHead.evidence.map fun a => { a with readHead := "hm" } } ∧
      attesterCovered { noReadHead with evidence := noReadHead.evidence.map fun a => { a with readHead := "hm" } }
        gateMerge = true := by
  decide +kernel

/-- info: 'Workflow.Progress.Close.Cx.cx_selfFail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_selfFail
/-- info: 'Workflow.Progress.Close.Cx.noReadHead_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noReadHead_control
/-- info: 'Workflow.Progress.Close.Cx.readHead_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readHead_control

end Cx
end Close
end Progress
end Workflow
