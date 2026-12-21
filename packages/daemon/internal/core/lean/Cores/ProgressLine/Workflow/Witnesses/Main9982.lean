import Cores.ProgressLine.Workflow.Witnesses.UnreadReturn
import Cores.ProgressLine.Workflow.Witnesses.MergedGate

namespace ProgressLine
open _root_.Workflow

/-!
# The table of main's merged #9982 (22fa0ba1): the rules the copy did not hold

cybermonklabs/legion#9982 merged to main as 22fa0ba1 ("fix(daemon): finish an attested task only on inputs its own
head's read found"). A read-only comparison of its 17 rules with the copy found three not held and four partly held
(`local/9982-final-check.md`). Each case here is read on the copy's step, and names the rule of main it shows, at its
file and line of 22fa0ba1 (paths under `packages/daemon/internal/`). The fixtures are #9982's (`Witnesses/OwnHeadRead.lean`):
a plan that attests; `a` implements and is done at `head-a`; `c` implements, needs `a`, and passed at `head-c`; a read
of `head-c`, where one stands, compared `a@head-a`.

Row 2, a read answers only for the inputs it compared (`record/attestations.go:152-188`,
`workflow/attestation.go:220-229`, `:1009-1012`):

- `inputs_changed_is_read_again` (the check's probe P2): the read of `head-c` found `a@head-a`, and `a` passed again
  at `head-a2`: the read compared `a@head-a`, not the input `c` needs now, so it stands for nothing. `c` stays passed,
  neither done nor returned, and the read of `head-c` is asked again. The copy before read the old answer as lacking
  `a@head-a2` and returned `c` (`Faults/ReadAnswersUncompared.lean`).
- `attestation_added_is_read_again`: the same read, and `a` passed its attestation by `x`, which does not read `c`, at
  read head `r1`: the inputs `c` needs now hold that head too, which the read never compared, so the read is asked
  again (after the tell of `a`'s passed head).
- `inputs_unchanged_read_stands`, the control: the read compared what `c` needs now and found it: `c` is done.

Row 15, completion inputs leave out `read:<task>` (`record/attestations.go:121`):

- `read_digest_is_no_input` (probe P3): `m` implements, merges, and stands at its testing step, which attests its own
  work; its record holds its read's answer, `head:m`, and the digest `read:m` beside it. Its tester's report, whose read
  proves `m@m1` (the inputs the completion route builds without `read:m`), is taken as it is without the key: the read
  of `m`'s head is asked and the step ends. The copy before kept `read:m` among the expected inputs and refused the
  report `ATTESTATION_STALE_READ` (`Faults/ReadDigestStale.lean`).

Row 10, a task that implements nothing, waits at its merge's gate and has no run joins again
(`workflow/attestation.go:774`, `:800-804`; main's test `TestATaskThatMergesWithNoImplementationAndNoStoredRunJoinsAgain`):

- `gate_attester_no_run_rejoins`: `m` implements nothing (a tester that attests `a`, then its merge) and waits for
  attestation at place 1, its gate; `a` is done; no read of `m`'s head and no run of `m`. The settle joins `m` again: at
  its attesting place, running, waiting for the join of attempt 1, its Pass 1. The copy before left it waiting forever
  (`Faults/GateAttesterUnreadWaits.lean`).
- `gate_attester_run_waits`, the control: the same with `m`'s run: the unread rejoin does not take `m`
  (`rejoinsUnread` is false). Its work does not stand at its gate (no row), so the settle rejoins it for that
  (`RejoinsWaiting`'s first case, LEGION 2026-12-18 08:34Z item (9), `WorkUnstoodRules.lean`).

Row 8b, the join-ready check (`workflow/attestation.go:1045-1047`):

- `no_run_transitive_input_running_waits`: `t` implements, needs `n`, which implements nothing and is done; `n` needs
  `i`, which implements and runs again. `t` passed with no read and no run: its join is not ready, so no read could be
  asked yet, and the settle leaves it as it was. The copy before read only the direct needs and returned `t`
  (`Faults/UnreadJoinUnready.lean`).
- `no_run_transitive_input_done_returns`, the control: `i` done, `n` holding its pass of `i` at `head-i` (a done
  attester with no current pass of an input is rerun before the pass, LEGION 2026-12-18 15:08Z, `rerunDone`): `t`
  cannot be read, and returns.

Row 5, the start names the missing inputs (`workflow/attestation.go:787-808`, `lackingInputs` `:830-840`):

- `lacking_start_names_inputs`: `c` needs `a` and `b`, both done, and the read of `head-c` found neither: `c` returns,
  its start carrying its joined head and both inputs, `a@head-a` and `b@head-b`, for its implementer to merge. The
  copy before carried only `c`'s own head (`Faults/LackingNamesNothing.lean`).
- `unread_start_says_no_run`: a task no read can serve returns marked as having no run in this generation.

Row 7b, no read at a merged gate (`workflow/attestation.go:867-871`, read through `onMain`):

- `merged_gate_asks_no_read`: `m`'s own pull request merged to main, no read of `h`, and another task `o` runs: no read
  of `h` is asked. The copy before asked it (`Faults/MergedGateReads.lean`). `o` keeps `m`'s gate shut (Go's gate,
  which LEGION's ruling (B) of 2026-12-19 21:37:45Z keeps), so nothing moves: the comparison's
  `merged_gate_shut_asks_no_read`. Under the exception of 2026-12-18 15:49Z (`mainGate`), which ruling (B) superseded,
  `m` moved into its merge whatever `o`; `merged_gate_moves_false` is that statement's kernel counterexample.
- `open_gate_asks_read`, the control: `m`'s pull request open: the read of `h` is asked.

Row 12, nobody is told that merged work failed (`workflow/attestation.go:427-436`; main's test at
`attestation_test.go:1389`, D told nothing at `:1424-1428`):

- `merged_input_told_to_nobody` (probe P1): the integration task `t` fails `a` and `c`, both done; `a`'s own pull
  request merged to main, and `d`, which implements and needs `a`, runs. `c` goes back; `d` is told nothing. The copy
  before told `d` that `a` failed (`Faults/MergedInputTold.lean`).
- `unmerged_input_told`, the control: `a`'s pull request open: `d` is told `a`'s failed head, and both inputs go back.
-/

namespace Workflow.Witnesses.Main9982

open Workflow _root_.ProgressLine.Workflow.Witnesses.OwnHeadRead _root_.ProgressLine.Workflow.Witnesses.UnreadReturn _root_.ProgressLine.Workflow.Witnesses.MergedGate

/-! ## Row 2 -/

/-- #9982's state with the read of `head-c` that found `a@head-a`, `c`'s pull request open, and `a` passed again at
`head-a2`. -/
def inputsChanged : State :=
  { withC holding PullRequestOpen with tasks := [{ aTask with passedHead := "head-a2" }, cTask holding PullRequestOpen] }

def inputsChangedOut : State × List Effect := step inputsChanged (NewSettle 100)

theorem inputs_changed_is_read_again :
    inputsChangedOut.1.tasks.getD 1 default = cTask holding PullRequestOpen ∧
    inputsChangedOut.2.map (·.kind) = [EffectReadInputs] ∧ (inputsChangedOut.2.getD 0 default).inputs = cRead := by
  decide +kernel

/-- `a`'s pass of its attestation by `x`, which does not read `c`, at `a`'s passed head, read at `r1`. -/
def attestedByX : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "x", position := 1, entry := 1, sourceHead := "head-a", readHead := "r1",
    verdict := VerdictPass }

/-- The read of `head-c` that found `a@head-a`, and `a`'s attestation by `x` added since. -/
def attestationAdded : State := { withC holding PullRequestOpen with evidence := [attestedByX] }

def attestationAddedOut : State × List Effect := step attestationAdded (NewSettle 100)

theorem attestation_added_is_read_again :
    attestationAddedOut.1.tasks.getD 1 default = cTask holding PullRequestOpen ∧
    attestationAddedOut.2.map (·.kind) = [EffectTell, EffectReadInputs] ∧
    (attestationAddedOut.2.getD 1 default).inputs = cRead := by
  decide +kernel

def inputsUnchangedOut : State × List Effect := step (withC holding PullRequestOpen) (NewSettle 100)

theorem inputs_unchanged_read_stands :
    (inputsUnchangedOut.1.tasks.getD 1 default).state = TaskDone ∧ inputsUnchangedOut.2 = [] := by
  decide +kernel

/-! ## Row 15 -/

/-- `m`'s line: its implementation, its testing step, which attests its own work, its retro, and its merge. -/
def mLine : List LineStep := [
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/implementer", implements := true },
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true },
  { (default : LineStep) with phase := Retro, role := Implementer, claim := "LEG-7/implementer" },
  { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }]

/-- Go's `mergingTask` (`core/workflow/step_attest_test.go`), its record holding `inputs`: LEG-7 on an attesting plan of
one task, `m`, which implemented at `m1` and stands at its testing step. -/
def merging (inputs : List Input) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", number := 12, task := "m" },
    movedAt := 100,
    tasks := [{ (default : Task) with
      id := "m", line := mLine, «at» := 2, state := TaskRunning, passedHead := "m1", joinedHead := "m1",
      joinedInputs := inputs, pullState := PullRequestOpen, pullHead := "m1" }],
    runs := [
      { (default : Run) with
        task := "m", place := 1, role := Implementer, claim := "LEG-7/implementer", entry := 1, given := true },
      { (default : Run) with
        task := "m", place := 2, role := Tester, claim := "LEG-7/tester", entry := 1, given := true }] }

/-- Go's `mReport(true)`: `m`'s tester passes at `m1`, its read proving `m@m1`. -/
def mReport : Report :=
  { (default : Report) with
    key := "m-pass", claim := "LEG-7/tester", role := Tester, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "m1", verdict := VerdictPass, summary := "tests pass", body := "{\"head\":\"h2\",\"verdict\":\"pass\"}",
    record := "rec-m", version := 1, session := "s-tester",
    read := { task := "m", position := 2, head := "m1", entry := 1, attempt := 0, inputs := [{ key := "m", head := "m1" }] } }

/-- `m`'s record: the answer of the read of `m1` (`head:m`), and beside it the digest of the inputs it compared. -/
def withDigest : List Input := [{ key := "head:m", head := "m1" }, { key := "read:m", head := "digest-m" }]

/-- The same record without the digest. -/
def withoutDigest : List Input := [{ key := "head:m", head := "m1" }]

def digestOut : State × List Effect := step (merging withDigest) (NewReport 200 mReport)

theorem read_digest_is_no_input :
    digestOut.2.map (·.kind) = [EffectReadInputs, EffectEndStep] ∧
    digestOut.2 = (step (merging withoutDigest) (NewReport 200 mReport)).2 ∧
    (digestOut.1.tasks.getD 0 default).wait = WaitAttestation := by
  decide +kernel

/-! ## Row 10 -/

/-- A tester step that attests the inputs of its task. -/
def gateTestStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", attests := true }

/-- `m` implements nothing: its tester attests `a`, then it merges. It waits for attestation at place 1, its gate, its
pull request open, with no read of its head. -/
def gateAttester : Task :=
  { (default : Task) with
    id := "m", line := [gateTestStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["a"], passedHead := "head-m", joinedHead := "head-m", joinedInputs := carried,
    pullState := PullRequestOpen, pullHead := "head-m" }

/-- `a` done and `m` at its gate, in a generation that holds no run of `m`. -/
def gateAttesterNoRun : State := { (default : State) with attests := true, tasks := [aTask, gateAttester] }

def gateAttesterNoRunOut : State × List Effect := step gateAttesterNoRun (NewSettle 100)

theorem gate_attester_no_run_rejoins :
    gateAttesterNoRunOut.1.tasks.getD 1 default =
      { gateAttester with wait := WaitJoin, pass := 1, joinAttempt := 1 } ∧
    gateAttesterNoRunOut.2.map (·.kind) = [EffectJoin] ∧ (gateAttesterNoRunOut.2.getD 0 default).join.task = "m" ∧
    (gateAttesterNoRunOut.2.getD 0 default).join.attempt = 1 ∧
    (gateAttesterNoRunOut.2.getD 0 default).join.place = 1 := by
  decide +kernel

/-- `m`'s tester's run at place 1. -/
def gateAttesterRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Tester, claim := "tester-m", entry := 1, given := true }

def gateAttesterRunOut : State × List Effect := step { gateAttesterNoRun with runs := [gateAttesterRun] } (NewSettle 100)

/-- With `m`'s run the unread rejoin does not take `m`; its work does not stand at its gate (no row of its tester), so
the settle rejoins it for that (LEGION 2026-12-18 08:34Z, item (9)): at its attesting place, waiting for its join. -/
theorem gate_attester_run_waits :
    rejoinsUnread { gateAttesterNoRun with runs := [gateAttesterRun] } gateAttester = false ∧
    gateAttesterRunOut.1.tasks.getD 1 default = { gateAttester with wait := WaitJoin, pass := 1, joinAttempt := 1 } ∧
    gateAttesterRunOut.2.map (·.kind) = [EffectJoin] := by
  unfold gateAttesterRunOut _root_.Workflow.step _root_.Workflow.settle
  decide +kernel

/-! ## Row 8b -/

/-- `n` implements nothing (a tester), is done, and needs `i`. -/
def nTask : Task :=
  { (default : Task) with
    id := "n", line := [gateTestStep], «at» := 1, state := TaskDone, needs := ["i"], passedHead := "head-n" }

/-- `i` implements, in `state`. -/
def iTask (state : TaskState) : Task :=
  { (default : Task) with id := "i", line := [implStep], «at» := 1, state, passedHead := "head-i" }

/-- `t` implements, needs `n`, and passed at `head-t` with no read of it. -/
def tImpl : Task :=
  { (default : Task) with
    id := "t", line := [implStep], «at» := 1, state := TaskPassed, needs := ["n"], passedHead := "head-t",
    joinedHead := "head-t", pullState := PullRequestOpen, pullHead := "head-t" }

/-- `n`'s pass of `i` at `head-i`: a done tester holds its pass of what it tests. -/
def nPassI : Attestation :=
  { (default : Attestation) with
    task := "i", attester := "n", position := 1, sourceHead := "head-i", readHead := "head-n", verdict := VerdictPass }

/-- `i` in `state`, `n` done with its pass of `i`, and `t` passed, in a generation that holds no run of `t`. -/
def throughAttester (state : TaskState) : State :=
  { (default : State) with attests := true, tasks := [iTask state, nTask, tImpl], evidence := [nPassI] }

def runningOut : State × List Effect := step (throughAttester TaskRunning) (NewSettle 100)

theorem no_run_transitive_input_running_waits :
    runningOut.1.tasks.getD 2 default = tImpl ∧ runningOut.2 = [] := by
  decide +kernel

def doneOut : State × List Effect := step (throughAttester TaskDone) (NewSettle 100)

theorem no_run_transitive_input_done_returns :
    (doneOut.1.tasks.getD 2 default).state = TaskRunning ∧ (doneOut.1.tasks.getD 2 default).pass = 1 ∧
    doneOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (doneOut.2.getD 0 default).owe.failed =
      { (default : FailedInput) with task := "t", place := 1, input := "t", head := "head-t", unread := true } := by
  decide +kernel

/-! ## Row 5 -/

/-- `b`: done at `head-b`. -/
def bTask : Task := { aTask with id := "b", passedHead := "head-b" }

/-- Both inputs `c` needs now, which the read of `head-c` compared. -/
def bothInputs : List Input := [{ key := "a", head := "head-a" }, { key := "b", head := "head-b" }]

/-- `c` needs `a` and `b`, and the read of `head-c`, which compared both, found neither. -/
def cLackingBoth : Task :=
  { cTask lacking PullRequestOpen with needs := ["a", "b"], readCompared := bothInputs }

def lackingBothOut : State × List Effect :=
  step { (default : State) with attests := true, tasks := [aTask, bTask, cLackingBoth], runs := [cRun] } (NewSettle 100)

theorem lacking_start_names_inputs :
    (lackingBothOut.1.tasks.getD 2 default).state = TaskRunning ∧ (lackingBothOut.1.tasks.getD 2 default).pass = 1 ∧
    lackingBothOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (lackingBothOut.2.getD 0 default).owe.failed =
      { (default : FailedInput) with task := "c", place := 1, input := "c", head := "head-c", lacking := bothInputs } := by
  decide +kernel

theorem unread_start_says_no_run :
    (noRunOut.2.getD 0 default).owe.failed.unread = true ∧ (noRunOut.2.getD 0 default).owe.failed.lacking = [] := by
  decide +kernel

/-! ## Row 7b -/

/-- `o` implements and runs, so it keeps the merge's gate shut. -/
def oRunning : Task := { (default : Task) with id := "o", line := [implStep], «at» := 1, state := TaskRunning }

/-- `m` at its merge's gate with no read of `h`, its own pull request in state `pull`, while `o` runs. -/
def shutGate (pull : String) : State :=
  let s := atGate [] pull false (mPull pull false)
  { s with tasks := s.tasks ++ [oRunning] }

def mergedShutOut : State × List Effect := step (shutGate PullRequestMerged) (NewSettle 100)

/-- No read of `m`'s merged head is asked (no `read_inputs` among the effects), and `o`, running, keeps `m`'s gate shut
(Go's gate, LEGION's ruling (B) of 2026-12-19 21:37:45Z): the settle leaves `m` as it was and emits nothing. -/
theorem merged_gate_asks_no_read :
    mergedShutOut.1.tasks.getD 1 default = mTask [] PullRequestMerged false ∧ mergedShutOut.2 = [] := by
  decide +kernel

/-- **The statement under the exception of 2026-12-18 15:49Z is false** (kind: restated to LEGION ruling (B)
2026-12-19 21:37:45Z): `m`, on main, no longer passes its gate whatever `o` and moves into its merge. -/
theorem merged_gate_moves_false :
    ¬ (mergedShutOut.2.map (·.kind) = [EffectNotice, EffectTakeMerge, EffectEndStep] ∧
      (mergedShutOut.1.tasks.getD 1 default).state = TaskVerifying ∧
      (mergedShutOut.1.tasks.getD 1 default).«at» = 2) := by
  intro h
  have hv : (mergedShutOut.1.tasks.getD 1 default).state ≠ TaskVerifying := by decide +kernel
  exact hv h.2.1

def openShutOut : State × List Effect := step (shutGate PullRequestOpen) (NewSettle 100)

theorem open_gate_asks_read :
    openShutOut.1.tasks.getD 1 default = mTask [] PullRequestOpen false ∧
    openShutOut.2.map (·.kind) = [EffectReadInputs] ∧
    (openShutOut.2.getD 0 default).inputs = { task := "m", attempt := 0, position := 1, entry := 1 } := by
  decide +kernel

/-! ## Row 12 -/

/-- One implementation step under `claim`. -/
def implementing (claim : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true }]

