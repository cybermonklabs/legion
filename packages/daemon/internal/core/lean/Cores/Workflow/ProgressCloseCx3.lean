import Cores.Workflow.ProgressCloseCx

/-!
# The stale evidence the close's rerun does not reach (INFRA-6532)

The settle's pass rejoins an attester whose own evidence for an input is stale, or is a verdict other than a pass at
that input's current passed head, where the attester implements nothing and its own work is not on main (`settlePass`,
LEGION 2026-12-18 07:39Z; `ProgressCloseCx.gate_rerun_control`). Three states this file builds are left with no next
move, each unchanged by the close (`*_close`):

* `cx_selfFail` (`FailedAtHead`): one task that implements and attests itself, its own evidence a fail of itself at
  its current passed head. The rerun skips it: it implements (`RerunSkips`).
* `cx_mainGate` (`OwnAttestationStale`) and `cx_mainFail` (`FailedAtHead`): the merge task `m` at its gate, its own
  pull request merged to main, its evidence attesting its input `t` at an older head, or failing `t` at its current
  head. The rerun skips it: it is on main (`RerunSkips`).
* `cx_noReadHead` (`OwnAttestationStale`): the merge task `m` at its gate, its evidence a current pass of `t` that
  records no read head. The rerun's stale test does not read the read head; the coverage it reruns for needs one.

`readHead_control`: the same pass with a read head is no finding, and `m` covers `t`.
-/

namespace Workflow
namespace Progress
namespace Close
namespace Cx

/-! ## An attester that implements failed itself at its current head (`FailedAtHead`) -/

/-- Task `a` implements at place 1 and attests itself at its test, place 2; it passed at `h1`, its own head read; its
test's evidence is a fail of `a` at `h1`. -/
def selfFail : State :=
  { selfStale with
    evidence := [{ (default : Attestation) with
      task := "a", attester := "a", position := 2, sourceHead := "h1", readHead := "r0", verdict := VerdictFail }] }

/-- The close leaves `selfFail` as it is. -/
theorem selfFail_close : closeFact step selfFail 300 [] = selfFail := by decide +kernel

/-- **Invariant gap (an attester that implements failed itself at its current head).** Task `a` passed at `h1`, its own
head read, while its own test's evidence is a fail of `a` at `h1`. The close changes nothing (`selfFail_close`):
`finishAttested` skips `a` (its own attestation is not covered), the stale-evidence rerun skips it because it implements
(`RerunSkips`; `rejoinAttester` returns at once for a task that implements), and `returnLacking` does not return it.
Facts the copy's contract accepts reach it only through two acts wider than the Go, as `cx_ownAttestationStale`: a
re-admission that carries an owed start with no open run, and an open run in no run row, so a later pass of `a`'s test
at `h1` is written at entry 0 and `putAttestation` keeps the older fail. No run of the engine reaches it; the invariant
that excludes it is that each passed implementing task holds its own current pass at each attesting place, which the
copy keeps by hypothesis, read from the code. -/
theorem cx_selfFail :
    Inv selfFail ∧ Inv (closeFact step selfFail 300 []) ∧ CloseOK step 300 [] selfFail ∧
      FailedAtHead (closeFact step selfFail 300 []) ∧ ¬ OwnAttestationStale (closeFact step selfFail 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step selfFail 300 []) := by
  rw [selfFail_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, ?_⟩
  exact not_progressing_of (t := staleSelf) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## The merge task's review went stale, its own work on main (`OwnAttestationStale`) -/

/-- The merge task `m` of `gateDeadlock`, its own pull request merged to main. -/
def mainMerge : Task := { gateMerge "h1" with pullState := PullRequestMerged }

/-- `gateDeadlock` with `m` on main: `m` waits at its gate, its join reading `t` at `h1`, its evidence attesting `t` at
`h0`. -/
def mainGate : State := { gateDeadlock with tasks := [gateInput, mainMerge] }

/-- The close leaves `mainGate` as it is. -/
theorem mainGate_close : closeFact step mainGate 300 [] = mainGate := by decide +kernel

/-- **Copy defect (the merge task's review went stale while its own work is on main).** As `gateDeadlock`, with `m`'s
own pull request merged to main. The close changes nothing (`mainGate_close`): the stale-evidence rerun skips `m`
because it is on main (`RerunSkips`), `finishAttested` skips `t` (`m` does not cover it), and `m`'s gate stays shut on
`t`. `t` waits for its attester `m` and `m`'s gate waits for `t`; neither has a next move. Facts of the copy reach the
configuration from a state that keeps the invariant, with no act wider than the Go (read from a checked route, not
built here): `m`'s reviewer approves, writing a pass of `t` at `h0`; a re-admission whose close returns `t`; a person
merges `m`'s own pull request; `t` passes again at `h1`; `t`'s read answers. The state they leave differs from
`mainGate` only in `m`'s join, which reads `t` at `h0`, a field no rule reads while `m` is on main. Without the merge
the close rejoins `m` (`gate_rerun_control`). -/
theorem cx_mainGate :
    Inv mainGate ∧ Inv (closeFact step mainGate 300 []) ∧ CloseOK step 300 [] mainGate ∧
      OwnAttestationStale (closeFact step mainGate 300 []) ∧ ¬ FailedAtHead (closeFact step mainGate 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step mainGate 300 []) := by
  rw [mainGate_close]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, ?_⟩
  exact not_progressing_of (t := gateInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- `mainGate` with `m`'s evidence a fail of `t` at `h1`, `t`'s current passed head. -/
def mainFail : State :=
  { mainGate with
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "hm", verdict := VerdictFail }] }

/-- The close leaves `mainFail` as it is. -/
theorem mainFail_close : closeFact step mainFail 300 [] = mainFail := by decide +kernel

/-- **The on-main case of `FailedAtHead`.** As `mainGate`, with `m`'s evidence a fail of `t` at `h1`. The close changes
nothing (`mainFail_close`): the stale-evidence rerun skips `m` because it is on main (`RerunSkips`), `finishAttested`
skips `t`, and `m`'s gate stays shut on `t`; neither task has a next move. Whether facts of the copy reach it is not
checked here; without the merge of `m`'s own pull request the rerun would rejoin `m`, as in `gate_rerun_control`. -/
theorem cx_mainFail :
    Inv mainFail ∧ Inv (closeFact step mainFail 300 []) ∧ CloseOK step 300 [] mainFail ∧
      FailedAtHead (closeFact step mainFail 300 []) ∧ ¬ OwnAttestationStale (closeFact step mainFail 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step mainFail 300 []) := by
  rw [mainFail_close]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, ?_⟩
  exact not_progressing_of (t := gateInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## A current pass with no read head (`OwnAttestationStale`) -/

/-- `gateDeadlock` with `m`'s evidence a pass of `t` at `h1`, `t`'s current passed head, that records no read head. -/
def noReadHead : State :=
  { gateDeadlock with
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "", verdict := VerdictPass }] }

