import Cores.Workflow.ProgressCloseCx

/-!
# An attester failed the input's current work, and nothing moves (`FailedAtHead`, INFRA-6532)

`FailedAtHead` (`ProgressClose.lean`): an open attesting task, each input its attestation reads passed at a recorded
head, whose own evidence for one of them is a verdict other than a pass at that input's current passed head. The
close of today's copy leaves it with no next move. Two states, each the merge task `m` waiting at its review (place 1)
with its own row approved at its pull request's head `hm`, its join reading its input `t` at `h1`, and its evidence a
fail of `t` at `h1`, `t`'s current passed head:

* `cx_failedAtHead_open`: `t` is open (passed, not on main). `m`'s gate waits for `t`; `t`'s finish waits for `m`'s
  cover (`WaitsFor.attester`). Neither has a next move.
* `cx_failedAtHead_finished`: `t`'s own pull request merged to main, so `t` stands on main (finished): row 8's state
  (`Faults/ProgressLinkedRejection.planted2`). `m`'s gate waits for nothing but its own cover, which only a pass of
  `t` by `m` at `h1` gives, and nothing runs `m`'s review again.

In both the close changes nothing, and neither falls into `OwnAttestationStale`: the fail is at the input's current
head. The copy reaches the open state from a state with a next move through a linked pull request's rejection of the
one input, which returns it, and its pass again at the same head (`ProgressCloseRoute.lean` builds the facts where
they hold); the finished state then by the input's own pull request merging to main.
-/

namespace Workflow
namespace Progress
namespace Close
namespace Cx

/-- `t`: implements, passed at `h1`, the read of its own head standing, its own pull request in state `pull` at `h1`. -/
def failInput (pull : String) : Task := { gateInput with pullState := pull, pullHead := "h1" }

/-- The merge task `m` waits at its review, its join reading `t` at `h1`; its review completed and approved at `hm`,
its own pull request's head, and failed `t` at `h1`. -/
def failState (pull : String) : State :=
  { gateState "h1" with
    tasks := [failInput pull, gateMerge "h1"],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "hm", verdict := VerdictFail }] }

/-- The input open: its own pull request open. -/
def failOpen : State := failState PullRequestOpen

/-- The input finished: its own pull request merged to main. -/
def failFinished : State := failState PullRequestMerged

theorem failOpen_close : closeFact step failOpen 300 [] = failOpen := by decide +kernel

theorem failFinished_close : closeFact step failFinished 300 [] = failFinished := by decide +kernel

/-- In `failOpen` each of `t` and `m` waits for the other: `t`'s finish for `m`'s cover of `t` at `h1`, `m`'s gate for
`t`, which is not done. -/
theorem failOpen_cycle :
    WaitsFor failOpen (failInput PullRequestOpen) (gateMerge "h1") ∧
      WaitsFor failOpen (gateMerge "h1") (failInput PullRequestOpen) :=
  ⟨WaitsFor.attester (x := "t") (by decide +kernel) (by decide +kernel) (by decide +kernel) AttestReach.self
      (by decide +kernel) (by decide +kernel) (by decide +kernel),
    WaitsFor.gate (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

/-- **Copy defect (an attester failed the input's current work; the input open).** The merge task `m` waits at its
review with its own row approved at its pull request's head; its evidence fails its input `t` at `h1`, `t`'s current
passed head; `t` passed and is not on main. The close changes nothing (`failOpen_close`): `finishAttested` skips `t`
(`m` does not cover it), the settle's loop does not rejoin `m` (its row is not rejected and its join is current,
`Step.lean:474-477`) and its gate stays shut on `t` and on its own cover; `returnLacking` returns neither. `m`'s gate
waits for `t`, `t`'s finish for `m` (`failOpen_cycle`), and neither has a next move. -/
theorem cx_failedAtHead_open :
    Inv failOpen ∧ Inv (closeFact step failOpen 300 []) ∧ CloseOK step 300 [] failOpen ∧
      FailedAtHead (closeFact step failOpen 300 []) ∧ ¬ OwnAttestationStale (closeFact step failOpen 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step failOpen 300 []) := by
  rw [failOpen_close]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, ?_⟩
  exact not_progressing_of (t := gateMerge "h1") (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- **Copy defect (an attester failed the input's current work; the input on main): row 8's state.** As
`cx_failedAtHead_open`, with `t`'s own pull request merged to main, so `t` stands on main and is finished. `m`'s gate
waits for no other task, but for its own cover of `t` at `h1`, which only `m`'s review run again writes; nothing runs
it again (its row is not rejected, its join is current), and nothing returns `t`. `m` has no next move. -/
theorem cx_failedAtHead_finished :
    Inv failFinished ∧ Inv (closeFact step failFinished 300 []) ∧ CloseOK step 300 [] failFinished ∧
      FailedAtHead (closeFact step failFinished 300 []) ∧
      ¬ OwnAttestationStale (closeFact step failFinished 300 []) ∧
      Finished (failInput PullRequestMerged) = true ∧
      ¬ Progressing (fun _ => True) (closeFact step failFinished 300 []) := by
  rw [failFinished_close]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_progressing_of (t := gateMerge "h1") (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- **The control of the narrowing**: the same evidence a pass at `h1` is no finding: `m` covers `t`, and neither
`OwnAttestationStale` nor `FailedAtHead` holds. -/
theorem failState_pass_control :
    ¬ FailedAtHead { failOpen with evidence := failOpen.evidence.map fun a => { a with verdict := VerdictPass } } ∧
      ¬ OwnAttestationStale
        { failOpen with evidence := failOpen.evidence.map fun a => { a with verdict := VerdictPass } } ∧
      attesterCovered { failOpen with evidence := failOpen.evidence.map fun a => { a with verdict := VerdictPass } }
        (gateMerge "h1") = true := by
  decide +kernel

/-- info: 'Workflow.Progress.Close.Cx.cx_failedAtHead_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_failedAtHead_open
/-- info: 'Workflow.Progress.Close.Cx.cx_failedAtHead_finished' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_failedAtHead_finished
/-- info: 'Workflow.Progress.Close.Cx.failOpen_cycle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failOpen_cycle
/-- info: 'Workflow.Progress.Close.Cx.failState_pass_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failState_pass_control

end Cx
end Close
end Progress
end Workflow