/-- Task `id`, done at `head`, its own pull request in state `pull`. -/
def doneInput (id claim head pull : String) : Task :=
  { (default : Task) with
    id, line := implementing claim, «at» := 1, state := TaskDone, passedHead := head,
    joinedHead := head, joinedInputs := [{ key := "head:" ++ id, head := head }], pullState := pull }

/-- Go's `integrationOverDone` (`core/workflow/attester_done_inputs_test.go`) with `d`: the integration task `t`
implements nothing, reads `a` and `c`, both done, and runs its one tester, which attests both; `a`'s own pull request is
in state `aPull`; `d` implements, needs `a`, and runs at its implementation step. -/
def integration (aPull : String) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "t1", number := 12, task := "t" },
    movedAt := 100,
    tasks := [doneInput "a" "LEG-7/impl-a" "a1" aPull, doneInput "c" "LEG-7/impl-b" "c1" "",
      { (default : Task) with
        id := "d", line := implementing "LEG-7/impl-d", «at» := 1, state := TaskRunning, needs := ["a"] },
      { (default : Task) with
        id := "t",
        line := [{ (default : LineStep) with
                   phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true, type := TypeTesting }],
        «at» := 1, state := TaskRunning, needs := ["a", "c"], joinedHead := "t0",
        joinedInputs := [{ key := "a", head := "a0" }, { key := "c", head := "c0" }], joinAttempt := 1,
        pullState := PullRequestOpen, pullHead := "t1" }],
    runs := [
      { (default : Run) with
        task := "a", place := 1, role := Implementer, claim := "LEG-7/impl-a", entry := 1, given := true },
      { (default : Run) with
        task := "c", place := 1, role := Implementer, claim := "LEG-7/impl-b", entry := 1, given := true },
      { (default : Run) with
        task := "d", place := 1, role := Implementer, claim := "LEG-7/impl-d", entry := 1, given := true },
      { (default : Run) with
        task := "t", place := 1, role := Tester, claim := "LEG-7/tester", entry := 1, given := true }] }