/-- The close leaves `noReadHead` as it is. -/
theorem noReadHead_close : closeFact step noReadHead 300 [] = noReadHead := by decide +kernel

/-- **Invariant gap (a current pass with no read head).** As `gateDeadlock`, with `m`'s evidence a pass of `t` at `h1`
that records no read head. The close changes nothing (`noReadHead_close`): the stale-evidence rerun's test
(`ownEvidenceStaleAt`) finds the row current, while `attesterCovered` needs a read head, so `finishAttested` skips `t`
and `m`'s gate stays shut on `t`; neither task has a next move. No run of the copy reaches it; the invariant that
excludes it is that each pass in the evidence records a read head, which the copy keeps, read from every write site:
`keepAttestations` writes the report's commit and refuses a report with none, `approveAttestation` writes nothing at an
empty decision head, `rejectedAttestation` writes only fails, and no engine write changes the evidence. -/
theorem cx_noReadHead :
    Inv noReadHead ∧ Inv (closeFact step noReadHead 300 []) ∧ CloseOK step 300 [] noReadHead ∧
      OwnAttestationStale (closeFact step noReadHead 300 []) ∧ ¬ FailedAtHead (closeFact step noReadHead 300 []) ∧
      ¬ Progressing (fun _ => True) (closeFact step noReadHead 300 []) := by
  rw [noReadHead_close]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, ?_⟩
  exact not_progressing_of (t := gateInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- **The control of the narrowing**: the same pass with a read head is no finding: `m` covers `t`, and neither
`OwnAttestationStale` nor `FailedAtHead` holds. -/
theorem readHead_control :
    ¬ OwnAttestationStale
        { noReadHead with evidence := noReadHead.evidence.map fun a => { a with readHead := "hm" } } ∧
      ¬ FailedAtHead { noReadHead with evidence := noReadHead.evidence.map fun a => { a with readHead := "hm" } } ∧
      attesterCovered { noReadHead with evidence := noReadHead.evidence.map fun a => { a with readHead := "hm" } }
        (gateMerge "h1") = true := by
  decide +kernel

/-- info: 'Workflow.Progress.Close.Cx.cx_selfFail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_selfFail
/-- info: 'Workflow.Progress.Close.Cx.cx_mainGate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_mainGate
/-- info: 'Workflow.Progress.Close.Cx.cx_mainFail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_mainFail
/-- info: 'Workflow.Progress.Close.Cx.cx_noReadHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_noReadHead
/-- info: 'Workflow.Progress.Close.Cx.readHead_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readHead_control

end Cx
end Close
end Progress
end Workflow
