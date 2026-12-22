import Cores.Workflow.RejoinRound

/-!
# ApprovalAfterRejoin: ClassifyJoinWait's cases (ii) and (iv) on #10082 6f689188

LEGION's ruling of 2026-12-19 11:30:16Z, with the fold of case (iv), and its ruling (A) of 12:50:38Z: the settle's
rejoin keeps of its entered step's report only the completion's time and verdict, the trigger of the settle's rejoin of
a waiting task ((2a)'s recovery); a decision or report from before the rejoin neither passes nor rejects the new join;
and a task waiting for attestation on a row that holds only the kept completion is joined again, whatever a person
decided, a person's approval on that row held for the new join's report (`RejoinRound.lean`).

The plants: the copy as at #10082 6f689188 (this copy's base, 51a26d4b): `oldRejoin` keeps the whole round of the step
it enters, and `oldSettle`, which rejoins by it, passes a waiting task at reviewing on a person's approval with no
report on the row; and the copy without ruling (A) (the Go at 621108f3): `stalledSettle`, which rejoins by the copy's
rejoin but not on an unreported row. The state is ClassifyJoinWait's: `a` implements and passed again at `a1` after a
maintainer's request for changes returned it; `c` reviews `a`, implements nothing, and waits for its attestation, its
reviewer's row completed at `c1` (record `c-review`) and holding that request for changes. The settle joins `c` again
(`rejoined`, `oldRejoined`).

- Case (ii), through the round: a maintainer's approval at `c1` on the row the rejoin left. `oldRejoin`'s row holds the
  report from before the rejoin, and the round approves (`fires_ii_round`); the copy's holds none, and the round waits.
- Case (ii), through the settle: a maintainer requests changes again before `c`'s join ends (`a` returned, `c` waiting
  for its attestation over its join wait), then approves `c1` (held while `c` waits), then `a` passes again. `oldSettle`
  passes `c` on the report from before the rejoin (`fires_ii`); `refutes_ii`: `ApprovalAfterRejoin` refuses the plant.
- The stall: on that path `stalledSettle` leaves `c` waiting for its attestation with nothing asked (`fires_stall`, as
  main does); the copy joins `c` again at attempt 3, the approval held. `refutes_stall`: `UnreportedRejoins` refuses
  it. `held_approval_decides`: `c`'s join ends, its reviewer reports at `c1` on the new join, and the held approval
  passes `c` on that report; its control `held_approval_moved_head` is the head check: where the join moved `c`'s head
  to `c2`, the held approval of `c1` decides nothing on the report at `c2`.
- Case (iv): `c`'s join ends and its reviewer, on the new join (entry 2), completes at `c1` with no new decision. On
  `oldRejoin`'s row the request for changes from before the rejoin rejects the round again and sends `a` back a second
  time (`fires_iv`); on the copy's the round is undecided and `a` stays passed. `refutes_iv`: `RejoinClears` refuses
  `oldRejoin`.

Controls: (2a)'s recovery is unchanged (`control_2a`: with the second request for changes as `c`'s decision, the
copy's, the old and the stalled settle each join `c` again, at attempt 3, on the kept completion); and the reviewer's
own approval followed by its completion passes `c` on both rejoins (`control_iv`).
-/

namespace Workflow.Faults.ApprovalAfterRejoin

open Workflow SettleAttest RejoinRound

/-- `rejoinAttester` as at #10082 6f689188: it keeps the round of the step it enters. -/
def oldRejoin (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

/-- `settleAttestations` as at #10082 6f689188: it rejoins by `oldRejoin`, and moves a waiting task on at reviewing on
any approval of its pull request's head, a person's on a row with no report among them; its move on binds the
approval as at c2101c3a (`moveOnWithApproval`, the pull request of the selected run). -/
def oldSettle (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := oldRejoin st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || !joinedCurrent settled.tasks t) then
      st := oldRejoin st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    let pull := if ran then entry.pullRequest else t.pullNumber
    let approvedHead :=
      if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
      else ""
    st := moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                     head := row.commit, verdict := row.verdict, summary := row.summary,
                                     body := row.report } ended worked approvedHead pull
  return st

