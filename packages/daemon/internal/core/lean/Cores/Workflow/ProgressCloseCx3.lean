import Cores.Workflow.ProgressCloseCx

/-!
# The stale evidence the close's reruns do not reach (INFRA-6532)

The settle's pass rejoins an attester whose own evidence for an input is stale, or is a verdict other than a pass at
that input's current passed head, where the attester implements nothing, on main or not (`settlePass`, LEGION
2026-12-18 07:39Z, 20:16Z and 2026-12-19 02:28:59Z; `ProgressCloseCx.gate_rerun_control`).

* `cx_selfFail` (`FailedAtHead`): one task that implements and attests itself, its own evidence a fail of itself at
  its current passed head. The rerun skips it: it implements. The close leaves it as it is (`selfFail_close`).
* `mainGate_control` and `mainFail_control`: the merge task `m` at its gate, its own pull request merged to main, its
  evidence attesting its input `t` at an older head, or failing `t` at its current head. These were the on-main
  witnesses of `OwnAttestationStale` and `FailedAtHead` (`cx_mainGate`, `cx_mainFail` at `infra-6532/progress`
  da0c2cae); the settle now rejoins `m` on main, so it waits for its join and every open task has a next move.
* `noReadHead_control`: the merge task `m` at its gate, its evidence a current pass of `t` that records no read head.
  The rerun's stale test does not read the read head; the coverage it reruns for needs one. The close leaves it as it
  is and no task has a next move, while the result holds none of the excluded configurations: it is `Kept`
  (`PassReadHead`) that excludes it, which every fact keeps (`ProgressPassHead.lean`).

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
theorem selfFail_close : closeFact step selfFail 300 [] [] = selfFail := by decide +kernel

/-- **Invariant gap (an attester that implements failed itself at its current head).** Task `a` passed at `h1`, its own
head read, while its own test's evidence is a fail of `a` at `h1`. The close changes nothing (`selfFail_close`):
`finishAttested` skips `a` (its own attestation is not covered), the stale-evidence rerun skips it because it implements
(`rejoinAttester` returns at once for a task that implements), and `returnLacking` does not return it. Facts the copy's
contract accepts reach it only through two acts wider than the Go, as `cx_ownAttestationStale`: a re-admission that
carries an owed start with no open run, and an open run in no run row, so a later pass of `a`'s test at `h1` is written
at entry 0 and `putAttestation` keeps the older fail. No run of the engine reaches it; the invariant that excludes it
is that each passed implementing task holds its own current pass at each attesting place (`ProgressSelfCovered.lean`,
not yet a part of `Kept`). -/
theorem cx_selfFail :
    Inv selfFail ∧ Inv (closeFact step selfFail 300 [] []) ∧ CloseOK step 300 [] [] selfFail ∧
      Kept (closeFact step selfFail 300 [] []) ∧ FailedAtHead (closeFact step selfFail 300 [] []) ∧
      ¬ OwnAttestationStale (closeFact step selfFail 300 [] []) ∧
      ¬ Progressing (fun _ => True) (closeFact step selfFail 300 [] []) := by
  rw [selfFail_close]
  refine ⟨by inv_dec (fun _ => 0), by inv_dec (fun _ => 0), closeOK_nil (by decide +kernel) (by decide +kernel),
    by kept_dec, by decide +kernel, by decide +kernel, ?_⟩
  exact not_progressing_of (t := staleSelf) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## The merge task's review went stale, its own work on main: the gate opens on main -/

/-- The merge task `m` of `gateDeadlock`, its own pull request merged to main. -/
def mainMerge : Task := { gateMerge "h1" with pullState := PullRequestMerged }

/-- `gateDeadlock` with `m` on main: `m` waits at its gate, its join reading `t` at `h1`, its evidence attesting `t` at
`h0`. -/
def mainGate : State := { gateDeadlock with tasks := [gateInput, mainMerge] }

/-- `mainGate` with `m`'s evidence a fail of `t` at `h1`, `t`'s current passed head. -/
def mainFail : State :=
  { mainGate with
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "hm", verdict := VerdictFail }] }