/-- `t`'s tester fails naming `a` and `c`, its read holding them at `a1` and `c1`. -/
def tFails : Report :=
  { (default : Report) with
    key := "t-fail", claim := "LEG-7/tester", role := Tester, task := "t", generation := 3, serving := 3, entry := 1,
    commit := "t1", verdict := VerdictFail, summary := "tests fail", body := "{\"head\":\"h2\",\"verdict\":\"fail\"}",
    record := "rec-t", version := 1, session := "s-tester", failedTasks := ["a", "c"],
    read := { task := "t", position := 1, entry := 1, attempt := 1, head := "t1",
              inputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] } }

def mergedInputOut : State × List Effect := step (integration PullRequestMerged) (NewReport 200 tFails)

theorem merged_input_told_to_nobody :
    mergedInputOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (mergedInputOut.2.getD 0 default).owe.task = "c" ∧
    mergedInputOut.1.tasks.getD 0 default = (integration PullRequestMerged).tasks.getD 0 default ∧
    (mergedInputOut.1.tasks.getD 1 default).state = TaskRunning := by
  decide +kernel

def openInputOut : State × List Effect := step (integration PullRequestOpen) (NewReport 200 tFails)

theorem unmerged_input_told :
    openInputOut.2.map (·.kind) = [EffectTell, EffectOweTask, EffectOpen, EffectOweTask, EffectOpen, EffectEndStep] ∧
    (openInputOut.2.getD 0 default).tell.task = "d" ∧ (openInputOut.2.getD 0 default).tell.claim = "LEG-7/impl-d" ∧
    (openInputOut.2.getD 1 default).owe.task = "a" ∧ (openInputOut.2.getD 3 default).owe.task = "c" := by
  decide +kernel

/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.inputs_changed_is_read_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputs_changed_is_read_again
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.attestation_added_is_read_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestation_added_is_read_again
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.inputs_unchanged_read_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputs_unchanged_read_stands
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.read_digest_is_no_input' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms read_digest_is_no_input
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.gate_attester_no_run_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_attester_no_run_rejoins
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.gate_attester_run_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_attester_run_waits
/--
info: 'ProgressLine.Workflow.Witnesses.Main9982.no_run_transitive_input_running_waits' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_run_transitive_input_running_waits
/--
info: 'ProgressLine.Workflow.Witnesses.Main9982.no_run_transitive_input_done_returns' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_run_transitive_input_done_returns
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.lacking_start_names_inputs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lacking_start_names_inputs
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.unread_start_says_no_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread_start_says_no_run
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.merged_gate_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_gate_asks_no_read
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.merged_gate_moves_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_gate_moves_false
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.open_gate_asks_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_gate_asks_read
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.merged_input_told_to_nobody' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_input_told_to_nobody
/-- info: 'ProgressLine.Workflow.Witnesses.Main9982.unmerged_input_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmerged_input_told

end Workflow.Witnesses.Main9982

end ProgressLine