/-- `settlePass` without ruling (A), as the Go at 621108f3: it rejoins by the copy's `rejoinAttester` and holds a
person's approval on a row with no report, but does not rejoin a task whose row holds only the kept completion; its
move on binds the approval as at c2101c3a. -/
def stalledPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
        st := rejoinAttester st ti true
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    let pull := if ran then entry.pullRequest else t.pullNumber
    let approvedHead :=
      if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
      else ""
    st := moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                     head := row.commit, verdict := row.verdict, summary := row.summary,
                                     body := row.report } ended worked approvedHead pull
  return st

/-- The copy's `settleRounds` (`Step.lean:1100-1106`) over `stalledPass`. -/
def stalledRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := stalledPass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks &&
        verifyingWaits next.s.tasks == verifyingWaits st.s.tasks then next
    else stalledRounds fuel next

/-- `settleAttestations` without ruling (A): the copy's rounds (`Step.lean:1112-1113`) over `stalledPass`. -/
def stalledSettle (st : Stepping) : Stepping :=
  stalledRounds (st.s.tasks.length + 1) st

/-! ## The state -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true,
                              type := TypeImplementation }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }

def taskA : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskPassed, pass := 1, passedHead := "a1",
                          joinedHead := "a1", joinedInputs := [{ key := "head:a", head := "a1" }],
                          pullState := PullRequestOpen, pullHead := "a1" }

def taskC : Task :=
  { (default : Task) with id := "c", line := [reviewStep], «at» := 1, state := TaskRunning, needs := ["a"],
                          wait := WaitAttestation, joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }],
                          joinAttempt := 1, pullState := PullRequestOpen, pullHead := "c1" }

/-- `c`'s reviewer's row before the rejoin: completed at `c1`, and the maintainer's request for changes at `c1`. -/
def keptRow : Row :=
  { (default : Row) with task := "c", place := 1, role := Reviewer, claim := "v", commit := "c1", summary := "review",
                         record := "c-review", version := 1, report := "{\"review\":1}", session := "s-rev",
                         completed := 50,
                         decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "c1",
                                                                       body := "fix a", person := true } }

def ownPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c",
                                 mergeState := MergeStateClean }

def beforeState : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    pullRequest := ownPull, tasks := [taskA, taskC],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [keptRow],
    evidence := [{ (default : Attestation) with task := "a", attester := "c", position := 1, entry := 1, attempt := 1,
                                                sourceHead := "a1", readHead := "c1", verdict := VerdictFail,
                                                report := "c-review" }] }

def before : Stepping := { s := beforeState, effects := [], «at» := 200 }

/-- The copy's settle of `before`: `c` joined again, its reviewer's round cleared but for the completion's time. -/
def rejoined : State := (settleAttestations before).s

/-- The plant's settle of `before`: `c` joined again, its reviewer's round kept. -/
def oldRejoined : State := (oldSettle before).s

def approval : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "c1", body := "ok", person := true }

def again : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "c1", body := "again", person := true }

def ownApproval : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "c1", body := "lgtm" }

/-- A review recorded `d` as `c`'s decision. -/
def decided (d : ReviewDecision) (S : State) : State :=
  { S with rows := S.rows.map fun r => if r.task == "c" then { r with decision := d } else r }

/-- The engine's writes of case (ii) through the settle: a second request for changes returned `a` (its count of returns
raised) and put `c` in its attestation wait over its join wait; then a review recorded `d` as `c`'s decision; then `a`
passed again at `a1`. -/
def reviewed (d : ReviewDecision) (S : State) : Stepping :=
  { s := decided d { S with
      tasks := S.tasks.map fun t =>
        if t.id == "a" then { t with pass := 2 } else if t.id == "c" then { t with wait := WaitAttestation } else t },
    effects := [], «at» := 300 }