/-- **The on-main witness of `OwnAttestationStale` now moves** (the settle's stale-evidence rejoin of a waiting
attester on main, LEGION 2026-12-19 02:28:59Z). As `gateDeadlock`, with `m`'s own pull request merged to main: the
settle rejoins `m`, whose own evidence of `t` is stale, so it waits for its join (M5); `t` waits for its attester `m`,
which does not cover it (M6). Before the rule `m`'s gate waited for `t` and neither had a next move (`cx_mainGate` at
`infra-6532/progress` da0c2cae). -/
theorem mainGate_control :
    Inv mainGate ∧ ((closeFact step mainGate 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step mainGate 300 [] []) := by
  refine ⟨by inv_dec gateRank, by decide +kernel, fun reaches => ?_⟩
  have hm : NextMove reaches (closeFact step mainGate 300 [] [])
      ((closeFact step mainGate 300 [] []).tasks.getD 1 default) :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  refine progressing_two (by decide +kernel) (fun _ => NextMove.waitsOn (Or.inl (by decide +kernel)) ?_ hm)
    fun _ => hm
  exact WaitsFor.attester (x := ((closeFact step mainGate 300 [] []).tasks.getD 0 default).id) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **The on-main witness of `FailedAtHead` now moves**, as `mainGate_control`: `m`'s evidence fails `t` at `h1`, and
the settle rejoins `m`, which waits for its join (M5); `t` waits for its attester `m` (M6). Before the rule neither had
a next move (`cx_mainFail` at `infra-6532/progress` da0c2cae). -/
theorem mainFail_control :
    Inv mainFail ∧ ((closeFact step mainFail 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step mainFail 300 [] []) := by
  refine ⟨by inv_dec gateRank, by decide +kernel, fun reaches => ?_⟩
  have hm : NextMove reaches (closeFact step mainFail 300 [] [])
      ((closeFact step mainFail 300 [] []).tasks.getD 1 default) :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  refine progressing_two (by decide +kernel) (fun _ => NextMove.waitsOn (Or.inl (by decide +kernel)) ?_ hm)
    fun _ => hm
  exact WaitsFor.attester (x := ((closeFact step mainFail 300 [] []).tasks.getD 0 default).id) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-! ## A current pass with no read head: `Kept` excludes it -/

/-- `gateDeadlock` with `m`'s evidence a pass of `t` at `h1`, `t`'s current passed head, that records no read head. -/
def noReadHead : State :=
  { gateDeadlock with
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "", verdict := VerdictPass }] }

/-- The close leaves `noReadHead` as it is. -/
theorem noReadHead_close : closeFact step noReadHead 300 [] [] = noReadHead := by decide +kernel

/-- **The control that `Kept` is needed: a current pass with no read head.** As `gateDeadlock`, with `m`'s evidence a
pass of `t` at `h1` that records no read head. The close changes nothing (`noReadHead_close`): the stale-evidence
rerun's test (`ownEvidenceStaleAt`) finds the row current, while `attesterCovered` needs a read head, so
`finishAttested` skips `t` and `m`'s gate stays shut on `t`; neither task has a next move. The result holds none of the
excluded configurations (`Excluded`), and it is not `Kept`: its pass records no read head (`PassReadHead`), so the
close's guarantee excludes it through `Kept`, which every fact keeps (`ProgressPassHead.lean`, `factOf_kept`). It was
`OwnAttestationStale`'s `NoReadHead` case (`cx_noReadHead` at `infra-6532/progress` da0c2cae). -/
theorem noReadHead_control :
    Inv noReadHead ∧ Inv (closeFact step noReadHead 300 [] []) ∧ CloseOK step 300 [] [] noReadHead ∧
      Excluded (closeFact step noReadHead 300 [] []) ∧ ¬ Kept (closeFact step noReadHead 300 [] []) ∧
      ¬ Progressing (fun _ => True) (closeFact step noReadHead 300 [] []) := by
  rw [noReadHead_close]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, closeOK_nil (by decide +kernel) (by decide +kernel), ?_,
    fun hK => absurd hK.passReadHead (by unfold PassReadHead; decide +kernel), ?_⟩
  · constructor <;> first | decide +kernel | exact not_finishedAttesterUncovered (by decide +kernel)
  · exact not_progressing_of (t := gateInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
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
/-- info: 'Workflow.Progress.Close.Cx.mainGate_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mainGate_control
/-- info: 'Workflow.Progress.Close.Cx.mainFail_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mainFail_control
/-- info: 'Workflow.Progress.Close.Cx.noReadHead_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noReadHead_control
/-- info: 'Workflow.Progress.Close.Cx.readHead_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readHead_control

end Cx
end Close
end Progress
end Workflow