/-- The engine's writes of case (iv): `c`'s join ended and its reviewer started on the new join, entry 2. -/
def joined (S : State) : State :=
  { S with
    tasks := S.tasks.map fun t => if t.id == "c" then { t with wait := "" } else t,
    runs := S.runs ++ [{ (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 2,
                                               movedBack := true, given := true }] }

/-- `c`'s reviewer's report on the new join, at `c1`, bringing no decision of its own. -/
def newReport : Report :=
  { (default : Report) with key := "c-review-2", claim := "v", role := Reviewer, task := "c", generation := 3,
                            serving := 3, entry := 2, commit := "c1", summary := "review", body := "{\"review\":2}",
                            record := "c-review-2", version := 2, session := "s-rev" }

/-! ## Case (ii) -/

/-- Case (ii) through the round: on `oldRejoin`'s row a maintainer's approval at `c1` approves the round, on the report
from before the rejoin; on the copy's it does not. -/
theorem fires_ii_round :
    (pullRound 300 { rowAt (oldRejoin before 1).s.rows "c" 1 Reviewer with decision := approval } approval (some ownPull)
      true).outcome = .roundApproved ∧
    (pullRound 300 { rowAt (rejoinAttester before 1).s.rows "c" 1 Reviewer with decision := approval } approval
      (some ownPull) true).outcome ≠ .roundApproved := by
  decide +kernel

/-- Case (ii) through the settle: after the second request for changes, the held approval and `a`'s next pass, the plant
passes `c` on the report from before the rejoin, and the copy joins `c` again. -/
theorem fires_ii :
    ((oldSettle (reviewed approval oldRejoined)).s.tasks.getD 1 default).state = TaskPassed ∧
    ((settleAttestations (reviewed approval rejoined)).s.tasks.getD 1 default).state = TaskRunning ∧
    ((settleAttestations (reviewed approval rejoined)).s.tasks.getD 1 default).wait = WaitJoin := by
  decide +kernel

/-- CLOSED: `ApprovalAfterRejoin` refuses the plant: on `before`'s rejoin of `c`, the later stepping
`reviewed approval oldRejoined` meets every premise of the settle's clause, and the plant's settle passes `c`. -/
theorem refutes_ii : ¬ ApprovalAfterRejoin oldRejoin oldSettle := by
  intro h
  have h1 := h before 1 (by decide +kernel) (by decide +kernel) (by decide +kernel)
  dsimp only at h1
  have h2 := h1.2 (reviewed approval oldRejoined) 1 (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
  exact absurd (congrArg Task.state h2) (by decide +kernel)

/-- The stall, LEGION's ruling (A): on the same path the copy without the ruling leaves `c` waiting for its attestation
at attempt 2 with nothing asked, as main does; the copy joins `c` again at attempt 3, its join asked, the person's
approval held on its reviewer's row. -/
theorem fires_stall :
    ((stalledSettle (reviewed approval rejoined)).s.tasks.getD 1 default).wait = WaitAttestation ∧
    ((stalledSettle (reviewed approval rejoined)).s.tasks.getD 1 default).joinAttempt = 2 ∧
    ((stalledSettle (reviewed approval rejoined)).effects.any fun f =>
      f.kind == EffectJoin || f.kind == EffectOweTask || f.kind == EffectAwaitAgent) = false ∧
    ((settleAttestations (reviewed approval rejoined)).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((settleAttestations (reviewed approval rejoined)).s.tasks.getD 1 default).joinAttempt = 3 ∧
    ((settleAttestations (reviewed approval rejoined)).effects.any fun f =>
      f.kind == EffectJoin && f.join.task == "c") = true ∧
    (rowAt (settleAttestations (reviewed approval rejoined)).s.rows "c" 1 Reviewer).decision.state = DecisionApproved ∧
    (rowAt (settleAttestations (reviewed approval rejoined)).s.rows "c" 1 Reviewer).decision.person = true ∧
    (rowAt (settleAttestations (reviewed approval rejoined)).s.rows "c" 1 Reviewer).decision.head = "c1" := by
  decide +kernel

/-- CLOSED: `UnreportedRejoins` refuses the copy without ruling (A): in `reviewed approval rejoined`, `c` implements
nothing, waits for its attestation at a step whose work stands, its join ready, and its row holds only the kept
completion; the stalled settle leaves it waiting. -/
theorem refutes_stall : ¬ UnreportedRejoins stalledSettle := by
  intro h
  have h2 := h (reviewed approval rejoined) 1 (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)
  exact absurd (congrArg Task.wait h2) (by decide +kernel)

/-- Ruling (A)'s end: after the copy joins `c` again, its join ends and its reviewer, started on the new join (entry
2), reports at `c1`; the held approval decides the round on that report, and `c` passes. -/
theorem held_approval_decides :
    ((Workflow.step (joined (settleAttestations (reviewed approval rejoined)).s) (NewReport 400 newReport)).1.tasks.getD
      1 default).state = TaskPassed := by
  decide +kernel

/-- `S` with `c`'s new join having moved its pull request's head to `c2`. -/
def movedHead (S : State) : State :=
  { S with
    pullRequest := { S.pullRequest with head := "c2" },
    tasks := S.tasks.map fun t => if t.id == "c" then { t with pullHead := "c2", joinedHead := "c2" } else t }

/-- The control of `held_approval_decides`, the head check: the held approval decides only at the head it approved.
Where `c`'s new join moved its head to `c2`, its reviewer's report at `c2` meets an approval of `c1`, which approves
nothing (`pullRound` reads `approvalStands`, the approval's head the pull request's head; the settle's gate reads
`decision.head == t.pullHead`): `c` stays at its reviewer, running, waiting for a new decision, the approval of `c1`
still on its row. -/
theorem held_approval_moved_head :
    ((Workflow.step (movedHead (joined (settleAttestations (reviewed approval rejoined)).s))
      (NewReport 400 { newReport with commit := "c2" })).1.tasks.getD 1 default).state = TaskRunning ∧
    ((Workflow.step (movedHead (joined (settleAttestations (reviewed approval rejoined)).s))
      (NewReport 400 { newReport with commit := "c2" })).1.tasks.getD 1 default).«at» = 1 ∧
    ((Workflow.step (movedHead (joined (settleAttestations (reviewed approval rejoined)).s))
      (NewReport 400 { newReport with commit := "c2" })).1.tasks.getD 1 default).wait = "" := by
  decide +kernel

/-- Control of case (ii) and of the stall: (2a)'s recovery is unchanged. With the second request for changes as `c`'s
decision, the copy's settle, the plant's and the stalled one each join `c` again on the kept completion: running at its
reviewer, waiting for its join at attempt 3, its join asked. -/
theorem control_2a :
    ((settleAttestations (reviewed again rejoined)).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((settleAttestations (reviewed again rejoined)).s.tasks.getD 1 default).joinAttempt = 3 ∧
    ((settleAttestations (reviewed again rejoined)).effects.any fun f =>
      f.kind == EffectJoin && f.join.task == "c") = true ∧
    ((oldSettle (reviewed again oldRejoined)).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((oldSettle (reviewed again oldRejoined)).s.tasks.getD 1 default).joinAttempt = 3 ∧
    ((oldSettle (reviewed again oldRejoined)).effects.any fun f =>
      f.kind == EffectJoin && f.join.task == "c") = true ∧
    ((stalledSettle (reviewed again rejoined)).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((stalledSettle (reviewed again rejoined)).s.tasks.getD 1 default).joinAttempt = 3 := by
  decide +kernel

/-! ## Case (iv) -/

/-- Case (iv): `c`'s reviewer completes on the new join with no new decision. On the plant's rejoin the request for
changes from before it rejects the round again and returns `a`, its count of returns raised; on the copy's `a` stays
passed and `c` runs at its reviewer, the round undecided. -/
theorem fires_iv :
    ((Workflow.step (joined oldRejoined) (NewReport 300 newReport)).1.tasks.getD 0 default).pass = 2 ∧
    ((Workflow.step (joined rejoined) (NewReport 300 newReport)).1.tasks.getD 0 default).state = TaskPassed ∧
    ((Workflow.step (joined rejoined) (NewReport 300 newReport)).1.tasks.getD 0 default).pass = 1 ∧
    ((Workflow.step (joined rejoined) (NewReport 300 newReport)).1.tasks.getD 1 default).wait = "" := by
  decide +kernel

/-- CLOSED: `RejoinClears` refuses `oldRejoin`: the rejoin of `c` keeps the request for changes on its reviewer's row. -/
theorem refutes_iv : ¬ RejoinClears oldRejoin := by
  intro h
  have h1 := h before 1 (by decide +kernel) (by decide +kernel) (by decide +kernel)
  dsimp only at h1
  exact absurd h1.2.2.1 (by decide +kernel)

/-- Control of case (iv): the reviewer's own approval at `c1`, then its completion, passes `c` on both rejoins. -/
theorem control_iv :
    ((Workflow.step (decided ownApproval (joined oldRejoined)) (NewReport 300 newReport)).1.tasks.getD 1 default).state =
      TaskPassed ∧
    ((Workflow.step (decided ownApproval (joined rejoined)) (NewReport 300 newReport)).1.tasks.getD 1 default).state =
      TaskPassed := by
  decide +kernel

end Workflow.Faults.ApprovalAfterRejoin
