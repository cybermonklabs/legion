import Cores.Workflow.ProofsBase
import Cores.Workflow.C5
import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProofsReturn
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.RoundRules
import Cores.Workflow.GateRules
import Cores.Workflow.CaseRules
import Cores.Workflow.MergeKept

/-!
# `Workflow.valid_report_advances`: what one report does to its issue

INFRA-6532 R9: "a valid passing report opens the next step's task, or ends the task at its last
step. A failed report returns the task to the step that v51 R7 names, or stops the task and opens a
notice to its owner. A retry of an applied report, a stale attempt, another author and an invalid
report change nothing (v51 R34)."

`ValidReportAdvances step` states that sentence as implications, each from a case of the state and
the report, read through the copy's own reading functions (`ProofsBase`'s `Case.*`, doc.go's "Where a
task stands"), to what `step` does with every event of kind `Report`, whatever its other fields, at the
event's time `t` and report `r` (`ValidReportAdvancesOn`; `ValidReportAdvances.at` reads it at `NewReport t r`):

0. A `returnTo` below 0, before every other rule: the state as it was but for `lastEffect`, and one
   refusal 400 `INVALID_RETURN_TO`, unspent (doc.go: "Before every rule below, r.ReturnTo below 0 is
   refused 400 INVALID_RETURN_TO ... unspent, the state as it was").
1. A report the step takes, from a state whose `applied` lacks its key, spends the key with its body. The runner's
   `Spent` reads it (`corerun/workflowcore/workflowcore.go:206-210`), so a retry after a lost reply is answered
   `Repeat` with no step and cannot advance twice (R34). The rule that answered a retry of an applied key inside the
   step is gone: the runner never hands the step one (`Workflow.report`'s docstring).
2. A report the step leaves unspent, from a state whose `applied` lacks its key, ends in its refusal: the route
   answers that refusal (`AnswerOf`) and the same report is judged again. The changed retry and the writes
   `key_reused` and `failed` are gone with rules 1 and 2 (INFRA-6532 (a), (b)).
3. A claim that serves no run: a merger's repeat of a completion its receipt says was taken is refused 409
   `HANDOFF_ALREADY_RECORDED` (INFRA-6532 (c)), any other 409 `HANDOFF_NO_RUN`, each unspent (doc.go rule 3); a stale
   attempt (another run of the issue): the work unchanged, the key spent, one refusal `HANDOFF_STALE_GENERATION`
   (R34 "a stale attempt").
   a. A stale attempt by place and run (rule 9a, `StalePlace`): past rule 8, an ordinary report of
   its task's phase that is not of the task's active place and of the task's own current run there (another place
   of the task, a role its line gives no place, or a task waiting for its agent, whatever another task runs): the
   work unchanged, the key not spent, one refusal `HANDOFF_NOT_CURRENT_STEP`.
4. Another author than the step's worker: the work unchanged, the key not spent, one refusal
   `HANDOFF_NOT_THE_STEPS_WORKER` (R34 "different author").
   a. A report read against a run a start owed above it supersedes (rule 7a: Owed holds a start of its task at its
   place and role above the entry of that run, whose run the record does not hold; LEGION's decision of 2026-12-19
   04:37:14Z, #10082 design row 3): the work unchanged, the key not spent, one refusal `HANDOFF_RUN_SUPERSEDED`.
5. a. An entry the role's phase is not on, or above it: the work unchanged, one refusal.
   b. An entry behind the role's that does not answer for it: no task moves, and the current
   entry's task is owed to the claim again with its open, unless it is owed already; then the
   refusal `HANDOFF_STALE_ENTRY` (R11 "the current entry's task for a stale entry").
6. Every other refusal of doc.go's rules: the work unchanged, and one refusal, after the stop notice
   a late report of a stopped task gets (R34 "invalid report advances nothing"). Of them, the merge
   forward's fence (rule 14a) spends the key and answers `HANDOFF_HEAD_MERGED_FORWARD`, and a report
   the inputs of its step refuse (rule 14c) is answered with the code rule 14c names, unspent.
7. A valid passing report, on a plan that does not attest: the key applied, `movedAt` the time; past
   its last place the task is done, nothing is owed, the owner is told the step finished and the
   run ends; else the task stands at its next place, which is entered (R9 "opens the next step's
   task, or ends the task at its last step"), and the move's holds (doc.go "A move holds the start")
   are stated with it:
   - at its retro, held for children (`held_for_children`) while an issue beneath it is in the
     workflow, a root rests on its approval or a child is open: nothing owed, the owner told the step
     finished and, once per hold, `retro-held`;
   - before a start, awaiting children while the issue's own tree has open children: the wait
     written, `await_children` and `awaiting-children` in place of the phase-finished notice;
   - at the owner's acceptance: a run of its role and claim with no entry, nothing owed;
   - at a busy agent: the entered row written, the tasks still owed there withdrawn and then the task's
     held starts withdrawn, as `entry superseded`; the task waits for its agent, with `await_agent`, the
     `open` of its start (kind `start`, bounded by `StartBound`, R7's bounded wait) and the phase-finished
     notice, nothing owed;
   - at a merge the issue may take: the task's held starts and old entry withdrawn, the task verifying,
     the phase-finished notice and `take_merge`;
   - at a merge already in the issue's base: the task's held starts and old entry withdrawn, nothing
     owed, the phase-finished notice;
   - otherwise the step's task is owed to its claim (the issue's own architect at the retro of a task
     whose owner works it) with its open, an entry above the role's highest, carrying the row `r`
     completed, the task's held starts and the tasks still owed there withdrawn as `entry superseded`,
     and, where the pull request merged outside the issue's base, `tell_close_holds`.
   Where no hold applies at a retro, or at a merge of a line with no retro, the told record of the
   retro hold resets, so the next hold tells again (`merge_entry_clears_retro_hold`).
8. A valid failed report (a testing or step fail, or a review round its request for changes
   rejects), on a plan that does not attest: the task returns to the place v51 R7 names (`returnTo`,
   else the first step place before it that implements, else its own place, where its step runs
   again), its pass count raised, and the place entered moved back as in 7 (R9 "returns the task to
   the step that v51 R7 names").
9. A valid report that moves no task, on a plan that does not attest: the key applied, its row
   written, every task, run and owed task as rule 17 left them, and nothing told but the closes of
   the run's owed tasks, the read of the merge state where a technical read is owed, and:
   - an implementer's completion the route read no pull request for, while the pull request is open
     at another head (held implementation resume): the owner's `pr-missing` notice;
   - else (an implementation no pull request lets move, a test or step with neither verdict, an open
     review round): nothing more.
10. A taken report of a phase its task left, on a plan that does not attest: no task or run moves,
    and its run's step record is reported. The merger's completion at verifying while the issue
    waits for it (merger completion and its receipt) also clears the wait, keeps the receipt
    (claim, commit, generation, entry) and asks the close judged; a merger's repeat its receipt
    says was taken has no effect (clause 3).
11. A valid reviewer's completion whose review round is stuck, on a plan that does not attest (review
    rounds with linked pull requests and stuck): the key applied, no task, run or owed task moves,
    and the round tells only the reviewer's message and the owner's `review-stuck` notice: nothing
    where it was stuck the same way before (the same cause at the same head; on the merge state, the
    same finding told at that head), and the notice where it was not, except an undecided round,
    which may wait on its deferred read or on the merge forward instead.
12. A late review (rule 14b: on an attesting plan, the reviewer's completion of a review that
    requested changes at the head it reports, while the task waits for attestation): the key applied
    with its body, `movedAt` the time, no task moves, the run's owed tasks closed, and the review's
    report and decision sent to the worker of each input it failed. Where the completed row names a
    record, `report_step` writes it on that run; then the attestations settle.
13. A technical read the reviewer's completion defers (rule 17, "Current at reviewing, a technical
    read is owed"), on a plan that does not attest, where the round is stuck undecided on the
    issue's own pull request: the row the step writes keeps the deferral (the pull request's repo,
    number and head, and the row's record and version), the round tells no review-stuck notice for
    it, no task, run or owed task moves, and the step's effects are the closes and then
    read_merge_state of the pull request. Where the round ends otherwise, clauses 7, 8 and 11 state
    the step, each ending with that read_merge_state.
14. On an attesting plan, a valid pass at a test or step that is no late review, which the merge's
    gate holds (doc.go "To record a pass": where T's line merges and the place is its last step,
    the gate is read, and where it is shut T waits for attestation; `GateHolds` is `GateShut`, the
    gate of `GateRules` read on the step rule 17 took): the task does not move and waits for attestation. Before the
    attestations settle: the key applied with its body, `movedAt` the time, every task at its place,
    no owed task but the run's closed, the gate's tells and reads, and `end_step` for the reporting
    run unless that task was already waiting for attestation; then the attestations settle. Once they settle,
    T still waits for its attestation, waits for a verifying that holds it, or is done, unless the settle
    emitted something: every move the settle makes ends a run, every rejoin tells its attester, and while a
    task verifies the settle moves no task but to wait for that verifying (`settle_soFarWait`). Where the
    state the report read has distinct task ids, as the loader's contract keeps them, the verifying T waits
    for is a task of the state the step leaves (`KeptFrom`). The preservation proof (`settle_soFar`)
    keeps that witness even if task IDs repeat. The separate movement frame requires distinct task IDs
    (`SettleFrame.settle_moves_false_dup` and `SettleFrame.settle_moves_coverage`). So a
    step that takes such a pass and then neither moves T nor leaves it waiting, emitting nothing, fails this
    clause: `Faults/AttestingPass.lean` (the acceptance's B1) refutes the statement so.
15. Every report: the step's effects are numbered one after another from `s.lastEffect + 1`, and the
    allocator `lastEffect` it leaves holds the last number given (`Numbered`). Arithmetic wraps as
    `Int64`; this does not prove freshness against previously live ids or across wraparound. The
    refusals pin their one effect so (clauses 0 to 6). `Faults/ResetAllocator.lean` refutes the
    statement by resetting the allocator after a taken report.
16. On an attesting plan, a valid pass of a plan, a retro, an implementation, a test or a step, or a
    review round the reviewer approves whose attestation of its inputs holds (`approveAttestation`:
    doc.go "The review round"), that is no late review and that the merge's gate lets through
    (doc.go "To record a pass": no gate is read, or it is open; `GateLets` is the gate not `GateShut`):
    T moves on as clause 7 states, from a stepping `B` that keeps the report's step (the key applied,
    `movedAt` the time, no run and no owed task but the run's closed, every task at its place, T's
    wait left, and after the closes only tells and attestation reads), then the attestations
    settle. `Faults/AttestingPassThrough.lean` (a step that takes such a pass and emits nothing)
    refutes the statement so.
17. A taken report of a phase its task left, on any plan: clause 10's outcome (the merger's
    completion at verifying while the issue waits for it: the wait cleared, the receipt kept, the
    close asked judged; else the run's step record reported, nothing moved) holds of the stepping
    before the attestations settle, and the output is that stepping settled.
    `Faults/AttestingSilent.lean` (`silentMerger`: such a completion on an attesting plan, taken
    and emitting nothing) refutes the statement so.
18. On an attesting plan, a held implementation that is no late review (group 5): the key applied,
    `movedAt` the time, no run and no owed task but the run's closed, no task moved, and after the
    closes the owner's `pr-missing` notice and the read of the merge state a deferred technical read
    asks; then the attestations settle. `Faults/AttestingSilent.lean` (`silentHeld`) refutes the
    statement so.
19. On an attesting plan, a valid report that moves nothing and is no late review (an implementation
    no pull request lets move, a test or step with neither verdict, a review round still open, or a
    phase with no move): the key applied, `movedAt` the time, no run and no owed task but the run's
    closed, no task moved, and after the closes only the read of the merge state a deferred
    technical read asks; then the attestations settle.
20. On an attesting plan, the reviewer's completion whose round is stuck and that is no late review
    (group 2): no run and no owed task but the run's closed, no task moved, the key applied and
    `movedAt` the time, and after the closes only the reviewer's message and the owner's
    review-stuck notice, with the applicable repeat and notice conditions, then the read of the
    merge state; then the attestations settle.
21. On an attesting plan, a technical read the reviewer's completion defers, where the round (as the
    step reads it once rule 17 took the report) is stuck undecided on the issue's own pull request:
    what clause 19 states, so no review-stuck notice and, after the closes, read_merge_state of the
    pull request; then the attestations settle.
22. On an attesting plan, a failed test, step or rejected review that returns no inputs (the task
    implements, or its step attests no input): from the stepping that took the report, return the
    task to its target, then settle the attestations.
23. On an attesting plan, a failed test, step or rejected review of a non-implementing task that
    attests inputs, where some inputs failed: before settling, the task waits at its place, the tasks
    that need a failed input are told its failed head, and each failed input that is revocable returns to
    its last implementation and is entered there by `Entry`, its last `owe_task` or `await_agent`
    there carrying why it failed (`InputReturns`); the run the task left ends unless it already waited
    for attestation. Other tasks are unchanged, keys and movement time are kept. The output is that
    stepping after settling.
    `Faults/AttestingFail.lean` drops each valid fail; its two refutations distinguish both clauses.
24. On an attesting plan, a valid fail whose step attests inputs but has no matching failed input:
    before settling, no task moves, the run's owed entries close, and only a deferred merge-state read
    may follow; then attestations settle. This is reachable when newer pass evidence survives the fail's
    older evidence. `Faults/AttestingFail.lean` silently moves an input and is refuted.

25. At every passing phase of an attesting plan, including an approved review, if the merge gate
    holds the pass, T waits for attestation before settling. The key, movement time, runs and owed
    entries are kept as in clause 14; the effects can also contain the retro rating or merge read.
    The settle leaves T waiting or done unless it emits. `Faults/AttestingReviewGate.lean` refutes
    this with an adjacent valid approved review.
26. On an attesting plan, an approved review whose attestation of its inputs does not hold moves no
    task before the attestations settle. This is reachable: a reviewer can report at the input's h1
    while the decision approves the pull request's h2. The report passes rule 14c but approval of
    the inputs at h2 fails. `Faults/AttestingApprovalRefused.lean` silently moves the input instead
    and refutes the clause.
27. On an attesting plan, a rejected review whose rejection of its inputs does not hold likewise
    moves no task before settlement. This is reachable when the review requests changes at h2 but
    its failed input's evidence was read at h1. The planted rejected-review fault silently moves the
    input and is refuted.

A held start (doc.go "A held start", INFRA-6532 R7) is started by its own work point (`start_point`)
or by an agent-available fact of the state's generation (`agent_available`), which first withdraws
each stale held start (`staleWait`, `reconciled`). Where the issue does not
linger, the step is the passes over the held starts (`startPasses`, LEGION's ruling of 2026-12-19 11:23:24Z: a pass
runs again while the one before it freed an agent and started a held start), each a starting pass (`StartPass`,
`startPass_spec`): in turn, each held start the event names whose
agent is free (`StartReady`, read through `AgentWaitRules`' `staleWait` and `WaitReady`, as the busy case
reads `AgentBusy`) is closed `started`, its wait dropped and its task's wait cleared, and
then (`StartFrom`) either the retro's hold holds the task (held for children, the retro-held notice
once per hold, nothing owed) or the task's place is entered from the wait's owe as in clause 7's
ready cases, with the task's told record reset where a retro hold could apply and the owe marked
`fromAgentWait`; every other held start is passed over. Each start's effects take the next ids, so the effect
counter ends past each of them (`StartOutput`), and where the state knows its running agents the started step's agent
is put in (`startedAgents`), or, for a hold, the held retro's implementer (`heldRetroAgents`). `start_point_coverage`
starts one and passes over it while its agent is busy.

In clauses 18 to 21, where the tasks' ids are distinct, the settle of the attestations (`settle_moves_frame`,
`ProofsSettle.lean`) is stated too (`SettleFacts`): it only appends effects, and each task is as the
report left it, made done, or (waiting for its attestation or not implementing) waits for it or has
the end of its run or its attester's join emitted. With two tasks of one id the settle moves a task by
the other's pass, which neither waits nor emits for it (`settle_moves_false_dup`), so the facts are
stated for distinct ids. `Faults/AttestingMoves.lean` (steps that take such a report and move its
task, emitting nothing) refutes clauses 19, 20 and 21 so.

A report behind its role's entry that answers for it is valid (clause 7 covers it): one call
finishes a step. L15 (R12) is the two-call fence that refused it; `Faults/L15.lean` puts it back
and refutes this statement.

Clauses 7 to 11 and 13 apply to either kind of plan via `PlanCases`. Their non-attesting branch
states the direct output; their attesting branch states a disjunction of applicable outcomes. The
pre- and post-taking review rounds agree (`reviewRound_taken`); passing and failing reports are
classified across late, move, hold, return and review-attestation refusal outcomes. The attesting
stuck round's detailed outcome, including when a stuck notice is told, remains weaker than clause 11.

The return clauses describe the stepping before settling. `settle_moves_frame` describes the output under
distinct task ids; only clause 24 includes these settle facts in its conclusion.

C4: the workflow core has no `Limits`. Its step reads none; the composed step computes each
deadline from the `Bound` an `open` names. The statement mentions no `Limits`, so it holds for every
`Limits` of the composed step.

The headline theorem quantifies over every state and uses `Int64` arithmetic as the copy does.
The `SettleFacts` conclusions in clauses 18 to 21 and 24 require distinct task ids; the attesting
branches' additional applicability conditions are described above.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## A taken report's readings (doc.go rule 17) -/

/-- The row rule 17 writes, before a technical read defers it: `r`'s completion over `row`. -/
def ratedRow (s : State) (t : Core.Time) (r : Report) : Row :=
<<<<<<< HEAD
  let row := Case.attestingRow s r
  let row := { row with reviews := reviewHistory s (Case.task s r) row r.role }
||||||| merged common ancestors
  let row := Case.row s r
  let row := { row with reviews := reviewHistory s (Case.task s r) row r.role }
=======
  let row := Case.row s r
  let row := { row with reviews := reviewHistory s (Case.task s r) row }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  let row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  let row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  let row := { row with completed := t, failedTasks := r.failedTasks }
  let row := if Case.decidesReview s r then reviewedHead s row (Case.entry s r) r else row
  if (Case.current s r && Case.stands s r == Retro) = true then { row with rating := r.rating, reason := r.reason }
  else row

/-- A technical read is owed (rule 17, "Current at reviewing"). -/
def deferredRead (s : State) (t : Core.Time) (r : Report) : Bool :=
  Case.current s r && s.pullRequest.task == (Case.task s r).id && technicalReadOwed s (Case.task s r) (ratedRow s t r)

/-- A technical read is owed only at a reviewer's completion at `T`'s review. -/
theorem deferredRead_stands {s : State} {t : Core.Time} {r : Report} (h : deferredRead s t r = true) :
    Case.stands s r = Reviewing := by
  unfold deferredRead technicalReadOwed at h
  cases hs : (standing (Case.task s r) == Reviewing)
  · simp [hs] at h
  · exact beq_iff_eq.mp hs

/-- The row of `r.role` at its place once rule 17 took `r`. -/
def completedRow (s : State) (t : Core.Time) (r : Report) : Row :=
  if deferredRead s t r = true then
    { ratedRow s t r with decision.deferred := deferredStuck s.pullRequest (ratedRow s t r) }
  else ratedRow s t r

/-- The report the next task carries: the completed row, under the handoff word where `r.role` writes it. -/
def carried (s : State) (t : Core.Time) (r : Report) : Handoff :=
  let row := completedRow s t r
  let h := handoffOf (Case.reported s r)
  { word := if (!(h.1 != "" && h.2 == r.role)) = true then "" else h.1, version := row.version, role := row.role,
    session := row.session, head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report,
    record := row.record }

/-- The task as its reported step stands: at the step's own place where the report is of a stale step that runs again
in place while its task stands at its merge (`Case.rerun`; S3, LEGION 2026-12-17 23:31Z, point 2), else as it stands. -/
def endTask (s : State) (r : Report) : Task :=
  if Case.rerun s r = true then { Case.task s r with «at» := Case.place s r } else Case.task s r

/-- The phase of the step the report ends: a rerun's own step's (S3, point 2), else the phase `T` stands at. -/
def phaseOf (s : State) (r : Report) : Phase :=
  if Case.rerun s r = true then (stepAt (Case.task s r) (Case.place s r)).1.phase else Case.stands s r

/-- The phase-finished notice of the step the report ends. -/
def ended (s : State) (t : Core.Time) (r : Report) : Notice :=
  (endingOf s (endTask s r) (phaseOf s r) (completedRow s t r) (Case.entry s r)).1

/-- The end of the run of the step the report ends. -/
def worked (s : State) (t : Core.Time) (r : Report) : StepRecord :=
  (endingOf s (endTask s r) (phaseOf s r) (completedRow s t r) (Case.entry s r)).2

/-- The evidence rule 14c reads of `r`. -/
def keptOf (s : State) (r : Report) : List Attestation :=
  (attestationOfAt s (Case.task s r) (Case.attestingRow s r) (Case.entry s r) r
    (Case.attestingPlace s r) (Case.current s r) (Case.late s r)).1

/-- The step once rule 17 took `r`: the key spent, the row written, `movedAt` the time, the wait of the run's
owed task closed as advanced, and the evidence kept where the plan attests. -/
def takenSt (s : State) («at» : Core.Time) (r : Report) : Stepping := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  st := spend st r
  st := { st with s.rows := putRow st.s.rows (completedRow s «at» r) }
  st := { st with s.linked := Case.completedLinks s r,
                  s.pullRequest := completionPull (Case.decidesReview s r) s.pullRequest (Case.task s r).id r }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == (Case.entry s r).task && o.place == (Case.entry s r).place &&
    o.role == r.role && o.entry == (Case.entry s r).entry) Core.Advanced
  if Case.current s r && s.attests then
    st := keepAttestations st (Case.index s r) r (keptOf s r)
  return st

/-- `report` from rule 17 on, with `report`'s branches in `report`'s order: what it does with a taken report,
before the attestations settle. -/
def afterTaken (s : State) («at» : Core.Time) (r : Report) : Stepping := Id.run do
  let ti := Case.index s r
  let t := Case.task s r
  let stands := Case.stands s r
  let row := completedRow s «at» r
  let entry := Case.entry s r
  let mut st := takenSt s «at» r
  if !Case.current s r then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
      st := mergerCompleted st r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return st
  let carried := carried s «at» r
  if Case.current s r && lateReviewReport s t (Case.row s r) entry r then
    let (run, _) := reportedRun s r
    st := tellLateReview st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return st
  let ended := ended s «at» r
  let worked := worked s «at» r
  let pr := s.pullRequest
<<<<<<< HEAD
  let phase := phaseOf s r
  if phase == Planning || phase == Retro then
    st := if Case.rerun s r then rerunPassed st ti (Case.place s r) worked else moveOn st ti carried ended worked
  else if phase == Implementing then
||||||| merged common ancestors
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
=======
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if implementationCompletion t stands r.verdict then
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
<<<<<<< HEAD
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if Case.rerun s r then
      st := rerunPassed st ti (Case.place s r) worked
||||||| merged common ancestors
      st := tellPullRequestAtAnotherHead st t r.commit pr
=======
      st := tellPullRequestAtAnotherHead st t row pr
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
<<<<<<< HEAD
  else if phase == Testing || phase == StepPhase then
||||||| merged common ancestors
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
=======
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead row entry r) }
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    if r.verdict == VerdictPass then
      st := if Case.rerun s r then rerunPassed st ti (Case.place s r) worked else moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      if Case.rerun s r && onMain t then
        st := rerunPassed st ti (Case.place s r) worked
      else
        if Case.rerun s r then
          st := clearReruns st ti
        st := returnWork st ti r.returnTo carried "" ended worked
  else if phase == Reviewing then
    st := settleRound (clearRound st ti).2 ti row byCompletion «at» carried ended worked r.returnTo
    st := endRound st ti
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferredRead s «at» r then
    st := (emit st (readMergeOf s)).2
  return st

set_option maxHeartbeats 1000000 in
theorem report_afterTaken {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    report s t r = report.settleAnsweredRound (afterTaken s t r)
      (roundSubject s.issue (Case.task s r).id) (Case.answeredRound s r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  by_cases hC : Current s r
  · have fc : Case.current s r = true := hC
    simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
    simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report, afterTaken,
      takenSt, keptOf, worked, ended, carried, completedRow, deferredRead, ratedRow, Case.late, phaseOf, endTask]
    simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
      Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
      Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Id.run_pure, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
    simp only [apply_ite Id.run, Id.run_pure, apply_ite report.settleStep]
  · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
    have hlf := RefusedLater.left hR hC
    simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
    simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report, afterTaken,
      takenSt, keptOf, worked, ended, carried, completedRow, deferredRead, ratedRow, Case.late, phaseOf, endTask]
    simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
      Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
      Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Id.run_pure, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk,
      hlf]
    done

/-- info: 'Workflow.report_afterTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_afterTaken



/-! ## The outcomes -/

/-- The refusal effect `status` `code`, minted as the next effect after `s`'s allocator. -/
def RefusalAfter (last : Core.EffectID) (status : Int64) (code : String) (f : Effect) : Prop :=
  f.id = last + 1 ∧ f.kind = EffectRefuse ∧ f.refuse.status = status ∧ f.refuse.code = code

/-- A refusal that does not spend the key: the whole state as it was but for the allocator, which minted the one
effect, the refusal `status` `code`. -/
def Refused (s : State) (status : Int64) (code : String) (out : State × List Effect) : Prop :=
  out.1 = { s with lastEffect := s.lastEffect + 1 } ∧ ∃ f, out.2 = [f] ∧ RefusalAfter s.lastEffect status code f

/-- A refusal that spends the key: the whole state as it was but for the key applied with its body and the allocator,
which minted the one effect, the refusal 409 `code`. -/
def RefusedSpent (s : State) (r : Report) (code : String) (out : State × List Effect) : Prop :=
  out.1 = { s with applied := putApplied s.applied { key := r.key, report := r.body }, lastEffect := s.lastEffect + 1 } ∧
  ∃ f, out.2 = [f] ∧ RefusalAfter s.lastEffect 409 code f

/-- Clause 6's outcome (clause 10 of the statement): an invalid report gets the refusal the first of doc.go's rules that
answers it names, with that rule's status and code, its key spent or not as the rule says (doc.go:402-404, "A refusal
marked spent adds (r.Key, r.Body) to Applied ...; an unspent one does not"):

- rule 4 (doc.go:442), the architect: 409 ACCEPTANCE_IS_SIGN_OFF, spent;
- rules 5 and 6 (doc.go:443-445), r's scope no task of the state, or T passed: 409 HANDOFF_NOT_CURRENT_PHASE, spent;
- rule 10 (doc.go:465-469), neither current nor left its phase: 409 HANDOFF_NOT_CURRENT_PHASE, spent;
- the acceptance report guard (INFRA-3570 S4), the report would write an acceptance's row (`WritesAcceptance`): 409
  ACCEPTANCE_IS_SIGN_OFF, spent;
- rule 11 (doc.go:472), Lingers: 409 TREE_LINGERING, spent;
- rule 13 (doc.go:475-477): 409 RETURN_REFUSED, spent;
- rule 14a (doc.go:483-486): 409 HANDOFF_HEAD_MERGED_FORWARD, spent;
- rule 14c (doc.go:497-510): 409 and the code rule 14c names (`AttestRules.attestCode`), unspent;
- rule 15 (doc.go:514-515): 400 HANDOFF_REPORT_REQUIRED where reported ends with r.Role's handoff record and r has no
  Body, else HANDOFF_REPORT_UNEXPECTED, unspent;
- rule 16 (doc.go:516-517): 400 PLAN_RATING_REQUIRED where r ends the retro, else PLAN_RATING_UNEXPECTED, unspent. -/
def InvalidOutcome (s : State) (r : Report) (out : State × List Effect) : Prop :=
  (Serves s r → r.role = Architect → RefusedSpent s r "ACCEPTANCE_IS_SIGN_OFF" out) ∧
  (Serves s r → r.role ≠ Architect → (taskIndex s.tasks (scopeTask s r)).2 = false →
    RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Serves s r → r.role ≠ Architect → (taskIndex s.tasks (scopeTask s r)).2 = true →
    (Case.task s r).state = TaskPassed → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → ¬ Current s r → ¬ Left s r → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → Current s r ∨ Left s r → WritesAcceptance s r → RefusedSpent s r "ACCEPTANCE_IS_SIGN_OFF" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = true →
    RefusedSpent s r "TREE_LINGERING" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false →
    ∀ status code words, Case.reviewGate s r = some (status, code, words) → Refused s status code out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → Case.reviewGate s r = none →
    ReturnRefused s r → RefusedSpent s r "RETURN_REFUSED" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → Case.reviewGate s r = none →
    ¬ ReturnRefused s r → ForwardFenced s r → RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → Case.reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r →
    ∀ code words, Case.reviewBasis s r = some (code, words) → Refused s 409 code out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → Case.reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.reviewBasis s r = none → AttestationRefused s r →
    Refused s 409 (AttestRules.attestCodeAt s (Case.task s r) (Case.attestingRow s r) (Case.entry s r) r
      (Case.attestingPlace s r) (Case.current s r) (Case.late s r)) out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → Case.reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.reviewBasis s r = none → ¬ AttestationRefused s r →
    BodyMismatch s r → Refused s 400 (if Takes s r then "HANDOFF_REPORT_REQUIRED" else "HANDOFF_REPORT_UNEXPECTED") out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → Case.reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.reviewBasis s r = none → ¬ AttestationRefused s r →
    ¬ BodyMismatch s r → RatingMismatch s r →
    Refused s 400 (if EndsRetro s r then "PLAN_RATING_REQUIRED" else "PLAN_RATING_UNEXPECTED") out)

/-- Clause 5b. Where the run's task runs at the run's place and waits for nothing (`runsFreeAt`), it sends the
entry again: it resends an already owed entry without opening a second obligation, else it owes it. Where that task
is in any wait, it refuses and owes nothing: the wait's release owes a fresh entry (LEGION, 2026-12-16 16:31Z). -/
def BehindOutcome (s : State) (r : Report) (out : State × List Effect) : Prop :=
  let e := Case.entry s r
  (runsFreeAt s.tasks e.task e.place = true → owes s.owed r.claim e = true →
    out.1 = { s with lastEffect := s.lastEffect + 1 + 1 } ∧
    ∃ f, out.2 = [{ (default : Effect) with
      id := s.lastEffect + 1, kind := EffectOweEntry
      owe := { (staleOwe s r) with resent := true } }, f] ∧
      RefusalAfter (s.lastEffect + 1) 409 "HANDOFF_STALE_ENTRY" f) ∧
  (runsFreeAt s.tasks e.task e.place = true → owes s.owed r.claim e = false →
    out.1 = { s with
      owed := s.owed ++ [{ effect := s.lastEffect + 1, claim := r.claim, task := e.task, place := e.place,
                           role := e.role, entry := e.entry }],
      lastEffect := s.lastEffect + 1 + 1 + 1 } ∧
    ∃ f, out.2 = owedEffects s EffectOweEntry (s.lastEffect + 1) (staleOwe s r) ++ [f] ∧
      RefusalAfter (s.lastEffect + 1 + 1) 409 "HANDOFF_STALE_ENTRY" f) ∧
  (runsFreeAt s.tasks e.task e.place = false →
    out.1 = { s with lastEffect := s.lastEffect + 1 } ∧
    ∃ f, out.2 = [f] ∧ RefusalAfter s.lastEffect 409 "HANDOFF_STALE_ENTRY" f)

/-- The effect without its id. -/
def unId (f : Effect) : Effect := { f with id := 0 }

/-- The same effects in the same order, whatever ids they took. -/
def Same (a b : List Effect) : Prop := a.map unId = b.map unId

/-- The closes rule 17 emits: the wait of each task owed for the run `r` reports on, closed as advanced. -/
def closes (s : State) (r : Report) : List Effect :=
  emitted (closeOf s.issue Core.Advanced) s.lastEffect (s.owed.filter (runMatch s r))

/-- The owed tasks once those waits closed. -/
def owedLeft (s : State) (r : Report) : List Owed := s.owed.filter (fun o => !runMatch s r o)

<<<<<<< HEAD
/-- The completion writes the report and, if it decides a review, its reviewed head in the same row write. -/
||||||| merged common ancestors
/-- The rows once rule 17 took `r`: the completed row, and, current at a step, the head it read. -/
=======
abbrev reportImplements (s : State) (r : Report) : Bool :=
  implementationCompletion (Case.task s r) (Case.stands s r) r.verdict

/-- A custom implementation pass takes the implementation branch, not the branch that records a read. -/
def reviewsReportStep (s : State) (r : Report) : Bool :=
  (Case.stands s r == StepPhase) && !reportImplements s r

theorem reportImplements_phases {s : State} {r : Report} (h : reportImplements s r = true) :
    Case.stands s r = Implementing ∨ Case.stands s r = StepPhase := by
  simp only [reportImplements, implementationCompletion, Bool.or_eq_true, Bool.and_eq_true,
    beq_iff_eq, and_assoc] at h
  exact h.elim Or.inl (fun h => Or.inr h.1)

theorem reportImplements_other {s : State} {r : Report} (hi : (Case.stands s r == Implementing) = false)
    (hs : (Case.stands s r == StepPhase) = false) : reportImplements s r = false := by
  simp [reportImplements, implementationCompletion, hi, hs]

theorem reportImplements_reviewing {s : State} {r : Report}
    (hv : (Case.stands s r == Reviewing) = true) : reportImplements s r = false := by
  rw [beq_iff_eq] at hv
  exact reportImplements_other (by rw [hv]; decide) (by rw [hv]; decide)

theorem reportImplements_failed {s : State} {r : Report} (hi : (Case.stands s r == Implementing) = false)
    (hp : (r.verdict == VerdictPass) = false) : reportImplements s r = false := by
  simp [reportImplements, implementationCompletion, hi, hp]

/-- The rows once rule 17 took `r`: the completed row, and, current at a step, the head it read. -/
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
def takenRows (s : State) (t : Core.Time) (r : Report) : List Row :=
<<<<<<< HEAD
  putRow s.rows (completedRow s t r)
||||||| merged common ancestors
  if Case.current s r = true ∧ Case.stands s r = StepPhase then
    putRow (putRow s.rows (completedRow s t r)) (reviewedHead s (completedRow s t r) (Case.entry s r) r)
  else putRow s.rows (completedRow s t r)
=======
  if Case.current s r = true ∧ reviewsReportStep s r = true then
    putRow (putRow s.rows (completedRow s t r)) (reviewedHead (completedRow s t r) (Case.entry s r) r)
  else putRow s.rows (completedRow s t r)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

def noticeOf (n : Notice) : Effect := { (default : Effect) with kind := EffectNotice, notice := n }

/-- The phase-finished notice an entry tells, numbered `id`: none when the notice has no kind. -/
def toldAt (n : Notice) (id : Core.EffectID) : List Effect := if n.kind = "" then [] else [{ noticeOf n with id }]

/-- The phase-finished notice an entry tells, unnumbered. -/
def told (n : Notice) : List Effect := if n.kind = "" then [] else [noticeOf n]

/-- The last effect id after the phase-finished notice is told from `x`. -/
def afterTold (n : Notice) (x : Core.EffectID) : Core.EffectID := if n.kind = "" then x else x + 1

def endStepOf (w : StepRecord) : Effect := { (default : Effect) with kind := EffectEndStep, step := w }

/-- rate_retro, where `r` rates the plan at the retro. -/
def rated (s : State) (t : Core.Time) (r : Report) : List Effect :=
  if (Case.stands s r == Retro && r.rating != 0) = true then
    [{ (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := (Case.task s r).id, place := (Case.task s r).«at», role := (worked s t r).role,
        claim := (completedRow s t r).claim, entry := (Case.entry s r).entry, rating := r.rating, reason := r.reason } }]
  else []

/-- read_merge_state of `x`'s pull request. -/
def readMergeOf (x : State) : Effect :=
  { (default : Effect) with
    kind := EffectReadMergeState, read := { repo := x.pullRequest.repo, number := x.pullRequest.number } }

/-- R3, the one read of GitHub's merge state a report asks (CoreDeletions-2's 4acf7572; Go `step.go:295-299` at
ee7c1f79): read_merge_state of the pull request of `s` where the report deferred a technical read to GitHub's merge
state (`deferredRead`, a reviewer's completion at `T`'s review). It opens nothing and closes nothing. Every other read
stays the engine's (`askMergeState`) until S3b moves the read request; no other report asks one. Restated from the
read "where the round of `T`, as the step leaves it in `x`, waits on GitHub" (`roundWaits`), which 4acf7572 deleted with
`waitOnGitHub`. -/
def waitRead (s : State) (t : Core.Time) (r : Report) : List Effect :=
  if deferredRead s t r = true then [readMergeOf s] else []

/-- LEGION's progress decision of 2026-12-17 23:07Z (INFRA-3570), with INFRA-6532 spec R7 revised 2026-12-19: the round
a review round that answers nothing asks (`openRound`), where `T` stands at its review, runs, waits for nothing and is
owed to no one once rule 17 closed the run's waits, and its round, read in the state `x` the step leaves, stands
(`roundStands`) and does not wait on GitHub (`roundWaits`): the reviewer's claim, `T`'s task, place and entry, and the
words to the reviewer; none otherwise. A round that waits on GitHub asks none: its next move is GitHub's answer. It
names no work limit of its own (the owner's ask d5dc55fd). -/
def roundOf (s : State) (t : Core.Time) (r : Report) (x : State) : List Effect :=
  if Case.stands s r = Reviewing ∧ (Case.task s r).state = TaskRunning ∧ (Case.task s r).wait = "" ∧
      (owedLeft s r).all (fun o => o.task != (Case.task s r).id) = true ∧
      roundStands (x.tasks.getD (Case.index s r) default) = true ∧
      roundWaits x (x.tasks.getD (Case.index s r) default) = false then
    [roundEffect x (Case.task s r)]
  else []

/-- `T` as a reviewer's completion settles its round from it: since INFRA-6532 spec R7 (revised 2026-12-19) the
composed route closes the episode the task held on this report, so the completion clears its `round` (`clearRound`);
any other report's task as it stands. -/
def roundTask (s : State) (r : Report) : Task :=
  if Case.stands s r = Reviewing then { Case.task s r with round := 0 } else Case.task s r

/-- The tasks a report that moves no task leaves from `ts` (INFRA-6532 spec R7, revised 2026-12-19): `ts`, but at a
reviewer's completion the `round` of its task, which the completion clears (the composed route closes that episode on
this report, `clearRound`) and the round it asks writes (`openRound`, the round effect's id): 0 where the step asks no
round (`roundOf`, read in the state `s'` the step leaves). The round's value where it asks one is stated by
`RoundObligation.lean`. -/
def RoundOn (s : State) (t : Core.Time) (r : Report) (ts : List Task) (s' : State) : Prop :=
  if Case.stands s r = Reviewing then
    ∃ k, (roundOf s t r s' = [] → k = 0) ∧
      s'.tasks = putTask ts (Case.index s r) { ts.getD (Case.index s r) default with round := k }
  else s'.tasks = ts

/-- The retro-held notice of the hold `hold` on `T`'s retro, in the words of the move that entered it, which `T` carries
(`retroHeldMovedBack`). -/
def retroHeldOf (s : State) (T : Task) (hold : RetroHold) : Effect :=
  noticeOf { (default : Notice) with
    to := s.owner, kind := NoticeRetroHeld, task := T.id, place := T.«at», role := heldRetroRole T, phase := Retro,
    why := retroHeldWords s.issue hold T.retroHeldMovedBack }

/-- A row's key: its task, place and role. -/
def keyOf (row : Row) : String × Int64 × String := (row.task, row.place, row.role)

/-- The step once rule 17 took a current report on a plan that does not attest: the key applied, the rows written,
`movedAt` the time, the run's owed tasks closed. -/
def taken0 (s : State) (t : Core.Time) (r : Report) : Stepping :=
  { s := { s with
      applied := putApplied s.applied { key := r.key, report := r.body }, rows := takenRows s t r, movedAt := t,
      linked := Case.completedLinks s r,
      pullRequest := completionPull (Case.decidesReview s r) s.pullRequest (Case.task s r).id r,
      owed := owedLeft s r, lastEffect := lastAfter s.lastEffect (s.owed.filter (runMatch s r)) },
    effects := closes s r, «at» := t }

/-- The stepping a current report moves from on a plan that does not attest: rule 17's taken step, at a reviewer's
completion with its task's round cleared (`clearRound`, INFRA-6532 spec R7 revised 2026-12-19). -/
def takenR (s : State) (t : Core.Time) (r : Report) : Stepping :=
  if Case.stands s r = Reviewing then (clearRound (taken0 s t r) (Case.index s r)).2 else taken0 s t r

/-- The work after the entry holds: the owner's acceptance, a busy agent's held start, or the ready entry, its start
fresh where `fresh` (`enter`). -/
def enterRest (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) : Stepping := Id.run do
  let mut st := st
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role,
                                                                      claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason, fresh } st.«at»
    return tellEnded st ended
  let (prepared, ready) := if step.phase == Merging then
    prepareDeferredApprovalRerun st (taskIndex st.s.tasks t.id).1 t else (t, st)
  return afterEntry (enterReady ready prepared step claim movedBack carried reason ended false default fresh) prepared step

/-- Effects emitted one after another after the id `last`, each taking the next id (doc.go:16-18: "the next effect
takes LastEffect+1"). -/
def stamped : Core.EffectID → List Effect → List Effect
  | _, [] => []
  | last, e :: es => { e with id := last + 1 } :: stamped (last + 1) es

/-- The last effect id once `stamped last es` is emitted. -/
def stampedLast : Core.EffectID → List Effect → Core.EffectID
  | last, [] => last
  | last, _ :: es => stampedLast (last + 1) es

/-- doc.go:114-118 and 397, "the task leaves RunningAgents": the snapshot without the occupant of task `task`, where the
snapshot was read (the copy's `forgetRunningAgent`). -/
def leftAgents (s : State) (task : String) : List AgentOccupant :=
  if !s.runningAgentsKnown then s.runningAgents
  else if (taskIndex (s.runningAgents.map fun a => { (default : Task) with id := a.task }) task).2 then
    s.runningAgents.take (taskIndex (s.runningAgents.map fun a => { (default : Task) with id := a.task }) task).1 ++
      s.runningAgents.drop
        ((taskIndex (s.runningAgents.map fun a => { (default : Task) with id := a.task }) task).1 + 1)
  else s.runningAgents

/-- The running agents once the step `step` of `t` starts under `claim` (doc.go "State": RunningAgents is the
running-step snapshot, by task, with each step's planned agent and actual claim agent, which each move updates inside
the step): where `s` knows its running agents and the step is one that waits for its own agent (doc.go "A step or retro
place, not the owner's and not the merge, of a task of a plan", read as `AgentBusy` reads it: a task with an id, and a
claim), `t`'s occupant, not held by children, is put in by task; otherwise they are `s`'s. -/
def startedAgents (s : State) (t : Task) (step : LineStep) (claim : String) : List AgentOccupant :=
  if s.runningAgentsKnown = true ∧ t.id ≠ "" ∧ claim ≠ "" ∧ step.owner = false ∧ step.phase ≠ Merging then
    put s.runningAgents
      { task := t.id, place := t.«at», agent := (startIdentity s t step claim).planned,
        claimAgent := (startIdentity s t step claim).claim, childrenHeld := false }
      (fun a b => compare a.task b.task)
  else s.runningAgents

/-- The running agents once the retro's hold holds `t` (doc.go "State": the snapshot holds held steps too; "a retro's
agent is the implementer (R13)"; "OwnersRetro, no step of the task implements, so its owner does its retro"): where its
owner does not do its retro, its step at its last implementing place holds the agent, under that place's claim, as
`startedAgents` puts it; otherwise they are `s`'s. -/
def heldRetroAgents (s : State) (t : Task) : List AgentOccupant :=
  if t.ownersRetro = false ∧ (stepAt t (lastImplementation t)).2 = true then
    startedAgents s t (stepAt t (lastImplementation t)).1 (claimOf s t (lastImplementation t))
  else s.runningAgents

/-- doc.go:656-658: the keys of the open children, each once, in their order. -/
def childKeys (cs : List OpenChild) : List String :=
  cs.foldl (fun acc c => if acc.contains c.key then acc else acc ++ [c.key]) []

/-- The whole output of an entry: the state is `next` with the last effect id after the entry's own effects and the
`suffix`, `last` being the id after its own, and the running agents `ra`; the effects are `before`, which holds the
entry's own effects numbered, then the `suffix` numbered from `last` (doc.go:16-18). -/
def EntryOutput (next : State) (last : Core.EffectID) (ra : List AgentOccupant) (before suffix : List Effect)
    (s' : State) (effs : List Effect) : Prop :=
  s' = { next with lastEffect := stampedLast last suffix, runningAgents := ra } ∧ effs = before ++ stamped last suffix

/-- R1 (LEGION, 2026-12-17 23:31Z, points 1-4: the first stale step runs again in place when the task reaches its
merge, and the merger is told): the output `EntryOutput next last ra before` of an entry, at the time `at`, then what
the entry of a merge does where the task `T'` reaches it with steps whose pass went stale on the way (`afterEntry`: the
first of them runs again in place there, its start owed or held, and the merger is told to hold, A8), then `suffix`
numbered from the counter that leaves. Off a merge, or with no stale step, `afterEntry` does nothing, and this is
`EntryOutput` (`afterOutput_iff`). -/
def AfterOutput (next : State) (last : Core.EffectID) (ra : List AgentOccupant) (before : List Effect)
    («at» : Core.Time) (T' : Task) (step : LineStep) (suffix : List Effect) (s' : State) (effs : List Effect) : Prop :=
  let A := afterEntry { s := { next with lastEffect := last, runningAgents := ra }, effects := before, «at» } T' step
  s' = { A.s with lastEffect := stampedLast A.s.lastEffect suffix } ∧ effs = A.effects ++ stamped A.s.lastEffect suffix

/-- A retro, or a merge in a line with no retro, is where a retro hold applies.
A merge-only line also clears a finished hold: see `merge_entry_clears_retro_hold`. -/
def HoldPoint (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Retro ∨
    ((stepAt t t.«at»).1.phase = Merging ∧ ∀ line ∈ t.line, line.phase ≠ Retro)

instance (t : Task) : Decidable (HoldPoint t) := by unfold HoldPoint; infer_instance

theorem heldBefore_iff_holdPoint (t : Task) : (heldBefore t).2 = true ↔ HoldPoint t := by
  by_cases hr : (stepAt t t.«at»).1.phase = Retro
  · simp [heldBefore, HoldPoint, hr]
  · by_cases hm : (stepAt t t.«at»).1.phase = Merging
    · have hmr : Merging ≠ Retro := by decide
      simp [heldBefore, HoldPoint, hm, hmr]
      split <;> simp_all
    · simp [heldBefore, HoldPoint, hr, hm]

/--
An entry (doc.go "To enter a place", and "A move holds the start"): from the stepping `B`, `T'` is put at index `i`
and its place `T'.at` entered, moved back or not, carrying `c`, with `reason`, and the step left is told by the
notice `ended` when that has a kind. `suffix` is the effects that follow the entry. Where no hold applies, the start
works on `waiting`: `T'` with its retro hold's told record reset where a retro hold could apply. Its start is fresh
where `startFresh` (`enter`'s `fresh`).

Each case states the whole output (`EntryOutput`): every field of the state not named is `B`'s, the effects are
numbered from `B`'s last effect id one after another (doc.go:16-18), and the running agents are `B`'s with `T'`'s
occupant left (`leftAgents`, doc.go:114-118 and 397), then, at a ready entry, its step's agent put in
(`startedAgents`), or, held at its retro, the agent of its last implementing step (`heldRetroAgents`). The children's
keys are each open child's, once (`childKeys`). Entry into the owner's acceptance clears the old completion
on every row of that task, place and role, so an earlier sign-off cannot authorize this visit.

When ready entry leaves the task at its merge, `AfterOutput` includes starting stale steps and notifying the merger.
The children hold records its cause separately from the reason carried by the owed start.
-/
def Entry (B : Stepping) (i : Nat) (T' : Task) (movedBack : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (suffix : List Effect) (s' : State) (effs : List Effect) (startFresh : Bool := false) : Prop :=
  let n := T'.«at»
  let step := (stepAt T' n).1
  let hold := retroHoldOf B.s T'
  let fresh := !T'.retroHeldTold.contains hold.1.code
  let «from» := ended.phase
  let waiting := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  let working := { B.s with tasks := B.s.tasks.set i waiting }
  let claim := claimOf working T' n
  let busy := AgentBusy working T' step claim
  let row := enteredRow working T' step
  let rows := if row.2 then putRow B.s.rows row.1 else B.s.rows
  let matchesOwed := fun o : Owed => o.task == T'.id && o.place == n && o.role == step.role
  let moots := emitted (mootOf B.s.issue Core.EntrySuperseded) B.s.lastEffect (B.s.owed.filter matchesOwed)
  let owed := B.s.owed.filter (fun o => !matchesOwed o)
  let last := lastAfter B.s.lastEffect (B.s.owed.filter matchesOwed)
  let readyStarts :=
    startWithdrawals B.s.issue B.s.generation T'.id Core.EntrySuperseded B.s.lastEffect B.s.agentWaiters
  let readyFrom := B.s.lastEffect + Int64.ofNat readyStarts.length
  let readyMoots := emitted (mootOf B.s.issue Core.EntrySuperseded) readyFrom (B.s.owed.filter matchesOwed)
  let readyLast := lastAfter readyFrom (B.s.owed.filter matchesOwed)
  let take := step.phase == Merging && takesMergeNow working waiting
  let mergedBase := step.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  let closeHolds := step.phase == Merging && onMainByOwnPullRequest waiting
  let left := leftAgents B.s T'.id
  let toldLast := afterTold ended B.s.lastEffect
  let cleared := if (step.phase == Accepting) = true then
    B.s.rows.map (fun row => if row.task == T'.id && row.place == n && row.role == step.role then
      { row with completed := 0 } else row) else B.s.rows
  (hold.2 = true →
    let held := { T' with
      state := TaskHeldForChildren,
      retroHeldTold := if fresh = true then sortStrings (T'.retroHeldTold ++ [hold.1.code]) else T'.retroHeldTold,
      retroHeldMovedBack := movedBack }
    EntryOutput { B.s with tasks := B.s.tasks.set i held } (if fresh = true then toldLast + 1 else toldLast)
      (heldRetroAgents { B.s with tasks := B.s.tasks.set i held, runningAgents := left } held)
      (B.effects ++ toldAt ended (B.s.lastEffect + 1) ++
        (if fresh = true then [{ retroHeldOf B.s { T' with retroHeldMovedBack := movedBack } hold.1 with
          id := toldLast + 1 }] else [])) suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = true →
    let held := { T' with state := TaskAwaitingChildren }
    let cause := heldCause «from» ended.role movedBack ended.why
    EntryOutput { B.s with
        tasks := B.s.tasks.set i held,
        childrenWait :=
          { owner := T'.id, start := step.phase, reason := childrenWaitReason B.s.issue cause B.s.openChildren,
            since := B.«at», children := childKeys B.s.openChildren },
        childrenWaitedAt := B.«at», runs := B.s.runs.map ({ · with beforeWait := true }), rows := cleared }
      (B.s.lastEffect + 1 + 1) left
      (B.effects ++
      [{ (default : Effect) with
          id := B.s.lastEffect + 1, kind := EffectAwaitChildren
          owe := { (default : Owe) with
            claim := claimOf B.s held n, role := step.role, task := T'.id, place := n, phase := step.phase, movedBack,
            report := c, reason }
          notice := { (default : Notice) with why := cause } },
        { noticeOf { (default : Notice) with
          to := B.s.owner, kind := NoticeAwaitingChildren, task := T'.id, place := n, role := Architect,
          phase := «from», summary := c.summary, verdict := c.verdict,
          why := awaitingChildrenWords B.s.issue held cause B.s.openChildren } with id := B.s.lastEffect + 1 + 1 }])
      suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase = Accepting →
    EntryOutput { B.s with
        tasks := B.s.tasks.set i T',
        runs := putRun B.s.runs { (default : Run) with task := T'.id, place := n, role := step.role,
                                                         claim := claimOf B.s T' n },
        rows := cleared }
      toldLast left (B.effects ++ toldAt ended (B.s.lastEffect + 1)) suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase ≠ Accepting → busy →
    let starts := startWithdrawals B.s.issue B.s.generation T'.id Core.EntrySuperseded last B.s.agentWaiters
    let L := last + Int64.ofNat starts.length
    let agent := agentOfStep step claim
    let w : AgentWaiter := { (default : AgentWaiter) with task := T'.id, place := n, role := step.role }
    let held : AgentWaiter := {
      generation := B.s.generation, task := T'.id, place := n, role := step.role, claim,
      agent := agent.planned, claimAgent := agent.claim, since := B.«at», episode := L + 1, childrenHeld := false,
      start := { (default : Owe) with
        claim, role := step.role, task := T'.id, place := n, phase := step.phase, movedBack, report := c, reason,
        fresh := startFresh } }
    EntryOutput { B.s with
      tasks := B.s.tasks.set i { waiting with wait := WaitAgent }, rows, owed,
      agentWaiters := put (B.s.agentWaiters.filter (·.task != T'.id)) held fun a b =>
        (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) }
      (afterTold ended (L + 1 + 1)) left
      (B.effects ++ moots ++ starts ++
        [{ (default : Effect) with
            id := L + 1, kind := EffectAwaitAgent
            owe := { (default : Owe) with
              claim, role := step.role, task := T'.id, place := n, phase := step.phase, movedBack, report := c,
              reason, fresh := startFresh }
            agentWait := { generation := B.s.generation, since := B.«at», agent := agent.planned,
                           claimAgent := agent.claim } },
         { (default : Effect) with
            id := L + 1 + 1, kind := EffectOpen
            «open» := { kind := "start", subject := agentWaitSubject B.s.issue w, episode := L + 1,
                        owner := B.s.owner, workLimit := Core.StartBound, «until» := 0 } }] ++
        toldAt ended (L + 1 + 1 + 1)) suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase ≠ Accepting → ¬ busy → take = true →
    let entry := entryRun B.s.runs T'.id n step.role
    EntryOutput { B.s with
      tasks := B.s.tasks.set i { waiting with state := TaskVerifying }, rows, owed,
      mergerOwed := entry.2 && entry.1.given, agentWaiters := B.s.agentWaiters.filter (·.task != T'.id) }
      (afterTold ended readyLast + 1) left
      (B.effects ++ readyStarts ++ readyMoots ++ toldAt ended (readyLast + 1) ++
        [{ (default : Effect) with
          id := afterTold ended readyLast + 1, kind := EffectTakeMerge
          step := { (default : StepRecord) with task := T'.id, place := n, role := step.role, claim }
          merge := { repo := waiting.pullRepo, number := waiting.pullNumber } }]) suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase ≠ Accepting → ¬ busy → take = false →
      mergedBase = true →
    AfterOutput { B.s with
      tasks := B.s.tasks.set i waiting, rows, owed, agentWaiters := B.s.agentWaiters.filter (·.task != T'.id) }
      (afterTold ended readyLast) left
      (B.effects ++ readyStarts ++ readyMoots ++ toldAt ended (readyLast + 1)) B.«at» T' step suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase ≠ Accepting → ¬ busy → take = false →
      mergedBase = false →
    let entry := max (highestEntry B.s.runs step.role) (roleEntry B.s.entries step.role) + 1
    let owe : Owe := { (default : Owe) with
      claim, role := step.role, task := T'.id, place := n, phase := step.phase, entry, movedBack,
      report := c, reason, fresh := startFresh }
    let close := if closeHolds then
      [{ (default : Effect) with
        id := afterTold ended (readyLast + 1 + 1) + 1, kind := EffectTellCloseHolds
        merge := { repo := waiting.pullRepo, number := waiting.pullNumber } }] else []
    AfterOutput { B.s with
      tasks := B.s.tasks.set i waiting, rows
      runs := putRun B.s.runs { (default : Run) with
        task := T'.id, place := n, role := step.role, claim, entry, movedBack, given := true }
      linked := if step.role == Reviewer then withoutLinkedDecisions B.s.linked else B.s.linked
      owed := owed ++ [{ effect := readyLast + 1, claim, task := T'.id, place := n, role := step.role, entry }]
      agentWaiters := B.s.agentWaiters.filter (·.task != T'.id) }
      (if closeHolds = true then afterTold ended (readyLast + 1 + 1) + 1 else afterTold ended (readyLast + 1 + 1))
      (startedAgents { B.s with runningAgents := left } T' step claim)
      (B.effects ++ readyStarts ++ readyMoots ++ owedEffects working EffectOweTask (readyLast + 1) owe ++
        toldAt ended (readyLast + 1 + 1 + 1) ++ close) B.«at» T' step suffix s' effs)

/-- The starts owed to the task `id` at `place`: those the task's leaving of `place` withdraws. -/
def leavingOwed (owed : List Owed) (id : String) (place : Int64) : List Owed :=
  owed.filter (fun o => o.task == id && o.place == place)

/-- The stepping `B` once the task `id` left `place` (doc.go "To move on", "To return" and the inputs' return; LEGION's
decision of 2026-12-19 04:37:14Z, #10082 design row 3: no obligation outlives its task's standing): each start owed to
it at `place` is withdrawn, mooted `no_longer_wanted` in Owed's order and numbered from `B`'s last effect id; nothing
else changes. -/
def Leaves (B : Stepping) (id : String) (place : Int64) : Stepping :=
  { s := { B.s with owed := B.s.owed.filter (fun o => !(o.task == id && o.place == place)),
                    lastEffect := lastAfter B.s.lastEffect (leavingOwed B.s.owed id place) },
    effects := B.effects ++ emitted (mootOf B.s.issue Core.NoLongerWanted) B.s.lastEffect (leavingOwed B.s.owed id place),
    «at» := B.«at» }

/-- Once the task `id` left `place` (`Leaves`), Owed holds no start of it at `place`, and every other start as before:
the move writes the task's place only after this (`MovesOnFrom`, `Returns`, `ReturnsFrom`, `InputReturn`). -/
theorem Leaves_owed (B : Stepping) (id : String) (place : Int64) (o : Owed) :
    o ∈ (Leaves B id place).s.owed ↔ o ∈ B.s.owed ∧ ¬ (o.task = id ∧ o.place = place) := by
  show o ∈ B.s.owed.filter _ ↔ _
  rw [List.mem_filter]
  constructor
  · rintro ⟨h1, h2⟩
    refine ⟨h1, fun ⟨ht, hp⟩ => ?_⟩
    simp [ht, hp] at h2
  · rintro ⟨h1, h2⟩
    refine ⟨h1, ?_⟩
    cases ht : (o.task == id) <;> cases hp : (o.place == place) <;> simp_all

theorem Leaves_tasks (B : Stepping) (id : String) (place : Int64) : (Leaves B id place).s.tasks = B.s.tasks := rfl

theorem Leaves_attests (B : Stepping) (id : String) (place : Int64) : (Leaves B id place).s.attests = B.s.attests :=
  rfl

/-- A return of `T` to `d`: to another place than `T`'s, `T` leaves its place (`Leaves`); to its own, `B` as it is. -/
def LeavesFor (B : Stepping) (T : Task) (d : Int64) : Stepping := if d = T.«at» then B else Leaves B T.id T.«at»

theorem mootOwed_leaves (B : Stepping) (id : String) (place : Int64) :
    mootOwed B (fun o => o.task == id && o.place == place) Core.NoLongerWanted = Leaves B id place := by
  rw [mootOwed_eq]; rfl

theorem leftFrom_leavesFor (B : Stepping) (T : Task) (d : Int64) : leftFrom B T d = LeavesFor B T d := by
  unfold leftFrom LeavesFor
  by_cases h : d = T.«at»
  · simp [h]
  · have h' : (d != T.«at») = true := by simpa using h
    simp only [h, h', ↓reduceIte]
    exact mootOwed_leaves B T.id T.«at»

/-- The place a task leaves holds no start owed to it: the form `LeavesFor` gives, for a return to another place. -/
theorem LeavesFor_owed {B : Stepping} {T : Task} {d : Int64} (hd : d ≠ T.«at») (o : Owed)
    (ho : o ∈ (LeavesFor B T d).s.owed) : ¬ (o.task = T.id ∧ o.place = T.«at») := by
  rw [show LeavesFor B T d = Leaves B T.id T.«at» from if_neg hd] at ho
  exact ((Leaves_owed B T.id T.«at» o).1 ho).2

/-! ## No start stays owed at the place a move leaves (LEGION 2026-12-19 04:37:14Z, #10082 design row 3)

One lemma per move of a task off a place, each over the copy's own function. The move writes the task's new place
only from the stepping these name, so at the moment the task's standing changes `Owed` holds no start of it at the
place it left:

- `moveOn_leaves_place`: a move on, from the stepping its pass leaves (`moveOn_through`);
- `returnWork_leaves_place`: a fail's return to another place (`returnWork_back`);
- `returnInput_leaves_place`: an input's return to another place (`returnInput_eq`).

A return to the task's own place leaves nothing, and its entry withdraws the start owed there as any entry does
(`LeavesFor`, the `d = T.at` branch). `rejoinAttester` moots every owe of its task already (`entry_superseded`).

The step-wide invariant these discharge at each move site is being proved, stacked on this head, as:

```
def OwesAtStanding (s : State) : Prop :=
  ∀ o ∈ s.owed, ∀ t ∈ s.tasks, o.task = t.id → o.place = t.«at»

theorem step_owes_at_standing (s : State) (e : Event) (h : OwesAtStanding s) :
    OwesAtStanding (step s e).1
```

It must cover every function of `step` that writes a task's place or its owed starts: `moveOn`, `returnWork`,
`returnInput` and `returnInputs`, `returnMoved` and `returnLacking`, `rejoinAttester`, `endHold`, `applyOnMain`,
`settleRound`, `enter` and `enterReady`, `owe`, `mootOwed`, `closeOwed` and `leftFrom`. Its walk mirrors `KeepsPast`
of `DoneKeptWalk.lean`: a relation over a stepping, one lemma per function with the `ok_step` dispatch, then the walk
over `step`'s events. The three lemmas below discharge its move cases, and `Leaves_owed` its withdrawal step. -/

/-- A move on leaves no start owed to the task at the place it left: `moveOn` enters the next place from
`Leaves B T.id T.at` (`moveOn_through`), which withdraws every start owed to `T` there. -/
theorem moveOn_leaves_place {st : Stepping} {ti : Nat} (h : (passAttested st ti).1 = false) (o : Owed)
    (ho : o ∈ (Leaves (passAttested st ti).2 ((passAttested st ti).2.s.tasks.getD ti default).id
      ((passAttested st ti).2.s.tasks.getD ti default).«at»).s.owed) :
    ¬ (o.task = ((passAttested st ti).2.s.tasks.getD ti default).id ∧
       o.place = ((passAttested st ti).2.s.tasks.getD ti default).«at») :=
  ((Leaves_owed _ _ _ o).1 ho).2

/-- A fail's return to another place leaves no start owed to the task at the place it left: `returnWork` enters the
place it returns to from `LeavesFor st T (returnPlace T rt)` (`returnWork_back`, whose `targetOf` is this
`returnPlace`). -/
theorem returnWork_leaves_place {st : Stepping} {ti : Nat} {rt : Int64}
    (hd : returnPlace (st.s.tasks.getD ti default) rt ≠ (st.s.tasks.getD ti default).«at») (o : Owed)
    (ho : o ∈ (LeavesFor st (st.s.tasks.getD ti default) (returnPlace (st.s.tasks.getD ti default) rt)).s.owed) :
    ¬ (o.task = (st.s.tasks.getD ti default).id ∧ o.place = (st.s.tasks.getD ti default).«at») :=
  LeavesFor_owed hd o ho

/-- An input's return to another place leaves no start owed to it at the place it left: `returnInput` enters its last
implementing place from `leftFrom st X place` (`returnInput_eq`, `leftFrom_leavesFor`). -/
theorem returnInput_leaves_place {st : Stepping} {id : String} {place : Int64}
    (hd : place ≠ (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).«at») (o : Owed)
    (ho : o ∈ (leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).s.owed) :
    ¬ (o.task = (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).id ∧
       o.place = (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).«at») := by
  rw [leftFrom_leavesFor] at ho
  exact LeavesFor_owed hd o ho


/-- A move's entry from the stepping `B` the move starts at: `T` put as `T'` at its index, told the step's end,
followed by the effects `tail` after the run's end. -/
def EntersFrom (B : Stepping) (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) (T' : Task)
    (movedBack : Bool) (reason : String) (tail : List Effect) : Prop :=
  Entry B (Case.index s r) T' movedBack (carried s t r) reason (ended s t r) tail s' effs

/-- A move on from the stepping `B`, `T` the task with its wait left, its run ending as `w` says (doc.go "To move
on"): `T` leaves its place (`Leaves`); past the last place T is done (passed where the plan attests and T's line holds
no merge), else it stands at the next place, which is entered. After the run's end come the retro's rating and the
deferred technical read's read of GitHub's merge state (`waitRead`, R3). -/
def MovesOnFrom (B : Stepping) (T : Task) (s : State) (t : Core.Time) (r : Report) (w : StepRecord) (s' : State)
    (effs : List Effect) : Prop :=
  let tail := endStepOf w :: rated s t r ++ waitRead s t r
  let L := Leaves B T.id T.«at»
  (T.«at» + 1 > Int64.ofNat T.line.length →
    s'.tasks = B.s.tasks.set (Case.index s r) { T with state := doneState B.s T } ∧ s'.runs = B.s.runs ∧
    s'.rows = B.s.rows ∧ s'.owed = L.s.owed ∧ Same effs (L.effects ++ [noticeOf (ended s t r)] ++ tail)) ∧
  (¬ T.«at» + 1 > Int64.ofNat T.line.length →
    EntersFrom L s t r s' effs { T with «at» := T.«at» + 1 } false "" tail)

/-- The move of a valid passing report from the stepping `B`, its run ending passed. -/
def AdvancesFrom (B : Stepping) (T : Task) (s : State) (t : Core.Time) (r : Report) (s' : State)
    (effs : List Effect) : Prop :=
  MovesOnFrom B T s t r { worked s t r with result := ResultPassed } s' effs

/-- The move puts `T` as `T'` at its place and enters it, from the step rule 17 took (at a reviewer's completion, its
task's round cleared: `takenR`). -/
def Enters (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) (T' : Task) (movedBack : Bool)
    (reason : String) (tail : List Effect) : Prop :=
  EntersFrom (takenR s t r) s t r s' effs T' movedBack reason tail

/-- Clause 7's outcome: the move on of a valid passing report, from the step rule 17 took, `T` with its wait left (at a
reviewer's completion its round cleared, INFRA-6532 spec R7 revised 2026-12-19: `takenR`, `roundTask`). -/
def Advances (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  AdvancesFrom (takenR s t r) { roundTask s r with wait := "" } s t r s' effs

def reviewState (s : State) (r : Report) : State :=
  { s with linked := Case.completedLinks s r,
    pullRequest := completionPull (Case.decidesReview s r) s.pullRequest (Case.task s r).id r }

/-- The round reads the review completion's decision and the links captured by its run. -/
def round (s : State) (t : Core.Time) (r : Report) : Round :=
  reviewRound (reviewState s r) (Case.task s r) (completedRow s t r) t

/-- A failing completion can name an earlier step, including a review that decides a rejection. -/
def failRt (_ : State) (r : Report) : Int64 := r.returnTo

/-- The place a fail sends `T` back to (doc.go "To return"): `rt` above 0; else the first step place before `T`'s
whose step implements (`returnTarget`); else `T`'s own place, where its step runs again. -/
def targetOf (T : Task) (rt : Int64) : Int64 :=
  if rt > 0 then rt else if returnTarget T = 0 then T.«at» else returnTarget T

/-- The place a fail of the task `r` reports on returns to. -/
def target (s : State) (r : Report) : Int64 := targetOf (Case.task s r) (failRt s r)

/-- The inputs a fail at the step's place reads as failed: its evidence of the step's entry. -/
def failedOf (B : Stepping) (ti : Nat) : List String :=
  let T := B.s.tasks.getD ti default
  failedInputs B.s T T.«at» (entryRun B.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry

/-- The move's reason the returned task names: a request for changes' body. -/
def returnReason (s : State) (t : Core.Time) (r : Report) : String :=
  if Case.stands s r = Reviewing then (round s t r).body else ""

/-- The state after a held start's start is `next` with the effect counter past `added`, the effects the start emits
(doc.go "Conventions": LastEffect is the id of the last effect minted, and the next effect takes LastEffect+1), and its
effects are `before` followed by `added`. -/
def StartOutput (next : State) (before added : List Effect) (s' : State) (effs : List Effect) : Prop :=
  s' = { next with lastEffect := next.lastEffect + Int64.ofNat added.length } ∧ effs = before ++ added

/-- The rows once a held start's entry clears the reviewer's decision at its place, where one stands that no person
made. -/
def agentRows (rows : List Row) (t : Task) (step : LineStep) : List Row :=
  if (step.role == Reviewer && (rowOf rows t.id t.«at» step.role).2 &&
      !(rowOf rows t.id t.«at» step.role).1.decision.person &&
      (rowOf rows t.id t.«at» step.role).1.decision.state != "") = true then
    putRow rows { (rowOf rows t.id t.«at» step.role).1 with decision := default }
  else rows

/-- A held start its event may start: the waiter `j` of `s`, with an episode, of `s`'s generation, not stale and its
agent free (`AgentWaitRules`). -/
def StartReady (s : State) (j : Nat) : Prop :=
  (s.agentWaiters.getD j default).episode ≠ 0 ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    staleWait s (s.agentWaiters.getD j default) = "" ∧ WaitReady s j

instance (s : State) (j : Nat) : Decidable (StartReady s j) := by unfold StartReady; infer_instance

/-- The event names the held start `j` of `s`: a work point names only the start of its episode and subject; an
agent-available fact names every held start. -/
def Names (point : Option WorkPoint) (s : State) (j : Nat) : Prop :=
  ∀ p, point = some p → p.episode = (s.agentWaiters.getD j default).episode ∧
    p.subject = agentWaitSubject s.issue (s.agentWaiters.getD j default)

/--
The start of the held start `j` from the stepping `B` (doc.go "A held start", INFRA-6532 R7): the start closed
`started`, the wait dropped and its task's wait cleared, no phase told. Then either the retro's hold holds the task
(held for children, the retro-held notice where that hold was not told yet, nothing owed), or the task's place is
entered from the wait's owe: the reviewer's decision there that no person made cleared, the tasks owed there
withdrawn as `entry superseded`, then the merge taken, or nothing more where the merge is in the issue's base, or the
task owed to the wait's claim with the wait's report, reason and failure (`fromAgentWait`), and where the pull request
merged outside the issue's base, the close's hold told. The ready task is `waiting`: its told record reset where a
retro hold could apply. The effect counter ends past the start's effects (`StartOutput`); the running agents gain the
held retro's implementer (`heldRetroAgents`) or the owed step's agent (`startedAgents`), and are kept at a merge.

R2 (LEGION, 2026-12-17 23:31Z, point 3: the held start of a stale step is keyed to the step's own place, and its task
stays at its merge): where the task stands at its merge and holds the start of its first stale step at the wait's
place (`RerunWaitsAt`), the start is closed and its wait dropped as above, and that place is entered from the wait's
owe as the task stood there (`{T with at := w.place}`), by the same three cases (the merge taken, a merge in the
issue's base, or the owe), with no retro hold and every task kept as it stood.
-/
def StartFrom (B : Stepping) (j : Nat) (s' : State) (effs : List Effect) : Prop :=
  let w := B.s.agentWaiters.getD j default
  let ti := (taskIndex B.s.tasks w.task).1
  let T := B.s.tasks.getD ti default
  let step := (stepAt T T.«at»).1
  let T₀ := { T with wait := "" }
  let waiters := B.s.agentWaiters.take j ++ B.s.agentWaiters.drop (j + 1)
  let closed : Effect := { (default : Effect) with
    id := B.s.lastEffect + 1, kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject B.s.issue w, episode := w.episode,
               outcome := Core.Started } }
  let hold := retroHoldOf B.s T₀
  let fresh := !T₀.retroHeldTold.contains hold.1.code
  let waiting := if HoldPoint T₀ then { T₀ with retroHeldTold := [] } else T₀
  let rows := agentRows B.s.rows T step
  let matchesOwed := fun o : Owed => o.task == T.id && o.place == T.«at» && o.role == step.role
  let moots := emitted (mootOf B.s.issue Core.EntrySuperseded) (B.s.lastEffect + 1) (B.s.owed.filter matchesOwed)
  let owed := B.s.owed.filter (fun o => !matchesOwed o)
  let last := lastAfter (B.s.lastEffect + 1) (B.s.owed.filter matchesOwed)
  let take := step.phase == Merging && takesMergeNow B.s waiting
  let mergedBase := step.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  let closeHolds := step.phase == Merging && onMainByOwnPullRequest waiting
  let V := { T with «at» := w.place }
  let vstep := (stepAt T w.place).1
  let vm := fun o : Owed => o.task == T.id && o.place == w.place && o.role == vstep.role
  let vmoots := emitted (mootOf B.s.issue Core.EntrySuperseded) (B.s.lastEffect + 1) (B.s.owed.filter vm)
  let vowed := B.s.owed.filter (fun o => !vm o)
  let vlast := lastAfter (B.s.lastEffect + 1) (B.s.owed.filter vm)
  let vtake := vstep.phase == Merging && takesMergeNow B.s V
  let vbase := vstep.phase == Merging && V.pullState == PullRequestMerged && V.pullMergedIntoIssueBase
  let vholds := vstep.phase == Merging && onMainByOwnPullRequest V
  (¬ RerunWaitsAt T w.place → hold.2 = true →
    StartOutput { B.s with
        tasks := B.s.tasks.set ti { T₀ with
          state := TaskHeldForChildren,
          retroHeldTold := if fresh = true then sortStrings (T₀.retroHeldTold ++ [hold.1.code]) else T₀.retroHeldTold,
          retroHeldMovedBack := w.start.movedBack },
        agentWaiters := waiters, runningAgents := heldRetroAgents B.s T }
      B.effects
      ([closed] ++ (if fresh = true then [{ retroHeldOf B.s { T₀ with retroHeldMovedBack := w.start.movedBack } hold.1 with
        id := B.s.lastEffect + 1 + 1 }] else []))
      s' effs) ∧
  (¬ RerunWaitsAt T w.place → hold.2 = false → take = true →
    let entry := entryRun B.s.runs T.id T.«at» step.role
    StartOutput { B.s with
        tasks := B.s.tasks.set ti { waiting with state := TaskVerifying }, agentWaiters := waiters, rows, owed,
        mergerOwed := entry.2 && entry.1.given }
      B.effects
      ([closed] ++ moots ++
        [{ (default : Effect) with
          id := last + 1, kind := EffectTakeMerge
          step := { (default : StepRecord) with task := T.id, place := T.«at», role := step.role, claim := w.claim }
          merge := { repo := waiting.pullRepo, number := waiting.pullNumber } }]) s' effs) ∧
  (¬ RerunWaitsAt T w.place → hold.2 = false → take = false → mergedBase = true →
    StartOutput { B.s with tasks := B.s.tasks.set ti waiting, agentWaiters := waiters, rows, owed }
      B.effects ([closed] ++ moots) s' effs) ∧
  (¬ RerunWaitsAt T w.place → hold.2 = false → take = false → mergedBase = false →
    let entry := max (highestEntry B.s.runs step.role) (roleEntry B.s.entries step.role) + 1
    let owe : Owe := { (default : Owe) with
      claim := w.claim, role := step.role, task := T.id, place := T.«at», phase := step.phase, entry,
      movedBack := w.start.movedBack, report := w.start.report, reason := w.start.reason, failed := w.start.failed,
      fromAgentWait := true, fresh := w.start.fresh }
    let tellClose := if closeHolds then
      [{ (default : Effect) with
        id := last + 1 + 1 + 1, kind := EffectTellCloseHolds
        merge := { repo := waiting.pullRepo, number := waiting.pullNumber } }] else []
    StartOutput { B.s with
        tasks := B.s.tasks.set ti waiting, agentWaiters := waiters, rows
        runs := putRun B.s.runs { (default : Run) with
          task := T.id, place := T.«at», role := step.role, claim := w.claim, entry, movedBack := w.start.movedBack,
          given := true }
        linked := if step.role == Reviewer then withoutLinkedDecisions B.s.linked else B.s.linked
        owed := owed ++ [{ effect := last + 1, claim := w.claim, task := T.id, place := T.«at», role := step.role, entry }]
        runningAgents := startedAgents B.s T step w.claim }
      B.effects ([closed] ++ moots ++ owedEffects B.s EffectOweTask (last + 1) owe ++ tellClose) s' effs) ∧
  (RerunWaitsAt T w.place → vtake = true →
    let entry := entryRun B.s.runs T.id w.place vstep.role
    StartOutput { B.s with
        agentWaiters := waiters, rows := agentRows B.s.rows V vstep, owed := vowed,
        mergerOwed := entry.2 && entry.1.given }
      B.effects
      ([closed] ++ vmoots ++
        [{ (default : Effect) with
          id := vlast + 1, kind := EffectTakeMerge
          step := { (default : StepRecord) with task := T.id, place := w.place, role := vstep.role, claim := w.claim }
          merge := { repo := V.pullRepo, number := V.pullNumber } }]) s' effs) ∧
  (RerunWaitsAt T w.place → vtake = false → vbase = true →
    StartOutput { B.s with agentWaiters := waiters, rows := agentRows B.s.rows V vstep, owed := vowed }
      B.effects ([closed] ++ vmoots) s' effs) ∧
  (RerunWaitsAt T w.place → vtake = false → vbase = false →
    let entry := max (highestEntry B.s.runs vstep.role) (roleEntry B.s.entries vstep.role) + 1
    let owe : Owe := { (default : Owe) with
      claim := w.claim, role := vstep.role, task := T.id, place := w.place, phase := vstep.phase, entry,
      movedBack := w.start.movedBack, report := w.start.report, reason := w.start.reason, failed := w.start.failed,
      fromAgentWait := true }
    let tellClose := if vholds then
      [{ (default : Effect) with
        id := vlast + 1 + 1 + 1, kind := EffectTellCloseHolds
        merge := { repo := V.pullRepo, number := V.pullNumber } }] else []
    StartOutput { B.s with
        agentWaiters := waiters, rows := agentRows B.s.rows V vstep
        runs := putRun B.s.runs { (default : Run) with
          task := T.id, place := w.place, role := vstep.role, claim := w.claim, entry, movedBack := w.start.movedBack,
          given := true }
        linked := if vstep.role == Reviewer then withoutLinkedDecisions B.s.linked else B.s.linked
        owed := vowed ++ [{ effect := vlast + 1, claim := w.claim, task := T.id, place := w.place, role := vstep.role,
                            entry }]
        runningAgents := startedAgents B.s V vstep w.claim }
      B.effects ([closed] ++ vmoots ++ owedEffects B.s EffectOweTask (vlast + 1) owe ++ tellClose) s' effs)

/-- The starting pass of an event that can start held starts, from the stepping `B` at the waiter `j` with `n`
passes left, ending at `R`: in turn, each held start the event names whose agent is free is started (`StartFrom`) and
the pass goes on from there at the same index, every other one is passed over. -/
def StartPass (point : Option WorkPoint) : Nat → Nat → Stepping → Stepping → Prop
  | 0, _, B, R => R = B
  | n + 1, j, B, R =>
    (StartReady B.s j ∧ Names point B.s j →
      ∃ s' effs, StartFrom B j s' effs ∧ StartPass point n j { s := s', effects := effs, «at» := B.«at» } R) ∧
    (¬ (StartReady B.s j ∧ Names point B.s j) → StartPass point n (j + 1) B R)

/-- The withdrawals of an agent-available fact's reconciling pass, numbered after `last`: one `start` moot for each
stale held start, by the word it is stale by. -/
def staleWithdrawals (s : State) : Core.EffectID → List AgentWaiter → List Effect
  | _, [] => []
  | last, w :: ws =>
    if (w.episode != 0 && staleWait s w != "") = true then
      { (default : Effect) with
        id := last + 1, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject s.issue w, episode := w.episode,
                  by_ := staleWait s w } } :: staleWithdrawals s (last + 1) ws
    else staleWithdrawals s last ws

/-- The stepping after an agent-available fact's reconciling pass: the stale held starts withdrawn and their waits
dropped. -/
def reconciled (s : State) (at_ : Core.Time) : Stepping :=
  let ms := staleWithdrawals s s.lastEffect s.agentWaiters
  { s := { s with
      agentWaiters := s.agentWaiters.filter (fun w => w.episode == 0 || staleWait s w == ""),
      lastEffect := s.lastEffect + Int64.ofNat ms.length },
    effects := ms, «at» := at_ }

/-- Clause 8's outcome: the return of a valid failed report (doc.go "To return"): `T`, its wait cleared and running (Go
3b377c07: a passed task off main that a request for changes returns runs again; at a review its round cleared,
INFRA-6532 spec R7 revised 2026-12-19: `roundTask`), returns to its place (`target`), its pass count raised, and the
place entered moved back, from the taken step once `T` left its place for another (`LeavesFor`, LEGION 2026-12-19
04:37:14Z); after the run's end, the deferred technical read's read of GitHub's merge state (`waitRead`, R3). Restated
for Go 3b377c07 (old form: the entered task `{ T with wait := "", «at» := n, pass := T.pass + 1 }`). -/
def Returns (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  let T := roundTask s r
  let n := target s r
  let tail := endStepOf { worked s t r with result := ResultFailed, returnedTo := n } :: rated s t r ++ waitRead s t r
  EntersFrom (LeavesFor (takenR s t r) T n) s t r s' effs
    { T with wait := "", state := TaskRunning, «at» := n, pass := T.pass + 1 } true
    (returnReason s t r) tail

/-- What every taken report does (rule 17): the key applied with its body, and `movedAt` the time. -/
def TakenBase (s : State) (t : Core.Time) (r : Report) (s' : State) : Prop :=
  s'.applied = putApplied s.applied { key := r.key, report := r.body } ∧ s'.movedAt = t

section Cases

variable (s : State) (t : Core.Time) (r : Report)

/-- Clauses 7 and 8: taken, and of the phase `T` stands at. -/
def Valid : Prop := Taken s r ∧ Current s r

/-- Clause 7: the report passes its phase. -/
def Passing : Prop :=
  Case.stands s r = Planning ∨ Case.stands s r = Retro ∨
  reportImplements s r = true ∧ appliesImplementation s.pullRequest = true ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
<<<<<<< HEAD
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1 = .roundApproved
||||||| merged common ancestors
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).1 = .roundApproved
=======
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictPass ∧
    reportImplements s r = false ∨
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).1 = .roundApproved
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- Clause 8: the report fails its phase. A review round rejected for a task whose own pull request merged to main is
no fail: no step changes such a task except to close it (LEGION 2026-12-17 22:52Z, INFRA-3570; `MergedRejected`). -/
def Failed : Prop :=
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictFail ∨
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (Case.task s r) = false

/-- LEGION's rule of 2026-12-17 22:52Z and its decision (iii) of 22:48Z: the review round of a task whose own pull
request merged to main is rejected (a linked pull request's request for changes, the own one's being refused before):
nothing returns, and the reviewer is told once. -/
def MergedRejected : Prop :=
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (Case.task s r) = true

/-- Group 4, rule 3: a merger's completion that serves no run repeats one its receipt says was taken. -/
def RepeatsReceipt : Prop :=
  r.role = Merger ∧ standing (s.tasks.getD (taskIndex s.tasks r.task).1 default) = Verifying ∧
  (newestReceipt s.receipts r.claim r.commit).generation ≠ 0 ∧
  (newestReceipt s.receipts r.claim r.commit).generation = s.generation

/-- Group 1, rule 14a: rules 10 to 13 and the acceptance report guard pass a current report, and the merge forward's
fence refuses it. -/
def Fenced : Prop :=
  Judged s r ∧ Current s r ∧ ¬ WritesAcceptance s r ∧ s.lingers = false ∧ Case.reviewGate s r = none ∧
    ¬ ReturnRefused s r ∧ ForwardFenced s r

/-- Group 1, rule 14c: rules 10 to 14a and the acceptance report guard pass, and the inputs the step attests refuse the
report. -/
def AttestRefused : Prop :=
  Judged s r ∧ (Current s r ∨ Left s r) ∧ ¬ WritesAcceptance s r ∧ s.lingers = false ∧
    Case.reviewGate s r = none ∧ ¬ ReturnRefused s r ∧ ¬ ForwardFenced s r ∧
    Case.reviewBasis s r = none ∧ AttestationRefused s r

instance : Decidable (Valid s r) := by unfold Valid; infer_instance
instance : Decidable (Passing s t r) := by unfold Passing; infer_instance
instance : Decidable (Failed s t r) := by unfold Failed; infer_instance
instance : Decidable (MergedRejected s t r) := by unfold MergedRejected; infer_instance
instance : Decidable (RepeatsReceipt s r) := by unfold RepeatsReceipt; infer_instance
instance : Decidable (Fenced s r) := by unfold Fenced; infer_instance
instance : Decidable (AttestRefused s r) := by unfold AttestRefused; infer_instance

end Cases

/-- doc.go rule 17's taken state: `s` with the report's key applied, the rows written, `movedAt` the time and the
waits of the run's owed tasks closed, and `L` the last effect id. Every other part of the state is as it was: rule 17
changes MergerOwed only at the merger's completion in verifying, and the runner keeps a core-owned await_agent until
its Close or Moot (doc.go:109-110). -/
def TakenState (s : State) (t : Core.Time) (r : Report) (L : Core.EffectID) : State :=
  { s with
    applied := putApplied s.applied { key := r.key, report := r.body }, rows := takenRows s t r, movedAt := t,
    linked := Case.completedLinks s r,
    pullRequest := completionPull (Case.decidesReview s r) s.pullRequest (Case.task s r).id r,
    owed := owedLeft s r, lastEffect := L }

/-- doc.go rule 17 on an attesting plan: "where r.Read read a head, T's JoinedHead is r.Commit and its JoinedInputs the
read's inputs, T's own left out"; every other task, and every other field of `T`, as it was. -/
def joinedTasks (s : State) (r : Report) : List Task :=
  if r.read.head = "" then s.tasks
  else s.tasks.set (Case.index s r)
    { Case.task s r with joinedHead := r.commit,
                         joinedInputs := r.read.inputs.filter (fun i => i.key != (Case.task s r).id) }

/-- doc.go rule 17 on an attesting plan, the state before the settle of a current report that moves no task: rule 17's
taken state (`TakenState`), but for the evidence (doc.go:522-523, "the evidence rule 14c read is kept, each attestation
replacing the step's own of no later attempt or entry", and a round's attestation of its inputs, doc.go:768-779), `T`'s
joined head and inputs where r.Read read a head (`joinedTasks`), and `L` the last effect id. Every other field is as it
was: MergerOwed, Receipts, the agent waits (doc.go:112-113) and the rest. -/
def AttestTaken (s : State) (t : Core.Time) (r : Report) (s' : State) : Prop :=
  ∃ L ev, s' = { TakenState s t r L with evidence := ev, tasks := joinedTasks s r }

/-- `AttestTaken`, with the tasks as a report that moves no task leaves them (`RoundOn`, INFRA-6532 spec R7 revised
2026-12-19: at a reviewer's completion its task's round cleared, or written by the round it asks). -/
def AttestTakenR (s : State) (t : Core.Time) (r : Report) (s' : State) : Prop :=
  (∃ L ev, { s' with tasks := joinedTasks s r } = { TakenState s t r L with evidence := ev, tasks := joinedTasks s r }) ∧
    RoundOn s t r (joinedTasks s r) s'

/-- Off a reviewer's completion `AttestTaken` is `AttestTakenR`: the tasks are `joinedTasks` (`RoundOn`). -/
theorem AttestTaken.toR {s : State} {t : Core.Time} {r : Report} {x : State} (hnv : Case.stands s r ≠ Reviewing)
    (h : AttestTaken s t r x) : AttestTakenR s t r x := by
  obtain ⟨L, ev, rfl⟩ := h
  refine ⟨⟨L, ev, rfl⟩, ?_⟩
  unfold RoundOn
  rw [if_neg hnv]

/-- Nothing moves: every run and owed task as rule 17 left them, every task too but at a reviewer's completion its
task's round (`RoundOn`, INFRA-6532 spec R7 revised 2026-12-19), and `notices`, read in the state the step leaves,
after the closes, then the deferred technical read's read of GitHub's merge state (`waitRead`, R3); but for its tasks
the state is rule 17's taken state. -/
def Stays (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) (notices : State → List Effect) :
    Prop :=
  RoundOn s t r s.tasks s' ∧ s'.runs = s.runs ∧ s'.rows = takenRows s t r ∧ s'.owed = owedLeft s r ∧
    Same effs (closes s r ++ notices s' ++ waitRead s t r) ∧ ∃ L, { s' with tasks := s.tasks } = TakenState s t r L

section Cases

variable (s : State) (t : Core.Time) (r : Report)

/-- Group 5: an implementer's completion the route read no pull request for, open at another head. -/
def HeldImplementation : Prop :=
  reportImplements s r = true ∧ r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧
    s.pullRequest.head ≠ r.commit

/-- Group 2: the round of the reviewer's completion is stuck. -/
def Stuck : Prop :=
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1 = .roundStuck

/-- A valid report that moves no task: none of the above, and since S3 no report of a stale step that runs again in
place at its task's merge (`Case.rerun`, R5: LEGION 2026-12-17 23:31Z, point 2), which `RerunOutcome` states. -/
def Still : Prop :=
  ¬ Passing s t r ∧ ¬ Failed s t r ∧ ¬ HeldImplementation s r ∧ ¬ Stuck s t r ∧ ¬ MergedRejected s t r ∧
    Case.rerun s r = false

instance : Decidable (HeldImplementation s r) := by unfold HeldImplementation; infer_instance
instance : Decidable (Stuck s t r) := by unfold Stuck; infer_instance
instance : Decidable (Still s t r) := by unfold Still; infer_instance

end Cases

/-- The pull-request-missing notice a held implementation tells the owner. -/
def missingNotice (s : State) (r : Report) : Effect :=
  noticeOf { (default : Notice) with
    to := s.owner, kind := NoticePullRequestMissing, task := (Case.task s r).id, place := (Case.task s r).«at»,
    why := heldHeadWords s (Case.task s r) { Case.row s r with commit := r.commit, claim := r.claim } s.pullRequest }

theorem heldHeadWords_completed (s x : State) (t : Core.Time) (r : Report) (pr : PullRequest) :
    heldHeadWords x (Case.task s r) (completedRow s t r) pr =
      heldHeadWords x (Case.task s r) { Case.row s r with commit := r.commit, claim := r.claim } pr := by
  have fields : (completedRow s t r).commit = r.commit ∧ (completedRow s t r).claim = r.claim ∧
      (completedRow s t r).role = (Case.row s r).role := by
    unfold completedRow
    split <;> unfold ratedRow <;> split <;> exact ⟨rfl, rfl, rfl⟩
  simp only [heldHeadWords, fields.1, fields.2.1, fields.2.2]

/-- The report_step effect of a report of a run a move already ended. -/
def reportStepEffect (s : State) (t : Core.Time) (r : Report) : Effect :=
  { (default : Effect) with
    kind := EffectReportStep
    step := { (default : StepRecord) with
      task := (Case.entry s r).task, place := (Case.entry s r).place, role := r.role,
      claim := (completedRow s t r).claim, entry := (Case.entry s r).entry, record := (completedRow s t r).record } }

/-- The report_step of a report of a run a move already ended, where its row names a record. -/
def reportStep (s : State) (t : Core.Time) (r : Report) : List Effect :=
  if ((completedRow s t r).record != "") = true then [reportStepEffect s t r] else []

/-- The receipt the merger's completion `r` leaves (doc.go rule 17). -/
def receiptOf (s : State) (r : Report) : MergerReceipt :=
  { claim := r.claim, commit := r.commit, generation := s.generation, entry := (Case.entry s r).entry }

/-- Group 4: the merger's completion at verifying while the issue waits for it. -/
def MergerCompletes (s : State) (r : Report) : Prop :=
  r.role = Merger ∧ Case.stands s r = Verifying ∧ s.mergerOwed = true

instance (s : State) (r : Report) : Decidable (MergerCompletes s r) := by unfold MergerCompletes; infer_instance

/-- The receipts once the merger's completion `r` is kept (doc.go rule 17: "Receipts gains (r.Claim, r.Commit,
s.Generation, entry's Entry)"), by (Claim, Commit, Generation, Entry). -/
def receiptsAfter (s : State) (r : Report) : List MergerReceipt :=
  put s.receipts (receiptOf s r) (fun x y =>
    (compare x.claim y.claim).then <| (compare x.commit y.commit).then <|
      (compare x.generation y.generation).then (compare x.entry y.entry))

/-- Group 4's outcome: the merger's completion clears the wait, keeps its receipt and asks the close judged. The state
is rule 17's taken state but for MergerOwed, cleared, and Receipts, which gains the receipt (doc.go rule 17, "Not
current, the merger's report at verifying while MergerOwed clears MergerOwed, Receipts gains ... nothing moves"); every
other field is as it was, the agent waits among them (doc.go:112-113: the runner keeps a core-owned await_agent until
its Close or Moot). The whole state stands where the receipts alone stood, so a clause read by position reads the
same parts. -/
def MergerOutcome (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  TakenBase s t r s' ∧ s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.rows = takenRows s t r ∧ s'.owed = owedLeft s r ∧
  s'.mergerOwed = false ∧
  (∃ L, s' = { TakenState s t r L with mergerOwed := false, receipts := receiptsAfter s r }) ∧
  Same effs (closes s r ++ [{ (default : Effect) with kind := EffectJudgeClose }] ++ reportStep s t r)

/-- A report that left its phase and is no merger's completion: its row and its run's step record; nothing
moves. The state is rule 17's taken state (doc.go rule 17, "a report of a run a move already ended writes that run's
step record ... nothing moves"): every field but the key applied, the row, MovedAt, the run's owed tasks and the last
effect id is as it was, MergerOwed, Receipts and the agent waits among them (doc.go:112-113). -/
def LeftOutcome (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  TakenBase s t r s' ∧ s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.rows = takenRows s t r ∧ s'.owed = owedLeft s r ∧
  s'.mergerOwed = s.mergerOwed ∧ (∃ L, s' = TakenState s t r L) ∧ Same effs (closes s r ++ reportStep s t r)



/-! ## Clauses 0 to 6: the refusals -/

theorem step_report (s : State) (t : Core.Time) (r : Report) : step s (NewReport t r) = report s t r := by
  simp only [step, NewReport, beq_self_eq_true, ↓reduceIte]

theorem refused_refuse (s : State) (t : Core.Time) (status : Int64) (code words : String) :
    Refused s status code (refuse { s, effects := [], «at» := t } status code words) :=
  ⟨rfl, _, rfl, rfl, rfl, rfl, rfl⟩

theorem refused_spent (s : State) (t : Core.Time) (r : Report) (code words : String) :
    RefusedSpent s r code (refuseSpent { s, effects := [], «at» := t } r code words) :=
  ⟨rfl, _, rfl, rfl, rfl, rfl, rfl⟩

theorem clause0 {s : State} {t : Core.Time} {r : Report} (h : InvalidReturnTo r) :
    Refused s 400 "INVALID_RETURN_TO" (report s t r) := by
  rw [report_invalidReturnTo h]
  exact refused_refuse s t _ _ _

/-- A refusal ends its effects. -/
theorem refuse_last (st : Stepping) (status : Int64) (code words : String) {unspent : Bool} :
    ∃ l f, (refuse st status code words unspent).2 = l ++ [f] ∧ f.kind = EffectRefuse :=
  ⟨_, _, rfl, rfl⟩

/-- Clause 1: a report the step takes, from a state whose `applied` lacks its key, spends the key with its body. -/
theorem clause_spends {s : State} {t : Core.Time} {r : Report} (h : Taken s r)
    (hA : (appliedOf s.applied r.key).2 = false) :
    (appliedOf (report s t r).1.applied r.key).2 = true ∧
      (appliedOf (report s t r).1.applied r.key).1.report = r.body := by
  have ha : (report s t r).1.applied = putApplied s.applied { key := r.key, report := r.body } :=
    taken_applied (e := NewReport t r) h rfl
  rw [ha, appliedOf_putApplied hA]
  exact ⟨rfl, rfl⟩

/-- Clause 2: a report the step leaves unspent, from a state whose `applied` lacks its key, ends in its refusal, which
the route's `AnswerOf` reads (INFRA-6532 (c): it infers no answer from an empty unspent result). -/
theorem clause_unspent {s : State} {t : Core.Time} {r : Report} (hA : (appliedOf s.applied r.key).2 = false)
    (hu : (appliedOf (report s t r).1.applied r.key).2 = false) :
    ∃ l f, (report s t r).2 = l ++ [f] ∧ f.kind = EffectRefuse := by
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact refuse_last _ _ _ _
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]; exact refuse_last _ _ _ _
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]; exact refuse_last _ _ _ _
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]; exact refuse_last _ _ _ _
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]; exact refuse_last _ _ _ _
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]; exact refuse_last _ _ _ _
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]; exact refuse_last _ _ _ _
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]; exact refuse_last _ _ _ _
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]; exact refuse_last _ _ _ _
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact refuse_last _ _ _ _
    · rw [hw]; exact refuse_last _ _ _ _
  · have ha : (report s t r).1.applied = putApplied s.applied { key := r.key, report := r.body } :=
      taken_applied (e := NewReport t r) h rfl
    rw [ha, appliedOf_putApplied hA] at hu
    simp at hu

theorem recoversByReceipt_iff {s : State} {r : Report} (h : NoRun s r) :
    recoversByReceipt s r = true ↔ RepeatsReceipt s r := by
  obtain ⟨-, h0, hf⟩ := h
  simp only [recoversByReceipt, RepeatsReceipt, h0, hf, beq_self_eq_true, Bool.true_and, Bool.and_eq_true,
    beq_iff_eq, bne_iff_ne, and_assoc, true_and]

/-- Clause 3, a merger's repeat its receipt holds: refused 409 `HANDOFF_ALREADY_RECORDED`, unspent (INFRA-6532 (c)). -/
theorem clause3_repeats {s : State} {t : Core.Time} {r : Report} (h : NoRun s r) (hr : RepeatsReceipt s r) :
    Refused s 409 "HANDOFF_ALREADY_RECORDED" (report s t r) := by
  rw [report_noRun h]
  unfold servesNoRun
  simp only [(recoversByReceipt_iff h).mpr hr, ↓reduceIte, Id.run_pure]
  exact refused_refuse s t _ _ _

theorem clause3_noRun {s : State} {t : Core.Time} {r : Report} (h : NoRun s r) (hr : ¬ RepeatsReceipt s r) :
    Refused s 409 "HANDOFF_NO_RUN" (report s t r) := by
  rw [report_noRun h]
  have hf : recoversByReceipt s r = false := Bool.eq_false_iff.mpr fun h' => hr ((recoversByReceipt_iff h).mp h')
  unfold servesNoRun
  simp only [hf, Bool.false_eq_true, ↓reduceIte, Id.run_pure]
  split
  · exact refused_refuse s t _ _ _
  · exact refused_refuse s t _ _ _

theorem clause3_stale {s : State} {t : Core.Time} {r : Report} (h : StaleAttempt s r) :
    RefusedSpent s r "HANDOFF_STALE_GENERATION" (report s t r) := by
  obtain ⟨w, hw⟩ := report_stale (t := t) h
  rw [hw]
  exact refused_spent s t r _ _

theorem clause4 {s : State} {t : Core.Time} {r : Report} (h : AnotherAuthor s r) :
    Refused s 409 "HANDOFF_NOT_THE_STEPS_WORKER" (report s t r) := by
  obtain ⟨w, hw⟩ := report_author (t := t) h
  rw [hw]
  exact refused_refuse s t _ _ _

/-- Clause 4a (rule 7a, LEGION 2026-12-19 04:37:14Z, #10082 design row 3): a report read against a run that a start
owed above it supersedes is refused `HANDOFF_RUN_SUPERSEDED`: the work unchanged, the key not spent. -/
theorem clause4a {s : State} {t : Core.Time} {r : Report} (h : RunSuperseded s r) :
    Refused s 409 "HANDOFF_RUN_SUPERSEDED" (report s t r) := by
  obtain ⟨w, hw⟩ := report_superseded (t := t) h
  rw [hw]
  exact refused_refuse s t _ _ _

/-- Clause 3a, a stale attempt by place (rule 9a): past rule 8, a report of its task's phase at another place than the
task's active place, of another task's run or a run at another place, or of a task with no current run there (it waits
for its agent, or its owed start has no run), is refused `HANDOFF_NOT_CURRENT_STEP`: the work unchanged, the key not
spent. -/
theorem clause3a {s : State} {t : Core.Time} {r : Report} (h : StalePlace s r) :
    Refused s 409 "HANDOFF_NOT_CURRENT_STEP" (report s t r) := by
  obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
  rw [hw]
  exact refused_refuse s t _ _ _

theorem clause5a {s : State} {t : Core.Time} {r : Report} (h : StaleEntryAhead s r) :
    ∃ code, Refused s 409 code (report s t r) := by
  obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
  rw [hw]
  exact ⟨code, refused_refuse s t _ _ _⟩

theorem clause5b {s : State} {t : Core.Time} {r : Report} (h : StaleEntryBehind s r) :
    BehindOutcome s r (report s t r) := by
  obtain ⟨w, hw⟩ := report_behind (t := t) h
  rw [hw]
  by_cases hf : runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place = true
  · simp only [hf, ↓reduceIte]
    by_cases ho : owes s.owed r.claim (Case.entry s r) = true
    · simp only [ho, ↓reduceIte]
      refine ⟨fun _ _ => ⟨rfl, { (default : Effect) with
        id := s.lastEffect + 1 + 1, kind := EffectRefuse,
        refuse := { status := 409, code := "HANDOFF_STALE_ENTRY", words := w } }, rfl, rfl, rfl, rfl, rfl⟩,
        fun _ h => absurd h (by simp [ho]), fun h => absurd h (by simp [hf])⟩
    · have ho' : owes s.owed r.claim (Case.entry s r) = false := Bool.eq_false_iff.mpr ho
      simp only [ho', Bool.false_eq_true, ↓reduceIte, owe_eq]
      refine ⟨fun _ h => absurd h (by simp [ho']), fun _ _ => ⟨rfl,
        { (default : Effect) with
          id := s.lastEffect + 1 + 1 + 1, kind := EffectRefuse,
          refuse := { status := 409, code := "HANDOFF_STALE_ENTRY", words := w } }, rfl, rfl, rfl, rfl, rfl⟩,
        fun h => absurd h (by simp [hf])⟩
  · have hf' : runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place = false := Bool.eq_false_iff.mpr hf
    simp only [hf', Bool.false_eq_true, ↓reduceIte]
    refine ⟨fun h => absurd h (by simp [hf']), fun h => absurd h (by simp [hf']), fun _ => ⟨rfl,
      { (default : Effect) with
        id := s.lastEffect + 1, kind := EffectRefuse,
        refuse := { status := 409, code := "HANDOFF_STALE_ENTRY", words := w } }, rfl, rfl, rfl, rfl, rfl⟩⟩

theorem clause_fenced {s : State} {t : Core.Time} {r : Report} (h : Fenced s r) :
    RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" (report s t r) := by
  obtain ⟨hJ, hc, hnw, hl, hg, hRet, hF⟩ := h
  have hnw' : writesAcceptance s (Case.task s r) (Case.row s r) = false := by
    simpa only [WritesAcceptance, Bool.not_eq_true] using hnw
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  have fe := hJ.entry_bools
  have fc : Case.current s r = true := hc
  have hw := returnBool_not hRet
<<<<<<< HEAD
  simp only [site] at hw
||||||| merged common ancestors
  rw [hsite] at hw
=======
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) true).2 = true := by
    simpa only [ForwardFenced, fc] using hF
  have hrep : ∃ w, report s t r = refuseSpent { s, effects := [], «at» := t } r "HANDOFF_HEAD_MERGED_FORWARD" w := by
    navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk,
      hJ.placement, fc, hnw', hl, hg, hF']
    exact ⟨_, rfl⟩
  obtain ⟨w, hw'⟩ := hrep
  rw [hw']
  exact refused_spent s t r _ _

theorem clause_attestRefused {s : State} {t : Core.Time} {r : Report} (h : AttestRefused s r) :
    Refused s 409 (attestationOfAt s (Case.task s r) (Case.attestingRow s r) (Case.entry s r) r
      (Case.attestingPlace s r) (Case.current s r) (Case.late s r)).2.1 (report s t r) := by
  obtain ⟨hJ, hcl, hnw, hl, hg, hRet, hF, hb, hAt⟩ := h
  have hnw' : writesAcceptance s (Case.task s r) (Case.row s r) = false := by
    simpa only [WritesAcceptance, Bool.not_eq_true] using hnw
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  have fe := hJ.entry_bools
  have hp : (!Case.current s r && !leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r) = false := by
    rcases hcl with hc | hleft
    · have hc' : Case.current s r = true := hc
      simp [hc']
    · have hleft' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hleft
      simp [hleft']
  have hw := returnBool_not hRet
<<<<<<< HEAD
  simp only [site] at hw
  have hf : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) (Case.current s r)).2 = false :=
    Bool.eq_false_iff.mpr hF
  have ha : ((attestationOfAt s (Case.task s r) (Case.attestingRow s r) (Case.entry s r) r
      (Case.attestingPlace s r) (Case.current s r) (Case.late s r)).2.1 != "") = true := by
    simpa only [attestationRefused_copy, bne_iff_ne] using hAt
  navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk,
    hJ.placement, hp, hnw', hl, hg, hf, hb, ha]
  exact refused_refuse s t _ _ _
||||||| merged common ancestors
  by_cases hc : Current s r
  · have fc : Case.current s r = true := hc
    have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
    rw [hsite] at hw
    have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) true).2 = false := by
      simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
    have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
        (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1 != "") = true := by
      simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, bne_iff_ne] using hAt
    have hrep : report s t r = refuse { s, effects := [], «at» := t } 409
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
          (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
          (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.2 := by
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl, hF',
        hAt']
    rw [hrep]
    simp only [Case.late, fc, Bool.true_and]
    exact refused_refuse s t _ _ _
  · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
    have hlf : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hcl.resolve_left hc
    have hsite : site s r = stepOfRole (Case.task s r) r.role := by
      simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
    rw [hsite] at hw
    have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) false).2 = false := by
      simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
    have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1 != "") = true := by
      simpa only [attestationRefused_copy, Case.late, fc, Bool.false_and, bne_iff_ne] using hAt
    have hrep : report s t r = refuse { s, effects := [], «at» := t } 409
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.2 := by
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf, hl,
        hF', hAt']
    rw [hrep]
    simp only [Case.late, fc, Bool.false_and]
    exact refused_refuse s t _ _ _
=======
  by_cases hc : Current s r
  · have fc : Case.current s r = true := hc
    have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) true).2 = false := by
      simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
    have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
        (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1 != "") = true := by
      simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, bne_iff_ne] using hAt
    have hrep : report s t r = refuse { s, effects := [], «at» := t } 409
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
          (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
          (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.2 := by
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl, hF',
        hAt']
    rw [hrep]
    simp only [Case.late, fc, Bool.true_and]
    exact refused_refuse s t _ _ _
  · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
    have hlf : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hcl.resolve_left hc
    have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) false).2 = false := by
      simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
    have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1 != "") = true := by
      simpa only [attestationRefused_copy, Case.late, fc, Bool.false_and, bne_iff_ne] using hAt
    have hrep : report s t r = refuse { s, effects := [], «at» := t } 409
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1
        (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.2 := by
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf, hl,
        hF', hAt']
    rw [hrep]
    simp only [Case.late, fc, Bool.false_and]
    exact refused_refuse s t _ _ _
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- Clause 6 (clause 10 of the statement): an invalid report gets the refusal the first rule that answers it names. -/
theorem clause6 {s : State} {t : Core.Time} {r : Report} (_h : Invalid s r) : InvalidOutcome s r (report s t r) := by
  refine ⟨fun hS ha => ?_, fun hS ha hf => ?_, fun hS ha hf hp => ?_, fun hJ hc hlf => ?_,
    fun hJ hcl hwa => ?_, fun hJ hcl hnw hl => ?_, fun hJ hcl hnw hl hRet => ?_, fun hJ hcl hnw hl hRet hF => ?_,
    fun hJ hcl hnw hl hRet hF hAt => ?_, fun hJ hcl hnw hl hRet hF hAt hB => ?_,
    fun hJ hcl hnw hl hRet hF hAt hB hRat => ?_⟩
  -- past the acceptance report guard, its fact goes with Lingers to each reading of `report`
  all_goals try (replace hl := And.intro hl (show writesAcceptance s (Case.task s r) (Case.row s r) = false by
    simpa only [WritesAcceptance, Bool.not_eq_true] using hnw))
  -- rule 4: the architect
  · have f0 := Fresh.bools hS.1
    navigate [↓ite_serves hS, f0, beq_iff_eq.mpr ha]
    exact refused_spent s t r _ _
  -- rule 5: r's scope no task of the state
  · have f0 := Fresh.bools hS.1
    navigate [↓ite_serves hS, f0, beq_eq_false_iff_ne.mpr ha, hf]
    exact refused_spent s t r _ _
  -- rule 6: T passed
  · have f0 := Fresh.bools hS.1
    navigate [↓ite_serves hS, f0, beq_eq_false_iff_ne.mpr ha, hf, beq_iff_eq.mpr hp]
    exact refused_spent s t r _ _
  -- rule 10: neither current nor left its phase
  · have f0 := Fresh.bools hJ.1.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
    have fwk := OfTheWorker.bool hJ.1
    simp only [Case.worker] at fwk
    have fe := hJ.entry_bools
    have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
    have hl' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := Bool.eq_false_iff.mpr hlf
    navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hl']
    exact refused_spent s t r _ _
  -- the acceptance report guard (INFRA-3570 S4): the report would write an acceptance's row
  · have f0 := Fresh.bools hJ.1.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
    have fwk := OfTheWorker.bool hJ.1
    simp only [Case.worker] at fwk
    have fe := hJ.entry_bools
    have hwa' : writesAcceptance s (Case.task s r) (Case.row s r) = true := hwa
    by_cases hc : Current s r
    · have fc : Case.current s r = true := hc
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hwa']
      exact refused_spent s t r _ _
    · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
      have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hcl.resolve_left hc
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hlf', hwa']
      exact refused_spent s t r _ _
  -- rule 11: the tree lingers
  · have f0 := Fresh.bools hJ.1.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
    have fwk := OfTheWorker.bool hJ.1
    simp only [Case.worker] at fwk
    have fe := hJ.entry_bools
    by_cases hc : Current s r
    · have fc : Case.current s r = true := hc
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hl]
      exact refused_spent s t r _ _
    · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
      have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hcl.resolve_left hc
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hlf', hl]
      exact refused_spent s t r _ _
  -- rule 13: the return refused
  · have f0 := Fresh.bools hJ.1.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
    have fwk := OfTheWorker.bool hJ.1
    simp only [Case.worker] at fwk
    have fe := hJ.entry_bools
    obtain ⟨hp, hw⟩ := returnBool hRet
    by_cases hc : Current s r
    · have fc : Case.current s r = true := hc
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hl, hp, hw]
      exact refused_spent s t r _ _
    · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
      have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hcl.resolve_left hc
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hlf', hl, hp, hw]
      exact refused_spent s t r _ _
  -- rule 14a: the merge forward's fence, which reads only a current report
  · by_cases hc : Current s r
    · exact clause_fenced ⟨hJ, hc, hnw, hl.1, hRet, hF⟩
    · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
      simp [ForwardFenced, fc, mergedForwardRefusal] at hF
  -- rule 14c: the inputs the step attests
  · exact AttestRules.attestationOf_code _ _ _ _ _ _ _ ▸ clause_attestRefused ⟨hJ, hcl, hnw, hl.1, hRet, hF, hAt⟩
  -- rule 15: the report's body
  · have f0 := Fresh.bools hJ.1.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
    have fwk := OfTheWorker.bool hJ.1
    simp only [Case.worker] at fwk
    have fe := hJ.entry_bools
    have hw := returnBool_not hRet
    by_cases hc : Current s r
    · have fc : Case.current s r = true := hc
      have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) true).2 = false := by
        simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
      have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
          (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1 != "") = false := by
        simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_eq_false_iff_eq,
          Decidable.not_not] using hAt
      rcases hB with ⟨hT, hb⟩ | ⟨hT, hb⟩
      · have hb' : ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
            r.body == "") = true := by
          rw [takes_bool.mpr hT]; simpa only [Bool.true_and, beq_iff_eq] using hb
        simp only [hT, ↓reduceIte]
        navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl,
          hF', hAt', hb']
        exact refused_refuse s t _ _ _
      · have hb1 : ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
            r.body == "") = false := by rw [takes_false hT]; rfl
        have hb2 : (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
            r.body != "") = true := by
          rw [takes_false hT]; simpa only [Bool.not_false, Bool.true_and, bne_iff_ne] using hb
        simp only [hT, ↓reduceIte]
        navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl,
          hF', hAt', hb1, hb2]
        exact refused_refuse s t _ _ _
    · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
      have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hcl.resolve_left hc
      have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) false).2 = false := by
        simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
      have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1 != "") =
          false := by
        simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_eq_false_iff_eq,
          Decidable.not_not] using hAt
      rcases hB with ⟨hT, hb⟩ | ⟨hT, hb⟩
      · have hb' : ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
            r.body == "") = true := by
          rw [takes_bool.mpr hT]; simpa only [Bool.true_and, beq_iff_eq] using hb
        simp only [hT, ↓reduceIte]
        navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf', hl,
          hF', hAt', hb']
        exact refused_refuse s t _ _ _
      · have hb1 : ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
            r.body == "") = false := by rw [takes_false hT]; rfl
        have hb2 : (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
            r.body != "") = true := by
          rw [takes_false hT]; simpa only [Bool.not_false, Bool.true_and, bne_iff_ne] using hb
        simp only [hT, ↓reduceIte]
        navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf', hl,
          hF', hAt', hb1, hb2]
        exact refused_refuse s t _ _ _
  -- rule 16: the plan's rating
  · have f0 := Fresh.bools hJ.1.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
    have fwk := OfTheWorker.bool hJ.1
    simp only [Case.worker] at fwk
    have fe := hJ.entry_bools
    have hw := returnBool_not hRet
    obtain ⟨hb1, hb2⟩ := body_bools_not hB
    by_cases hc : Current s r
    · have fc : Case.current s r = true := hc
      have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) true).2 = false := by
        simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
      have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
          (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1 != "") = false := by
        simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_eq_false_iff_eq,
          Decidable.not_not] using hAt
      have hrr := rating_bools hRat
      simp only [fc, Bool.true_and, Bool.false_and, Bool.not_false] at hrr
      rcases hrr with hr | ⟨hr1, hr2⟩
      · have hE : EndsRetro s r := by
          refine ⟨hc, ?_⟩
          simp only [Bool.and_eq_true, beq_iff_eq] at hr
          exact hr.1.1
        simp only [hE, ↓reduceIte]
        navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl,
          hF', hAt', hb1, hb2, hr]
        exact refused_refuse s t _ _ _
      · have hE : ¬ EndsRetro s r := by
          intro h
          simp only [Bool.and_eq_true, Bool.not_eq_true', beq_eq_false_iff_ne, bne_iff_ne] at hr2
          exact hr2.1 h.2
        simp only [hE, ↓reduceIte]
        navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl,
          hF', hAt', hb1, hb2, hr1, hr2]
        exact refused_refuse s t _ _ _
    · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
      have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hcl.resolve_left hc
      have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) false).2 = false := by
        simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
      have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1 != "") =
          false := by
        simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_eq_false_iff_eq,
          Decidable.not_not] using hAt
      have hE : ¬ EndsRetro s r := fun h => hc h.1
      have hrr := rating_bools hRat
      simp only [fc, Bool.true_and, Bool.false_and, Bool.not_false, Bool.false_eq_true, false_or, true_and] at hrr
      simp only [hE, ↓reduceIte]
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf', hl,
        hF', hAt', hb1, hb2, hrr]
      exact refused_refuse s t _ _ _



/-! ## The paths of a taken report -/

/-- rate_retro where `r` rates the plan at the retro (rule 17). -/
def rateStep (s : State) (t : Core.Time) (r : Report) (st : Stepping) : Stepping :=
  if (Case.stands s r == Retro && r.rating != 0) = true then
    (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := (Case.task s r).id, place := (Case.task s r).«at», role := (worked s t r).role,
        claim := (completedRow s t r).claim, entry := (Case.entry s r).entry, rating := r.rating,
        reason := r.reason } }).2
  else st

/-- The end of the round obligation after a reviewer's completion at `T`'s review settled the round (`endRound`, R7), and
the deferred technical read's read of GitHub's merge state (R3, `waitRead`). -/
def readStep (s : State) (t : Core.Time) (r : Report) (st : Stepping) : Stepping :=
  let st := if (Case.stands s r == Reviewing) = true then endRound st (Case.index s r) else st
  if deferredRead s t r = true then (emit st (readMergeOf s)).2 else st

/-- A report whose task stands at another phase than its merge is no rerun (S3, point 2). -/
theorem rerun_of_stands {s : State} {r : Report} {X : Phase} (h : Case.stands s r = X) (hX : (X == Merging) = false) :
    Case.rerun s r = false := by
  simp only [Case.rerun, h, hX, Bool.false_and]

/-- The step rule 17 took for the report of a stale step that runs again in place at its task's merge (`Case.rerun`,
R5): the taken step, its row keeping the head the report read where the step it ends is a step's phase (rule 17). -/
def rerunTaken (s : State) (t : Core.Time) (r : Report) : Stepping :=
  if (phaseOf s r == StepPhase) = true then
    { takenSt s t r with
      s.rows := putRow (takenSt s t r).s.rows (reviewedHead s (completedRow s t r) (Case.entry s r) r) }
  else takenSt s t r

/-- The taken step, current at a step, once its row keeps the head the report read (rule 17). -/
def stepTaken (s : State) (t : Core.Time) (r : Report) : Stepping :=
  let st := takenSt s t r
  let row := reviewedHead (completedRow s t r) (Case.entry s r) r
  if reviewsReportStep s r = true then { st with s.rows := putRow st.s.rows row } else st

section
variable {s : State} {t : Core.Time} {r : Report}

theorem afterTaken_planning (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = false) (hnv : (Case.stands s r == Reviewing) = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn (takenSt s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, readStep,
    rateStep, phaseOf]
  simp only [hc, hl, hp, hr, hnv, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false]

theorem afterTaken_implementing (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = false) (hnv : (Case.stands s r == Reviewing) = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : reportImplements s r = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (if (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = true then
        tellPullRequestAtAnotherHead (takenSt s t r) (Case.task s r) (completedRow s t r) s.pullRequest
      else if appliesImplementation s.pullRequest = true then
        moveOn (takenSt s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r)
      else takenSt s t r)) := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, readStep,
    rateStep, phaseOf]
  simp only [hc, hl, hp, hi, hr, hnv, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false]


theorem afterTaken_testing (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = false) (hnv : (Case.stands s r == Reviewing) = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : reportImplements s r = false)
    (ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (if (r.verdict == VerdictPass) = true then
        moveOn (stepTaken s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r)
      else if (r.verdict == VerdictFail) = true then
        returnWork (stepTaken s t r) (Case.index s r) r.returnTo (carried s t r) "" (ended s t r) (worked s t r)
      else stepTaken s t r)) := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, readStep,
<<<<<<< HEAD
    rateStep, stepTaken, phaseOf, hr, Bool.false_eq_true, ↓reduceIte]
  simp only [hc, hl, hp, hi, ht, hr, hnv, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false]
  by_cases hp1 : (r.verdict == VerdictPass) = true <;> by_cases hf1 : (r.verdict == VerdictFail) = true <;>
    simp only [hp1, hf1, ↓reduceIte, Bool.false_eq_true, Id.run_pure, Bool.false_and]
||||||| merged common ancestors
    rateStep, stepTaken]
  simp only [hc, hl, hp, hi, ht, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false]
=======
    rateStep, stepTaken]
  simp only [reviewsReportStep, hi, Bool.not_false, Bool.and_true, hc, hl, hp, ht, Bool.not_true,
    Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure, Bool.and_false]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

theorem afterTaken_reviewing (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : (Case.stands s r == Implementing) = false)
    (ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = false)
    (hv : (Case.stands s r == Reviewing) = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (settleRound (clearRound (takenSt s t r) (Case.index s r)).2 (Case.index s r) (completedRow s t r) byCompletion t
        (carried s t r) (ended s t r) (worked s t r) r.returnTo)) := by
  have hs : Case.stands s r = Reviewing := by simpa using hv
  have hret : (Case.stands s r == Retro) = false := by rw [hs]; decide
  have hpl : (Case.stands s r == Planning) = false := by rw [hs]; decide
  have hst : (Case.stands s r == StepPhase) = false := by rw [hs]; decide
  have hte : (Case.stands s r == Testing) = false := by rw [hs]; decide
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, readStep,
<<<<<<< HEAD
    rateStep, phaseOf]
  simp only [hc, hl, hi, hv, hr, hret, hpl, hst, hte, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and,
    Id.run_pure, Bool.and_false, Bool.false_and, Bool.false_or, Bool.or_false]

/-- A rerun's report is current (S3, point 2). -/
theorem rerun_current (hr : Case.rerun s r = true) : Case.current s r = true := by
  simp [Case.current, hr]

/-- A rerun's task stands at its merge (S3, point 2). -/
theorem rerun_stands (hr : Case.rerun s r = true) : Case.stands s r = Merging := by
  simp only [Case.rerun, Bool.and_eq_true, beq_iff_eq] at hr
  exact hr.1.1.1.1.1

/-- A rerun's report defers no technical read: its task stands at its merge, not at its review. -/
theorem deferredRead_rerun (hr : Case.rerun s r = true) : deferredRead s t r = false :=
  Bool.eq_false_iff.mpr fun h => absurd ((deferredRead_stands h).symm.trans (rerun_stands hr)) (by decide)

/-- The step after rule 17 of the report of a test or step that runs again in place at its task's merge: a pass is
`rerunPassed`; a fail on work on main is that run's pass too (LEGION 2026-12-18 15:32Z (b)), and on other work leaves
the merge's reruns (`clearReruns`) and returns the task (R5). -/
theorem afterTaken_rerun_test (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = true)
    (hp : (phaseOf s r == Planning || phaseOf s r == Retro) = false) (hi : (phaseOf s r == Implementing) = false)
    (ht : (phaseOf s r == Testing || phaseOf s r == StepPhase) = true) :
    afterTaken s t r =
      if (r.verdict == VerdictPass) = true then
        rerunPassed (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r)
      else if (r.verdict == VerdictFail) = true then
        if onMain (Case.task s r) = true then
          rerunPassed (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r)
        else
          returnWork (clearReruns (rerunTaken s t r) (Case.index s r)) (Case.index s r) r.returnTo (carried s t r) ""
            (ended s t r) (worked s t r)
      else rerunTaken s t r := by
  have hc := rerun_current hr
  have hst : (Case.stands s r == Retro) = false := by rw [rerun_stands hr]; decide
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, rerunTaken]
  simp only [hc, hl, hp, hi, ht, hr, hst, deferredRead_rerun (t := t) hr, Bool.not_true, Bool.false_eq_true, ↓reduceIte,
    Bool.true_and, Id.run_pure,
    Bool.and_false, Bool.false_and]
  by_cases hp1 : (r.verdict == VerdictPass) = true <;> by_cases hf1 : (r.verdict == VerdictFail) = true <;>
    by_cases hm : onMain (Case.task s r) = true <;>
    simp only [hp1, hf1, hm, ↓reduceIte, Bool.false_eq_true, Id.run_pure]

/-- The step after rule 17 of a reviewer's completion at its review step that runs again in place at its task's merge:
the task's round cleared (the composed route closes its episode on this report, INFRA-6532 spec R7 revised
2026-12-19), its round settles there, then its obligation ends (`endRound`, R5; CoreDeletions-2's 4acf7572 deleted the
round's own read of GitHub's merge state, and a rerun defers none). -/
theorem afterTaken_rerun_review (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = true) (hv : (phaseOf s r == Reviewing) = true) :
    afterTaken s t r = endRound (settleRound (clearRound (takenSt s t r) (Case.index s r)).2 (Case.index s r)
      (completedRow s t r) byCompletion t (carried s t r) (ended s t r) (worked s t r) r.returnTo) (Case.index s r) := by
  have hc := rerun_current hr
  have hst : (Case.stands s r == Retro) = false := by rw [rerun_stands hr]; decide
  have hp : (phaseOf s r == Planning || phaseOf s r == Retro) = false := by
    simp only [beq_iff_eq] at hv; rw [hv]; decide
  have hi : (phaseOf s r == Implementing) = false := by simp only [beq_iff_eq] at hv; rw [hv]; decide
  have ht : (phaseOf s r == Testing || phaseOf s r == StepPhase) = false := by
    simp only [beq_iff_eq] at hv; rw [hv]; decide
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken]
  simp only [hc, hl, hp, hi, ht, hv, hr, hst, deferredRead_rerun (t := t) hr, Bool.not_true, Bool.false_eq_true,
    ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false, Bool.false_and]

/-- The step after rule 17 of the report of a planning or retro step that runs again in place at its task's merge: its
pass records and moves nothing (`rerunPassed`, R5; LEGION 2026-12-17 23:31Z, point 2). -/
theorem afterTaken_rerun_plan (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = true) (hp : (phaseOf s r == Planning || phaseOf s r == Retro) = true) :
    afterTaken s t r = rerunPassed (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r) := by
  have hc := rerun_current hr
  have hst : (Case.stands s r == Retro) = false := by rw [rerun_stands hr]; decide
  have hsp : (phaseOf s r == StepPhase) = false := by
    simp only [Bool.or_eq_true, beq_iff_eq] at hp
    rcases hp with h | h <;> rw [h] <;> decide
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, rerunTaken]
  simp only [hc, hl, hp, hr, hst, hsp, deferredRead_rerun (t := t) hr, Bool.not_true, Bool.false_eq_true, ↓reduceIte,
    Bool.true_and, Id.run_pure,
    Bool.and_false, Bool.false_and]

/-- The step after rule 17 of the report of an implementing step that runs again in place at its task's merge: the
pull request's other head is told as before, else its pass records and moves nothing (`rerunPassed`, R5). -/
theorem afterTaken_rerun_implementing
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false) (hr : Case.rerun s r = true)
    (hp : (phaseOf s r == Planning || phaseOf s r == Retro) = false) (hi : (phaseOf s r == Implementing) = true) :
    afterTaken s t r =
      if (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = true then
        tellPullRequestAtAnotherHead (takenSt s t r) (Case.task s r) r.commit s.pullRequest
      else rerunPassed (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r) := by
  have hc := rerun_current hr
  have hst : (Case.stands s r == Retro) = false := by rw [rerun_stands hr]; decide
  have hsp : (phaseOf s r == StepPhase) = false := by
    simp only [beq_iff_eq] at hi; rw [hi]; decide
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, rerunTaken]
  simp only [hc, hl, hp, hi, hr, hst, hsp, deferredRead_rerun (t := t) hr, Bool.not_true, Bool.false_eq_true,
    ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false, Bool.false_and]
||||||| merged common ancestors
    rateStep]
  simp only [hc, hl, hp, hi, ht, hv, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false]
=======
    rateStep]
  simp only [hc, hl, hp, reportImplements_reviewing hv, ht, hv, Bool.not_true, Bool.false_eq_true, ↓reduceIte,
    Bool.true_and, Id.run_pure, Bool.and_false]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

end



/-! ## Lists -/

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    show (a :: l).set (i + 1) ((a :: l).getD (i + 1) default) = a :: l
    rw [List.getD_cons_succ, List.set_cons_succ, set_getD_self l i]

theorem taskIndex_loop_proof (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop_proof id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem taskIndex_eq_proof (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop_proof id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> simp

theorem taskIndex_found_proof {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq_proof] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simp only [hf]
    refine ⟨hj, ?_⟩
    simpa [List.getD_eq_getElem?_getD, hj] using hp

theorem taskIndex_map {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq_proof, taskIndex_eq_proof, e l, e l', h]

theorem map_id_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id) :
    (l.set i x).map (·.id) = l.map (·.id) := by
  rw [List.map_set]
  conv => rhs; rw [← set_getD_self l i, List.map_set]
  rw [h]

/-! ## The busy test reads no running agent of the task it tests -/

theorem forIn_found {α : Type} (c : α → Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option Bool), ()) fun a _ =>
      if c a = true then pure (ForInStep.done (some true, ())) else pure (ForInStep.yield (none, ()))) =
      if l.any c = true then (some true, ()) else (none, ())
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind, List.any_cons, Bool.false_or]
      exact forIn_found c l

theorem agentBusy_runningAgents (s : State) (t : Task) (step : LineStep) (claim : String) (l : List AgentOccupant)
    (hl : ∀ c : AgentOccupant → Bool, (∀ a, a.task = t.id → c a = false) → l.any c = s.runningAgents.any c) :
    agentBusy { s with runningAgents := l } t step claim = agentBusy s t step claim := by
  unfold agentBusy agentBusyUnder agentRunning
  simp only [forIn_found]
  rw [hl _ (fun a ha => by simp [ha])]
  rfl

theorem forgetRunningAgent_any (q : Stepping) (task : String) (c : AgentOccupant → Bool)
    (hc : ∀ a, a.task = task → c a = false) :
    (forgetRunningAgent q task).s.runningAgents.any c = q.s.runningAgents.any c := by
  unfold forgetRunningAgent
  split
  · rfl
  · generalize hti : taskIndex (q.s.runningAgents.map fun a => { (default : Task) with id := a.task }) task = p
    rcases p with ⟨i, found⟩
    cases found
    · rfl
    · have hfound := taskIndex_found_proof (l := q.s.runningAgents.map fun a => { (default : Task) with id := a.task })
        (id := task) (by rw [hti])
      rw [hti] at hfound
      obtain ⟨hlt, hid⟩ := hfound
      simp only [List.length_map] at hlt
      have hx : (q.s.runningAgents[i]'hlt).task = task := by
        simpa [List.getD_eq_getElem?_getD, hlt] using hid
      show (List.take i q.s.runningAgents ++ List.drop (i + 1) q.s.runningAgents).any c = _
      have hl : q.s.runningAgents =
          List.take i q.s.runningAgents ++ q.s.runningAgents[i] :: List.drop (i + 1) q.s.runningAgents := by
        rw [← List.drop_eq_getElem_cons hlt, List.take_append_drop]
      conv => rhs; rw [hl]
      simp only [List.any_append, List.any_cons, hc _ hx, Bool.false_or]

/-- `enter` forgets `t`'s running agent before it asks whether `t`'s agent is busy, and the answer is the same. -/
theorem agentBusy_forgetRunningAgent (q : Stepping) (t : Task) (tasks : List Task) (step : LineStep) (claim : String) :
    agentBusy { (forgetRunningAgent q t.id).s with tasks } t step claim = agentBusy { q.s with tasks } t step claim := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq q t.id
  have hany : ∀ c : AgentOccupant → Bool, (∀ a, a.task = t.id → c a = false) → ra.any c = q.s.runningAgents.any c :=
    fun c hc => by
      have := forgetRunningAgent_any q t.id c hc
      rw [hr] at this
      exact this
  rw [hr]
  exact agentBusy_runningAgents { q.s with tasks } t step claim ra hany

/-! ## Moves on a plan that does not attest -/

theorem with_wait_self {T : Task} (h : T.wait = "") : { T with wait := "" } = T := by
  cases T
  simp_all

theorem passAttested_off {st : Stepping} {ti : Nat} (h : st.s.attests = false) :
    passAttested st ti =
      (false, { st with s.tasks := st.s.tasks.set ti { st.s.tasks.getD ti default with wait := "" } }) := by
  unfold passAttested
  simp only [h, Bool.false_and, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, putTask]
  by_cases hw : ((st.s.tasks.getD ti default).wait != "") = true
  · simp only [hw, ↓reduceIte]
    rfl
  · have hw' : (st.s.tasks.getD ti default).wait = "" := by simpa using hw
    simp only [hw, Bool.false_eq_true, ↓reduceIte, with_wait_self hw', set_getD_self]
    obtain ⟨⟨⟩, _, _⟩ := st
    simp_all

theorem getD_set_self_proof {α : Type} [Inhabited α] {l : List α} {i : Nat} {a : α} (h : i < l.length) :
    (l.set i a).getD i default = a := by
  simp [List.getD_eq_getElem?_getD, h]

/-- The run a move on ends: passed, unless the caller named its result. -/
def workedEnd (w : StepRecord) : StepRecord :=
  if (w.result == "") = true then { w with result := ResultPassed } else w

theorem workedEnd_failed (w : StepRecord) : workedEnd { w with result := ResultFailed } = { w with result := ResultFailed } := by
  simp [workedEnd, ResultFailed]

theorem worked_result (s : State) (t : Core.Time) (r : Report) : (worked s t r).result = "" := by
  unfold worked endingOf
  simp only [Id.run]
  split <;> rfl

/-- The run a valid report's move on ends is passed: `worked` names no result. -/
theorem workedEnd_worked (s : State) (t : Core.Time) (r : Report) :
    workedEnd (worked s t r) = { worked s t r with result := ResultPassed } := by
  simp [workedEnd, worked_result]

/-- A move on leaves the task's place (`Leaves`), then ends the task or enters the next step. -/
theorem moveOn_off {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : st.s.attests = false) (hi : ti < st.s.tasks.length) :
    let T := { st.s.tasks.getD ti default with wait := "" }
    let e : Effect := { (default : Effect) with kind := EffectEndStep, step := workedEnd w }
    let L := Leaves { st with s.tasks := st.s.tasks.set ti T } T.id T.«at»
    moveOn st ti c n w =
      if T.«at» + 1 > Int64.ofNat T.line.length then
        (emit (tellEnded { forgetRunningAgent L T.id with
          s.tasks := st.s.tasks.set ti { T with state := TaskDone } } n) e).2
      else
        let T' := { T with «at» := T.«at» + 1 }
        (emit (enter { L with s.tasks := st.s.tasks.set ti T' } T' false c "" n) e).2 := by
  intro T e L
  dsimp only [L]
  unfold moveOn
  rw [passAttested_off h]
  simp only [Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure, putTask, getD_set_self_proof hi,
    mootOwed_leaves, forgetRunningAgent_tasks, Leaves_tasks, Leaves_attests, List.set_set, doneState, h,
    Bool.false_and]
  dsimp only [T, e, workedEnd]
  split <;> rfl


theorem enter_eq (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (fresh : Bool := false) :
    enter st t mb c reason n fresh =
      let F := clearSignOff (forgetRunningAgent st t.id) t
      let H := (holdsStart F t mb c n reason).2
      if (holdsStart F t mb c n reason).1 = true then rememberHeldRetroAgent H t.id
      else enterRest H (H.s.tasks.getD (taskIndex H.s.tasks t.id).1 default) mb c reason n fresh := by
  unfold enter enterRest
  dsimp only
  rcases holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c n reason with ⟨b, st'⟩
  cases b <;> rfl

theorem holdsStart_retro {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti) (hr : (retroHoldOf st.s t).2 = true) :
    holdsStart st t mb c n reason =
      (true, holdRetro st ti { t with retroHeldMovedBack := mb } (retroHoldOf st.s t).1 n) := by
  unfold holdsStart
  simp only [hti, hr, ↓reduceIte, Id.run_pure]

theorem holdsStart_children {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    {ti : Nat} (hti : (taskIndex st.s.tasks t.id).1 = ti) (hr : (retroHoldOf st.s t).2 = false)
    (hc : childrenHold st t n.phase = true) :
    holdsStart st t mb c n reason = (true, awaitChildren st ti t mb c n reason) := by
  unfold holdsStart
  simp only [hti, hr, hc, Bool.false_eq_true, ↓reduceIte, Id.run_pure]

theorem holdsStart_none {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti) (hr : (retroHoldOf st.s t).2 = false)
    (hc : childrenHold st t n.phase = false) :
    holdsStart st t mb c n reason =
      (false, if ((heldBefore t).2 && t.retroHeldTold != []) = true then
        { st with s.tasks := st.s.tasks.set ti { t with retroHeldTold := [] } } else st) := by
  unfold holdsStart
  simp only [hti, hr, hc, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, putTask]
  split <;> rfl

theorem tellEnded_eq (st : Stepping) {n : Notice} (hk : n.kind ≠ "") :
    tellEnded st n = (emit st (noticeOf n)).2 := by
  unfold tellEnded
  simp only [bne_iff_ne, ne_eq, hk, not_false_eq_true, ↓reduceIte]
  rfl

theorem tellEnded_spec (st : Stepping) (n : Notice) :
    tellEnded st n =
      { st with s.lastEffect := afterTold n st.s.lastEffect, effects := st.effects ++ toldAt n (st.s.lastEffect + 1) } := by
  unfold tellEnded afterTold toldAt
  by_cases hk : n.kind = ""
  · simp [hk]
  · simp only [bne_iff_ne, ne_eq, hk, not_false_eq_true, ↓reduceIte, emit_eq]
    rfl

theorem enterRest_accepting (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (ha : ((stepAt t t.«at»).1.phase == Accepting) = true) :
    enterRest st t mb c reason n fresh =
      tellEnded { st with s.runs := putRun st.s.runs { (default : Run) with
        task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := claimOf st.s t t.«at» } } n := by
  unfold enterRest
  simp only [ha, ↓reduceIte, Id.run_pure, Id.run_bind]

/-- A busy agent: the entered row written and the old entry withdrawn, then the start held for the agent. -/
theorem enterRest_busy (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (ha : ((stepAt t t.«at»).1.phase == Accepting) = false)
    (hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at») = true) :
    let step := (stepAt t t.«at»).1
    let er := enteredRow st.s t step
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterRest st t mb c reason n fresh =
      tellEnded (waitAgent
        { s := { st.s with
            rows := if er.2 = true then putRow st.s.rows er.1 else st.s.rows,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } t step
        { (default : Owe) with claim := claimOf st.s t t.«at», movedBack := mb, report := c, reason, fresh }
        st.«at») n := by
  intro step er m
  unfold enterRest
  simp only [ha, hb, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind]
  rcases her : enteredRow st.s t (stepAt t t.«at»).1 with ⟨row, kept⟩
  have her' : er = (row, kept) := her
  simp only [her']
  cases kept <;> simp only [Bool.false_eq_true, ↓reduceIte, mootOwed_eq] <;> rfl

/-- A free agent: the ready entry, then what the entry of a merge does (`afterEntry`). -/
theorem enterRest_ready (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (ha : ((stepAt t t.«at»).1.phase == Accepting) = false)
    (hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at») = false) :
    let step := (stepAt t t.«at»).1
    let (prepared, ready) := if step.phase == Merging then
      prepareDeferredApprovalRerun st (taskIndex st.s.tasks t.id).1 t else (t, st)
    enterRest st t mb c reason n fresh =
      afterEntry (enterReady ready prepared step (claimOf st.s t t.«at») mb c reason n false default fresh)
        prepared step := by
  unfold enterRest
  simp only [ha, hb, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind]

/-- `waitAgent` withdraws the task's held starts, then holds its start: `await_agent`, the task waiting for its
agent, and the start's `open`. The waits it leaves are named by the call itself, so the equation rewrites. -/
theorem waitAgent_eq (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    let ms := startWithdrawals q.s.issue q.s.generation t.id Core.EntrySuperseded q.s.lastEffect q.s.agentWaiters
    let L := q.s.lastEffect + Int64.ofNat ms.length
    let a := agentOfStep step start.claim
    let w : AgentWaiter := { (default : AgentWaiter) with task := t.id, place := t.«at», role := step.role }
    waitAgent q t step start since =
      { s := { q.s with
          agentWaiters := (waitAgent q t step start since).s.agentWaiters,
          tasks := putTask q.s.tasks (taskIndex q.s.tasks t.id).1 { t with wait := WaitAgent },
          lastEffect := L + 1 + 1 },
        effects := q.effects ++ ms ++
          [{ (default : Effect) with
              id := L + 1, kind := EffectAwaitAgent
              owe := { (default : Owe) with
                claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
                movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
                fresh := start.fresh }
              agentWait := { generation := q.s.generation, since, agent := a.planned, claimAgent := a.claim } },
           { (default : Effect) with
              id := L + 1 + 1, kind := EffectOpen
              «open» := { kind := "start", subject := agentWaitSubject q.s.issue w, episode := L + 1,
                          owner := q.s.owner, workLimit := Core.StartBound, «until» := 0 } }],
        «at» := q.«at» } := by
  intro ms L a w
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, mootAgentTask_spec, emit_eq, List.append_assoc, List.cons_append,
    List.nil_append]
  rfl

/-- The waits `waitAgent` leaves: the task's own withdrawn, and its start's wait put in FIFO order. -/
theorem waitAgent_agentWaiters (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    let ms := startWithdrawals q.s.issue q.s.generation t.id Core.EntrySuperseded q.s.lastEffect q.s.agentWaiters
    let a := agentOfStep step start.claim
    (waitAgent q t step start since).s.agentWaiters = put (q.s.agentWaiters.filter (·.task != t.id))
      { generation := q.s.generation, task := t.id, place := t.«at», role := step.role, claim := start.claim,
        agent := a.planned, claimAgent := a.claim, since, episode := q.s.lastEffect + Int64.ofNat ms.length + 1,
        childrenHeld := false,
        start := { (default : Owe) with
          claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
          fresh := start.fresh } }
      fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) := by
  intro ms a
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, mootAgentTask_spec, emit_eq]
  rfl

/-- `rememberRunningAgent` changes only the running agents, named by the call itself, so the equation rewrites. -/
theorem rememberRunningAgent_spec (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    rememberRunningAgent q t step claim =
      { q with s.runningAgents := (rememberRunningAgent q t step claim).s.runningAgents } := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q t step claim
  rw [h]

/-- `forgetRunningAgent` changes only the running agents, named by the call itself, so the equation rewrites. -/
theorem forgetRunningAgent_spec (q : Stepping) (task : String) :
    forgetRunningAgent q task = { q with s.runningAgents := (forgetRunningAgent q task).s.runningAgents } := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq q task
  rw [h]

theorem mootOwed_pr (st : Stepping) (m : Owed → Bool) (w : Core.Withdrawal) :
    (mootOwed st m w).s.pullRequest = st.s.pullRequest := by
  rw [mootOwed_eq]

theorem takesMergeAtMove_mootOwed (st : Stepping) (m : Owed → Bool) (w : Core.Withdrawal) (t : Task) :
    takesMergeAtMove (mootOwed st m w).s t = takesMergeAtMove st.s t := by
  rw [mootOwed_eq]
  rfl

theorem takesMergeAtMove_rows (s : State) (rows : List Row) (t : Task) :
    takesMergeAtMove { s with rows } t = takesMergeAtMove s t := rfl

theorem tellEnded_pr (st : Stepping) (n : Notice) : (tellEnded st n).s.pullRequest = st.s.pullRequest := by
  unfold tellEnded
  split <;> rfl

theorem takeMerge_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    takeMerge st t step claim n =
      (emit (tellEnded { st with
          s.mergerOwed := (entryRun st.s.runs t.id t.«at» step.role).2 &&
            (entryRun st.s.runs t.id t.«at» step.role).1.given,
          s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying } } n)
        { (default : Effect) with
          kind := EffectTakeMerge
          step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role, claim }
          merge := { repo := t.pullRepo, number := t.pullNumber } }).2 := by
  unfold takeMerge
  simp only [Id.run_pure, Id.run_bind, tellEnded_spec]


theorem rememberRunningAgent_pr (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q t step claim).s.pullRequest = q.s.pullRequest := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q t step claim
  rw [h]

theorem enteredRow_mootAgentTask (st : Stepping) (t : Task) (step : LineStep) (by_ : Core.Withdrawal) :
    enteredRow (mootAgentTask st t.id by_).s t step = enteredRow st.s t step := by
  simp only [mootAgentTask_spec]
  rfl

theorem takesMergeAtMove_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) (t : Task) :
    takesMergeAtMove (mootAgentTask st task by_).s t = takesMergeAtMove st.s t := by
  simp only [mootAgentTask_spec, takesMergeAtMove]

theorem mootAgentTask_pr (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.pullRequest = st.s.pullRequest := by
  simp only [mootAgentTask_spec]

/-! LEGION 2026-12-18 16:27Z (decision (b)): an entry at a merge takes a merge already made only once its task owes no
rerun (`takesMergeNow`). The lemmas about `takesMergeAtMove` above stay; these read the entry's own test. -/

theorem takesMergeNow_mootOwed (st : Stepping) (m : Owed → Bool) (w : Core.Withdrawal) (t : Task) :
    takesMergeNow (mootOwed st m w).s t = takesMergeNow st.s t := by
  unfold takesMergeNow
  rw [takesMergeAtMove_mootOwed]

theorem takesMergeNow_rows (s : State) (rows : List Row) (t : Task) :
    takesMergeNow { s with rows } t = takesMergeNow s t := rfl

theorem takesMergeNow_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) (t : Task) :
    takesMergeNow (mootAgentTask st task by_).s t = takesMergeNow st.s t := by
  unfold takesMergeNow
  rw [takesMergeAtMove_mootAgentTask]

/-- The entry reads its task's reruns, which a held start's told record reset keeps. -/
theorem takesMergeNow_waiting (s : State) (T : Task) (p : Prop) [Decidable p] :
    takesMergeNow s (if p then { T with retroHeldTold := [] } else T) = takesMergeNow s T := by
  split <;> rfl

/-- A ready entry at a merge the issue may take: the task's held starts and old entry withdrawn, then the merge
taken. -/
theorem enterReady_take (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (ht : (step.phase == Merging && takesMergeNow st.s t) = true) :
    let ms := startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters
    let L0 := st.s.lastEffect + Int64.ofNat ms.length
    let er := enteredRow st.s t step
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n false default fresh =
      takeMerge
        { s := { st.s with
            agentWaiters := st.s.agentWaiters.filter (·.task != t.id),
            rows := if er.2 = true then putRow st.s.rows er.1 else st.s.rows,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter L0 (st.s.owed.filter m) },
          effects := st.effects ++ ms ++ emitted (mootOf st.s.issue Core.EntrySuperseded) L0 (st.s.owed.filter m),
          «at» := st.«at» } t step claim n := by
  intro ms L0 er m
  unfold enterReady
  simp only [Bool.not_false, ↓reduceIte, Id.run_pure, Id.run_bind, enteredRow_mootAgentTask]
  rcases her : enteredRow st.s t step with ⟨row, kept⟩
  have her' : er = (row, kept) := her
  simp only [her']
  cases kept <;>
    simp only [takesMergeNow_mootOwed, takesMergeNow_rows, takesMergeNow_mootAgentTask, ht, ↓reduceIte,
      Id.run_pure, Id.run_bind] <;>
    simp only [mootOwed_eq, mootAgentTask_spec, List.append_assoc] <;> rfl

/-- A ready entry at a merge already in the issue's base: the task's held starts and old entry withdrawn, the phase
told. -/
theorem enterReady_mergedBase (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (ht : (step.phase == Merging && takesMergeNow st.s t) = false)
    (hmb : (step.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = true) :
    let ms := startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters
    let L0 := st.s.lastEffect + Int64.ofNat ms.length
    let er := enteredRow st.s t step
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n false default fresh =
      tellEnded
        { s := { st.s with
            agentWaiters := st.s.agentWaiters.filter (·.task != t.id),
            rows := if er.2 = true then putRow st.s.rows er.1 else st.s.rows,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter L0 (st.s.owed.filter m) },
          effects := st.effects ++ ms ++ emitted (mootOf st.s.issue Core.EntrySuperseded) L0 (st.s.owed.filter m),
          «at» := st.«at» } n := by
  intro ms L0 er m
  unfold enterReady
  simp only [Bool.not_false, ↓reduceIte, Id.run_pure, Id.run_bind, enteredRow_mootAgentTask]
  rcases her : enteredRow st.s t step with ⟨row, kept⟩
  have her' : er = (row, kept) := her
  simp only [her']
  cases kept <;>
    simp only [takesMergeNow_mootOwed, takesMergeNow_rows, takesMergeNow_mootAgentTask, ht,
      Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [mootOwed_pr, mootAgentTask_pr, hmb, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [mootOwed_eq, mootAgentTask_spec, List.append_assoc] <;> rfl

/-- A ready entry at any other step: the task's held starts and old entry withdrawn and the new one owed, and where
the issue's pull request merged outside its base, the close's hold told. -/
theorem enterReady_owe (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (ht : (step.phase == Merging && takesMergeNow st.s t) = false)
    (hmb : (step.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = false) :
    let ms := startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters
    let L0 := st.s.lastEffect + Int64.ofNat ms.length
    let er := enteredRow st.s t step
    let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    let L := lastAfter L0 (st.s.owed.filter m)
    let o : Owe := { (default : Owe) with
      claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
      report := c, reason, fresh }
    let f := tellEnded (rememberRunningAgent
        { s := { st.s with
            agentWaiters := st.s.agentWaiters.filter (·.task != t.id),
            rows := if er.2 = true then putRow st.s.rows er.1 else st.s.rows,
            runs := putRun st.s.runs { (default : Run) with
              task := t.id, place := t.«at», role := step.role, claim, entry, movedBack := mb, given := true },
            linked := if (step.role == Reviewer) = true then withoutLinkedDecisions st.s.linked else st.s.linked,
            owed := st.s.owed.filter (fun o => !m o) ++
              [{ effect := L + 1, claim, task := t.id, place := t.«at», role := step.role, entry }],
            lastEffect := L + 1 + 1 },
          effects := st.effects ++ ms ++ emitted (mootOf st.s.issue Core.EntrySuperseded) L0 (st.s.owed.filter m) ++
            owedEffects st.s EffectOweTask (L + 1) o,
          «at» := st.«at» } t step claim) n
    enterReady st t step claim mb c reason n false default fresh =
      if (step.phase == Merging && onMainByOwnPullRequest t) = true then
        (emit f { (default : Effect) with
          kind := EffectTellCloseHolds
          merge := { repo := t.pullRepo, number := t.pullNumber } }).2
      else f := by
  intro ms L0 er entry m L o f
  unfold enterReady
  simp only [Bool.not_false, ↓reduceIte, Id.run_pure, Id.run_bind, enteredRow_mootAgentTask]
  rcases her : enteredRow st.s t step with ⟨row, kept⟩
  simp only [f, o, L, m, entry, er, her]
  cases kept <;> cases hrv : (step.role == Reviewer) <;>
    simp only [takesMergeNow_mootOwed, takesMergeNow_rows, takesMergeNow_mootAgentTask, ht,
      Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [mootOwed_pr, mootAgentTask_pr, hmb, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [hrv, Bool.false_eq_true, ↓reduceIte, tellEnded_pr, rememberRunningAgent_pr, mootOwed_eq, owe_eq,
      mootAgentTask_spec, List.append_assoc] <;>
    split <;> rfl

/-- A held start's ready entry at a merge the issue may take: the reviewer's decision no person made cleared, the old
entry withdrawn, then the merge taken. -/
theorem enterReady_agent_take (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (failed : FailedInput) (ht : (step.phase == Merging && takesMergeNow st.s t) = true) :
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n true failed fresh =
      takeMerge
        { s := { st.s with
            rows := agentRows st.s.rows t step,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } t step claim n := by
  intro m
  unfold enterReady agentRows
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind]
  rcases hrow : rowOf st.s.rows t.id t.«at» step.role with ⟨row, stands⟩
  cases hrv : (step.role == Reviewer) <;> cases stands <;> cases hp : row.decision.person <;>
    cases hq : (row.decision.state != "") <;>
    simp only [hrv, hp, hq, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, Bool.not_true,
      Bool.not_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [takesMergeNow_mootOwed, takesMergeNow_rows, ht, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [mootOwed_eq] <;> rfl

/-- A held start's ready entry at a merge already in the issue's base: the reviewer's decision no person made
cleared, the old entry withdrawn, the phase told. -/
theorem enterReady_agent_mergedBase (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (n : Notice) (failed : FailedInput)
    (ht : (step.phase == Merging && takesMergeNow st.s t) = false)
    (hmb : (step.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = true) :
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n true failed fresh =
      tellEnded
        { s := { st.s with
            rows := agentRows st.s.rows t step,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } n := by
  intro m
  unfold enterReady agentRows
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind]
  rcases hrow : rowOf st.s.rows t.id t.«at» step.role with ⟨row, stands⟩
  cases hrv : (step.role == Reviewer) <;> cases stands <;> cases hp : row.decision.person <;>
    cases hq : (row.decision.state != "") <;>
    simp only [hrv, hp, hq, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, Bool.not_true,
      Bool.not_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [takesMergeNow_mootOwed, takesMergeNow_rows, ht, Bool.false_eq_true, ↓reduceIte, Id.run_pure,
      Id.run_bind] <;>
    simp only [mootOwed_pr, hmb, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [mootOwed_eq] <;> rfl

/-- A held start's ready entry at any other step: the reviewer's decision no person made cleared, the old entry
withdrawn and the task owed from the wait, and where the issue's pull request merged outside its base, the close's
hold told. -/
theorem enterReady_agent_owe (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (failed : FailedInput) {fresh : Bool}
    (ht : (step.phase == Merging && takesMergeNow st.s t) = false)
    (hmb : (step.phase == Merging && t.pullState == PullRequestMerged &&
      t.pullMergedIntoIssueBase) = false) :
    let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    let L := lastAfter st.s.lastEffect (st.s.owed.filter m)
    let o : Owe := { (default : Owe) with
      claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
      report := c, reason, failed, fromAgentWait := true, fresh }
    let f := tellEnded (rememberRunningAgent
        { s := { st.s with
            rows := agentRows st.s.rows t step,
            runs := putRun st.s.runs { (default : Run) with
              task := t.id, place := t.«at», role := step.role, claim, entry, movedBack := mb, given := true },
            linked := if (step.role == Reviewer) = true then withoutLinkedDecisions st.s.linked else st.s.linked,
            owed := st.s.owed.filter (fun o => !m o) ++
              [{ effect := L + 1, claim, task := t.id, place := t.«at», role := step.role, entry }],
            lastEffect := L + 1 + 1 },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter m) ++
            owedEffects st.s EffectOweTask (L + 1) o,
          «at» := st.«at» } t step claim) n
    enterReady st t step claim mb c reason n true failed fresh =
      if (step.phase == Merging && onMainByOwnPullRequest t) = true then
        (emit f { (default : Effect) with
          kind := EffectTellCloseHolds
          merge := { repo := t.pullRepo, number := t.pullNumber } }).2
      else f := by
  intro entry m L o f
  simp only [f, o, L, m, entry]
  unfold enterReady agentRows
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind]
  rcases hrow : rowOf st.s.rows t.id t.«at» step.role with ⟨row, stands⟩
  cases hrv : (step.role == Reviewer) <;> cases stands <;> cases hp : row.decision.person <;>
    cases hq : (row.decision.state != "") <;>
    simp only [hrv, hp, hq, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, Bool.not_true,
      Bool.not_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [takesMergeNow_mootOwed, takesMergeNow_rows, ht, Bool.false_eq_true, ↓reduceIte, Id.run_pure,
      Id.run_bind] <;>
    simp only [mootOwed_pr, hmb, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind] <;>
    simp only [tellEnded_pr, rememberRunningAgent_pr, mootOwed_eq, owe_eq, List.append_assoc] <;>
    split <;> rfl

theorem holdRetro_eq (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    let fresh := !t.retroHeldTold.contains hold.code
    let t' := { t with
      state := TaskHeldForChildren,
      retroHeldTold := if fresh = true then sortStrings (t.retroHeldTold ++ [hold.code]) else t.retroHeldTold }
    let st1 := tellEnded { st with s.tasks := st.s.tasks.set ti t' } n
    holdRetro st ti t hold n =
      if fresh = true then (emit st1 (retroHeldOf st.s t' hold)).2 else st1 := by
  dsimp only
  unfold holdRetro
  simp only [Id.run_pure, Id.run_bind, putTask, tellEnded_spec]
  cases hf : (!t.retroHeldTold.contains hold.code) <;> simp only [hf, Bool.false_eq_true, ↓reduceIte] <;> rfl

theorem runs_beforeWait (runs : List Run) :
    (if runs.any (fun run => !run.beforeWait) = true then runs.map ({ · with beforeWait := true }) else runs) =
      runs.map ({ · with beforeWait := true }) := by
  split
  · rfl
  · rename_i h
    simp only [List.any_eq_true, Bool.not_eq_true', not_exists, not_and, Bool.not_eq_false] at h
    conv => lhs; rw [← List.map_id runs]
    apply List.map_congr_left
    intro run hrun
    have := h run hrun
    cases run
    simp_all

theorem awaitChildren_eq (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    {reason : String} :
    let held := { t with state := TaskAwaitingChildren }
    let step := (stepAt t t.«at»).1
    let cause := heldCause n.phase n.role mb n.why
    ∃ cs, awaitChildren st ti t mb c n reason =
      { s := { st.s with
          tasks := st.s.tasks.set ti held,
          childrenWait := {
            owner := t.id, start := step.phase,
            reason := childrenWaitReason st.s.issue cause st.s.openChildren, since := st.«at», children := cs },
          childrenWaitedAt := st.«at»,
          runs := st.s.runs.map ({ · with beforeWait := true }),
          lastEffect := st.s.lastEffect + 1 + 1 },
        effects := st.effects ++
          [{ (default : Effect) with
              id := st.s.lastEffect + 1, kind := EffectAwaitChildren,
              owe := { (default : Owe) with
                claim := claimOf st.s held held.«at», role := step.role, task := t.id, place := t.«at»,
                phase := step.phase, movedBack := mb, report := c, reason },
              notice := { (default : Notice) with why := cause } },
            { noticeOf { (default : Notice) with
                to := st.s.owner, kind := NoticeAwaitingChildren, task := t.id, place := t.«at», role := Architect,
                phase := n.phase, summary := c.summary, verdict := c.verdict,
                why := awaitingChildrenWords st.s.issue held cause st.s.openChildren } with
              id := st.s.lastEffect + 1 + 1 }],
        «at» := st.«at» } := by
  dsimp only
  unfold awaitChildren
  simp only [Id.run_pure, Id.run_bind, putTask, emit_eq, List.append_assoc, List.cons_append, List.nil_append]
  by_cases ha : (st.s.runs.any fun run => !run.beforeWait) = true
  · simp only [ha, ↓reduceIte]
    exact ⟨_, rfl⟩
  · have hm : st.s.runs.map ({ · with beforeWait := true }) = st.s.runs := by
      have := runs_beforeWait st.s.runs
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this
      exact this.symm
    simp only [ha, Bool.false_eq_true, ↓reduceIte, hm]
    exact ⟨_, rfl⟩

/-! ## An entry keeps the event's time -/

theorem forgetRunningAgent_at (q : Stepping) (task : String) : (forgetRunningAgent q task).«at» = q.«at» := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq q task
  rw [h]

theorem rememberRunningAgent_at (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q t step claim).«at» = q.«at» := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q t step claim
  rw [h]

theorem rememberHeldRetroAgent_at (q : Stepping) (task : String) : (rememberHeldRetroAgent q task).«at» = q.«at» := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq q task
  rw [h]

theorem holdsStart_at (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String} :
    (holdsStart st t mb c n reason).2.«at» = st.«at» := by
  rcases hr : (retroHoldOf st.s t).2 with _ | _
  · rcases hc : childrenHold st t n.phase with _ | _
    · rw [holdsStart_none rfl hr hc]
      split <;> rfl
    · rw [holdsStart_children rfl hr hc]
      obtain ⟨cs, h⟩ := awaitChildren_eq st (taskIndex st.s.tasks t.id).1 t mb c n (reason := reason)
      rw [h]
  · rw [holdsStart_retro rfl hr, holdRetro_eq]
    dsimp only
    split <;> simp only [emit_eq, tellEnded_spec]

theorem enterReady_at (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) : (enterReady st t step claim mb c reason n false default).«at» = st.«at» := by
  cases ht : (step.phase == Merging && takesMergeNow st.s t)
  · cases hmb : (step.phase == Merging && t.pullState == PullRequestMerged &&
        t.pullMergedIntoIssueBase)
    · rw [enterReady_owe st t step claim mb c reason n ht hmb]
      dsimp only
      split <;> simp only [emit_eq, tellEnded_spec, rememberRunningAgent_at]
    · rw [enterReady_mergedBase st t step claim mb c reason n ht hmb, tellEnded_spec]
  · rw [enterReady_take st t step claim mb c reason n ht, takeMerge_eq]
    simp only [emit_eq, tellEnded_spec]

theorem tellMerger_at (st : Stepping) (ti : Nat) : (tellMerger st ti).«at» = st.«at» := by
  unfold tellMerger
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals simp [emit_eq]

theorem holdRerun_at (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    (holdRerun st view step claim reason).«at» = st.«at» := by
  unfold holdRerun
  dsimp only
  rw [waitAgent_eq]
  dsimp only
  simp only [mootOwed_eq]
  split <;> rfl

theorem rerunStart_at (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    (rerunStart st view step claim reason).«at» = st.«at» := by
  unfold rerunStart
  split
  · exact holdRerun_at _ _ _ _ _
  · exact enterReady_at _ _ _ _ _ _ _ _

theorem oweRerun_at (st : Stepping) (ti : Nat) (why : String) : (oweRerun st ti why).«at» = st.«at» := by
  unfold oweRerun
  dsimp only
  split
  · rfl
  · split
    · exact (rerunStart_at _ _ _ _ _).trans (forgetRunningAgent_at _ _)
    · rfl

theorem afterEntry_at (st : Stepping) (t : Task) (step : LineStep) : (afterEntry st t step).«at» = st.«at» := by
  unfold afterEntry
  split
  · rw [tellMerger_at, oweRerun_at]
  · rfl

theorem enterRest_at (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enterRest st t mb c reason n).«at» = st.«at» := by
  by_cases ha : ((stepAt t t.«at»).1.phase == Accepting) = true
  · rw [enterRest_accepting _ _ _ _ _ _ ha, tellEnded_spec]
  · have ha' : ((stepAt t t.«at»).1.phase == Accepting) = false := by simpa using ha
    cases hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
    · rw [enterRest_ready _ _ _ _ _ _ ha' hb, afterEntry_at, enterReady_at]
    · rw [enterRest_busy _ _ _ _ _ _ ha' hb, tellEnded_spec, waitAgent_eq]

theorem enter_at (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enter st t mb c reason n).«at» = st.«at» := by
  rw [enter_eq]
  dsimp only
  split
  · rw [rememberHeldRetroAgent_at, holdsStart_at, clearSignOff_at, forgetRunningAgent_at]
  · rw [enterRest_at, holdsStart_at, clearSignOff_at, forgetRunningAgent_at]

/-- Go's `for e in es do st = emit(st, e)`. -/
def emitAll (st : Stepping) (es : List Effect) : Stepping := es.foldl (fun st e => (emit st e).2) st

theorem forIn_emit (st : Stepping) (es : List Effect) :
    (forIn es st fun e r => (pure (ForInStep.yield (emit r e).2) : Id (ForInStep Stepping))) = emitAll st es := by
  induction es generalizing st with
  | nil => rfl
  | cons e es ih => simp only [List.forIn_cons, emitAll, List.foldl_cons]; exact ih _

theorem emitAll_eq (st : Stepping) (es : List Effect) :
    (∃ L, (emitAll st es).s = { st.s with lastEffect := L }) ∧
    (emitAll st es).effects.map unId = st.effects.map unId ++ es.map unId ∧ (emitAll st es).«at» = st.«at» := by
  induction es generalizing st with
  | nil => exact ⟨⟨st.s.lastEffect, rfl⟩, by simp [emitAll], rfl⟩
  | cons e es ih =>
    obtain ⟨⟨L, h1⟩, h2, h3⟩ := ih (emit st e).2
    simp only [emitAll, List.foldl_cons] at h1 h2 h3 ⊢
    refine ⟨⟨L, ?_⟩, ?_, h3⟩
    · rw [h1]
      rfl
    · rw [h2]
      simp [emit_eq, unId]

theorem returnAttested_off {st : Stepping} {ti : Nat} {c : Handoff} (h : st.s.attests = false) :
    returnAttested st ti c = (false, st) := by
  unfold returnAttested
  simp only [h, Bool.not_false, Bool.true_or, ↓reduceIte, Id.run_pure]

theorem returnTarget_wait (t : Task) (w : String) : returnTarget { t with wait := w } = returnTarget t :=
  returnTarget_congr rfl rfl

theorem stepAt_wait (t : Task) (w : String) (p : Int64) : stepAt { t with wait := w } p = stepAt t p := rfl

theorem failedInputs_nil {s : State} {t : Task} {p e : Int64} (h : attestedInputs s t p = []) :
    failedInputs s t p e = [] := by
  unfold failedInputs
  simp [h]

theorem returnPlace_eq (t : Task) (rt : Int64) : returnPlace t rt = targetOf t rt := by
  unfold returnPlace targetOf
  by_cases hp : rt > 0
  · simp [hp]
  · by_cases hr : returnTarget t = 0 <;> simp [hp, hr]

theorem LeavesFor_tasks (B : Stepping) (T : Task) (d : Int64) : (LeavesFor B T d).s.tasks = B.s.tasks := by
  unfold LeavesFor; split <;> rfl

/-- A fail whose inputs return nothing returns the task, its wait cleared and running (Go 3b377c07), to its place
(doc.go "To return"), from the stepping it leaves its place in (`LeavesFor`). Restated for Go 3b377c07 (old form: `T₂`
without `state := TaskRunning`). -/
theorem returnWork_back {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : returnAttested st ti c = (false, st))
    (h0 : targetOf (st.s.tasks.getD ti default) rt ≠ 0) :
    let T := st.s.tasks.getD ti default
    let n' := targetOf T rt
    let T₂ := { T with wait := "", state := TaskRunning, «at» := n', pass := T.pass + 1 }
    returnWork st ti rt c reason n w =
      (emit (enter { LeavesFor st T n' with s.tasks := st.s.tasks.set ti T₂ } T₂ true c reason n)
        (endStepOf { w with result := ResultFailed, returnedTo := n' })).2 := by
  dsimp only
  unfold returnWork
  rw [h]
  have h0' : (targetOf (st.s.tasks.getD ti default) rt == 0) = false := by simpa using h0
  simp only [Bool.false_eq_true, ↓reduceIte, putTask, returnPlace_eq, h0', leftFrom_leavesFor, LeavesFor_tasks] <;>
    rfl

theorem attestedInputs_off {s : State} (h : s.attests = false) (t : Task) (p : Int64) : attestedInputs s t p = [] := by
  simp [attestedInputs, h]

theorem approveAttestation_off {st : Stepping} {t : Task} {row : Row} (h : st.s.attests = false) :
    approveAttestation st t row = (true, st) := by
  unfold approveAttestation
  simp [attestedInputs_off h]

theorem rejectedAttestation_off {st : Stepping} {t : Task} {row : Row} (h : st.s.attests = false)
    (hm : onMain t = false) : rejectedAttestation st t row = (true, st) := by
  unfold rejectedAttestation
  simp [attestedInputs_off h, hm]

/-- On a plan that does not attest, the review round of a task whose own pull request merged to main returns nothing
(LEGION 2026-12-17 22:52Z). -/
theorem rejectedAttestation_merged {st : Stepping} {t : Task} {row : Row} (hm : onMain t = true) :
    rejectedAttestation st t row = (false, st) := by
  unfold rejectedAttestation
  simp [hm]

/-- A round settled at the reviewer's completion opens the round (`roundOpens`). -/
theorem roundOpens_completion (st : Stepping) (ti : Nat) :
    roundOpens st ti byCompletion = openRound st ti := by
  simp [roundOpens]

theorem settleRound_rejected {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : st.s.attests = false)
    (hm : onMain (st.s.tasks.getD ti default) = false)
    (hrr : reviewRerun (st.s.tasks.getD ti default) = false)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row by_ at' c n w =
      returnWork st ti 0 c (reviewRound st.s (st.s.tasks.getD ti default) row at').body n w := by
  unfold settleRound
  simp only [hr, hm, hrr, rejectedAttestation_off h hm, beq_self_eq_true, ↓reduceIte, Bool.not_true,
    Bool.false_eq_true, Id.run_pure, Id.run_bind]

/-- R6 (N4, LEGION 2026-12-17 23:05Z, confirmed 2026-12-18 07:39Z; the on-main fact of 00:51Z and 03:00Z): at the
reviewer's completion the rejected review round of a task whose work is on main and that runs no review step again at
its merge tells the reviewer once that the failure is main's (`tellRejection`), and the task moves on: its step
passes. -/
theorem settleRound_mergedRejected {st : Stepping} {ti : Nat} {row : Row} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hm : onMain (st.s.tasks.getD ti default) = true)
    (hrr : reviewRerun (st.s.tasks.getD ti default) = false)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row byCompletion at' c n w =
      moveOn (tellRejection st (st.s.tasks.getD ti default) row
        (reviewRound st.s (st.s.tasks.getD ti default) row at').other byCompletion) ti c n w := by
  unfold settleRound
  simp only [hr, hm, hrr, beq_self_eq_true, ↓reduceIte, Bool.false_eq_true, Id.run_pure, Id.run_bind,
    bne_self_eq_false]

/-- 8594292a (Go `review.go:411-420` at ee7c1f79): outside the reviewer's completion the rejected review round of a
task whose work is on main tells the reviewer once (`tellRejection`) and moves nothing, as main's engine applied no
such rejection. -/
theorem settleRound_mergedRejected_outside {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hm : onMain (st.s.tasks.getD ti default) = true)
    (hby : by_ ≠ byCompletion)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row by_ at' c n w =
      tellRejection st (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at').other
        by_ := by
  have hb : (by_ != byCompletion) = true := bne_iff_ne.mpr hby
  unfold settleRound
  simp only [hr, hm, hb, beq_self_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind]

/-- R5 with R6 at a rerun (LEGION 2026-12-18 15:32Z): at the reviewer's completion the rejected round of a review step
that runs again at the merge, on work already on main, tells the reviewer once that the failure is main's and passes
that run (`rerunPassed`). -/
theorem settleRound_rerunMergedRejected {st : Stepping} {ti : Nat} {row : Row} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hm : onMain (st.s.tasks.getD ti default) = true)
    (hrr : reviewRerun (st.s.tasks.getD ti default) = true)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row byCompletion at' c n w =
      rerunPassed (tellRejection st (st.s.tasks.getD ti default) row
        (reviewRound st.s (st.s.tasks.getD ti default) row at').other byCompletion) ti
        (rolePlace (st.s.tasks.getD ti default) Reviewer) w := by
  unfold settleRound
  simp only [hr, hm, hrr, beq_self_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, bne_self_eq_false,
    Bool.false_eq_true]

/-- R5 at a rerun (LEGION 2026-12-17 23:31Z, point 2): the approved round of a review step that runs again at the merge
passes that run (`rerunPassed`). -/
theorem settleRound_rerunApproved {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hrr : reviewRerun (st.s.tasks.getD ti default) = true)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundApproved) :
    settleRound st ti row by_ at' c n w = rerunPassed st ti (rolePlace (st.s.tasks.getD ti default) Reviewer) w := by
  unfold settleRound
  simp only [hr, hrr, beq_self_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, Bool.false_eq_true,
    show (RoundOutcome.roundApproved == RoundOutcome.roundRejected) = false from by decide]

/-- R5 at a rerun (LEGION 2026-12-17 23:31Z, point 2; Q2): the rejected round of a review step that runs again at the
merge, on work not on main: where the rejection of the inputs holds, the merge's reruns are left and the task returns;
else the reviewer is told and the round opens. -/
theorem settleRound_rerunRejected {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hm : onMain (st.s.tasks.getD ti default) = false)
    (hrr : reviewRerun (st.s.tasks.getD ti default) = true)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row by_ at' c n w =
      if (rejectedAttestation st (st.s.tasks.getD ti default) row).1 = true then
        returnWork (clearReruns (rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti) ti 0 c
          (reviewRound st.s (st.s.tasks.getD ti default) row at').body n w
      else roundOpens (tellRejection (rejectedAttestation st (st.s.tasks.getD ti default) row).2
        (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at').other by_) ti by_ := by
  unfold settleRound
  simp only [hr, hm, hrr, beq_self_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, Bool.false_eq_true]
  generalize rejectedAttestation st (st.s.tasks.getD ti default) row = p
  obtain ⟨b, st'⟩ := p
  cases b <;> rfl

theorem settleRound_approved {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : st.s.attests = false)
    (hrr : reviewRerun (st.s.tasks.getD ti default) = false)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundApproved) :
    settleRound st ti row by_ at' c n w = moveOn st ti c n w := by
  unfold settleRound
  simp only [hr, hrr, approveAttestation_off h, beq_self_eq_true, ↓reduceIte, Bool.not_true, Bool.false_eq_true,
    Id.run_pure, Id.run_bind, reduceCtorEq]
  rfl

/-- A task standing at its review step runs no review step again at its merge. -/
theorem reviewRerun_of_reviewing {T : Task} (h : standing T = Reviewing) : reviewRerun T = false := by
  unfold reviewRerun
  rw [h, show (Reviewing == Merging) = false from by decide, Bool.false_and]

namespace SettleAttest

/-! ## The rows of another task -/

theorem rowOf_filter (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = rowOf (rows.filter (·.task == id)) id p r
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : x.task = id
    · simp only [hx, beq_self_eq_true, ↓reduceIte, rowOf_cons, Bool.true_and]
      split
      · rfl
      · exact rowOf_filter id p r rows
    · have : (x.task == id) = false := by simpa using hx
      simp only [this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter id p r rows

theorem filter_set_of_false {α : Type} (p : α → Bool) {v : α} (hv : p v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i v).filter p = l.filter p
  | [], _, _ => rfl
  | a :: l, 0, h => by
    have ha : p a = false := h (by simp)
    simp [List.filter_cons, ha, hv]
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_of_false p hv l i fun hi => h (by simp; omega)]

theorem filter_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) :
    (putRow rows row).filter (·.task == id) = rows.filter (·.task == id) := by
  have hrow : (row.task == id) = false := by simpa using h
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hrow]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (fun x : Row => x.task == id) hrow rows i fun hi' => ?_
    have hk := (rowOrder_eq hc).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    simpa [hk] using hrow

theorem rowOf_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putRow rows row) id p r = rowOf rows id p r := by
  rw [rowOf_filter, filter_putRow_ne h, ← rowOf_filter]

theorem rowOf_filterKey (id : String) (p : Int64) (role : String) : ∀ rows : List Row,
    rowOf rows id p role =
      rowOf (rows.filter (fun x => x.task == id && x.place == p && x.role == role)) id p role
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : (x.task == id && x.place == p && x.role == role) = true
    · simp only [hx, ↓reduceIte, rowOf_cons]
    · have hx' : (x.task == id && x.place == p && x.role == role) = false := by simpa using hx
      simp only [hx', Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filterKey id p role rows

theorem filter_putRow_key {rows : List Row} {row : Row} {id : String} {p : Int64} {role : String}
    (h : (row.task == id && row.place == p && row.role == role) = false) :
    (putRow rows row).filter (fun x => x.task == id && x.place == p && x.role == role) =
      rows.filter (fun x => x.task == id && x.place == p && x.role == role) := by
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, h]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (fun x : Row => x.task == id && x.place == p && x.role == role) h rows i
      fun hi' => ?_
    have hk := rowOrder_eq hc
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    simpa [hk.1, hk.2.1, hk.2.2] using h

/-- A row put of another key leaves the row of a key `rowOf` finds. -/
theorem rowOf_putRow_key {rows : List Row} {row : Row} {id : String} {p : Int64} {role : String}
    (h : (row.task == id && row.place == p && row.role == role) = false) :
    rowOf (putRow rows row) id p role = rowOf rows id p role := by
  rw [rowOf_filterKey, filter_putRow_key h, ← rowOf_filterKey]

theorem enteredRow_task (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.task = t.id := by
  have hk := @rowOf_key s.rows t.id t.«at» step.role
  unfold enteredRow
  generalize rowOf s.rows t.id t.«at» step.role = p at hk
  obtain ⟨found, kept⟩ := p
  dsimp only at hk ⊢
  have hbind : ∀ (x : Id ReviewRead) (f : ReviewRead → Id (Row × Bool)), (x >>= f) = f x := fun _ _ => rfl
  cases kept
  all_goals
    simp only [Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure, hbind]
    repeat' split
    all_goals first | rfl | exact (hk rfl).1


/-- A map of the rows that keeps each row's key and leaves each row of task `id` as it is leaves the row of `id` that
`rowOf` finds. -/
theorem rowOf_map_fix (f : Row → Row) (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    {id : String} (hfix : ∀ r : Row, r.task = id → f r = r) (p : Int64) (role : String) :
    ∀ rows : List Row, rowOf (rows.map f) id p role = rowOf rows id p role
  | [] => rfl
  | x :: rows => by
    rw [List.map_cons, rowOf_cons, rowOf_cons]
    obtain ⟨h1, h2, h3⟩ := hkey x
    rw [h1, h2, h3, rowOf_map_fix f hkey hfix p role rows]
    split
    · rename_i hc
      have hx : x.task = id := by simp only [Bool.and_eq_true, beq_iff_eq] at hc; exact hc.1.1
      rw [hfix x hx]
    · rfl

theorem by_prop {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : Q → G) (hr : R → G) : G :=
  (Classical.em P).elim (fun p => hq (h1 p)) (fun p => hr (h2 p))

theorem by_bool {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : Q → G) (hr : R → G) :
    G := by
  cases b
  · exact hr (h2 rfl)
  · exact hq (h1 rfl)

theorem RowsOf.refl (id : String) (a : Stepping) : RowsOf id a a := fun _ _ => rfl

theorem RowsOf.trans {id : String} {a b c : Stepping} (h1 : RowsOf id a b) (h2 : RowsOf id b c) : RowsOf id a c :=
  fun p r => (h2 p r).trans (h1 p r)

theorem RowsOf.of_eq {id : String} {a b : Stepping} (h : b.s.rows = a.s.rows) : RowsOf id a b :=
  fun p r => by rw [h]

/-- A write of the tasks alone keeps the rows. -/
theorem RowsOf.with_tasks {id : String} {a b : Stepping} (h : RowsOf id a b) (ts : List Task) :
    RowsOf id a { b with s.tasks := ts } := h

theorem RowsOf.put {id : String} {a b : Stepping} {row : Row} (h : b.s.rows = putRow a.s.rows row)
    (hne : row.task ≠ id) : RowsOf id a b :=
  fun p r => by rw [h, rowOf_putRow_ne hne]
theorem rows_forget (st : Stepping) (task : String) : (forgetRunningAgent st task).s.rows = st.s.rows := by
  rw [forgetRunningAgent_spec]

theorem rows_tellEnded (st : Stepping) (n : Notice) : (tellEnded st n).s.rows = st.s.rows := by
  unfold tellEnded
  split <;> rfl

theorem rows_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.rows = st.s.rows := by
  rw [mootOwed_eq]

theorem rows_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.rows = st.s.rows := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq st task by_
  rw [h]


theorem rows_emit (st : Stepping) (f : Effect) : (emit st f).2.s.rows = st.s.rows := rfl

theorem rows_owe (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).s.rows = st.s.rows := rfl

theorem rows_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.rows = st.s.rows := by
  unfold rememberRunningAgent
  split <;> rfl

theorem rows_tellMerger (st : Stepping) (ti : Nat) : (tellMerger st ti).s.rows = st.s.rows := by
  unfold tellMerger
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  repeat' split
  all_goals rfl

theorem rows_waitAgent (st : Stepping) (t : Task) (step : LineStep) (o : Owe) (since : Core.Time) :
    (waitAgent st t step o since).s.rows = st.s.rows := by
  unfold waitAgent
  exact rows_mootAgentTask _ _ _

theorem rows_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    (takeMerge st t step claim n).s.rows = st.s.rows := by
  unfold takeMerge
  exact rows_tellEnded _ _

set_option maxHeartbeats 2000000 in
/-- An entry from no agent wait writes the rows of the task it enters only: its entered row. -/
theorem rowsOf_enterReady {id : String} (st : Stepping) (t : Task) (step : LineStep) (claim reason : String)
    (hid : t.id ≠ id) : RowsOf id st (enterReady st t step claim false default reason default false default) := by
  have h0 : RowsOf id st (mootAgentTask st t.id Core.EntrySuperseded) := RowsOf.of_eq (rows_mootAgentTask _ _ _)
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, Bool.not_false, ↓reduceIte, Rows.id_pure, Rows.id_run, Rows.id_bind]
  generalize mootAgentTask st t.id Core.EntrySuperseded = A at h0 ⊢
  have hP : RowsOf id st { A with s.rows := putRow A.s.rows (enteredRow A.s t step).1 } :=
    h0.trans (RowsOf.put rfl (by rw [enteredRow_task]; exact hid))
  repeat' split
  all_goals first
    | (refine hP.trans (RowsOf.of_eq ?_)
       simp only [rows_takeMerge, rows_mootOwed, rows_tellEnded, rows_remember, rows_owe, rows_emit]; done)
    | (refine h0.trans (RowsOf.of_eq ?_)
       simp only [rows_takeMerge, rows_mootOwed, rows_tellEnded, rows_remember, rows_owe, rows_emit]; done)

/-- S3 (point 3): the held start of a stale step writes the rows of the task it holds only: its entered row. -/
theorem rowsOf_holdRerun {id : String} (st : Stepping) (view : Task) (step : LineStep) (claim reason : String)
    (hid : view.id ≠ id) : RowsOf id st (holdRerun st view step claim reason) := by
  unfold holdRerun
  dsimp only
  refine RowsOf.trans (b := if (enteredRow st.s view step).2 = true then
      { st with s.rows := putRow st.s.rows (enteredRow st.s view step).1 } else st) ?_
    (RowsOf.of_eq (by rw [rows_waitAgent, rows_mootOwed]))
  split
  · exact RowsOf.put rfl (by rw [enteredRow_task]; exact hid)
  · exact RowsOf.refl _ _

/-- S3 (points 1-3): the start of a stale step at its own place writes the rows of the task it views only. -/
theorem rowsOf_rerunStart {id : String} (X : Stepping) (view : Task) (step : LineStep) (claim reason : String)
    (hid : view.id ≠ id) : RowsOf id X (rerunStart X view step claim reason) := by
  unfold rerunStart
  split
  · exact rowsOf_holdRerun _ _ _ _ _ hid
  · exact rowsOf_enterReady _ _ _ _ _ hid

/-- The start of a stale step from a stepping `Y` with `X`'s rows, the tasks then put back (`oweRerun`'s shape), writes
the rows of the task it views only. -/
theorem rowsOf_rerunStart_with {id : String} (X Y : Stepping) (view : Task) (step : LineStep) (claim reason : String)
    (ts : List Task) (hY : Y.s.rows = X.s.rows) (hid : view.id ≠ id) :
    RowsOf id X { rerunStart Y view step claim reason with s.tasks := ts } :=
  fun p r => (rowsOf_rerunStart Y view step claim reason hid p r).trans (by rw [hY])

/-- S3 (points 1-3): the start of a stale step writes the rows of its task only. -/
theorem rowsOf_oweRerun {id : String} (st : Stepping) (ti : Nat) (why : String)
    (hid : (st.s.tasks.getD ti default).id ≠ id) : RowsOf id st (oweRerun st ti why) := by
  unfold oweRerun
  dsimp only
  split
  · exact RowsOf.refl _ _
  · split
    · exact rowsOf_rerunStart_with _ _ _ _ _ _ _ (rows_forget _ _) hid
    · exact RowsOf.refl _ _

/-- S3 (R1): what follows an entry of `t` writes the rows of the task `t`'s id finds only. -/
theorem rowsOf_afterEntry {id : String} (st : Stepping) (t : Task) (step : LineStep)
    (hid : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id ≠ id) : RowsOf id st (afterEntry st t step) := by
  unfold afterEntry
  split
  · exact (rowsOf_oweRerun _ _ _ hid).trans (RowsOf.of_eq (rows_tellMerger _ _))
  · exact RowsOf.refl _ _

/-- An entry writes rows of the entered task only. Restated for R1 (LEGION 2026-12-17 23:31Z, points 1-4): at a merge
`afterEntry` may enter a stale step of the task too, so where the entered task stands in the task list (`i`), the rows
of every other id are kept (before R1: none, or one row of its id put). -/
theorem entry_rows {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) {id : String} (hid : T'.id ≠ id)
    (p : Int64) (r : String) : rowOf s'.rows id p r = rowOf B.s.rows id p r := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.rows = next.rows := by
    intro next last ra pre suf ho
    rw [ho.1]
  have hput : ∀ (W : State) (step : LineStep),
      rowOf (if (enteredRow W T' step).2 = true then putRow B.s.rows (enteredRow W T' step).1 else B.s.rows)
        id p r = rowOf B.s.rows id p r := by
    intro W step
    split
    · exact rowOf_putRow_ne (by rw [enteredRow_task]; exact hid) p r
    · rfl
  have hclear : ∀ (b : Bool) (role : String),
      rowOf (if b = true then B.s.rows.map (fun row : Row =>
        if row.task == T'.id && row.place == T'.«at» && row.role == role then { row with completed := 0 }
        else row) else B.s.rows) id p r = rowOf B.s.rows id p r := by
    intro b role
    cases b
    · rfl
    · apply rowOf_map_fix
      · intro row
        dsimp only
        split <;> exact ⟨rfl, rfl, rfl⟩
      · intro row hrow
        simp only [hrow, show (id == T'.id) = false by simpa using Ne.symm hid,
          Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  have fin : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → rowOf next.rows id p r = rowOf B.s.rows id p r →
      rowOf s'.rows id p r = rowOf B.s.rows id p r := by
    intro next last ra pre suf ho hn
    rw [hout ho]
    exact hn
  have hw : ∀ X : Task, X.id = T'.id →
      ((B.s.tasks.set i X).getD (taskIndex (B.s.tasks.set i X) T'.id).1 default).id ≠ id := by
    intro X hX
    have hl : i < (B.s.tasks.set i X).length := by rw [List.length_set]; exact hi
    have hg : ((B.s.tasks.set i X).getD i default).id = T'.id := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]; exact hX
    rw [(taskIndex_found_proof (taskIndex_found_of hl hg)).2]
    exact hid
  have fin' : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre : List Effect}
      {at' : Core.Time} {step : LineStep} {suf : List Effect},
      AfterOutput next last ra pre at' T' step suf s' effs →
      (next.tasks.getD (taskIndex next.tasks T'.id).1 default).id ≠ id →
      rowOf next.rows id p r = rowOf B.s.rows id p r → rowOf s'.rows id p r = rowOf B.s.rows id p r := by
    intro next last ra pre at' step suf ho hk hn
    rw [ho.1]
    exact (rowsOf_afterEntry _ T' step hk p r).trans hn
  have hwait : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').id = T'.id := by split <;> rfl
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact fin (h3 hh hc ha) (hclear _ _)
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => fin ho (hput _ _)) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => fin ho (hput _ _)) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => fin' ho (hw _ hwait) (hput _ _)) (fun ho => fin' ho (hw _ hwait) (hput _ _))
    · exact fin (h2 hh hc) (hclear _ _)
  · exact fin (h1 hh) rfl

end SettleAttest

/-! ## The owner's sign-off pass after a move (INFRA-6532 S4, the visit guard)

A report's settle runs the owner's sign-off pass (`settleSignOffs`), which moves each task signed off. These are what
the report clauses on a plan that does not attest read of that pass: whether it has anything to move (`SignIdle`), and
that an entry leaves the task it enters not signed off (`entry_not_signed`: the entry into an acceptance clears the
completion of the row of its place and role, `clearSignOff`). `SignOffVisit.lean`, which this module comes before,
reads them for the moves of the settle. -/

namespace SignOffVisit

/-- No task stands signed off. -/
def NoSigned (s : State) : Prop := ∀ k, k < s.tasks.length → signedOff s (s.tasks.getD k default) = false

/-- The owner's sign-off pass has nothing to move: the tree lingers, a hold on the acceptance holds, or no task stands
signed off. -/
def SignIdle (s : State) : Prop := (s.lingers || signOffHeld s) = true ∨ NoSigned s

instance (s : State) : Decidable (NoSigned s) := by unfold NoSigned; infer_instance

instance (s : State) : Decidable (SignIdle s) := by unfold SignIdle; infer_instance

/-- `signedOff`, its guard read whole. -/
theorem signedOff_eq (s : State) (t : Task) :
    signedOff s t = ((stepAt t t.«at»).2 && t.state == TaskRunning && t.wait == "" &&
      (stepAt t t.«at»).1.phase == Accepting &&
      (rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role).completed != 0) := by
  unfold signedOff
  generalize stepAt t t.«at» = q
  obtain ⟨step, ok⟩ := q
  rfl

/-- `signedOff` reads the rows alone of the state. -/
theorem signedOff_rows {a b : State} (h : a.rows = b.rows) (t : Task) : signedOff a t = signedOff b t := by
  rw [signedOff_eq, signedOff_eq, h]

/-- A task waiting for anything is not signed off. -/
theorem signedOff_of_wait {s : State} {t : Task} (h : t.wait ≠ "") : signedOff s t = false := by
  have hw : (t.wait == "") = false := by simpa using h
  rw [signedOff_eq, hw]
  simp

/-- A task that does not run is not signed off. -/
theorem signedOff_of_state {s : State} {t : Task} (h : t.state ≠ TaskRunning) : signedOff s t = false := by
  have hs : (t.state == TaskRunning) = false := by simpa using h
  rw [signedOff_eq, hs]
  simp

/-- A task anywhere but at its owner's acceptance is not signed off. -/
theorem signedOff_of_phase {s : State} {t : Task} (h : (stepAt t t.«at»).1.phase ≠ Accepting) :
    signedOff s t = false := by
  have hp : ((stepAt t t.«at»).1.phase == Accepting) = false := by simpa using h
  rw [signedOff_eq, hp]
  simp

/-- A task whose acceptance's row holds no completion is not signed off. -/
theorem signedOff_of_row {s : State} {t : Task}
    (h : (rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role).completed = 0) : signedOff s t = false := by
  rw [signedOff_eq, h]
  simp

/-- The rows the visit guard leaves: each row of `id` at `n` and `role` has its completion cleared, so the row of that
key holds none. -/
theorem rowAt_cleared (id : String) (n : Int64) (role : String) : ∀ rows : List Row,
    (rowAt (rows.map fun row => if (row.task == id && row.place == n && row.role == role) = true then
      { row with completed := 0 } else row) id n role).completed = 0
  | [] => rfl
  | x :: rows => by
    have ih := rowAt_cleared id n role rows
    unfold rowAt at ih ⊢
    rw [List.map_cons, rowOf_cons]
    by_cases hx : (x.task == id && x.place == n && x.role == role) = true
    · simp only [hx, ↓reduceIte]
    · simp only [hx, Bool.false_eq_true, ↓reduceIte]
      exact ih

/-- `SignIdle` reads the linger, the holds, the tasks and the rows alone. -/
theorem signIdle_of {a b : State} (hl : b.lingers = a.lingers) (hh : signOffHeld b = signOffHeld a)
    (ht : b.tasks = a.tasks) (hr : b.rows = a.rows) (h : SignIdle a) : SignIdle b := by
  unfold SignIdle NoSigned at *
  rw [hl, hh, ht]
  rcases h with h | h
  · exact Or.inl h
  · exact Or.inr fun k hk => by rw [signedOff_rows hr]; exact h k hk

/-- **An entry leaves the task it enters not signed off**: held for its retro or its children it does not run, at a
step that is not its owner's acceptance it is not there, and at the acceptance the entry cleared the completion of the
row of its place and role (the visit guard). -/
theorem entry_not_signed {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) :
    signedOff s' (s'.tasks.getD i default) = false := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → signedOff next (next.tasks.getD i default) = false →
      signedOff s' (s'.tasks.getD i default) = false := by
    intro next last ra pre suf ho hn
    rw [ho.1]
    exact hn
  have hset : ∀ u : Task, (B.s.tasks.set i u).getD i default = u := fun u => getD_set_self_proof hi
  have hwl : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').line = T'.line := by split <;> rfl
  have hwa : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').«at» = T'.«at» := by split <;> rfl
  have fin : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect} (u : Task),
      EntryOutput next last ra pre suf s' effs → next.tasks = B.s.tasks.set i u → u.line = T'.line →
      u.«at» = T'.«at» → (stepAt T' T'.«at»).1.phase ≠ Accepting → signedOff s' (s'.tasks.getD i default) = false := by
    intro next last ra pre suf u ho ht hl ha hn
    refine hout ho ?_
    rw [ht, hset]
    apply signedOff_of_phase
    have hs : stepAt u u.«at» = stepAt T' T'.«at» := by unfold stepAt; rw [hl, ha]
    rw [hs]
    exact hn
  have byP : ∀ {P Q R G : Prop}, (P → Q) → (¬ P → R) → (Q → G) → (R → G) → G :=
    fun h1 h2 hq hr => (Classical.em _).elim (fun p => hq (h1 p)) (fun p => hr (h2 p))
  have byB : ∀ {b : Bool} {Q R G : Prop}, (b = true → Q) → (b = false → R) → (Q → G) → (R → G) → G := by
    intro b Q R G h1 h2 hq hr
    cases b
    · exact hr (h2 rfl)
    · exact hq (h1 rfl)
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · refine hout (h3 hh hc ha) ?_
        dsimp only
        rw [hset]
        apply signedOff_of_row
        have hb : ((stepAt T' T'.«at»).1.phase == Accepting) = true := by rw [ha]; rfl
        simp only [hb, ↓reduceIte]
        exact rowAt_cleared _ _ _ _
      · refine byP (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => fin _ ho rfl (by exact hwl) (by exact hwa) ha) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine byB i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => fin _ ho rfl (by exact hwl) (by exact hwa) ha)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact byB j6 j7 (fun ho => fin _ ho rfl hwl hwa ha) (fun ho => fin _ ho rfl hwl hwa ha)
    · refine hout (h2 hh hc) ?_
      dsimp only
      rw [hset]
      exact signedOff_of_state (by show TaskAwaitingChildren ≠ TaskRunning; decide)
  · refine hout (h1 hh) ?_
    dsimp only
    rw [hset]
    exact signedOff_of_state (by show TaskHeldForChildren ≠ TaskRunning; decide)

/-- With distinct ids, the tasks at two places have two ids. -/
theorem id_ne_of_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {k j : Nat} (hk : k < l.length)
    (hj : j < l.length) (hkj : k ≠ j) : (l.getD k default).id ≠ (l.getD j default).id := by
  intro he
  apply hkj
  have h1 := SettleFrame.taskIndex_nodup hN hk
  have h2 := SettleFrame.taskIndex_nodup hN hj
  rw [he, h2] at h1
  exact (Prod.mk.inj h1).1.symm

/-- The sign-off pass has nothing to move after a step from `s` that keeps the linger, the holds and the tasks' ids,
leaves every task but the one at `i` as it was, writes the rows of that task's id alone, and leaves that task not signed
off: where the ids are distinct, a task signed off after it was signed off before. -/
theorem signIdle_step {s X : State} {i : Nat} (hN : (s.tasks.map (·.id)).Nodup) (hi : i < s.tasks.length)
    (hl : X.lingers = s.lingers) (hh : signOffHeld X = signOffHeld s)
    (hids : X.tasks.map (·.id) = s.tasks.map (·.id))
    (hk : ∀ k, k ≠ i → X.tasks.getD k default = s.tasks.getD k default)
    (hrows : ∀ id, id ≠ (s.tasks.getD i default).id → ∀ p role, rowAt X.rows id p role = rowAt s.rows id p role)
    (hX : signedOff X (X.tasks.getD i default) = false) (h : SignIdle s) : SignIdle X := by
  rcases h with h | h
  · left
    rw [hl, hh]
    exact h
  · right
    intro k hkX
    have hks : k < s.tasks.length := by rw [← SettleFrame.length_of_ids hids]; exact hkX
    by_cases hki : k = i
    · subst hki
      exact hX
    · rw [hk k hki, signedOff_eq, hrows _ (id_ne_of_nodup hN hks hi hki), ← signedOff_eq]
      exact h k hks

/-- An entry keeps the linger and the holds on the acceptance, and writes the task at its index alone, with the
entered task's id. -/
theorem entry_frame {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    s'.lingers = B.s.lingers ∧ signOffHeld s' = signOffHeld B.s ∧
      ∃ u : Task, u.id = T'.id ∧ s'.tasks = B.s.tasks.set i u := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → next.lingers = B.s.lingers → signOffHeld next = signOffHeld B.s →
      (∃ u : Task, u.id = T'.id ∧ next.tasks = B.s.tasks.set i u) →
      s'.lingers = B.s.lingers ∧ signOffHeld s' = signOffHeld B.s ∧
        ∃ u : Task, u.id = T'.id ∧ s'.tasks = B.s.tasks.set i u := by
    intro next last ra pre suf ho hl hh ht
    rw [ho.1]
    exact ⟨hl, hh, ht⟩
  have hwid : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').id = T'.id := by split <;> rfl
  have byP : ∀ {P Q R G : Prop}, (P → Q) → (¬ P → R) → (Q → G) → (R → G) → G :=
    fun h1 h2 hq hr => (Classical.em _).elim (fun p => hq (h1 p)) (fun p => hr (h2 p))
  have byB : ∀ {b : Bool} {Q R G : Prop}, (b = true → Q) → (b = false → R) → (Q → G) → (R → G) → G := by
    intro b Q R G h1 h2 hq hr
    cases b
    · exact hr (h2 rfl)
    · exact hq (h1 rfl)
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact hout (h3 hh hc ha) rfl rfl ⟨_, by rfl, rfl⟩
      · refine byP (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => hout ho rfl rfl ⟨_, by exact hwid, rfl⟩) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine byB i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => hout ho rfl rfl ⟨_, by exact hwid, rfl⟩)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact byB j6 j7 (fun ho => hout ho rfl rfl ⟨_, by exact hwid, rfl⟩)
          (fun ho => hout ho rfl rfl ⟨_, by exact hwid, rfl⟩)
    · exact hout (h2 hh hc) rfl rfl ⟨_, by rfl, rfl⟩
  · exact hout (h1 hh) rfl rfl ⟨_, by rfl, rfl⟩

end SignOffVisit

section
variable {s : State} {t : Core.Time} {r : Report}

/-! ## A valid report on a plan that does not attest -/

theorem Valid.found (hv : Valid s r) :
    Case.index s r < s.tasks.length ∧ taskIndex s.tasks (Case.task s r).id = (Case.index s r, true) := by
  have g2 := (OfTask.bools hv.1.1.1.1).2.1
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof g2
  refine ⟨hlt, ?_⟩
  show taskIndex s.tasks (s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default).id = _
  rw [hid]
  exact Prod.ext rfl g2

theorem taskIndex_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = taskIndex l x.id :=
  taskIndex_map (map_id_set h) x.id

theorem takenSt_off_unreviewed (ha : s.attests = false) (hst : reviewsReportStep s r = false) :
    takenSt s t r = taken0 s t r := by
  have hr : takenRows s t r = putRow s.rows (completedRow s t r) := by simp [takenRows, hst]
  unfold takenSt taken0
  simp only [ha, Bool.and_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, closeOwed_eq, spend, hr]
  rfl

theorem takenSt_off (ha : s.attests = false) (hst : (Case.stands s r == StepPhase) = false) :
    takenSt s t r = taken0 s t r :=
  takenSt_off_unreviewed ha (by simp [reviewsReportStep, hst])

theorem stepTaken_off (ha : s.attests = false) (hc : Case.current s r = true) :
    stepTaken s t r = taken0 s t r := by
  unfold stepTaken
  by_cases hst : reviewsReportStep s r = true
  · have hr : takenRows s t r =
        putRow (putRow s.rows (completedRow s t r)) (reviewedHead (completedRow s t r) (Case.entry s r) r) := by
      simp only [takenRows, hc, hst, and_self, ↓reduceIte]
    simp only [hst, ↓reduceIte]
    unfold takenSt taken0
    simp only [ha, Bool.and_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, closeOwed_eq, spend, hr]
    rfl
  · have hst' : reviewsReportStep s r = false := Bool.eq_false_iff.mpr hst
    simp only [hst', Bool.false_eq_true, ↓reduceIte]
    exact takenSt_off_unreviewed ha hst'

theorem emit_unId (st : Stepping) (e : Effect) :
    (emit st e).2.effects.map unId = st.effects.map unId ++ [unId e] ∧
      (emit st e).2.s = { st.s with lastEffect := st.s.lastEffect + 1 } ∧ (emit st e).2.«at» = st.«at» := by
  simp [emit_eq, unId]

/-- The round reads no effect counter. -/
theorem roundOf_last (s : State) (t : Core.Time) (r : Report) (x : State) (L : Core.EffectID) :
    roundOf s t r { x with lastEffect := L } = roundOf s t r x := rfl

theorem getD_putTask_self {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u :=
  getD_set_self_proof h

theorem putTask_out {l : List Task} {k : Nat} {u : Task} (h : ¬ k < l.length) : putTask l k u = l :=
  List.set_eq_of_length_le (Nat.le_of_not_lt h)

/-- The tasks with the round of the task at `k` set to `x`: `putTask` at `k` of that task, its round written. -/
theorem putTask_round_twice (l : List Task) (k : Nat) (x y : Int64) :
    putTask (putTask l k { l.getD k default with round := x }) k
      { (putTask l k { l.getD k default with round := x }).getD k default with round := y } =
      putTask l k { l.getD k default with round := y } := by
  by_cases h : k < l.length
  · rw [getD_putTask_self h]
    unfold putTask
    rw [List.set_set]
  · rw [putTask_out h, putTask_out h]

/-- The round `roundOf` reads, read where the round of the report's task alone was written, reads as before. -/
theorem roundOf_round (x : State) (k : Int64) :
    roundOf s t r { x with tasks := (putTask x.tasks (Case.index s r)
      { x.tasks.getD (Case.index s r) default with round := k }) } = roundOf s t r x := by
  by_cases hlt : Case.index s r < x.tasks.length
  · unfold roundOf
    dsimp only
    rw [getD_putTask_self hlt]
    rfl
  · rw [putTask_out hlt]

/-- The guard `openRound` asks its round under and `endRound` keeps an open round under (INFRA-6532 spec R7, revised
2026-12-19): the task at `ti` runs, waits for nothing, is owed to no one (`roundDue`), and its round stands and does not
wait on GitHub. -/
def roundGuard (st : Stepping) (ti : Nat) : Bool :=
  roundDue st ti && roundStands (st.s.tasks.getD ti default) && !roundWaits st.s (st.s.tasks.getD ti default)

/-- The round's wait on GitHub ends no round obligation from `st` (`endRound` leaves it as it is): off a reviewer's
completion, or where the task's `round` is 0, or where the round still runs unanswered (`roundGuard`, INFRA-6532 spec
R7, revised 2026-12-19). -/
def EndsNoRound (s : State) (r : Report) (st : Stepping) : Prop :=
  Case.stands s r = Reviewing →
    ((st.s.tasks.getD (Case.index s r) default).round != 0 && !roundGuard st (Case.index s r)) = false

theorem endsNoRound_off (h : Case.stands s r ≠ Reviewing) (st : Stepping) : EndsNoRound s r st :=
  fun hv => absurd hv h

theorem endsNoRound_zero {st : Stepping}
    (h : Case.stands s r = Reviewing → (st.s.tasks.getD (Case.index s r) default).round = 0) : EndsNoRound s r st :=
  fun hv => by simp only [h hv, bne_self_eq_false, Bool.false_and]

theorem endsNoRound_emit {st : Stepping} (h : EndsNoRound s r st) (e : Effect) : EndsNoRound s r (emit st e).2 := h

theorem endRound_of_ends {st : Stepping} (h : EndsNoRound s r st) (hv : Case.stands s r = Reviewing) :
    endRound st (Case.index s r) = st := by
  have h' := h hv
  unfold roundGuard at h'
  unfold endRound
  dsimp only
  rw [if_neg (by rw [h']; decide)]

/-- rate_retro and the deferred technical read's read (R3) are `rated` and `waitRead` emitted, where the end of the round
obligation ends none (`EndsNoRound`). -/
theorem tail_emitAll (st : Stepping) (h0 : EndsNoRound s r st) :
    readStep s t r (rateStep s t r st) = emitAll st (rated s t r ++ waitRead s t r) := by
  by_cases h2 : Case.stands s r = Reviewing
  · have hb : (Case.stands s r == Retro && r.rating != 0) = false := by
      rw [h2, show (Reviewing == Retro) = false from by decide, Bool.false_and]
    have hv : (Case.stands s r == Reviewing) = true := by rw [h2]; decide
    have hrate : rateStep s t r st = st := by
      unfold rateStep; rw [if_neg (by rw [hb]; decide)]
    have hrated : rated s t r = [] := by
      unfold rated; rw [if_neg (by rw [hb]; decide)]
    unfold readStep
    dsimp only
    rw [if_pos hv, hrate, hrated, List.nil_append, endRound_of_ends h0 h2]
    unfold waitRead
    by_cases h3 : deferredRead s t r = true
    · rw [if_pos h3, if_pos h3]; rfl
    · rw [if_neg h3, if_neg h3]; rfl
  · have hv : (Case.stands s r == Reviewing) = false := by simpa using h2
    have hd : deferredRead s t r = false := Bool.eq_false_iff.mpr fun h => h2 (deferredRead_stands h)
    have hw : waitRead s t r = [] := by unfold waitRead; rw [hd]; rfl
    unfold readStep
    dsimp only
    rw [if_neg (by rw [hv]; decide), hd, hw, List.append_nil]
    simp only [Bool.false_eq_true, ↓reduceIte]
    unfold rateStep rated
    by_cases h1 : (Case.stands s r == Retro && r.rating != 0) = true
    · rw [if_pos h1, if_pos h1]; rfl
    · rw [if_neg h1, if_neg h1]; rfl

/-- rate_retro and the deferred technical read's read, after the move. -/
theorem tail_eq (st : Stepping) (h0 : EndsNoRound s r st) :
    (∃ L, (readStep s t r (rateStep s t r st)).s = { st.s with lastEffect := L }) ∧
    (readStep s t r (rateStep s t r st)).effects.map unId =
      st.effects.map unId ++ (rated s t r ++ waitRead s t r).map unId ∧
    (readStep s t r (rateStep s t r st)).«at» = st.«at» := by
  rw [tail_emitAll st h0]
  exact emitAll_eq st _

/-- On a plan that does not attest, where the owner's sign-off pass has nothing to move (`SignOffVisit.SignIdle`), the
settle changes nothing: the pass changes nothing, and neither does the sign-off pass. -/
theorem settle_off_idle {st : Stepping} (h : st.s.attests = false) (hI : SignOffVisit.SignIdle st.s) :
    settleAttestations st = st := by
  have hS : settleSignOffs st = st := by
    rcases hI with hI | hI
    · exact SignOffRest.settleSignOffs_idle st hI
    · exact SignOffRest.settleSignOffs_none st hI
  exact SettleRepeat.settle_of_round_eq (by rw [SettleRepeat.attestRound_eq, hS, SettleFrame.pass_idle st (Or.inl h)])

theorem settleStep_off {st : Stepping} (h : st.s.attests = false) (hI : SignOffVisit.SignIdle st.s) :
    report.settleStep st = (st.s, st.effects) := by
  simp only [report.settleStep, settle_off_idle h hI]

end



section
variable {s : State} {t : Core.Time} {r : Report}

/-- A move's end: the run's end, rate_retro and the round's wait on GitHub, then the settle. -/
def finish (s : State) (t : Core.Time) (r : Report) (E : Stepping) (endE : Effect) : State × List Effect :=
  report.settleAnsweredRound (readStep s t r (rateStep s t r (emit E endE).2))
    (roundSubject s.issue (Case.task s r).id) (Case.answeredRound s r)

theorem finish_eq (E : Stepping) (endE : Effect) (h : E.s.attests = false) (h0 : EndsNoRound s r E)
    (hI : SignOffVisit.SignIdle E.s) :
    (∃ L, (finish s t r E endE).1 = { E.s with lastEffect := L }) ∧
    (finish s t r E endE).2.map unId =
      E.effects.map unId ++ [unId endE] ++ (rated s t r ++ waitRead s t r).map unId := by
  obtain ⟨⟨L2, h4⟩, h5, h6⟩ := tail_eq (s := s) (t := t) (r := r) (emit E endE).2 (endsNoRound_emit h0 endE)
  have hatt : (readStep s t r (rateStep s t r (emit E endE).2)).s.attests = false := by
    rw [h4]; exact h
  unfold finish
  rw [settleStep_off hatt (by rw [h4]; exact SignOffVisit.signIdle_of rfl rfl rfl rfl hI)]
  refine ⟨⟨L2, ?_⟩, ?_⟩
  · rw [h4, (emit_unId _ _).2.1]
  · rw [h5, (emit_unId _ _).1]

theorem emitAll_app (st : Stepping) (es : List Effect) :
    ∃ l, (emitAll st es).effects = st.effects ++ l ∧ l.map unId = es.map unId := by
  induction es generalizing st with
  | nil => exact ⟨[], by simp [emitAll], rfl⟩
  | cons e es ih =>
    obtain ⟨l, h1, h2⟩ := ih (emit st e).2
    refine ⟨{ e with id := st.s.lastEffect + 1 } :: l, ?_, ?_⟩
    · simp only [emitAll, List.foldl_cons] at h1 ⊢
      rw [h1]
      simp [emit_eq]
    · simp [h2, unId]

/-- The round `openRound` asks from `X` for the task at `ti`, the run `w`: one under its guard (`roundGuard`: the task
runs, waits for nothing, is owed to no one, and its round stands and does not wait on GitHub; INFRA-6532 spec R7,
revised 2026-12-19); none otherwise. -/
def roundList (X : Stepping) (ti : Nat) (_w : StepRecord) : List Effect :=
  if roundGuard X ti = true then [roundEffect X.s (X.s.tasks.getD ti default)] else []

theorem roundGuard_emitAll (X : Stepping) (l : List Effect) (ti : Nat) :
    roundGuard (emitAll X l) ti = roundGuard X ti := by
  obtain ⟨⟨L, hL⟩, -, -⟩ := emitAll_eq X l
  unfold roundGuard roundDue
  rw [hL]
  rfl

/-- `X` with the round of its task at `ti` set to `k`. -/
def withRound (X : Stepping) (ti : Nat) (k : Int64) : Stepping :=
  { X with s.tasks := putTask X.s.tasks ti { X.s.tasks.getD ti default with round := k } }

/-- The round `openRound` writes: the round effect's id where it asks one, else the round as it was. -/
def roundIdOf (X : Stepping) (ti : Nat) (w : StepRecord) : Int64 :=
  if roundList X ti w = [] then (X.s.tasks.getD ti default).round else X.s.lastEffect + 1

/-- `openRound` emits `roundList` and records the round effect's id, if any, as the task's round. -/
theorem openRound_emitAll (X : Stepping) (ti : Nat) (w : StepRecord) :
    openRound X ti = withRound (emitAll X (roundList X ti w)) ti (roundIdOf X ti w) := by
  unfold openRound roundIdOf roundList roundGuard
  dsimp only
  split
  · rename_i hg
    simp only [hg, ↓reduceIte, reduceCtorEq]
    rfl
  · rename_i hg
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    show X = { X with s.tasks := putTask X.s.tasks ti (X.s.tasks.getD ti default) }
    unfold putTask
    rw [tasks_set_getD_self]

/-- `X` with the round of its task alone written keeps the round's guard: the guard reads no round. -/
theorem roundGuard_withRound {X : Stepping} {ti : Nat} (hlt : ti < X.s.tasks.length) (k : Int64) :
    roundGuard (withRound X ti k) ti = roundGuard X ti := by
  unfold roundGuard roundDue withRound
  dsimp only
  rw [getD_putTask_self hlt]
  rfl

/-- The round's wait on GitHub ends no round obligation after the round `openRound` asks: where it asks one, the round
still runs unanswered (its guard holds); where it asks none, the round is as it was. -/
theorem endsNoRound_openRound {X : Stepping} {w : StepRecord}
    (h : Case.stands s r = Reviewing → roundList X (Case.index s r) w = [] →
      (X.s.tasks.getD (Case.index s r) default).round = 0) :
    EndsNoRound s r (withRound (emitAll X (roundList X (Case.index s r) w)) (Case.index s r)
      (roundIdOf X (Case.index s r) w)) := by
  intro hv
  obtain ⟨⟨L, hL⟩, -, -⟩ := emitAll_eq X (roundList X (Case.index s r) w)
  by_cases hlt : Case.index s r < X.s.tasks.length
  · have hlt2 : Case.index s r < (emitAll X (roundList X (Case.index s r) w)).s.tasks.length := by
      rw [hL]; exact hlt
    have hg : ((withRound (emitAll X (roundList X (Case.index s r) w)) (Case.index s r)
        (roundIdOf X (Case.index s r) w)).s.tasks.getD (Case.index s r) default).round =
        roundIdOf X (Case.index s r) w := by
      unfold withRound
      dsimp only
      rw [getD_putTask_self hlt2]
    rw [hg, roundGuard_withRound hlt2, roundGuard_emitAll]
    by_cases hl : roundList X (Case.index s r) w = []
    · have h0 := h hv hl
      have hk : roundIdOf X (Case.index s r) w = 0 := by
        unfold roundIdOf
        rw [if_pos hl]
        exact h0
      rw [hk]
      simp only [bne_self_eq_false, Bool.false_and]
    · have hgd : roundGuard X (Case.index s r) = true := by
        unfold roundList at hl
        split at hl
        · assumption
        · exact absurd rfl hl
      simp [hgd]
  · have hlt' : ¬ Case.index s r < (withRound (emitAll X (roundList X (Case.index s r) w)) (Case.index s r)
        (roundIdOf X (Case.index s r) w)).s.tasks.length := by
      unfold withRound
      dsimp only
      rw [hL]
      simpa [putTask] using hlt
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hlt')]
    rfl

theorem roundOf_nil {s : State} {t : Core.Time} {r : Report} (h : Case.stands s r ≠ Reviewing) :
    roundOf s t r = fun _ => [] := by
  funext x
  unfold roundOf
  simp [h]

theorem tail_app (st : Stepping) (h0 : EndsNoRound s r st) :
    ∃ l, (readStep s t r (rateStep s t r st)).effects = st.effects ++ l ∧
      l.map unId = (rated s t r ++ waitRead s t r).map unId := by
  rw [tail_emitAll st h0]
  exact emitAll_app st _

theorem finish_app (E : Stepping) (endE : Effect) (h : E.s.attests = false) (h0 : EndsNoRound s r E)
    (hI : SignOffVisit.SignIdle E.s) :
    ∃ rest, (finish s t r E endE).2 = E.effects ++ rest ∧
      rest.map unId = [unId endE] ++ (rated s t r ++ waitRead s t r).map unId := by
  obtain ⟨⟨L2, h4⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (emit E endE).2 (endsNoRound_emit h0 endE)
  have hatt : (readStep s t r (rateStep s t r (emit E endE).2)).s.attests = false := by
    rw [h4]; exact h
  obtain ⟨l2, e2, m2⟩ := tail_app (s := s) (t := t) (r := r) (emit E endE).2 (endsNoRound_emit h0 endE)
  unfold finish
  rw [settleStep_off hatt (by rw [h4]; exact SignOffVisit.signIdle_of rfl rfl rfl rfl hI)]
  refine ⟨[{ endE with id := E.s.lastEffect + 1 }] ++ l2, ?_, ?_⟩
  · show (readStep s t r (rateStep s t r (emit E endE).2)).effects = _
    rw [e2]
    simp [emit_eq]
  · simp [m2, unId]

/-- The phase the ended step is told at: the phase `T` stands at, where the report is no rerun. -/
theorem ended_phase (hr : Case.rerun s r = false) : (ended s t r).phase = Case.stands s r := by
  unfold ended endingOf endTask phaseOf
  simp only [hr, Bool.false_eq_true, ↓reduceIte]
  generalize stepAt (Case.task s r) (Case.task s r).«at» = p
  obtain ⟨a, b⟩ := p
  split <;> (try split) <;> rfl

theorem ended_kind : (ended s t r).kind ≠ "" := by
  have : (ended s t r).kind = NoticePhaseFinished := by
    unfold ended endingOf
    generalize stepAt (endTask s r) (endTask s r).«at» = p
    obtain ⟨a, b⟩ := p
    split <;> split <;> rfl
  rw [this]
  decide

theorem childrenHold_set (st : Stepping) (T : Task) (p : Phase) (i : Nat) (x : Task) :
    childrenHold { st with s.tasks := st.s.tasks.set i x } T p = childrenHold st T p := by
  simp only [childrenHold, List.length_set]

theorem reviewedHead_key (row : Row) (entry : Run) (r : Report) :
    keyOf (reviewedHead row entry r) = keyOf row := by
  unfold reviewedHead
  split
  · rfl
  · split <;> rfl

theorem keyOf_bind {α : Type} (x : Id α) (f : α → Id (Row × Bool)) (k : String × Int64 × String)
    (h : ∀ a, keyOf (f a).run.1 = k) : keyOf (x >>= f).run.1 = k := h x.run

theorem enteredRow_key (s : State) (t : Task) (step : LineStep) :
    keyOf (enteredRow s t step).1 = (t.id, t.«at», step.role) := by
  have hk := @rowOf_key s.rows t.id t.«at» step.role
  unfold enteredRow
  rcases hf : rowOf s.rows t.id t.«at» step.role with ⟨found, kept⟩
  rw [hf] at hk
  cases kept
  · simp only [Bool.false_eq_true, ↓reduceIte, Id.run_pure]
    split
    · rfl
    · split
      · rfl
      · apply keyOf_bind
        intro a
        split <;> split <;> rfl
  · obtain ⟨h1, h2, h3⟩ := hk rfl
    simp only at h1 h2 h3
    simp only [↓reduceIte, Id.run_pure]
    split
    · simp [keyOf, h1, h2, h3]
    · split
      · simp [keyOf, h1, h2, h3]
      · apply keyOf_bind
        intro a
        split <;> split <;> simp [keyOf, h1, h2, h3]

end



section
variable {s : State} {t : Core.Time} {r : Report}

theorem heldRow_mem (hc : Case.current s r = true) :
    (if reviewsReportStep s r = true then reviewedHead (completedRow s t r) (Case.entry s r) r
     else completedRow s t r) ∈ takenRows s t r := by
  by_cases h : reviewsReportStep s r = true
  · simp only [takenRows, hc, h, and_self, ↓reduceIte]
    exact mem_putRow_self _ _
  · simp only [takenRows, hc, h, true_and, ↓reduceIte]
    exact mem_putRow_self _ _

theorem finish_of {out : State × List Effect} {E : Stepping} {endE : Effect}
    (h : out = finish s t r E endE) (ha : E.s.attests = false) (h0 : EndsNoRound s r E)
    (hI : SignOffVisit.SignIdle E.s) :
    (∃ L, out.1 = { E.s with lastEffect := L }) ∧
    ∃ rest, out.2 = E.effects ++ rest ∧
      rest.map unId = [unId endE] ++ (rated s t r ++ waitRead s t r).map unId := by
  subst h
  exact ⟨(finish_eq E endE ha h0 hI).1, finish_app E endE ha h0 hI⟩

/-- A move's end before the attestations settle: the run's end, rate_retro and the round's wait on GitHub. -/
def preSettle (s : State) (t : Core.Time) (r : Report) (E : Stepping) (endE : Effect) : Stepping :=
  readStep s t r (rateStep s t r (emit E endE).2)

/-- Effects emitted one after another are `stamped` from the counter. -/
theorem emitAll_stamped (st : Stepping) (es : List Effect) :
    emitAll st es =
      { st with s.lastEffect := stampedLast st.s.lastEffect es, effects := st.effects ++ stamped st.s.lastEffect es } := by
  induction es generalizing st with
  | nil => simp [emitAll, stamped, stampedLast]
  | cons e es ih =>
    show emitAll (emit st e).2 es = _
    rw [ih]
    simp [emit_eq, stamped, stampedLast, List.append_assoc]

/-- A move's end before the attestations settle is the run's end, rate_retro and the deferred technical read's read
emitted one after another. -/
theorem preSettle_eq (E : Stepping) (endE : Effect) (h0 : EndsNoRound s r E) :
    preSettle s t r E endE = emitAll E (endE :: rated s t r ++ waitRead s t r) := by
  unfold preSettle
  rw [tail_emitAll _ (endsNoRound_emit h0 endE)]
  simp [emitAll, List.foldl_append]

theorem pre_of {S E : Stepping} {endE : Effect} (h : S = preSettle s t r E endE) (h0 : EndsNoRound s r E) :
    (∃ L, S.s = { E.s with lastEffect := L }) ∧
    ∃ rest, S.effects = E.effects ++ rest ∧
      rest.map unId = [unId endE] ++ (rated s t r ++ waitRead s t r).map unId := by
  subst h
  obtain ⟨⟨L2, h4⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (emit E endE).2 (endsNoRound_emit h0 endE)
  obtain ⟨l2, e2, m2⟩ := tail_app (s := s) (t := t) (r := r) (emit E endE).2 (endsNoRound_emit h0 endE)
  refine ⟨⟨L2, ?_⟩, [{ endE with id := E.s.lastEffect + 1 }] ++ l2, ?_, ?_⟩
  · show (readStep s t r (rateStep s t r (emit E endE).2)).s = _
    rw [h4, (emit_unId _ _).2.1]
  · show (readStep s t r (rateStep s t r (emit E endE).2)).effects = _
    rw [e2]
    simp [emit_eq]
  · simp [m2, unId]

theorem settleStep_pre {S : Stepping} (h : S.s.attests = false) (hI : SignOffVisit.SignIdle S.s) :
    report.settleStep S = (S.s, S.effects) :=
  settleStep_off h hI

theorem entryOutput_of_eq {E : Stepping} {next : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before : List Effect} (hs : E.s = { next with lastEffect := last, runningAgents := ra })
    (he : E.effects = before) : EntryOutput next last ra before [] E.s E.effects :=
  ⟨hs, by rw [he]; exact (List.append_nil _).symm⟩

theorem same_told (n : Notice) (x : Core.EffectID) : (toldAt n x).map unId = (told n).map unId := by
  unfold toldAt told
  split <;> simp [unId, noticeOf]

/-- An entry's output followed by `post`, emitted from its counter, is the output with `post` as its suffix. -/
theorem entryOutput_extend {next e : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before effE : List Effect} (post : List Effect) (h : EntryOutput next last ra before [] e effE) :
    EntryOutput next last ra before post { e with lastEffect := stampedLast e.lastEffect post }
      (effE ++ stamped e.lastEffect post) := by
  obtain ⟨rfl, rfl⟩ := h
  exact ⟨rfl, by simp [stamped, stampedLast]⟩

/-- `afterEntry` reads of the task it is given only its id and its reruns. -/
theorem afterEntry_congr (X : Stepping) {t u : Task} (step : LineStep) (hi : t.id = u.id) (hr : t.reruns = u.reruns) :
    afterEntry X t step = afterEntry X u step := by
  unfold afterEntry
  rw [hi, hr]

/-- Off a merge, or with no stale step, `afterEntry` does nothing. -/
theorem afterEntry_of_ne {X : Stepping} {t : Task} {step : LineStep}
    (h : (step.phase == Merging && !t.reruns.isEmpty) = false) : afterEntry X t step = X := by
  unfold afterEntry
  simp only [h, Bool.false_eq_true, ↓reduceIte]

/-- Where the task the entry wrote does not stand at its merge (the merge taken, say), `afterEntry` does nothing:
neither a rerun nor the merger's word applies. -/
theorem afterEntry_of_standing {X : Stepping} {t : Task} {step : LineStep}
    (h : standing (X.s.tasks.getD (taskIndex X.s.tasks t.id).1 default) ≠ Merging) : afterEntry X t step = X := by
  have hb : (standing (X.s.tasks.getD (taskIndex X.s.tasks t.id).1 default) == Merging) = false := by
    simpa using h
  have ho : oweRerun X (taskIndex X.s.tasks t.id).1 X.s.pullRequest.resetWhy = X := by
    unfold oweRerun
    dsimp only
    split
    · rfl
    · simp only [hb, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
  unfold afterEntry
  split
  · dsimp only
    rw [ho]
    have hbne : (standing (X.s.tasks.getD (taskIndex X.s.tasks t.id).1 default) != Merging) = true := by
      simpa using h
    unfold tellMerger
    simp only [hbne, Bool.true_or, ↓reduceIte, Id.run_pure]
  · rfl

/-- A task made verifying stands verifying. -/
theorem standing_verifying (t : Task) : standing { t with state := TaskVerifying } = Verifying := by
  unfold standing
  simp only [show (TaskVerifying == TaskRunning || TaskVerifying == TaskPassed) = false from by decide,
    show (TaskVerifying == TaskHeldForChildren || TaskVerifying == TaskHeld) = false from by decide,
    show (TaskVerifying == TaskAwaitingChildren) = false from by decide,
    show (TaskVerifying == TaskVerifying) = true from by decide, Bool.false_eq_true, ↓reduceIte]

/-- The merge taken: the task it wrote stands verifying, so `afterEntry` does nothing. -/
theorem afterEntry_takeMerge (st : Stepping) (t : Task) (line : LineStep) (claim : String) (n : Notice)
    (u : Task) (step : LineStep) (hu : u.id = t.id) (hf : (taskIndex st.s.tasks t.id).2 = true) :
    afterEntry (takeMerge st t line claim n) u step = takeMerge st t line claim n := by
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof hf
  have hx : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id =
      ({ t with state := TaskVerifying } : Task).id := hid
  have hT : taskIndex (st.s.tasks.set (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying }) t.id =
      taskIndex st.s.tasks t.id := taskIndex_set hx
  apply afterEntry_of_standing
  rw [hu, takeMerge_eq, tellEnded_spec]
  simp only [emit_eq, putTask]
  rw [hT, getD_set_self_proof hlt, standing_verifying]
  decide

/-- An entry's output whose own stepping `Y` is followed by `afterEntry`, with no suffix. -/
theorem afterOutput_of_eq {Y E : Stepping} {next : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before : List Effect} {a : Core.Time} {T' W : Task} {step : LineStep}
    (hs : Y.s = { next with lastEffect := last, runningAgents := ra }) (he : Y.effects = before) (ha : Y.«at» = a)
    (hE : E = afterEntry Y W step) (hi : W.id = T'.id) (hr : W.reruns = T'.reruns) :
    AfterOutput next last ra before a T' step [] E.s E.effects := by
  have hY : Y = { s := { next with lastEffect := last, runningAgents := ra }, effects := before, «at» := a } := by
    cases Y
    simp only at hs he ha
    subst hs he ha
    rfl
  subst hE
  rw [afterEntry_congr Y step hi hr, hY]
  exact ⟨by simp [stampedLast], by simp [stamped]⟩

/-- `AfterOutput` followed by `post`, emitted from its counter, is the output with `post` as its suffix. -/
theorem afterOutput_extend {next e : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before effE : List Effect} {a : Core.Time} {T' : Task} {step : LineStep} (post : List Effect)
    (h : AfterOutput next last ra before a T' step [] e effE) :
    AfterOutput next last ra before a T' step post { e with lastEffect := stampedLast e.lastEffect post }
      (effE ++ stamped e.lastEffect post) := by
  obtain ⟨rfl, rfl⟩ := h
  exact ⟨by simp [stampedLast], by simp [stamped, stampedLast]⟩

/-- Where `afterEntry` does nothing, `AfterOutput` is `EntryOutput`. -/
theorem afterOutput_iff {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {before : List Effect}
    {a : Core.Time} {T' : Task} {step : LineStep} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : afterEntry { s := { next with lastEffect := last, runningAgents := ra }, effects := before, «at» := a } T' step =
      { s := { next with lastEffect := last, runningAgents := ra }, effects := before, «at» := a }) :
    AfterOutput next last ra before a T' step suffix s' effs ↔ EntryOutput next last ra before suffix s' effs := by
  unfold AfterOutput EntryOutput
  rw [h]

/-- An entry followed by `post`, emitted from its counter, is the same entry with `post` as its suffix. -/
theorem enters_extend {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {e : State} {effE : List Effect} (post : List Effect)
    (h : Entry B i T' mb c reason ended [] e effE) :
    Entry B i T' mb c reason ended post { e with lastEffect := stampedLast e.lastEffect post }
      (effE ++ stamped e.lastEffect post) := by
  unfold Entry at h ⊢
  dsimp only at h ⊢
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  exact ⟨fun a => entryOutput_extend post (h1 a), fun a b => entryOutput_extend post (h2 a b),
    fun a b c' => entryOutput_extend post (h3 a b c'), fun a b c' d => entryOutput_extend post (h4 a b c' d),
    fun a b c' d e' => entryOutput_extend post (h5 a b c' d e'),
    fun a b c' d e' f => afterOutput_extend post (h6 a b c' d e' f),
    fun a b c' d e' f => afterOutput_extend post (h7 a b c' d e' f)⟩

/-- `forgetRunningAgent` changes only the running agents, to what `leftAgents` states. -/
theorem forgetRunningAgent_left (q : Stepping) (task : String) :
    forgetRunningAgent q task = { q with s.runningAgents := leftAgents q.s task } := by
  unfold forgetRunningAgent leftAgents
  cases hk : q.s.runningAgentsKnown
  · simp only [Bool.not_false, ↓reduceIte]
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split <;> rename_i h <;> simp only [h, ↓reduceIte, Bool.false_eq_true]

theorem childKeys_forIn (cs : List OpenChild) (acc : List String) :
    (forIn (m := Id) cs acc fun child r =>
      if (!r.contains child.key) = true then (pure (ForInStep.yield (r ++ [child.key])) : Id _)
      else pure (ForInStep.yield r)) =
      cs.foldl (fun acc c => if acc.contains c.key then acc else acc ++ [c.key]) acc := by
  induction cs generalizing acc with
  | nil => rfl
  | cons c cs ih =>
    simp only [List.forIn_cons, List.foldl_cons]
    by_cases h : acc.contains c.key = true
    · simp only [h, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; exact ih acc
    · simp only [h, Bool.not_false, ↓reduceIte, Bool.false_eq_true]; exact ih _

/-- The wait on open children names the keys of the open children, each once (`childKeys`). -/
theorem awaitChildren_keys (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    {reason : String} :
    (awaitChildren st ti t mb c n reason).s.childrenWait.children = childKeys st.s.openChildren := by
  unfold awaitChildren childKeys
  simp only [Id.run_bind, putTask, emit_eq]
  split <;> exact childKeys_forIn _ _

theorem startedAgents_id {s : State} {t u : Task} (step : LineStep) (claim : String) (h : t.id = u.id)
    (hp : t.«at» = u.«at») : startedAgents s t step claim = startedAgents s u step claim := by
  unfold startedAgents startIdentity
  rw [h, hp]

/-- `rememberHeldRetroAgent` of a task not held for its children leaves the stepping. -/
theorem rememberHeldRetroAgent_other (st : Stepping) (task : String)
    (h : (st.s.tasks.getD (taskIndex st.s.tasks task).1 default).state ≠ TaskHeldForChildren) :
    rememberHeldRetroAgent st task = st := by
  unfold rememberHeldRetroAgent
  rcases hti : taskIndex st.s.tasks task with ⟨i, ok⟩
  rw [hti] at h
  simp only [List.getD_eq_getElem?_getD] at h
  cases hk : st.s.runningAgentsKnown <;> cases ok <;> simp [hk, h]

theorem taskIndex_found_of {l : List Task} {i : Nat} {id : String} (hi : i < l.length)
    (h : (l.getD i default).id = id) : (taskIndex l id).2 = true := by
  rw [taskIndex_eq_proof]
  cases hf : l.findIdx? (fun t => t.id == id) with
  | some j => rfl
  | none =>
    rw [List.findIdx?_eq_none_iff] at hf
    have hm : l.getD i default ∈ l := by
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
    have := hf _ hm
    simp only [List.getD_eq_getElem?_getD] at h this
    simp [h] at this

/-- `rememberRunningAgent` puts in the running agents `startedAgents` states. -/
theorem rememberRunningAgent_agents (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.runningAgents = startedAgents st.s t step claim := by
  unfold rememberRunningAgent startedAgents
  cases hk : st.s.runningAgentsKnown <;> cases ho : step.owner <;>
    by_cases hi : t.id = "" <;> by_cases hc : claim = "" <;> by_cases hm : step.phase = Merging <;>
    simp [hk, hi, hc, hm]

/-- `rememberRunningAgent` changes only the running agents, to what `startedAgents` states. -/
theorem rememberRunningAgent_started (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    rememberRunningAgent q t step claim = { q with s.runningAgents := startedAgents q.s t step claim } := by
  rw [rememberRunningAgent_spec q t step claim, rememberRunningAgent_agents]

/-- `rememberHeldRetroAgent` of a task held for its children, the first with its id, puts in the running agents
`heldRetroAgents` states. -/
theorem rememberHeldRetroAgent_agents (st : Stepping) (id : String) (t : Task)
    (hf : (taskIndex st.s.tasks id).2 = true) (ht : st.s.tasks.getD (taskIndex st.s.tasks id).1 default = t)
    (hs : t.state = TaskHeldForChildren) :
    (rememberHeldRetroAgent st id).s.runningAgents = heldRetroAgents st.s t := by
  unfold rememberHeldRetroAgent heldRetroAgents
  rcases hti : taskIndex st.s.tasks id with ⟨i, ok⟩
  rw [hti] at hf ht
  simp only at hf ht
  subst hf ht
  cases hk : st.s.runningAgentsKnown
  · simp only [hk, Bool.not_false, ↓reduceIte, Id.run_pure, startedAgents, Bool.false_eq_true, false_and, ite_self]
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, hs, bne_self_eq_false, Bool.false_or]
    cases ho : (st.s.tasks.getD i default).ownersRetro <;> simp only [↓reduceIte, Id.run_pure]
    · rcases hst : stepAt (st.s.tasks.getD i default) (lastImplementation (st.s.tasks.getD i default)) with ⟨step, ok⟩
      cases ok <;> simp only [Id.run_pure, ↓reduceIte, Bool.false_eq_true, and_false, and_true]
      exact rememberRunningAgent_agents _ _ _ _
    · simp

/-- `heldRetroAgents` reads only the running agents, whether they are known and the issue's own architect, and the
task's id, line and whether its owner does its retro. -/
theorem heldRetroAgents_congr {s s' : State} {t t' : Task} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hr : s'.runningAgents = s.runningAgents) (ho : s'.ownArchitect = s.ownArchitect) (hi : t'.id = t.id)
    (hl : t'.line = t.line) (hor : t'.ownersRetro = t.ownersRetro) (ha : t'.«at» = t.«at») :
    heldRetroAgents s' t' = heldRetroAgents s t := by
  unfold heldRetroAgents startedAgents startIdentity claimOf stepAt lastImplementation
  rw [hk, hr, ho, hi, hl, hor, ha]

/-- Closes an entry's state or effects equation once `rw` has put the entry's result in. -/
macro "entry_close" h:term : tactic => `(tactic| first
  | rfl
  | (simp only [emit_eq, putTask, $h:term, List.set_set, List.append_assoc, List.cons_append, List.nil_append,
      List.append_nil]; done)
  | (simp only [emit_eq, putTask, $h:term, List.set_set, List.append_assoc, List.cons_append, List.nil_append,
      List.append_nil]; rfl))

/-- Closes an entry's state equation once `rw` has put the entry's result in. -/
macro "entry_state" h:term : tactic => `(tactic| first
  | rfl
  | (simp only [emit_eq, putTask, $h:term, List.set_set]; rfl))

/-! ### `enter` writes no round

INFRA-6532 spec R7 (revised 2026-12-19): only `openRound`, `endRound` and `clearRound` write a task's `round`. `enter`,
and each function it calls, writes the task it enters from the task it is given (`Rows.enter_frame`), so each task's
round stays where the entered one's is its given task's (`enter_rounds`). -/

/-- Each task keeps its round. -/
def RoundsKept (a b : List Task) : Prop := ∀ j, (b.getD j default).round = (a.getD j default).round

theorem RoundsKept.refl (a : List Task) : RoundsKept a a := fun _ => rfl

theorem RoundsKept.of_eq {a b : List Task} (h : b = a) : RoundsKept a b := h ▸ RoundsKept.refl a

theorem RoundsKept.trans {a b c : List Task} (h1 : RoundsKept a b) (h2 : RoundsKept b c) : RoundsKept a c :=
  fun j => (h2 j).trans (h1 j)

theorem RoundsKept.ite {a b d : List Task} {c : Prop} [Decidable c] (h1 : RoundsKept a b) (h2 : RoundsKept a d) :
    RoundsKept a (if c then b else d) := by
  split
  · exact h1
  · exact h2

theorem RoundsKept.put {a : List Task} {k : Nat} {u : Task} (h : u.round = (a.getD k default).round) :
    RoundsKept a (putTask a k u) := by
  intro j
  by_cases hj : j = k
  · subst hj
    by_cases hlt : j < a.length
    · rw [getD_putTask_self hlt]; exact h
    · rw [show putTask a j u = a from List.set_eq_of_length_le (Nat.le_of_not_lt hlt)]
  · simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]

theorem holdRetro_round (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    ∃ u : Task, u.round = t.round ∧ (holdRetro st ti t hold ended).s.tasks = putTask st.s.tasks ti u := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  split
  · exact ⟨{ t with state := TaskHeldForChildren, retroHeldTold := sortStrings (t.retroHeldTold ++ [hold.code]) },
      rfl, by tasks_kept⟩
  · exact ⟨{ t with state := TaskHeldForChildren }, rfl, by tasks_kept⟩

theorem awaitChildren_round (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) :
    ∃ u : Task, u.round = t.round ∧ (awaitChildren st ti t mb c reason ended).s.tasks = putTask st.s.tasks ti u := by
  refine ⟨{ t with state := TaskAwaitingChildren }, rfl, ?_⟩
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  tasks_kept

theorem holdsStart_rounds (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hr : t.round = (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).round) :
    RoundsKept st.s.tasks (holdsStart st t mb c reason ended).2.s.tasks := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  split
  · obtain ⟨u, hu, h⟩ := holdRetro_round st (taskIndex st.s.tasks t.id).1 t _ ended
    rw [h]
    exact RoundsKept.put (hu.trans hr)
  · split
    · obtain ⟨u, hu, h⟩ := awaitChildren_round st (taskIndex st.s.tasks t.id).1 t mb c reason ended
      rw [h]
      exact RoundsKept.put (hu.trans hr)
    · split
      · exact RoundsKept.put hr
      · exact RoundsKept.refl _

theorem enterReady_rounds (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (hr : t.round = (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).round) :
    RoundsKept st.s.tasks (enterReady st t step claim mb c reason ended fromAgent failed).s.tasks := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind, Rows.ite_s_tasks,
    Rows.ite_id_s_tasks, ite_self, Rows.emit_tasks, Rows.tellEnded_tasks, Rows.owe_tasks,
    Rows.rememberRunningAgent_tasks, Rows.mootOwed_tasks, Rows.mootAgentTask_tasks, Rows.takeMerge_tasks]
  repeat' (first | apply RoundsKept.ite | exact RoundsKept.refl _ | exact RoundsKept.put hr)

/-- `enter` keeps each task's round where the task it enters is given with its round (`Rows.enter_frame`'s
counterpart for the round). -/
theorem enter_rounds (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : Rows.key t = Rows.key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (hr : t.round = (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).round) :
    RoundsKept st.s.tasks (enter st t mb c reason ended).s.tasks := by
  have h1 := Rows.holdsStart_frame (forgetRunningAgent st t.id) t mb c reason ended
    (by rw [Rows.forgetRunningAgent_tasks]; exact hk)
  have h1r := holdsStart_rounds (forgetRunningAgent st t.id) t mb c reason ended
    (by rw [Rows.forgetRunningAgent_tasks]; exact hr)
  rw [Rows.forgetRunningAgent_tasks] at h1 h1r
  unfold enter
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c reason ended = p at h1 h1r ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 h1r ⊢
  have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := h1.taskIndex t.id
  have hself := Rows.taskIndex_getD_self st2.s.tasks t.id
  rw [hi] at hself
  rw [hi]
  split
  · rw [Rows.rememberHeldRetroAgent_tasks]; exact h1r
  · apply h1r.trans
    split
    · apply RoundsKept.of_eq
      simp only [Rows.tellEnded_tasks]
    · split
      · split
        all_goals
          simp only [Rows.tellEnded_tasks, Rows.waitAgent_tasks, Rows.mootOwed_tasks]
          rw [hself]
          exact RoundsKept.put rfl
      · have := enterReady_rounds st2 (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
          (stepAt (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»).1
          (claimOf st2.s (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»)
          mb c reason ended false default (by rw [hself])
        rw [Rows.afterEntry_tasks]; exact this

/-- The task `enter` enters, put at its index `i` of `B`, keeps the round it is given. -/
theorem enter_round_at {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hti : (taskIndex B.s.tasks T'.id).1 = i) (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    ((enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s.tasks.getD i default).round =
      T'.round := by
  have hti' : (taskIndex (B.s.tasks.set i T') T'.id).1 = i := by
    rw [taskIndex_set hidB, hti]
  have h := enter_rounds { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended
    (by show Rows.key T' = Rows.key ((B.s.tasks.set i T').getD (taskIndex (B.s.tasks.set i T') T'.id).1 default)
        rw [hti', getD_set_self_proof hlt])
    (by show T'.round = ((B.s.tasks.set i T').getD (taskIndex (B.s.tasks.set i T') T'.id).1 default).round
        rw [hti', getD_set_self_proof hlt]) i
  rw [h]
  show ((B.s.tasks.set i T').getD i default).round = T'.round
  rw [getD_set_self_proof hlt]

set_option maxHeartbeats 4000000 in
/-- What `enter` makes of the stepping `B` when it puts `T'` at index `i` and enters its place. -/
theorem enters {B : Stepping} {i : Nat} {T' : Task}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (fresh : Bool := false) :
    let X : Stepping := { B with s.tasks := B.s.tasks.set i T' }
    let E := enter X T' mb c reason ended fresh
    E.s.applied = B.s.applied ∧ E.s.movedAt = B.s.movedAt ∧ E.s.attests = B.s.attests ∧
      Entry B i T' mb c reason ended [] E.s E.effects fresh := by
  intro X E
  have hti' : (taskIndex X.s.tasks T'.id).1 = i := by
    show (taskIndex (B.s.tasks.set i T') T'.id).1 = _
    rw [taskIndex_set hidB, hti]
  obtain ⟨hsa, hsm, -⟩ := enter_append X T' mb c reason ended fresh
  have hsat := enter_attests X T' mb c reason ended fresh
  refine ⟨hsa, hsm, hsat, ?_⟩
  have hbusyF := agentBusy_forgetRunningAgent X T'
  obtain ⟨ra, hra⟩ : ∃ ra, leftAgents B.s T'.id = ra := ⟨_, rfl⟩
  have hF : forgetRunningAgent X T'.id = { X with s.runningAgents := ra } := by
    rw [← hra]; exact forgetRunningAgent_left X T'.id
  rw [hF] at hbusyF
  have hEF' : ∀ Y : Stepping, clearSignOff { X with s.runningAgents := ra } T' = Y →
      E = if (holdsStart Y T' mb c ended reason).1 = true then
          rememberHeldRetroAgent (holdsStart Y T' mb c ended reason).2 T'.id
        else enterRest (holdsStart Y T' mb c ended reason).2
          ((holdsStart Y T' mb c ended reason).2.s.tasks.getD
            (taskIndex (holdsStart Y T' mb c ended reason).2.s.tasks T'.id).1 default) mb c reason ended fresh := by
    intro Y hY
    show enter X T' mb c reason ended fresh = _
    rw [enter_eq X T' mb c reason ended fresh, hF, hY]
  -- The entry's first step clears the earlier visit's sign-off (`clearSignOff`): it writes the rows alone, to `rows`.
  obtain ⟨rows, hC⟩ : ∃ rows, clearSignOff { X with s.runningAgents := ra } T' =
      { X with s.runningAgents := ra, s.rows := rows } := clearSignOff_eq _ _
  have hrows := clearSignOff_rows { X with s.runningAgents := ra } T'
  rw [hC] at hrows
  dsimp only at hrows
  have htiF : (taskIndex ({ X with s.runningAgents := ra } : Stepping).s.tasks T'.id).1 = i := hti'
  have hch : childrenHold { X with s.runningAgents := ra } T' ended.phase = childrenHold B T' ended.phase := by
    simp only [childrenHold, X, List.length_set]
  have hrh : retroHoldOf ({ X with s.runningAgents := ra } : Stepping).s T' = retroHoldOf B.s T' := rfl
  have htiR : (taskIndex ({ X with s.runningAgents := ra, s.rows := rows } : Stepping).s.tasks T'.id).1 = i := hti'
  have hchR : childrenHold { X with s.runningAgents := ra, s.rows := rows } T' ended.phase =
      childrenHold B T' ended.phase := by
    simp only [childrenHold, X, List.length_set]
  have hrhR : retroHoldOf ({ X with s.runningAgents := ra, s.rows := rows } : Stepping).s T' = retroHoldOf B.s T' :=
    rfl
  unfold Entry
  dsimp only
  rw [hra]
  rcases hr : (retroHoldOf B.s T').2 with _ | _
  · rcases hcw : childrenHold B T' ended.phase with _ | _
    · by_cases hacc0 : ((stepAt T' T'.«at»).1.phase == Accepting) = true
      · -- The owner's acceptance, its earlier visit's sign-off cleared.
        have hYti : (taskIndex (B.s.tasks.set i T') T'.id).1 = i := hti'
        have hE : E = enterRest { X with s.runningAgents := ra, s.rows := rows }
            ((B.s.tasks.set i T').getD (taskIndex (B.s.tasks.set i T') T'.id).1 default) mb c reason ended fresh := by
          have hnr : ¬ HoldPoint T' := by
            rintro (h | ⟨h, _⟩) <;> rw [h] at hacc0 <;> exact absurd hacc0 (by decide)
          have hhb : (heldBefore T').2 = false := by
            cases h : (heldBefore T').2
            · rfl
            · exact absurd ((heldBefore_iff_holdPoint T').1 h) hnr
          rw [hEF' _ hC, holdsStart_none htiR (by rw [hrhR, hr]) (by rw [hchR, hcw])]
          (simp only [hhb, Bool.false_and, Bool.false_eq_true, ↓reduceIte]) <;> rfl
        rw [hYti, getD_set_self_proof hlt, enterRest_accepting _ _ _ _ _ _ hacc0, tellEnded_spec] at hE
        subst hrows
        refine ⟨fun h => by simp at h, fun _ h => by simp at h, fun _ _ _ => entryOutput_of_eq ?_ ?_,
          fun _ _ hna _ => absurd (by simpa using hacc0) hna,
          fun _ _ hna _ _ => absurd (by simpa using hacc0) hna,
          fun _ _ hna _ _ _ => absurd (by simpa using hacc0) hna,
          fun _ _ hna _ _ _ => absurd (by simpa using hacc0) hna⟩
        all_goals rw [hE]
        all_goals rfl
      have hEF := hEF' _ (clearSignOff_of_ne _ _ (by simpa using hacc0))
      obtain ⟨TT, hTTdef⟩ : ∃ TT : List Task,
          TT = if ((heldBefore T').2 && T'.retroHeldTold != []) = true then
            X.s.tasks.set i { T' with retroHeldTold := [] } else X.s.tasks := ⟨_, rfl⟩
      have hst : holdsStart { X with s.runningAgents := ra } T' mb c ended reason =
          (false, { X with s.runningAgents := ra, s.tasks := TT }) := by
        rw [holdsStart_none htiF (by rw [hrh, hr]) (by rw [hch, hcw]), hTTdef]
        split <;> rfl
      have hE : E = enterRest { X with s.runningAgents := ra, s.tasks := TT }
          (TT.getD (taskIndex TT T'.id).1 default) mb c reason ended fresh := by
        rw [hEF, hst]
        rfl
      have hTT : TT = B.s.tasks.set i (if HoldPoint T' then { T' with retroHeldTold := [] } else T') := by
        rw [hTTdef]
        by_cases h1 : HoldPoint T'
        · have hp : (heldBefore T').2 = true := (heldBefore_iff_holdPoint T').2 h1
          by_cases h2 : T'.retroHeldTold = []
          · have : { T' with retroHeldTold := [] } = T' := by cases T'; simp_all
            simp [h1, hp, h2, this, X]
          · simp [h1, hp, h2, X, List.set_set]
        · have hp : (heldBefore T').2 = false := by
            cases h : (heldBefore T').2
            · rfl
            · exact absurd ((heldBefore_iff_holdPoint T').1 h) h1
          simp [h1, hp, X]
      subst hTT
      have hwid : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').id = T'.id := by
        split <;> rfl
      have hYti : (taskIndex (B.s.tasks.set i
          (if HoldPoint T' then { T' with retroHeldTold := [] } else T')) T'.id).1 = i := by
        have h1 := taskIndex_set (l := B.s.tasks) (i := i)
          (x := if HoldPoint T' then { T' with retroHeldTold := [] } else T') (hidB.trans hwid.symm)
        rw [hwid] at h1
        rw [h1]
        exact hti
      have hbY := hbusyF (B.s.tasks.set i (if HoldPoint T' then { T' with retroHeldTold := [] } else T'))
        (stepAt T' T'.«at»).1
        (claimOf { B.s with tasks := B.s.tasks.set i (if HoldPoint T' then { T' with retroHeldTold := [] }
          else T') } T' T'.«at»)
      rw [hYti, getD_set_self_proof hlt] at hE
      generalize hW : (if HoldPoint T' then { T' with retroHeldTold := [] } else T') = W at hE hYti hbY hwid ⊢
      have hWat : W.«at» = T'.«at» := by rw [← hW]; split <;> rfl
      have hWst : ∀ p, stepAt W p = stepAt T' p := by intro p; rw [← hW]; split <;> rfl
      have hWcl : ∀ (s0 : State) p, claimOf s0 W p = claimOf s0 T' p := by
        intro s0 p; rw [← hW]; split <;> rfl
      have hWbusy : ∀ (s0 : State) st0 cl, agentBusy s0 W st0 cl = agentBusy s0 T' st0 cl := by
        intro s0 st0 cl; rw [← hW]; split <;> rfl
      have hWrow : ∀ (s0 : State) st0, enteredRow s0 W st0 = enteredRow s0 T' st0 := by
        intro s0 st0; rw [← hW]; split <;> rfl
      have hWre : W.reruns = T'.reruns := by rw [← hW]; split <;> rfl
      have hWt : ∀ s0 : State, takesMergeNow s0 W = takesMergeNow s0 T' := fun s0 => by
        rw [← hW]; split <;> rfl
      by_cases hacc : ((stepAt T' T'.«at»).1.phase == Accepting) = true
      · exact absurd hacc hacc0
      · -- A step's start.
        have hacc' : ((stepAt T' T'.«at»).1.phase == Accepting) = false := by simpa using hacc
        have haccW : ((stepAt W W.«at»).1.phase == Accepting) = false := by rw [hWat, hWst]; exact hacc'
        have hYtiW : (taskIndex (B.s.tasks.set i W) W.id).1 = i := by rw [hwid]; exact hYti
        refine ⟨fun h => by simp at h, fun _ h => by simp at h,
          fun _ _ h => by rw [h] at hacc'; exact absurd hacc' (by decide), ?_, ?_, ?_, ?_⟩
        · -- The step's agent is busy.
          intro _ _ _ hb
          have hbW : agentBusy ({ X with s.runningAgents := ra, s.tasks := B.s.tasks.set i W } : Stepping).s W
              (stepAt W W.«at»).1
              (claimOf ({ X with s.runningAgents := ra, s.tasks := B.s.tasks.set i W } : Stepping).s W W.«at») =
              true := by
            rw [hWat, hWst, hWcl, hWbusy]
            exact hbY.trans ((agentBusy_iff _ _ _ _).1 hb)
          rw [enterRest_busy _ W mb c reason ended haccW hbW, waitAgent_eq, waitAgent_agentWaiters,
            tellEnded_spec] at hE
          simp only [hWst, hWcl, hWrow] at hE
          rw [← hwid, ← hWat]
          refine entryOutput_of_eq ?_ ?_
          · rw [hE] <;> entry_state hYtiW
          · rw [hE] <;> entry_close hYtiW
        all_goals
          intro _ _ _ hb
          have hbW : agentBusy ({ X with s.runningAgents := ra, s.tasks := B.s.tasks.set i W } : Stepping).s W
              (stepAt W W.«at»).1
              (claimOf ({ X with s.runningAgents := ra, s.tasks := B.s.tasks.set i W } : Stepping).s W W.«at») =
              false := by
            rw [hWat, hWst, hWcl, hWbusy]
            exact hbY.trans (Bool.eq_false_iff.2 fun h => hb ((agentBusy_iff _ _ _ _).2 h))
          rw [enterRest_ready _ W mb c reason ended haccW hbW] at hE
          simp only [hWst, hWcl] at hE
          rw [← hwid, ← hWat]
        · -- The merge is taken: the task stands verifying, so `afterEntry` does nothing.
          intro ht
          rw [enterReady_take ({ X with s.runningAgents := ra, s.tasks := B.s.tasks.set i W } : Stepping) W _ _ mb c
            reason ended ht, afterEntry_takeMerge] at hE
          case hu => rfl
          case hf =>
            show (taskIndex (B.s.tasks.set i W) W.id).2 = true
            exact taskIndex_found_of (by rw [List.length_set]; exact hlt) (by rw [getD_set_self_proof hlt])
          rw [takeMerge_eq, tellEnded_spec] at hE
          simp only [hWst, hWcl, hWrow] at hE
          refine entryOutput_of_eq ?_ ?_
          · rw [hE] <;> entry_state hYtiW
          · rw [hE] <;> entry_close hYtiW
        · -- The merge is already in the issue's base, then `afterEntry`.
          intro ht hm
          rw [enterReady_mergedBase ({ X with s.runningAgents := ra, s.tasks := B.s.tasks.set i W } : Stepping) W _ _
            mb c reason ended ht hm, tellEnded_spec] at hE
          simp only [hWst, hWcl, hWrow] at hE
          refine afterOutput_of_eq ?_ ?_ ?_ hE hwid hWre
          · entry_state hYtiW
          · entry_close hYtiW
          · rfl
        · -- The new entry is owed, then `afterEntry`.
          intro ht hm
          rw [enterReady_owe ({ X with s.runningAgents := ra, s.tasks := B.s.tasks.set i W } : Stepping) W _ _ mb c
            reason ended ht hm] at hE
          simp only [hWst, hWcl, hWrow] at hE
          cases hch : ((stepAt T' W.«at»).1.phase == Merging && onMainByOwnPullRequest W)
          · simp only [X, hch, Bool.false_eq_true, ↓reduceIte] at hE ⊢
            rw [rememberRunningAgent_started, tellEnded_spec, startedAgents_id _ _ hwid hWat] at hE
            refine afterOutput_of_eq ?_ ?_ ?_ hE hwid hWre
            · entry_state hYtiW
            · entry_close hYtiW
            · rfl
          · simp only [X, hch, ↓reduceIte] at hE ⊢
            rw [rememberRunningAgent_started, tellEnded_spec, startedAgents_id _ _ hwid hWat] at hE
            refine afterOutput_of_eq ?_ ?_ ?_ hE hwid hWre
            · entry_state hYtiW
            · entry_close hYtiW
            · rfl
    · -- The wait on open children, the earlier visit's sign-off cleared where its step is the acceptance.
      have hE : E = rememberHeldRetroAgent
          (awaitChildren { X with s.runningAgents := ra, s.rows := rows } i T' mb c ended reason) T'.id := by
        rw [hEF' _ hC, holdsStart_children htiR (by rw [hrhR, hr]) (by rw [hchR, hcw])]
        rfl
      obtain ⟨cs, hA⟩ := awaitChildren_eq { X with s.runningAgents := ra, s.rows := rows } i T' mb c ended
        (reason := reason)
      have hcs : cs = childKeys B.s.openChildren := by
        have := awaitChildren_keys { X with s.runningAgents := ra, s.rows := rows } i T' mb c ended
          (reason := reason)
        rw [hA] at this
        exact this
      subst hcs
      have hheld : ((awaitChildren { X with s.runningAgents := ra, s.rows := rows } i T' mb c ended reason).s.tasks.getD
          (taskIndex (awaitChildren { X with s.runningAgents := ra, s.rows := rows } i T' mb c ended reason).s.tasks
            T'.id).1 default).state ≠ TaskHeldForChildren := by
        rw [hA]
        show (((B.s.tasks.set i T').set i { T' with state := TaskAwaitingChildren }).getD
          (taskIndex ((B.s.tasks.set i T').set i { T' with state := TaskAwaitingChildren }) T'.id).1
            default).state ≠ TaskHeldForChildren
        rw [List.set_set, show T'.id = ({ T' with state := TaskAwaitingChildren } : Task).id from rfl,
          taskIndex_set (by rw [hidB]), ← show T'.id = ({ T' with state := TaskAwaitingChildren } : Task).id from rfl,
          hti, getD_set_self_proof hlt]
        show TaskAwaitingChildren ≠ TaskHeldForChildren
        decide
      rw [rememberHeldRetroAgent_other _ _ hheld, hA] at hE
      subst hrows
      refine ⟨fun h => by simp at h, fun _ _ => entryOutput_of_eq ?_ ?_,
        fun _ h => by simp at h, fun _ h => by simp at h, fun _ h => by simp at h,
        fun _ h => by simp at h, fun _ h => by simp at h⟩
      all_goals rw [hE]
      all_goals first
        | rfl
        | (simp only [X, List.set_set]; done)
        | (simp only [X, List.set_set]; rfl)
  · -- The retro's hold: at a retro or a merge, where the entry clears no sign-off.
    have hnaccR : (stepAt T' T'.«at»).1.phase ≠ Accepting := by
      have hhb : (heldBefore T').2 = true := by
        cases h : (heldBefore T').2
        · unfold retroHoldOf at hr
          simp [h] at hr
        · rfl
      rcases (heldBefore_iff_holdPoint T').1 hhb with h | ⟨h, _⟩ <;> rw [h] <;> decide
    have hE : E = rememberHeldRetroAgent
        (holdRetro { X with s.runningAgents := ra } i { T' with retroHeldMovedBack := mb } (retroHoldOf B.s T').1
          ended) T'.id := by
      rw [hEF' _ (clearSignOff_of_ne _ _ hnaccR), holdsStart_retro htiF (by rw [hrh, hr])]
      rfl
    have hheldF : ∀ (H : Task) (q : Stepping), H.id = T'.id → H.state = TaskHeldForChildren →
        q.s.tasks = B.s.tasks.set i H → (rememberHeldRetroAgent q T'.id).s.runningAgents = heldRetroAgents q.s H := by
      intro H q hid hs hq
      have hidH : (B.s.tasks.getD i default).id = H.id := hidB.trans hid.symm
      have hti2 : (taskIndex q.s.tasks T'.id).1 = i := by
        rw [hq, ← hid, taskIndex_set hidH, hid]
        exact hti
      refine rememberHeldRetroAgent_agents q T'.id H ?_ ?_ hs
      · rw [hq]
        exact taskIndex_found_of (by rw [List.length_set]; exact hlt) (by rw [getD_set_self_proof hlt]; exact hid)
      · rw [hti2, hq, getD_set_self_proof hlt]
    obtain ⟨H, hHdef⟩ : ∃ H : Task, H = { T' with
        state := TaskHeldForChildren,
        retroHeldTold := if (!T'.retroHeldTold.contains (retroHoldOf B.s T').1.code) = true then
          sortStrings (T'.retroHeldTold ++ [(retroHoldOf B.s T').1.code]) else T'.retroHeldTold,
        retroHeldMovedBack := mb } := ⟨_, rfl⟩
    have hHt : (holdRetro { X with s.runningAgents := ra } i { T' with retroHeldMovedBack := mb }
        (retroHoldOf B.s T').1 ended).s.tasks = B.s.tasks.set i H := by
      rw [hHdef, holdRetro_eq]
      dsimp only
      split <;> simp only [tellEnded_spec, emit_eq] <;> exact List.set_set ..
    obtain ⟨ra', hra'⟩ := rememberHeldRetroAgent_eq
      (holdRetro { X with s.runningAgents := ra } i { T' with retroHeldMovedBack := mb } (retroHoldOf B.s T').1 ended)
      T'.id
    have hra'v := hheldF H
      (holdRetro { X with s.runningAgents := ra } i { T' with retroHeldMovedBack := mb } (retroHoldOf B.s T').1 ended)
      (by rw [hHdef]) (by rw [hHdef]) hHt
    rw [hra'] at hra'v
    simp only at hra'v
    subst hra'v hHdef
    rw [hra', holdRetro_eq, tellEnded_spec] at hE
    by_cases hf : (!T'.retroHeldTold.contains (retroHoldOf B.s T').1.code) = true
    · simp only [hf, ↓reduceIte] at hE ⊢
      refine ⟨fun _ => entryOutput_of_eq ?_ ?_, fun h => by simp at h, fun h => by simp at h,
        fun h => by simp at h, fun h => by simp at h, fun h => by simp at h, fun h => by simp at h⟩
      all_goals rw [hE]
      all_goals first
        | rfl
        | (simp only [X, List.set_set, emit_eq]; done)
        | (simp only [X, List.set_set, emit_eq]; rfl)
    · have hf0 : (!T'.retroHeldTold.contains (retroHoldOf B.s T').1.code) = false := by simpa using hf
      simp only [hf0, Bool.false_eq_true, ↓reduceIte] at hE ⊢
      refine ⟨fun _ => entryOutput_of_eq ?_ ?_, fun h => by simp at h, fun h => by simp at h,
        fun h => by simp at h, fun h => by simp at h, fun h => by simp at h, fun h => by simp at h⟩
      all_goals rw [hE]
      all_goals first
        | rfl
        | (simp only [X, List.set_set, List.append_nil]; done)
        | (simp only [X, List.set_set, List.append_nil]; rfl)

/-- What `enter` makes of the stepping `B` a move starts at, at the end of the move, before the attestations
settle. At a reviewer's completion the task it enters holds no round (`T'.round = 0`, the completion cleared it), so
the end of the round obligation ends none (`EndsNoRound`). -/
theorem enters_from {B : Stepping} {T' : Task}
    (hidB : (B.s.tasks.getD (Case.index s r) default).id = T'.id)
    (hti : (taskIndex B.s.tasks T'.id).1 = Case.index s r) (hlt : Case.index s r < B.s.tasks.length)
    (mb : Bool) (reason : String) (endE : Effect) (hT0 : Case.stands s r = Reviewing → T'.round = 0) :
    let X : Stepping := { B with s.tasks := B.s.tasks.set (Case.index s r) T' }
    let S := preSettle s t r (enter X T' mb (carried s t r) reason (ended s t r)) endE
    S.s.applied = B.s.applied ∧ S.s.movedAt = B.s.movedAt ∧ S.s.attests = B.s.attests ∧
      EntersFrom B s t r S.s S.effects T' mb reason (endE :: rated s t r ++ waitRead s t r) := by
  intro X S
  obtain ⟨ha, hm, hat, hE⟩ := enters (B := B) hidB hti hlt mb (carried s t r) reason (ended s t r)
  have h0 : EndsNoRound s r (enter X T' mb (carried s t r) reason (ended s t r)) := endsNoRound_zero fun hv =>
    (enter_round_at hidB hti hlt mb (carried s t r) reason (ended s t r)).trans (hT0 hv)
  have hS : S = emitAll (enter X T' mb (carried s t r) reason (ended s t r))
      (endE :: rated s t r ++ waitRead s t r) :=
    preSettle_eq _ _ h0
  rw [emitAll_stamped] at hS
  rw [hS]
  exact ⟨ha, hm, hat, enters_extend _ hE⟩

/-- info: 'Workflow.enters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enters

end



section
variable {s : State} {t : Core.Time} {r : Report}

theorem lateReview_off (ha : s.attests = false) :
    lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
  simp [lateReviewReport, ha]

theorem stands_beq {X : Phase} (h : Case.stands s r = X) (Y : Phase) : (Case.stands s r == Y) = (X == Y) := by
  rw [h]

theorem takenR_off (h : Case.stands s r ≠ Reviewing) : takenR s t r = taken0 s t r := by
  simp [takenR, h]

theorem takenR_rev (h : Case.stands s r = Reviewing) :
    takenR s t r = (clearRound (taken0 s t r) (Case.index s r)).2 := by
  simp [takenR, h]

theorem takenR_getD (hlt : Case.index s r < s.tasks.length) :
    (takenR s t r).s.tasks.getD (Case.index s r) default = roundTask s r := by
  unfold takenR roundTask
  by_cases h : Case.stands s r = Reviewing
  · simp only [h, ↓reduceIte]
    exact getD_set_self_proof hlt
  · simp only [h, ↓reduceIte]
    rfl

theorem takenR_ids : (takenR s t r).s.tasks.map (·.id) = s.tasks.map (·.id) := by
  unfold takenR
  split
  · exact (clearRound_tasks (taken0 s t r) (Case.index s r)).ids
  · rfl

theorem takenR_length : (takenR s t r).s.tasks.length = s.tasks.length := by
  simpa using congrArg List.length (takenR_ids (s := s) (t := t) (r := r))

theorem takenR_taskIndex (id : String) : taskIndex (takenR s t r).s.tasks id = taskIndex s.tasks id :=
  Rows.taskIndex_of_ids id takenR_ids

theorem takenR_s : (takenR s t r).s = { (taken0 s t r).s with tasks := (takenR s t r).s.tasks } ∧
    (takenR s t r).effects = closes s r ∧ (takenR s t r).«at» = t := by
  unfold takenR
  split <;> exact ⟨rfl, rfl, rfl⟩

theorem takenR_attests : (takenR s t r).s.attests = s.attests := by
  rw [takenR_s.1]
  rfl

theorem roundTask_id : (roundTask s r).id = (Case.task s r).id := by
  unfold roundTask; split <;> rfl

theorem roundTask_round (h : Case.stands s r = Reviewing) : (roundTask s r).round = 0 := by
  simp [roundTask, h]

theorem roundTask_standing : standing (roundTask s r) = Case.stands s r := by
  unfold roundTask; split <;> rfl

theorem roundTask_onMain : onMain (roundTask s r) = onMain (Case.task s r) := by
  unfold roundTask; split <;> rfl

theorem roundTask_targetOf (rt : Int64) : targetOf (roundTask s r) rt = targetOf (Case.task s r) rt := by
  unfold roundTask; split <;> rfl

/-- The review round reads no task's round, on the taken step with the task's round cleared. -/
theorem reviewRound_clear (row : Row) (at' : Core.Time) :
    reviewRound (clearRound (taken0 s t r) (Case.index s r)).2.s { Case.task s r with round := 0 } row at' =
      reviewRound (taken0 s t r).s (Case.task s r) row at' := by
  rw [clearRound_state]
  rfl

/-- The review round reads no task's round: on the taken step with the task's round cleared it reads as on the input. -/
theorem reviewRound_takenR (h : Case.stands s r = Reviewing) (hlt : Case.index s r < s.tasks.length) (row : Row)
    (at' : Core.Time) :
    reviewRound (takenR s t r).s ((takenR s t r).s.tasks.getD (Case.index s r) default) row at' =
      reviewRound s (Case.task s r) row at' := by
  rw [takenR_getD hlt, takenR_rev h]
  unfold roundTask
  rw [if_pos h]
  rfl

/-- A valid passing report moves on from the taken step (rule 17), at a reviewer's completion with its task's round
cleared (`takenR`). -/
theorem afterTaken_moves (hv : Valid s r) (ha : s.attests = false) (hp : Passing s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn (takenR s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := by
  have hc : Case.current s r = true := hv.2
  have hl := lateReview_off (r := r) ha
<<<<<<< HEAD
  rcases hp with h | h | ⟨h, hlm, hg⟩ | ⟨h, hpass⟩ | ⟨h, hround⟩
  · rw [afterTaken_planning hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
      (by rw [stands_beq h, stands_beq h]; decide), takenSt_off ha (by rw [stands_beq h]; decide),
      takenR_off (by rw [h]; decide)]
  · rw [afterTaken_planning hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
      (by rw [stands_beq h, stands_beq h]; decide), takenSt_off ha (by rw [stands_beq h]; decide),
      takenR_off (by rw [h]; decide)]
  · rw [afterTaken_implementing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
      (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide), takenR_off (by rw [h]; decide)]
||||||| merged common ancestors
  rcases hp with h | h | ⟨h, hlm, hg⟩ | ⟨h, hpass⟩ | ⟨h, hround⟩
  · rw [afterTaken_planning hc hl (by rw [stands_beq h, stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide)]
  · rw [afterTaken_planning hc hl (by rw [stands_beq h, stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide)]
  · rw [afterTaken_implementing hc hl (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide)]
=======
  rcases hp with h | h | ⟨h, hlm, hg⟩ | ⟨h, hpass, hi⟩ | ⟨h, hround⟩
  · rw [afterTaken_planning hc hl (by rw [stands_beq h, stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide)]
  · rw [afterTaken_planning hc hl (by rw [stands_beq h, stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide)]
  · have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide
    rw [afterTaken_implementing hc hl hpl h, takenSt_off_unreviewed ha (by simp [reviewsReportStep, h])]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    have hg' : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = false := by
      simpa [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] using hg
    simp only [hg', hlm, Bool.false_eq_true, ↓reduceIte]
  · have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
<<<<<<< HEAD
    have hi : (Case.stands s r == Implementing) = false := by
      rcases h with h | h <;> rw [stands_beq h] <;> decide
    have hr : Case.rerun s r = false := by
      rcases h with h | h <;> exact rerun_of_stands h (by decide)
    have hnv : (Case.stands s r == Reviewing) = false := by
      rcases h with h | h <;> rw [stands_beq h] <;> decide
    rw [afterTaken_testing hc hl hr hnv hpl hi ht, stepTaken_off ha hc, takenR_off (by simpa using hnv)]
||||||| merged common ancestors
    have hi : (Case.stands s r == Implementing) = false := by
      rcases h with h | h <;> rw [stands_beq h] <;> decide
    rw [afterTaken_testing hc hl hpl hi ht, stepTaken_off ha hc]
=======
    rw [afterTaken_testing hc hl hpl hi ht, stepTaken_off ha hc]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    simp only [hpass, beq_self_eq_true, ↓reduceIte]
  · obtain ⟨hlt, -⟩ := hv.found
    rw [afterTaken_reviewing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h, stands_beq h]; decide)
      (by rw [stands_beq h]; decide) (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide), ← takenR_rev h,
      settleRound_approved (by rw [takenR_attests]; exact ha)
        (by rw [takenR_getD hlt]; exact reviewRerun_of_reviewing (roundTask_standing.trans h))
        (by rw [reviewRound_takenR h hlt]; exact RoundRules.copy_outcome hround)]

theorem report_finish0 {E : Stepping} {endE : Effect}
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emit E endE).2)) (hv : Valid s r) :
    report s t r = finish s t r E endE := by
  rw [report_afterTaken hv.1, h]
  rfl

<<<<<<< HEAD
||||||| merged common ancestors
/-- Clause 7: a valid passing report moves its task on. -/
theorem clause7 (hv : Valid s r) (ha : s.attests = false) (hp : Passing s t r) :
    TakenBase s t r (report s t r).1 ∧ Advances s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨hlt, hti⟩ := hv.found
  have hm := afterTaken_moves hv ha hp
  rw [moveOn_off (st := taken0 s t r) (by exact ha) (by exact hlt), workedEnd_worked] at hm
  unfold Advances AdvancesFrom MovesOnFrom
  dsimp only
  by_cases hd : (Case.task s r).«at» + 1 > Int64.ofNat (Case.task s r).line.length
  · have hd' : ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).«at» + 1 >
        Int64.ofNat ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).line.length := hd
    simp only [hd', ↓reduceIte, tellEnded_eq _ ended_kind] at hm
    rw [forgetRunningAgent_spec] at hm
    have hr := report_finish0 hm hv
    obtain ⟨⟨L, hL⟩, rest, hrest, hmap⟩ := finish_of hr (by exact ha)
    rw [hL]
    refine ⟨⟨rfl, rfl⟩, fun _ => ⟨?_, rfl, rfl, rfl, ?_⟩, fun h => absurd hd h⟩
    · show s.tasks.set (Case.index s r) _ = s.tasks.set (Case.index s r) _
      have hdone : doneState (taken0 s t r).s { Case.task s r with wait := "" } = TaskDone := by
        simp [doneState, taken0, ha]
      rw [hdone]
      rfl
    · unfold Same
      rw [hrest]
      simp [hmap, unId, emit_eq, noticeOf, endStepOf, taken0, Leaves]
  · have hd' : ¬ ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).«at» + 1 >
        Int64.ofNat ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).line.length := hd
    simp only [hd', ↓reduceIte] at hm
    have hr := report_finish0 hm hv
    obtain ⟨h1, h2, h3, he⟩ := enters_from (t := t)
      (B := Leaves (taken0 s t r) (Case.task s r).id (Case.task s r).«at»)
      (T' := { Case.task s r with wait := "", «at» := (Case.task s r).«at» + 1 }) rfl
      (by show (taskIndex s.tasks (Case.task s r).id).1 = _; rw [hti]) hlt false ""
      { (default : Effect) with kind := EffectEndStep, step := { worked s t r with result := ResultPassed } }
    have hr' := hr.trans (settleStep_pre (by exact h3.trans ha))
    rw [hr']
    exact ⟨⟨h1, h2⟩, fun h => absurd h hd, fun _ => he⟩

/-- A valid failed report returns its task's work from the taken step (rule 17, "To return"). -/
theorem afterTaken_fails (hv : Valid s r) (ha : s.attests = false) (hf : Failed s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (returnWork (taken0 s t r) (Case.index s r) (failRt s r) (carried s t r) (returnReason s t r)
        (ended s t r) (worked s t r))) := by
  have hc : Case.current s r = true := hv.2
  have hl := lateReview_off (r := r) ha
  rcases hf with ⟨h, hfail⟩ | ⟨h, hround, hm⟩
  · have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hi : (Case.stands s r == Implementing) = false := by
      rcases h with h | h <;> rw [stands_beq h] <;> decide
    have hnr : Case.stands s r ≠ Reviewing := by
      rcases h with h | h <;> rw [h] <;> decide
    rw [show failRt s r = r.returnTo by simp [failRt, hnr], afterTaken_testing hc hl hpl hi ht, stepTaken_off ha hc]
    have hfp : (VerdictFail == VerdictPass) = false := by decide
    simp only [hfail, hfp, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, returnReason, hnr]
  · rw [show failRt s r = 0 by simp [failRt, h],
      afterTaken_reviewing hc hl (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
        (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide),
      settleRound_rejected (by exact ha) (by exact hm) (by exact RoundRules.copy_outcome hround)]
    simp only [returnReason, h, ↓reduceIte] <;> rfl

=======
/-- Clause 7: a valid passing report moves its task on. -/
theorem clause7 (hv : Valid s r) (ha : s.attests = false) (hp : Passing s t r) :
    TakenBase s t r (report s t r).1 ∧ Advances s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨hlt, hti⟩ := hv.found
  have hm := afterTaken_moves hv ha hp
  rw [moveOn_off (st := taken0 s t r) (by exact ha) (by exact hlt), workedEnd_worked] at hm
  unfold Advances AdvancesFrom MovesOnFrom
  dsimp only
  by_cases hd : (Case.task s r).«at» + 1 > Int64.ofNat (Case.task s r).line.length
  · have hd' : ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).«at» + 1 >
        Int64.ofNat ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).line.length := hd
    simp only [hd', ↓reduceIte, tellEnded_eq _ ended_kind] at hm
    rw [forgetRunningAgent_spec] at hm
    have hr := report_finish0 hm hv
    obtain ⟨⟨L, hL⟩, rest, hrest, hmap⟩ := finish_of hr (by exact ha)
    rw [hL]
    refine ⟨⟨rfl, rfl⟩, fun _ => ⟨?_, rfl, rfl, rfl, ?_⟩, fun h => absurd hd h⟩
    · show s.tasks.set (Case.index s r) _ = s.tasks.set (Case.index s r) _
      have hdone : doneState (taken0 s t r).s { Case.task s r with wait := "" } = TaskDone := by
        simp [doneState, taken0, ha]
      rw [hdone]
      rfl
    · unfold Same
      rw [hrest]
      simp [hmap, unId, emit_eq, noticeOf, endStepOf, taken0, Leaves]
  · have hd' : ¬ ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).«at» + 1 >
        Int64.ofNat ({ (taken0 s t r).s.tasks.getD (Case.index s r) default with wait := "" } : Task).line.length := hd
    simp only [hd', ↓reduceIte] at hm
    have hr := report_finish0 hm hv
    obtain ⟨h1, h2, h3, he⟩ := enters_from (t := t)
      (B := Leaves (taken0 s t r) (Case.task s r).id (Case.task s r).«at»)
      (T' := { Case.task s r with wait := "", «at» := (Case.task s r).«at» + 1 }) rfl
      (by show (taskIndex s.tasks (Case.task s r).id).1 = _; rw [hti]) hlt false ""
      { (default : Effect) with kind := EffectEndStep, step := { worked s t r with result := ResultPassed } }
    have hr' := hr.trans (settleStep_pre (by exact h3.trans ha))
    rw [hr']
    exact ⟨⟨h1, h2⟩, fun h => absurd h hd, fun _ => he⟩

/-- A valid failed report returns its task's work from the taken step (rule 17, "To return"). -/
theorem afterTaken_fails (hv : Valid s r) (ha : s.attests = false) (hf : Failed s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (returnWork (taken0 s t r) (Case.index s r) (failRt s r) (carried s t r) (returnReason s t r)
        (ended s t r) (worked s t r))) := by
  have hc : Case.current s r = true := hv.2
  have hl := lateReview_off (r := r) ha
  rcases hf with ⟨h, hfail⟩ | ⟨h, hround, hm⟩
  · have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hi : (Case.stands s r == Implementing) = false := by
      rcases h with h | h <;> rw [stands_beq h] <;> decide
    have hnr : Case.stands s r ≠ Reviewing := by
      rcases h with h | h <;> rw [h] <;> decide
    have hi' := reportImplements_failed hi (by rw [hfail]; decide)
    rw [show failRt s r = r.returnTo by simp [failRt, hnr], afterTaken_testing hc hl hpl hi' ht, stepTaken_off ha hc]
    have hfp : (VerdictFail == VerdictPass) = false := by decide
    simp only [hfail, hfp, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, returnReason, hnr]
  · rw [show failRt s r = 0 by simp [failRt, h],
      afterTaken_reviewing hc hl (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
        (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide),
      settleRound_rejected (by exact ha) (by exact hm) (by exact RoundRules.copy_outcome hround)]
    simp only [returnReason, h, ↓reduceIte] <;> rfl

>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
/-- A step that stands at a phase of a step stands at a place of its line. -/
theorem stepAt_ok_of_standing {T : Task} {X : Phase} (h : standing T = X) (hX : X ≠ Admitted) (hH : X ≠ Held)
    (hA : X ≠ AwaitingChildren) (hV : X ≠ Verifying) (hD : X ≠ Done) : (stepAt T T.«at»).2 = true := by
  unfold standing at h
  split at h
  · rcases hs : stepAt T T.«at» with ⟨step, ok⟩
    rw [hs] at h
    cases ok
    · exact absurd h.symm hX
    · rfl
  · split at h
    · exact absurd h.symm hH
    · split at h
      · exact absurd h.symm hA
      · split at h
        · exact absurd h.symm hV
        · exact absurd h.symm hD

theorem at_ne_zero_of_stepAt {T : Task} (h : (stepAt T T.«at»).2 = true) : T.«at» ≠ 0 := by
  intro h0
  rw [h0] at h
  unfold stepAt at h
  rw [ite_eq_left (Bool.or_eq_true_iff.mpr (Or.inl (decide_eq_true (by decide))))] at h
  exact Bool.false_ne_true h

/-- A task that stands at a phase of a step stands at that step's phase. -/
theorem phase_of_standing {T : Task} {X : Phase} (h : standing T = X) (hX : X ≠ Admitted) (hH : X ≠ Held)
    (hA : X ≠ AwaitingChildren) (hV : X ≠ Verifying) (hD : X ≠ Done) : (stepAt T T.«at»).1.phase = X := by
  unfold standing at h
  split at h
  · rcases hs : stepAt T T.«at» with ⟨step, ok⟩
    rw [hs] at h
    cases ok
    · exact absurd h.symm hX
    · exact h
  · split at h
    · exact absurd h.symm hH
    · split at h
      · exact absurd h.symm hA
      · split at h
        · exact absurd h.symm hV
        · exact absurd h.symm hD

/-- The reported task of a report of a step's phase stands at a place of its line, at that phase. -/
theorem stands_step {X : Phase} (h : Case.stands s r = X) (hX : X ≠ Admitted) (hH : X ≠ Held)
    (hA : X ≠ AwaitingChildren) (hV : X ≠ Verifying) (hD : X ≠ Done) :
    (stepAt (Case.task s r) (Case.task s r).«at»).2 = true ∧
      (stepAt (Case.task s r) (Case.task s r).«at»).1.phase = X :=
  ⟨stepAt_ok_of_standing h hX hH hA hV hD, phase_of_standing h hX hH hA hV hD⟩

/-- A passing report's task stands at a place of its line. -/
theorem passing_step (hp : Passing s t r) : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true := by
  rcases hp with h | h | ⟨h, -⟩ | ⟨h | h, -⟩ | ⟨h, -⟩ <;>
    exact (stands_step h (by decide) (by decide) (by decide) (by decide) (by decide)).1

/-- A failing report's task stands at a place of its line. -/
theorem failed_step (hf : Failed s t r) : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true := by
  rcases hf with ⟨h | h, -⟩ | ⟨h, -⟩ <;>
    exact (stands_step h (by decide) (by decide) (by decide) (by decide) (by decide)).1

/-- A judged current report of a task that stands at a place of its line is of that place: rule 9a's `reportPlaced`
holds of it (`OtherPlace` refuses it otherwise), and that place is active. -/
theorem place_eq_at (hJ : Judged s r) (hc : Current s r)
    (hstep : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true) :
    Case.place s r = (Case.task s r).«at» := by
  have hnop : ¬ OtherPlace s r := hJ.2.2.2
  have hcur : Case.reported s r = Case.stands s r := by simpa [Current] using hc
  have hpl : Case.placed s r = true := by
    cases h : Case.placed s r
    · exact absurd ⟨hcur, h⟩ hnop
    · rfl
  have hat : (1 : Int64) ≤ (Case.task s r).«at» := by
    have h := hstep
    unfold stepAt at h
    split at h
    · exact absurd h Bool.false_ne_true
    · rename_i hlt
      simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hlt
      exact Int64.not_lt.mp hlt.1
  have hact : activePlace (Case.task s r) (Case.task s r).id (Case.task s r).«at» = true := by
    simp only [activePlace, beq_self_eq_true, Bool.true_and, Bool.and_true, decide_eq_true_eq]
    exact hat
  simp only [Case.placed, reportPlaced, hact, Bool.not_true, Bool.false_or, Bool.and_eq_true] at hpl
  have ha := hpl.1.1
  simp only [activePlace, Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq] at ha
  exact ha.2

theorem rowAt_task (rows : List Row) (id : String) (p : Int64) (role : String) : (rowAt rows id p role).task = id := by
  unfold rowAt
  have hk := @rowOf_key rows id p role
  generalize rowOf rows id p role = q at hk
  obtain ⟨row, ok⟩ := q
  cases ok
  · rfl
  · exact (hk rfl).1

theorem rowAt_place (rows : List Row) (id : String) (p : Int64) (role : String) :
    (rowAt rows id p role).place = p := by
  unfold rowAt
  have hk := @rowOf_key rows id p role
  generalize rowOf rows id p role = q at hk
  obtain ⟨row, ok⟩ := q
  cases ok
  · rfl
  · exact (hk rfl).2.1

/-- A judged current report of a task that stands at a step that is not its owner's acceptance writes no acceptance's
row: its row is its task's at that place, whose step is no acceptance. -/
theorem not_writesAcceptance (hJ : Judged s r) (hc : Current s r)
    (hstep : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true)
    (hacc : (stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Accepting) : ¬ WritesAcceptance s r := by
  have hp := place_eq_at hJ hc hstep
  have hpl : Case.place s r ≠ 0 := by rw [hp]; exact at_ne_zero_of_stepAt hstep
  have hb : (Case.place s r == 0 && (Case.entryOf s r).2) = false := by simp [hpl]
  have hrow : Case.row s r = rowAt s.rows (Case.task s r).id (Case.place s r) r.role := by
    simp only [Case.row, hb, Bool.false_eq_true, ↓reduceIte]
  have hacc' : ((stepAt (Case.task s r) (Case.task s r).«at»).1.phase == Accepting) = false := by
    simpa using hacc
  unfold WritesAcceptance writesAcceptance
  rw [hrow, rowAt_task, rowAt_place, hp]
  simp only [beq_self_eq_true, ↓reduceIte, hacc', Bool.and_false, Bool.false_eq_true, not_false_eq_true]

theorem ratedRow_task : (ratedRow s t r).task = (Case.row s r).task := by
  unfold ratedRow
  dsimp only
  split <;> rfl

theorem completedRow_task : (completedRow s t r).task = (Case.row s r).task := by
  unfold completedRow
  split
  · exact ratedRow_task
  · exact ratedRow_task

/-- The row rule 17 completes for a valid report of a task that stands at a place of its line is a row of that task. -/
theorem completedRow_task_id (hv : Valid s r) (hstep : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true) :
    (completedRow s t r).task = (Case.task s r).id := by
  have hpl : Case.place s r ≠ 0 := by rw [place_eq_at hv.1.1 hv.2 hstep]; exact at_ne_zero_of_stepAt hstep
  have hb : (Case.place s r == 0 && (Case.entryOf s r).2) = false := by simp [hpl]
  rw [completedRow_task]
  simp only [Case.row, hb, Bool.false_eq_true, ↓reduceIte]
  exact rowAt_task _ _ _ _

/-- Rule 17 writes the rows of the reported task's id alone, where the report is valid and the task stands at a place of
its line: the completed row and the head it read are of the task's place. -/
theorem takenRows_other (hv : Valid s r) (hstep : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true)
    {id : String} (hid : id ≠ (Case.task s r).id) (p : Int64) (role : String) :
    rowAt (takenRows s t r) id p role = rowAt s.rows id p role := by
  have hne : (completedRow s t r).task ≠ id := by rw [completedRow_task_id hv hstep]; exact Ne.symm hid
  have hrh : (reviewedHead s (completedRow s t r) (Case.entry s r) r).task ≠ id := by
    have hk := congrArg (·.1) (reviewedHead_key s (completedRow s t r) (Case.entry s r) r)
    simp only [keyOf] at hk
    rw [hk]
    exact hne
  have hrowOf : rowOf (takenRows s t r) id p role = rowOf s.rows id p role := by
    unfold takenRows
    split
    · rw [SettleAttest.rowOf_putRow_ne hrh, SettleAttest.rowOf_putRow_ne hne]
    · rw [SettleAttest.rowOf_putRow_ne hne]
  unfold rowAt
  rw [hrowOf]

theorem ratedRow_key : keyOf (ratedRow s t r) = keyOf (Case.row s r) := by
  unfold ratedRow keyOf
  dsimp only
  split <;> rfl

theorem completedRow_key : keyOf (completedRow s t r) = keyOf (Case.row s r) := by
  unfold completedRow
  split
  · exact ratedRow_key
  · exact ratedRow_key

/-- Rule 17 writes the row of `Case.row`'s key alone: the completed row and the head it read are of that key. -/
theorem takenRows_key (id : String) (p : Int64) (role : String)
    (h : ¬ (id = (Case.row s r).task ∧ p = (Case.row s r).place ∧ role = (Case.row s r).role)) :
    rowAt (takenRows s t r) id p role = rowAt s.rows id p role := by
  have hk : (completedRow s t r).task = (Case.row s r).task ∧ (completedRow s t r).place = (Case.row s r).place ∧
      (completedRow s t r).role = (Case.row s r).role := by
    have h0 := completedRow_key (s := s) (t := t) (r := r)
    simp only [keyOf, Prod.mk.injEq] at h0
    exact h0
  have hne : ((completedRow s t r).task == id && (completedRow s t r).place == p &&
      (completedRow s t r).role == role) = false := by
    rw [hk.1, hk.2.1, hk.2.2]
    exact Bool.eq_false_iff.mpr fun hc => h (by
      simp only [Bool.and_eq_true, beq_iff_eq] at hc
      exact ⟨hc.1.1.symm, hc.1.2.symm, hc.2.symm⟩)
  have hrh : ((reviewedHead s (completedRow s t r) (Case.entry s r) r).task == id &&
      (reviewedHead s (completedRow s t r) (Case.entry s r) r).place == p &&
      (reviewedHead s (completedRow s t r) (Case.entry s r) r).role == role) = false := by
    have hk2 := reviewedHead_key s (completedRow s t r) (Case.entry s r) r
    simp only [keyOf, Prod.mk.injEq] at hk2
    rw [hk2.1, hk2.2.1, hk2.2.2]
    exact hne
  have hrowOf : rowOf (takenRows s t r) id p role = rowOf s.rows id p role := by
    unfold takenRows
    split
    · rw [SettleAttest.rowOf_putRow_key hrh, SettleAttest.rowOf_putRow_key hne]
    · rw [SettleAttest.rowOf_putRow_key hne]
  unfold rowAt
  rw [hrowOf]

/-- The sign-off pass has nothing to move after rule 17's write, where it had nothing in `s` and the ids are distinct: the
write is of `Case.row`'s key alone, and the acceptance report guard (`writesAcceptance`, which a taken report passes)
says that key's place is no acceptance on its task's line, so no task's acceptance row changes. -/
theorem signIdle_written (hT : Taken s r) (hN : (s.tasks.map (·.id)).Nodup) (hI : SignOffVisit.SignIdle s)
    {X : State} (hl : X.lingers = s.lingers) (hh : signOffHeld X = signOffHeld s) (ht : X.tasks = s.tasks)
    (hrows : ∀ id p role, ¬ (id = (Case.row s r).task ∧ p = (Case.row s r).place ∧ role = (Case.row s r).role) →
      rowAt X.rows id p role = rowAt s.rows id p role) :
    SignOffVisit.SignIdle X := by
  have hw : writesAcceptance s (Case.task s r) (Case.row s r) = false := (RefusedLater.bools hT.2).1.2
  obtain ⟨hlt, -⟩ := taskIndex_found_proof (OfTask.bools hT.1.1.1).2.1
  rcases hI with hI | hI
  · left
    rw [hl, hh]
    exact hI
  · right
    intro k hk
    rw [ht] at hk ⊢
    by_cases hkey : (s.tasks.getD k default).id = (Case.row s r).task ∧
        (s.tasks.getD k default).«at» = (Case.row s r).place ∧
        (stepAt (s.tasks.getD k default) (s.tasks.getD k default).«at»).1.role = (Case.row s r).role
    · have hu : (if (Case.row s r).task == (Case.task s r).id then Case.task s r
          else (taskOf s.tasks (Case.row s r).task).1) = s.tasks.getD k default := by
        split
        · rename_i hA
          have hA' : (Case.row s r).task = (Case.task s r).id := by simpa using hA
          by_cases hki : k = Case.index s r
          · rw [hki]
          · exact absurd (hkey.1.trans hA') (SignOffVisit.id_ne_of_nodup hN hk hlt hki)
        · unfold taskOf
          rw [← hkey.1, SettleFrame.taskIndex_nodup hN hk]
          rfl
      have hg : ((stepAt (s.tasks.getD k default) (Case.row s r).place).2 &&
          (stepAt (s.tasks.getD k default) (Case.row s r).place).1.phase == Accepting) = false := by
        have h0 := hw
        unfold writesAcceptance at h0
        dsimp only at h0
        rw [hu] at h0
        generalize stepAt (s.tasks.getD k default) (Case.row s r).place = q at h0 ⊢
        obtain ⟨step, ok⟩ := q
        exact h0
      rw [← hkey.2.1] at hg
      rw [SignOffVisit.signedOff_eq]
      cases hok : (stepAt (s.tasks.getD k default) (s.tasks.getD k default).«at»).2
      · simp
      · rw [hok, Bool.true_and] at hg
        rw [hg]
        simp
    · rw [SignOffVisit.signedOff_eq, hrows _ _ _ hkey, ← SignOffVisit.signedOff_eq]
      exact hI k hk

/-- The sign-off pass has nothing to move after a step that keeps the linger, the holds and the tasks, and writes rows of
the reported task's id alone, where it had nothing in `s`, the ids are distinct and the reported task stands at a step
that is not its owner's acceptance. -/
theorem signIdle_stays (hv : Valid s r) (hN : (s.tasks.map (·.id)).Nodup) (hI : SignOffVisit.SignIdle s)
    (hacc : (stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Accepting) {X : State}
    (hl : X.lingers = s.lingers) (hh : signOffHeld X = signOffHeld s) (ht : X.tasks = s.tasks)
    (hrows : ∀ id, id ≠ (Case.task s r).id → ∀ p role, rowAt X.rows id p role = rowAt s.rows id p role) :
    SignOffVisit.SignIdle X := by
  obtain ⟨hlt, -⟩ := hv.found
  refine SignOffVisit.signIdle_step (i := Case.index s r) hN hlt hl hh (by rw [ht]) (fun k _ => by rw [ht]) hrows ?_
    hI
  rw [ht]
  exact SignOffVisit.signedOff_of_phase hacc

/-- The same of rule 17's taken state. -/
theorem signIdle_taken0 (hv : Valid s r) (hN : (s.tasks.map (·.id)).Nodup) (hI : SignOffVisit.SignIdle s)
    (hstep : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true)
    (hacc : (stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Accepting) :
    SignOffVisit.SignIdle (taken0 s t r).s :=
  signIdle_stays hv hN hI hacc rfl rfl rfl (fun _ hid p role => takenRows_other hv hstep hid p role)

/-- After an entry from a stepping that is rule 17's taken state but for its owed tasks and effects, the sign-off pass
has nothing to move where it had nothing in `s` and the ids are distinct: the entry writes the entered task alone and
the rows of its id alone, and leaves it not signed off (`entry_not_signed`, the visit guard). -/
theorem signIdle_entered {B : Stepping} {T' : Task} {mb : Bool} {c : Handoff} {reason : String} {ended : Notice}
    {suffix : List Effect} {s' : State} {effs : List Effect}
    (hv : Valid s r) (hstep : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true)
    (hN : (s.tasks.map (·.id)).Nodup) (hI : SignOffVisit.SignIdle s)
    (h : Entry B (Case.index s r) T' mb c reason ended suffix s' effs)
    (hBl : B.s.lingers = s.lingers) (hBh : signOffHeld B.s = signOffHeld s) (hBt : B.s.tasks = s.tasks)
    (hBr : B.s.rows = takenRows s t r) (hid : T'.id = (Case.task s r).id) : SignOffVisit.SignIdle s' := by
  obtain ⟨hlt, -⟩ := hv.found
  obtain ⟨hl, hh, u, hu, ht⟩ := SignOffVisit.entry_frame h
  have hltB : Case.index s r < B.s.tasks.length := by rw [hBt]; exact hlt
  refine SignOffVisit.signIdle_step (i := Case.index s r) hN hlt (hl.trans hBl) (hh.trans hBh) ?_ ?_ ?_
    (SignOffVisit.entry_not_signed h hltB) hI
  · rw [ht, hBt]
    exact map_id_set (by rw [hu, hid])
  · intro k hk
    rw [ht, hBt]
    simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hk)]
  · intro id hid' p role
    rw [← takenRows_other hv hstep hid' p role, ← hBr]
    unfold rowAt
    exact SettleAttest.entry_rows h hltB (hid.trans_ne (Ne.symm hid')) p role

/-- A valid report whose step moves `T` on from a stepping `B` that holds the input's tasks, on a plan that does not
attest: what clause 7 states, from `B`. -/
theorem advancesFrom_of {B : Stepping} (hv : Valid s r) (hlt : Case.index s r < B.s.tasks.length)
    (hid : (B.s.tasks.getD (Case.index s r) default).id = (Case.task s r).id)
    (hti : (taskIndex B.s.tasks (Case.task s r).id).1 = Case.index s r) (ha : B.s.attests = false)
    (hr0 : Case.stands s r = Reviewing → (B.s.tasks.getD (Case.index s r) default).round = 0)
    (hm : afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn B (Case.index s r) (carried s t r) (ended s t r) (worked s t r)))) :
    (report s t r).1.applied = B.s.applied ∧ (report s t r).1.movedAt = B.s.movedAt ∧
      AdvancesFrom B { B.s.tasks.getD (Case.index s r) default with wait := "" } s t r (report s t r).1
        (report s t r).2 := by
  rw [moveOn_off (st := B) ha hlt, workedEnd_worked] at hm
  unfold AdvancesFrom MovesOnFrom
  dsimp only
  by_cases hd : ({ B.s.tasks.getD (Case.index s r) default with wait := "" } : Task).«at» + 1 >
      Int64.ofNat ({ B.s.tasks.getD (Case.index s r) default with wait := "" } : Task).line.length
  · simp only [hd, ↓reduceIte, tellEnded_eq _ ended_kind] at hm
    rw [forgetRunningAgent_spec] at hm
    have hr := report_finish0 hm hv
    obtain ⟨⟨L, hL⟩, rest, hrest, hmap⟩ := finish_of hr (by exact ha)
      (endsNoRound_zero fun hv' => by
        show ((B.s.tasks.set (Case.index s r) _).getD (Case.index s r) default).round = 0
        rw [getD_set_self_proof hlt]
        exact hr0 hv')
      (by
      refine SignOffVisit.signIdle_step (i := Case.index s r) hN hlt rfl rfl ?_ ?_ ?_ ?_ hI
      · show (s.tasks.set (Case.index s r) _).map (·.id) = _
        exact map_id_set rfl
      · intro k hk
        show (s.tasks.set (Case.index s r) _).getD k default = _
        simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hk)]
      · intro id hid p role
        exact takenRows_other hv hstep hid p role
      · apply SignOffVisit.signedOff_of_state
        show ((s.tasks.set (Case.index s r) _).getD (Case.index s r) default).state ≠ TaskRunning
        rw [getD_set_self_proof hlt]
        show TaskDone ≠ TaskRunning
        decide)
    rw [hL]
    refine ⟨rfl, rfl, fun _ => ⟨?_, rfl, rfl, rfl, ?_⟩, fun h => absurd hd h⟩
    · have hdone : doneState B.s { B.s.tasks.getD (Case.index s r) default with wait := "" } = TaskDone := by
        simp [doneState, ha]
      rw [hdone]
      rfl
    · unfold Same
      rw [hrest]
      simp [hmap, unId, emit_eq, noticeOf, endStepOf, Leaves]
  · simp only [hd, ↓reduceIte] at hm
    have hr := report_finish0 hm hv
    obtain ⟨h1, h2, h3, he⟩ := enters_from (t := t)
      (B := Leaves B (B.s.tasks.getD (Case.index s r) default).id (B.s.tasks.getD (Case.index s r) default).«at»)
      (T' := { B.s.tasks.getD (Case.index s r) default with
               wait := "", «at» := (B.s.tasks.getD (Case.index s r) default).«at» + 1 }) rfl
      (by show (taskIndex B.s.tasks (B.s.tasks.getD (Case.index s r) default).id).1 = _; rw [hid, hti]) hlt false ""
      { (default : Effect) with kind := EffectEndStep, step := { worked s t r with result := ResultPassed } }
      (fun hv' => hr0 hv')
    have hr' := hr.trans (settleStep_pre (by exact h3.trans ha)
      (signIdle_entered hv hstep hN hI he rfl rfl rfl rfl rfl))
    rw [hr']
    exact ⟨h1, h2, fun h => absurd h hd, fun _ => he⟩

/-- Clause 7: a valid passing report moves its task on. -/
theorem clause7 (hv : Valid s r) (ha : s.attests = false) (hp : Passing s t r) :
    TakenBase s t r (report s t r).1 ∧ Advances s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨hlt, hti⟩ := hv.found
  obtain ⟨h1, h2, h3⟩ := advancesFrom_of (B := takenR s t r) hv (by rw [takenR_length]; exact hlt)
    (by rw [takenR_getD hlt]; exact roundTask_id)
    (by rw [takenR_taskIndex, hti]) (by rw [takenR_attests]; exact ha)
    (fun hv' => by rw [takenR_getD hlt]; exact roundTask_round hv') (afterTaken_moves hv ha hp)
  rw [takenR_getD hlt] at h3
  exact ⟨⟨h1.trans (by rw [takenR_s.1]; rfl), h2.trans (by rw [takenR_s.1]; rfl)⟩, h3⟩

/-- A valid failed report returns its task's work from the taken step (rule 17, "To return"), at a reviewer's
completion with its task's round cleared (`takenR`). -/
theorem afterTaken_fails (hv : Valid s r) (ha : s.attests = false) (hf : Failed s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (returnWork (takenR s t r) (Case.index s r) (failRt s r) (carried s t r) (returnReason s t r)
        (ended s t r) (worked s t r))) := by
  have hc : Case.current s r = true := hv.2
  have hl := lateReview_off (r := r) ha
  rcases hf with ⟨h, hfail⟩ | ⟨h, hround, hm⟩
  · have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases h with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hi : (Case.stands s r == Implementing) = false := by
      rcases h with h | h <;> rw [stands_beq h] <;> decide
    have hnr : Case.stands s r ≠ Reviewing := by
      rcases h with h | h <;> rw [h] <;> decide
    have hr : Case.rerun s r = false := by
      rcases h with h | h <;> exact rerun_of_stands h (by decide)
    have hnv : (Case.stands s r == Reviewing) = false := by simpa using hnr
    rw [show failRt s r = r.returnTo by simp [failRt, hnr], afterTaken_testing hc hl hr hnv hpl hi ht,
      stepTaken_off ha hc, takenR_off hnr]
    have hfp : (VerdictFail == VerdictPass) = false := by decide
    simp only [hfail, hfp, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, returnReason, hnr]
  · obtain ⟨hlt, -⟩ := hv.found
    rw [show failRt s r = 0 by simp [failRt, h],
      afterTaken_reviewing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h, stands_beq h]; decide)
        (by rw [stands_beq h]; decide) (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      takenSt_off ha (by rw [stands_beq h]; decide), ← takenR_rev h,
      settleRound_rejected (by rw [takenR_attests]; exact ha) (by rw [takenR_getD hlt]; exact roundTask_onMain.trans hm)
        (by rw [takenR_getD hlt]; exact reviewRerun_of_reviewing (roundTask_standing.trans h))
        (by rw [reviewRound_takenR h hlt]; exact RoundRules.copy_outcome hround)]
    simp only [returnReason, h, ↓reduceIte, reviewRound_takenR h hlt, round]

/-- A fail always has a place to return to: the task stands at a place of its line. -/
theorem targetOf_ne {T : Task} (rt : Int64) (h : T.«at» ≠ 0) : targetOf T rt ≠ 0 := by
  unfold targetOf
  split
  · rename_i hp
    intro h0
    rw [h0] at hp
    exact absurd hp (by decide)
  · split
    · exact h
    · assumption

theorem target_ne (hf : Failed s t r) : target s r ≠ 0 := by
  refine targetOf_ne _ (at_ne_zero_of_stepAt (stepAt_ok_of_standing (X := Case.stands s r) rfl ?_ ?_ ?_ ?_ ?_))
  all_goals rcases hf with ⟨h | h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> decide

/-- The task a return puts at its target, its wait cleared, running (Go 3b377c07) and its pass count raised (at a review
its round cleared, `roundTask`). -/
def returned (s : State) (r : Report) : Task :=
  { roundTask s r with wait := "", state := TaskRunning, «at» := target s r, pass := (roundTask s r).pass + 1 }

/-- `LeavesFor` is `B` itself, or `B` with `T` gone from its place, as the destination says. -/
theorem leavesFor_cases (B : Stepping) (T : Task) (d : Int64) :
    LeavesFor B T d = B ∨ LeavesFor B T d = Leaves B T.id T.«at» := by
  unfold LeavesFor
  split
  · exact Or.inl rfl
  · exact Or.inr rfl

/-- A return to a place, from the taken step, in the statement's terms. -/
theorem returnWork_takenR (ha : s.attests = false) (hlt : Case.index s r < s.tasks.length) (h0 : target s r ≠ 0)
    {c : Handoff} {reason : String} {n : Notice} {w : StepRecord} :
    returnWork (takenR s t r) (Case.index s r) (failRt s r) c reason n w =
      (emit (enter { LeavesFor (takenR s t r) ((takenR s t r).s.tasks.getD (Case.index s r) default)
              (targetOf ((takenR s t r).s.tasks.getD (Case.index s r) default) (failRt s r)) with
            s.tasks := (takenR s t r).s.tasks.set (Case.index s r) (returned s r) } (returned s r) true c reason n)
        (endStepOf { w with result := ResultFailed, returnedTo := target s r })).2 := by
  have hT := takenR_getD (t := t) hlt
  have ht0 : targetOf ((takenR s t r).s.tasks.getD (Case.index s r) default) (failRt s r) ≠ 0 := by
    rw [hT]; unfold roundTask; split <;> exact h0
  rw [returnWork_back (st := takenR s t r) (ti := Case.index s r) (rt := failRt s r)
    (returnAttested_off (by rw [takenR_attests]; exact ha)) ht0]
  simp only [hT, roundTask_targetOf]
  unfold returned target
  rfl

theorem report_tail {st : Stepping} (h : afterTaken s t r = readStep s t r (rateStep s t r st)) (hv : Valid s r)
    (ha : st.s.attests = false) (h0 : EndsNoRound s r st) :
    (∃ L, (report s t r).1 = { st.s with lastEffect := L }) ∧
    ∃ l, (report s t r).2 = st.effects ++ l ∧ l.map unId = (rated s t r ++ waitRead s t r).map unId := by
  obtain ⟨⟨L, h4⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) st h0
  obtain ⟨l, e, m⟩ := tail_app (s := s) (t := t) (r := r) st h0
  have hatt : (readStep s t r (rateStep s t r st)).s.attests = false := by rw [h4]; exact ha
  rw [report_afterTaken hv.1, h,
    settleStep_off hatt (by rw [h4]; exact SignOffVisit.signIdle_of rfl rfl rfl rfl hI)]
  exact ⟨⟨L, h4⟩, l, e, m⟩

theorem emitted_length (mk : Owed → Effect) : ∀ (last : Core.EffectID) (l : List Owed),
    (emitted mk last l).length = l.length
  | _, [] => rfl
  | last, _ :: os => by simp [emitted, emitted_length mk (last + 1) os]

theorem lastAfter_eq : ∀ (last : Core.EffectID) (l : List Owed), lastAfter last l = last + Int64.ofNat l.length
  | last, [] => by simp [lastAfter]
  | last, _ :: os => by
    rw [lastAfter, lastAfter_eq (last + 1) os, List.length_cons, Int64.ofNat_add, Int64.add_assoc,
      Int64.add_comm 1]
    rfl

/-- Clause 8: a valid failed report returns its task's work, where the ids are distinct and no task stands signed off
before it (or a hold or the linger holds the sign-off pass): the return leaves its task not signed off. -/
theorem clause8 (hv : Valid s r) (ha : s.attests = false) (hN : (s.tasks.map (·.id)).Nodup)
    (hI : SignOffVisit.SignIdle s) (hf : Failed s t r) :
    TakenBase s t r (report s t r).1 ∧ Returns s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨hlt, hti⟩ := hv.found
  have hstep := failed_step hf
  have hm := afterTaken_fails hv ha hf
  unfold Returns
  dsimp only
  rw [returnWork_takenR ha hlt (target_ne hf)] at hm
  have hLF : LeavesFor (takenR s t r) ((takenR s t r).s.tasks.getD (Case.index s r) default)
      (targetOf ((takenR s t r).s.tasks.getD (Case.index s r) default) (failRt s r)) =
      LeavesFor (takenR s t r) (roundTask s r) (target s r) := by
    rw [takenR_getD hlt]
    congr 1
    unfold roundTask target
    split <;> rfl
  rw [hLF] at hm
  have hr := report_finish0 hm hv
  have hid : (returned s r).id = (Case.task s r).id := roundTask_id
  rcases leavesFor_cases (takenR s t r) (roundTask s r) (target s r) with hB | hB
  · rw [hB] at hr ⊢
    obtain ⟨h1, h2, h3, he⟩ := enters_from (t := t) (B := takenR s t r) (T' := returned s r)
      (by rw [takenR_getD hlt, hid]; exact roundTask_id)
      (by rw [takenR_taskIndex, hid, hti]) (by rw [takenR_length]; exact hlt) true (returnReason s t r)
      (endStepOf { worked s t r with result := ResultFailed, returnedTo := target s r })
      (fun hv' => roundTask_round hv')
    have hr' := hr.trans (settleStep_pre (by exact h3.trans (takenR_attests.trans ha)))
    rw [hr']
    exact ⟨⟨h1.trans (by rw [takenR_s.1]; rfl), h2.trans (by rw [takenR_s.1]; rfl)⟩, he⟩
  · rw [hB] at hr ⊢
    obtain ⟨h1, h2, h3, he⟩ := enters_from (t := t)
      (B := Leaves (takenR s t r) (roundTask s r).id (roundTask s r).«at») (T' := returned s r)
      (by change ((takenR s t r).s.tasks.getD (Case.index s r) default).id = (returned s r).id
          rw [takenR_getD hlt, hid]; exact roundTask_id)
      (by change (taskIndex (takenR s t r).s.tasks (returned s r).id).1 = _; rw [takenR_taskIndex, hid, hti])
      (by change Case.index s r < (takenR s t r).s.tasks.length; rw [takenR_length]; exact hlt) true
      (returnReason s t r) (endStepOf { worked s t r with result := ResultFailed, returnedTo := target s r })
      (fun hv' => roundTask_round hv')
    have hr' := hr.trans (settleStep_pre (by exact h3.trans (takenR_attests.trans ha)))
    rw [hr']
    exact ⟨⟨h1.trans (by show (takenR s t r).s.applied = _; rw [takenR_s.1]; rfl),
      h2.trans (by show (takenR s t r).s.movedAt = _; rw [takenR_s.1]; rfl)⟩, he⟩

end


section
variable {s : State} {t : Core.Time} {r : Report}

theorem rated_nil (h : (Case.stands s r == Retro) = false) : rated s t r = [] := by
  simp [rated, h]

theorem settleRound_open {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord}
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundOpen) :
    settleRound st ti row by_ at' c n w = roundOpens st ti by_ := by
  unfold settleRound
  simp only [hr, ↓reduceIte, Id.run_pure, Id.run_bind, reduceCtorEq]
  rfl

theorem afterTaken_other (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hr : Case.rerun s r = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : (Case.stands s r == Implementing) = false)
    (ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = false)
    (hv : (Case.stands s r == Reviewing) = false) :
    afterTaken s t r = readStep s t r (rateStep s t r (takenSt s t r)) := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken, readStep,
<<<<<<< HEAD
    rateStep, phaseOf]
  simp only [hc, hl, hp, hi, ht, hv, hr, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false]
||||||| merged common ancestors
    rateStep]
  simp only [hc, hl, hp, hi, ht, hv, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure,
    Bool.and_false]
=======
    rateStep]
  have hs : (Case.stands s r == StepPhase) = false := by
    cases h : (Case.stands s r == StepPhase) <;> simp_all only [Bool.or_true, Bool.false_eq_true]
  simp only [hc, hl, hp, reportImplements_other hi hs, ht, hv, Bool.not_true, Bool.false_eq_true, ↓reduceIte,
    Bool.true_and, Id.run_pure, Bool.and_false]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- No task moves: each task's id, place, state, wait and pass as they were. -/
def NoTaskMoves (a b : List Task) : Prop :=
  b.map (fun u => (u.id, u.«at», u.state, u.wait, u.pass)) = a.map (fun u => (u.id, u.«at», u.state, u.wait, u.pass))

theorem noTaskMoves_getD {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).id = (a.getD i default).id ∧ (b.getD i default).«at» = (a.getD i default).«at» ∧
      (b.getD i default).state = (a.getD i default).state ∧ (b.getD i default).wait = (a.getD i default).wait := by
  have h' := congrArg (fun m => m[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all

/-- A write of one task's round moves no task. -/
theorem noTaskMoves_round (l : List Task) (i : Nat) (k : Int64) :
    NoTaskMoves l (putTask l i { l.getD i default with round := k }) := by
  unfold NoTaskMoves putTask
  conv => rhs; rw [← tasks_set_getD_self l i]
  rw [List.map_set, List.map_set]

/-- No task moves where, past a step that moves none, one task's round alone is written. -/
theorem NoTaskMoves.round {a b : List Task} (h : NoTaskMoves a b) (i : Nat) (k : Int64) :
    NoTaskMoves a (putTask b i { b.getD i default with round := k }) :=
  Eq.trans (noTaskMoves_round b i k) h

theorem noTaskMoves_length {a b : List Task} (h : NoTaskMoves a b) : b.length = a.length := by
  simpa using congrArg List.length h

/-- Where no task moved from the input and the owed tasks are rule 17's, the round `openRound` asks for the report's
task is `roundOf`'s, read in the stepping's state. -/
theorem roundList_of {s : State} {t : Core.Time} {r : Report} {X : Stepping} (hN : NoTaskMoves s.tasks X.s.tasks)
    (ho : X.s.owed = owedLeft s r) (hv : Case.stands s r = Reviewing) :
    roundList X (Case.index s r) (worked s t r) = roundOf s t r X.s := by
  obtain ⟨hid, hat, hst, hw⟩ := noTaskMoves_getD hN (Case.index s r)
  have he : roundEffect X.s (X.s.tasks.getD (Case.index s r) default) = roundEffect X.s (Case.task s r) := by
    unfold roundEffect
    rw [hid]
  have hd : roundDue X (Case.index s r) = true ↔ ((Case.task s r).state = TaskRunning ∧ (Case.task s r).wait = "" ∧
      (owedLeft s r).all (fun o => o.task != (Case.task s r).id) = true) := by
    unfold roundDue
    rw [ho]
    simp only [hid, hst, hw, Bool.and_eq_true, beq_iff_eq]
    exact ⟨fun ⟨⟨a, b⟩, c⟩ => ⟨a, b, c⟩, fun ⟨a, b, c⟩ => ⟨⟨a, b⟩, c⟩⟩
  unfold roundList roundGuard roundOf
  by_cases hc : (Case.task s r).state = TaskRunning ∧ (Case.task s r).wait = "" ∧
      (owedLeft s r).all (fun o => o.task != (Case.task s r).id) = true ∧
      roundStands (X.s.tasks.getD (Case.index s r) default) = true ∧
      roundWaits X.s (X.s.tasks.getD (Case.index s r) default) = false
  · have h1 : (roundDue X (Case.index s r) && roundStands (X.s.tasks.getD (Case.index s r) default) &&
        !roundWaits X.s (X.s.tasks.getD (Case.index s r) default)) = true := by
      simp only [Bool.and_eq_true, Bool.not_eq_true']
      exact ⟨⟨hd.2 ⟨hc.1, hc.2.1, hc.2.2.1⟩, hc.2.2.2.1⟩, hc.2.2.2.2⟩
    rw [if_pos h1, if_pos ⟨hv, hc⟩, he]
  · have h1 : ¬ (roundDue X (Case.index s r) && roundStands (X.s.tasks.getD (Case.index s r) default) &&
        !roundWaits X.s (X.s.tasks.getD (Case.index s r) default)) = true := by
      simp only [Bool.and_eq_true, Bool.not_eq_true']
      exact fun ⟨⟨a, b⟩, c⟩ => hc ⟨(hd.1 a).1, (hd.1 a).2.1, (hd.1 a).2.2, b, c⟩
    rw [if_neg h1, if_neg (fun h => hc h.2)]

/-- The outcome of a report off a reviewer's completion whose step leaves `taken0` as it is but for `notices`, emitted
in order, which read no effect counter. -/
theorem stays_of {notices : State → List Effect} (hv : Valid s r) (ha : s.attests = false)
    (hret : (Case.stands s r == Retro) = false) (hnv : Case.stands s r ≠ Reviewing)
    (hn : ∀ L, notices { (taken0 s t r).s with lastEffect := L } = notices (taken0 s t r).s)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll (taken0 s t r) (notices (taken0 s t r).s)))) :
    TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 notices := by
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq (taken0 s t r) (notices (taken0 s t r).s)
  obtain ⟨l1, e1, m1⟩ := emitAll_app (taken0 s t r) (notices (taken0 s t r).s)
  obtain ⟨⟨L, hL⟩, l, hl1, hl2⟩ := report_tail h hv (by rw [h1]; exact ha) (endsNoRound_off hnv _)
  have hs' : (report s t r).1 = { (taken0 s t r).s with lastEffect := L } := by rw [hL, h1]
  rw [hs']
  refine ⟨⟨rfl, rfl⟩, ?_, rfl, rfl, rfl, ?_, L, rfl⟩
  · unfold RoundOn
    rw [if_neg hnv]
    rfl
  unfold Same
  rw [hl1, e1, hn]
  simp only [List.map_append, m1, hl2, rated_nil hret, List.nil_append]
  rfl

/-- The outcome of a reviewer's completion whose round answers nothing: the step leaves rule 17's taken step with its
task's round cleared (`takenR`), but for the round it asks (`openRound`, which records the round effect's id as the
task's round, `RoundOn`). -/
theorem stays_round (hv : Valid s r) (ha : s.attests = false) (hV : Case.stands s r = Reviewing)
    (h : afterTaken s t r = readStep s t r (rateStep s t r
      (openRound (takenR s t r) (Case.index s r)))) :
    TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 (roundOf s t r) := by
  obtain ⟨hlt, -⟩ := hv.found
  have hXs := takenR_s (s := s) (t := t) (r := r)
  have hXt : (takenR s t r).s.tasks =
      putTask s.tasks (Case.index s r) { s.tasks.getD (Case.index s r) default with round := 0 } := by
    rw [takenR_rev hV]; rfl
  have hN : NoTaskMoves s.tasks (takenR s t r).s.tasks := by
    rw [hXt]; exact noTaskMoves_round s.tasks _ 0
  have hRL : roundList (takenR s t r) (Case.index s r) (worked s t r) = roundOf s t r (takenR s t r).s :=
    roundList_of hN (by rw [hXs.1]; rfl) hV
  have h0 := endsNoRound_openRound (s := s) (r := r) (X := takenR s t r) (w := worked s t r)
    (fun _ _ => by rw [takenR_getD hlt]; exact roundTask_round hV)
  have hk0 : roundOf s t r (takenR s t r).s = [] →
      roundIdOf (takenR s t r) (Case.index s r) (worked s t r) = 0 := fun he => by
    unfold roundIdOf
    rw [hRL, if_pos he, takenR_getD hlt]
    exact roundTask_round hV
  rw [openRound_emitAll] at h
  rw [hRL] at h h0
  generalize roundIdOf (takenR s t r) (Case.index s r) (worked s t r) = k at h h0 hk0
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq (takenR s t r) (roundOf s t r (takenR s t r).s)
  obtain ⟨l1, e1, m1⟩ := emitAll_app (takenR s t r) (roundOf s t r (takenR s t r).s)
  generalize emitAll (takenR s t r) (roundOf s t r (takenR s t r).s) = Y at h h0 h1 e1
  have ha' : (withRound Y (Case.index s r) k).s.attests = false := by
    show Y.s.attests = false
    rw [h1]
    exact takenR_attests.trans ha
  obtain ⟨⟨L, hL⟩, l, hl1, hl2⟩ := report_tail h hv ha' h0
  have hYt : Y.s.tasks = (takenR s t r).s.tasks := by rw [h1]
  have hro : roundOf s t r (report s t r).1 = roundOf s t r (takenR s t r).s := by
    rw [hL, roundOf_last]
    show roundOf s t r { Y.s with tasks := (putTask Y.s.tasks (Case.index s r)
      { Y.s.tasks.getD (Case.index s r) default with round := k }) } = _
    rw [roundOf_round, h1, roundOf_last]
  have hfield : ∀ {α : Type} (f : State → α), f { Y.s with tasks := s.tasks } = f { (taken0 s t r).s with
      lastEffect := L1 } := fun f => by
    rw [h1, hXs.1]
    rfl
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, L, ?_⟩
  · rw [hL]; exact hfield State.applied
  · rw [hL]; exact hfield State.movedAt
  · unfold RoundOn
    rw [if_pos hV]
    refine ⟨k, fun he => hk0 (hro ▸ he), ?_⟩
    rw [hL]
    show putTask Y.s.tasks (Case.index s r) { Y.s.tasks.getD (Case.index s r) default with round := k } = _
    rw [hYt, hXt, putTask_round_twice]
  · rw [hL]; exact hfield State.runs
  · rw [hL]; exact hfield State.rows
  · rw [hL]; exact hfield State.owed
  · unfold Same
    rw [hl1]
    show (Y.effects ++ l).map unId = _
    rw [e1, hXs.2.1, hro]
    simp only [List.map_append, m1, hl2, rated_nil (t := t) (by rw [stands_beq hV]; decide), List.nil_append,
      List.append_assoc]
  · rw [hL]
    show { { Y.s with tasks := (putTask Y.s.tasks (Case.index s r)
      { Y.s.tasks.getD (Case.index s r) default with round := k }), lastEffect := L } with tasks := s.tasks } = _
    rw [h1, hXs.1]
    rfl

/-- Group 5: a held implementation moves nothing and tells the owner the pull request is at another head. -/
theorem clause_held (hv : Valid s r) (ha : s.attests = false) (hh : HeldImplementation s r) :
    TakenBase s t r (report s t r).1 ∧
      Stays s t r (report s t r).1 (report s t r).2 (fun _ => [missingNotice s r]) := by
  obtain ⟨h, hg, ho, hd⟩ := hh
  have hc : Case.current s r = true := hv.2
  have hg' : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = true := by
    simp [hg, ho, hd]
<<<<<<< HEAD
  refine stays_of hv ha (by rw [stands_beq h]; decide) (by rw [h]; decide) (fun _ => rfl) ?_
  rw [afterTaken_implementing hc (lateReview_off ha) (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
    takenSt_off ha (by rw [stands_beq h]; decide)]
  simp only [hg', ↓reduceIte]
||||||| merged common ancestors
  refine stays_of hv ha (by rw [stands_beq h]; decide) ?_
  rw [afterTaken_implementing hc (lateReview_off ha) (by rw [stands_beq h, stands_beq h]; decide)
    (by rw [stands_beq h]; decide), takenSt_off ha (by rw [stands_beq h]; decide)]
  simp only [hg', ↓reduceIte]
=======
  have hpr : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
    rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide
  refine stays_of hv ha (by rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide) ?_
  rw [afterTaken_implementing hc (lateReview_off ha) hpr h,
    takenSt_off_unreviewed ha (by simp [reviewsReportStep, h])]
  simp only [hg', ↓reduceIte, tellPullRequestAtAnotherHead, heldHeadWords_completed]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  rfl

/-- A valid report that neither passes, fails, is held nor is stuck moves nothing (rule 17, "any other
phase moves nothing", an implementation the pull request lets not move, a verdict neither pass nor fail,
an open round); where the ids are distinct and no task stands signed off before it (or a hold or the linger holds the
sign-off pass). The acceptance report guard refuses a report that would complete an acceptance's row, so rule 17's
write signs off no task (`signIdle_written`). -/
theorem clause_still (hv : Valid s r) (ha : s.attests = false) (hN : (s.tasks.map (·.id)).Nodup)
    (hSI : SignOffVisit.SignIdle s) (hs : Still s t r) :
    TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 (roundOf s t r) := by
  obtain ⟨hnp, hnf, hnh, hns, hnm, hr⟩ := hs
  have hc : Case.current s r = true := hv.2
  have hl := lateReview_off (r := r) ha
  by_cases hP : Case.stands s r = Planning
  · exact absurd (Or.inl hP) hnp
  by_cases hR : Case.stands s r = Retro
  · exact absurd (Or.inr (Or.inl hR)) hnp
  have hpr : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by simp [hP, hR]
  have hret : (Case.stands s r == Retro) = false := by simp [hR]
<<<<<<< HEAD
  by_cases hI : Case.stands s r = Implementing
  · refine stays_of hv ha hret (by rw [hI]; decide) (fun _ => rfl) ?_
    rw [roundOf_nil (by rw [hI]; decide)]
||||||| merged common ancestors
  refine stays_of hv ha hret ?_
  by_cases hI : Case.stands s r = Implementing
  · rw [roundOf_nil (by rw [hI]; decide)]
=======
  refine stays_of hv ha hret ?_
  by_cases hI : reportImplements s r = true
  · rw [roundOf_nil (by rcases reportImplements_phases hI with h' | h' <;> rw [h'] <;> decide)]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    have hlm : appliesImplementation s.pullRequest = false := by
      cases h : appliesImplementation s.pullRequest
      · rfl
      · exact absurd (Or.inr (Or.inr (Or.inl ⟨hI, h, fun hh => hnh ⟨hI, hh⟩⟩))) hnp
    have hg : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = false := by
      cases h : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit)
      · rfl
      · simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] at h
        exact absurd ⟨hI, h.1.1, h.1.2, h.2⟩ hnh
<<<<<<< HEAD
    rw [afterTaken_implementing hc hl hr (by rw [stands_beq hI]; decide) hpr (by rw [stands_beq hI]; decide),
      takenSt_off ha (by rw [stands_beq hI]; decide)]
||||||| merged common ancestors
    rw [afterTaken_implementing hc hl hpr (by rw [stands_beq hI]; decide),
      takenSt_off ha (by rw [stands_beq hI]; decide)]
=======
    rw [afterTaken_implementing hc hl hpr hI, takenSt_off_unreviewed ha (by simp [reviewsReportStep, hI])]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    simp only [hg, hlm, Bool.false_eq_true, ↓reduceIte]
    rfl
  by_cases hT : Case.stands s r = Testing ∨ Case.stands s r = StepPhase
  · refine stays_of hv ha hret (by rcases hT with h | h <;> rw [h] <;> decide) (fun _ => rfl) ?_
    rw [roundOf_nil (by rcases hT with h | h <;> rw [h] <;> decide)]
    have hpass : (r.verdict == VerdictPass) = false := by
      simpa using fun h => hnp (Or.inr (Or.inr (Or.inr (Or.inl ⟨hT, h, Bool.eq_false_iff.mpr hI⟩))))
    have hfail : (r.verdict == VerdictFail) = false := by
      simpa using fun h => hnf (Or.inl ⟨hT, h⟩)
    have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases hT with h | h <;> simp [h]
<<<<<<< HEAD
    have hnv : (Case.stands s r == Reviewing) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
    rw [afterTaken_testing hc hl hr hnv hpr (by simpa using hI) ht, stepTaken_off ha hc]
||||||| merged common ancestors
    rw [afterTaken_testing hc hl hpr (by simpa using hI) ht, stepTaken_off ha hc]
=======
    rw [afterTaken_testing hc hl hpr (Bool.eq_false_iff.mpr hI) ht, stepTaken_off ha hc]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    simp only [hpass, hfail, Bool.false_eq_true, ↓reduceIte]
    rfl
  have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = false := by
    simp only [not_or] at hT; simp [hT.1, hT.2]
  have hnot : (Case.stands s r == Implementing) = false := by
    apply beq_eq_false_iff_ne.mpr
    intro h
    exact hI (by simp [reportImplements, implementationCompletion, h])
  by_cases hV : Case.stands s r = Reviewing
  · obtain ⟨hlt, -⟩ := hv.found
    have hopen : (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1 = .roundOpen := by
      cases h : (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1
      · rfl
      · exact absurd (Or.inr (Or.inr (Or.inr (Or.inr ⟨hV, h⟩)))) hnp
      · cases hm : onMain (Case.task s r)
        · exact absurd (Or.inr ⟨hV, h, hm⟩) hnf
        · exact absurd ⟨hV, h, hm⟩ hnm
      · exact absurd ⟨hV, h⟩ hns
<<<<<<< HEAD
    refine stays_round hv ha hV ?_
    rw [afterTaken_reviewing hc hl hr hpr (by simpa using hI) ht (by simp [hV]),
      takenSt_off ha (by rw [stands_beq hV]; decide), ← takenR_rev hV,
      settleRound_open (by rw [reviewRound_takenR hV hlt]; exact RoundRules.copy_outcome hopen),
      roundOpens_completion]
  refine stays_of hv ha hret hV (fun _ => rfl) ?_
  rw [afterTaken_other hc hl hr hpr (by simpa using hI) ht (by simpa using hV),
||||||| merged common ancestors
    rw [afterTaken_reviewing hc hl hpr (by simpa using hI) ht (by simp [hV]),
      takenSt_off ha (by rw [stands_beq hV]; decide), settleRound_open (by exact RoundRules.copy_outcome hopen),
      openRound_emitAll, roundList_of_tasks (s := s) (t := t) (r := r) (X := taken0 s t r) rfl rfl hV]
  rw [afterTaken_other hc hl hpr (by simpa using hI) ht (by simpa using hV),
=======
    rw [afterTaken_reviewing hc hl hpr hnot ht (by simp [hV]),
      takenSt_off ha (by rw [stands_beq hV]; decide), settleRound_open (by exact RoundRules.copy_outcome hopen),
      openRound_emitAll, roundList_of_tasks (s := s) (t := t) (r := r) (X := taken0 s t r) rfl rfl hV]
  rw [afterTaken_other hc hl hpr hnot ht (by simpa using hV),
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    takenSt_off ha (by simp only [beq_eq_false_iff_ne]; exact fun h => hT (Or.inr h)), roundOf_nil hV]
  rfl

/-- R6's outcome on a plan that does not attest (N4, LEGION 2026-12-17 23:05Z, confirmed 2026-12-18 07:39Z; the on-main
fact `onMain`, 00:51Z and 03:00Z): the rejected review round of a task whose work is on main tells the reviewer once
that the failure is main's (`TellsOnly`), and then its step passes: `T` moves on as clause 7 states, from the stepping
that told. -/
def MovesOnMain (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  ∃ X, TellsOnly (takenR s t r) X ∧ AdvancesFrom X { X.s.tasks.getD (Case.index s r) default with wait := "" } s t r s' effs

/-- R6 on a plan that does not attest: the rejected review round of a task whose work is on main moves on after the
reviewer is told (N4, LEGION 2026-12-17 23:05Z, confirmed 2026-12-18 07:39Z; R7: "its step passes"), from the taken
step with the task's round cleared (`takenR`). -/
theorem clause_mergedRejected (hv : Valid s r) (ha : s.attests = false) (hm : MergedRejected s t r) :
    TakenBase s t r (report s t r).1 ∧ MovesOnMain s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨h, hround, hmain⟩ := hm
  obtain ⟨hlt, hti⟩ := hv.found
  have hc : Case.current s r = true := hv.2
  have hl := lateReview_off (r := r) ha
  have hA := afterTaken_reviewing (t := t) hc hl (rerun_of_stands h (by decide))
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
  rw [takenSt_off ha (by rw [stands_beq h]; decide), ← takenR_rev h,
    settleRound_mergedRejected (by rw [takenR_getD hlt]; exact roundTask_onMain.trans hmain)
      (by rw [takenR_getD hlt]; exact reviewRerun_of_reviewing (roundTask_standing.trans h))
      (by rw [reviewRound_takenR h hlt]; exact RoundRules.copy_outcome hround)] at hA
  have hT := tellRejection_shape (takenR s t r) ((takenR s t r).s.tasks.getD (Case.index s r) default)
    (completedRow s t r) (reviewRound (takenR s t r).s ((takenR s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r) t).other
  generalize tellRejection (takenR s t r) ((takenR s t r).s.tasks.getD (Case.index s r) default) (completedRow s t r)
    (reviewRound (takenR s t r).s ((takenR s t r).s.tasks.getD (Case.index s r) default) (completedRow s t r) t).other
    byCompletion = X at hA hT
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := id hT
  have hXt : X.s.tasks = (takenR s t r).s.tasks := by rw [hs]
  obtain ⟨h1, h2, h3⟩ := advancesFrom_of (B := X) hv (by rw [hXt, takenR_length]; exact hlt)
    (by rw [hXt, takenR_getD hlt]; exact roundTask_id) (by rw [hXt, takenR_taskIndex, hti])
    (by rw [hs]; exact takenR_attests.trans ha) (fun _ => by rw [hXt, takenR_getD hlt]; exact roundTask_round h) hA
  exact ⟨⟨h1.trans (by rw [hs, takenR_s.1]; rfl), h2.trans (by rw [hs, takenR_s.1]; rfl)⟩, X, hT, h3⟩

/-- The step once rule 17 took a report that is not current. -/
theorem takenSt_left (hc : Case.current s r = false) : takenSt s t r = taken0 s t r := by
  have hr : takenRows s t r = putRow s.rows (completedRow s t r) := by
    simp [takenRows, hc]
  unfold takenSt taken0
  simp only [hc, Bool.false_and, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, closeOwed_eq, spend, hr]
  rfl

theorem afterTaken_left (hc : Case.current s r = false) :
    afterTaken s t r =
      let st := if (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = true then
        mergerCompleted { takenSt s t r with s.mergerOwed := false } r (Case.entry s r) else takenSt s t r
      if ((completedRow s t r).record != "") = true then (emit st (reportStepEffect s t r)).2 else st := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken,
    reportStepEffect]
  simp only [hc, Bool.not_false, ↓reduceIte, Id.run_pure]


/-- Group 4 and a report that left its phase, on a plan that does not attest; where the ids are distinct and no task
stands signed off before it (or a hold or the linger holds the sign-off pass). The acceptance report guard refuses a
report that would complete an acceptance's row, its task's or, through the role's highest-entry run, another task's, so
rule 17's write signs off no task (`signIdle_written`). -/
theorem clause_left (hT : Taken s r) (hnc : ¬ Current s r) (ha : s.attests = false)
    (hN : (s.tasks.map (·.id)).Nodup) (hI : SignOffVisit.SignIdle s) :
    (MergerCompletes s r → MergerOutcome s t r (report s t r).1 (report s t r).2) ∧
    (¬ MergerCompletes s r → LeftOutcome s t r (report s t r).1 (report s t r).2) := by
  have hc : Case.current s r = false := Bool.eq_false_iff.mpr hnc
  have hI0 : SignOffVisit.SignIdle (taken0 s t r).s :=
    signIdle_written hT hN hI rfl rfl rfl (fun id p role hk => takenRows_key id p role hk)
  rw [report_afterTaken hT, afterTaken_left hc, takenSt_left hc]
  dsimp only
  refine ⟨fun hm => ?_, fun hm => ?_⟩
  · have hm' : (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = true := by
      obtain ⟨h1, h2, h3⟩ := hm; simp [h1, h2, h3]
    simp only [hm', ↓reduceIte, mergerCompleted]
    by_cases hrec : ((completedRow s t r).record != "") = true
    · simp only [hrec, ↓reduceIte]
      rw [settleStep_off (by exact ha) (by exact SignOffVisit.signIdle_of rfl rfl rfl rfl hI0)]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, emit_eq, unId, taken0]
    · simp only [hrec, Bool.false_eq_true, ↓reduceIte]
      rw [settleStep_off (by exact ha) (by exact SignOffVisit.signIdle_of rfl rfl rfl rfl hI0)]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, emit_eq, unId, taken0]
  · have hm' : (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = false := by
      cases h : (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed)
      · rfl
      · simp only [Bool.and_eq_true, beq_iff_eq] at h
        exact absurd ⟨h.1.1, h.1.2, h.2⟩ hm
    simp only [hm', Bool.false_eq_true, ↓reduceIte]
    by_cases hrec : ((completedRow s t r).record != "") = true
    · simp only [hrec, ↓reduceIte]
      rw [settleStep_off (by exact ha) (by exact SignOffVisit.signIdle_of rfl rfl rfl rfl hI0)]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, emit_eq, unId, taken0]
    · simp only [hrec, Bool.false_eq_true, ↓reduceIte]
      rw [settleStep_off (by exact ha) (by exact SignOffVisit.signIdle_of rfl rfl rfl rfl hI0)]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, taken0]

end



/-! ## Group 2: the stuck review round -/

/-- What a stuck round tells: the reviewer's message, and the owner's review-stuck notice of `T`. -/
def StuckTell (s : State) (T : Task) (f : Effect) : Prop :=
  f.kind = EffectRoleMessage ∧ f.message.to = reviewerClaim s T ∧ f.message.role = Reviewer ∨
  f.kind = EffectNotice ∧ f.notice.kind = NoticeReviewStuck ∧ f.notice.to = s.owner ∧ f.notice.task = T.id ∧
    f.notice.place = T.«at»

/-- The finding a round stuck on the merge state tells: its hold, else its state. -/
def stuckFinding (rd : Round) : StuckTold :=
  if (rd.hold != "") = true then { state := "", hold := rd.hold } else { state := rd.state, hold := "" }

/-- The decision a round stuck on the merge state was told on: a linked pull request's, else the row's. -/
def stuckDecision (s : State) (row : Row) (rd : Round) : ReviewDecision :=
  if rd.other > 0 then (s.linked.getD (rd.other - 1) default).decision else row.decision

/-- A round stuck on the merge state was told the same way before: its finding at its head. -/
def toldBefore (s : State) (row : Row) (rd : Round) : Bool :=
  (toldFindings (stuckDecision s row rd) rd.head).contains (stuckFinding rd)

/-- The review-stuck notice of `T`. -/
def IsStuckNotice (s : State) (T : Task) (f : Effect) : Prop :=
  f.kind = EffectNotice ∧ f.notice.kind = NoticeReviewStuck ∧ f.notice.to = s.owner ∧ f.notice.task = T.id

/-- What a stepping keeps of its work while a round tells. -/
def Framed (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.runs = a.s.runs ∧ b.s.owed = a.s.owed ∧ b.s.attests = a.s.attests ∧
    b.s.applied = a.s.applied ∧ b.s.movedAt = a.s.movedAt ∧ b.s.owner = a.s.owner

theorem Framed.refl (a : Stepping) : Framed a a := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Framed.trans {a b c : Stepping} (h1 : Framed a b) (h2 : Framed b c) : Framed a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.1.trans h1.2.2.2.2.1, h2.2.2.2.2.2.1.trans h1.2.2.2.2.2.1, h2.2.2.2.2.2.2.trans h1.2.2.2.2.2.2⟩

theorem framed_emit (st : Stepping) (e : Effect) : Framed st (emit st e).2 := Framed.refl _

/-- The message a round stuck on the merge state sends its reviewer. -/
def stuckMessage (s : State) (T : Task) (rd : Round) : Effect :=
  { (default : Effect) with
    kind := EffectRoleMessage
    message := { «to» := reviewerClaim s T, role := Reviewer, body := stuckRoleMessageWords rd.reason } }

/-- The decision a round stuck on the merge state writes once it told its finding. -/
def toldDecision (s : State) (row : Row) (rd : Round) : ReviewDecision :=
  { stuckDecision s row rd with
    toldHead := rd.head, toldState := rd.state,
    told := toldFindings (stuckDecision s row rd) rd.head ++ [stuckFinding rd] }

/-- The review-stuck notice a round tells the owner. -/
def stuckNoticeOf (owner : String) (T : Task) (rd : Round) (topic : String) : Effect :=
  { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := owner, kind := NoticeReviewStuck, task := T.id, place := T.«at», summary := byCompletion,
      why := rd.reason, topic } }

/-- The linked pull requests with the `i`th's decision `d`. -/
def withDecision (linked : List PullRequest) (i : Nat) (d : ReviewDecision) : List PullRequest :=
  linked.set i { linked.getD i default with decision := d }

theorem tellStuckMergeState_eq (st : Stepping) (T : Task) (row : Row) (rd : Round) :
    tellStuckMergeState st T row rd byCompletion =
      if toldBefore st.s row rd = true then st else
        let st1 := if (reviewerClaim st.s T != "" && isIssueKey st.s.issue) = true then
          (emit st (stuckMessage st.s T rd)).2 else st
        let st2 := if rd.other > 0 then
            { st1 with s.linked := withDecision st1.s.linked (rd.other - 1) (toldDecision st.s row rd) }
          else { st1 with s.rows := putRow st1.s.rows { row with decision := toldDecision st.s row rd } }
        (emit st2 (stuckNoticeOf st2.s.owner T rd "")).2 := by
  unfold tellStuckMergeState toldBefore toldDecision stuckDecision stuckFinding stuckMessage stuckNoticeOf withDecision
  by_cases c1 : rd.other > 0 <;> by_cases c2 : (rd.hold != "") = true <;>
    simp only [c1, c2, ↓reduceIte, Bool.false_eq_true, Id.run_pure, Id.run_bind] <;>
    split <;> (try split) <;> rfl

theorem settleRound_stuck {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord}
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundStuck) :
    settleRound st ti row by_ at' c n w =
      roundOpens (if (reviewRound st.s (st.s.tasks.getD ti default) row at').cause = .stuckMergeState then
        tellStuckMergeState st (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at')
          by_
      else stuckRound st (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at') by_)
        ti by_ w := by
  unfold settleRound
  have h1 : (RoundOutcome.roundStuck == .roundRejected) = false := rfl
  have h2 : (RoundOutcome.roundStuck == .roundApproved) = false := rfl
  have h3 : (RoundOutcome.roundStuck == .roundStuck) = true := rfl
  simp only [hr, h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
  by_cases hm : (reviewRound st.s (st.s.tasks.getD ti default) row at').cause = .stuckMergeState
  · have hm' : ((reviewRound st.s (st.s.tasks.getD ti default) row at').cause == .stuckMergeState) = true := by
      rw [hm]; rfl
    simp only [hm', hm, ↓reduceIte]
    rfl
  · have hm' : ((reviewRound st.s (st.s.tasks.getD ti default) row at').cause == .stuckMergeState) = false := by
      simpa using hm
    simp only [hm', hm, Bool.false_eq_true, ↓reduceIte]
    rfl

/-- What a stuck round's settling leaves and tells: no task, run or owed task moves, and it tells only the
reviewer's message and the owner's review-stuck notice. -/
def StuckSettles (st : Stepping) (T : Task) (out : Stepping) (told notice : Prop) : Prop :=
  Framed st out ∧ ∃ l, out.effects = st.effects ++ l ∧ (∀ f ∈ l, StuckTell st.s T f) ∧
    (told → l = []) ∧ (notice → ∃ f ∈ l, IsStuckNotice st.s T f)

/-- R4 (N2, LEGION 2026-12-17 23:05Z; INFRA-3570 spec v109, R27, "A stuck round": "Legion tells the owner once for each
head and cause"): whether a round stuck other than on the merge state tells the owner at the reviewer's completion: it
does not wait on a deferred technical read or an owed merge forward, and the decision it is stuck on (a linked pull
request's, else the review row's as the step leaves it at that row's key) carries no mark of its cause and head yet
(`stuckWord`). -/
def stuckOtherSends (st : Stepping) (row : Row) (rd : Round) : Bool :=
  let pr := if rd.other > 0 then st.s.linked.getD (rd.other - 1) default else st.s.pullRequest
  let has := rd.other > 0 || st.s.pullRequest.state != ""
  let undecided := rd.cause == .stuckUndecided && has
  let waits := undecided &&
    ((row.decision.deferred != default && deferredFor row pr) ||
      (reviewedConflictingHead row pr && owedMergeForward st.s pr Reviewing))
  let rows := if (undecided && row.decision.deferred != default) = true then putRow st.s.rows (withoutDeferred row)
    else st.s.rows
  let d := if rd.other > 0 then pr.decision else (rowAt rows row.task row.place row.role).decision
  !waits && !d.stuck.contains (stuckWord rd)

theorem owedMergeForward_rows (s : State) (rows : List Row) (pr : PullRequest) (p : Phase) :
    owedMergeForward { s with rows } pr p = owedMergeForward s pr p := rfl

/-- A `for` loop over tasks whose body reads no task's round runs alike where one task's round alone was written. -/
theorem forIn_putTask_round {β : Type} (f : Task → β → Id (ForInStep β))
    (hf : ∀ (u : Task) (k : Int64) (b : β), f { u with round := k } b = f u b) :
    ∀ (l : List Task) (i : Nat) (k : Int64) (b : β),
      forIn (putTask l i { l.getD i default with round := k }) b f = forIn l b f
  | [], _, _, _ => by simp [putTask]
  | x :: xs, 0, k, b => by
    simp only [putTask, List.set_cons_zero, List.getD_cons_zero, List.forIn_cons, hf]
  | x :: xs, i + 1, k, b => by
    simp only [putTask, List.set_cons_succ, List.getD_cons_succ, List.forIn_cons]
    congr 1
    funext x'
    cases x' with
    | done b' => rfl
    | yield b' => exact forIn_putTask_round f hf xs i k b'

/-- `workerAt` reads no task's round. -/
theorem workerAt_round (l : List Task) (i : Nat) (k : Int64) (task : String) (p : Phase) :
    workerAt (putTask l i { l.getD i default with round := k }) task p = workerAt l task p := by
  unfold workerAt
  rw [forIn_putTask_round]
  intro u k' b
  rfl

/-- `owedMergeForward` reads no task's round. -/
theorem owedMergeForward_round (s : State) (ti : Nat) (k : Int64) (pr : PullRequest) (p : Phase) :
    owedMergeForward { s with tasks := putTask s.tasks ti { s.tasks.getD ti default with round := k } } pr p =
      owedMergeForward s pr p := by
  unfold owedMergeForward
  dsimp only
  rw [workerAt_round]

/-- Whether a stuck round tells reads no task's round. -/
theorem stuckOtherSends_clear (X : Stepping) (ti : Nat) (row : Row) (rd : Round) :
    stuckOtherSends (clearRound X ti).2 row rd = stuckOtherSends X row rd := by
  have h : owedMergeForward (clearRound X ti).2.s = owedMergeForward X.s := by
    rw [clearRound_state]
    funext pr p
    exact owedMergeForward_round X.s ti 0 pr p
  unfold stuckOtherSends
  rw [h]
  rfl

/-- Whether a round stuck on the merge state was told before reads no task's round. -/
theorem toldBefore_clear (X : Stepping) (ti : Nat) (row : Row) (rd : Round) :
    toldBefore (clearRound X ti).2.s row rd = toldBefore X.s row rd := by rw [clearRound_state]; rfl

/-- What a stuck round tells reads no task's round. -/
theorem stuckTell_clear (X : Stepping) (ti : Nat) (T : Task) (f : Effect) :
    StuckTell (clearRound X ti).2.s T f = StuckTell X.s T f := by rw [clearRound_state]; rfl

theorem isStuckNotice_clear (X : Stepping) (ti : Nat) (T : Task) (f : Effect) :
    IsStuckNotice (clearRound X ti).2.s T f = IsStuckNotice X.s T f := by rw [clearRound_state]; rfl

theorem byCompletion_answer : (byCompletion == byAnswer) = false := by decide

theorem stuckSettles_ite {st : Stepping} {T : Task} {c : Prop} [Decidable c] {a b : Stepping} {A B : Prop}
    (ha : c → StuckSettles st T a A B) (hb : ¬ c → StuckSettles st T b A B) :
    StuckSettles st T (if c then a else b) A B := by
  by_cases h : c
  · rw [if_pos h]; exact ha h
  · rw [if_neg h]; exact hb h

theorem stuckOther_exact (st : Stepping) (T : Task) (row : Row) (rd : Round) :
    StuckSettles st T (stuckRound st T row rd byCompletion) (stuckOtherSends st row rd = false)
      (stuckOtherSends st row rd = true) := by
  have hq : ∀ x : Stepping, Framed st x → x.effects = st.effects → stuckOtherSends st row rd = false →
      StuckSettles st T x (stuckOtherSends st row rd = false) (stuckOtherSends st row rd = true) := by
    intro x hF he hs
    refine ⟨hF, [], ?_, ?_, ?_, ?_⟩
    · rw [he, List.append_nil]
    · simp
    · exact fun _ => rfl
    · intro h; rw [hs] at h; cases h
  have hn : ∀ (x : Stepping) (f : Effect), Framed st x → x.effects = st.effects → stuckOtherSends st row rd = true →
      f.kind = EffectNotice → f.notice.kind = NoticeReviewStuck → f.notice.to = st.s.owner → f.notice.task = T.id →
      f.notice.place = T.«at» →
      StuckSettles st T (emit x f).2 (stuckOtherSends st row rd = false) (stuckOtherSends st row rd = true) := by
    intro x f hF he hs h1 h2 h3 h4 h5
    obtain ⟨g1, g2, g3, g4, g5, g6, g7⟩ := hF
    refine ⟨?_, [{ f with id := x.s.lastEffect + 1 }], ?_, ?_, ?_, ?_⟩
    · exact ⟨by simp [emit_eq, g1], by simp [emit_eq, g2], by simp [emit_eq, g3], by simp [emit_eq, g4],
        by simp [emit_eq, g5], by simp [emit_eq, g6], by simp [emit_eq, g7]⟩
    · simp [emit_eq, he]
    · intro g hg
      simp only [List.mem_singleton] at hg
      subst hg
      exact Or.inr ⟨h1, h2, h3, h4, h5⟩
    · intro h; rw [hs] at h; cases h
    · exact fun _ => ⟨_, List.mem_singleton_self _, h1, h2, h3, h4⟩
  -- Branch by branch, as `stuckRound` reads (Step.lean): the linked pull request or the task's own, the deferral and
  -- the owed merge forward it waits on, then the mark.
  generalize hS : stuckOtherSends st row rd = S at hq hn ⊢
  unfold stuckOtherSends at hS
  unfold stuckRound
  simp only [byCompletion_answer, Bool.not_false, Bool.and_true, Bool.true_and, owedMergeForward_rows] at hS ⊢
  by_cases hO : rd.other > 0
  · simp only [hO, ↓reduceIte, decide_true, Bool.true_or, Bool.and_true] at hS ⊢
    by_cases hU : (rd.cause == StuckCause.stuckUndecided) = true
    · simp only [hU, ↓reduceIte, Bool.true_and] at hS ⊢
      by_cases hD : (row.decision.deferred != default) = true
      · simp only [hD, ↓reduceIte, Bool.true_and] at hS ⊢
        by_cases hF : deferredFor row (st.s.linked.getD (rd.other - 1) default) = true
        · simp only [hF, ↓reduceIte] at hS ⊢
          exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
        · rw [Bool.not_eq_true] at hF
          simp only [hF, ↓reduceIte, Bool.false_eq_true, Bool.false_or] at hS ⊢
          by_cases hW : (reviewedConflictingHead row (st.s.linked.getD (rd.other - 1) default) &&
              owedMergeForward st.s (st.s.linked.getD (rd.other - 1) default) Reviewing) = true
          · simp only [hW, ↓reduceIte] at hS ⊢
            exact hq _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl)
          · rw [Bool.not_eq_true] at hW
            simp only [hW, ↓reduceIte, Bool.false_eq_true, Bool.not_false, Bool.true_and] at hS ⊢
            by_cases hC : (st.s.linked.getD (rd.other - 1) default).decision.stuck.contains (stuckWord rd) = true
            · simp only [hC, ↓reduceIte] at hS ⊢
              exact hq _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl)
            · rw [Bool.not_eq_true] at hC
              simp only [hC, ↓reduceIte, Bool.false_eq_true] at hS ⊢
              split <;> exact hn _ _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl) rfl rfl rfl rfl rfl
      · rw [Bool.not_eq_true] at hD
        simp only [hD, ↓reduceIte, Bool.false_eq_true, Bool.false_and, Bool.false_or] at hS ⊢
        by_cases hW : (reviewedConflictingHead row (st.s.linked.getD (rd.other - 1) default) &&
            owedMergeForward st.s (st.s.linked.getD (rd.other - 1) default) Reviewing) = true
        · simp only [hW, ↓reduceIte] at hS ⊢
          exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
        · rw [Bool.not_eq_true] at hW
          simp only [hW, ↓reduceIte, Bool.false_eq_true, Bool.not_false, Bool.true_and] at hS ⊢
          by_cases hC : (st.s.linked.getD (rd.other - 1) default).decision.stuck.contains (stuckWord rd) = true
          · simp only [hC, ↓reduceIte] at hS ⊢
            exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
          · rw [Bool.not_eq_true] at hC
            simp only [hC, ↓reduceIte, Bool.false_eq_true] at hS ⊢
            split <;> exact hn _ _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl) rfl rfl rfl rfl rfl
    · rw [Bool.not_eq_true] at hU
      simp only [hU, ↓reduceIte, Bool.false_eq_true, Bool.false_and, Bool.not_false, Bool.true_and] at hS ⊢
      by_cases hC : (st.s.linked.getD (rd.other - 1) default).decision.stuck.contains (stuckWord rd) = true
      · simp only [hC, ↓reduceIte] at hS ⊢
        exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
      · rw [Bool.not_eq_true] at hC
        simp only [hC, ↓reduceIte, Bool.false_eq_true] at hS ⊢
        split <;> exact hn _ _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl) rfl rfl rfl rfl rfl
  · simp only [hO, ↓reduceIte, decide_false, Bool.false_or] at hS ⊢
    by_cases hU : (rd.cause == StuckCause.stuckUndecided && st.s.pullRequest.state != "") = true
    · simp only [hU, ↓reduceIte, Bool.true_and] at hS ⊢
      by_cases hD : (row.decision.deferred != default) = true
      · simp only [hD, ↓reduceIte, Bool.true_and] at hS ⊢
        by_cases hF : deferredFor row st.s.pullRequest = true
        · simp only [hF, ↓reduceIte] at hS ⊢
          exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
        · rw [Bool.not_eq_true] at hF
          simp only [hF, ↓reduceIte, Bool.false_eq_true, Bool.false_or] at hS ⊢
          by_cases hW : (reviewedConflictingHead row st.s.pullRequest &&
              owedMergeForward st.s st.s.pullRequest Reviewing) = true
          · simp only [hW, ↓reduceIte] at hS ⊢
            exact hq _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl)
          · rw [Bool.not_eq_true] at hW
            simp only [hW, ↓reduceIte, Bool.false_eq_true, Bool.not_false, Bool.true_and] at hS ⊢
            by_cases hC : (rowAt (putRow st.s.rows (withoutDeferred row)) row.task row.place
                row.role).decision.stuck.contains (stuckWord rd) = true
            · simp only [hC, ↓reduceIte] at hS ⊢
              exact hq _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl)
            · rw [Bool.not_eq_true] at hC
              simp only [hC, ↓reduceIte, Bool.false_eq_true] at hS ⊢
              split <;> exact hn _ _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl) rfl rfl rfl rfl rfl
      · rw [Bool.not_eq_true] at hD
        simp only [hD, ↓reduceIte, Bool.false_eq_true, Bool.false_and, Bool.false_or] at hS ⊢
        by_cases hW : (reviewedConflictingHead row st.s.pullRequest &&
            owedMergeForward st.s st.s.pullRequest Reviewing) = true
        · simp only [hW, ↓reduceIte] at hS ⊢
          exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
        · rw [Bool.not_eq_true] at hW
          simp only [hW, ↓reduceIte, Bool.false_eq_true, Bool.not_false, Bool.true_and] at hS ⊢
          by_cases hC : (rowAt st.s.rows row.task row.place row.role).decision.stuck.contains (stuckWord rd) = true
          · simp only [hC, ↓reduceIte] at hS ⊢
            exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
          · rw [Bool.not_eq_true] at hC
            simp only [hC, ↓reduceIte, Bool.false_eq_true] at hS ⊢
            split <;> exact hn _ _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl) rfl rfl rfl rfl rfl
    · rw [Bool.not_eq_true] at hU
      simp only [hU, ↓reduceIte, Bool.false_eq_true, Bool.false_and, Bool.not_false, Bool.true_and] at hS ⊢
      by_cases hC : (rowAt st.s.rows row.task row.place row.role).decision.stuck.contains (stuckWord rd) = true
      · simp only [hC, ↓reduceIte] at hS ⊢
        exact hq _ (Framed.refl _) rfl (by rw [← hS]; rfl)
      · rw [Bool.not_eq_true] at hC
        simp only [hC, ↓reduceIte, Bool.false_eq_true] at hS ⊢
        split <;> exact hn _ _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl (by rw [← hS]; rfl) rfl rfl rfl rfl rfl

/-- A round stuck on the merge state tells the reviewer's message and the owner's review-stuck notice, unless it
told the same finding at the same head before. -/
theorem tellStuckMergeState_tells (st : Stepping) (T : Task) (row : Row) (rd : Round) :
    StuckSettles st T (tellStuckMergeState st T row rd byCompletion) (toldBefore st.s row rd = true)
      (toldBefore st.s row rd = false) := by
  rw [tellStuckMergeState_eq]
  by_cases ht : toldBefore st.s row rd = true
  · simp only [ht, ↓reduceIte]
    exact ⟨Framed.refl _, [], by simp, by simp, fun _ => rfl, fun h => by simp_all⟩
  · have ht' : toldBefore st.s row rd = false := by simpa using ht
    simp only [ht', Bool.false_eq_true, ↓reduceIte]
    by_cases hv : (reviewerClaim st.s T != "" && isIssueKey st.s.issue) = true
    · simp only [hv, ↓reduceIte]
      by_cases ho : rd.other > 0
      · simp only [ho, ↓reduceIte]
        refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, [_, _], List.append_assoc _ _ _, ?_, fun h => by simp_all, fun _ =>
          ⟨_, List.mem_cons_of_mem _ (List.mem_singleton_self _), rfl, rfl, rfl, rfl⟩⟩
        intro f hf
        simp only [List.mem_cons, List.mem_singleton, List.not_mem_nil, or_false] at hf
        rcases hf with hf | hf <;> subst hf
        · exact Or.inl ⟨rfl, rfl, rfl⟩
        · exact Or.inr ⟨rfl, rfl, rfl, rfl, rfl⟩
      · simp only [ho, ↓reduceIte]
        refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, [_, _], List.append_assoc _ _ _, ?_, fun h => by simp_all, fun _ =>
          ⟨_, List.mem_cons_of_mem _ (List.mem_singleton_self _), rfl, rfl, rfl, rfl⟩⟩
        intro f hf
        simp only [List.mem_cons, List.mem_singleton, List.not_mem_nil, or_false] at hf
        rcases hf with hf | hf <;> subst hf
        · exact Or.inl ⟨rfl, rfl, rfl⟩
        · exact Or.inr ⟨rfl, rfl, rfl, rfl, rfl⟩
    · have hv' : (reviewerClaim st.s T != "" && isIssueKey st.s.issue) = false := by simpa using hv
      simp only [hv', Bool.false_eq_true, ↓reduceIte]
      by_cases ho : rd.other > 0 <;> simp only [ho, ↓reduceIte] <;>
      · refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, [_], rfl, ?_, fun h => by simp_all, fun _ =>
          ⟨_, List.mem_singleton_self _, rfl, rfl, rfl, rfl⟩⟩
        intro f hf
        simp only [List.mem_singleton] at hf
        subst hf
        exact Or.inr ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- A stuck round emits no new notice: on the merge state, its finding was told at its head before; on any other cause
(R4, N2: told from the marks), it waits on a deferred read or an owed merge forward, or the decision it is stuck on
already carries the mark of its cause and head. -/
def StuckToldBefore (s : State) (t : Core.Time) (r : Report) : Prop :=
  if (round s t r).cause = .stuckMergeState then toldBefore s (completedRow s t r) (round s t r) = true
  else stuckOtherSends (taken0 s t r) (completedRow s t r) (round s t r) = false

/-- A stuck round emits a new owner notice (R4, N2: on a cause other than the merge state, where the decision it is
stuck on carries no mark of its cause and head yet). -/
def StuckTells (s : State) (t : Core.Time) (r : Report) : Prop :=
  if (round s t r).cause = .stuckMergeState then toldBefore s (completedRow s t r) (round s t r) = false
  else stuckOtherSends (taken0 s t r) (completedRow s t r) (round s t r) = true

instance (s : State) (t : Core.Time) (r : Report) : Decidable (StuckTells s t r) := by
  unfold StuckTells; infer_instance

instance (s : State) (t : Core.Time) (r : Report) : Decidable (StuckToldBefore s t r) := by
  unfold StuckToldBefore; infer_instance

/-- doc.go lines 736-746, with R4 (N2, LEGION 2026-12-17 23:05Z; INFRA-3570 spec v109, R27, "A stuck round"): what
settling a stuck round may write into a decision `d`: it marks it told (ToldHead, ToldState, Told), or adds the mark
of the stuck cause and head to its marks (`stuck`), or drops its Deferred, with the whole decision but its marks where
it held no State and no Refused. It writes no review: a decision it keeps keeps its State, Head, Body and Person. The
marks it leaves are `d`'s, with at most one word appended. -/
def StuckMarked (d d' : ReviewDecision) : Prop :=
  (d' = { d with toldHead := d'.toldHead, toldState := d'.toldState, told := d'.told } ∨
    d' = { d with stuck := d'.stuck } ∨ d' = { d with deferred := default, stuck := d'.stuck } ∨
    d.state = "" ∧ d.refused = "" ∧ d' = { (default : ReviewDecision) with stuck := d'.stuck }) ∧
  (d'.stuck = d.stuck ∨ d'.stuck ≠ [] ∧ d'.stuck.dropLast = d.stuck)

instance (d d' : ReviewDecision) : Decidable (StuckMarked d d') := by unfold StuckMarked; infer_instance

/-- The rows `rows` a stuck round's settle leaves from `base`, settling the round on `row`: `base`'s, but rows of
`row`'s key, read from `base` or `row` itself, may have their decisions marked (`StuckMarked`). Since S3 the round reads
the row at that key again before it marks it (`stuckRound`, R4). -/
def RowsMarkedFrom (base : List Row) (row : Row) (rows : List Row) : Prop :=
  (∀ y ∈ rows, y ∈ base ∨ ∃ x, (x ∈ base ∨ x = row) ∧ keyOf x = keyOf row ∧
    ∃ d, y = { x with decision := d } ∧ StuckMarked x.decision d) ∧
  ∀ x ∈ base, x ∈ rows ∨ keyOf x = keyOf row

/-- The rows a stuck round's settle leaves: rule 17's rows, but rows of the completed row's key may have their
decisions marked (`StuckMarked`). -/
def RowsMarked (s : State) (t : Core.Time) (r : Report) (rows : List Row) : Prop :=
  RowsMarkedFrom (takenRows s t r) (completedRow s t r) rows

/-- The linked pull requests a stuck round's settle leaves: `linked`, but one's decision may be `StuckMarked`. -/
def LinkedMarked (linked linked' : List PullRequest) : Prop :=
  linked' = linked ∨ ∃ (i : Nat) (h : i < linked.length) (d : ReviewDecision),
    StuckMarked linked[i].decision d ∧ linked' = linked.set i { linked[i] with decision := d }

theorem mem_put_cases [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (h : y ∈ put l v cmp) :
    y = v ∨ y ∈ l := by
  unfold put at h
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at h
  dsimp only at h
  split at h
  · rcases List.mem_or_eq_of_mem_set h with h | h
    · exact Or.inr h
    · exact Or.inl h
  · simp only [List.mem_append, List.mem_cons] at h
    rcases h with h | h | h
    · exact Or.inr (List.mem_of_mem_take h)
    · exact Or.inl h
    · exact Or.inr (List.mem_of_mem_drop h)

theorem linkedMarked_set (linked : List PullRequest) (i : Nat) (d : ReviewDecision)
    (hd : StuckMarked (linked.getD i default).decision d) :
    LinkedMarked linked (linked.set i { linked.getD i default with decision := d }) := by
  by_cases hi : i < linked.length
  · have hg : linked.getD i default = linked[i] := by
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
    rw [hg] at hd ⊢
    exact Or.inr ⟨i, hi, d, hd, rfl⟩
  · exact Or.inl (List.set_eq_of_length_le (by omega))

/-- What a stuck round's settle leaves of the stepping: only the last effect id, the rows of the row it settles, whose
decisions it may mark, and the linked pull requests, one of whose decisions it may mark. -/
def SettlesMarked (st out : Stepping) (row : Row) : Prop :=
  ∃ L rows linked, out.s = { st.s with lastEffect := L, rows := rows, linked := linked } ∧
    RowsMarkedFrom st.s.rows row rows ∧ LinkedMarked st.s.linked linked

theorem rowsMarkedFrom_refl (base : List Row) (row : Row) : RowsMarkedFrom base row base :=
  ⟨fun y hy => Or.inl hy, fun x hx => Or.inl hx⟩

theorem keyOf_ne_iff (x y : Row) : keyOf x ≠ keyOf y ↔ ¬ (x.task = y.task ∧ x.place = y.place ∧ x.role = y.role) := by
  simp [keyOf]

/-- One decision marked at `row`'s key. -/
theorem rowsMarkedFrom_putRow {base : List Row} {row x : Row} {d : ReviewDecision} (hx : x ∈ base ∨ x = row)
    (hk : keyOf x = keyOf row) (hd : StuckMarked x.decision d) :
    RowsMarkedFrom base row (putRow base { x with decision := d }) := by
  refine ⟨fun y hy => ?_, fun z hz => ?_⟩
  · rcases mem_put_cases hy with rfl | hy
    · exact Or.inr ⟨x, hx, hk, d, rfl, hd⟩
    · exact Or.inl hy
  · by_cases hzk : keyOf z = keyOf row
    · exact Or.inr hzk
    · refine Or.inl (mem_putRow_of_mem hz ?_)
      have : keyOf z ≠ keyOf { x with decision := d } := by rw [show keyOf { x with decision := d } = keyOf x from rfl, hk]; exact hzk
      exact (keyOf_ne_iff _ _).mp this

theorem rowsMarked_of {s : State} {t : Core.Time} {r : Report} {rows : List Row}
    (h : rows = takenRows s t r ∨ ∃ d, StuckMarked (completedRow s t r).decision d ∧
      rows = putRow (takenRows s t r) { completedRow s t r with decision := d }) : RowsMarked s t r rows := by
  rcases h with rfl | ⟨d, hd, rfl⟩
  · exact rowsMarkedFrom_refl _ _
  · exact rowsMarkedFrom_putRow (Or.inr rfl) rfl hd

theorem rowAt_keyOf (rows : List Row) (row : Row) :
    keyOf (rowAt rows row.task row.place row.role) = keyOf row := by
  obtain ⟨h1, h2, h3⟩ := rowAt_key rows row.task row.place row.role
  simp [keyOf, h1, h2, h3]

/-- `rowAt` at the key of a row the rows hold reads one of them. -/
theorem rowAt_mem {rows : List Row} {x : Row} {task : String} {place : Int64} {role : String} (h : x ∈ rows)
    (hk : x.task = task ∧ x.place = place ∧ x.role = role) : rowAt rows task place role ∈ rows := by
  induction rows with
  | nil => cases h
  | cons y rows ih =>
    unfold rowAt at ih ⊢
    rw [rowOf_cons]
    by_cases hy : (y.task == task && y.place == place && y.role == role) = true
    · simp only [hy, ↓reduceIte]
      exact List.mem_cons_self
    · simp only [hy, Bool.false_eq_true, ↓reduceIte]
      rcases List.mem_cons.mp h with rfl | h'
      · simp [hk.1, hk.2.1, hk.2.2] at hy
      · exact List.mem_cons_of_mem _ (ih h')

theorem withoutDeferred_marks (row : Row) :
    ∃ d, StuckMarked row.decision d ∧ withoutDeferred row = { row with decision := d } := by
  unfold withoutDeferred
  simp only [Id.run_pure, Id.run_bind]
  split
  · rename_i h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    refine ⟨_, ?_, rfl⟩
    exact ⟨Or.inr (Or.inr (Or.inr ⟨h.2, h.1, rfl⟩)), Or.inl rfl⟩
  · refine ⟨_, ?_, rfl⟩
    exact ⟨Or.inr (Or.inr (Or.inl rfl)), Or.inl rfl⟩

/-- The mark of a stuck cause and head appended to a decision's marks. -/
theorem stuckMarked_append (d : ReviewDecision) (w : String) : StuckMarked d { d with stuck := d.stuck ++ [w] } :=
  ⟨Or.inr (Or.inl rfl), Or.inr ⟨by simp, by simp⟩⟩

/-- A deferral dropped, then the mark appended. -/
theorem withoutDeferred_append (row : Row) (w : String) :
    StuckMarked row.decision
      { (withoutDeferred row).decision with stuck := (withoutDeferred row).decision.stuck ++ [w] } := by
  unfold withoutDeferred
  simp only [Id.run_pure, Id.run_bind]
  split
  · rename_i h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact ⟨Or.inr (Or.inr (Or.inr ⟨h.2, h.1, rfl⟩)), Or.inr ⟨by simp, by simp⟩⟩
  · exact ⟨Or.inr (Or.inr (Or.inl rfl)), Or.inr ⟨by simp, by simp⟩⟩

/-- The deferral dropped from `row`. -/
theorem rowsMarked_wd (base : List Row) (row : Row) :
    RowsMarkedFrom base row (putRow base (withoutDeferred row)) := by
  obtain ⟨d, hd, hw⟩ := withoutDeferred_marks row
  rw [hw]
  exact rowsMarkedFrom_putRow (Or.inr rfl) rfl hd

/-- The deferral dropped from `row`, then the mark appended at its key, on the row read there again. -/
theorem rowsMarked_wd_mark (base : List Row) (row : Row) (w : String) :
    RowsMarkedFrom base row (putRow (putRow base (withoutDeferred row))
      { rowAt (putRow base (withoutDeferred row)) row.task row.place row.role with
        decision := { (rowAt (putRow base (withoutDeferred row)) row.task row.place row.role).decision with
          stuck := (rowAt (putRow base (withoutDeferred row)) row.task row.place row.role).decision.stuck ++ [w] } }) := by
  obtain ⟨d1, hd1, hw⟩ := withoutDeferred_marks row
  have hmem : withoutDeferred row ∈ putRow base (withoutDeferred row) := mem_putRow_self _ _
  have hk0 : keyOf (rowAt (putRow base (withoutDeferred row)) row.task row.place row.role) = keyOf row :=
    rowAt_keyOf _ _
  have hx := rowAt_mem (task := row.task) (place := row.place) (role := row.role) hmem
    (by rw [hw]; exact ⟨rfl, rfl, rfl⟩)
  have hwa := withoutDeferred_append row w
  generalize rowAt (putRow base (withoutDeferred row)) row.task row.place row.role = x at hx hk0 ⊢
  rw [hw] at hx hwa ⊢
  refine ⟨fun y hy => ?_, fun z hz => ?_⟩
  · rcases mem_put_cases hy with rfl | hy
    · rcases mem_put_cases hx with rfl | hx
      · exact Or.inr ⟨row, Or.inr rfl, rfl, _, rfl, hwa⟩
      · exact Or.inr ⟨x, Or.inl hx, hk0, _, rfl, stuckMarked_append _ _⟩
    · rcases mem_put_cases hy with rfl | hy
      · exact Or.inr ⟨row, Or.inr rfl, rfl, d1, rfl, hd1⟩
      · exact Or.inl hy
  · by_cases hzk : keyOf z = keyOf row
    · exact Or.inr hzk
    · have h1 : z ∈ putRow base { row with decision := d1 } := mem_putRow_of_mem hz ((keyOf_ne_iff _ _).mp hzk)
      have h2 : keyOf z ≠ keyOf x := by rw [hk0]; exact hzk
      exact Or.inl (mem_putRow_of_mem h1 ((keyOf_ne_iff _ _).mp h2))

theorem tellStuckMergeState_marks (st : Stepping) (T : Task) (row : Row) (rd : Round) :
    SettlesMarked st (tellStuckMergeState st T row rd byCompletion) row := by
  rw [tellStuckMergeState_eq]
  by_cases ht : toldBefore st.s row rd = true
  · simp only [ht, ↓reduceIte]
    exact ⟨st.s.lastEffect, st.s.rows, st.s.linked, rfl, rowsMarkedFrom_refl _ _, Or.inl rfl⟩
  · simp only [ht, Bool.false_eq_true, ↓reduceIte]
    have hrow : ¬ rd.other > 0 → StuckMarked row.decision (toldDecision st.s row rd) := fun ho =>
      ⟨Or.inl (by simp only [toldDecision, stuckDecision, ho, ↓reduceIte]),
        Or.inl (by simp only [toldDecision, stuckDecision, ho, ↓reduceIte])⟩
    have hlinked : rd.other > 0 →
        StuckMarked (st.s.linked.getD (rd.other - 1) default).decision (toldDecision st.s row rd) := fun ho =>
      ⟨Or.inl (by simp only [toldDecision, stuckDecision, ho, ↓reduceIte]),
        Or.inl (by simp only [toldDecision, stuckDecision, ho, ↓reduceIte])⟩
    by_cases hv : (reviewerClaim st.s T != "" && isIssueKey st.s.issue) = true <;>
      simp only [hv, ↓reduceIte, Bool.false_eq_true] <;>
      by_cases ho : rd.other > 0 <;> simp only [ho, ↓reduceIte]
    · exact ⟨_, _, _, rfl, rowsMarkedFrom_refl _ _, linkedMarked_set _ _ _ (hlinked ho)⟩
    · exact ⟨_, _, _, rfl, rowsMarkedFrom_putRow (Or.inr rfl) rfl (hrow ho), Or.inl rfl⟩
    · exact ⟨_, _, _, rfl, rowsMarkedFrom_refl _ _, linkedMarked_set _ _ _ (hlinked ho)⟩
    · exact ⟨_, _, _, rfl, rowsMarkedFrom_putRow (Or.inr rfl) rfl (hrow ho), Or.inl rfl⟩

theorem stuckOther_marks (st : Stepping) (T : Task) (row : Row) (rd : Round) (hrow : row ∈ st.s.rows) :
    SettlesMarked st (stuckRound st T row rd byCompletion) row := by
  have hat := rowAt_mem (task := row.task) (place := row.place) (role := row.role) hrow ⟨rfl, rfl, rfl⟩
  have h0 : SettlesMarked st st row := ⟨_, _, _, rfl, rowsMarkedFrom_refl _ _, Or.inl rfl⟩
  -- Branch by branch, as `stuckRound` reads (Step.lean), as in `stuckOther_exact`.
  unfold stuckRound
  simp only [byCompletion_answer, Bool.not_false, Bool.and_true, Bool.true_and, owedMergeForward_rows]
  by_cases hO : rd.other > 0
  · simp only [hO, ↓reduceIte]
    by_cases hU : (rd.cause == StuckCause.stuckUndecided) = true
    · simp only [hU, ↓reduceIte]
      by_cases hD : (row.decision.deferred != default) = true
      · simp only [hD, ↓reduceIte]
        by_cases hF : deferredFor row (st.s.linked.getD (rd.other - 1) default) = true
        · simp only [hF, ↓reduceIte]
          exact h0
        · rw [Bool.not_eq_true] at hF
          simp only [hF, ↓reduceIte, Bool.false_eq_true]
          by_cases hW : (reviewedConflictingHead row (st.s.linked.getD (rd.other - 1) default) &&
              owedMergeForward st.s (st.s.linked.getD (rd.other - 1) default) Reviewing) = true
          · simp only [hW, ↓reduceIte]
            exact ⟨_, _, _, rfl, rowsMarked_wd _ _, Or.inl rfl⟩
          · rw [Bool.not_eq_true] at hW
            simp only [hW, ↓reduceIte, Bool.false_eq_true]
            by_cases hC : (st.s.linked.getD (rd.other - 1) default).decision.stuck.contains (stuckWord rd) = true
            · simp only [hC, ↓reduceIte]
              exact ⟨_, _, _, rfl, rowsMarked_wd _ _, Or.inl rfl⟩
            · rw [Bool.not_eq_true] at hC
              simp only [hC, ↓reduceIte, Bool.false_eq_true]
              split <;>
                exact ⟨_, _, _, rfl, rowsMarked_wd _ _, linkedMarked_set _ _ _ (stuckMarked_append _ _)⟩
      · rw [Bool.not_eq_true] at hD
        simp only [hD, ↓reduceIte, Bool.false_eq_true]
        by_cases hW : (reviewedConflictingHead row (st.s.linked.getD (rd.other - 1) default) &&
            owedMergeForward st.s (st.s.linked.getD (rd.other - 1) default) Reviewing) = true
        · simp only [hW, ↓reduceIte]
          exact h0
        · rw [Bool.not_eq_true] at hW
          simp only [hW, ↓reduceIte, Bool.false_eq_true]
          by_cases hC : (st.s.linked.getD (rd.other - 1) default).decision.stuck.contains (stuckWord rd) = true
          · simp only [hC, ↓reduceIte]
            exact h0
          · rw [Bool.not_eq_true] at hC
            simp only [hC, ↓reduceIte, Bool.false_eq_true]
            split <;>
              exact ⟨_, _, _, rfl, rowsMarkedFrom_refl _ _, linkedMarked_set _ _ _ (stuckMarked_append _ _)⟩
    · rw [Bool.not_eq_true] at hU
      simp only [hU, ↓reduceIte, Bool.false_eq_true]
      by_cases hC : (st.s.linked.getD (rd.other - 1) default).decision.stuck.contains (stuckWord rd) = true
      · simp only [hC, ↓reduceIte]
        exact h0
      · rw [Bool.not_eq_true] at hC
        simp only [hC, ↓reduceIte, Bool.false_eq_true]
        split <;>
          exact ⟨_, _, _, rfl, rowsMarkedFrom_refl _ _, linkedMarked_set _ _ _ (stuckMarked_append _ _)⟩
  · simp only [hO, ↓reduceIte]
    by_cases hU : (rd.cause == StuckCause.stuckUndecided && st.s.pullRequest.state != "") = true
    · simp only [hU, ↓reduceIte]
      by_cases hD : (row.decision.deferred != default) = true
      · simp only [hD, ↓reduceIte]
        by_cases hF : deferredFor row st.s.pullRequest = true
        · simp only [hF, ↓reduceIte]
          exact h0
        · rw [Bool.not_eq_true] at hF
          simp only [hF, ↓reduceIte, Bool.false_eq_true]
          by_cases hW : (reviewedConflictingHead row st.s.pullRequest &&
              owedMergeForward st.s st.s.pullRequest Reviewing) = true
          · simp only [hW, ↓reduceIte]
            exact ⟨_, _, _, rfl, rowsMarked_wd _ _, Or.inl rfl⟩
          · rw [Bool.not_eq_true] at hW
            simp only [hW, ↓reduceIte, Bool.false_eq_true]
            by_cases hC : (rowAt (putRow st.s.rows (withoutDeferred row)) row.task row.place
                row.role).decision.stuck.contains (stuckWord rd) = true
            · simp only [hC, ↓reduceIte]
              exact ⟨_, _, _, rfl, rowsMarked_wd _ _, Or.inl rfl⟩
            · rw [Bool.not_eq_true] at hC
              simp only [hC, ↓reduceIte, Bool.false_eq_true]
              split <;> exact ⟨_, _, _, rfl, rowsMarked_wd_mark _ _ _, Or.inl rfl⟩
      · rw [Bool.not_eq_true] at hD
        simp only [hD, ↓reduceIte, Bool.false_eq_true]
        by_cases hW : (reviewedConflictingHead row st.s.pullRequest &&
            owedMergeForward st.s st.s.pullRequest Reviewing) = true
        · simp only [hW, ↓reduceIte]
          exact h0
        · rw [Bool.not_eq_true] at hW
          simp only [hW, ↓reduceIte, Bool.false_eq_true]
          by_cases hC : (rowAt st.s.rows row.task row.place row.role).decision.stuck.contains (stuckWord rd) = true
          · simp only [hC, ↓reduceIte]
            exact h0
          · rw [Bool.not_eq_true] at hC
            simp only [hC, ↓reduceIte, Bool.false_eq_true]
            split <;> exact ⟨_, _, _, rfl,
              rowsMarkedFrom_putRow (Or.inl hat) (rowAt_keyOf _ _) (stuckMarked_append _ _), Or.inl rfl⟩
    · rw [Bool.not_eq_true] at hU
      simp only [hU, ↓reduceIte, Bool.false_eq_true]
      by_cases hC : (rowAt st.s.rows row.task row.place row.role).decision.stuck.contains (stuckWord rd) = true
      · simp only [hC, ↓reduceIte]
        exact h0
      · rw [Bool.not_eq_true] at hC
        simp only [hC, ↓reduceIte, Bool.false_eq_true]
        split <;> exact ⟨_, _, _, rfl,
          rowsMarkedFrom_putRow (Or.inl hat) (rowAt_keyOf _ _) (stuckMarked_append _ _), Or.inl rfl⟩

/-- Group 2's outcome: no task moves (the task's round as `RoundOn` states, INFRA-6532 spec R7 revised 2026-12-19),
and the round tells only the reviewer's message and the owner's review-stuck notice; nothing where it was stuck the
same way before (R4: on a cause other than the merge state, told from the marks), the notice where it tells; then the
round and the round's wait on GitHub (`waitRead`, R3). But for its tasks the state is rule 17's taken state but for the
decisions the stuck round marks (doc.go lines 736-746) and the last effect id: a stuck report writes no review into a
decision. -/
def StuckOutcome (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  TakenBase s t r s' ∧ RoundOn s t r s.tasks s' ∧ s'.runs = s.runs ∧ s'.owed = owedLeft s r ∧
  (∃ l, Same effs (closes s r ++ l ++ roundOf s t r s' ++ waitRead s t r) ∧ (∀ f ∈ l, StuckTell s (Case.task s r) f) ∧
    (StuckToldBefore s t r → l = []) ∧ (StuckTells s t r → ∃ f ∈ l, IsStuckNotice s (Case.task s r) f)) ∧
  ∃ L rows linked, { s' with tasks := s.tasks } = { TakenState s t r L with rows := rows, linked := linked } ∧
    RowsMarked s t r rows ∧ LinkedMarked s.linked linked

section
variable {s : State} {t : Core.Time} {r : Report}

/-- Group 2: a valid reviewer's completion whose round is stuck, on a plan that does not attest: the stuck tells, then
the round (LEGION 2026-12-17 23:07Z); where the ids are distinct and no task stands signed off before it (or a hold or
the linger holds the sign-off pass). -/
theorem clause_stuck (hv : Valid s r) (ha : s.attests = false) (hN : (s.tasks.map (·.id)).Nodup)
    (hI : SignOffVisit.SignIdle s) (hs : Stuck s t r) :
    StuckOutcome s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨h, hround⟩ := hs
  obtain ⟨hlt, -⟩ := hv.found
  have hc : Case.current s r = true := hv.2
  have hm := afterTaken_reviewing (t := t) hc (lateReview_off ha) (rerun_of_stands h (by decide))
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
  let pre := (clearRound (taken0 s t r) (Case.index s r)).2
  have hg : pre.s.tasks.getD (Case.index s r) default = { Case.task s r with round := 0 } := by
    dsimp only [pre]
    rw [clearRound_state]
    exact getD_set_self_proof hlt
  rw [takenSt_off ha (by rw [stands_beq h]; decide),
    settleRound_stuck (by rw [hg, reviewRound_clear]; exact RoundRules.copy_outcome hround), roundOpens_completion,
    hg, reviewRound_clear] at hm
  let task := { Case.task s r with round := 0 }
  let row := completedRow s t r
  let rd := round s t r
  let tell := if rd.cause = .stuckMergeState then tellStuckMergeState pre task row rd byCompletion
    else stuckRound pre task row rd byCompletion
  have hm' : afterTaken s t r = readStep s t r (rateStep s t r (openRound tell (Case.index s r))) := hm
  have hrow : row ∈ pre.s.rows := by
    dsimp only [pre, row]
    rw [clearRound_state]
    exact mem_putRow_self _ _
  have hS : StuckSettles pre task tell (StuckToldBefore s t r) (StuckTells s t r) := by
    unfold StuckToldBefore StuckTells tell
    split
    · exact tellStuckMergeState_tells _ _ _ _
    · rw [← stuckOtherSends_clear (taken0 s t r) (Case.index s r)]
      exact stuckOther_exact _ _ _ _
  have hY : SettlesMarked pre tell row := by
    unfold tell
    split
    · exact tellStuckMergeState_marks _ _ _ _
    · exact stuckOther_marks _ _ _ _ hrow
  generalize tell = Y at hm' hS hY
  obtain ⟨⟨hT, hR, hO, hA, hAp, hM, -⟩, l, hl1, hall, htold, hnot⟩ := hS
  obtain ⟨L0, rows, linked, hYs, hrows, hlinked⟩ := hY
  have hCt : pre.s.tasks = putTask s.tasks (Case.index s r)
      { s.tasks.getD (Case.index s r) default with round := 0 } := by
    rw [show pre = (clearRound (taken0 s t r) (Case.index s r)).2 from rfl, clearRound_state]
    rfl
  have hN : NoTaskMoves s.tasks Y.s.tasks := by
    rw [hT, hCt]; exact noTaskMoves_round s.tasks _ 0
  have hRL : roundList Y (Case.index s r) (worked s t r) = roundOf s t r Y.s := roundList_of hN hO h
  have h0 := endsNoRound_openRound (s := s) (r := r) (X := Y) (w := worked s t r)
    (fun _ _ => by rw [hT, hg])
  have hk0 : roundOf s t r Y.s = [] → roundIdOf Y (Case.index s r) (worked s t r) = 0 := fun he => by
    unfold roundIdOf
    rw [hRL, if_pos he, hT, hg]
  rw [openRound_emitAll] at hm'
  rw [hRL] at hm' h0
  generalize roundIdOf Y (Case.index s r) (worked s t r) = k at hm' h0 hk0
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq Y (roundOf s t r Y.s)
  obtain ⟨l1, e1, m1⟩ := emitAll_app Y (roundOf s t r Y.s)
  generalize emitAll Y (roundOf s t r Y.s) = Z at hm' h0 h1 e1
  have ha' : (withRound Z (Case.index s r) k).s.attests = false := by
    show Z.s.attests = false
    rw [h1]
    exact hA.trans ha
  obtain ⟨⟨L, hL⟩, l2, e2, m2⟩ := report_tail hm' hv ha' h0
  have hro : roundOf s t r (report s t r).1 = roundOf s t r Y.s := by
    rw [hL, roundOf_last]
    show roundOf s t r { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }) } = _
    rw [roundOf_round, h1, roundOf_last]
  have hx : (report s t r).2 = closes s r ++ l ++ l1 ++ l2 := by
    rw [e2]
    show Z.effects ++ l2 = _
    rw [e1, hl1]
    rfl
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ⟨l, ?_, hall, htold, hnot⟩, L, rows, linked, ?_, hrows, hlinked⟩
  · rw [hL]; show Z.s.applied = _; rw [h1]; exact hAp
  · rw [hL]; show Z.s.movedAt = _; rw [h1]; exact hM
  · unfold RoundOn
    rw [if_pos h]
    refine ⟨k, fun he => hk0 (hro ▸ he), ?_⟩
    rw [hL]
    show putTask Z.s.tasks (Case.index s r) { Z.s.tasks.getD (Case.index s r) default with round := k } = _
    rw [show Z.s.tasks = Y.s.tasks by rw [h1], hT, hCt, putTask_round_twice]
  · rw [hL]; show Z.s.runs = _; rw [h1]; exact hR
  · rw [hL]; show Z.s.owed = _; rw [h1]; exact hO
  · rw [hro]
    simp only [Same, hx, List.map_append, m1, m2, rated_nil (t := t) (by rw [stands_beq h]; decide), List.nil_append,
      List.append_assoc]
  · rw [hL]
    show { { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }), lastEffect := L } with tasks := s.tasks } = _
    rw [h1, hYs]
    rfl

end



/-! ## Loops -/

/-- An invariant every pass of a `for` loop keeps, and that the loop never leaves early, holds after it. -/
theorem forIn_yields {α β : Type} (I : β → Prop) (f : α → β → Id (ForInStep β))
    (hf : ∀ a x, I x → ∃ y, f a x = pure (ForInStep.yield y) ∧ I y) :
    ∀ (xs : List α) (b : β), I b → I (forIn xs b f).run
  | [], _, hb => hb
  | a :: xs, b, hb => by
    obtain ⟨y, hy, hI⟩ := hf a b hb
    rw [List.forIn_cons, hy]
    exact forIn_yields I f hf xs y hI

/-! ## Group 1: the late review (rule 14b) -/

/-- The late review's word to the worker of an input the review failed: `r`'s report and the decision it read. -/
def LateTell (s : State) (t : Core.Time) (r : Report) (f : Effect) : Prop :=
  f.kind = EffectLateReview ∧ f.late.reviewed = (Case.task s r).id ∧ f.late.report = carried s t r ∧
    f.late.reviewHead = (completedRow s t r).decision.head ∧ f.late.reviewBody = (completedRow s t r).decision.body

/-- `out` is the stepping `st` once the attestations settle (doc.go rule 17: "Last, whatever r moved, the
attestations settle"). -/
def Settles (st : Stepping) (out : State × List Effect) : Prop :=
  out = ((settleAttestations st).s, (settleAttestations st).effects)

/-- A late review sends each failed input its report and records the run when its row names a record. The stepping
before the settle is rule 17's taken state of the completed row alone (doc.go rule 17: "A late review (14b) sends the
review's report ... then writes the reviewer's run's step record ...; nothing moves"), but for the evidence rule 14c
keeps, `T`'s joined head and inputs (`joinedTasks`) and the last effect id; every other field is as it was, MergerOwed,
Receipts and the agent waits among them (doc.go:112-113). -/
def LateReviewOutcomeWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ st : Stepping, S st out ∧
    (∃ L ev, st.s = { TakenState s t r L with evidence := ev, tasks := joinedTasks s r,
                                              rows := putRow s.rows (completedRow s t r) }) ∧
    st.s.movedAt = t ∧ NoTaskMoves s.tasks st.s.tasks ∧ st.s.runs = s.runs ∧ st.s.owed = owedLeft s r ∧
    ∃ l recorded, st.effects = closes s r ++ l ++ recorded ∧
      (∀ f ∈ l, LateTell s t r f) ∧ Same recorded (reportStep s t r)

/-- `LateReviewOutcomeWith` with the copy's settle (`Settles`). -/
abbrev LateReviewOutcome := LateReviewOutcomeWith Settles

section
variable {s : State} {t : Core.Time} {r : Report}

theorem afterTaken_late (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = true) :
    afterTaken s t r =
      let st := tellLateReview (takenSt s t r) (Case.index s r) (reportedRun s r).1.entry
        (carried s t r) (completedRow s t r)
      if ((completedRow s t r).record != "") = true then (emit st (reportStepEffect s t r)).2 else st := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, afterTaken,
    reportStepEffect]
  simp only [hc, hl, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Id.run_pure]

theorem noTaskMoves_set {l : List Task} {i : Nat} {x : Task}
    (h : (x.id, x.«at», x.state, x.wait, x.pass) =
      ((l.getD i default).id, (l.getD i default).«at», (l.getD i default).state, (l.getD i default).wait,
        (l.getD i default).pass)) :
    NoTaskMoves l (l.set i x) := by
  unfold NoTaskMoves
  rw [List.map_set]
  conv => rhs; rw [← set_getD_self l i, List.map_set]
  rw [h]

/-- `keepAttestations`' first loop: the evidence kept. -/
def keepEvidence (st : Stepping) (kept : List Attestation) : Stepping := Id.run do
  let mut st := st
  for a in kept do
    st := { st with s.evidence := putAttestation st.s.evidence a }
  return st

/-- `keepAttestations`' second loop: the task's joined head and the inputs the report read. -/
def joinedOf (t : Task) (r : Report) : Task := Id.run do
  let mut t := { t with joinedHead := r.commit, joinedInputs := [] }
  for «in» in r.read.inputs do
    if «in».key != t.id then
      t := { t with joinedInputs := t.joinedInputs ++ [«in»] }
  return t

theorem keepAttestations_eq (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    keepAttestations st ti r kept =
      if (r.read.head == "") = true then keepEvidence st kept
      else { keepEvidence st kept with
        s.tasks := putTask (keepEvidence st kept).s.tasks ti
          (joinedOf ((keepEvidence st kept).s.tasks.getD ti default) r) } := by
  unfold keepAttestations keepEvidence joinedOf
  split <;> rfl

/-- What the evidence loop keeps of a stepping. -/
def EvidenceKept (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.runs = a.s.runs ∧ b.s.owed = a.s.owed ∧ b.s.applied = a.s.applied ∧
    b.s.movedAt = a.s.movedAt ∧ b.effects = a.effects

theorem keepEvidence_only (st : Stepping) (kept : List Attestation) : EvidenceKept st (keepEvidence st kept) := by
  unfold keepEvidence
  show EvidenceKept st (Id.run (forIn (m := Id) kept st _))
  refine forIn_yields (EvidenceKept st) _ ?_ kept st ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  intro _ x hx
  exact ⟨_, rfl, hx⟩

/-- A task's place, state, wait and pass. -/
def standOf (u : Task) : String × Int64 × String × String × Int64 := (u.id, u.«at», u.state, u.wait, u.pass)

theorem joinedOf_stands (u : Task) (r : Report) : standOf (joinedOf u r) = standOf u := by
  unfold joinedOf
  refine forIn_yields (fun x : Task => standOf x = standOf u) _ (fun _ x hx => ?_) r.read.inputs _ rfl
  dsimp only
  split
  · exact ⟨_, rfl, hx⟩
  · exact ⟨_, rfl, hx⟩

/-- Keeping a report's attestations moves no task, closes and emits nothing. -/
theorem keepAttestations_frame (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    NoTaskMoves st.s.tasks (keepAttestations st ti r kept).s.tasks ∧
    (keepAttestations st ti r kept).s.runs = st.s.runs ∧ (keepAttestations st ti r kept).s.owed = st.s.owed ∧
    (keepAttestations st ti r kept).s.applied = st.s.applied ∧
    (keepAttestations st ti r kept).s.movedAt = st.s.movedAt ∧
    (keepAttestations st ti r kept).effects = st.effects := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := keepEvidence_only st kept
  rw [keepAttestations_eq]
  split
  · exact ⟨by rw [h1]; rfl, h2, h3, h4, h5, h6⟩
  · refine ⟨?_, h2, h3, h4, h5, h6⟩
    show NoTaskMoves st.s.tasks (putTask (keepEvidence st kept).s.tasks ti _)
    rw [h1]
    exact noTaskMoves_set (joinedOf_stands _ r)

/-- What `tellLateReview` keeps and tells so far, from `st0`: no task, run or owed task moves, and each effect is
the review's word to an input's worker. -/
def LateSoFar (st0 : Stepping) (T : Task) (carried : Handoff) (row : Row) (x : Stepping) : Prop :=
  x.s.tasks = st0.s.tasks ∧ x.s.runs = st0.s.runs ∧ x.s.owed = st0.s.owed ∧ x.s.applied = st0.s.applied ∧
    x.s.movedAt = st0.s.movedAt ∧ ∃ l, x.effects = st0.effects ++ l ∧
      ∀ f ∈ l, f.kind = EffectLateReview ∧ f.late.reviewed = T.id ∧ f.late.report = carried ∧
        f.late.reviewHead = row.decision.head ∧ f.late.reviewBody = row.decision.body

theorem tellLateReview_tells (st : Stepping) (ti : Nat) (entry : Int64) (carried : Handoff) (row : Row) :
    LateSoFar st (st.s.tasks.getD ti default) carried row (tellLateReview st ti entry carried row) := by
  unfold tellLateReview
  show LateSoFar st _ carried row (Id.run (forIn (m := Id) _ st _))
  refine forIn_yields _ _ ?_ _ st ⟨rfl, rfl, rfl, rfl, rfl, [], by simp, by simp⟩
  intro _ x hx
  dsimp only
  repeat' split
  all_goals first
    | exact ⟨_, rfl, hx⟩
    | (obtain ⟨h1, h2, h3, h4, h5, l, hl, hall⟩ := hx
       refine ⟨_, rfl, h1, h2, h3, h4, h5, l ++ [_], (congrArg (· ++ [_]) hl).trans (List.append_assoc _ _ _), ?_⟩
       intro f hf
       rcases List.mem_append.mp hf with hf | hf
       · exact hall f hf
       · simp only [List.mem_singleton] at hf
         subst hf
         exact ⟨rfl, rfl, rfl, rfl, rfl⟩)

/-- Group 1, rule 14b: a current report that is a late review. -/
def LateReviewed (s : State) (r : Report) : Prop :=
  Current s r ∧ lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = true

instance (s : State) (r : Report) : Decidable (LateReviewed s r) := by unfold LateReviewed; infer_instance

theorem getD_id_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).id = (a.getD i default).id := by
  have h' := congrArg (fun m => (m[i]?).map Prod.fst) h
  simp only [List.getElem?_map, Option.map_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all [Function.comp]

theorem getD_wait_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).wait = (a.getD i default).wait := by
  have h' := congrArg (fun m => (m[i]?).map fun p : String × Int64 × String × String × Int64 => p.2.2.2.1) h
  simp only [List.getElem?_map, Option.map_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all [Function.comp]

theorem getD_at_of_noTaskMoves0 {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).«at» = (a.getD i default).«at» := by
  have h' := congrArg (fun m => (m[i]?).map fun p : String × Int64 × String × String × Int64 => p.2.1) h
  simp only [List.getElem?_map, Option.map_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all [Function.comp]

/-- The step once rule 17 took `r`, before an attesting plan keeps its evidence. -/
def taken1 (s : State) (t : Core.Time) (r : Report) : Stepping :=
  { s := { s with
      applied := putApplied s.applied { key := r.key, report := r.body }, rows := putRow s.rows (completedRow s t r),
      movedAt := t, owed := owedLeft s r, lastEffect := lastAfter s.lastEffect (s.owed.filter (runMatch s r)) },
    effects := closes s r, «at» := t }

theorem takenSt_attests (hc : Case.current s r = true) (ha : s.attests = true) :
    takenSt s t r = keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r) := by
  unfold takenSt taken1
  simp only [hc, ha, Bool.and_self, ↓reduceIte, Id.run_pure, Id.run_bind, closeOwed_eq, spend]
  rfl

theorem joinedOf_loop (id : String) : ∀ (l : List Input) (u : Task), u.id = id →
    (forIn (m := Id) l u fun i (x : Task) =>
      if (i.key != x.id) = true then pure (ForInStep.yield { x with joinedInputs := x.joinedInputs ++ [i] })
      else pure (ForInStep.yield x)) =
      { u with joinedInputs := u.joinedInputs ++ l.filter (fun i => i.key != id) }
  | [], u, _ => by simp only [List.forIn_nil, List.filter_nil, List.append_nil]; rfl
  | i :: l, u, hu => by
    rw [List.forIn_cons]
    by_cases hi : (i.key != u.id) = true
    · have hi' : (i.key != id) = true := by rw [← hu]; exact hi
      simp only [hi, ↓reduceIte]
      show forIn (m := Id) l _ _ = _
      rw [joinedOf_loop id l { u with joinedInputs := u.joinedInputs ++ [i] } hu]
      simp [hi']
    · have hi' : (i.key != id) = false := by rw [← hu]; simpa using hi
      simp only [hi, Bool.false_eq_true, ↓reduceIte]
      show forIn (m := Id) l _ _ = _
      rw [joinedOf_loop id l u hu]
      simp [hi']

/-- `keepAttestations`' second loop is doc.go's: the joined head is r.Commit and the joined inputs the read's, `T`'s
own left out. -/
theorem joinedOf_eq (u : Task) (r : Report) :
    joinedOf u r = { u with joinedHead := r.commit, joinedInputs := r.read.inputs.filter (fun i => i.key != u.id) } := by
  unfold joinedOf
  simp only [Id.run_bind, Id.run_pure]
  rw [joinedOf_loop u.id r.read.inputs { u with joinedHead := r.commit, joinedInputs := [] } rfl]
  rfl

theorem keepEvidence_evidence (st : Stepping) (kept : List Attestation) :
    EvidenceOnly st (keepEvidence st kept) := by
  unfold keepEvidence
  show EvidenceOnly st (Id.run (forIn (m := Id) kept st _))
  refine forIn_invariant kept st _ (fun st' => EvidenceOnly st st') ⟨rfl, rfl⟩ ?_
  rintro a st' ⟨he, hs⟩
  refine ⟨he, ?_⟩
  show ({ st'.s with evidence := putAttestation st'.s.evidence a } : State) = _
  rw [hs]
  rfl

/-- An attesting plan's taken step: rule 17's, but for the evidence it keeps and `T`'s joined head and inputs. -/
theorem keepAttestations_taken1 (s : State) (t : Core.Time) (r : Report) :
    ∃ ev, (keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r)).s =
      { (taken1 s t r).s with evidence := ev, tasks := joinedTasks s r } := by
  rw [keepAttestations_eq]
  obtain ⟨he, hs⟩ := keepEvidence_evidence (taken1 s t r) (keptOf s r)
  by_cases hr : r.read.head = ""
  · have hr' : (r.read.head == "") = true := by simp [hr]
    simp only [hr', ↓reduceIte]
    refine ⟨(keepEvidence (taken1 s t r) (keptOf s r)).s.evidence, ?_⟩
    rw [hs]
    simp only [joinedTasks, hr, ↓reduceIte]
    rfl
  · have hr' : (r.read.head == "") = false := by simp [hr]
    simp only [hr', Bool.false_eq_true, ↓reduceIte]
    refine ⟨(keepEvidence (taken1 s t r) (keptOf s r)).s.evidence, ?_⟩
    have ht : (keepEvidence (taken1 s t r) (keptOf s r)).s.tasks = s.tasks := by rw [hs]; rfl
    simp only [joinedTasks, hr, ↓reduceIte, putTask, ht, joinedOf_eq]
    rw [hs]

theorem takenSt_state (hc : Case.current s r = true) (ha : s.attests = true) :
    ∃ ev, (takenSt s t r).s = { (taken1 s t r).s with evidence := ev, tasks := joinedTasks s r } := by
  rw [takenSt_attests hc ha]
  exact keepAttestations_taken1 s t r

theorem AttestTaken.last {x : State} (h : AttestTaken s t r x) (L : Core.EffectID) :
    AttestTaken s t r { x with lastEffect := L } := by
  obtain ⟨L0, ev, rfl⟩ := h
  exact ⟨L, ev, rfl⟩

theorem AttestTaken.evidence {x : Stepping} {p : Stepping} (h : AttestTaken s t r x.s) (hp : EvidenceOnly x p) :
    AttestTaken s t r p.s := by
  obtain ⟨L0, ev, hx⟩ := h
  refine ⟨L0, p.s.evidence, ?_⟩
  rw [hp.2, hx]

theorem takenSt_attestTaken_unreviewed (hc : Case.current s r = true) (ha : s.attests = true)
    (hst : reviewsReportStep s r = false) : AttestTaken s t r (takenSt s t r).s := by
  obtain ⟨ev, h⟩ := takenSt_state (t := t) hc ha
  have hr : takenRows s t r = putRow s.rows (completedRow s t r) := by
    simp [takenRows, hst]
  refine ⟨(taken1 s t r).s.lastEffect, ev, ?_⟩
  rw [h]
  simp only [TakenState, hr]
  rfl

theorem takenSt_attestTaken (hc : Case.current s r = true) (ha : s.attests = true)
    (hst : (Case.stands s r == StepPhase) = false) : AttestTaken s t r (takenSt s t r).s :=
  takenSt_attestTaken_unreviewed hc ha (by simp [reviewsReportStep, hst])

theorem stepTaken_attestTaken (hc : Case.current s r = true) (ha : s.attests = true) :
    AttestTaken s t r (stepTaken s t r).s := by
  obtain ⟨ev, h⟩ := takenSt_state (t := t) hc ha
  unfold stepTaken
  by_cases hst : reviewsReportStep s r = true
  · simp only [hst, ↓reduceIte]
    have hr : takenRows s t r =
        putRow (putRow s.rows (completedRow s t r)) (reviewedHead (completedRow s t r) (Case.entry s r) r) := by
      simp only [takenRows, hc, hst, and_self, ↓reduceIte]
    refine ⟨(taken1 s t r).s.lastEffect, ev, ?_⟩
    rw [h]
    simp only [TakenState, hr]
    rfl
  · have hst' : reviewsReportStep s r = false := Bool.eq_false_iff.mpr hst
    simp only [hst', Bool.false_eq_true, ↓reduceIte]
    exact takenSt_attestTaken_unreviewed hc ha hst'

/-- The late review's words change only the last effect id of the state. -/
theorem tellLateReview_state (st : Stepping) (ti : Nat) (entry : Int64) (carried : Handoff) (row : Row) :
    ∃ L, (tellLateReview st ti entry carried row).s = { st.s with lastEffect := L } := by
  unfold tellLateReview
  show ∃ L, (Id.run (forIn (m := Id) _ st _)).s = _
  refine forIn_yields (fun x : Stepping => ∃ L, x.s = { st.s with lastEffect := L }) _ ?_ _ st ⟨st.s.lastEffect, rfl⟩
  intro _ x hx
  dsimp only
  repeat' split
  all_goals first
    | exact ⟨_, rfl, hx⟩
    | (obtain ⟨L, hL⟩ := hx
       exact ⟨_, rfl, x.s.lastEffect + 1, by rw [emit_eq]; dsimp only; rw [hL]⟩)

/-- Group 1, rule 14b: a late review moves no task and sends the review's report to each input it failed; then the
attestations settle. -/
theorem clause_late (hT : Taken s r) (hL : LateReviewed s r) : LateReviewOutcome s t r (report s t r) := by
  obtain ⟨hc, hl⟩ := hL
  have fc : Case.current s r = true := hc
  have ha : s.attests = true := by
    simp only [lateReviewReport, Bool.and_eq_true] at hl
    exact hl.1.1.1.1.1.1.1.1.1.1.1.1.1
  rw [report_afterTaken hT, afterTaken_late fc hl, takenSt_attests fc ha]
  obtain ⟨k1, k2, k3, k4, k5, k6⟩ := keepAttestations_frame (taken1 s t r) (Case.index s r) r (keptOf s r)
  obtain ⟨l1, l2, l3, l4, l5, l, hl1, hall⟩ := tellLateReview_tells
    (keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r)) (Case.index s r) (reportedRun s r).1.entry
    (carried s t r) (completedRow s t r)
  have hid := getD_id_of_noTaskMoves k1 (Case.index s r)
  have hall' : ∀ f ∈ l, LateTell s t r f := by
    intro f hf
    obtain ⟨f1, f2, f3, f4, f5⟩ := hall f hf
    exact ⟨f1, f2.trans hid, f3, f4, f5⟩
  let pre := tellLateReview (keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r))
    (Case.index s r) (reportedRun s r).1.entry (carried s t r) (completedRow s t r)
  have hp : pre.effects = closes s r ++ l := by
    dsimp only [pre]
    rw [hl1, k6]
    rfl
  by_cases hrec : ((completedRow s t r).record != "") = true
  · simp only [hrec, ↓reduceIte, emit_eq]
    refine ⟨_, rfl, ?_, l5.trans k5, ?_, l2.trans k2, l3.trans k3,
      l, [{ reportStepEffect s t r with id := pre.s.lastEffect + 1 }], ?_, hall', ?_⟩
    · obtain ⟨L, hL⟩ := tellLateReview_state (keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r))
        (Case.index s r) (reportedRun s r).1.entry (carried s t r) (completedRow s t r)
      obtain ⟨ev, hE⟩ := keepAttestations_taken1 s t r
      refine ⟨pre.s.lastEffect + 1, ev, ?_⟩
      dsimp only [pre]
      rw [hL, hE]
      rfl
    · rw [l1]; exact k1
    · change pre.effects ++ [_] = _
      rw [hp, List.append_assoc]
    · simp [Same, reportStep, hrec, unId]
  · simp only [hrec, Bool.false_eq_true, ↓reduceIte]
    refine ⟨_, rfl, ?_, l5.trans k5, ?_, l2.trans k2, l3.trans k3, l, [], ?_, hall', ?_⟩
    · obtain ⟨L, hL⟩ := tellLateReview_state (keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r))
        (Case.index s r) (reportedRun s r).1.entry (carried s t r) (completedRow s t r)
      obtain ⟨ev, hE⟩ := keepAttestations_taken1 s t r
      refine ⟨L, ev, ?_⟩
      rw [hL, hE]
      rfl
    · rw [l1]; exact k1
    · simpa using hp
    · simp [Same, reportStep, hrec]

end



/-! ## Group 3: the technical read's deferral -/

/-- Group 3's outcome where the round is stuck undecided on the issue's own pull request (doc.go rule 17, "Current at
reviewing, a technical read is owed"): the row keeps the deferral, the round tells no review-stuck notice for it,
no task moves (the task's round as `RoundOn` states, INFRA-6532 spec R7 revised 2026-12-19), the step ends with the
round and the round's wait on GitHub (`waitRead`, R3: N1 and N11, LEGION 2026-12-17 23:05Z; LEGION 2026-12-18
07:39Z), and but for its tasks the state is rule 17's taken state. -/
def DeferOutcome (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  TakenBase s t r s' ∧ RoundOn s t r s.tasks s' ∧ s'.runs = s.runs ∧ s'.owed = owedLeft s r ∧
    completedRow s t r ∈ s'.rows ∧ (completedRow s t r).decision.deferred = deferredStuck s.pullRequest (ratedRow s t r) ∧
    Same effs (closes s r ++ roundOf s t r s' ++ waitRead s t r) ∧ ∃ L, { s' with tasks := s.tasks } = TakenState s t r L

/-- The round of a deferred technical read stuck undecided on the issue's own pull request. -/
def DeferredRound (s : State) (t : Core.Time) (r : Report) : Prop :=
  deferredRead s t r = true ∧
    (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1 = .roundStuck ∧
    (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).2.1 = .stuckUndecided ∧
    (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).2.2 = 0

instance (s : State) (t : Core.Time) (r : Report) : Decidable (DeferredRound s t r) := by
  unfold DeferredRound; infer_instance

section
variable {s : State} {t : Core.Time} {r : Report}

/-- Group 3: a deferred technical read, on a plan that does not attest; where the ids are distinct and no task stands
signed off before it (or a hold or the linger holds the sign-off pass). -/
theorem clause_defer (hv : Valid s r) (ha : s.attests = false) (hN : (s.tasks.map (·.id)).Nodup)
    (hI : SignOffVisit.SignIdle s) (hd : DeferredRound s t r) :
    DeferOutcome s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨hdr, hround, hcause, hother⟩ := hd
  replace hround : (round s t r).outcome = .roundStuck := RoundRules.copy_outcome hround
  replace hcause : (round s t r).cause = .stuckUndecided := RoundRules.copy_cause hcause
  replace hother : (round s t r).other = 0 := RoundRules.copy_other hother
  have hc : Case.current s r = true := hv.2
  obtain ⟨hlt, -⟩ := hv.found
  have hdr' := hdr
  simp only [deferredRead, technicalReadOwed, reviewedConflictingHead, hc, Bool.true_and, Bool.and_eq_true,
    Bool.not_eq_true', beq_iff_eq, bne_iff_ne, ne_eq] at hdr'
  obtain ⟨⟨⟨-, hstand⟩, ⟨⟨⟨hopen, -⟩, hrec⟩, -⟩, -⟩, -⟩ := hdr'
  have h : Case.stands s r = Reviewing := hstand
  have hm := afterTaken_reviewing (t := t) hc (lateReview_off ha) (rerun_of_stands h (by decide))
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
  let pre := (clearRound (taken0 s t r) (Case.index s r)).2
  have hg : pre.s.tasks.getD (Case.index s r) default = { Case.task s r with round := 0 } := by
    dsimp only [pre]
    rw [clearRound_state]
    exact getD_set_self_proof hlt
  rw [takenSt_off ha (by rw [stands_beq h]; decide), settleRound_stuck (by rw [hg, reviewRound_clear]; exact hround),
    roundOpens_completion, hg, reviewRound_clear] at hm
  have hm' : afterTaken s t r = readStep s t r (rateStep s t r (openRound
      (if (round s t r).cause = .stuckMergeState then
        tellStuckMergeState pre { Case.task s r with round := 0 }
          (completedRow s t r) (round s t r) byCompletion
      else stuckRound pre { Case.task s r with round := 0 }
          (completedRow s t r) (round s t r) byCompletion)
        (Case.index s r))) := hm
  have hnm : (round s t r).cause ≠ .stuckMergeState := by rw [hcause]; decide
  simp only [hnm, ↓reduceIte] at hm'
  have hdef : (completedRow s t r).decision.deferred = deferredStuck s.pullRequest (ratedRow s t r) := by
    simp only [completedRow, hdr, ↓reduceIte]
  have hso : stuckRound pre { Case.task s r with round := 0 }
      (completedRow s t r) (round s t r) byCompletion = pre := by
    have h1 : ¬ (round s t r).other > 0 := by omega
    have h2 : (pre.s.pullRequest.state != "") = true := by
      show (s.pullRequest.state != "") = true
      rw [hopen]; decide
    have h3 : ((completedRow s t r).decision.deferred != default) = true := by
      rw [hdef, bne_iff_ne]
      intro he
      have := congrArg DeferredStuck.record he
      exact hrec this
    have h4 : deferredFor (completedRow s t r) pre.s.pullRequest = true := by
      show deferredFor (completedRow s t r) s.pullRequest = true
      simp only [deferredFor, hdef, deferredStuck, hopen, beq_self_eq_true, Bool.and_true]
      simp only [completedRow, hdr, ↓reduceIte, beq_self_eq_true, Bool.and_self]
    have h5 : ((round s t r).cause == .stuckUndecided) = true := by rw [hcause]; rfl
<<<<<<< HEAD
    unfold stuckRound
    simp only [h1, h2, h3, h4, h5, byCompletion_answer, Bool.not_false, Bool.true_and, Bool.and_true, ↓reduceIte,
      Id.run_pure, Id.run_bind]
  have hm'' : afterTaken s t r = readStep s t r (rateStep s t r
      (openRound (takenR s t r) (Case.index s r))) := by
    rw [hm', hso, takenR_rev h]
  have hst : ¬ (Case.current s r = true ∧ Case.stands s r = StepPhase) := by
    rintro ⟨-, h'⟩; rw [h] at h'; exact absurd h' (by decide)
  obtain ⟨hb, hro, hru, hrw, how, hsm, L, hL⟩ := stays_round hv ha h hm''
  refine ⟨hb, hro, hru, how, ?_, hdef, hsm, L, hL⟩
  rw [hrw]
  simp only [takenRows, hst, ↓reduceIte]
  exact mem_putRow_self _ _
||||||| merged common ancestors
    unfold stuckOther
    simp only [h1, h2, h3, h4, h5, Bool.true_and, Bool.and_true, ↓reduceIte, Id.run_pure, Id.run_bind]
  rw [hso, openRound_emitAll, roundList_of_tasks (s := s) (t := t) (r := r) (X := taken0 s t r) rfl rfl h] at hm'
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq (taken0 s t r) (roundOf s t r)
  obtain ⟨l1, e1, m1⟩ := emitAll_app (taken0 s t r) (roundOf s t r)
  obtain ⟨⟨L, hL⟩, l2, e2, m2⟩ := report_tail hm' hv (by rw [h1]; exact ha)
  have hst : ¬ (Case.current s r = true ∧ Case.stands s r = StepPhase) := by
    rintro ⟨-, h'⟩; rw [h] at h'; exact absurd h' (by decide)
  rw [hL, h1]
  refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, ?_, hdef, ?_, L, rfl⟩
  · show completedRow s t r ∈ takenRows s t r
    simp only [takenRows, hst, ↓reduceIte]
    exact mem_putRow_self _ _
  · have hrd : readMerge s t r = [readMergeOf s] := by simp only [readMerge, hdr, ↓reduceIte]; rfl
    simp only [Same, e2, e1, List.map_append, m1, m2, rated_nil (t := t) (by rw [stands_beq h]; decide), hrd,
      List.nil_append, List.append_assoc]
    all_goals rfl
=======
    unfold stuckOther
    simp only [h1, h2, h3, h4, h5, Bool.true_and, Bool.and_true, ↓reduceIte, Id.run_pure, Id.run_bind]
  rw [hso, openRound_emitAll, roundList_of_tasks (s := s) (t := t) (r := r) (X := taken0 s t r) rfl rfl h] at hm'
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq (taken0 s t r) (roundOf s t r)
  obtain ⟨l1, e1, m1⟩ := emitAll_app (taken0 s t r) (roundOf s t r)
  obtain ⟨⟨L, hL⟩, l2, e2, m2⟩ := report_tail hm' hv (by rw [h1]; exact ha)
  have hst : reviewsReportStep s r = false := by
    have hs : (Case.stands s r == StepPhase) = false := by rw [h]; decide
    simp only [reviewsReportStep, hs, Bool.false_and]
  rw [hL, h1]
  refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, ?_, hdef, ?_, L, rfl⟩
  · show completedRow s t r ∈ takenRows s t r
    simp only [takenRows, hst, Bool.false_eq_true, and_false, ↓reduceIte]
    exact mem_putRow_self _ _
  · have hrd : readMerge s t r = [readMergeOf s] := by simp only [readMerge, hdr, ↓reduceIte]; rfl
    simp only [Same, e2, e1, List.map_append, m1, m2, rated_nil (t := t) (by rw [stands_beq h]; decide), hrd,
      List.nil_append, List.append_assoc]
    all_goals rfl
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

end



/-! ## Group 4: an attesting plan's pass held by the merge -/

/-- What the attestation machinery keeps of a stepping from `a`: no run, owed task, key or time changes, every task
keeps its place, and it emits only tells and reads of inputs. -/
def AttestFrame (a b : Stepping) : Prop :=
  b.s.runs = a.s.runs ∧ b.s.owed = a.s.owed ∧ b.s.applied = a.s.applied ∧ b.s.movedAt = a.s.movedAt ∧
    b.s.tasks.map (·.«at») = a.s.tasks.map (·.«at») ∧
    ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectTell ∨ f.kind = EffectReadInputs

theorem AttestFrame.refl (a : Stepping) : AttestFrame a a := ⟨rfl, rfl, rfl, rfl, rfl, [], by simp, by simp⟩

theorem AttestFrame.trans {a b c : Stepping} (h1 : AttestFrame a b) (h2 : AttestFrame b c) : AttestFrame a c := by
  obtain ⟨r1, o1, a1, m1, t1, l1, e1, k1⟩ := h1
  obtain ⟨r2, o2, a2, m2, t2, l2, e2, k2⟩ := h2
  refine ⟨r2.trans r1, o2.trans o1, a2.trans a1, m2.trans m1, t2.trans t1, l1 ++ l2, by rw [e2, e1, List.append_assoc],
    fun f hf => ?_⟩
  rcases List.mem_append.mp hf with hf | hf
  · exact k1 f hf
  · exact k2 f hf

theorem AttestFrame.emit {a b : Stepping} (h : AttestFrame a b) (e : Effect)
    (he : e.kind = EffectTell ∨ e.kind = EffectReadInputs) : AttestFrame a (Workflow.emit b e).2 := by
  refine h.trans ⟨rfl, rfl, rfl, rfl, rfl, [_], rfl, fun f hf => ?_⟩
  simp only [List.mem_singleton] at hf
  subst hf
  exact he

theorem map_at_set {l : List Task} {i : Nat} {x : Task} (h : x.«at» = (l.getD i default).«at») :
    (l.set i x).map (·.«at») = l.map (·.«at») := by
  rw [List.map_set]
  conv => rhs; rw [← set_getD_self l i, List.map_set]
  rw [h]

theorem queueAttestationRead_frame (st : Stepping) (s : State) (T : Task) :
    AttestFrame st (queueAttestationRead st s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact AttestFrame.refl _
    | exact (AttestFrame.refl _).emit _ (Or.inr rfl)

theorem tellInputHead_frame (st : Stepping) (input source verdict head : String) :
    AttestFrame st (tellInputHead st input source verdict head) := by
  unfold tellInputHead
  show AttestFrame st (Id.run (forIn (m := Id) _ st _))
  refine forIn_yields _ _ ?_ _ st (AttestFrame.refl _)
  intro _ x hx
  dsimp only
  repeat' split
  all_goals first
    | exact ⟨_, rfl, hx⟩
    | exact ⟨_, rfl, (hx.trans ⟨rfl, rfl, rfl, rfl, rfl, [], by simp, by simp⟩).emit _ (Or.inl rfl)⟩

theorem finishPass_frame (st : Stepping) : AttestFrame st (finishPass st) := by
  unfold finishPass
  show AttestFrame st (Id.run (forIn (m := Id) st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st _), 0) _)).1
  refine forIn_yields (fun x : Stepping × Nat => AttestFrame st x.1) _ ?_ _ _ ?_
  · intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · split
      · exact ⟨_, rfl, hx.trans (queueAttestationRead_frame _ _ _)⟩
      · refine ⟨_, rfl, (hx.trans (queueAttestationRead_frame _ _ _)).trans
          ⟨rfl, rfl, rfl, rfl, map_at_set rfl, [], by simp, by simp⟩⟩
  · show AttestFrame st (Id.run (forIn (m := Id) st.s.tasks st _))
    refine forIn_yields (AttestFrame st) _ ?_ _ _ (AttestFrame.refl _)
    intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · refine ⟨_, rfl, ?_⟩
      show AttestFrame st (Id.run (forIn (m := Id) st.s.evidence x _))
      refine forIn_yields (AttestFrame st) _ ?_ _ _ hx
      intro _ y hy
      split
      · exact ⟨_, rfl, hy.trans (tellInputHead_frame _ _ _ _ _)⟩
      · exact ⟨_, rfl, hy⟩

theorem finishRounds_frame : ∀ (fuel : Nat) (st : Stepping), AttestFrame st (finishRounds fuel st)
  | 0, st => AttestFrame.refl st
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_frame st
    · exact (finishPass_frame st).trans (finishRounds_frame fuel _)

theorem finishAttested_frame (st : Stepping) : AttestFrame st (finishAttested st) := finishRounds_frame _ st

theorem mergeAttested_frame (st : Stepping) (ti : Nat) : AttestFrame st (mergeAttested st ti).2 := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact finishAttested_frame st
  · exact (finishAttested_frame st).trans (queueAttestationRead_frame _ _ _)

theorem length_of_frame {a b : Stepping} (h : AttestFrame a b) : b.s.tasks.length = a.s.tasks.length := by
  have := congrArg List.length h.2.2.2.2.1
  simpa using this

/-- `waitAttestation` withdraws the starts still owed at the task's place and role (entry superseded), forgets its
running agent and makes it wait, unless it waits already (LEGION, 2026-12-16 17:05Z). -/
theorem waitAttestation_eq (st : Stepping) (ti : Nat) :
    waitAttestation st ti =
      if ((st.s.tasks.getD ti default).wait != WaitAttestation) = true then
        { forgetRunningAgent (mootOwed st (waitMatch (st.s.tasks.getD ti default)) Core.EntrySuperseded)
            (st.s.tasks.getD ti default).id with
          s.tasks := putTask (forgetRunningAgent (mootOwed st (waitMatch (st.s.tasks.getD ti default))
            Core.EntrySuperseded) (st.s.tasks.getD ti default).id).s.tasks ti
            { st.s.tasks.getD ti default with wait := WaitAttestation } }
      else st := rfl

/-- What a withdrawal of the starts owed at `T`'s place does to the owed tasks `before`, leaving `after` and emitting
`moots` (LEGION, 2026-12-16 17:05Z: the attestation wait withdraws the starts still owed at the task's place and
role): every task still owed was owed before; every task owed before at another task or place is still owed; and each
moot is the withdrawal, entry superseded, of a start owed before at `T`'s place that is no longer owed. -/
def WithdrawsAt (T : Task) (before after : List Owed) (moots : List Effect) : Prop :=
  (∀ o ∈ after, o ∈ before) ∧ (∀ o ∈ before, (o.task ≠ T.id ∨ o.place ≠ T.«at») → o ∈ after) ∧
  ∀ f ∈ moots, f.kind = EffectMoot ∧ f.moot.by_ = Core.EntrySuperseded ∧
    ∃ o ∈ before, o ∉ after ∧ o.task = T.id ∧ o.place = T.«at» ∧ f.moot.episode = o.effect

theorem WithdrawsAt.refl (T : Task) (l : List Owed) : WithdrawsAt T l l [] :=
  ⟨fun _ h => h, fun _ h _ => h, by simp⟩

theorem WithdrawsAt.congr {T U : Task} {before after : List Owed} {moots : List Effect}
    (h : WithdrawsAt T before after moots) (hid : U.id = T.id) (hat : U.«at» = T.«at») :
    WithdrawsAt U before after moots := by
  obtain ⟨h1, h2, h3⟩ := h
  refine ⟨h1, fun o ho hn => h2 o ho (by rw [← hid, ← hat]; exact hn), fun f hf => ?_⟩
  obtain ⟨k, b, o, ho, hno, ht, hp, he⟩ := h3 f hf
  exact ⟨k, b, o, ho, hno, ht.trans hid.symm, hp.trans hat.symm, he⟩

/-- `waitAttestation` keeps everything but the tasks, the owed tasks, the running agents and the last effect id; puts
the task waiting at its index; and withdraws, as `WithdrawsAt`, the starts owed at that task's place, emitting their
moots after the effects it was handed. -/
theorem waitAttestation_withdraws (st : Stepping) (ti : Nat) :
    ∃ moots, (waitAttestation st ti).effects = st.effects ++ moots ∧
      WithdrawsAt (st.s.tasks.getD ti default) st.s.owed (waitAttestation st ti).s.owed moots ∧
      (∃ tasks ra L O, (waitAttestation st ti).s =
        { st.s with tasks, runningAgents := ra, lastEffect := L, owed := O }) ∧
      (waitAttestation st ti).s.tasks = st.s.tasks.set ti { st.s.tasks.getD ti default with wait := WaitAttestation } ∧
      (waitAttestation st ti).«at» = st.«at» := by
  obtain ⟨ra, hs⟩ := waitAttestation_spec st ti
  rw [hs]
  split
  · refine ⟨_, rfl, ?_, ⟨_, _, _, _, rfl⟩, rfl, rfl⟩
    show WithdrawsAt _ _ (st.s.owed.filter (fun o => !waitMatch (st.s.tasks.getD ti default) o)) _
    refine ⟨fun o ho => (List.mem_filter.1 ho).1, fun o ho hn => List.mem_filter.2 ⟨ho, ?_⟩, fun f hf => ?_⟩
    · have : waitMatch (st.s.tasks.getD ti default) o = false := by
        simp only [waitMatch, Bool.and_eq_false_iff, beq_eq_false_iff_ne]
        rcases hn with h | h
        · exact Or.inl (Or.inl h)
        · exact Or.inl (Or.inr h)
      show (!waitMatch (st.s.tasks.getD ti default) o) = true
      rw [this]
      rfl
    · obtain ⟨hk, hb⟩ := mem_emitted_moot hf
      obtain ⟨o, ho, hfo⟩ := mem_emitted hf
      obtain ⟨hol, hmo⟩ := List.mem_filter.1 ho
      simp only [waitMatch, Bool.and_eq_true, beq_iff_eq] at hmo
      refine ⟨hk, hb, o, hol, fun hin => ?_, hmo.1.1, hmo.1.2, by rw [hfo]; rfl⟩
      have := (List.mem_filter.1 hin).2
      simp [waitMatch, hmo.1.1, hmo.1.2, hmo.2] at this
  · rename_i hw
    have hw' : (st.s.tasks.getD ti default).wait = WaitAttestation := by simpa using hw
    refine ⟨[], by simp, WithdrawsAt.refl _ _, ⟨_, _, _, _, rfl⟩, ?_, rfl⟩
    have ht : { st.s.tasks.getD ti default with wait := WaitAttestation } = st.s.tasks.getD ti default := by
      rw [← hw']
    rw [ht, set_getD_self]

attribute [local irreducible] mergeAttested in
/-- The hold's leaf: the task `x` put at its index, the gate read (`M`), then the task made to wait. -/
theorem hold_leaf (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) (x : Task)
    (hx : x.«at» = (st.s.tasks.getD ti default).«at») (hxid : x.id = (st.s.tasks.getD ti default).id) :
    ∃ M, AttestFrame st M ∧
      waitAttestation (mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2 ti = waitAttestation M ti ∧
      ti < M.s.tasks.length ∧ (M.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
      (M.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by
  have hY := AttestFrame.trans (⟨rfl, rfl, rfl, rfl, map_at_set hx, [], by simp, by simp⟩ :
    AttestFrame st { st with s.tasks := putTask st.s.tasks ti x }) (mergeAttested_frame _ ti)
  have hl : ti < (mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.length := by
    rw [length_of_frame hY]; exact hi
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti
  have hA : ({ st with s.tasks := putTask st.s.tasks ti x } : Stepping).s.tasks.getD ti default = x :=
    SettleFrame.getD_set_self hi
  generalize (mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti) = R at hW hl hY ⊢
  have hMj : SettleFrame.DoneOrSame x (R.2.s.tasks.getD ti default) := by rw [← hA]; exact hW.2 ti
  refine ⟨_, hY, rfl, hl, ?_, ?_⟩
  · rcases hMj with h | ⟨_, h⟩ <;> rw [h] <;> exact hxid
  · rcases hMj with h | ⟨_, h⟩ <;> rw [h] <;> exact hx

theorem ite_eq_cases {α : Type} {P : Prop} [Decidable P] {a b c : α} (h : (if P then a else b) = c) :
    a = c ∨ b = c := by
  by_cases hp : P
  · exact Or.inl (by simpa only [hp, ↓reduceIte] using h)
  · exact Or.inr (by simpa only [hp, ↓reduceIte] using h)

/-- `passAttested`'s first part (doc.go "To record a pass"): the task with the pass recorded, and whether its wait
changed. -/
def passRecorded (st : Stepping) (ti : Nat) : Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := passHead st.s.rows t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- `passAttested`'s second part (doc.go "Where T's line merges and the place is its last step, the merge's gate is
read"): the gate, then the wait left behind. -/
def passGate (st : Stepping) (ti : Nat) (lastStep : Bool) (t : Task) (changed : Bool) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := t
  let mut changed := changed
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

/-- Whether `T` stands at the last step place of its line. -/
def lastStepOf (t : Task) : Bool := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)

/-- `passAttested`'s first part, then `k` of the task and whether its wait changed. -/
def recordThen {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) : α := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := passHead st.s.rows t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return k t changed

theorem recordThen_eq {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) :
    recordThen st ti k = k (passRecorded st ti).1 (passRecorded st ti).2 := by
  unfold recordThen passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem passAttested_eq (st : Stepping) (ti : Nat) :
    passAttested st ti = recordThen st ti (passGate st ti (lastStepOf (st.s.tasks.getD ti default))) := by
  unfold passAttested recordThen passGate lastStepOf
  rfl

theorem passRecorded_at (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

-- The gate's result stays named: unfolding it would reduce its ancestry read on free tasks.
attribute [local irreducible] mergeAttested in
theorem passGate_held {st : Stepping} {ti : Nat} {ls : Bool} {t : Task} {ch : Bool} (hi : ti < st.s.tasks.length)
    (hx : t.«at» = (st.s.tasks.getD ti default).«at») (hxid : t.id = (st.s.tasks.getD ti default).id)
    (h : (passGate st ti ls t ch).1 = true) :
    ∃ M, AttestFrame st M ∧ (passGate st ti ls t ch).2 = waitAttestation M ti ∧
      ti < M.s.tasks.length ∧ (M.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
      (M.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by
  generalize hX : passGate st ti ls t ch = X at h ⊢
  unfold passGate at hX
  dsimp only at hX
  repeat' (obtain hX | hX := ite_eq_cases hX)
  all_goals subst hX
  all_goals first
    | exact absurd h Bool.false_ne_true
    | exact hold_leaf st ti hi t hx hxid

theorem passRecorded_id (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.id = (st.s.tasks.getD ti default).id := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem passRecorded_round (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.round = (st.s.tasks.getD ti default).round := by
  unfold passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

/-- A pass the merge's gate holds (doc.go "To record a pass"): the gate's part keeps every task's place, owes and runs
nothing, and emits only tells and reads of attestations (`AttestFrame`); then the task waits for its attestation
(`waitAttestation`), which withdraws the starts still owed at its place. -/
theorem passAttested_held {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length)
    (h : (passAttested st ti).1 = true) :
    ∃ M, AttestFrame st M ∧ (passAttested st ti).2 = waitAttestation M ti ∧
      ti < M.s.tasks.length ∧ (M.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
      (M.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by
  rw [passAttested_eq, recordThen_eq] at h ⊢
  exact passGate_held hi (passRecorded_at st ti) (passRecorded_id st ti) h

/-- A pass the merge's gate holds leaves the task waiting for its attestation. -/
theorem passAttested_held_wait {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length)
    (h : (passAttested st ti).1 = true) :
    ((passAttested st ti).2.s.tasks.getD ti default).wait = WaitAttestation := by
  obtain ⟨M, -, hM, hl, -, -⟩ := passAttested_held hi h
  obtain ⟨-, -, -, -, ht, -⟩ := waitAttestation_withdraws M ti
  rw [hM, ht]
  simp only [getD_set_self_proof hl]

/-- `b`'s state is `a`'s but for its tasks, its told messages, its running agents and its last effect id. -/
def HeldFrame (a b : Stepping) : Prop :=
  ∃ tasks told ra L, b.s = { a.s with tasks, told, runningAgents := ra, lastEffect := L }

theorem HeldFrame.refl (a : Stepping) : HeldFrame a a :=
  ⟨a.s.tasks, a.s.told, a.s.runningAgents, a.s.lastEffect, rfl⟩

theorem HeldFrame.trans {a b c : Stepping} (h1 : HeldFrame a b) (h2 : HeldFrame b c) : HeldFrame a c := by
  obtain ⟨t1, o1, r1, L1, e1⟩ := h1
  obtain ⟨t2, o2, r2, L2, e2⟩ := h2
  exact ⟨t2, o2, r2, L2, by rw [e2, e1]⟩

theorem HeldFrame.emit {a b : Stepping} (h : HeldFrame a b) (e : Effect) : HeldFrame a (Workflow.emit b e).2 :=
  h.trans ⟨b.s.tasks, b.s.told, b.s.runningAgents, b.s.lastEffect + 1, by rw [emit_eq]⟩

theorem HeldFrame.tasks {a b : Stepping} (h : HeldFrame a b) (l : List Task) :
    HeldFrame a { b with s.tasks := l } :=
  h.trans ⟨l, b.s.told, b.s.runningAgents, b.s.lastEffect, rfl⟩

theorem HeldFrame.told {a b : Stepping} (h : HeldFrame a b) (o : List Told) :
    HeldFrame a { b with s.told := o } :=
  h.trans ⟨b.s.tasks, o, b.s.runningAgents, b.s.lastEffect, rfl⟩

theorem queueAttestationRead_held (st : Stepping) (s : State) (T : Task) :
    HeldFrame st (queueAttestationRead st s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact HeldFrame.refl _
    | exact (HeldFrame.refl _).emit _

theorem tellInputHead_held (st : Stepping) (input source verdict head : String) :
    HeldFrame st (tellInputHead st input source verdict head) := by
  unfold tellInputHead
  show HeldFrame st (Id.run (forIn (m := Id) _ st _))
  refine forIn_yields _ _ ?_ _ st (HeldFrame.refl _)
  intro _ x hx
  dsimp only
  repeat' split
  all_goals first
    | exact ⟨_, rfl, hx⟩
    | exact ⟨_, rfl, (hx.told _).emit _⟩

theorem finishPass_held (st : Stepping) : HeldFrame st (finishPass st) := by
  unfold finishPass
  show HeldFrame st (Id.run (forIn (m := Id) st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st _), 0) _)).1
  refine forIn_yields (fun x : Stepping × Nat => HeldFrame st x.1) _ ?_ _ _ ?_
  · intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · split
      · exact ⟨_, rfl, hx.trans (queueAttestationRead_held _ _ _)⟩
      · exact ⟨_, rfl, (hx.trans (queueAttestationRead_held _ _ _)).tasks _⟩
  · show HeldFrame st (Id.run (forIn (m := Id) st.s.tasks st _))
    refine forIn_yields (HeldFrame st) _ ?_ _ _ (HeldFrame.refl _)
    intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · refine ⟨_, rfl, ?_⟩
      show HeldFrame st (Id.run (forIn (m := Id) st.s.evidence x _))
      refine forIn_yields (HeldFrame st) _ ?_ _ _ hx
      intro _ y hy
      split
      · exact ⟨_, rfl, hy.trans (tellInputHead_held _ _ _ _ _)⟩
      · exact ⟨_, rfl, hy⟩

theorem finishRounds_held : ∀ (fuel : Nat) (st : Stepping), HeldFrame st (finishRounds fuel st)
  | 0, st => HeldFrame.refl st
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_held st
    · exact (finishPass_held st).trans (finishRounds_held fuel _)

theorem mergeAttested_held (st : Stepping) (ti : Nat) : HeldFrame st (mergeAttested st ti).2 := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact finishRounds_held _ st
  · exact (finishRounds_held _ st).trans (queueAttestationRead_held _ _ _)

/-- `b`'s state is `a`'s but for its tasks, its told messages, its running agents, its last effect id and its owed
tasks (the attestation wait withdraws the starts still owed at the held task's place). -/
def HeldFrameW (a b : Stepping) : Prop :=
  ∃ tasks told ra L O, b.s = { a.s with tasks, told, runningAgents := ra, lastEffect := L, owed := O }

theorem HeldFrame.weak {a b : Stepping} (h : HeldFrame a b) : HeldFrameW a b := by
  obtain ⟨t1, o1, r1, L1, e1⟩ := h
  exact ⟨t1, o1, r1, L1, a.s.owed, by rw [e1]⟩

theorem HeldFrame.transW {a b c : Stepping} (h1 : HeldFrame a b) (h2 : HeldFrameW b c) : HeldFrameW a c := by
  obtain ⟨t1, o1, r1, L1, e1⟩ := h1
  obtain ⟨t2, o2, r2, L2, O2, e2⟩ := h2
  exact ⟨t2, o2, r2, L2, O2, by rw [e2, e1]⟩

theorem waitAttestation_held (st : Stepping) (ti : Nat) : HeldFrameW st (waitAttestation st ti) := by
  obtain ⟨-, -, -, ⟨tasks, ra, L, O, hs⟩, -, -⟩ := waitAttestation_withdraws st ti
  exact ⟨tasks, st.s.told, ra, L, O, by rw [hs]⟩

attribute [local irreducible] mergeAttested in
theorem passGate_heldFrame {st : Stepping} {ti : Nat} {ls : Bool} {t : Task} {ch : Bool}
    (h : (passGate st ti ls t ch).1 = true) : HeldFrameW st (passGate st ti ls t ch).2 := by
  generalize hX : passGate st ti ls t ch = X at h ⊢
  unfold passGate at hX
  dsimp only at hX
  repeat' (obtain hX | hX := ite_eq_cases hX)
  all_goals subst hX
  all_goals first
    | exact absurd h Bool.false_ne_true
    | exact (((HeldFrame.refl st).tasks _).trans (mergeAttested_held _ ti)).transW (waitAttestation_held _ ti)

/-- A pass the merge's gate holds changes the state only in its tasks (the pass recorded, each task whose attestation
is complete made done, `T` waiting for attestation), its told messages (an input's head told once), its running agents
(the derived snapshot, doc.go:114-118), its last effect id and its owed tasks (the starts still owed at `T`'s place
withdrawn). -/
theorem passAttested_heldFrame {st : Stepping} {ti : Nat} (h : (passAttested st ti).1 = true) :
    HeldFrameW st (passAttested st ti).2 := by
  rw [passAttested_eq, recordThen_eq] at h ⊢
  exact passGate_heldFrame h

/-- A held pass's stepping before the settle (doc.go "To record a pass" and "The merge's gate opens"): rule 17's taken
state on an attesting plan, but for the evidence, the tasks (the pass recorded, each task whose attestation is complete
made done, `T` waiting for attestation), the told messages (each input head told once, doc.go:591-593), the running
agents (the derived snapshot each move updates, doc.go:114-118), the last effect id and the owed tasks, which the
outcomes state apart (`WithdrawsAt`: the attestation wait withdraws the starts still owed at `T`'s place). Every other
field is as it was: MergerOwed, Receipts, the rows, the agent waits (doc.go:112-113) and the rest. -/
def HeldTaken (s : State) (t : Core.Time) (r : Report) (s' : State) : Prop :=
  ∃ L ev tasks told ra O,
    s' = { TakenState s t r L with evidence := ev, tasks := tasks, told := told, runningAgents := ra, owed := O }

theorem HeldTaken.of_frame {s : State} {t : Core.Time} {r : Report} {x p : Stepping} (h : AttestTaken s t r x.s)
    (hf : HeldFrameW x p) : HeldTaken s t r p.s := by
  obtain ⟨L0, ev, hx⟩ := h
  obtain ⟨tasks, told, ra, L, O, hp⟩ := hf
  exact ⟨L, ev, tasks, told, ra, O, by rw [hp, hx]; rfl⟩

theorem HeldTaken.of_frameR {s : State} {t : Core.Time} {r : Report} {x p : Stepping} (h : AttestTakenR s t r x.s)
    (hf : HeldFrameW x p) : HeldTaken s t r p.s := by
  obtain ⟨⟨L0, ev, hx⟩, -⟩ := h
  obtain ⟨tasks, told, ra, L, O, hp⟩ := hf
  refine ⟨L, ev, tasks, told, ra, O, ?_⟩
  rw [hp]
  exact (congrArg (fun y : State =>
    { y with tasks := tasks, told := told, runningAgents := ra, lastEffect := L, owed := O }) hx).trans rfl

theorem HeldTaken.last {s : State} {t : Core.Time} {r : Report} {x : State} (h : HeldTaken s t r x)
    (L : Core.EffectID) : HeldTaken s t r { x with lastEffect := L } := by
  obtain ⟨L0, ev, tasks, told, ra, O, rfl⟩ := h
  exact ⟨L, ev, tasks, told, ra, O, rfl⟩



/-! ## What the settle of the attestations does to one task -/

/-- Task `i` of `b` is task `i` of `a`, or that task, which had passed, made done with its wait left (Go's
`finishAttested`, which skips every task that has not passed: `attest.go`'s `if t.State != TaskPassed { continue }`).
The state it names is what lets a reader carry a task of another state, a verifying one among them, through a finish
(`Kept`, clause 14; LEGION's ruling of 2026-12-20 06:40Z). -/
def DoneAt (a b : List Task) (i : Nat) : Prop :=
  b.getD i default = a.getD i default ∨
    ((a.getD i default).state = TaskPassed ∧
      b.getD i default = { a.getD i default with state := TaskDone, wait := "" })

theorem DoneAt.refl (a : List Task) (i : Nat) : DoneAt a a i := Or.inl rfl

theorem DoneAt.trans {a b c : List Task} {i : Nat} (h1 : DoneAt a b i) (h2 : DoneAt b c i) : DoneAt a c i := by
  rcases h1 with h1 | ⟨hp1, h1⟩ <;> rcases h2 with h2 | ⟨hp2, h2⟩
  · exact Or.inl (h2.trans h1)
  · refine Or.inr ⟨by rw [← h1]; exact hp2, by rw [h2, h1]⟩
  · exact Or.inr ⟨hp1, h2.trans h1⟩
  · exfalso
    rw [h1] at hp2
    have hdp : (TaskDone : String) = TaskPassed := hp2
    exact absurd hdp (by decide)

/-- Every task of `b` is that of `a` or made done, and the tasks keep their ids and number. -/
def DoneEvery (a b : List Task) : Prop :=
  b.length = a.length ∧ b.map (·.id) = a.map (·.id) ∧ ∀ i, DoneAt a b i

theorem DoneEvery.refl (a : List Task) : DoneEvery a a := ⟨rfl, rfl, fun i => DoneAt.refl a i⟩

theorem DoneEvery.trans {a b c : List Task} (h1 : DoneEvery a b) (h2 : DoneEvery b c) : DoneEvery a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, fun i => (h1.2.2 i).trans (h2.2.2 i)⟩

theorem getD_set_ne_proof {α : Type} [Inhabited α] {l : List α} {i j : Nat} {x : α} (h : i ≠ j) :
    (l.set j x).getD i default = l.getD i default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem doneEvery_set_done (l : List Task) (k : Nat) (hp : (l.getD k default).state = TaskPassed) :
    DoneEvery l (l.set k { l.getD k default with state := TaskDone, wait := "" }) := by
  refine ⟨by simp, ?_, fun i => ?_⟩
  · rw [List.map_set]
    conv => rhs; rw [← set_getD_self l k, List.map_set]
  · by_cases h : i = k
    · subst h
      by_cases hl : i < l.length
      · exact Or.inr ⟨hp, getD_set_self_proof hl⟩
      · left
        simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by simpa using hl), hl]
    · exact Or.inl (getD_set_ne_proof h)

theorem queueAttestationRead_tasks (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).s.tasks = st.s.tasks := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals rfl

theorem tellInputHead_tasks (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.tasks = st.s.tasks := by
  unfold tellInputHead
  show (Id.run (forIn (m := Id) _ st _)).s.tasks = _
  refine forIn_yields (fun x : Stepping => x.s.tasks = st.s.tasks) _ ?_ _ st rfl
  intro _ x hx
  dsimp only
  repeat' split
  all_goals exact ⟨_, rfl, hx⟩

theorem DoneEvery.of_eq {a b : List Task} (h : b = a) : DoneEvery a b := by
  subst h; exact DoneEvery.refl _

/-- The first loop of a finish pass tells the input heads and writes no task. -/
theorem finishPass_first_tasks {st : Stepping} {f : Task → Stepping → Id (ForInStep Stepping)}
    (hf : ∀ t x, ∃ y, f t x = pure (ForInStep.yield y) ∧ y.s.tasks = x.s.tasks) :
    (Id.run (forIn (m := Id) st.s.tasks st f)).s.tasks = st.s.tasks := by
  refine forIn_yields (fun x : Stepping => x.s.tasks = st.s.tasks) _ ?_ _ _ rfl
  intro t x hx
  obtain ⟨y, hy, ht⟩ := hf t x
  exact ⟨y, hy, ht.trans hx⟩

/-- A finish pass's two loops: the first writes no task, so the second starts at `st`'s tasks, and each of its passes
writes the task at the place it counts. The two are given as `f` and `g`, which the pass itself fills in. -/
theorem finishPass_two {st : Stepping} {f : Task → Stepping → Id (ForInStep Stepping)}
    {g : Task → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (hf : ∀ t x, ∃ y, f t x = pure (ForInStep.yield y) ∧ y.s.tasks = x.s.tasks)
    (hg : ∀ (n : Nat) (x : Stepping × Nat), n < st.s.tasks.length →
      (x.2 = n ∧ DoneEvery st.s.tasks x.1.s.tasks ∧
        ∀ i, n ≤ i → x.1.s.tasks.getD i default = st.s.tasks.getD i default) →
      ∃ y, g (st.s.tasks.getD n default) x = pure (ForInStep.yield y) ∧
        (y.2 = n + 1 ∧ DoneEvery st.s.tasks y.1.s.tasks ∧
          ∀ i, n + 1 ≤ i → y.1.s.tasks.getD i default = st.s.tasks.getD i default)) :
    DoneEvery st.s.tasks
      (Id.run (forIn (m := Id) st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st f), 0) g)).1.s.tasks := by
  have hfirst := finishPass_first_tasks (st := st) hf
  exact (SettleFrame.forIn_pos st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st f), 0) g
    (fun n (p : Stepping × Nat) => p.2 = n ∧ DoneEvery st.s.tasks p.1.s.tasks ∧
      ∀ i, n ≤ i → p.1.s.tasks.getD i default = st.s.tasks.getD i default)
    ⟨rfl, DoneEvery.of_eq hfirst, fun i _ => by rw [hfirst]⟩
    (fun n hn x hx => hg n x hn hx)).2.1

theorem finishPass_tasks (st : Stepping) : DoneEvery st.s.tasks (finishPass st).s.tasks := by
  unfold finishPass
  show DoneEvery st.s.tasks (Id.run (forIn (m := Id) st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st _), 0) _)).1.s.tasks
  refine finishPass_two (fun t x => ?_) ?_
  -- the first loop tells the input heads and writes no task
  · dsimp only
    split
    · exact ⟨x, rfl, rfl⟩
    · refine ⟨_, rfl, ?_⟩
      show (Id.run (forIn (m := Id) st.s.evidence x _)).s.tasks = x.s.tasks
      refine forIn_yields (fun y : Stepping => y.s.tasks = x.s.tasks) _ ?_ _ _ rfl
      intro _ y hy
      split
      · exact ⟨_, rfl, by rw [tellInputHead_tasks]; exact hy⟩
      · exact ⟨_, rfl, hy⟩
  -- the second loop, which writes the task at the place it counts, and only where that task passed
  intro n x hn hx
  obtain ⟨hcount, hdone, hkeep⟩ := hx
  subst hcount
  dsimp only
  split
  · exact ⟨_, rfl, rfl, hdone, fun i hi => hkeep i (by omega)⟩
  · split
    · refine ⟨_, rfl, rfl, ?_, fun i hi => ?_⟩
      · show DoneEvery st.s.tasks (queueAttestationRead x.1 st.s _).s.tasks
        rw [queueAttestationRead_tasks]; exact hdone
      · show (queueAttestationRead x.1 st.s _).s.tasks.getD i default = _
        rw [queueAttestationRead_tasks]
        exact hkeep i (by omega)
    · rename_i hpass _
      have hp : (st.s.tasks.getD x.2 default).state = TaskPassed := by
        revert hpass
        cases h : (st.s.tasks.getD x.2 default).state == TaskPassed
        · simp
        · intro _
          simpa using h
      have hat : (queueAttestationRead x.1 st.s (st.s.tasks.getD x.2 default)).s.tasks.getD x.2 default =
          st.s.tasks.getD x.2 default := by
        rw [queueAttestationRead_tasks]
        exact hkeep x.2 (Nat.le_refl _)
      refine ⟨_, rfl, rfl, ?_, fun i hi => ?_⟩
      · refine hdone.trans ?_
        show DoneEvery x.1.s.tasks (putTask (queueAttestationRead x.1 st.s _).s.tasks x.2 _)
        rw [queueAttestationRead_tasks]
        exact doneEvery_set_done _ _ (by rw [hkeep x.2 (Nat.le_refl _)]; exact hp)
      · show (putTask (queueAttestationRead x.1 st.s _).s.tasks x.2 _).getD i default = _
        rw [putTask, getD_set_ne_proof (by omega), queueAttestationRead_tasks]
        exact hkeep i (by omega)

theorem finishRounds_tasks : ∀ (fuel : Nat) (st : Stepping), DoneEvery st.s.tasks (finishRounds fuel st).s.tasks
  | 0, st => DoneEvery.refl _
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_tasks st
    · exact (finishPass_tasks st).trans (finishRounds_tasks fuel _)

theorem finishAttested_tasks (st : Stepping) : DoneEvery st.s.tasks (finishAttested st).s.tasks :=
  finishRounds_tasks _ st

theorem mergeAttested_tasks (st : Stepping) (ti : Nat) : DoneEvery st.s.tasks (mergeAttested st ti).2.s.tasks := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact finishAttested_tasks st
  · show DoneEvery st.s.tasks (queueAttestationRead (finishAttested st) _ _).s.tasks
    rw [queueAttestationRead_tasks]
    exact finishAttested_tasks st

/-! ### What a step function does to the tasks: one index, and tasks made done -/

/-- `b`'s tasks are `a`'s with their ids and number, but at index `j`, and any of them made done. -/
def FrameAt (a b : List Task) (j : Nat) : Prop :=
  b.length = a.length ∧ b.map (·.id) = a.map (·.id) ∧ ∀ i, i ≠ j → DoneAt a b i

theorem FrameAt.refl (a : List Task) (j : Nat) : FrameAt a a j := ⟨rfl, rfl, fun i _ => DoneAt.refl a i⟩

theorem FrameAt.trans {a b c : List Task} {j : Nat} (h1 : FrameAt a b j) (h2 : FrameAt b c j) : FrameAt a c j :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, fun i hi => (h1.2.2 i hi).trans (h2.2.2 i hi)⟩

theorem DoneEvery.frameAt {a b : List Task} (h : DoneEvery a b) (j : Nat) : FrameAt a b j :=
  ⟨h.1, h.2.1, fun i _ => h.2.2 i⟩

theorem FrameAt.of_eq {a b : List Task} (h : b = a) (j : Nat) : FrameAt a b j := by
  subst h; exact FrameAt.refl _ _

theorem frameAt_set (l : List Task) (j : Nat) (x : Task) (hx : (l.getD j default).id = x.id) :
    FrameAt l (l.set j x) j :=
  ⟨by simp, map_id_set hx, fun _ hi => Or.inl (getD_set_ne_proof hi)⟩

theorem tellEnded_tasks (st : Stepping) (n : Notice) : (tellEnded st n).s.tasks = st.s.tasks := by
  unfold tellEnded
  split <;> rfl

theorem waitAttestation_frameAt (st : Stepping) (j : Nat) : FrameAt st.s.tasks (waitAttestation st j).s.tasks j := by
  obtain ⟨-, -, -, -, ht, -⟩ := waitAttestation_withdraws st j
  rw [ht]
  exact frameAt_set _ _ _ rfl

theorem frameAt_putTask (l : List Task) (j : Nat) (x : Task) (hx : (l.getD j default).id = x.id) :
    FrameAt l (putTask l j x) j :=
  frameAt_set l j x hx

/-- `passGate` with its branches spelled out: the gate read where `gate`, held where the merge is not attested,
else the wait left behind. -/
theorem passGate_eq (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    passGate st j ls t ch =
      if (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true then
        if (!(mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).1) = true then
          (true, waitAttestation (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 j)
        else if (((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).wait != "")
            = true then
          (false, { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 with
            s.tasks := putTask (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks j
              { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default with
                wait := "" } })
        else (false, (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2)
      else if ch = true then (false, { st with s.tasks := putTask st.s.tasks j { t with wait := "" } })
      else (false, st) := by
  unfold passGate
  dsimp only
  -- Named, so that `rfl` does not try to reduce the gate's ancestry read on free tasks.
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M
  rfl

attribute [local irreducible] mergeAttested in
theorem passGate_frameAt (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool)
    (ht : (st.s.tasks.getD j default).id = t.id) : FrameAt st.s.tasks (passGate st j ls t ch).2.s.tasks j := by
  have hM : FrameAt st.s.tasks (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks j :=
    (frameAt_putTask _ _ _ ht).trans ((mergeAttested_tasks _ j).frameAt j)
  rw [passGate_eq]
  split
  · split
    · exact hM.trans (waitAttestation_frameAt _ j)
    · split
      · exact hM.trans (frameAt_putTask _ _ _ rfl)
      · exact hM
  · split
    · exact frameAt_putTask _ _ _ ht
    · exact FrameAt.refl _ _

theorem passAttested_frameAt (st : Stepping) (j : Nat) : FrameAt st.s.tasks (passAttested st j).2.s.tasks j := by
  rw [passAttested_eq, recordThen_eq]
  exact passGate_frameAt _ _ _ _ _ (passRecorded_id st j).symm

attribute [local irreducible] mergeAttested in
/-- A gate read may change heads and the wait at its own index. If that task verifies, not even the finish in the
gate read changes its state: the finish makes only passed tasks done. -/
private theorem passAttested_keeps_verifying_at (st : Stepping) {j : Nat} (hj : j < st.s.tasks.length)
    (hv : (st.s.tasks.getD j default).state = TaskVerifying) :
    ((passAttested st j).2.s.tasks.getD j default).state = TaskVerifying := by
  rw [passAttested_eq, recordThen_eq]
  generalize ht : (passRecorded st j).1 = t
  have hp : t.state = TaskVerifying := by
    rw [← ht]
    exact (SettleFrame.passRecorded_state st j).trans hv
  have hs : ((putTask st.s.tasks j t).getD j default).state = TaskVerifying := by
    rw [putTask, SettleFrame.getD_set_self hj]
    exact hp
  have hM := mergeAttested_tasks { st with s.tasks := putTask st.s.tasks j t } j
  have hjm : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hM.1]
    simpa [putTask] using hj
  have hvm : ((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).state =
      TaskVerifying := by
    rcases hM.2.2 j with he | ⟨hpass, -⟩
    · rw [he]
      exact hs
    · change ((putTask st.s.tasks j t).getD j default).state = TaskPassed at hpass
      rw [hs] at hpass
      exact absurd hpass (by decide)
  rw [passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M at hjm hvm ⊢
  split
  · split
    · change ((waitAttestation M.2 j).s.tasks.getD j default).state = TaskVerifying
      obtain ⟨-, -, -, -, hTasks, -⟩ := waitAttestation_withdraws M.2 j
      rw [hTasks, SettleFrame.getD_set_self hjm]
      exact hvm
    · split
      · change ((putTask M.2.s.tasks j { M.2.s.tasks.getD j default with wait := "" }).getD j default).state =
          TaskVerifying
        rw [putTask, SettleFrame.getD_set_self hjm]
        exact hvm
      · exact hvm
  · split
    · change ((putTask st.s.tasks j { t with wait := "" }).getD j default).state = TaskVerifying
      rw [putTask, SettleFrame.getD_set_self hj]
      exact hp
    · exact hv

/-! ## The settle of the attestations keeps a held task waiting, unless it emits -/

/-- `b`'s effects are `a`'s with more after them. -/
def Grows (a b : Stepping) : Prop := ∃ m, b.effects = a.effects ++ m

theorem Grows.refl (a : Stepping) : Grows a a := ⟨[], by simp⟩

theorem Grows.trans {a b c : Stepping} (h1 : Grows a b) (h2 : Grows b c) : Grows a c := by
  obtain ⟨m1, e1⟩ := h1
  obtain ⟨m2, e2⟩ := h2
  exact ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc]⟩

theorem grows_emit (a : Stepping) (e : Effect) : Grows a (emit a e).2 := ⟨[_], rfl⟩

theorem grows_tellEnded (a : Stepping) (n : Notice) : Grows a (tellEnded a n) := by
  unfold tellEnded
  split
  · exact grows_emit _ _
  · exact Grows.refl _

theorem grows_mootOwed (a : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Grows a (mootOwed a m by_) := by
  rw [mootOwed_eq]
  exact ⟨_, rfl⟩

theorem grows_of_eq {a b : Stepping} (h : b.effects = a.effects) : Grows a b := ⟨[], by rw [h, List.append_nil]⟩

theorem grows_enter (a : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows a (enter a t mb c reason n) := by
  obtain ⟨_, _, m, hm⟩ := enter_append a t mb c reason n
  exact ⟨m, hm⟩

theorem grows_of_frame {a b : Stepping} (h : AttestFrame a b) : Grows a b := by
  obtain ⟨-, -, -, -, -, l, hl, -⟩ := h
  exact ⟨l, hl⟩

/-- A task of `l` at `m` that verifies makes a task of `l` verify. -/
theorem verifies_at {l : List Task} {m : Nat} (hm : m < l.length)
    (hv : (l.getD m default).state = TaskVerifying) : aTaskVerifies l = true := by
  cases h : aTaskVerifies l
  · exfalso
    have hmem : l.getD m default ∈ l := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm, Option.getD_some]
      exact List.getElem_mem hm
    exact aTaskVerifies_eq_false.mp h _ hmem hv
  · rfl

/-- Where a task of `l` verifies, one stands at a place of `l`. -/
theorem verifying_at {l : List Task} (hv : aTaskVerifies l = true) :
    ∃ m, m < l.length ∧ (l.getD m default).state = TaskVerifying := by
  unfold aTaskVerifies at hv
  obtain ⟨t, ht, htv⟩ := List.any_eq_true.mp hv
  obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem ht
  refine ⟨m, hm, ?_⟩
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm, Option.getD_some]
  simpa using htv

/-- A step that leaves each task as it was or makes it done from a passed one keeps a verifying task: a verifying task
has not passed, so the finish leaves it (`DoneAt`). -/
theorem verifies_doneEvery {a b : List Task} (h : DoneEvery a b) (hv : aTaskVerifies a = true) :
    aTaskVerifies b = true := by
  obtain ⟨m, hm, hmv⟩ := verifying_at hv
  refine verifies_at (m := m) (by rw [h.1]; exact hm) ?_
  rcases h.2.2 m with e | ⟨hp, -⟩
  · rw [e]; exact hmv
  · rw [hmv] at hp; exact absurd hp (by decide)

/-- An attestation pass preserves a verifier both at the index it writes and at any other index. -/
theorem verifies_passAttested (st : Stepping) (j : Nat) (hv : aTaskVerifies st.s.tasks = true) :
    aTaskVerifies (passAttested st j).2.s.tasks = true := by
  obtain ⟨m, hm, hmv⟩ := verifying_at hv
  have h := passAttested_frameAt st j
  refine verifies_at (m := m) (by rw [h.1]; exact hm) ?_
  by_cases hmj : m = j
  · subst m
    exact passAttested_keeps_verifying_at st hm hmv
  · rcases h.2.2 m hmj with e | ⟨hp, -⟩
    · rw [e]; exact hmv
    · rw [hmv] at hp; exact absurd hp (by decide)

/-- A kept task of the state it stands in: waiting for its attestation, waiting for a verifying that holds it, or done;
and where it waits for a verifying, a task of that state verifies. The copy records that wait only while one does
(`waitVerifying`), and the release of the next `Settle` ends it once none does (`releaseVerifying`), so a wait for a
verifying that outlives its verifying is the stall this clause rules out (LEGION's rule and ruling (a)). -/
def Kept (t : Task) (s : State) : Prop :=
  (t.wait = WaitAttestation ∨ t.wait = WaitVerifying ∨ t.state = TaskDone) ∧
    (t.wait = WaitVerifying → aTaskVerifies s.tasks = true)

/-- `b` grows `a`'s effects, and where it emits nothing it keeps task `i` kept. -/
def KeepsAt (i : Nat) (a b : Stepping) : Prop :=
  ∃ m, b.effects = a.effects ++ m ∧
    (m = [] → Kept (a.s.tasks.getD i default) a.s → Kept (b.s.tasks.getD i default) b.s)

instance (t : Task) (s : State) : Decidable (Kept t s) := by unfold Kept; infer_instance

theorem KeepsAt.refl (i : Nat) (a : Stepping) : KeepsAt i a a := ⟨[], by simp, fun _ h => h⟩

theorem keeps_of_emit {i : Nat} {a b : Stepping} (h : Grows a b) (hne : b.effects ≠ a.effects) : KeepsAt i a b := by
  obtain ⟨m, hm⟩ := h
  refine ⟨m, hm, fun h0 => ?_⟩
  subst h0
  exact absurd (by rw [hm, List.append_nil]) hne

theorem keeps_doneEvery {i : Nat} {a b : Stepping} (h : Grows a b) (hd : DoneEvery a.s.tasks b.s.tasks) :
    KeepsAt i a b := by
  obtain ⟨m, hm⟩ := h
  refine ⟨m, hm, fun _ hh => ?_⟩
  rcases hd.2.2 i with e | ⟨-, e⟩
  · exact ⟨by rw [e]; exact hh.1, fun hw => verifies_doneEvery hd (hh.2 (by rw [e] at hw; exact hw))⟩
  · exact ⟨Or.inr (Or.inr (by rw [e])), fun hw => by
      rw [e] at hw
      exact absurd hw (by show ("" : String) ≠ WaitVerifying; decide)⟩

/-- What the settle keeps so far from `st0`: it grew `st0`'s effects, and where it emitted nothing task `i` is kept. -/
def SoFar (i : Nat) (st0 x : Stepping) : Prop :=
  ∃ m, x.effects = st0.effects ++ m ∧ (m ≠ [] ∨ Kept (x.s.tasks.getD i default) x.s)

theorem SoFar.step {i : Nat} {st0 x y : Stepping} (h1 : SoFar i st0 x) (h2 : KeepsAt i x y) : SoFar i st0 y := by
  obtain ⟨m1, e1, h1⟩ := h1
  obtain ⟨m2, e2, h2⟩ := h2
  refine ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], ?_⟩
  by_cases hm : m1 ++ m2 = []
  · obtain ⟨rfl, rfl⟩ := List.append_eq_nil_iff.mp hm
    exact Or.inr (h2 rfl (h1.resolve_left (by simp)))
  · exact Or.inl hm

theorem keeps_finishAttested (i : Nat) (st : Stepping) : KeepsAt i st (finishAttested st) :=
  keeps_doneEvery (grows_of_frame (finishAttested_frame st)) (finishAttested_tasks st)

theorem grows_waitAttestation (st : Stepping) (j : Nat) : Grows st (waitAttestation st j) := by
  obtain ⟨moots, he, -⟩ := waitAttestation_withdraws st j
  exact ⟨moots, he⟩

theorem grows_forgetRunningAgent (st : Stepping) (task : String) : Grows st (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact grows_of_eq rfl

theorem grows_with_tasks (st : Stepping) (l : List Task) : Grows st { st with s.tasks := l } := grows_of_eq rfl

attribute [local irreducible] mergeAttested in
theorem grows_passGate (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    Grows st (passGate st j ls t ch).2 := by
  have hM : Grows st (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 :=
    Grows.trans (grows_with_tasks st _) (grows_of_frame (mergeAttested_frame _ j))
  rw [passGate_eq]
  split
  · split
    · exact hM.trans (grows_waitAttestation _ j)
    · split
      · exact hM.trans (grows_with_tasks _ _)
      · exact hM
  · split
    · exact grows_with_tasks _ _
    · exact Grows.refl _

theorem grows_passAttested (st : Stepping) (j : Nat) : Grows st (passAttested st j).2 := by
  rw [passAttested_eq, recordThen_eq]
  exact grows_passGate _ _ _ _ _

theorem getD_out_of_range {l : List Task} {i : Nat} (h : ¬ i < l.length) : l.getD i default = default := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt h)]
  rfl

/-! ### The wait a kept task holds, without the verifying it reads

`settle_soFarWait` keeps the wait shape alone, even if the input has a wait for a verifying but no verifier.
`settle_soFar` also keeps the verifier a valid wait depends on. Neither proof needs distinct task ids. -/

/-- A kept task's wait: for its attestation, for a verifying that holds it (`waitVerifying`), or done. -/
def KeptWait (t : Task) : Prop := t.wait = WaitAttestation ∨ t.wait = WaitVerifying ∨ t.state = TaskDone

instance (t : Task) : Decidable (KeptWait t) := by unfold KeptWait; infer_instance

/-- `b` grows `a`'s effects, and where it emits nothing it keeps task `i`'s wait. -/
def WaitsAt (i : Nat) (a b : Stepping) : Prop :=
  ∃ m, b.effects = a.effects ++ m ∧
    (m = [] → KeptWait (a.s.tasks.getD i default) → KeptWait (b.s.tasks.getD i default))

theorem WaitsAt.refl (i : Nat) (a : Stepping) : WaitsAt i a a := ⟨[], by simp, fun _ h => h⟩

theorem WaitsAt.grows {i : Nat} {a b : Stepping} (h : WaitsAt i a b) : Grows a b := by
  obtain ⟨m, hm, -⟩ := h
  exact ⟨m, hm⟩

theorem waits_doneAt {i : Nat} {a b : Stepping} (h : Grows a b) (hd : DoneAt a.s.tasks b.s.tasks i) :
    WaitsAt i a b := by
  obtain ⟨m, hm⟩ := h
  refine ⟨m, hm, fun _ hh => ?_⟩
  rcases hd with hd | ⟨-, hd⟩
  · rw [hd]; exact hh
  · rw [hd]; exact Or.inr (Or.inr rfl)

/-- What the settle keeps so far from `st0` of task `i`'s wait: it grew `st0`'s effects, and where it emitted nothing
the task's wait is one of the three. -/
def SoFarWait (i : Nat) (st0 x : Stepping) : Prop :=
  ∃ m, x.effects = st0.effects ++ m ∧ (m ≠ [] ∨ KeptWait (x.s.tasks.getD i default))

theorem SoFarWait.step {i : Nat} {st0 x y : Stepping} (h1 : SoFarWait i st0 x) (h2 : WaitsAt i x y) :
    SoFarWait i st0 y := by
  obtain ⟨m1, e1, h1⟩ := h1
  obtain ⟨m2, e2, h2⟩ := h2
  refine ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], ?_⟩
  by_cases hm : m1 ++ m2 = []
  · obtain ⟨rfl, rfl⟩ := List.append_eq_nil_iff.mp hm
    exact Or.inr (h2 rfl (h1.resolve_left (by simp)))
  · exact Or.inl hm

theorem waits_finishAttested (i : Nat) (st : Stepping) : WaitsAt i st (finishAttested st) :=
  waits_doneAt (grows_of_frame (finishAttested_frame st)) ((finishAttested_tasks st).2.2 i)

theorem waits_passAttested (i : Nat) (st : Stepping) (ti : Nat) (hh : (passAttested st ti).1 = true) :
    WaitsAt i st (passAttested st ti).2 := by
  obtain ⟨m, hm⟩ := grows_passAttested st ti
  refine ⟨m, hm, fun _ hK => ?_⟩
  have hF := passAttested_frameAt st ti
  by_cases hj : i = ti
  · subst hj
    by_cases hi : i < st.s.tasks.length
    · exact Or.inl (passAttested_held_wait hi hh)
    · rw [getD_out_of_range hi] at hK
      rw [getD_out_of_range (by rw [hF.1]; exact hi)]
      exact hK
  · rcases hF.2.2 i hj with hd | ⟨-, hd⟩
    · rw [hd]; exact hK
    · rw [hd]; exact Or.inr (Or.inr rfl)

theorem waits_end {i : Nat} {a b : Stepping} (h : Grows a b) (e : Effect) : WaitsAt i a (emit b e).2 := by
  obtain ⟨m, hm⟩ := h
  refine ⟨m ++ [{ e with id := b.s.lastEffect + 1 }], ?_, fun h0 => ?_⟩
  · show b.effects ++ [_] = _
    rw [hm, List.append_assoc]
  · simp at h0

/-- The clear of the round a rejoin enters writes no effect. -/
theorem grows_rejoinedRound (a : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    Grows a (clearRejoinedRound a t place step) :=
  grows_of_eq (by rw [clearRejoinedRound_eq])

theorem waits_rejoinAttester (i : Nat) (st : Stepping) (ti : Nat) {c : Bool} :
    WaitsAt i st (rejoinAttester st ti c) := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact WaitsAt.refl i st
  split
  · refine ⟨[], by rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e] <;> simp, fun _ hK => ?_⟩
    rcases waitVerifying_getD st ti i with e | ⟨-, -, -, e⟩
    · rw [e]; exact hK
    · rw [e]; exact Or.inr (Or.inl rfl)
  · split
    · exact waits_end (((grows_mootOwed _ _ _).trans (grows_emit _ _)).trans
        ((grows_with_tasks _ _).trans (grows_rejoinedRound _ _ _ _))) _
    · exact waits_end ((grows_mootOwed _ _ _).trans ((grows_with_tasks _ _).trans (grows_rejoinedRound _ _ _ _))) _

theorem waits_moveOn (i : Nat) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    WaitsAt i st (moveOn st ti c n w) := by
  have hg := grows_passAttested st ti
  have hk := waits_passAttested i st ti
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st ti = p at hg hk
  obtain ⟨held, st1⟩ := p
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · exact waits_end (hg.trans ((grows_mootOwed _ _ _).trans ((grows_forgetRunningAgent _ _).trans
        (Grows.trans (grows_with_tasks _ _) (grows_tellEnded _ _))))) _
    · exact waits_end (hg.trans ((grows_mootOwed _ _ _).trans
        (Grows.trans (grows_with_tasks _ _) (grows_enter _ _ _ _ _ _)))) _
  · simp only [↓reduceIte]
    split
    · exact waits_end hg _
    · exact hk rfl

/-- The sign-off's move (`acceptedMove`), marking from `a`'s effects on, keeps `WaitsAt`: it writes no task, and its
effects after `a`'s are as many as the move's. -/
theorem WaitsAt.acceptedMove {i : Nat} {a b : Stepping} (h : WaitsAt i a b) (p : Phase) (t : Task) :
    WaitsAt i a (Workflow.acceptedMove p t a.effects.length b) := by
  obtain ⟨m, hm, hk⟩ := h
  obtain ⟨m', em, hmu⟩ := acceptedMove_append (p := p) (t := t) hm (Nat.le_refl _)
  refine ⟨m', em, fun h0 hK => ?_⟩
  have hm0 : m = [] := by
    have := congrArg List.length hmu
    simp only [List.length_map, h0, List.length_nil] at this
    exact List.eq_nil_of_length_eq_zero this.symm
  rw [acceptedMove_s]
  exact hk hm0 hK

/-- One attestation pass preserves the wait shape of a kept task unless it emits. It does not need an input verifier
for an existing `WaitVerifying` wait; `pass_soFar` carries that witness when supplied. -/
theorem pass_soFarWait (i : Nat) (st : Stepping) (hK : KeptWait (st.s.tasks.getD i default)) :
    SoFarWait i st (settlePass st) := by
  have h00 : SoFarWait i st st := ⟨[], by simp, Or.inr hK⟩
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h00
  · refine forIn_yields (SoFarWait i st) _ ?_ _ _ (h00.step (waits_finishAttested i st))
    intro _ x hx
    repeat' split
    all_goals first
      | exact ⟨_, rfl, hx⟩
      | exact ⟨_, rfl, hx.step (waits_rejoinAttester i _ _)⟩
      | exact ⟨_, rfl, hx.step (waits_moveOn i _ _ _ _ _)⟩
      | exact ⟨_, rfl, hx.step ((waits_moveOn i _ _ _ _ _).acceptedMove _ _)⟩

/-- A held gate pass keeps task `i` kept. It preserves the verifier even if it writes that task's wait. -/
theorem keeps_passAttested (i : Nat) (st : Stepping) (ti : Nat) (hh : (passAttested st ti).1 = true) :
    KeepsAt i st (passAttested st ti).2 := by
  obtain ⟨m, hm⟩ := grows_passAttested st ti
  refine ⟨m, hm, fun _ hK => ?_⟩
  have hF := passAttested_frameAt st ti
  have hv : (st.s.tasks.getD i default).wait = WaitVerifying →
      aTaskVerifies (passAttested st ti).2.s.tasks = true := fun hw =>
    verifies_passAttested st ti (hK.2 hw)
  by_cases hj : i = ti
  · subst hj
    by_cases hi : i < st.s.tasks.length
    · refine ⟨Or.inl (passAttested_held_wait hi hh), fun hw => ?_⟩
      rw [passAttested_held_wait hi hh] at hw
      exact absurd hw (by show WaitAttestation ≠ WaitVerifying; decide)
    · rw [getD_out_of_range hi] at hK hv
      rw [getD_out_of_range (by rw [hF.1]; exact hi)]
      exact ⟨hK.1, hv⟩
  · rcases hF.2.2 i hj with hd | ⟨-, hd⟩
    · exact ⟨by rw [hd]; exact hK.1, by rw [hd]; exact hv⟩
    · exact ⟨Or.inr (Or.inr (by rw [hd])), fun hw => by
        rw [hd] at hw
        exact absurd hw (by show ("" : String) ≠ WaitVerifying; decide)⟩

theorem keeps_end {i : Nat} {a b : Stepping} (h : Grows a b) (e : Effect) : KeepsAt i a (emit b e).2 := by
  obtain ⟨m, hm⟩ := h
  refine ⟨m ++ [{ e with id := b.s.lastEffect + 1 }], ?_, fun h0 => ?_⟩
  · show b.effects ++ [_] = _
    rw [hm, List.append_assoc]
  · simp at h0

theorem keeps_rejoinAttester (i : Nat) (st : Stepping) (ti : Nat) {c : Bool} :
    KeepsAt i st (rejoinAttester st ti c) := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact KeepsAt.refl i st
  split
  · rename_i hv
    refine ⟨[], by rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e] <;> simp, fun _ hK => ?_⟩
    have hvy : aTaskVerifies (waitVerifying st ti).s.tasks = true := by
      rw [waitVerifying_aTaskVerifies]; exact hv
    rcases waitVerifying_getD st ti i with e | ⟨-, -, -, e⟩
    · exact ⟨by rw [e]; exact hK.1, fun _ => hvy⟩
    · exact ⟨Or.inr (Or.inl (by rw [e])), fun _ => hvy⟩
  · split
    · exact keeps_end (((grows_mootOwed _ _ _).trans (grows_emit _ _)).trans
        ((grows_with_tasks _ _).trans (grows_rejoinedRound _ _ _ _))) _
    · exact keeps_end ((grows_mootOwed _ _ _).trans ((grows_with_tasks _ _).trans (grows_rejoinedRound _ _ _ _))) _

/-- A move on keeps task `i` kept: it emits an end effect, or is the pass of a task held at its gate
(`keeps_passAttested`). -/
theorem keeps_moveOn (i : Nat) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    KeepsAt i st (moveOn st ti c n w) := by
  have hg := grows_passAttested st ti
  have hk := keeps_passAttested i st ti
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st ti = p at hg hk
  obtain ⟨held, st1⟩ := p
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · exact keeps_end (hg.trans ((grows_mootOwed _ _ _).trans ((grows_forgetRunningAgent _ _).trans
        (Grows.trans (grows_with_tasks _ _) (grows_tellEnded _ _))))) _
    · exact keeps_end (hg.trans ((grows_mootOwed _ _ _).trans
        (Grows.trans (grows_with_tasks _ _) (grows_enter _ _ _ _ _ _)))) _
  · simp only [↓reduceIte]
    split
    · exact keeps_end hg _
    · exact hk rfl

/-- The sign-off's move (`acceptedMove`), marking from `a`'s effects on, keeps `KeepsAt`: it writes no task, and its
effects after `a`'s are as many as the move's. -/
theorem KeepsAt.acceptedMove {i : Nat} {a b : Stepping} (h : KeepsAt i a b) (p : Phase) (t : Task) :
    KeepsAt i a (Workflow.acceptedMove p t a.effects.length b) := by
  obtain ⟨m, hm, hk⟩ := h
  obtain ⟨m', em, hmu⟩ := acceptedMove_append (p := p) (t := t) hm (Nat.le_refl _)
  refine ⟨m', em, fun h0 hK => ?_⟩
  have hm0 : m = [] := by
    have := congrArg List.length hmu
    simp only [List.length_map, h0, List.length_nil] at this
    exact List.eq_nil_of_length_eq_zero this.symm
  rw [acceptedMove_s]
  exact hk hm0 hK

theorem KeepsAt.grows {i : Nat} {a b : Stepping} (h : KeepsAt i a b) : Grows a b := by
  obtain ⟨m, hm, -⟩ := h
  exact ⟨m, hm⟩

/-- One pass of the settle of the attestations only appends effects. -/
theorem pass_grows (st : Stepping) : Grows st (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact Grows.refl _
  · refine forIn_yields (Grows st) _ ?_ _ _ (keeps_finishAttested 0 st).grows
    intro _ x hx
    repeat' split
    all_goals first
      | exact ⟨_, rfl, hx⟩
      | exact ⟨_, rfl, hx.trans (waits_rejoinAttester 0 _ _).grows⟩
      | exact ⟨_, rfl, hx.trans (waits_moveOn 0 _ _ _ _ _).grows⟩
      | exact ⟨_, rfl, hx.trans ((waits_moveOn 0 _ _ _ _ _).acceptedMove _ _).grows⟩

/-- The owner's sign-off pass only appends effects: each of its moves is a move on, then the mark of the accepted
place. -/
theorem signOffs_grows (st : Stepping) : Grows st (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact Grows.refl _
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_yields (Grows st) _ ?_ _ _ (Grows.refl _)
    intro _ x hx
    split
    · exact ⟨_, rfl, hx⟩
    · exact ⟨_, rfl, hx.trans ((keeps_moveOn 0 _ _ _ _ _).acceptedMove _ _).grows⟩

/-- The settle of the attestations only appends effects: each round is the sign-off pass, then a pass. -/
theorem settle_grows (st : Stepping) : Grows st (settleAttestations st) :=
  SettleRepeat.settle_rel (fun _ => True) (fun _ _ => trivial) Grows Grows.refl (fun _ _ _ => Grows.trans)
    (fun x _ => (signOffs_grows x).trans (pass_grows _)) st trivial

/-- One attestation pass preserves a kept task if it emits nothing. Each action preserves the claim at the index it
actually writes, so the proof does not need to identify that index with the loop's position. -/
theorem pass_soFar (i : Nat) (st : Stepping) (hK : Kept (st.s.tasks.getD i default) st.s) :
    SoFar i st (settlePass st) := by
  have h00 : SoFar i st st := ⟨[], by simp, Or.inr hK⟩
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h00
  · refine forIn_yields (SoFar i st) _ ?_ _ _ (h00.step (keeps_finishAttested i st))
    intro _ x hx
    repeat' split
    all_goals first
      | exact ⟨_, rfl, hx⟩
      | exact ⟨_, rfl, hx.step (keeps_rejoinAttester i _ _)⟩
      | exact ⟨_, rfl, hx.step (keeps_moveOn i _ _ _ _ _)⟩
      | exact ⟨_, rfl, hx.step ((keeps_moveOn i _ _ _ _ _).acceptedMove _ _)⟩

/-- The owner's sign-off pass keeps a task waiting for its attestation, or makes it done, unless it emits: each move it
makes is a move on, then the mark of the accepted place, and ends a run. -/
theorem signOffs_soFar (i : Nat) (st : Stepping) (hK : Kept (st.s.tasks.getD i default) st.s) :
    SoFar i st (settleSignOffs st) := by
  have h00 : SoFar i st st := ⟨[], by simp, Or.inr hK⟩
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h00
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_yields (SoFar i st) _ ?_ _ _ h00
    intro _ x hx
    split
    · exact ⟨_, rfl, hx⟩
    · exact ⟨_, rfl, hx.step ((keeps_moveOn i _ _ _ _ _).acceptedMove _ _)⟩

/-- `SoFar` from `a` to `b`, then a step from `b` to `c` that grows and, from a kept task, keeps `SoFar`. -/
theorem SoFar.then {i : Nat} {a b c : Stepping} (h1 : SoFar i a b) (hg : Grows b c)
    (h2 : Kept (b.s.tasks.getD i default) b.s → SoFar i b c) : SoFar i a c := by
  obtain ⟨m1, e1, h1⟩ := h1
  rcases h1 with h1 | h1
  · obtain ⟨m2, e2⟩ := hg
    exact ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], Or.inl (by simp [h1])⟩
  · obtain ⟨m2, e2, h2⟩ := h2 h1
    refine ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], ?_⟩
    rcases h2 with h2 | h2
    · exact Or.inl (by simp [h2])
    · exact Or.inr h2

/-- A step `f` that only appends effects and keeps a task as `SoFar` says, from a stepping that kept it so, keeps it so
from the stepping before. -/
theorem SoFar.after {i : Nat} {st x : Stepping} (f : Stepping → Stepping) (hg : ∀ y, Grows y (f y))
    (hf : ∀ y, Kept (y.s.tasks.getD i default) y.s → SoFar i y (f y)) (hx : SoFar i st x) : SoFar i st (f x) :=
  hx.then (hg x) (hf x)

/-- The settle, its round (the sign-off pass, then the pass) repeated until a round changes nothing, keeps a task
waiting for its attestation, or makes it done, unless it emits: a round that emitted nothing kept it so, and the next
round starts from it so. Each pass of a round that emits nothing preserves a kept task, so the repeated settle does
too. -/
theorem settle_soFar (i : Nat) (st : Stepping) (hK : Kept (st.s.tasks.getD i default) st.s) :
    SoFar i st (settleAttestations st) :=
  SettleRepeat.settle_inv (SoFar i st)
    (fun x hx => (hx.after settleSignOffs signOffs_grows (signOffs_soFar i)).after settlePass pass_grows (pass_soFar i))
    st ⟨[], by simp, Or.inr hK⟩

/-- `SoFarWait` from `a` to `b`, then a step from `b` to `c` that grows and, from a kept wait, keeps `SoFarWait`. -/
theorem SoFarWait.then {i : Nat} {a b c : Stepping} (h1 : SoFarWait i a b) (hg : Grows b c)
    (h2 : KeptWait (b.s.tasks.getD i default) → SoFarWait i b c) : SoFarWait i a c := by
  obtain ⟨m1, e1, h1⟩ := h1
  rcases h1 with h1 | h1
  · obtain ⟨m2, e2⟩ := hg
    exact ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], Or.inl (by simp [h1])⟩
  · obtain ⟨m2, e2, h2⟩ := h2 h1
    refine ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], ?_⟩
    rcases h2 with h2 | h2
    · exact Or.inl (by simp [h2])
    · exact Or.inr h2

/-- The owner's sign-off pass keeps a kept task's wait unless it emits: each move it makes is a move on, then the mark
of the accepted place. -/
theorem signOffs_soFarWait (i : Nat) (st : Stepping) (hK : KeptWait (st.s.tasks.getD i default)) :
    SoFarWait i st (settleSignOffs st) := by
  have h00 : SoFarWait i st st := ⟨[], by simp, Or.inr hK⟩
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h00
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_yields (SoFarWait i st) _ ?_ _ _ h00
    intro _ x hx
    split
    · exact ⟨_, rfl, hx⟩
    · exact ⟨_, rfl, hx.step ((waits_moveOn i _ _ _ _ _).acceptedMove _ _)⟩

/-- The repeated attestation settle preserves the wait shape unless it emits. Use `settle_soFar` when a verifier
for an existing verifying wait is supplied and must be preserved. -/
theorem settle_soFarWait (i : Nat) (st : Stepping) (hK : KeptWait (st.s.tasks.getD i default)) :
    SoFarWait i st (settleAttestations st) :=
  SettleRepeat.settle_inv (SoFarWait i st)
    (fun x hx => (hx.then (signOffs_grows x) (fun h => signOffs_soFarWait i x h)).then (pass_grows _)
      (fun h => pass_soFarWait i _ h)) st ⟨[], by simp, Or.inr hK⟩

theorem passRecorded_line (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.line = (st.s.tasks.getD ti default).line := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- doc.go "To record a pass" (lines 562-566): the stepping `st` with the pass of the task at `ti` recorded, its
JoinedHead and PassedHead (`passRecorded`); the merge's gate is read on it. -/
def recordedAt (st : Stepping) (ti : Nat) : Stepping :=
  { st with s.tasks := putTask st.s.tasks ti (passRecorded st ti).1 }

/-- doc.go lines 562-569, the merge's gate is shut on the pass of the task at `ti`: on an attesting plan, where its line
merges and its place is its last step (`SettleAttest.GateRead`), the gate is read on the stepping with the pass
recorded, and it does not open (`SettleAttest.GateOpensAt`: before it is read, each task whose attestation is complete
is made done; it opens where each other task is done and the task's attestation is complete). -/
def GateShut (st : Stepping) (ti : Nat) : Prop :=
  st.s.attests = true ∧ SettleAttest.GateRead (st.s.tasks.getD ti default) ∧
    ¬ SettleAttest.GateOpensAt (recordedAt st ti) ti

instance (st : Stepping) (ti : Nat) : Decidable (GateShut st ti) := by unfold GateShut; infer_instance

/-- The copy's `passAttested` holds the pass exactly where the gate is shut (`SettleAttest.gate_iff` reads the copy's
`mergeAttested`). -/
theorem gateShut_iff (st : Stepping) (ti : Nat) : GateShut st ti ↔ (passAttested st ti).1 = true := by
  rw [passAttested_eq, recordThen_eq]
  have hat := passRecorded_at st ti
  have hline := passRecorded_line st ti
  have hm : merges (passRecorded st ti).1 = merges (st.s.tasks.getD ti default) := by
    unfold merges; rw [hline]
  unfold GateShut SettleAttest.GateRead recordedAt lastStepOf passGate
  generalize (passRecorded st ti).2 = ch
  simp only [Id.run, hat, hline, hm]
  rw [← SettleAttest.gate_iff]
  split
  · rename_i hg
    simp only [Bool.and_eq_true, decide_eq_true_eq, Bool.not_eq_true'] at hg
    obtain ⟨⟨⟨ha, hmg⟩, hs1, hs2⟩, hlt⟩ := hg
    split
    · rename_i hma
      simp only [Bool.not_eq_true'] at hma
      exact ⟨fun _ => rfl, fun _ => ⟨ha, ⟨hmg, hs1, hs2, hlt⟩, by rw [hma]; decide⟩⟩
    · rename_i hma
      simp only [Bool.not_eq_true', Bool.not_eq_false] at hma
      constructor
      · rintro ⟨-, -, h⟩
        exact absurd hma h
      · intro h
        revert h
        split <;> simp
  · rename_i hg
    simp only [Bool.and_eq_true, decide_eq_true_eq, Bool.not_eq_true', not_and] at hg
    constructor
    · rintro ⟨ha, ⟨hmg, hs1, hs2, hlt⟩, -⟩
      exact absurd hlt (hg ⟨⟨ha, hmg⟩, hs1, hs2⟩)
    · split <;> simp

/-- The merge gate holds a pass only after its implementation completion, if any, may move.
`stepTaken` is the snapshot from which the pass would move. -/
def GateHolds (s : State) (t : Core.Time) (r : Report) : Prop :=
  (reportImplements s r = true → appliesImplementation s.pullRequest = true ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit)) ∧
  GateShut (stepTaken s t r) (Case.index s r)

instance (s : State) (t : Core.Time) (r : Report) : Decidable (GateHolds s t r) := by
  unfold GateHolds; infer_instance

/-- `GateHolds` as the copy reads it: its `passAttested` holds the pass. -/
theorem gateHolds_copy {s : State} {t : Core.Time} {r : Report} :
    GateHolds s t r ↔
      (reportImplements s r = true → appliesImplementation s.pullRequest = true ∧
        ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit)) ∧
      (passAttested (stepTaken s t r) (Case.index s r)).1 = true := by
  unfold GateHolds
  rw [gateShut_iff]

theorem ids_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) : b.map (·.id) = a.map (·.id) := by
  have := congrArg (List.map (fun p : String × Int64 × String × String × Int64 => p.1)) h
  simpa only [List.map_map, Function.comp_def] using this

theorem nodup_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) (hN : (a.map (·.id)).Nodup) :
    (b.map (·.id)).Nodup := by
  have := congrArg (List.map (fun p : String × Int64 × String × String × Int64 => p.1)) h
  simp only [List.map_map, Function.comp_def] at this
  rw [this]; exact hN

/-- The clause's kept task, read of the state `out` a step leaves and the state `s` it read: its wait is for its
attestation, for a verifying that holds it, or it is done (`KeptWait`); and where `s`'s task ids are distinct, as
every state the daemon loads keeps them (`Rows.Contract`, the store's unique index on the task id), a wait for a
verifying names a task of `out` that verifies.

The clause states distinct IDs in its conclusion rather than assuming them. `settle_soFar` proves that a kept task
retains its verifying witness even without that condition. The settle's separate movement frame requires distinct
IDs because `taskIndex` finds the first task with a given ID (`SettleFrame.settle_moves_false_dup`).
The copy records a wait for a verifying only while one verifies (`waitVerifying`), and the release of the
next `Settle` ends that wait once none does (`releaseVerifying`), so a wait that outlives its verifying is the stall
this clause rules out (LEGION's rule and ruling (a)). -/
def KeptFrom (s : State) (t : Task) (out : State) : Prop :=
  KeptWait t ∧ ((s.tasks.map (·.id)).Nodup → t.wait = WaitVerifying → aTaskVerifies out.tasks = true)

instance (s : State) (t : Task) (out : State) : Decidable (KeptFrom s t out) := by
  unfold KeptFrom KeptWait
  infer_instance

/-- The settle leaves a task waiting for its attestation kept, unless it emits. The proof preserves a verifier
without needing distinct task ids; `KeptFrom` exposes that fact under the report clause's distinct-id condition. -/
theorem settle_keptFrom (s : State) (i : Nat) (st : Stepping)
    (hW : (st.s.tasks.getD i default).wait = WaitAttestation) :
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧
      (m ≠ [] ∨ KeptFrom s ((settleAttestations st).s.tasks.getD i default) (settleAttestations st).s) := by
  obtain ⟨m, hm, hk⟩ := settle_soFar i st
    ⟨Or.inl hW, fun hvw => absurd (hW.symm.trans hvw) (by decide)⟩
  refine ⟨m, hm, ?_⟩
  rcases hk with hne | hk
  · exact Or.inl hne
  · exact Or.inr ⟨hk.1, fun _ => hk.2⟩

/-- A held pass keeps the task at its place, waits for attestation, and ends the reporting run
unless it was already waiting. -/
def heldPassEnd (s : State) (t : Core.Time) (r : Report) : List Effect :=
  if (Case.task s r).wait == WaitAttestation then []
  else [endStepOf { worked s t r with result := ResultPassed }]

/-- Before settlement, the held pass keeps task places and records the gate's effects, the moots of the starts its
attestation wait withdraws (`WithdrawsAt` at the task's place, LEGION 2026-12-16 17:05Z), and the run end. -/
def GateHoldOutcomeWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ st : Stepping, S st out ∧ HeldTaken s t r st.s ∧
    st.s.movedAt = t ∧ st.s.runs = s.runs ∧
    st.s.tasks.map (·.«at») = s.tasks.map (·.«at») ∧
    (st.s.tasks.getD (Case.index s r) default).wait = WaitAttestation ∧
    (∃ l moots ended, st.effects = closes s r ++ l ++ moots ++ ended ∧
      (∀ f ∈ l, f.kind = EffectTell ∨ f.kind = EffectReadInputs) ∧
      WithdrawsAt (Case.task s r) (owedLeft s r) st.s.owed moots ∧ Same ended (heldPassEnd s t r)) ∧
    ∃ m, out.2 = st.effects ++ m ∧
      (m ≠ [] ∨ KeptFrom s (out.1.tasks.getD (Case.index s r) default) out.1)

/-- `GateHoldOutcomeWith` with the copy's settle (`Settles`). -/
abbrev GateHoldOutcome := GateHoldOutcomeWith Settles

section
variable {s : State} {t : Core.Time} {r : Report}

theorem moveOn_held {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : (passAttested st ti).1 = true) :
    moveOn st ti c n w =
      if (st.s.tasks.getD ti default).wait == WaitAttestation then (passAttested st ti).2
      else (emit (passAttested st ti).2
        { (default : Effect) with kind := EffectEndStep, step := workedEnd w }).2 := by
  unfold moveOn
  generalize passAttested st ti = p at h ⊢
  obtain ⟨b, st'⟩ := p
  cases b <;> simp_all only [Bool.false_eq_true, ↓reduceIte]
  cases (st.s.tasks.getD ti default).wait == WaitAttestation <;> simp [workedEnd]

theorem stepTaken_attests (hc : Case.current s r = true) (ha : s.attests = true) :
    (stepTaken s t r).s.runs = s.runs ∧ (stepTaken s t r).s.owed = owedLeft s r ∧
    (stepTaken s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (stepTaken s t r).s.movedAt = t ∧ (stepTaken s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (stepTaken s t r).s.tasks := by
  obtain ⟨k1, k2, k3, k4, k5, k6⟩ := keepAttestations_frame (taken1 s t r) (Case.index s r) r (keptOf s r)
  unfold stepTaken
  rw [takenSt_attests hc ha]
  split
  · exact ⟨k2, k3, k4, k5, k6, k1⟩
  · exact ⟨k2, k3, k4, k5, k6, k1⟩

theorem map_at_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) : b.map (·.«at») = a.map (·.«at») := by
  have := congrArg (List.map (fun p : String × Int64 × String × String × Int64 => p.2.1)) h
  simpa only [List.map_map, Function.comp_def] using this

/-- Group 4: on an attesting plan, a valid pass at a test or step that the merge's gate holds. -/
theorem clause_gate (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hT : Case.stands s r = Testing ∨ Case.stands s r = StepPhase) (hp : r.verdict = VerdictPass)
    (hg : GateHolds s t r) : GateHoldOutcome s t r (report s t r) := by
  obtain ⟨hmay, hg⟩ := gateHolds_copy.mp hg
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h⟩ hnl
  have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
    rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
  have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
    rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
  have hret : (Case.stands s r == Retro) = false := by
    rcases hT with h | h <;> rw [stands_beq h] <;> decide
  obtain ⟨s1, s2, s3, s4, s5, s6⟩ := stepTaken_attests (t := t) hc ha
  obtain ⟨hlt, -⟩ := hv.found
  have hlen : Case.index s r < (stepTaken s t r).s.tasks.length := by
    have := congrArg List.length (map_at_of_noTaskMoves s6)
    simp only [List.length_map] at this
    rw [this]; exact hlt
  obtain ⟨M, hF, hP, hlM, hidM, hatM⟩ := passAttested_held hlen hg
  have hW := passAttested_held_wait hlen hg
  have hwait := getD_wait_of_noTaskMoves s6 (Case.index s r)
<<<<<<< HEAD
  have hr : Case.rerun s r = false := by rcases hT with h | h <;> exact rerun_of_stands h (by decide)
  have hnv : (Case.stands s r == Reviewing) = false := by rcases hT with h | h <;> rw [stands_beq h] <;> decide
  rw [report_afterTaken hv.1, afterTaken_testing hc hl hr hnv hpl hi ht]
  have hpass : (r.verdict == VerdictPass) = true := by rw [hp]; rfl
  simp only [hpass, ↓reduceIte, moveOn_held hg, workedEnd_worked, hwait, readStep, rateStep, hnv, hret, Bool.false_and,
    Bool.false_eq_true]
||||||| merged common ancestors
  rw [report_afterTaken hv.1, afterTaken_testing hc hl hpl hi ht]
  have hpass : (r.verdict == VerdictPass) = true := by rw [hp]; rfl
  simp only [hpass, ↓reduceIte, moveOn_held hg, workedEnd_worked, hwait, readStep, rateStep, hdr, hret, Bool.false_and,
    Bool.false_eq_true]
=======
  have hmove : afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn (stepTaken s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := by
    by_cases hi : reportImplements s r = true
    · obtain ⟨hm, hn⟩ := hmay hi
      have hnone : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) =
          false := by simpa [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] using hn
      rw [afterTaken_implementing hc hl hpl hi]
      simp only [hm, hnone, Bool.false_eq_true, ↓reduceIte, stepTaken, reviewsReportStep, hi, Bool.not_true,
        Bool.and_false]
    · rw [afterTaken_testing hc hl hpl (Bool.eq_false_iff.mpr hi) ht]
      simp only [hp, beq_self_eq_true, ↓reduceIte]
  rw [report_afterTaken hv.1, hmove]
  simp only [moveOn_held hg, workedEnd_worked, hwait, readStep, rateStep, hdr, hret, Bool.false_and,
    Bool.false_eq_true, ↓reduceIte]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  obtain ⟨f1, f2, f3, f4, f5, l, hl1, hall⟩ := hF
  obtain ⟨moots, hme, hwd, ⟨tasks, ra, L, O, hs⟩, htk, -⟩ := waitAttestation_withdraws M (Case.index s r)
  have hmov : (passAttested (stepTaken s t r) (Case.index s r)).2.s.movedAt = t := by
    rw [hP, hs]; exact f4.trans s4
  have hruns : (passAttested (stepTaken s t r) (Case.index s r)).2.s.runs = s.runs := by
    rw [hP, hs]; exact f1.trans s1
  have hats : (passAttested (stepTaken s t r) (Case.index s r)).2.s.tasks.map (·.«at») = s.tasks.map (·.«at») := by
    rw [hP, htk]
    exact (map_at_set (show ({ M.s.tasks.getD (Case.index s r) default with wait := WaitAttestation } : Task).«at» =
      (M.s.tasks.getD (Case.index s r) default).«at» from rfl)).trans (f5.trans (map_at_of_noTaskMoves s6))
  have heff : (passAttested (stepTaken s t r) (Case.index s r)).2.effects = closes s r ++ l ++ moots := by
    rw [hP, hme, hl1, s5]
  have hwd' : WithdrawsAt (Case.task s r) (owedLeft s r) (passAttested (stepTaken s t r) (Case.index s r)).2.s.owed
      moots := by
    rw [hP, ← s2, ← f2]
    exact hwd.congr ((getD_id_of_noTaskMoves s6 _).symm.trans hidM.symm)
      ((getD_at_of_noTaskMoves0 s6 _).symm.trans hatM.symm)
  by_cases hw : ((Case.task s r).wait == WaitAttestation) = true
  · simp only [hw, ↓reduceIte]
    refine ⟨_, rfl, HeldTaken.of_frame (stepTaken_attestTaken hc ha) (passAttested_heldFrame hg), hmov,
      hruns, hats, hW, ⟨l, moots, [], by rw [heff, List.append_nil], hall, hwd', ?_⟩,
      settle_keptFrom s _ _ hW⟩
    unfold heldPassEnd
    rw [hw]
    rfl
  · simp only [hw, Bool.false_eq_true, ↓reduceIte]
    let q := (passAttested (stepTaken s t r) (Case.index s r)).2
    let endE := endStepOf { worked s t r with result := ResultPassed }
    have hW' : ((emit q endE).2.s.tasks.getD (Case.index s r) default).wait = WaitAttestation := hW
    refine ⟨_, rfl, by rw [emit_eq]; exact (HeldTaken.of_frame (stepTaken_attestTaken hc ha)
        (passAttested_heldFrame hg)).last _, by rw [emit_eq]; exact hmov, by rw [emit_eq]; exact hruns,
      by rw [emit_eq]; exact hats, hW',
      ⟨l, moots, [{ endE with id := q.s.lastEffect + 1 }], ?_, hall, by rw [emit_eq]; exact hwd', ?_⟩,
      settle_keptFrom s _ _ hW'⟩
    · simp [emit_eq, q, heff, endE, endStepOf, List.append_assoc]
    · have hw' : ((Case.task s r).wait == WaitAttestation) = false := by simpa using hw
      unfold heldPassEnd
      rw [hw']
      rfl

end



/-! ## The allocator: each new effect's id one past the last -/

/-- `effs` are numbered one after another from `L + 1`, and `L'` is the last number given. -/
def chainOk : Core.EffectID → List Effect → Core.EffectID → Bool
  | L, [], L' => L' == L
  | L, f :: fs, L' => f.id == L + 1 && chainOk (L + 1) fs L'

theorem chainOk_append : ∀ (L : Core.EffectID) (a : List Effect) (L1 : Core.EffectID) (b : List Effect)
    (L2 : Core.EffectID), chainOk L a L1 = true → chainOk L1 b L2 = true → chainOk L (a ++ b) L2 = true
  | L, [], L1, b, L2, h1, h2 => by
    simp only [chainOk, beq_iff_eq] at h1
    subst h1
    exact h2
  | L, f :: fs, L1, b, L2, h1, h2 => by
    simp only [chainOk, List.cons_append, Bool.and_eq_true, beq_iff_eq] at h1 ⊢
    exact ⟨h1.1, chainOk_append (L + 1) fs L1 b L2 h1.2 h2⟩

theorem chainOk_ids : ∀ (L : Core.EffectID) (a b : List Effect) (L' : Core.EffectID), a.map (·.id) = b.map (·.id) →
    chainOk L a L' = chainOk L b L'
  | L, [], [], L', _ => rfl
  | L, f :: fs, g :: gs, L', h => by
    simp only [List.map_cons, List.cons.injEq] at h
    simp only [chainOk, h.1, chainOk_ids (L + 1) fs gs L' h.2]
  | _, [], _ :: _, _, h => by simp at h
  | _, _ :: _, [], _, h => by simp at h

/-- The stepping's effects are numbered from `L + 1` on, and its allocator holds the last number given. -/
def Al (L : Core.EffectID) (st : Stepping) : Prop := chainOk L st.effects st.s.lastEffect = true

def AlP (L : Core.EffectID) (p : Bool × Stepping) : Prop := Al L p.2

def AlStep (L : Core.EffectID) : ForInStep Stepping → Prop
  | .yield y => Al L y
  | .done y => Al L y

def AlStepM (L : Core.EffectID) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Al L z.1
  | .done z => Al L z.1

def OptAl (L : Core.EffectID) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → AlP L r

def OptAlStep (L : Core.EffectID) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptAl L z.1
  | .done z => OptAl L z.1

variable {L : Core.EffectID}

theorem al_init (s : State) (t : Core.Time) : Al s.lastEffect { s, effects := [], «at» := t } := by
  simp [Al, chainOk]

theorem al_emit {st : Stepping} {f : Effect} (h : Al L st) : Al L (emit st f).2 := by
  unfold Al at h ⊢
  show chainOk L (st.effects ++ [{ f with id := st.s.lastEffect + 1 }]) (st.s.lastEffect + 1) = true
  exact chainOk_append _ _ _ _ _ h (by simp [chainOk])

theorem al_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Al L a) (hb : Al L b) : Al L (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem al_update {x : Stepping} {tree : String} {generation : Int64}
    {lingers mergerOwed : Bool} {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation}
    {told : List Told} {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {applied : List Applied} {owed : List Owed}
    {outOfWorkflow : Bool} {issue owner ownArchitect : String} {childrenWait : ChildrenWait}
    {childrenWaitedAt : Core.Time} {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant}
    {openRuns : List OpenRun} {treeWaits mergeCannotLand awaitingPerson : Bool} {ownState : String}
    {openStep : StepEntry} {lostWorkers : List LostWorker} {attestationRun : Run}
    {at' : Core.Time} (h : Al L x) :
    Al L ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, x.s.lastEffect, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand, awaitingPerson, ownState,
      openStep, lostWorkers, attestationRun⟩,
      x.effects, at'⟩ :=
  h

theorem al_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Al L m) (hk : ∀ y, Al L y → Al L (k y)) :
    Al L (m >>= k) := hk _ hm

theorem alP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Al L m)
    (hk : ∀ y, Al L y → AlP L (k y)) : AlP L (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem al_pure {x : Stepping} (h : Al L x) : Al L (pure x : Id Stepping) := h

theorem al_run {x : Id Stepping} (h : Al L x) : Al L (Id.run x) := h

theorem alP_run {x : Id (Bool × Stepping)} (h : AlP L x) : AlP L (Id.run x) := h

theorem alP_pure {b : Bool} {x : Stepping} (h : Al L x) : AlP L (pure (b, x) : Id (Bool × Stepping)) := h

theorem alP_mk {b : Bool} {x : Stepping} (h : Al L x) : AlP L (b, x) := h

theorem alP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : AlP L a) (hb : AlP L b) :
    AlP L (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem al_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Al L init) (hf : ∀ a ∈ l, ∀ y, Al L y → AlStep L (f a y)) : Al L (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem al_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Al L init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Al L y.1 → AlStepM L (f a y)) : Al L (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem al_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Al L (Id.run m).1)
    (hk : ∀ y : Stepping × β, Al L y.1 → Al L (k y)) : Al L (m >>= k : Id Stepping) := hk _ hm

theorem alStepM_yield {β : Type} {a : Stepping} {b : β} (h : Al L a) :
    AlStepM L (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem alStepM_done {β : Type} {a : Stepping} {b : β} (h : Al L a) :
    AlStepM L (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem alStepM_yield_var {β : Type} {y : Stepping × β} (h : Al L y.1) : AlStepM L (pure (ForInStep.yield y) : Id _) := h

theorem alStepM_done_var {β : Type} {y : Stepping × β} (h : Al L y.1) : AlStepM L (pure (ForInStep.done y) : Id _) := h

theorem alStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Al L m)
    (hk : ∀ y, Al L y → AlStep L (k y)) : AlStep L (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem alStep_yield {y : Stepping} (h : Al L y) : AlStep L (pure (ForInStep.yield y) : Id _) := h

theorem alStep_done {y : Stepping} (h : Al L y) : AlStep L (pure (ForInStep.done y) : Id _) := h

theorem alStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : AlStep L a) (hb : AlStep L b) :
    AlStep L (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optAl_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptAl L init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAl L y.1 → OptAlStep L (f a y)) :
    OptAl L (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem alP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)} {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptAl L (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptAl L y.1 → AlP L (k y)) :
    AlP L (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optAlStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Al L x) :
    OptAlStep L (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optAlStep_yield_none {β : Type} {c : β} : OptAlStep L (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optAlStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptAl L o) :
    OptAlStep L (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optAl_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAl L o) (hr : o = some r) :
    AlP L (pure r : Id (Bool × Stepping)) := h r hr

theorem optAl_none : OptAl L none := by
  intro r hr
  cases hr

theorem al_emit' {st : Stepping} {f : Effect} (h : Al L st) : Al L (emit st f).2 := al_emit h

theorem al_oweFailedFrom {x : Stepping} {«from» : Nat} {id : String} {why : FailedInput} (h : Al L x) :
    Al L { x with effects := oweFailedFrom x.effects «from» id why } := by
  have hm := oweFailedFrom_strip x.effects «from» id why
  have hi : (oweFailedFrom x.effects «from» id why).map (·.id) = x.effects.map (·.id) := by
    have := congrArg (List.map (·.id)) hm
    simpa [List.map_map, Function.comp_def, strip] using this
  unfold Al at h ⊢
  rw [chainOk_ids _ _ _ _ hi]
  exact h

/-- The sign-off's move (`acceptedMove`) keeps every effect's id and the allocator. -/
theorem Al.acceptedMove {x : Stepping} {p : Phase} {t : Task} {n : Nat} (h : Al L x) :
    Al L (acceptedMove p t n x) := by
  have hi := acceptedMove_map (·.id) (fun _ => rfl) p t n x
  unfold Al at h ⊢
  rw [chainOk_ids _ _ _ _ hi, acceptedMove_s]
  exact h

open Lean Elab Tactic Meta in
/-- One step of `Al`, `AlP` or `AlStep` by the head of the term the goal names. -/
elab "al_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "al_step: expected an applied allocator predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptAl then
    evalTactic (← `(tactic| first | exact optAl_none | apply optAl_forIn))
    return
  if pred == some ``Workflow.AlStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply alStepM_done_var; assumption | apply alStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply alStepM_yield_var; assumption | apply alStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptAlStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optAlStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optAlStep_yield_none | apply optAlStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.Al then `(tactic| first | apply al_ite | split)
      else if pred == some ``Workflow.AlP then `(tactic| first | apply alP_ite | split)
      else if pred == some ``Workflow.AlStep then `(tactic| first | apply alStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.AlP then `(tactic| first | apply alP_bind | apply alP_bind_early)
        else if pred == some ``Workflow.AlStep then `(tactic| apply alStep_bind)
        else `(tactic| first | apply al_bind | apply al_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply al_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply al_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.AlP then `(tactic| apply alP_run) else `(tactic| apply al_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.AlStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply alStep_yield)
          | _ => `(tactic| apply alStep_done)
        else if pred == some ``Workflow.AlP then
          if x.appArg!.isFVar then `(tactic| (apply optAl_some <;> assumption)) else `(tactic| apply alP_pure)
        else `(tactic| apply al_pure)
      else if c == ``Prod.mk then `(tactic| apply alP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply al_emit')
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.Al c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "al_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| first | apply al_update | apply al_oweFailedFrom)
      else do
        let lemma := mkIdent (Name.str `Workflow.Al c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "al_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

theorem Al.tellEnded {st : Stepping} {n : Notice} (h : Al L st) : Al L (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact al_emit h
  · exact h

theorem Al.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Al L st) : Al L (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' al_step

theorem Al.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Al L st) :
    Al L (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' al_step

theorem Al.forgetRunningAgent {st : Stepping} {task : String} (h : Al L st) : Al L (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Al.clearSignOff {st : Stepping} {t : Task} (h : Al L st) : Al L (clearSignOff st t) := by
  rw [clearSignOff_s]
  exact h

theorem Al.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Al L st) :
    Al L (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Al.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Al L st) :
    Al L (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]
  exact h

theorem Al.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Al L st) :
    Al L (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Al.removeAgentWait {st : Stepping} {i : Nat} (h : Al L st) : Al L (removeAgentWait st i) := h

theorem Al.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Al L st) :
    Al L (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait
  exact al_emit h

theorem Al.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Al L st) :
    Al L (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' al_step

theorem Al.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Al L st) :
    Al L (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' al_step

theorem Al.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Al L st) :
    Al L (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' al_step

theorem Al.spend {st : Stepping} {r : Report} (h : Al L st) : Al L (spend st r) := h

theorem Al.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : Row} {pr : PullRequest} (h : Al L st) :
    Al L (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' al_step

theorem Al.tellInputHead {st : Stepping} {input source verdict head : String} (h : Al L st) :
    Al L (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' al_step

theorem Al.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Al L st) :
    Al L (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' al_step

theorem Al.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Al L st) :
    Al L (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' al_step

theorem Al.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Al L st) :
    Al L (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' al_step

theorem Al.waitAttestation {st : Stepping} {ti : Nat} (h : Al L st) : Al L (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' al_step

theorem Al.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Al L st) :
    Al L (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' al_step

theorem Al.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Al L st) :
    Al L (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' al_step

theorem Al.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} (h : Al L st) : Al L (awaitChildren st ti t mb c n reason) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' al_step

theorem Al.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : Al L st) : Al L (holdsStart st t mb c n reason).2 := by
  show AlP L _
  ok_unfold [Workflow.holdsStart]
  repeat' al_step

theorem Al.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Al L st) :
    Al L (tellStuckMergeState st t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' al_step

theorem Al.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : Al L st) : Al L (tellReviewerOnce st t row other kind prompt words) := by
  by_cases hp : prompt = true
  all_goals ok_unfold [Workflow.tellReviewerOnce, hp, eq_self_iff_true]
  all_goals repeat' al_step

theorem Al.tellClarification {st : Stepping} {t : Task} {row : Row} {inputs : List String} (h : Al L st) :
    Al L (tellClarification st t row inputs) := by
  ok_unfold [Workflow.tellClarification]
  repeat' al_step

theorem Al.openRound {st : Stepping} {ti : Nat} (h : Al L st) : Al L (openRound st ti) := by
  ok_unfold [Workflow.openRound]
  repeat' al_step

theorem Al.stuckRound {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Al L st) :
    Al L (stuckRound st t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' al_step

theorem Al.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : Al L st) :
    Al L (tellRejection st t row other by_) := by
  unfold Workflow.tellRejection
  split
  · split
    · split
      · exact Al.tellClarification h
      · exact h
    · exact Al.tellReviewerOnce h
  · exact h

theorem Al.roundOpens {st : Stepping} {ti : Nat} {by_ : String} (h : Al L st) :
    Al L (roundOpens st ti by_) := by
  unfold Workflow.roundOpens
  split
  · exact Al.openRound h
  · exact h

theorem Al.clearReruns {st : Stepping} {ti : Nat} (h : Al L st) : Al L (clearReruns st ti) := h

theorem Al.clearRound {st : Stepping} {ti : Nat} (h : Al L st) : Al L (clearRound st ti).2 := by
  rw [clearRound_state]
  exact h

theorem Al.endRound {st : Stepping} {ti : Nat} (h : Al L st) : Al L (endRound st ti) := by
  ok_unfold [Workflow.endRound]
  repeat' al_step

theorem Al.tellMerger {st : Stepping} {ti : Nat} (h : Al L st) : Al L (tellMerger st ti) := by
  ok_unfold [Workflow.tellMerger]
  repeat' al_step

theorem Al.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Al L st) :
    Al L (approveAttestation st t row).2 := by
  show AlP L _
  ok_unfold [Workflow.approveAttestation]
  repeat' al_step

theorem Al.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Al L st) :
    Al L (rejectedAttestation st t row).2 := by
  show AlP L _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' al_step

theorem Al.finishPass {st : Stepping} (h : Al L st) : Al L (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' al_step

theorem Al.finishRounds {st : Stepping} : ∀ {n : Nat}, Al L st → Al L (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Al.finishPass h
    · exact Al.finishRounds (Al.finishPass h)

theorem Al.finishAttested {st : Stepping} (h : Al L st) : Al L (finishAttested st) := Al.finishRounds h

theorem Al.mergeAttested {st : Stepping} {ti : Nat} (h : Al L st) : Al L (mergeAttested st ti).2 := by
  show AlP L _
  ok_unfold [Workflow.mergeAttested]
  repeat' al_step

theorem Al.passAttested {st : Stepping} {ti : Nat} (h : Al L st) : Al L (passAttested st ti).2 := by
  show AlP L _
  ok_unfold [Workflow.passAttested]
  repeat' al_step

theorem Al.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Al L st) :
    Al L (clearRejoinedRound st t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame st t place step
  rw [hr]; exact h

theorem Al.waitVerifying {st : Stepping} {ti : Nat} (h : Al L st) : Al L (waitVerifying st ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' al_step

theorem Al.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : Al L st) : Al L (rejoinAttester st ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' al_step


theorem Al.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Al L st) : Al L (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' al_step

theorem Al.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Al L st) :
    Al L (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
  ok_unfold [Workflow.enterReady]
  repeat' al_step

theorem Al.holdRerun {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Al L st) :
    Al L (holdRerun st view step claim reason) := by
  ok_unfold [Workflow.holdRerun]
  repeat' al_step

theorem Al.rerunStart {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Al L st) :
    Al L (rerunStart st view step claim reason) := by
  unfold Workflow.rerunStart
  split
  · exact Al.holdRerun h
  · exact Al.enterReady h

theorem Al.oweRerun {st : Stepping} {ti : Nat} {why : String} (h : Al L st) : Al L (oweRerun st ti why) := by
  ok_unfold [Workflow.oweRerun]
  repeat' al_step

theorem Al.afterEntry {st : Stepping} {t : Task} {step : LineStep} (h : Al L st) : Al L (afterEntry st t step) := by
  unfold Workflow.afterEntry
  split
  · exact Al.tellMerger (Al.oweRerun h)
  · exact h

theorem Al.rerunPassed {st : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : Al L st) :
    Al L (rerunPassed st ti place w) := by
  rw [Rows.rerunPassed_eq]
  split
  · exact h
  · have hE : Al L (Rows.rerunEnded st ti w) := al_emit (Al.forgetRunningAgent (by exact h))
    split
    · exact Al.takeMerge hE
    · exact Al.tellMerger (Al.oweRerun hE)

theorem Al.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Al L st) : Al L (enter st t mb c reason n) := by
  ok_unfold [Workflow.enter]
  repeat' al_step

theorem Al.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Al L st) :
    Al L (moveOn st ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' al_step

theorem Al.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Al L st) : Al L (leftFrom st t d) := by
  ok_unfold [Workflow.leftFrom]
  repeat' al_step

theorem Al.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Al L st) : Al L (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  repeat' al_step

theorem Al.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Al L st) : Al L (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' al_step

/-- The hold of the inputs while a task verifies holds one task at a time (`waitVerifying`). -/
theorem Al.holdInputs {st : Stepping} {ids : List String} (h : Al L st) : Al L (Workflow.holdInputs st ids) := by
  induction ids generalizing st with
  | nil => exact h
  | cons id ids ih =>
    unfold Workflow.holdInputs
    exact ih (by split <;> first | exact h | exact Al.waitVerifying h)

theorem Al.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Al L st) :
    Al L (returnAttested st ti c).2 := by
  show AlP L _
  ok_unfold [Workflow.returnAttested]
  repeat' al_step

theorem Al.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Al L st) : Al L (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' al_step

theorem Al.settleRound {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Al L st) : Al L (settleRound st ti row by_ at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' al_step

theorem Al.settlePass {st : Stepping} (h : Al L st) : Al L (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' al_step

/-- The owner's sign-off pass keeps `Al`: each of its moves is a move on, then the mark of the accepted place. -/
theorem Al.settleSignOffs {st : Stepping} (h : Al L st) : Al L (settleSignOffs st) :=
  SignOffRest.settleSignOffs_of (Al L) (fun _ _ _ _ _ _ _ _ hK => Al.acceptedMove (Al.moveOn hK)) st h

theorem Al.settleAttestations {st : Stepping} (h : Al L st) : Al L (settleAttestations st) :=
  SettleRepeat.settle_inv (Al L) (fun _ hx => Al.settlePass (Al.settleSignOffs hx)) st h

/-! ## Every report's effects numbered from the allocator on -/

/-- The step's effects are numbered one after another from `s.lastEffect + 1`, and its allocator holds the last
number given. Arithmetic wraps; this does not assert freshness against earlier live effects. -/
def Numbered (s : State) (out : State × List Effect) : Prop := chainOk s.lastEffect out.2 out.1.lastEffect = true

instance (s : State) (out : State × List Effect) : Decidable (Numbered s out) := by
  unfold Numbered; infer_instance

theorem numbered_refuse {s : State} {st : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : Al s.lastEffect st) : Numbered s (refuse st status code w unspent) := al_emit h

theorem al_takenWith {s : State} {t : Core.Time} {r : Report} {row : Row} : Al s.lastEffect (takenWith s t r row) := by
  unfold takenWith
  apply Al.closeOwed
  simp [Al, chainOk]

theorem Reach.al {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Al s.lastEffect st := by
  induction h with
  | base row h => subst h; exact al_takenWith
  | keep _ _ _ ih => exact Al.keepAttestations ih
  | merger _ _ ih => exact Al.mergerCompleted ih
  | plain f _ _ ih => exact al_emit ih
  | rows _ _ ih => exact ih
  | moveOn _ _ _ _ _ ih => exact Al.moveOn ih
  | returnWork _ _ _ _ _ _ _ ih => exact Al.returnWork ih
  | settleRound _ _ _ _ _ _ _ _ ih => exact Al.settleRound ih
  | rerunPassed _ _ _ _ ih => exact Al.rerunPassed ih
  | clearReruns _ _ ih => exact Al.clearReruns ih
  | clearRound _ _ ih => exact Al.clearRound ih
  | endRound _ _ ih => exact Al.endRound ih
  | lateReview _ _ _ _ _ ih => exact Al.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Al.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact al_ite iha ihb

theorem report_numbered (s : State) (t : Core.Time) (r : Report) : Numbered s (report s t r) := by
  have h0 : Al s.lastEffect { s, effects := [], «at» := t } := al_init s t
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact numbered_refuse h0
  · rw [report_noRun h]
    unfold servesNoRun
    simp only [Id.run_pure, Id.run_bind]
    split
    · exact numbered_refuse h0
    · split
      · exact numbered_refuse h0
      · exact numbered_refuse h0
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]; exact numbered_refuse h0
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]; exact numbered_refuse h0
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]; exact numbered_refuse h0
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]; exact numbered_refuse h0
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]; exact numbered_refuse h0
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact numbered_refuse (al_ite (al_ite (al_emit h0) (Al.owe h0)) h0)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]; exact numbered_refuse h0
  · rcases report_later hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact numbered_refuse h0
    · rw [hw]; exact numbered_refuse h0
  · obtain ⟨st, hR, hout⟩ := report_taken (t := t) h
    rw [hout]
    exact Al.settleAttestations hR.al



/-! ## Group 4: an attesting plan's pass the merge's gate lets through -/

theorem passRecorded_unchanged (st : Stepping) (ti : Nat) (h : (passRecorded st ti).2 = false) :
    (passRecorded st ti).1 = st.s.tasks.getD ti default ∧ (st.s.tasks.getD ti default).wait = "" := by
  revert h
  unfold passRecorded
  dsimp only
  split
  · split <;> intro h <;> simp at h
  · intro h
    refine ⟨rfl, ?_⟩
    simpa using h

attribute [local irreducible] mergeAttested in
/-- The merge's gate keeps the round of the task it reads: it writes its pass marks and its wait, and makes tasks done
(`finishAttested`), none of which writes a round. -/
theorem passGate_round {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (hj : j < st.s.tasks.length)
    (hch : ch = false → t = st.s.tasks.getD j default) :
    ((passGate st j ls t ch).2.s.tasks.getD j default).round = t.round := by
  have hlen : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [(mergeAttested_tasks _ j).1]; simpa [putTask] using hj
  have hMr : ((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).round =
      t.round := by
    rcases (mergeAttested_tasks { st with s.tasks := putTask st.s.tasks j t } j).2.2 j with hd | hd
    · rw [hd]; show ((st.s.tasks.set j t).getD j default).round = _; rw [getD_set_self_proof hj]
    · rw [hd]; show ((st.s.tasks.set j t).getD j default).round = _; rw [getD_set_self_proof hj]
  rw [passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M at hlen hMr ⊢
  split
  · split
    · obtain ⟨-, -, -, -, ht, -⟩ := waitAttestation_withdraws M.2 j
      show ((waitAttestation M.2 j).s.tasks.getD j default).round = _
      rw [ht, getD_set_self_proof hlen]
      exact hMr
    · split
      · show ((M.2.s.tasks.set j { M.2.s.tasks.getD j default with wait := "" }).getD j default).round = _
        rw [getD_set_self_proof hlen]
        exact hMr
      · exact hMr
  · split
    · show ((st.s.tasks.set j { t with wait := "" }).getD j default).round = _
      rw [getD_set_self_proof hj]
    · rename_i hc
      show (st.s.tasks.getD j default).round = _
      rw [hch (by simpa using hc)]

/-- The merge's gate keeps the round of the task it passes. -/
theorem passAttested_round {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length) :
    ((passAttested st ti).2.s.tasks.getD ti default).round = (st.s.tasks.getD ti default).round := by
  rw [passAttested_eq, recordThen_eq]
  exact (passGate_round hi (fun hc => (passRecorded_unchanged st ti hc).1)).trans (passRecorded_round st ti)

theorem attestFrame_putTask (st : Stepping) (j : Nat) (x : Task) (hx : x.«at» = (st.s.tasks.getD j default).«at») :
    AttestFrame st { st with s.tasks := putTask st.s.tasks j x } :=
  ⟨rfl, rfl, rfl, rfl, map_at_set hx, [], by simp, by simp⟩

/-- A pass the gate lets through: the gate's stepping keeps every run, owed task, key and time, every task at its
place, emits only tells and attestation reads, and leaves T at its place with its wait left. -/
theorem passGate_through {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (hj : j < st.s.tasks.length)
    (hat : t.«at» = (st.s.tasks.getD j default).«at»)
    (hch : ch = false → t = st.s.tasks.getD j default ∧ t.wait = "") (h : (passGate st j ls t ch).1 = false) :
    AttestFrame st (passGate st j ls t ch).2 ∧ ((passGate st j ls t ch).2.s.tasks.getD j default).wait = "" ∧
      ((passGate st j ls t ch).2.s.tasks.getD j default).«at» = t.«at» := by
  have hP : AttestFrame st { st with s.tasks := putTask st.s.tasks j t } := attestFrame_putTask st j t hat
  have hM : AttestFrame st (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 :=
    hP.trans (mergeAttested_frame _ j)
  have hlen : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [(mergeAttested_tasks _ j).1]; simpa [putTask] using hj
  have hMat : ((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).«at» =
      t.«at» := by
    rcases (mergeAttested_tasks { st with s.tasks := putTask st.s.tasks j t } j).2.2 j with hd | ⟨-, hd⟩
    · rw [hd]; show ((st.s.tasks.set j t).getD j default).«at» = _; rw [getD_set_self_proof hj]
    · rw [hd]; show ((st.s.tasks.set j t).getD j default).«at» = _; rw [getD_set_self_proof hj]
  revert h
  rw [passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M at hM hlen hMat ⊢
  by_cases hg : (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true
  · simp only [hg, ↓reduceIte]
    by_cases hh : (!M.1) = true
    · simp only [hh, ↓reduceIte]
      intro h; simp at h
    · simp only [hh, Bool.false_eq_true, ↓reduceIte]
      by_cases hw : ((M.2.s.tasks.getD j default).wait != "") = true
      · simp only [hw, ↓reduceIte]
        intro _
        have hg' : (M.2.s.tasks.set j { M.2.s.tasks.getD j default with wait := "" }).getD j default =
            { M.2.s.tasks.getD j default with wait := "" } := getD_set_self_proof hlen
        refine ⟨hM.trans (attestFrame_putTask _ _ _ rfl), ?_, ?_⟩
        · show ((M.2.s.tasks.set j _).getD j default).wait = ""
          rw [hg']
        · show ((M.2.s.tasks.set j _).getD j default).«at» = _
          rw [hg']; exact hMat
      · simp only [hw, Bool.false_eq_true, ↓reduceIte]
        intro _
        exact ⟨hM, by simpa using hw, hMat⟩
  · simp only [hg, Bool.false_eq_true, ↓reduceIte]
    by_cases hc : ch = true
    · simp only [hc, ↓reduceIte]
      intro _
      have hg' : (st.s.tasks.set j { t with wait := "" }).getD j default = { t with wait := "" } := getD_set_self_proof hj
      refine ⟨attestFrame_putTask _ _ _ hat, ?_, ?_⟩
      · show ((st.s.tasks.set j _).getD j default).wait = ""
        rw [hg']
      · show ((st.s.tasks.set j _).getD j default).«at» = _
        rw [hg']
    · have hc' : ch = false := by simpa using hc
      simp only [hc', Bool.false_eq_true, ↓reduceIte]
      intro _
      obtain ⟨ht, hw⟩ := hch hc'
      refine ⟨AttestFrame.refl _, ?_, ?_⟩
      · rw [← ht]; exact hw
      · rw [← ht]

theorem passAttested_through {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length)
    (h : (passAttested st ti).1 = false) :
    AttestFrame st (passAttested st ti).2 ∧ ((passAttested st ti).2.s.tasks.getD ti default).wait = "" ∧
      ((passAttested st ti).2.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by
  rw [passAttested_eq, recordThen_eq] at h ⊢
  have hu : (passRecorded st ti).2 = false →
      (passRecorded st ti).1 = st.s.tasks.getD ti default ∧ (passRecorded st ti).1.wait = "" := by
    intro hc
    obtain ⟨e1, e2⟩ := passRecorded_unchanged st ti hc
    exact ⟨e1, by rw [e1]; exact e2⟩
  obtain ⟨h1, h2, h3⟩ := passGate_through hi (passRecorded_at st ti) hu h
  exact ⟨h1, h2, h3.trans (passRecorded_at st ti)⟩

/-- A pass the gate lets through leaves the task's place (`Leaves`), then finishes the task or enters its next step,
its run ending as `w` says. -/
theorem moveOn_through {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : (passAttested st ti).1 = false) :
    let B := (passAttested st ti).2
    let T := B.s.tasks.getD ti default
    let e : Effect := { (default : Effect) with kind := EffectEndStep, step := workedEnd w }
    let L := Leaves B T.id T.«at»
    moveOn st ti c n w =
      if T.«at» + 1 > Int64.ofNat T.line.length then
        (emit (tellEnded { forgetRunningAgent L T.id with
          s.tasks := B.s.tasks.set ti { T with state := doneState B.s T } } n) e).2
      else
        (emit (enter { L with s.tasks := B.s.tasks.set ti { T with «at» := T.«at» + 1 } }
          { T with «at» := T.«at» + 1 } false c "" n) e).2 := by
  intro B T e L
  unfold moveOn
  simp only [Id.run_bind]
  generalize hp : passAttested st ti = p at h
  obtain ⟨held, st1⟩ := p
  simp only at h
  subst h
  simp only [Bool.false_eq_true, ↓reduceIte, mootOwed_leaves]
  have hB : B = st1 := by show (passAttested st ti).2 = st1; rw [hp]
  subst hB
  dsimp only [T, e, L, workedEnd]
  split
  · simp only [putTask, forgetRunningAgent_tasks, Leaves_tasks]
    rfl
  · simp only [putTask, Leaves_tasks]
    rfl

/-- The stepping a reviewer's completion settles its round from, on an attesting plan: rule 17's taken step, its
task's round cleared (`clearRound`, INFRA-6532 spec R7 revised 2026-12-19: the composed route closes that episode on
this report). -/
abbrev reviewBase (s : State) (t : Core.Time) (r : Report) : Stepping :=
  (clearRound (takenSt s t r) (Case.index s r)).2

/-- The review round reads no task's round: on `reviewBase` it reads as on rule 17's taken step. -/
theorem reviewRound_reviewBase (s : State) (t : Core.Time) (r : Report) (T : Task) (row : Row) (at' : Core.Time) :
    reviewRound (reviewBase s t r).s T row at' = reviewRound (takenSt s t r).s T row at' := rfl

theorem reviewBase_s (s : State) (t : Core.Time) (r : Report) :
    (reviewBase s t r).s = { (takenSt s t r).s with tasks := (putTask (takenSt s t r).s.tasks (Case.index s r)
      { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 }) } := rfl

theorem reviewBase_effects (s : State) (t : Core.Time) (r : Report) :
    (reviewBase s t r).effects = (takenSt s t r).effects := rfl

/-- The task the review round reads once rule 17 took the report (its attestations kept, its round cleared). -/
def reviewTask (s : State) (t : Core.Time) (r : Report) : Task := (reviewBase s t r).s.tasks.getD (Case.index s r) default

/-- The task the review round reads is rule 17's taken task with its round cleared. -/
theorem reviewTask_eq {s : State} {t : Core.Time} {r : Report}
    (hlt : Case.index s r < (takenSt s t r).s.tasks.length) :
    reviewTask s t r = { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 } :=
  getD_set_self_proof hlt

theorem standing_round (T : Task) (k : Int64) : standing { T with round := k } = standing T := rfl

theorem onMain_round (T : Task) (k : Int64) : onMain { T with round := k } = onMain T := rfl

theorem reviewRound_round (x : State) (T : Task) (k : Int64) (row : Row) (at' : Core.Time) :
    reviewRound x { T with round := k } row at' = reviewRound x T row at' := rfl

/-- The review's attestation of its inputs (doc.go "The review round": an approval records a pass of each input). -/
def reviewApproves (s : State) (t : Core.Time) (r : Report) : Bool × Stepping :=
  approveAttestation (reviewBase s t r) (reviewTask s t r) (completedRow s t r)

/-- The stepping a pass moves on from (doc.go rule 17): the taken step, with the head a step read, or the review's
attestation recorded. -/
def passBase (s : State) (t : Core.Time) (r : Report) : Stepping :=
  if (Case.stands s r == Testing || Case.stands s r == StepPhase) = true then stepTaken s t r
  else if (Case.stands s r == Reviewing) = true then (reviewApproves s t r).2 else takenSt s t r

/-- The merge's gate lets the pass through (doc.go "To record a pass": no gate is read, or it is open): it is not shut
on the stepping the pass moves on from (`GateShut`). -/
def GateLets (s : State) (t : Core.Time) (r : Report) : Prop :=
  ¬ GateShut (passBase s t r) (Case.index s r)

instance (s : State) (t : Core.Time) (r : Report) : Decidable (GateLets s t r) := by unfold GateLets; infer_instance

/-- `GateLets` as the copy reads it: its `passAttested` lets the pass through. -/
theorem gateLets_copy {s : State} {t : Core.Time} {r : Report} :
    GateLets s t r ↔ (passAttested (passBase s t r) (Case.index s r)).1 = false := by
  rw [GateLets, gateShut_iff, Bool.not_eq_true]

/-- A pass on an attesting plan: of a plan, a retro, an implementation, a test or a step, or a review round the
reviewer approves whose attestation of its inputs holds. -/
def PassingStep (s : State) (t : Core.Time) (r : Report) : Prop :=
  Case.stands s r = Planning ∨ Case.stands s r = Retro ∨
  reportImplements s r = true ∧ appliesImplementation s.pullRequest = true ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictPass ∧
    reportImplements s r = false ∨
  Case.stands s r = Reviewing ∧
    (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundApproved ∧
    (reviewApproves s t r).1 = true

instance (s : State) (t : Core.Time) (r : Report) : Decidable (PassingStep s t r) := by
  unfold PassingStep; infer_instance

/-- What the stepping `B` a pass moves on from keeps of the report's step: the key applied, `movedAt` the time, no run,
no owed task but the run's closed, every task at its place, T's wait left, and after the closes only tells and
attestation reads. -/
def ThroughFrom (s : State) (t : Core.Time) (r : Report) (B : Stepping) : Prop :=
  B.s.runs = s.runs ∧ B.s.owed = owedLeft s r ∧ B.s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
  B.s.movedAt = t ∧ B.s.tasks.map (·.«at») = s.tasks.map (·.«at») ∧ B.s.tasks.map (·.id) = s.tasks.map (·.id) ∧
  (B.s.tasks.getD (Case.index s r) default).wait = "" ∧
  ∃ l, B.effects = closes s r ++ l ∧ ∀ f ∈ l, f.kind = EffectTell ∨ f.kind = EffectReadInputs

/-- Clause 7 on an attesting plan (doc.go "To move on"): the pass the gate lets through moves T on from a stepping
`B` that keeps the report's step, as clause 7 states, then the attestations settle. -/
def AttestAdvancesWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ B pre : Stepping, ThroughFrom s t r B ∧
    AdvancesFrom B (B.s.tasks.getD (Case.index s r) default) s t r pre.s pre.effects ∧ S pre out

/-- `AttestAdvancesWith` with the copy's settle (`Settles`). -/
abbrev AttestAdvances := AttestAdvancesWith Settles

section
variable {s : State} {t : Core.Time} {r : Report}

theorem getD_id_of_map {a b : List Task} (h : b.map (·.id) = a.map (·.id)) (i : Nat) :
    (b.getD i default).id = (a.getD i default).id := by
  have h' := congrArg (fun m => m[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all

theorem passBase_attests (hc : Case.current s r = true) (ha : s.attests = true) :
    (passBase s t r).s.runs = s.runs ∧ (passBase s t r).s.owed = owedLeft s r ∧
    (passBase s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (passBase s t r).s.movedAt = t ∧ (passBase s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (passBase s t r).s.tasks := by
  have hK : (takenSt s t r).s.runs = s.runs ∧ (takenSt s t r).s.owed = owedLeft s r ∧
      (takenSt s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
      (takenSt s t r).s.movedAt = t ∧ (takenSt s t r).effects = closes s r ∧
      NoTaskMoves s.tasks (takenSt s t r).s.tasks := by
    obtain ⟨k1, k2, k3, k4, k5, k6⟩ := keepAttestations_frame (taken1 s t r) (Case.index s r) r (keptOf s r)
    rw [takenSt_attests hc ha]
    exact ⟨k2, k3, k4, k5, k6, k1⟩
  unfold passBase
  split
  · exact stepTaken_attests hc ha
  · split
    · obtain ⟨⟨he, hs⟩, -, -⟩ := approveAttestation_shape (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
      obtain ⟨k1, k2, k3, k4, k5, k6⟩ := hK
      have hs' : (reviewApproves s t r).2.s =
          { (reviewBase s t r).s with evidence := (reviewApproves s t r).2.s.evidence } := hs
      have he' : (reviewApproves s t r).2.effects = (takenSt s t r).effects := he.trans (reviewBase_effects s t r)
      refine ⟨?_, ?_, ?_, ?_, he'.trans k5, ?_⟩
      · rw [hs', reviewBase_s]; exact k1
      · rw [hs', reviewBase_s]; exact k2
      · rw [hs', reviewBase_s]; exact k3
      · rw [hs', reviewBase_s]; exact k4
      · rw [hs', reviewBase_s]; exact NoTaskMoves.round k6 _ _
    · exact hK

theorem joinedOf_line (u : Task) (r : Report) : (joinedOf u r).line = u.line := by
  unfold joinedOf
  refine forIn_yields (fun x : Task => x.line = u.line) _ ?_ r.read.inputs _ rfl
  intro _ x hx
  dsimp only
  split <;> exact ⟨_, rfl, hx⟩

theorem keepAttestations_line (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (hi : ti < st.s.tasks.length) :
    ((keepAttestations st ti r kept).s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line := by
  have hE := (keepEvidence_only st kept).1
  rw [keepAttestations_eq]
  split
  · rw [hE]
  · show ((putTask (keepEvidence st kept).s.tasks ti
        (joinedOf ((keepEvidence st kept).s.tasks.getD ti default) r)).getD ti default).line = _
    rw [putTask, getD_set_self_proof (by rw [hE]; exact hi), joinedOf_line, hE]

/-- Rule 17's taken step on an attesting plan moves no task. -/
theorem takenSt_noTaskMoves (hc : Case.current s r = true) (ha : s.attests = true) :
    NoTaskMoves s.tasks (takenSt s t r).s.tasks := by
  obtain ⟨k1, -, -, -, -, -⟩ := keepAttestations_frame (taken1 s t r) (Case.index s r) r (keptOf s r)
  rw [takenSt_attests hc ha]
  exact k1

theorem takenSt_lt (hv : Valid s r) (ha : s.attests = true) : Case.index s r < (takenSt s t r).s.tasks.length := by
  rw [noTaskMoves_length (takenSt_noTaskMoves hv.2 ha)]
  exact hv.found.1

/-- The task the review round reads stands where the report's task stands (attestation keeping moves no task and
keeps its line; the cleared round is no place). -/
theorem reviewTask_standing (hv : Valid s r) (ha : s.attests = true) :
    standing (reviewTask s t r) = standing (Case.task s r) := by
  obtain ⟨hlt, _⟩ := hv.found
  have hN := takenSt_noTaskMoves (t := t) hv.2 ha
  obtain ⟨-, hat, hst, -⟩ := noTaskMoves_getD hN (Case.index s r)
  have hline : ((takenSt s t r).s.tasks.getD (Case.index s r) default).line = (Case.task s r).line := by
    rw [takenSt_attests hv.2 ha]
    exact keepAttestations_line _ _ _ _ hlt
  rw [reviewTask_eq (takenSt_lt hv ha), standing_round]
  unfold standing stepAt
  rw [hst, hat, hline]

/-- The review round of an attesting report at its review step runs no review step again at a merge. -/
theorem reviewTask_rerun (hv : Valid s r) (ha : s.attests = true) (h : Case.stands s r = Reviewing) :
    reviewRerun (reviewTask s t r) = false :=
  reviewRerun_of_reviewing ((reviewTask_standing hv ha).trans h)

/-- At a reviewer's completion, rule 17's taken state with its task's round cleared (`reviewBase`), then only the
evidence written, is `AttestTakenR` with the round 0. -/
theorem attestTakenR_review {p : Stepping} (hR : Case.stands s r = Reviewing)
    (h : AttestTaken s t r (takenSt s t r).s) (hp : EvidenceOnly (reviewBase s t r) p) : AttestTakenR s t r p.s := by
  obtain ⟨L, ev, hx⟩ := h
  have hp2 : p.s = { (reviewBase s t r).s with evidence := p.s.evidence } := hp.2
  refine ⟨⟨L, p.s.evidence, ?_⟩, ?_⟩
  · rw [hp2, reviewBase_s, hx]
  · unfold RoundOn
    rw [if_pos hR]
    refine ⟨0, fun _ => rfl, ?_⟩
    rw [hp2, reviewBase_s, hx]

/-- The stepping a pass moves on from is rule 17's taken state on an attesting plan, an approval's attestation kept;
at a reviewer's completion its task's round cleared (`reviewBase`, INFRA-6532 spec R7 revised 2026-12-19). -/
theorem passBase_attestTaken (hc : Case.current s r = true) (ha : s.attests = true) :
    AttestTakenR s t r (passBase s t r).s := by
  unfold passBase
  split
  · rename_i h1
    have hnv : Case.stands s r ≠ Reviewing := by
      intro hR
      rw [stands_beq hR, stands_beq hR] at h1
      exact absurd h1 (by decide)
    exact AttestTaken.toR hnv (stepTaken_attestTaken hc ha)
  · rename_i h1
    split
    · rename_i h2
      have hR : Case.stands s r = Reviewing := by simpa using h2
      exact attestTakenR_review hR (takenSt_attestTaken hc ha (by rw [stands_beq hR]; decide))
        (approveAttestation_shape (reviewBase s t r) (reviewTask s t r) (completedRow s t r)).1
    · rename_i h2
      have hst : (Case.stands s r == StepPhase) = false := by
        simp only [Bool.or_eq_true, beq_iff_eq, not_or] at h1
        simpa using h1.2
      exact AttestTaken.toR (by simpa using h2) (takenSt_attestTaken hc ha hst)

/-- At a reviewer's completion the stepping a pass moves on from holds no round on its task: the completion cleared it
(`reviewBase`). -/
theorem passBase_round (hv : Valid s r) (ha : s.attests = true) (hR : Case.stands s r = Reviewing) :
    ((passBase s t r).s.tasks.getD (Case.index s r) default).round = 0 := by
  have h1 : (Case.stands s r == Testing || Case.stands s r == StepPhase) = false := by
    rw [stands_beq hR, stands_beq hR]; decide
  have h2 : (Case.stands s r == Reviewing) = true := by rw [stands_beq hR]; decide
  have hs : (reviewApproves s t r).2.s =
      { (reviewBase s t r).s with evidence := (reviewApproves s t r).2.s.evidence } :=
    (approveAttestation_shape (reviewBase s t r) (reviewTask s t r) (completedRow s t r)).1.2
  unfold passBase
  rw [if_neg (by rw [h1]; decide), if_pos h2, hs, reviewBase_s]
  show ((putTask (takenSt s t r).s.tasks (Case.index s r)
    { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 }).getD (Case.index s r) default).round = 0
  rw [getD_putTask_self (takenSt_lt hv ha)]

/-- An approved round of a task that runs no review step again at its merge, on an attesting plan: the move on where
the approval's attestation holds, else the round opens (`roundOpens`). -/
theorem settleRound_approvedK {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hrr : reviewRerun (st.s.tasks.getD ti default) = false)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundApproved) :
    settleRound st ti row by_ at' c n w =
      if (approveAttestation st (st.s.tasks.getD ti default) row).1 = true then
        moveOn (approveAttestation st (st.s.tasks.getD ti default) row).2 ti c n w
      else roundOpens (approveAttestation st (st.s.tasks.getD ti default) row).2 ti by_ := by
  unfold settleRound
  simp only [hr, hrr, beq_self_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, reduceCtorEq, Bool.false_eq_true]
  generalize approveAttestation st (st.s.tasks.getD ti default) row = p
  obtain ⟨b, st'⟩ := p
  cases b <;> rfl

theorem afterTaken_passBase (hv : Valid s r) (ha : s.attests = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false) (hp : PassingStep s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn (passBase s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := by
<<<<<<< HEAD
  have hc : Case.current s r = true := hv.2
  rcases hp with h | h | ⟨h, hlm, hg⟩ | ⟨hT, hpass⟩ | ⟨h, hround, hap⟩
  · rw [afterTaken_planning hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
      (by rw [stands_beq h, stands_beq h]; decide)]
||||||| merged common ancestors
  rcases hp with h | h | ⟨h, hlm, hg⟩ | ⟨hT, hpass⟩ | ⟨h, hround, hap⟩
  · rw [afterTaken_planning hc hl (by rw [stands_beq h, stands_beq h]; decide)]
=======
  rcases hp with h | h | ⟨h, hlm, hg⟩ | ⟨hT, hpass, hi⟩ | ⟨h, hround, hap⟩
  · rw [afterTaken_planning hc hl (by rw [stands_beq h, stands_beq h]; decide)]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    simp only [passBase, stands_beq h]; rfl
  · rw [afterTaken_planning hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
      (by rw [stands_beq h, stands_beq h]; decide)]
    simp only [passBase, stands_beq h]; rfl
<<<<<<< HEAD
  · rw [afterTaken_implementing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
      (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)]
||||||| merged common ancestors
  · rw [afterTaken_implementing hc hl (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)]
=======
  · have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide
    rw [afterTaken_implementing hc hl hpl h]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    have hg' : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = false := by
      simpa [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] using hg
    have hb : passBase s t r = takenSt s t r := by
      rcases reportImplements_phases h with h' | h'
      · simp only [passBase, stands_beq h']; rfl
      · have hs : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by rw [h']; decide
        simp only [passBase, hs, ↓reduceIte, stepTaken, reviewsReportStep, h, Bool.not_true,
          Bool.and_false, Bool.false_eq_true]
    simp only [hg', hlm, Bool.false_eq_true, ↓reduceIte, hb]
  · have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
<<<<<<< HEAD
    have hi : (Case.stands s r == Implementing) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
    have hr : Case.rerun s r = false := by
      rcases hT with h | h <;> exact rerun_of_stands h (by decide)
    have hnv : (Case.stands s r == Reviewing) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
    rw [afterTaken_testing hc hl hr hnv hpl hi ht]
||||||| merged common ancestors
    have hi : (Case.stands s r == Implementing) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
    rw [afterTaken_testing hc hl hpl hi ht]
=======
    rw [afterTaken_testing hc hl hpl hi ht]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    have hps : (r.verdict == VerdictPass) = true := by rw [hpass]; rfl
    simp only [hps, ↓reduceIte, passBase, ht]
  · have hrr : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false :=
      reviewTask_rerun hv ha h
    have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
        (completedRow s t r) t).outcome = .roundApproved := by
      rw [reviewRound_reviewBase]; exact RoundRules.copy_outcome hround
    rw [afterTaken_reviewing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h, stands_beq h]; decide)
      (by rw [stands_beq h]; decide) (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      settleRound_approvedK hrr hout]
    have hap' : (approveAttestation (reviewBase s t r) ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
        (completedRow s t r)).1 = true := hap
    simp only [hap', ↓reduceIte, passBase, stands_beq h]
    rfl

/-- A pass the merge's gate lets through, from a stepping `X` whose gate leaves the input's task ids: what clause 7
states, from the stepping the gate leaves, in the stepping the step leaves before the settle. -/
theorem advancesFrom_through {X : Stepping} (hv : Valid s r)
    (hids : (passAttested X (Case.index s r)).2.s.tasks.map (·.id) = s.tasks.map (·.id))
    (hg : (passAttested X (Case.index s r)).1 = false)
    (hr0 : Case.stands s r = Reviewing →
      ((passAttested X (Case.index s r)).2.s.tasks.getD (Case.index s r) default).round = 0)
    (hm : afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn X (Case.index s r) (carried s t r) (ended s t r) (worked s t r)))) :
    AdvancesFrom (passAttested X (Case.index s r)).2
      ((passAttested X (Case.index s r)).2.s.tasks.getD (Case.index s r) default) s t r
      (afterTaken s t r).s (afterTaken s t r).effects := by
  obtain ⟨hlt, hti⟩ := hv.found
  rw [moveOn_through hg, workedEnd_worked] at hm
  generalize (passAttested X (Case.index s r)).2 = B at hm hids hr0 ⊢
  have hT := getD_id_of_map hids (Case.index s r)
  have hlenB : Case.index s r < B.s.tasks.length := by
    have := congrArg List.length hids
    simp only [List.length_map] at this
    rw [this]; exact hlt
  unfold AdvancesFrom MovesOnFrom
  dsimp only
  by_cases hd : (B.s.tasks.getD (Case.index s r) default).«at» + 1 >
      Int64.ofNat (B.s.tasks.getD (Case.index s r) default).line.length
  · simp only [hd, ↓reduceIte, tellEnded_eq _ ended_kind] at hm
    rw [forgetRunningAgent_spec] at hm
    obtain ⟨⟨L, hL⟩, rest, hrest, hmap⟩ := pre_of (s := s) (t := t) (r := r) hm (endsNoRound_zero fun hv' => by
      show ((B.s.tasks.set (Case.index s r) _).getD (Case.index s r) default).round = 0
      rw [getD_set_self_proof hlenB]
      exact hr0 hv')
    refine ⟨fun _ => ⟨?_, ?_, ?_, ?_, ?_⟩, fun h => absurd hd h⟩
    · rw [hL]; rfl
    · rw [hL]; rfl
    · rw [hL]; rfl
    · rw [hL]; rfl
    · unfold Same
      rw [hrest, hL]
      simp [hmap, unId, emit_eq, noticeOf, endStepOf, Leaves]
  · simp only [hd, ↓reduceIte] at hm
    have hti' : (taskIndex B.s.tasks (B.s.tasks.getD (Case.index s r) default).id).1 = Case.index s r := by
      rw [taskIndex_map hids, hT]
      show (taskIndex s.tasks (Case.task s r).id).1 = _
      rw [hti]
    obtain ⟨-, -, -, he⟩ := enters_from (s := s) (t := t) (r := r)
      (B := Leaves B (B.s.tasks.getD (Case.index s r) default).id (B.s.tasks.getD (Case.index s r) default).«at»)
      (T' := { B.s.tasks.getD (Case.index s r) default with
        «at» := (B.s.tasks.getD (Case.index s r) default).«at» + 1 }) rfl hti' hlenB false ""
      { (default : Effect) with kind := EffectEndStep, step := { worked s t r with result := ResultPassed } }
      (fun hv' => hr0 hv')
    unfold preSettle at he
    refine ⟨fun h => absurd h hd, fun _ => ?_⟩
    rw [hm]
    exact he

/-- Clause 7 on an attesting plan: a valid pass of a plan, a retro, an implementation, a test or a step that the
merge's gate lets through moves T on. -/
theorem clause7_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r) (hp : PassingStep s t r)
    (hg : GateLets s t r) : AttestAdvances s t r (report s t r) := by
  replace hg := gateLets_copy.mp hg
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h⟩ hnl
  obtain ⟨hlt, hti⟩ := hv.found
  obtain ⟨p1, p2, p3, p4, p5, p6⟩ := passBase_attests (t := t) hc ha
  have hlen : Case.index s r < (passBase s t r).s.tasks.length := by
    have := congrArg List.length (ids_of_noTaskMoves p6)
    simp only [List.length_map] at this
    rw [this]; exact hlt
  obtain ⟨hF, hW, -⟩ := passAttested_through hlen hg
  have hids : (passAttested (passBase s t r) (Case.index s r)).2.s.tasks.map (·.id) = s.tasks.map (·.id) :=
    ((passAttested_frameAt _ _).2.1).trans (ids_of_noTaskMoves p6)
  obtain ⟨f1, f2, f3, f4, f5, l, hl1, hall⟩ := hF
  have hThrough : ThroughFrom s t r (passAttested (passBase s t r) (Case.index s r)).2 :=
    ⟨f1.trans p1, f2.trans p2, f3.trans p3, f4.trans p4, f5.trans (map_at_of_noTaskMoves p6), hids, hW,
      l, by rw [hl1, p5], hall⟩
  have hr0 : Case.stands s r = Reviewing →
      ((passAttested (passBase s t r) (Case.index s r)).2.s.tasks.getD (Case.index s r) default).round = 0 :=
    fun hR => (passAttested_round hlen).trans (passBase_round hv ha hR)
  exact ⟨_, afterTaken s t r, hThrough,
    advancesFrom_through hv hids hg hr0 (afterTaken_passBase (t := t) hv ha hl hp),
    by rw [report_afterTaken hv.1]; rfl⟩

theorem same_ne {effs l : List Effect} (h : Same effs l) (hl : l ≠ []) : effs ≠ [] := by
  intro he
  subst he
  unfold Same at h
  cases l with
  | nil => exact hl rfl
  | cons _ _ => simp at h

theorem stamped_ne {l : List Effect} (last : Core.EffectID) (h : l ≠ []) : stamped last l ≠ [] := by
  cases l with
  | nil => exact absurd rfl h
  | cons _ _ => simp [stamped]

theorem entryOutput_ne {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {before suffix : List Effect}
    {s' : State} {effs : List Effect} (h : EntryOutput next last ra before suffix s' effs) (hn : suffix ≠ []) :
    effs ≠ [] := by
  rw [h.2]
  intro hempty
  exact stamped_ne last hn (List.append_eq_nil_iff.mp hempty).2

theorem entersFrom_ne {B : Stepping} {T' : Task} {s : State} {t : Core.Time} {r : Report}
    {s' : State} {effs tail : List Effect} {mb : Bool} {reason : String}
    (hE : EntersFrom B s t r s' effs T' mb reason tail) (hn : tail ≠ []) : effs ≠ [] := by
  unfold EntersFrom Entry at hE
  dsimp only at hE
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := hE
  let waiting := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  let working := { B.s with tasks := B.s.tasks.set (Case.index s r) waiting }
  let step := (stepAt T' T'.«at»).1
  let busy := AgentBusy working T' step (claimOf working T' T'.«at»)
  let take := step.phase == Merging && takesMergeNow working waiting
  let merged := step.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  rcases hr : (retroHoldOf B.s T').2 with _ | _
  · rcases hc : childrenHold B T' (ended s t r).phase with _ | _
    · by_cases ha : step.phase = Accepting
      · exact entryOutput_ne (h3 hr hc ha) hn
      · by_cases hb : busy
        · exact entryOutput_ne (h4 hr hc ha hb) hn
        · have hb' : ¬ busy := hb
          by_cases ht : take = true
          · exact entryOutput_ne (h5 hr hc ha hb' ht) hn
          · have ht' : take = false := by simpa using ht
            by_cases hm : merged = true
            · exact entryOutput_ne (h6 hr hc ha hb' ht' hm) hn
            · have hm' : merged = false := by simpa using hm
              exact entryOutput_ne (h7 hr hc ha hb' ht' hm') hn
    · exact entryOutput_ne (h2 hr hc) hn
  · exact entryOutput_ne (h1 hr) hn

/-- A move on emits: the phase-finished notice or the owed task, and the run's end. -/
theorem movesOnFrom_ne {B : Stepping} {T : Task} {s : State} {t : Core.Time} {r : Report} {w : StepRecord}
    {s' : State} {effs : List Effect} (h : MovesOnFrom B T s t r w s' effs) : effs ≠ [] := by
  unfold MovesOnFrom at h
  dsimp only at h
  by_cases hd : T.«at» + 1 > Int64.ofNat T.line.length
  · exact same_ne (h.1 hd).2.2.2.2 (by simp)
  · exact entersFrom_ne (h.2 hd) (by simp)

theorem advancesFrom_ne {B : Stepping} {T : Task} {s : State} {t : Core.Time} {r : Report} {s' : State}
    {effs : List Effect} (h : AdvancesFrom B T s t r s' effs) : effs ≠ [] :=
  movesOnFrom_ne h

end



/-! ## Attesting plans: the reports that move no task, and those of a phase their task left -/

/-- What the settle of the attestations does to the stepping `pre` it settles into `out` (doc.go rule 17, "Last,
whatever r moved, the attestations settle"): it only appends effects, and each task is as `pre` left it, made done,
or, waiting for attestation, not implementing, or standing at its owner's acceptance waiting for nothing (where the
sign-off pass moves it, `SettleFrame.AtAcceptance`), waits for attestation or has its run ended or its attester
rejoined by an emitted effect. The separate `RepeatedHold` alternative identifies the pass that wrote a verifying
wait, directly or after an ordinary attestation wait. -/
def SettleFacts (pre : Stepping) (out : State × List Effect) : Prop :=
  out.1.tasks.map (·.id) = pre.s.tasks.map (·.id) ∧
  ∃ m, out.2 = pre.effects ++ m ∧
    ∀ j, out.1.tasks.getD j default = pre.s.tasks.getD j default ∨
         out.1.tasks.getD j default = { pre.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
         (((pre.s.tasks.getD j default).wait = WaitAttestation ∨ implements (pre.s.tasks.getD j default) = false ∨
            SettleFrame.AtAcceptance (pre.s.tasks.getD j default)) ∧
          ((out.1.tasks.getD j default).wait = WaitAttestation ∨
           ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (pre.s.tasks.getD j default).id) ∨
                    (f.kind = EffectJoin ∧ f.join.task = (pre.s.tasks.getD j default).id))) ∨
         SettleFrame.RepeatedHold pre out.1.tasks j

theorem settleFacts_of {pre : Stepping} {out : State × List Effect} (hS : Settles pre out)
    (hN : (pre.s.tasks.map (·.id)).Nodup) : SettleFacts pre out := by
  obtain ⟨-, -, -, hids, m, hm, hall⟩ := settle_moves_frame pre hN
  subst hS
  exact ⟨hids, m, hm, hall⟩

section
variable {s : State} {t : Core.Time} {r : Report}

theorem takenSt_frame (hc : Case.current s r = true) (ha : s.attests = true) :
    (takenSt s t r).s.runs = s.runs ∧ (takenSt s t r).s.owed = owedLeft s r ∧
    (takenSt s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (takenSt s t r).s.movedAt = t ∧ (takenSt s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (takenSt s t r).s.tasks := by
  obtain ⟨k1, k2, k3, k4, k5, k6⟩ := keepAttestations_frame (taken1 s t r) (Case.index s r) r (keptOf s r)
  rw [takenSt_attests hc ha]
  exact ⟨k2, k3, k4, k5, k6, k1⟩


/-- Group 4 and a report that left its phase, on any plan: the outcome of clause 10 before the attestations settle,
then they settle. -/
theorem clause_left_any (hT : Taken s r) (hnc : ¬ Current s r) :
    (MergerCompletes s r → ∃ pre : Stepping, Settles pre (report s t r) ∧ MergerOutcome s t r pre.s pre.effects) ∧
    (¬ MergerCompletes s r → ∃ pre : Stepping, Settles pre (report s t r) ∧ LeftOutcome s t r pre.s pre.effects) := by
  have hc : Case.current s r = false := Bool.eq_false_iff.mpr hnc
  have hS : Settles (afterTaken s t r) (report s t r) := by rw [report_afterTaken hT]; rfl
  have hm := afterTaken_left (t := t) hc
  rw [takenSt_left hc] at hm
  dsimp only at hm
  refine ⟨fun hmc => ⟨afterTaken s t r, hS, ?_⟩, fun hmc => ⟨afterTaken s t r, hS, ?_⟩⟩
  · have hm' : (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = true := by
      obtain ⟨h1, h2, h3⟩ := hmc; simp [h1, h2, h3]
    simp only [hm', ↓reduceIte, mergerCompleted] at hm
    rw [hm]
    by_cases hrec : ((completedRow s t r).record != "") = true
    · simp only [hrec, ↓reduceIte]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, emit_eq, unId, taken0]
    · simp only [hrec, Bool.false_eq_true, ↓reduceIte]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, emit_eq, unId, taken0]
  · have hm' : (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = false := by
      cases h : (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed)
      · rfl
      · simp only [Bool.and_eq_true, beq_iff_eq] at h
        exact absurd ⟨h.1.1, h.1.2, h.2⟩ hmc
    simp only [hm', Bool.false_eq_true, ↓reduceIte] at hm
    rw [hm]
    by_cases hrec : ((completedRow s t r).record != "") = true
    · simp only [hrec, ↓reduceIte]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, emit_eq, unId, taken0]
    · simp only [hrec, Bool.false_eq_true, ↓reduceIte]
      refine ⟨⟨rfl, rfl⟩, rfl, rfl, rfl, rfl, rfl, ⟨_, rfl⟩, ?_⟩
      simp [Same, reportStep, hrec, taken0]

/-- Nothing moves but `notices`, read in the stepping the step leaves: the stepping before the settle is rule 17's taken
state on an attesting plan (`AttestTakenR`: the key applied, the row written, `movedAt` the time, the run's owed tasks
closed, the evidence kept, `T`'s joined head and inputs, every other field as it was, MergerOwed, Receipts and the agent
waits among them; at a reviewer's completion its task's round cleared or written by the round it asks, `RoundOn`,
INFRA-6532 spec R7 revised 2026-12-19), no task moved, and after the closes `notices`, then the round's wait on GitHub
(`waitRead`, R3: N1 and N11, LEGION 2026-12-17 23:05Z; LEGION 2026-12-18 07:39Z); then the attestations settle, which
(the tasks' ids distinct) only append effects and move a task only as `SettleFacts` states. -/
def StaysAttestWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) (notices : State → List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧ AttestTakenR s t r pre.s ∧
    pre.s.movedAt = t ∧ pre.s.runs = s.runs ∧ pre.s.owed = owedLeft s r ∧ NoTaskMoves s.tasks pre.s.tasks ∧
    Same pre.effects (closes s r ++ notices pre.s ++ waitRead s t r) ∧
    ((s.tasks.map (·.id)).Nodup → SettleFacts pre out)

/-- `StaysAttestWith` with the copy's settle (`Settles`). -/
abbrev StaysAttest := StaysAttestWith Settles

/-- `AttestTakenR` but for the told records (LEGION's reviewer tell of 2026-12-17 22:48Z writes one). -/
def AttestTakenTold (s : State) (t : Core.Time) (r : Report) (s' : State) : Prop :=
  (∃ L ev told, { s' with tasks := joinedTasks s r } =
    { TakenState s t r L with evidence := ev, tasks := joinedTasks s r, told }) ∧
    RoundOn s t r (joinedTasks s r) s'

/-- Nothing moves but the reviewer's tell (LEGION 2026-12-17 22:48Z (i)(b), (iii), (iv) and 22:52Z): as
`StaysAttestWith` with no notice, but the stepping before the settle may hold a told record more, and after the closes
comes the reviewer's tell (`ReviewerTells`: at most one role message, to the reviewer's role), then the round and the
round's wait on GitHub, read in the stepping the step leaves (`roundOf`, `waitRead`, R3). -/
def StaysToldAttestWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧ AttestTakenTold s t r pre.s ∧
    pre.s.movedAt = t ∧ pre.s.runs = s.runs ∧ pre.s.owed = owedLeft s r ∧ NoTaskMoves s.tasks pre.s.tasks ∧
    (∃ l, Same pre.effects (closes s r ++ l ++ roundOf s t r pre.s ++ waitRead s t r) ∧ ReviewerTells l) ∧
    ((s.tasks.map (·.id)).Nodup → SettleFacts pre out)

/-- `StaysToldAttestWith` with the copy's settle (`Settles`). -/
abbrev StaysToldAttest := StaysToldAttestWith Settles

theorem keepAttestations_fields (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.owner = st.s.owner ∧ (keepAttestations st ti r kept).s.issue = st.s.issue ∧
    (keepAttestations st ti r kept).s.implementer = st.s.implementer ∧
    (keepAttestations st ti r kept).s.pullRequest = st.s.pullRequest := by
  have hE : (keepEvidence st kept).s.owner = st.s.owner ∧ (keepEvidence st kept).s.issue = st.s.issue ∧
      (keepEvidence st kept).s.implementer = st.s.implementer ∧
      (keepEvidence st kept).s.pullRequest = st.s.pullRequest := by
    unfold keepEvidence
    refine forIn_yields (fun x : Stepping => x.s.owner = st.s.owner ∧ x.s.issue = st.s.issue ∧
      x.s.implementer = st.s.implementer ∧ x.s.pullRequest = st.s.pullRequest) _ ?_ kept st ⟨rfl, rfl, rfl, rfl⟩
    intro _ x hx
    exact ⟨_, rfl, hx⟩
  rw [keepAttestations_eq]
  split
  · exact hE
  · exact hE

theorem takenSt_fields (hc : Case.current s r = true) (ha : s.attests = true) :
    (takenSt s t r).s.owner = s.owner ∧ (takenSt s t r).s.issue = s.issue ∧
    (takenSt s t r).s.implementer = s.implementer ∧ (takenSt s t r).s.pullRequest = s.pullRequest := by
  rw [takenSt_attests hc ha]
  exact keepAttestations_fields _ _ _ _

/-- A current report on an attesting plan off a reviewer's completion whose step leaves a stepping `X` that keeps the
taken step's frame as it is but for `notices`, which read no effect counter. -/
theorem stays_attest_from {notices : State → List Effect} {X : Stepping} (hv : Valid s r)
    (hret : (Case.stands s r == Retro) = false) (hnv : Case.stands s r ≠ Reviewing)
    (hn : ∀ (x : State) (L : Core.EffectID), notices { x with lastEffect := L } = notices x)
    (k1 : X.s.runs = s.runs) (k2 : X.s.owed = owedLeft s r)
    (k3 : AttestTaken s t r X.s) (k4 : X.s.movedAt = t)
    (k5 : X.effects = closes s r) (k6 : NoTaskMoves s.tasks X.s.tasks)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll X (notices X.s)))) :
    StaysAttest s t r (report s t r) notices := by
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq X (notices X.s)
  obtain ⟨l1, e1, m1⟩ := emitAll_app X (notices X.s)
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (emitAll X (notices X.s)) (endsNoRound_off hnv _)
  obtain ⟨l, hl1, hl2⟩ := tail_app (s := s) (t := t) (r := r) (emitAll X (notices X.s)) (endsNoRound_off hnv _)
  have hNT : NoTaskMoves s.tasks (afterTaken s t r).s.tasks := by rw [h, hL, h1]; exact k6
  have hS : Settles (afterTaken s t r) (report s t r) := by rw [report_afterTaken hv.1]; rfl
  refine ⟨afterTaken s t r, hS, ?_, ?_, ?_, ?_, hNT, ?_, fun hN => settleFacts_of hS (nodup_of_noTaskMoves hNT hN)⟩
  · rw [h, hL, h1]; exact AttestTaken.toR hnv ((k3.last _).last _)
  · rw [h, hL, h1]; exact k4
  · rw [h, hL, h1]; exact k1
  · rw [h, hL, h1]; exact k2
  · have hs' : (afterTaken s t r).s = { { X.s with lastEffect := L1 } with lastEffect := L } := by rw [h, hL, h1]
    unfold Same
    rw [hs', hn, hn, h, hl1, e1, k5, List.map_append, List.map_append, m1, hl2,
      rated_nil (t := t) hret]
    simp only [List.map_append, List.nil_append, List.append_assoc]

<<<<<<< HEAD
theorem stays_attest {notices : State → List Effect} (hv : Valid s r) (ha : s.attests = true)
    (hret : (Case.stands s r == Retro) = false) (hst : (Case.stands s r == StepPhase) = false)
    (hnv : Case.stands s r ≠ Reviewing)
    (hn : ∀ (x : State) (L : Core.EffectID), notices { x with lastEffect := L } = notices x)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll (takenSt s t r) (notices (takenSt s t r).s)))) :
||||||| merged common ancestors
theorem stays_attest {notices : List Effect} (hv : Valid s r) (ha : s.attests = true)
    (hret : (Case.stands s r == Retro) = false) (hst : (Case.stands s r == StepPhase) = false)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll (takenSt s t r) notices))) :
=======
theorem stays_attest_unreviewed {notices : List Effect} (hv : Valid s r) (ha : s.attests = true)
    (hret : (Case.stands s r == Retro) = false) (hst : reviewsReportStep s r = false)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll (takenSt s t r) notices))) :
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    StaysAttest s t r (report s t r) notices := by
  obtain ⟨k1, k2, -, k4, k5, k6⟩ := takenSt_frame (t := t) hv.2 ha
<<<<<<< HEAD
  exact stays_attest_from hv hret hnv hn k1 k2 (takenSt_attestTaken hv.2 ha hst) k4 k5 k6 h
||||||| merged common ancestors
  exact stays_attest_from hv hret k1 k2 (takenSt_attestTaken hv.2 ha hst) k4 k5 k6 h
=======
  exact stays_attest_from hv hret k1 k2 (takenSt_attestTaken_unreviewed hv.2 ha hst) k4 k5 k6 h

theorem stays_attest {notices : List Effect} (hv : Valid s r) (ha : s.attests = true)
    (hret : (Case.stands s r == Retro) = false) (hst : (Case.stands s r == StepPhase) = false)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll (takenSt s t r) notices))) :
    StaysAttest s t r (report s t r) notices :=
  stays_attest_unreviewed hv ha hret (by simp [reviewsReportStep, hst]) h
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- A reviewer's completion on an attesting plan whose round answers nothing: the step leaves `Y`, rule 17's taken state
with its task's round cleared (`reviewBase`) but for the evidence, then the round it asks (`openRound`, which records
the round effect's id as the task's round, `RoundOn`). -/
theorem stays_attest_round {Y : Stepping} (hv : Valid s r) (ha : s.attests = true) (hV : Case.stands s r = Reviewing)
    (hY : EvidenceOnly (reviewBase s t r) Y)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (openRound Y (Case.index s r)))) :
    StaysAttest s t r (report s t r) (roundOf s t r) := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨k1, k2, -, k4, k5, k6⟩ := takenSt_frame (t := t) hc ha
  obtain ⟨L0, ev, hx⟩ := takenSt_attestTaken (t := t) hc ha (by rw [stands_beq hV]; decide)
  obtain ⟨hYe, hYs⟩ := hY
  have hlt' := takenSt_lt (t := t) hv ha
  have hYt : Y.s.tasks = putTask (takenSt s t r).s.tasks (Case.index s r)
      { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 } := by
    rw [hYs, reviewBase_s]
  have hN : NoTaskMoves s.tasks Y.s.tasks := by rw [hYt]; exact NoTaskMoves.round k6 _ _
  have hYo : Y.s.owed = owedLeft s r := by rw [hYs, reviewBase_s]; exact k2
  have hRL : roundList Y (Case.index s r) (worked s t r) = roundOf s t r Y.s := roundList_of hN hYo hV
  have hY0 : (Y.s.tasks.getD (Case.index s r) default).round = 0 := by rw [hYt, getD_putTask_self hlt']
  have h0 := endsNoRound_openRound (s := s) (r := r) (X := Y) (w := worked s t r) (fun _ _ => hY0)
  have hk0 : roundOf s t r Y.s = [] → roundIdOf Y (Case.index s r) (worked s t r) = 0 := fun he => by
    unfold roundIdOf
    rw [hRL, if_pos he]
    exact hY0
  rw [openRound_emitAll] at h
  rw [hRL] at h h0
  generalize roundIdOf Y (Case.index s r) (worked s t r) = k at h h0 hk0
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq Y (roundOf s t r Y.s)
  obtain ⟨l1, e1, m1⟩ := emitAll_app Y (roundOf s t r Y.s)
  generalize emitAll Y (roundOf s t r Y.s) = Z at h h0 h1 e1
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (withRound Z (Case.index s r) k) h0
  obtain ⟨l, hl1, hl2⟩ := tail_app (s := s) (t := t) (r := r) (withRound Z (Case.index s r) k) h0
  have hS : Settles (afterTaken s t r) (report s t r) := by rw [report_afterTaken hv.1]; rfl
  have hZt : Z.s.tasks = Y.s.tasks := by rw [h1]
  have hpre : (afterTaken s t r).s = { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }), lastEffect := L } := by
    rw [h, hL]; rfl
  have hNT : NoTaskMoves s.tasks (afterTaken s t r).s.tasks := by
    rw [hpre]
    show NoTaskMoves s.tasks
      (putTask Z.s.tasks (Case.index s r) { Z.s.tasks.getD (Case.index s r) default with round := k })
    rw [hZt]
    exact NoTaskMoves.round hN _ _
  have hro : roundOf s t r (afterTaken s t r).s = roundOf s t r Y.s := by
    rw [h, hL, roundOf_last]
    show roundOf s t r { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }) } = _
    rw [roundOf_round, h1, roundOf_last]
  refine ⟨afterTaken s t r, hS, ⟨⟨L, Y.s.evidence, ?_⟩, ?_⟩, ?_, ?_, ?_, hNT, ?_,
    fun hN' => settleFacts_of hS (nodup_of_noTaskMoves hNT hN')⟩
  · rw [hpre, h1, hYs, reviewBase_s, hx]
    rfl
  · unfold RoundOn
    rw [if_pos hV]
    refine ⟨k, fun he => hk0 (hro ▸ he), ?_⟩
    rw [hpre]
    show putTask Z.s.tasks (Case.index s r) { Z.s.tasks.getD (Case.index s r) default with round := k } = _
    rw [hZt, hYt, putTask_round_twice, hx]
  · rw [hpre, h1, hYs, reviewBase_s]; exact k4
  · rw [hpre, h1, hYs, reviewBase_s]; exact k1
  · rw [hpre, h1, hYs, reviewBase_s]; exact k2
  · unfold Same
    rw [hro, h, hl1]
    show (Z.effects ++ l).map unId = _
    rw [e1, hYe, reviewBase_effects, k5]
    simp only [List.map_append, m1, hl2, rated_nil (t := t) (by rw [stands_beq hV]; decide), List.nil_append,
      List.append_assoc]

/-- A reviewer's completion on an attesting plan whose round answers nothing after the reviewer's tell (`TellsOnly`):
the step leaves `X`, rule 17's taken state with its task's round cleared (`reviewBase`) but for the told records, then
the round it asks (`openRound`, `RoundOn`). -/
theorem stays_told_attest_round {X : Stepping} (hv : Valid s r) (ha : s.attests = true)
    (hV : Case.stands s r = Reviewing) (hX : TellsOnly (reviewBase s t r) X)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (openRound X (Case.index s r)))) :
    StaysToldAttest s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨k1, k2, -, k4, k5, k6⟩ := takenSt_frame (t := t) hc ha
  obtain ⟨L0, ev, hx⟩ := takenSt_attestTaken (t := t) hc ha (by rw [stands_beq hV]; decide)
  obtain ⟨⟨told, last, hXs⟩, ⟨msgs, hXe, hm⟩, -⟩ := hX
  have hlt' := takenSt_lt (t := t) hv ha
  have hXt : X.s.tasks = putTask (takenSt s t r).s.tasks (Case.index s r)
      { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 } := by
    rw [hXs, reviewBase_s]
  have hN : NoTaskMoves s.tasks X.s.tasks := by rw [hXt]; exact NoTaskMoves.round k6 _ _
  have hXo : X.s.owed = owedLeft s r := by rw [hXs, reviewBase_s]; exact k2
  have hRL : roundList X (Case.index s r) (worked s t r) = roundOf s t r X.s := roundList_of hN hXo hV
  have hX0 : (X.s.tasks.getD (Case.index s r) default).round = 0 := by rw [hXt, getD_putTask_self hlt']
  have h0 := endsNoRound_openRound (s := s) (r := r) (X := X) (w := worked s t r) (fun _ _ => hX0)
  have hk0 : roundOf s t r X.s = [] → roundIdOf X (Case.index s r) (worked s t r) = 0 := fun he => by
    unfold roundIdOf
    rw [hRL, if_pos he]
    exact hX0
  rw [openRound_emitAll] at h
  rw [hRL] at h h0
  generalize roundIdOf X (Case.index s r) (worked s t r) = k at h h0 hk0
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq X (roundOf s t r X.s)
  obtain ⟨l1, e1, m1⟩ := emitAll_app X (roundOf s t r X.s)
  generalize emitAll X (roundOf s t r X.s) = Z at h h0 h1 e1
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (withRound Z (Case.index s r) k) h0
  obtain ⟨l, hl1, hl2⟩ := tail_app (s := s) (t := t) (r := r) (withRound Z (Case.index s r) k) h0
  have hS : Settles (afterTaken s t r) (report s t r) := by rw [report_afterTaken hv.1]; rfl
  have hZt : Z.s.tasks = X.s.tasks := by rw [h1]
  have hpre : (afterTaken s t r).s = { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }), lastEffect := L } := by
    rw [h, hL]; rfl
  have hNT : NoTaskMoves s.tasks (afterTaken s t r).s.tasks := by
    rw [hpre]
    show NoTaskMoves s.tasks
      (putTask Z.s.tasks (Case.index s r) { Z.s.tasks.getD (Case.index s r) default with round := k })
    rw [hZt]
    exact NoTaskMoves.round hN _ _
  have hro : roundOf s t r (afterTaken s t r).s = roundOf s t r X.s := by
    rw [h, hL, roundOf_last]
    show roundOf s t r { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }) } = _
    rw [roundOf_round, h1, roundOf_last]
  refine ⟨afterTaken s t r, hS, ⟨⟨L, ev, told, ?_⟩, ?_⟩, ?_, ?_, ?_, hNT, ⟨msgs, ?_, hm⟩,
    fun hN' => settleFacts_of hS (nodup_of_noTaskMoves hNT hN')⟩
  · rw [hpre, h1, hXs, reviewBase_s, hx]
    rfl
  · unfold RoundOn
    rw [if_pos hV]
    refine ⟨k, fun he => hk0 (hro ▸ he), ?_⟩
    rw [hpre]
    show putTask Z.s.tasks (Case.index s r) { Z.s.tasks.getD (Case.index s r) default with round := k } = _
    rw [hZt, hXt, putTask_round_twice, hx]
  · rw [hpre, h1, hXs, reviewBase_s]; exact k4
  · rw [hpre, h1, hXs, reviewBase_s]; exact k1
  · rw [hpre, h1, hXs, reviewBase_s]; exact k2
  · unfold Same
    rw [hro, h, hl1]
    show (Z.effects ++ l).map unId = _
    rw [e1, hXe, reviewBase_effects, k5]
    simp only [List.map_append, m1, hl2, rated_nil (t := t) (by rw [stands_beq hV]; decide), List.nil_append,
      List.append_assoc]

/-- Group 5 on an attesting plan: a held implementation moves no task and tells the owner the pull request is at
another head. -/
theorem clause_held_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hh : HeldImplementation s r) : StaysAttest s t r (report s t r) (fun _ => [missingNotice s r]) := by
  obtain ⟨h, hg, ho, hd⟩ := hh
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  have hg' : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = true := by
    simp [hg, ho, hd]
  obtain ⟨fo, fi, fm, -⟩ := takenSt_fields (t := t) hc ha
<<<<<<< HEAD
  refine stays_attest hv ha (by rw [stands_beq h]; decide) (by rw [stands_beq h]; decide) (by rw [h]; decide)
    (fun _ _ => rfl) ?_
  rw [afterTaken_implementing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)]
  simp only [hg', ↓reduceIte]
  unfold tellPullRequestAtAnotherHead
||||||| merged common ancestors
  refine stays_attest hv ha (by rw [stands_beq h]; decide) (by rw [stands_beq h]; decide) ?_
  rw [afterTaken_implementing hc hl (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)]
  simp only [hg', ↓reduceIte]
  unfold tellPullRequestAtAnotherHead
=======
  have hpr : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
    rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide
  refine stays_attest_unreviewed hv ha
    (by rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide)
    (by simp [reviewsReportStep, h]) ?_
  rw [afterTaken_implementing hc hl hpr h]
  simp only [hg', ↓reduceIte, tellPullRequestAtAnotherHead]
  rw [heldHeadWords_completed]
  unfold heldHeadWords
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  rw [fo, fi, fm]
  rfl

/-- A valid report on an attesting plan that moves nothing: an implementation held while its pull request can still
change, a test or step with neither verdict, a review round still open, or a phase with no move; since S3 no report of a
stale step that runs again in place at its task's merge (`Case.rerun`, R5: LEGION 2026-12-17 23:31Z, point 2), which
`RerunOutcome` states. -/
def StillAttest (s : State) (t : Core.Time) (r : Report) : Prop :=
  reportImplements s r = true ∧ appliesImplementation s.pullRequest = false ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict ≠ VerdictPass ∧ r.verdict ≠ VerdictFail ∨
  Case.stands s r = Reviewing ∧
    (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundOpen ∨
  Case.stands s r ≠ Planning ∧ Case.stands s r ≠ Retro ∧ Case.stands s r ≠ Implementing ∧
    Case.stands s r ≠ Testing ∧ Case.stands s r ≠ StepPhase ∧ Case.stands s r ≠ Reviewing ∧ Case.rerun s r = false

instance (s : State) (t : Core.Time) (r : Report) : Decidable (StillAttest s t r) := by
  unfold StillAttest; infer_instance

/-- On an attesting plan, a valid report that moves nothing (`StillAttest`): nothing moves, nothing is told, and an
open review round opens the round (LEGION 2026-12-17 23:07Z). -/
theorem clause_still_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hs : StillAttest s t r) : StaysAttest s t r (report s t r) (roundOf s t r) := by
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
<<<<<<< HEAD
  rcases hs with ⟨h, hlm, hg⟩ | ⟨hT, hnp, hnf⟩ | ⟨h, hopen⟩ | ⟨hP, hR, hI, hTe, hSt, hV, hrr⟩
  · rw [roundOf_nil (by rw [h]; decide)]
    refine stays_attest hv ha (by rw [stands_beq h]; decide) (by rw [stands_beq h]; decide) (by rw [h]; decide)
      (fun _ _ => rfl) ?_
    rw [afterTaken_implementing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h]; decide)
      (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)]
||||||| merged common ancestors
  rcases hs with ⟨h, hlm, hg⟩ | ⟨hT, hnp, hnf⟩ | ⟨h, hopen⟩ | ⟨hP, hR, hI, hTe, hSt, hV⟩
  · rw [roundOf_nil (by rw [h]; decide)]
    refine stays_attest hv ha (by rw [stands_beq h]; decide) (by rw [stands_beq h]; decide) ?_
    rw [afterTaken_implementing hc hl (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)]
=======
  rcases hs with ⟨h, hlm, hg⟩ | ⟨hT, hnp, hnf⟩ | ⟨h, hopen⟩ | ⟨hP, hR, hI, hTe, hSt, hV⟩
  · rw [roundOf_nil (by rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide)]
    refine stays_attest_unreviewed hv ha
      (by rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide)
      (by simp [reviewsReportStep, h]) ?_
    rw [afterTaken_implementing hc hl
      (by rcases reportImplements_phases h with h' | h' <;> rw [h'] <;> decide) h]
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    have hg' : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = false := by
      simpa [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] using hg
    simp only [hg', hlm, Bool.false_eq_true, ↓reduceIte]
    rfl
  · rw [roundOf_nil (by rcases hT with h | h <;> rw [h] <;> decide)]
    have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hi : (Case.stands s r == Implementing) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
    have hret : (Case.stands s r == Retro) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
    obtain ⟨k1, k2, -, k4, k5, k6⟩ := stepTaken_attests (t := t) hc ha
<<<<<<< HEAD
    refine stays_attest_from hv hret (by rcases hT with h | h <;> rw [h] <;> decide) (fun _ _ => rfl) k1 k2
      (stepTaken_attestTaken hc ha) k4 k5 k6 ?_
    have hr : Case.rerun s r = false := by rcases hT with h | h <;> exact rerun_of_stands h (by decide)
    have hnv : (Case.stands s r == Reviewing) = false := by rcases hT with h | h <;> rw [stands_beq h] <;> decide
    rw [afterTaken_testing hc hl hr hnv hpl hi ht]
||||||| merged common ancestors
    refine stays_attest_from hv hret k1 k2 (stepTaken_attestTaken hc ha) k4 k5 k6 ?_
    rw [afterTaken_testing hc hl hpl hi ht]
=======
    refine stays_attest_from hv hret k1 k2 (stepTaken_attestTaken hc ha) k4 k5 k6 ?_
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    have hp' : (r.verdict == VerdictPass) = false := by simpa using hnp
    rw [afterTaken_testing hc hl hpl (reportImplements_failed hi hp') ht]
    have hf' : (r.verdict == VerdictFail) = false := by simpa using hnf
    simp only [hp', hf', Bool.false_eq_true, ↓reduceIte]
    rfl
  · have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
        (completedRow s t r) t).outcome = .roundOpen := by
      rw [reviewRound_reviewBase]; exact RoundRules.copy_outcome hopen
    refine stays_attest_round hv ha h ⟨rfl, rfl⟩ ?_
    rw [afterTaken_reviewing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h, stands_beq h]; decide)
      (by rw [stands_beq h]; decide) (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      settleRound_open hout, roundOpens_completion]
  · rw [roundOf_nil hV]
    refine stays_attest hv ha (by simpa using hR) (by simpa using hSt) hV (fun _ _ => rfl) ?_
    rw [afterTaken_other hc hl hrr (by simp [hP, hR]) (by simpa using hI) (by simp [hTe, hSt]) (by simpa using hV)]
    rfl

def attestingRound (s : State) (t : Core.Time) (r : Report) : Round :=
  reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t

/-- `StuckToldBefore` on an attesting plan, of the round the step reads once rule 17 took the report (R4: on a cause
other than the merge state, told from the marks, N2, LEGION 2026-12-17 23:05Z). -/
def AttestingStuckToldBefore (s : State) (t : Core.Time) (r : Report) : Prop :=
  let rd := attestingRound s t r
  if rd.cause = .stuckMergeState then toldBefore (takenSt s t r).s (completedRow s t r) rd = true
  else stuckOtherSends (takenSt s t r) (completedRow s t r) rd = false

/-- `StuckTells` on an attesting plan (R4, as `AttestingStuckToldBefore`). -/
def AttestingStuckTells (s : State) (t : Core.Time) (r : Report) : Prop :=
  let rd := attestingRound s t r
  if rd.cause = .stuckMergeState then toldBefore (takenSt s t r).s (completedRow s t r) rd = false
  else stuckOtherSends (takenSt s t r) (completedRow s t r) rd = true

/-- On an attesting plan, the reviewer's completion whose round is stuck: what clause 11 states, before the
attestations settle, then they settle. The stepping before the settle is rule 17's taken state on an attesting plan
(`AttestTaken`) but for the decisions the stuck round marks (doc.go:744-755, `RowsMarked`, `LinkedMarked`), the last
effect id and its task's round, which the completion cleared and the round it asks writes (`RoundOn`, INFRA-6532 spec
R7 revised 2026-12-19): every other field is as it was, MergerOwed, Receipts and the agent waits among them
(doc.go:112-113). After the stuck tells come the round, read in the stepping the step leaves (`roundOf`), and the
deferred technical read's read of GitHub's merge state (`waitRead`, R3). -/
def StuckAttestWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧
    ((∃ L ev rows linked,
      { pre.s with tasks := joinedTasks s r } =
        { TakenState s t r L with evidence := ev, tasks := joinedTasks s r, rows := rows, linked := linked } ∧
      RowsMarked s t r rows ∧ LinkedMarked s.linked linked) ∧ RoundOn s t r (joinedTasks s r) pre.s) ∧
    pre.s.movedAt = t ∧ pre.s.runs = s.runs ∧ pre.s.owed = owedLeft s r ∧ NoTaskMoves s.tasks pre.s.tasks ∧
    (∃ l, Same pre.effects (closes s r ++ l ++ roundOf s t r pre.s ++ waitRead s t r) ∧
      (∀ f ∈ l, StuckTell (takenSt s t r).s (reviewTask s t r) f) ∧
      (AttestingStuckToldBefore s t r → l = []) ∧
      (AttestingStuckTells s t r → ∃ f ∈ l, IsStuckNotice (takenSt s t r).s (reviewTask s t r) f)) ∧
    ((s.tasks.map (·.id)).Nodup → SettleFacts pre out)

/-- `StuckAttestWith` with the copy's settle (`Settles`). -/
abbrev StuckAttest := StuckAttestWith Settles

/-- The rows the taken step leaves on an attesting plan, off a step's phase: rule 17's. -/
theorem takenSt_rows_review (hc : Case.current s r = true) (ha : s.attests = true)
    (hR : Case.stands s r = Reviewing) :
    (takenSt s t r).s.rows = takenRows s t r ∧ completedRow s t r ∈ (takenSt s t r).s.rows := by
  obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
  have hn : ¬ (Case.current s r = true ∧ Case.stands s r = StepPhase) := by
    rintro ⟨-, h'⟩; rw [hR] at h'; exact absurd h' (by decide)
  have h1 : (takenSt s t r).s.rows = takenRows s t r := by
    rw [hE]
    simp only [takenRows, hn, ↓reduceIte]
    rfl
  refine ⟨h1, ?_⟩
  rw [h1]
  simp only [takenRows, hn, ↓reduceIte]
  exact mem_putRow_self _ _

/-- On an attesting plan, the reviewer's completion whose round is stuck tells only the reviewer's message and the
owner's review-stuck notice; no task moves. Its round settles from rule 17's taken step with its task's round cleared
(`reviewBase`). -/
theorem clause_stuck_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hR : Case.stands s r = Reviewing)
    (hround : (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome = .roundStuck) :
    StuckAttest s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  have hm := afterTaken_reviewing (t := t) hc hl (rerun_of_stands hR (by decide))
    (by rw [stands_beq hR, stands_beq hR]; decide) (by rw [stands_beq hR]; decide)
    (by rw [stands_beq hR, stands_beq hR]; decide) (by rw [stands_beq hR]; decide)
  have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r) t).outcome = .roundStuck := by
    rw [reviewRound_reviewBase]; exact hround
  rw [settleRound_stuck hout, roundOpens_completion, reviewRound_reviewBase] at hm
  obtain ⟨k1, k2, -, k4, k5, k6⟩ := takenSt_frame (t := t) hc ha
  obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
  obtain ⟨hR', hrow⟩ := takenSt_rows_review (t := t) hc ha hR
  have hlt' := takenSt_lt (t := t) hv ha
  have hS : StuckSettles (reviewBase s t r) (reviewTask s t r)
      (if (attestingRound s t r).cause = .stuckMergeState then
        tellStuckMergeState (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r)
          byCompletion
      else stuckRound (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r) byCompletion)
      (AttestingStuckToldBefore s t r) (AttestingStuckTells s t r) := by
    unfold AttestingStuckToldBefore AttestingStuckTells
    by_cases hcm : (attestingRound s t r).cause = .stuckMergeState
    · simp only [hcm, ↓reduceIte]
      rw [← toldBefore_clear (takenSt s t r) (Case.index s r)]
      exact tellStuckMergeState_tells _ _ _ _
    · simp only [hcm, ↓reduceIte]
      rw [← stuckOtherSends_clear (takenSt s t r) (Case.index s r)]
      exact stuckOther_exact _ _ _ _
  have hY : SettlesMarked (reviewBase s t r)
      (if (attestingRound s t r).cause = .stuckMergeState then
        tellStuckMergeState (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r)
          byCompletion
      else stuckRound (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r) byCompletion)
      (completedRow s t r) := by
    split
    · exact tellStuckMergeState_marks _ _ _ _
    · exact stuckOther_marks _ _ _ _ (by rw [reviewBase_s]; exact hrow)
  replace hm : afterTaken s t r = readStep s t r (rateStep s t r (openRound
      (if (attestingRound s t r).cause = .stuckMergeState then
        tellStuckMergeState (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r)
          byCompletion
      else stuckRound (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r) byCompletion)
        (Case.index s r))) := hm
  generalize (if (attestingRound s t r).cause = .stuckMergeState then
        tellStuckMergeState (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r)
          byCompletion
      else stuckRound (reviewBase s t r) (reviewTask s t r) (completedRow s t r) (attestingRound s t r) byCompletion) = Y
    at hm hS hY
  obtain ⟨⟨f1, -, f3, -, -, -, -⟩, l, hl1, hall, hsilence, hnotice⟩ := hS
  obtain ⟨L0, rows, linked, hYs, hrows, hlinked⟩ := hY
<<<<<<< HEAD
  have hBrows : (reviewBase s t r).s.rows = takenRows s t r := by rw [reviewBase_s]; exact hR'
  have hBlinked : (reviewBase s t r).s.linked = s.linked := by rw [reviewBase_s, hE]; rfl
  rw [hBrows] at hrows
  rw [hBlinked] at hlinked
  have hYt : Y.s.tasks = putTask (takenSt s t r).s.tasks (Case.index s r)
      { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 } := by
    rw [f1, reviewBase_s]
  have hN : NoTaskMoves s.tasks Y.s.tasks := by rw [hYt]; exact NoTaskMoves.round k6 _ _
  have hYo : Y.s.owed = owedLeft s r := by rw [f3, reviewBase_s]; exact k2
  have hRL : roundList Y (Case.index s r) (worked s t r) = roundOf s t r Y.s := roundList_of hN hYo hR
  have hY0 : (Y.s.tasks.getD (Case.index s r) default).round = 0 := by rw [hYt, getD_putTask_self hlt']
  have h0 := endsNoRound_openRound (s := s) (r := r) (X := Y) (w := worked s t r) (fun _ _ => hY0)
  have hk0 : roundOf s t r Y.s = [] → roundIdOf Y (Case.index s r) (worked s t r) = 0 := fun he => by
    unfold roundIdOf
    rw [hRL, if_pos he]
    exact hY0
  rw [openRound_emitAll] at hm
  rw [hRL] at hm h0
  generalize roundIdOf Y (Case.index s r) (worked s t r) = k at hm h0 hk0
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq Y (roundOf s t r Y.s)
  obtain ⟨l1, e1, m1⟩ := emitAll_app Y (roundOf s t r Y.s)
  generalize emitAll Y (roundOf s t r Y.s) = Z at hm h0 h1 e1
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (withRound Z (Case.index s r) k) h0
  obtain ⟨l2, e2, m2⟩ := tail_app (s := s) (t := t) (r := r) (withRound Z (Case.index s r) k) h0
||||||| merged common ancestors
  obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
  have hR' : (takenSt s t r).s.rows = takenRows s t r := by
    rw [hE]
    have hn : ¬ (Case.current s r = true ∧ Case.stands s r = StepPhase) := by
      rintro ⟨-, h'⟩; rw [hR] at h'; exact absurd h' (by decide)
    simp only [takenRows, hn, ↓reduceIte]
    rfl
  have hlk : (takenSt s t r).s.linked = s.linked := by rw [hE]; rfl
  rw [hR'] at hrows
  rw [hlk] at hlinked
  have hT : NoTaskMoves s.tasks Y.s.tasks := by unfold NoTaskMoves; rw [f1]; exact k6
  rw [openRound_emitAll, roundList_of hT (f3.trans k2) hR] at hm
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq Y (roundOf s t r)
  obtain ⟨l1, e1, m1⟩ := emitAll_app Y (roundOf s t r)
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (emitAll Y (roundOf s t r))
  obtain ⟨l2, e2, m2⟩ := tail_app (s := s) (t := t) (r := r) (emitAll Y (roundOf s t r))
=======
  obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
  have hR' : (takenSt s t r).s.rows = takenRows s t r := by
    rw [hE]
    have hs : (Case.stands s r == StepPhase) = false := by rw [hR]; decide
    have hn : reviewsReportStep s r = false := by simp only [reviewsReportStep, hs, Bool.false_and]
    simp only [takenRows, hn, Bool.false_eq_true, and_false, ↓reduceIte]
    rfl
  have hlk : (takenSt s t r).s.linked = s.linked := by rw [hE]; rfl
  rw [hR'] at hrows
  rw [hlk] at hlinked
  have hT : NoTaskMoves s.tasks Y.s.tasks := by unfold NoTaskMoves; rw [f1]; exact k6
  rw [openRound_emitAll, roundList_of hT (f3.trans k2) hR] at hm
  obtain ⟨⟨L1, h1⟩, -, -⟩ := emitAll_eq Y (roundOf s t r)
  obtain ⟨l1, e1, m1⟩ := emitAll_app Y (roundOf s t r)
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (emitAll Y (roundOf s t r))
  obtain ⟨l2, e2, m2⟩ := tail_app (s := s) (t := t) (r := r) (emitAll Y (roundOf s t r))
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  have hS' : Settles (afterTaken s t r) (report s t r) := by rw [report_afterTaken hv.1]; rfl
  have hZt : Z.s.tasks = Y.s.tasks := by rw [h1]
  have hpre : (afterTaken s t r).s = { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }), lastEffect := L } := by
    rw [hm, hL]; rfl
  have hNT : NoTaskMoves s.tasks (afterTaken s t r).s.tasks := by
    rw [hpre]
    show NoTaskMoves s.tasks
      (putTask Z.s.tasks (Case.index s r) { Z.s.tasks.getD (Case.index s r) default with round := k })
    rw [hZt]
    exact NoTaskMoves.round hN _ _
  have hro : roundOf s t r (afterTaken s t r).s = roundOf s t r Y.s := by
    rw [hm, hL, roundOf_last]
    show roundOf s t r { Z.s with tasks := (putTask Z.s.tasks (Case.index s r)
      { Z.s.tasks.getD (Case.index s r) default with round := k }) } = _
    rw [roundOf_round, h1, roundOf_last]
  refine ⟨afterTaken s t r, hS', ⟨⟨L, ev, rows, linked, ?_, hrows, hlinked⟩, ?_⟩, ?_, ?_, ?_, hNT,
    ⟨l, ?_, fun f hf => ?_, hsilence, fun hT => ?_⟩, fun hN' => settleFacts_of hS' (nodup_of_noTaskMoves hNT hN')⟩
  · rw [hpre, h1, hYs, reviewBase_s, hE]
    rfl
  · unfold RoundOn
    rw [if_pos hR]
    refine ⟨k, fun he => hk0 (hro ▸ he), ?_⟩
    rw [hpre]
    show putTask Z.s.tasks (Case.index s r) { Z.s.tasks.getD (Case.index s r) default with round := k } = _
    rw [hZt, hYt, putTask_round_twice, hE]
  · rw [hpre, h1, hYs, reviewBase_s]; exact k4
  · rw [hpre, h1, hYs, reviewBase_s]; exact k1
  · rw [hpre, h1, hYs, reviewBase_s]; exact k2
  · unfold Same
    rw [hro, hm, e2]
    show (Z.effects ++ l2).map unId = _
    rw [e1, hl1, reviewBase_effects, k5]
    simp only [List.map_append, m1, m2, rated_nil (t := t) (by rw [stands_beq hR]; decide), List.nil_append,
      List.append_assoc]
  · have h' := hall f hf
    rwa [stuckTell_clear] at h'
  · obtain ⟨f, hf, h'⟩ := hnotice hT
    rw [isStuckNotice_clear] at h'
    exact ⟨f, hf, h'⟩

/-- On an attesting plan, a deferred technical read whose round, as the step reads it once rule 17 took the report,
is stuck undecided on the issue's own pull request. -/
def DeferredRoundAttest (s : State) (t : Core.Time) (r : Report) : Prop :=
  deferredRead s t r = true ∧
  (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundStuck ∧
  (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).2.1 = .stuckUndecided ∧
  (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).2.2 = 0

instance (s : State) (t : Core.Time) (r : Report) : Decidable (DeferredRoundAttest s t r) := by
  unfold DeferredRoundAttest; infer_instance

/-- Group 3 on an attesting plan: a deferred technical read moves no task, opens the round (LEGION 2026-12-17
23:07Z) and tells nothing else but the deferred technical read's read of GitHub's merge state (`waitRead`, R3). -/
theorem clause_defer_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hd : DeferredRoundAttest s t r) : StaysAttest s t r (report s t r) (roundOf s t r) := by
  obtain ⟨hdr, hround, hcause, hother⟩ := hd
  replace hround := RoundRules.copy_outcome hround
  replace hcause := RoundRules.copy_cause hcause
  replace hother := RoundRules.copy_other hother
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  have hdr' := hdr
  simp only [deferredRead, technicalReadOwed, reviewedConflictingHead, hc, Bool.true_and, Bool.and_eq_true,
    Bool.not_eq_true', beq_iff_eq, bne_iff_ne, ne_eq] at hdr'
  obtain ⟨⟨⟨-, hstand⟩, ⟨⟨⟨hopen, -⟩, hrec⟩, -⟩, -⟩, -⟩ := hdr'
  have h : Case.stands s r = Reviewing := hstand
  have hm := afterTaken_reviewing (t := t) hc hl (rerun_of_stands h (by decide))
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
  have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r) t).outcome = .roundStuck := by
    rw [reviewRound_reviewBase]; exact hround
  rw [settleRound_stuck hout, roundOpens_completion, reviewRound_reviewBase] at hm
  replace hm : afterTaken s t r = readStep s t r (rateStep s t r (openRound
      (if (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).cause = .stuckMergeState then
        tellStuckMergeState (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
          (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t) byCompletion
      else stuckRound (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
        (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t) byCompletion)
        (Case.index s r))) := hm
  have hnm : (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).cause ≠ .stuckMergeState := by
    rw [hcause]; decide
  simp only [hnm, ↓reduceIte] at hm
  obtain ⟨-, -, -, hpr⟩ := takenSt_fields (t := t) hc ha
  have hdef : (completedRow s t r).decision.deferred = deferredStuck s.pullRequest (ratedRow s t r) := by
    simp only [completedRow, hdr, ↓reduceIte]
  have hso : stuckRound (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
      (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t) byCompletion = reviewBase s t r := by
    have h1 : ¬ (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).other > 0 := by omega
    have h2 : ((reviewBase s t r).s.pullRequest.state != "") = true := by
      rw [reviewBase_s]
      show ((takenSt s t r).s.pullRequest.state != "") = true
      rw [hpr, hopen]; decide
    have h3 : ((completedRow s t r).decision.deferred != default) = true := by
      rw [hdef, bne_iff_ne]
      intro he
      have := congrArg DeferredStuck.record he
      exact hrec this
    have h4 : deferredFor (completedRow s t r) (reviewBase s t r).s.pullRequest = true := by
      rw [reviewBase_s]
      show deferredFor (completedRow s t r) (takenSt s t r).s.pullRequest = true
      rw [hpr]
      simp only [deferredFor, hdef, deferredStuck, hopen, beq_self_eq_true, Bool.and_true]
      simp only [completedRow, hdr, ↓reduceIte, beq_self_eq_true, Bool.and_self]
    have h5 : ((reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).cause == .stuckUndecided)
        = true := by rw [hcause]; rfl
    unfold stuckRound
    simp only [h1, h2, h3, h4, h5, byCompletion_answer, Bool.not_false, Bool.true_and, Bool.and_true, ↓reduceIte,
      Id.run_pure, Id.run_bind]
  rw [hso] at hm
  exact stays_attest_round hv ha h ⟨rfl, rfl⟩ hm

end



/-! ## Attesting plans: a fail -/

/-- The review's rejection of its round, recorded on the attesting plan (`rejectedAttestation`), from the taken step
with the task's round cleared (`reviewBase`). -/
def reviewRejects (s : State) (t : Core.Time) (r : Report) : Bool × Stepping :=
  rejectedAttestation (reviewBase s t r) (reviewTask s t r) (completedRow s t r)

theorem keepAttestations_attests (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.attests = st.s.attests := by
  have hE : (keepEvidence st kept).s.attests = st.s.attests := by
    unfold keepEvidence
    refine forIn_yields (fun x : Stepping => x.s.attests = st.s.attests) _ ?_ kept st rfl
    intro _ x hx
    exact ⟨_, rfl, hx⟩
  rw [keepAttestations_eq]
  split
  · exact hE
  · exact hE

section
variable {s : State} {t : Core.Time} {r : Report}

theorem returnWork_returned {st st' : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : returnAttested st ti c = (true, st')) :
    returnWork st ti rt c reason n w =
      if (st.s.tasks.getD ti default).wait == WaitAttestation then st'
      else (emit st' { (default : Effect) with
        kind := EffectEndStep
        step := { w with result := ResultFailed } }).2 := by
  unfold returnWork
  simp only [Bool.false_eq_true, ↓reduceIte, h]
  cases (st.s.tasks.getD ti default).wait == WaitAttestation <;> simp

theorem returnWork_returned_shape {st st' : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : returnAttested st ti c = (true, st')) :
    ∃ last, (returnWork st ti rt c reason n w).s = { st'.s with lastEffect := last } ∧
      (returnWork st ti rt c reason n w).effects = st'.effects ++
        (if (st.s.tasks.getD ti default).wait == WaitAttestation then []
         else [{ endStepOf { w with result := ResultFailed } with id := st'.s.lastEffect + 1 }]) := by
  rw [returnWork_returned h]
  split
  · exact ⟨_, rfl, by simp⟩
  · exact ⟨_, rfl, rfl⟩

/-- A rejected round of a task not on main that runs no review step again at its merge, on an attesting plan: the
return where the rejection of the inputs holds, else the reviewer's tell and the round (`roundOpens`). -/
theorem settleRound_rejectedK {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hm : onMain (st.s.tasks.getD ti default) = false)
    (hrr : reviewRerun (st.s.tasks.getD ti default) = false)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row by_ at' c n w =
      if (rejectedAttestation st (st.s.tasks.getD ti default) row).1 = true then
        returnWork (rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti 0 c
          (reviewRound st.s (st.s.tasks.getD ti default) row at').body n w
      else roundOpens (tellRejection (rejectedAttestation st (st.s.tasks.getD ti default) row).2
        (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at').other by_) ti by_ := by
  unfold settleRound
  simp only [hr, hm, hrr, beq_self_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, Bool.false_eq_true]
  generalize rejectedAttestation st (st.s.tasks.getD ti default) row = p
  obtain ⟨b, st'⟩ := p
  cases b <;> rfl

end



/-! ## Attesting plans: the return of a fail -/

/-- The return of a valid fail from the stepping `B` (doc.go "To return"): `T` returns to its place (`targetOf`), its
pass count raised, and the place entered moved back, from `B` once `T` left its place for another (`LeavesFor`); after
the run's end, the deferred technical read's read of GitHub's merge state (`waitRead`, R3). -/
def ReturnsFrom (B : Stepping) (i : Nat) (rt : Int64) (reason : String) (s : State) (t : Core.Time)
    (r : Report) (s' : State) (effs : List Effect) : Prop :=
  let T := B.s.tasks.getD i default
  let n := targetOf T rt
  let tail := endStepOf { worked s t r with result := ResultFailed, returnedTo := n } :: rated s t r ++ waitRead s t r
  EntersFrom (LeavesFor B T n) s t r s' effs { T with wait := "", state := TaskRunning, «at» := n, pass := T.pass + 1 }
    true reason tail

/-- On an attesting plan, a valid fail: a test or step fail, or a review round the reviewer rejects whose rejection of
its inputs holds (`rejectedAttestation`). -/
def FailedAttest (s : State) (t : Core.Time) (r : Report) : Prop :=
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictFail ∨
  Case.stands s r = Reviewing ∧
    (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundRejected ∧
    (reviewRejects s t r).1 = true

instance (s : State) (t : Core.Time) (r : Report) : Decidable (FailedAttest s t r) := by
  unfold FailedAttest; infer_instance

/-- The stepping a fail returns from: the taken step with the head a step read, or with the review's rejection
recorded. -/
def failBase (s : State) (t : Core.Time) (r : Report) : Stepping :=
  if Case.stands s r = Reviewing then (reviewRejects s t r).2 else stepTaken s t r

/-- The reason a returned task names: the rejected round's body. -/
def failReason (s : State) (t : Core.Time) (r : Report) : String :=
  if Case.stands s r = Reviewing then
    (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).body
  else ""

/-- The fail's task as the stepping it returns from holds it. -/
def failTask (s : State) (t : Core.Time) (r : Report) : Task := (failBase s t r).s.tasks.getD (Case.index s r) default

/--
The return of the failed input `id` from the stepping `B`, for the attesting task `t` whose row at its place is `row`
(doc.go "To return"): an input that is not revocable (its steps did not pass, or its work is on main by its own pull
request, `revocable`) or has no implementing place stays as it is. Else it leaves its place for its last implementing
place (`LeavesFor`: to another place, each start still owed to it at its own is mooted no longer wanted, LEGION
2026-12-19 04:37:14Z), moves there, running, its wait cleared and its pass count raised, and its owed reruns left
behind (S3: a return out of the merge leaves them, Q2; the copy's `returnInput`, as LEGION's 16:54Z rule for the
rejoin), and that place is entered moved back with no notice told (`Entry`, whose cases are the owe, the agent wait,
the children wait, the retro hold and the merge). Of that entry's effects only the last `owe_task` or `await_agent` of
the input changes, to carry why it failed (`FailureMark`). The allocator and the agent waits are left to the effects.
-/
def InputReturn (B : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (s' : State) (effs : List Effect) : Prop :=
  let k := (taskIndex B.s.tasks id).1
  let input := B.s.tasks.getD k default
  let moved := { input with «at» := lastImplementation input, state := TaskRunning, wait := "",
                            pass := input.pass + 1, reruns := [] }
  let why : FailedInput := { task := t.id, place := t.«at», input := id, head := input.passedHead,
                             reviewHead := row.decision.head, reviewBody := row.decision.body }
  let L := LeavesFor B input (lastImplementation input)
  (revocable input = false ∨ lastImplementation input = 0 → s' = B.s ∧ effs = B.effects) ∧
  (revocable input = true → lastImplementation input ≠ 0 →
    ∃ s1 entered,
      Entry L k moved true carried "" default [] s1 (L.effects ++ entered) ∧
      FailureMark (L.effects ++ entered) effs L.effects.length id why ∧
      ∃ last ws, s' = { s1 with lastEffect := last, agentWaiters := ws })

/-- The returns of the failed inputs `ids` in turn, from `B` to `R`, at `B`'s time. -/
def InputReturns (t : Task) (row : Row) (carried : Handoff) :
    List String → Stepping → Stepping → Prop
  | [], B, R => R.s = B.s ∧ R.effects = B.effects
  | id :: ids, B, R => ∃ s' effs, InputReturn B t row carried id s' effs ∧
      InputReturns t row carried ids { s := s', effects := effs, «at» := B.«at» } R

/-- The inputs return (doc.go "To return"): `T` waits for its attestation at its place, each failed input that is
revocable is back at its last implementing place, every other task as it was. In order: `T` waits, withdrawing the
starts still owed at its place (`WithdrawsAt`, LEGION 2026-12-16 17:05Z), the tasks that need a failed input whose work
is not on main are told its failed head (an input on main is told to nobody: main's `returnable`,
`workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1), each failed input is returned
(`InputReturns`), and the run `T` left ends unless `T` already waited for attestation; then the attestations settle. -/
def ReturnsInputsWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  let B := failBase s t r
  let i := Case.index s r
  let T := B.s.tasks.getD i default
  let row := rowAt B.s.rows T.id T.«at» (stepAt T T.«at»).1.role
  let failed := failedOf B i
  ∃ pre : Stepping, S pre out ∧ pre.s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    pre.s.movedAt = t ∧ pre.s.tasks.map (·.id) = s.tasks.map (·.id) ∧
    (pre.s.tasks.getD i default).wait = WaitAttestation ∧ (pre.s.tasks.getD i default).«at» = (s.tasks.getD i default).«at» ∧
    (∀ j, j ≠ i → (∀ id ∈ failed, (B.s.tasks.getD j default).id ≠ id) → pre.s.tasks.getD j default = B.s.tasks.getD j default) ∧
    (∀ id ∈ failed, revocable (B.s.tasks.getD (taskIndex B.s.tasks id).1 default) = true →
      lastImplementation (B.s.tasks.getD (taskIndex B.s.tasks id).1 default) ≠ 0 →
      (pre.s.tasks.getD (taskIndex B.s.tasks id).1 default).«at» =
        lastImplementation (B.s.tasks.getD (taskIndex B.s.tasks id).1 default)) ∧
    ∃ F R : Stepping, F.«at» = B.«at» ∧
      (∃ told ra last O, F.s = { B.s with
        tasks := B.s.tasks.set i { T with wait := WaitAttestation }, told, runningAgents := ra, lastEffect := last,
        owed := O }) ∧
      (∃ moots tells, F.effects = B.effects ++ moots ++ tells ∧ WithdrawsAt T B.s.owed F.s.owed moots ∧
        ∀ f ∈ tells, f.kind = EffectTell ∧ ∃ id ∈ failed, onMain (taskOf F.s.tasks id).1 = false ∧
        f.tell.why = inputHeadWords id B.s.issue "failed" (evidenceOf B.s.evidence id T.id T.«at»).1.readHead
          (evidenceOf B.s.evidence id T.id T.«at»).1.sourceHead f.tell.task) ∧
      InputReturns T row (carried s t r) failed F R ∧
      (∃ L, pre.s = { R.s with lastEffect := L }) ∧
      ∃ l, pre.effects = R.effects ++
          (if T.wait == WaitAttestation then []
           else [{ endStepOf { worked s t r with result := ResultFailed } with id := R.s.lastEffect + 1 }]) ++ l ∧
        Same l (rated s t r ++ waitRead s t r)

/-- `ReturnsInputsWith` with the copy's settle (`Settles`). -/
abbrev ReturnsInputs := ReturnsInputsWith Settles

/-- The failed inputs held (doc.go "To return", while a task verifies: nothing returns an input, LEGION's rule and ruling
(a); main's release returns only a passed input, `workflow/attestation.go:448-449` at legion-v30.25.4): the report's
answer is the settle of a stepping whose every task keeps its id, state and place, so no input goes back. -/
def HoldsInputsWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧ pre.s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    pre.s.movedAt = t ∧ pre.s.tasks.map idStatePlace = (failBase s t r).s.tasks.map idStatePlace

/-- `HoldsInputsWith` with the copy's settle (`Settles`). -/
abbrev HoldsInputs := HoldsInputsWith Settles

theorem taskIndex_getD_self {l : List Task} {id : String} (hne : l ≠ []) :
    (taskIndex l (l.getD (taskIndex l id).1 default).id).1 = (taskIndex l id).1 ∧ (taskIndex l id).1 < l.length := by
  cases hf : (taskIndex l id).2
  · have h0 : (taskIndex l id).1 = 0 := by
      have he := taskIndex_eq_proof l id
      revert hf
      rw [he]
      split <;> simp
    obtain ⟨x, xs, rfl⟩ := List.exists_cons_of_ne_nil hne
    rw [h0]
    refine ⟨?_, by simp⟩
    rw [taskIndex_eq_proof]
    simp [List.findIdx?_cons]
  · obtain ⟨hlt, hid⟩ := taskIndex_found_proof hf
    rw [hid]
    exact ⟨rfl, hlt⟩

theorem returnedInput_id (s : State) (id : String) :
    (returnedInput s id).id = (s.tasks.getD (taskIndex s.tasks id).1 default).id := rfl

theorem tellState_emit {st p : Stepping} {e : Effect} {told' : Told}
    (h : (∃ told L, p.s = { st.s with told, lastEffect := L }) ∧ p.«at» = st.«at») :
    (∃ told L, (emit { p with s.told := putTold p.s.told told' } e).2.s = { st.s with told, lastEffect := L }) ∧
      (emit { p with s.told := putTold p.s.told told' } e).2.«at» = st.«at» := by
  obtain ⟨⟨told, L, hp⟩, ha⟩ := h
  rcases p with ⟨ps, pe, pa⟩
  simp only at hp ha
  subst hp
  exact ⟨⟨_, _, rfl⟩, ha⟩

theorem tellInputHead_state (st : Stepping) (input source verdict head : String) :
    (∃ told L, (tellInputHead st input source verdict head).s = { st.s with told, lastEffect := L }) ∧
      (tellInputHead st input source verdict head).«at» = st.«at» := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun p : Stepping => (∃ told L, p.s = { st.s with told, lastEffect := L }) ∧
    p.«at» = st.«at») ⟨⟨st.s.told, st.s.lastEffect, rfl⟩, rfl⟩ ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | exact tellState_emit h

theorem failedTells_state (st : Stepping) (t : Task) (l : List String) :
    (∃ told L, (failedTells st t l).s = { st.s with told, lastEffect := L }) ∧
      (failedTells st t l).«at» = st.«at» := by
  induction l generalizing st with
  | nil => exact ⟨⟨st.s.told, st.s.lastEffect, rfl⟩, rfl⟩
  | cons id ids ih =>
    rw [failedTells_cons]
    obtain ⟨⟨told, L, h1⟩, h2⟩ := tellInputHead_state st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead
      "failed" (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    obtain ⟨⟨told', L', h1'⟩, h2'⟩ := ih (tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead
      "failed" (evidenceOf st.s.evidence id t.id t.«at»).1.readHead)
    refine ⟨⟨told', L', ?_⟩, h2'.trans h2⟩
    rw [h1', h1]

/-- `waitAttestation` puts the task waiting at its index and withdraws, as `WithdrawsAt`, the starts still owed at its
place, emitting their moots after the effects it was handed; nothing else of the state changes but the running agents
and the last effect id. -/
theorem waitAttestation_state (st : Stepping) (ti : Nat) :
    (∃ ra L O, (waitAttestation st ti).s = { st.s with
      tasks := st.s.tasks.set ti { st.s.tasks.getD ti default with wait := WaitAttestation }, runningAgents := ra,
      lastEffect := L, owed := O }) ∧
      (∃ moots, (waitAttestation st ti).effects = st.effects ++ moots ∧
        WithdrawsAt (st.s.tasks.getD ti default) st.s.owed (waitAttestation st ti).s.owed moots) ∧
      (waitAttestation st ti).«at» = st.«at» := by
  obtain ⟨moots, he, hw, ⟨tasks, ra, L, O, hs⟩, ht, hat⟩ := waitAttestation_withdraws st ti
  refine ⟨⟨ra, L, O, ?_⟩, ⟨moots, he, hw⟩, hat⟩
  rw [← ht, hs]

set_option maxHeartbeats 1000000 in
/-- One failed input's return in the copy is the input's return the statement describes. -/
theorem inputReturn_step (p : Stepping) (t : Task) (row : Row) (c : Handoff) (id : String) :
    InputReturn p t row c id (returnInputStep p t row c id).s (returnInputStep p t row c id).effects ∧
      (returnInputStep p t row c id).«at» = p.«at» := by
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p t row c id hc]
    refine ⟨⟨fun _ => ⟨rfl, rfl⟩, fun hp hl => ?_⟩, rfl⟩
    rw [hp] at hc
    simp only [Bool.not_true, Bool.false_or, beq_iff_eq] at hc
    exact absurd hc hl
  · have hmove : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
        lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = false := by simpa using hc
    have hgoes : revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = true ∧
        lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0 := by
      simpa using hmove
    have hne : p.s.tasks ≠ [] := by
      rintro h
      have hg := hgoes.1
      rw [h, List.getD_nil] at hg
      exact absurd hg (by decide)
    obtain ⟨hti, hlt⟩ := taskIndex_getD_self (id := id) hne
    have hid := returnedInput_id p.s id
    obtain ⟨entered, marked, he, hfm, hef⟩ := returnInputStep_effects p t row c id hmove
    simp only [leftFrom_leavesFor] at he hfm
    have hstate : ∃ L ws, (returnInputStep p t row c id).s =
        { (enter { LeavesFor p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
              (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) with
            s.tasks := putTask (LeavesFor p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
              (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))).s.tasks
              (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
            (returnedInput p.s id) true c "" default).s with lastEffect := L, agentWaiters := ws } ∧
        (returnInputStep p t row c id).«at» = p.«at» := by
      rw [returnInputStep_moved p t row c id hmove]
      dsimp only
      simp only [leftFrom_leavesFor]
      generalize hLd : LeavesFor p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) = Lq
      have hLa : Lq.«at» = p.«at» := by rw [← hLd]; unfold LeavesFor; split <;> rfl
      have hat := enter_at { Lq with s.tasks := putTask Lq.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true c "" default
      generalize enter { Lq with s.tasks := putTask Lq.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true c "" default = E at hat ⊢
      generalize returnWhy p.s t row id = w
      generalize Lq.effects.length = n
      obtain ⟨ws, hws⟩ := markAgentWait_eq { E with effects := oweFailedFrom E.effects n id w } n id w
      rw [hws]
      exact ⟨E.s.lastEffect, ws, rfl, hat.trans hLa⟩
    obtain ⟨L, ws, hs, ha⟩ := hstate
    refine ⟨?_, ha⟩
    unfold InputReturn
    dsimp only
    generalize hLdef : LeavesFor p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) = Lq at he hfm hs ⊢
    have hLt : Lq.s.tasks = p.s.tasks := by rw [← hLdef, LeavesFor_tasks]
    obtain ⟨-, -, -, hE⟩ := enters (B := Lq) (i := (taskIndex p.s.tasks id).1) (T' := returnedInput p.s id)
      (by rw [hLt]; exact hid.symm) (by rw [hLt, hid]; exact hti) (by rw [hLt]; exact hlt) true c "" default
    have hE' : Entry Lq (taskIndex p.s.tasks id).1 (returnedInput p.s id) true c "" default []
        (enter { Lq with s.tasks := putTask Lq.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
          (returnedInput p.s id) true c "" default).s (Lq.effects ++ entered) := by
      rw [← he]
      exact hE
    refine ⟨fun h => ?_, fun _ _ => ⟨_, entered, hE', by rw [hef]; exact hfm, L, ws, hs⟩⟩
    rcases h with h | h
    · rw [hgoes.1] at h; exact absurd h (by decide)
    · exact absurd h hgoes.2

/-- The copy's returns of the failed inputs are the returns `InputReturns` describes. -/
theorem inputReturns_trace (t : Task) (row : Row) (c : Handoff) (a : Core.Time) :
    ∀ (ids : List String) (p : Stepping), p.«at» = a →
      InputReturns t row c ids { s := p.s, effects := p.effects, «at» := a }
        { s := (returnInputTrace p t row c ids).2.s, effects := (returnInputTrace p t row c ids).2.effects,
          «at» := a }
  | [], _, _ => ⟨rfl, rfl⟩
  | id :: ids, p, hp => by
    obtain ⟨h1, h2⟩ := inputReturn_step p t row c id
    refine ⟨(returnInputStep p t row c id).s, (returnInputStep p t row c id).effects, ?_, ?_⟩
    · subst hp
      exact h1
    · exact inputReturns_trace t row c a ids (returnInputStep p t row c id) (h2.trans hp)

section
variable {s : State} {t : Core.Time} {r : Report}

theorem failBase_frame (hc : Case.current s r = true) (ha : s.attests = true) :
    (failBase s t r).s.runs = s.runs ∧ (failBase s t r).s.owed = owedLeft s r ∧
    (failBase s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (failBase s t r).s.movedAt = t ∧ (failBase s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (failBase s t r).s.tasks ∧ (failBase s t r).s.attests = true := by
  have hT : (takenSt s t r).s.attests = true := by
    rw [takenSt_attests hc ha, keepAttestations_attests]; exact ha
  unfold failBase
  split
  · obtain ⟨⟨he, hs⟩, -, -⟩ := rejectedAttestation_shape (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
    obtain ⟨k1, k2, k3, k4, k5, k6⟩ := takenSt_frame (t := t) hc ha
    have hs' : (reviewRejects s t r).2.s =
        { (reviewBase s t r).s with evidence := (reviewRejects s t r).2.s.evidence } := hs
    have he' : (reviewRejects s t r).2.effects = (takenSt s t r).effects := he.trans (reviewBase_effects s t r)
    refine ⟨?_, ?_, ?_, ?_, he'.trans k5, ?_, ?_⟩
    · rw [hs', reviewBase_s]; exact k1
    · rw [hs', reviewBase_s]; exact k2
    · rw [hs', reviewBase_s]; exact k3
    · rw [hs', reviewBase_s]; exact k4
    · rw [hs', reviewBase_s]; exact NoTaskMoves.round k6 _ _
    · rw [hs', reviewBase_s]; exact hT
  · obtain ⟨k1, k2, k3, k4, k5, k6⟩ := stepTaken_attests (t := t) hc ha
    refine ⟨k1, k2, k3, k4, k5, k6, ?_⟩
    unfold stepTaken
    split
    · exact hT
    · exact hT

/-- The fail's base is rule 17's taken state on an attesting plan, a rejection's attestation kept; at a reviewer's
completion its task's round cleared (`reviewBase`, INFRA-6532 spec R7 revised 2026-12-19). -/
theorem failBase_attestTaken (hc : Case.current s r = true) (ha : s.attests = true) :
    AttestTakenR s t r (failBase s t r).s := by
  unfold failBase
  split
  · rename_i h
    exact attestTakenR_review h (takenSt_attestTaken hc ha (by rw [stands_beq h]; decide))
      (rejectedAttestation_shape (reviewBase s t r) (reviewTask s t r) (completedRow s t r)).1
  · rename_i h
    exact AttestTaken.toR h (stepTaken_attestTaken hc ha)

/-- At a reviewer's completion the fail's base holds no round on its task: the completion cleared it (`reviewBase`). -/
theorem failBase_round (hv : Valid s r) (ha : s.attests = true) (hR : Case.stands s r = Reviewing) :
    ((failBase s t r).s.tasks.getD (Case.index s r) default).round = 0 := by
  have hs : (reviewRejects s t r).2.s =
      { (reviewBase s t r).s with evidence := (reviewRejects s t r).2.s.evidence } :=
    (rejectedAttestation_shape (reviewBase s t r) (reviewTask s t r) (completedRow s t r)).1.2
  unfold failBase
  rw [if_pos hR, hs, reviewBase_s]
  show ((putTask (takenSt s t r).s.tasks (Case.index s r)
    { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 }).getD (Case.index s r) default).round = 0
  rw [getD_putTask_self (takenSt_lt hv ha)]

theorem afterTaken_failAttest (hv : Valid s r) (_ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hF : FailedAttest s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r (returnWork (failBase s t r) (Case.index s r) (failRt s r)
      (carried s t r) (failReason s t r) (ended s t r) (worked s t r))) := by
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  rcases hF with ⟨hT, hfail⟩ | ⟨h, hround, hrej⟩
  · have hnr : Case.stands s r ≠ Reviewing := by rcases hT with h | h <;> rw [h] <;> decide
    have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hi : (Case.stands s r == Implementing) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
<<<<<<< HEAD
    have hr : Case.rerun s r = false := by
      rcases hT with h | h <;> exact rerun_of_stands h (by decide)
    have hnv : (Case.stands s r == Reviewing) = false := by simpa using hnr
    rw [afterTaken_testing hc hl hr hnv hpl hi ht]
||||||| merged common ancestors
    rw [afterTaken_testing hc hl hpl hi ht]
=======
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    have hp' : (r.verdict == VerdictPass) = false := by rw [hfail]; decide
    rw [afterTaken_testing hc hl hpl (reportImplements_failed hi hp') ht]
    have hf' : (r.verdict == VerdictFail) = true := by rw [hfail]; rfl
    simp only [hp', hf', Bool.false_eq_true, ↓reduceIte, failBase, failRt, failReason, hnr]
  · have hrr : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false :=
      reviewTask_rerun hv _ha h
    have hmn : onMain ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false := by
      cases hmn : onMain (reviewTask s t r)
      · exact hmn
      · have := rejectedAttestation_merged (st := reviewBase s t r) (row := completedRow s t r) hmn
        unfold reviewRejects at hrej
        rw [this] at hrej
        cases hrej
    have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
        (completedRow s t r) t).outcome = .roundRejected := by
      rw [reviewRound_reviewBase]; exact RoundRules.copy_outcome hround
    rw [afterTaken_reviewing hc hl (rerun_of_stands h (by decide)) (by rw [stands_beq h, stands_beq h]; decide)
      (by rw [stands_beq h]; decide) (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide),
      settleRound_rejectedK hmn hrr hout, reviewRound_reviewBase]
    have hrej' : (rejectedAttestation (reviewBase s t r) ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
        (completedRow s t r)).1 = true := hrej
    simp only [hrej', ↓reduceIte, failBase, failRt, failReason, h]
    rfl

theorem getD_at_of_noTaskMoves_base {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).«at» = (a.getD i default).«at» := by
  have h' := congrArg (fun m => (m[i]?).map fun p : String × Int64 × String × String × Int64 => p.2.1) h
  simp only [List.getElem?_map, Option.map_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all [Function.comp]

/-- A revoke holds while a task verifies: where a failure names failed inputs and a task verifies, every task keeps its
id, state and place (LEGION's rule and ruling (a)). `refutes` in `Faults/RevokeWhileVerifying.lean` plants the revoke
before the hold. -/
def HoldsWhileVerifying (ret : Stepping → Nat → Handoff → Bool × Stepping) : Prop :=
  ∀ st ti c, st.s.attests = true → implements (st.s.tasks.getD ti default) = false →
    attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [] →
    failedFor st ti ≠ [] → aTaskVerifies st.s.tasks = true →
    (ret st ti c).2.s.tasks.map idStatePlace = st.s.tasks.map idStatePlace

/-- The copy's revoke holds while a task verifies: the task waits for its attestation and the failed inputs are held,
each hold writing a wait alone (`returnAttested_held_trace`, `holdInputs_frame`). -/
theorem revoke_holds : HoldsWhileVerifying returnAttested := fun st ti c ha himp hin hf hv => by
  obtain ⟨⟨_, _, _, hWs⟩, -, -⟩ := waitAttestation_state st ti
  obtain ⟨⟨_, _, hFs⟩, -⟩ := failedTells_state (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)
  rw [returnAttested_held_trace st ti c ha himp hin hf hv, (holdInputs_frame _ _).1, hFs, hWs]
  exact map_idStatePlace_set_wait _ _ _

/-- No failure with failed inputs falls between the two statements (CHECK's condition (1)): no task verifies and the
inputs return (`returnAttested_input_trace`, clause 23's first part), or a task verifies and every task keeps its id,
state and place (`revoke_holds`, its second part). -/
theorem revoke_returns_or_holds (st : Stepping) (ti : Nat) (c : Handoff) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    (aTaskVerifies st.s.tasks = false ∧ (returnAttested st ti c).2 =
      (returnInputTrace (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti))
        (st.s.tasks.getD ti default)
        (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) c (failedFor st ti)).2) ∨
    (aTaskVerifies st.s.tasks = true ∧
      (returnAttested st ti c).2.s.tasks.map idStatePlace = st.s.tasks.map idStatePlace) := by
  rcases Bool.eq_false_or_eq_true (aTaskVerifies st.s.tasks) with hv | hv
  · exact Or.inr ⟨hv, revoke_holds st ti c ha himp hin hf hv⟩
  · exact Or.inl ⟨hv, returnAttested_input_trace st ti c ha himp hin hf hv⟩

/-- **While a task verifies, a failed attestation returns no input** (LEGION's rule and ruling (a)): wherever some
input failed and a task of the state the report reads verifies, the answer is the settle of a stepping whose every task
keeps its id, state and place; each failed input that would return waits for the verifying where it is holdable
(`holdInputs`). -/
theorem clause_holdsInputs (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hF : FailedAttest s t r)
    (himp : implements (failTask s t r) = false)
    (hin : attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [])
    (hf : failedOf (failBase s t r) (Case.index s r) ≠ [])
    (hvt : aTaskVerifies (failBase s t r).s.tasks = true) :
    HoldsInputs s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨-, -, k3, k4, -, -, katt⟩ := failBase_frame (t := t) hc ha
  have hr : (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).1 = true := by
    obtain ⟨hg, hfe⟩ := returnAttested_guards katt himp hin hf
    unfold returnAttested
    simp only [Id.run_pure, Id.run_bind, hg, hfe, Bool.false_eq_true, ↓reduceIte]
  have heq : returnAttested (failBase s t r) (Case.index s r) (carried s t r) =
      (true, (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2) := Prod.ext hr rfl
  let Y := returnWork (failBase s t r) (Case.index s r) (failRt s r)
    (carried s t r) (failReason s t r) (ended s t r) (worked s t r)
  obtain ⟨last, hYS, -⟩ := returnWork_returned_shape (rt := failRt s r) (reason := failReason s t r)
    (n := ended s t r) (w := worked s t r) heq
  have hRA := returnAttested_held_trace (failBase s t r) (Case.index s r) (carried s t r) katt himp hin hf hvt
  have hY0 : Case.stands s r = Reviewing → (Y.s.tasks.getD (Case.index s r) default).round = 0 := by
    intro hR
    obtain ⟨hi, -⟩ := hv.found
    have hlen : Case.index s r < (failBase s t r).s.tasks.length := by
      have hl := congrArg List.length (ids_of_noTaskMoves k6)
      simp only [List.length_map] at hl
      rw [hl]
      exact hi
    have hYS' : Y.s = { (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s with
        lastEffect := last } := hYS
    rw [hYS']
    show ((returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s.tasks.getD
      (Case.index s r) default).round = 0
    rw [hRA]
    apply holdInputs_inv (fun q => (q.s.tasks.getD (Case.index s r) default).round = 0)
    · intro x j hx
      rcases waitVerifying_getD x j (Case.index s r) with e | ⟨-, -, -, e⟩ <;> rw [e] <;> exact hx
    · obtain ⟨⟨_, _, hFs⟩, -⟩ := failedTells_state (waitAttestation (failBase s t r) (Case.index s r))
        ((failBase s t r).s.tasks.getD (Case.index s r) default) (toldFor (failBase s t r) (Case.index s r))
      obtain ⟨-, -, -, -, hwt, -⟩ := waitAttestation_withdraws (failBase s t r) (Case.index s r)
      rw [hFs, hwt, getD_set_self_proof hlen]
      exact failBase_round hv ha hR
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) Y (endsNoRound_zero hY0)
  have hpre : (afterTaken s t r).s =
      { (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s with lastEffect := L } := by
    rw [afterTaken_failAttest hv ha hnl hF, hL, hYS]
  obtain ⟨⟨_, _, _, hWs⟩, -, -⟩ := waitAttestation_state (failBase s t r) (Case.index s r)
  obtain ⟨⟨_, _, hFs⟩, -⟩ := failedTells_state (waitAttestation (failBase s t r) (Case.index s r))
    ((failBase s t r).s.tasks.getD (Case.index s r) default) (toldFor (failBase s t r) (Case.index s r))
  refine ⟨afterTaken s t r, by rw [report_afterTaken hv.1]; rfl, ?_, ?_, ?_⟩
  · rw [hpre]
    show (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s.applied = _
    rw [hRA, (holdInputs_frame _ _).2.1, hFs, hWs]
    exact k3
  · rw [hpre]
    show (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s.movedAt = _
    rw [hRA, (holdInputs_frame _ _).2.2.1, hFs, hWs]
    exact k4
  · rw [hpre]
    exact revoke_holds (failBase s t r) (Case.index s r) (carried s t r) katt himp hin hf hvt

/-- The return of a revocable failed input with an implementing place is a `ReturnStep` at the input's index. -/
theorem returnInputStep_returns {q : Stepping} {id : String} (hfound : id ∈ q.s.tasks.map (·.id))
    (t : Task) (row : Row) (carried : Handoff)
    (hmove : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = false) :
    ReturnStep q (returnInputStep q t row carried id) (taskIndex q.s.tasks id).1 id := by
  have hid : (returnedInput q.s id).id = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).id := rfl
  have hat : (returnedInput q.s id).«at» = lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) :=
    rfl
  have hl : (returnedInput q.s id).line = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).line := rfl
  rw [returnInputStep_moved q t row carried id hmove]
  obtain ⟨ow, L, m, hL, -⟩ := leftFrom_eq q (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)
    (lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default))
  simp only [hL]
  refine ReturnStep.of_left (ow := ow) (L := L) (m := m) ?_
  exact returnStep_shape (q := { q with s := { q.s with owed := ow, lastEffect := L }, effects := q.effects ++ m })
    hfound (returnedInput q.s id) carried (returnWhy q.s t row id) hid hat hl

/-- Where some input failed, the return of the inputs leaves the task at `ti` as `waitAttestation` left it: no input
it returns stands at its index (a task that implements nothing is no input with an implementing place). -/
theorem returnAttested_taskAt (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    (returnAttested st ti c).2.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default := by
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  obtain ⟨-, -, -, wids, -, -, -⟩ := waitAttestation_shape st ti hi
  have hwline := waitAttestation_line st ti hi
  have htells : (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks =
      (waitAttestation st ti).s.tasks :=
    (returnAttested_tells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).1
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rw [returnAttested_held_trace st ti c ha himp hin hf hv]
    have htask := congrArg (·.getD ti default) htells
    have hkeep (ids : List String) (q : Stepping) (hq : lastImplementation (q.s.tasks.getD ti default) = 0) :
        (holdInputs q ids).s.tasks.getD ti default = q.s.tasks.getD ti default := by
      induction ids generalizing q with
      | nil => rfl
      | cons id ids ih =>
        unfold holdInputs
        dsimp only
        split
        · exact ih q hq
        · rename_i hg
          rcases waitVerifying_getD q (taskIndex q.s.tasks id).1 ti with he | ⟨hi', -, -, -⟩
          · exact (ih _ (by rw [he]; exact hq)).trans he
          · exfalso
            apply hg
            rw [← hi', hq]
            simp
    refine (hkeep (failedFor st ti) _ ?_).trans htask
    rw [htask, lastImplementation_line hwline, lastImplementation_of_implements himp]
  rw [returnAttested_input_trace st ti c ha himp hin hf (Bool.of_not_eq_true hv), returnInputTrace_loop]
  refine (forIn_invariant_mem _ _ _
    (fun q => ReturnShape st (waitAttestation st ti).s.tasks (failedFor st ti) q ∧
      q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default)
    ⟨returnTells_shape st ti _ _ _ hi, congrArg (·.getD ti default) htells⟩ ?_).2
  intro id hid q hq
  have hfW : id ∈ (waitAttestation st ti).s.tasks.map (·.id) := wids ▸ hfound id hid
  have hfq : id ∈ q.s.tasks.map (·.id) := hq.1.2.2.1 ▸ hfW
  by_cases hc : ((!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · show ReturnShape st (waitAttestation st ti).s.tasks (failedFor st ti) (returnInputStep q _ _ _ id) ∧ _
    rw [returnInputStep_skipped q _ _ _ id hc]
    exact hq
  · have hne : (taskIndex q.s.tasks id).1 ≠ ti := by
      intro heq
      apply hc
      rw [heq, hq.2, lastImplementation_line hwline, lastImplementation_of_implements himp]
      simp
    exact returnShape_keep hq hid hfW hne (returnInputStep_returns hfq _ _ _ (Bool.of_not_eq_true hc))

/-- A failed attestation returns its inputs before the attestations settle, wherever some input failed: each
revocable failed input goes back, and the task waits for attestation at its place (no rerun at the failing head). -/
theorem clause_inputsReturn (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hF : FailedAttest s t r)
    (himp : implements (failTask s t r) = false)
    (hin : attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [])
    (hf : failedOf (failBase s t r) (Case.index s r) ≠ [])
    (hvf : aTaskVerifies (failBase s t r).s.tasks = false) :
    ReturnsInputs s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨k1, k2, k3, k4, k5, k6, katt⟩ := failBase_frame (t := t) hc ha
  obtain ⟨hi, -⟩ := hv.found
  have hlen : Case.index s r < (failBase s t r).s.tasks.length := by
    have hids := ids_of_noTaskMoves k6
    have := congrArg List.length hids
    simp only [List.length_map] at this
    rw [this]
    exact hi
  have hR := returnAttested_returns (failBase s t r) (Case.index s r) (carried s t r)
    hlen katt himp hin hf
  have hP := returnAttested_places (failBase s t r) (Case.index s r) (carried s t r)
    hlen katt himp hin hf hvf
  obtain ⟨hr, hap, hmat, hids, hw, hat, hother, m, hm⟩ := hR
  have heq : returnAttested (failBase s t r) (Case.index s r) (carried s t r) =
      (true, (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2) := by
    apply Prod.ext hr
    rfl
  let Y := returnWork (failBase s t r) (Case.index s r) (failRt s r)
    (carried s t r) (failReason s t r) (ended s t r) (worked s t r)
  obtain ⟨last, hYS, hYE⟩ := returnWork_returned_shape (rt := failRt s r) (reason := failReason s t r)
    (n := ended s t r) (w := worked s t r) heq
  have hYE' : Y.effects =
      (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.effects ++
        (if (failTask s t r).wait == WaitAttestation then []
         else [{ endStepOf { worked s t r with result := ResultFailed } with
           id := (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s.lastEffect + 1 }]) :=
    hYE
  have hmoves := afterTaken_failAttest hv ha hnl hF
  have hY0 : Case.stands s r = Reviewing → (Y.s.tasks.getD (Case.index s r) default).round = 0 := fun hR => by
    have hYS' : Y.s = { (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s with
        lastEffect := last } := hYS
    rw [hYS']
    show ((returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s.tasks.getD (Case.index s r)
      default).round = 0
    rw [returnAttested_taskAt _ _ _ hlen katt himp hin hf]
    obtain ⟨-, -, -, -, hwt, -⟩ := waitAttestation_withdraws (failBase s t r) (Case.index s r)
    rw [hwt, getD_set_self_proof hlen]
    exact failBase_round hv ha hR
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) Y (endsNoRound_zero hY0)
  obtain ⟨l, hl, hl2⟩ := tail_app (s := s) (t := t) (r := r) Y (endsNoRound_zero hY0)
  refine ⟨afterTaken s t r, by rw [report_afterTaken hv.1]; rfl, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · rw [hmoves, hL, hYS]; exact hap.trans k3
  · rw [hmoves, hL, hYS]; exact hmat.trans k4
  · rw [hmoves, hL, hYS]; exact hids.trans (ids_of_noTaskMoves k6)
  · rw [hmoves, hL, hYS]; exact hw
  · rw [hmoves, hL, hYS]; exact hat.trans (getD_at_of_noTaskMoves_base k6 _)
  · intro j hj hnot
    rw [hmoves, hL, hYS]
    exact hother j hj hnot
  · intro id hid hp hn
    rw [hmoves, hL, hYS]
    exact hP id hid hp hn
  have htrace := returnAttested_input_trace (failBase s t r) (Case.index s r) (carried s t r)
    katt himp hin hf hvf
  dsimp only at htrace
  let T := (failBase s t r).s.tasks.getD (Case.index s r) default
  let F := failedTells (waitAttestation (failBase s t r) (Case.index s r)) T (toldFor (failBase s t r) (Case.index s r))
  obtain ⟨⟨ra, LW, OW, hWs⟩, ⟨moots, hWe, hWw⟩, hWa⟩ := waitAttestation_state (failBase s t r) (Case.index s r)
  obtain ⟨⟨told, LF, hFs⟩, hFa⟩ := failedTells_state (waitAttestation (failBase s t r) (Case.index s r)) T
    (toldFor (failBase s t r) (Case.index s r))
  obtain ⟨-, -, hiss, -, -, hev, tells, htells, htk⟩ := returnAttested_tells
    (waitAttestation (failBase s t r) (Case.index s r)) T (toldFor (failBase s t r) (Case.index s r))
  obtain ⟨hwi, hwev, -⟩ := waitAttestation_fields (failBase s t r) (Case.index s r)
  have hFo : F.s.owed = (waitAttestation (failBase s t r) (Case.index s r)).s.owed := by
    show (failedTells _ _ _).s.owed = _
    rw [hFs]
  have hR := inputReturns_trace T (rowAt (failBase s t r).s.rows T.id T.«at» (stepAt T T.«at»).1.role)
    (carried s t r) (failBase s t r).«at» (failedOf (failBase s t r) (Case.index s r)) F
    (hFa.trans hWa)
  refine ⟨{ s := F.s, effects := F.effects, «at» := (failBase s t r).«at» },
    { s := (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s,
      effects := (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.effects,
      «at» := (failBase s t r).«at» },
    rfl, ⟨told, ra, LF, OW, ?_⟩, ⟨moots, tells, ?_, ?_, ?_⟩, ?_, ⟨L, ?_⟩, l, ?_, ?_⟩
  · show F.s = _
    rw [hFs, hWs]
  · exact htells.trans (by rw [hWe, List.append_assoc])
  · show WithdrawsAt T (failBase s t r).s.owed F.s.owed moots
    rw [hFo]
    exact hWw
  · intro f hfm
    obtain ⟨hk, id, hid, hw⟩ := htk f hfm
    obtain ⟨hidf, hom⟩ := List.mem_filter.mp hid
    refine ⟨hk, id, hidf, ?_, by rw [hw, hwi, hwev]⟩
    show onMain (taskOf (failedTells _ _ _).s.tasks id).1 = false
    rw [hFs]
    simpa using hom
  · rw [htrace]
    exact hR
  · rw [hmoves, hL, hYS]
  · rw [hmoves, hl, hYE']
    rfl
  · unfold Same
    rw [hl2, hmoves, hL]
    rfl

/-- A fail that does not return its inputs returns its task, from the given base stepping. -/
theorem returns_from {B : Stepping} {i : Nat} {rt : Int64} {reason : String}
    (hret : returnAttested B i (carried s t r) = (false, B))
    (hidx : (taskIndex B.s.tasks (B.s.tasks.getD i default).id).1 = i) (hlt : i < B.s.tasks.length)
    (hat : (B.s.tasks.getD i default).«at» ≠ 0) (hi : i = Case.index s r)
    (hB0 : Case.stands s r = Reviewing → (B.s.tasks.getD i default).round = 0) :
    let pre := readStep s t r (rateStep s t r
      (returnWork B i rt (carried s t r) reason (ended s t r) (worked s t r)))
    ReturnsFrom B i rt reason s t r pre.s pre.effects := by
  subst i
  unfold ReturnsFrom
  dsimp only
  rw [returnWork_back hret (targetOf_ne rt hat)]
  let T := B.s.tasks.getD (Case.index s r) default
  rcases leavesFor_cases B T (targetOf T rt) with hB | hB
  · rw [hB]
    obtain ⟨-, -, -, he⟩ := enters_from (s := s) (t := t) (r := r) (B := B)
      (T' := { T with wait := "", state := TaskRunning, «at» := targetOf T rt, pass := T.pass + 1 }) rfl hidx hlt true reason
      (endStepOf { worked s t r with result := ResultFailed, returnedTo := targetOf T rt }) hB0
    unfold preSettle at he
    exact he
  · rw [hB]
    obtain ⟨-, -, -, he⟩ := enters_from (s := s) (t := t) (r := r) (B := Leaves B T.id T.«at»)
      (T' := { T with wait := "", state := TaskRunning, «at» := targetOf T rt, pass := T.pass + 1 }) rfl hidx hlt true reason
      (endStepOf { worked s t r with result := ResultFailed, returnedTo := targetOf T rt }) hB0
    unfold preSettle at he
    exact he

/-- No inputs are returned: the failed task implements, or its step attests no inputs, so `ReturnsFrom` states the
outcome. A failure of inputs never returns its task by `returnPlace` (LEGION's decision of 2026-12-16 16:46Z), which is
what kept a task running its step again at the same failing head. -/
def NormalReturnAttest (s : State) (t : Core.Time) (r : Report) : Prop :=
  implements (failTask s t r) = true ∨
  attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» = []
instance (s : State) (t : Core.Time) (r : Report) : Decidable (NormalReturnAttest s t r) := by
  unfold NormalReturnAttest
  infer_instance

/-- The report returns its task from the fail's base, then its attestations settle. -/
def NormalReturnOutcomeWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  let B := failBase s t r
  ∃ pre : Stepping, S pre out ∧
    ReturnsFrom B (Case.index s r) (failRt s r) (failReason s t r) s t r pre.s pre.effects

/-- `NormalReturnOutcomeWith` with the copy's settle (`Settles`). -/
abbrev NormalReturnOutcome := NormalReturnOutcomeWith Settles

/-- A valid fail of an attesting plan stands at a place of its task's line. -/
theorem failedAttest_at (hf : FailedAttest s t r) : (Case.task s r).«at» ≠ 0 :=
  at_ne_zero_of_stepAt (stepAt_ok_of_standing (X := Case.stands s r) rfl
    (by rcases hf with ⟨h | h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> decide)
    (by rcases hf with ⟨h | h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> decide)
    (by rcases hf with ⟨h | h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> decide)
    (by rcases hf with ⟨h | h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> decide)
    (by rcases hf with ⟨h | h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> decide))

/-- A fail whose inputs `returnAttested` does not return returns its task from the fail's base, then its attestations
settle. -/
theorem normalReturn_of_ret (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hf : FailedAttest s t r)
    (hret : returnAttested (failBase s t r) (Case.index s r) (carried s t r) = (false, failBase s t r)) :
    NormalReturnOutcome s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨_, _, _, _, _, hNT, _⟩ := failBase_frame (t := t) hc ha
  obtain ⟨hlt, hti⟩ := hv.found
  have hids := ids_of_noTaskMoves hNT
  have hid := getD_id_of_map hids (Case.index s r)
  have hidx : (taskIndex (failBase s t r).s.tasks
      ((failBase s t r).s.tasks.getD (Case.index s r) default).id).1 = Case.index s r := by
    rw [taskIndex_map hids, hid]
    show (taskIndex s.tasks (Case.task s r).id).1 = _
    rw [hti]
  have hm := afterTaken_failAttest hv ha hnl hf
  refine ⟨afterTaken s t r, by rw [report_afterTaken hv.1]; rfl, ?_⟩
  rw [hm]
  have hlenB : Case.index s r < (failBase s t r).s.tasks.length := by
    have := congrArg List.length hids
    simp only [List.length_map] at this
    rw [this]; exact hlt
  exact returns_from hret hidx hlenB (by rw [getD_at_of_noTaskMoves_base hNT]; exact failedAttest_at hf) rfl
    (failBase_round hv ha)

theorem clause_normalReturnAttest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hf : FailedAttest s t r) (hn : NormalReturnAttest s t r) : NormalReturnOutcome s t r (report s t r) := by
  refine normalReturn_of_ret hv ha hnl hf ?_
  rcases hn with h | h
  · exact (returnAttested_answers _ _ _).1 (Or.inr (Or.inl h))
  · exact (returnAttested_answers _ _ _).1 (Or.inr (Or.inr h))

/-- A normal return emits the entered task and the run's end. -/
theorem returnsFrom_ne {B : Stepping} {i : Nat} {rt : Int64} {reason : String}
    {s : State} {t : Core.Time} {r : Report} {s' : State} {effs : List Effect}
    (hi : i = Case.index s r) (h : ReturnsFrom B i rt reason s t r s' effs) : effs ≠ [] := by
  subst i
  unfold ReturnsFrom at h
  dsimp only at h
  exact entersFrom_ne h (by simp)

/-- No failed evidence remains for an attesting task, even though its failed step attests inputs. -/
def EmptyFailedAttest (s : State) (t : Core.Time) (r : Report) : Prop :=
  implements (failTask s t r) = false ∧
    attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [] ∧
    failedOf (failBase s t r) (Case.index s r) = []

instance (s : State) (t : Core.Time) (r : Report) : Decidable (EmptyFailedAttest s t r) := by
  unfold EmptyFailedAttest
  infer_instance

/-- A fail with no failed input returns nothing of its inputs (`returnAttested` answers `false`), so it returns its
task as any step does: the step the report names, else the first implementing step before it, else its own step
again. This is LEGION's decision of 2026-12-16 11:25Z. -/
theorem clause_emptyFailedAttest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hf : FailedAttest s t r) (he : EmptyFailedAttest s t r) :
    NormalReturnOutcome s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨-, -, -, -, -, -, katt⟩ := failBase_frame (t := t) hc ha
  obtain ⟨himp, hin, hfailed⟩ := he
  exact normalReturn_of_ret hv ha hnl hf ((returnAttested_answers _ _ _).2.2 katt himp hin hfailed)
end



/-! ## Attesting passes held at any phase -/

/-- The gate holds a passing step of an attesting plan. -/
def GateHoldsAny (s : State) (t : Core.Time) (r : Report) : Prop := ¬ GateLets s t r
instance (s : State) (t : Core.Time) (r : Report) : Decidable (GateHoldsAny s t r) := by
  unfold GateHoldsAny; infer_instance

/-- A pass the gate holds before settling, including the retro rating and the deferred technical read's read (`waitRead`,
R3).
The stepping before the settle is rule 17's taken state but for what the held pass moves (`HeldTaken`); its attestation
wait withdraws the starts still owed at the task's place (`WithdrawsAt`, LEGION 2026-12-16 17:05Z), whose moots follow
the gate's effects. -/
def HeldAnyOutcomeWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧
    HeldTaken s t r pre.s ∧ pre.s.movedAt = t ∧
    pre.s.runs = s.runs ∧ pre.s.tasks.map (·.«at») = s.tasks.map (·.«at») ∧
    (pre.s.tasks.getD (Case.index s r) default).wait = WaitAttestation ∧
    (∃ l moots, Same pre.effects (closes s r ++ l ++ moots ++ heldPassEnd s t r ++ rated s t r ++ waitRead s t r) ∧
      (∀ f ∈ l, f.kind = EffectTell ∨ f.kind = EffectReadInputs) ∧
      WithdrawsAt (Case.task s r) (owedLeft s r) pre.s.owed moots) ∧
    ∃ m, out.2 = pre.effects ++ m ∧
      (m ≠ [] ∨ KeptFrom s (out.1.tasks.getD (Case.index s r) default) out.1)

/-- `HeldAnyOutcomeWith` with the copy's settle (`Settles`). -/
abbrev HeldAnyOutcome := HeldAnyOutcomeWith Settles

section
variable {s : State} {t : Core.Time} {r : Report}

/-- At every phase covered by `PassingStep`, a held gate makes the task wait before settling. -/
theorem clause_heldAny (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hp : PassingStep s t r) (hg : GateHoldsAny s t r) : HeldAnyOutcome s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h⟩ hnl
  obtain ⟨hlt, _⟩ := hv.found
  obtain ⟨p1, p2, p3, p4, p5, p6⟩ := passBase_attests (t := t) hc ha
  have hlen : Case.index s r < (passBase s t r).s.tasks.length := by
    have := congrArg List.length (ids_of_noTaskMoves p6)
    simp only [List.length_map] at this
    rw [this]; exact hlt
  have hgate : (passAttested (passBase s t r) (Case.index s r)).1 = true := by
    cases h : (passAttested (passBase s t r) (Case.index s r)).1
    · exact absurd (gateLets_copy.mpr h) hg
    · rfl
  obtain ⟨M, hF, hP, hlM, hidM, hatM⟩ := passAttested_held hlen hgate
  have hW := passAttested_held_wait hlen hgate
  obtain ⟨f1, f2, f3, f4, f5, l, hl1, hall⟩ := hF
  obtain ⟨moots, hme, hwd, ⟨tasks, ra, L0, O, hs⟩, htk, -⟩ := waitAttestation_withdraws M (Case.index s r)
  have hm := afterTaken_passBase (t := t) hv ha hl hp
  have hwait := getD_wait_of_noTaskMoves p6 (Case.index s r)
  rw [moveOn_held hgate, workedEnd_worked, hwait] at hm
  let q := (passAttested (passBase s t r) (Case.index s r)).2
  let endE := endStepOf { worked s t r with result := ResultPassed }
  let held := if (Case.task s r).wait == WaitAttestation then q else (emit q endE).2
  have hm' : afterTaken s t r = readStep s t r (rateStep s t r held) := by
    simpa [held, q, endE, endStepOf] using hm
  have hheldS : ∃ L, held.s = { q.s with lastEffect := L } := by
    by_cases hw : ((Case.task s r).wait == WaitAttestation) = true
    · dsimp only [held]
      rw [hw]
      exact ⟨q.s.lastEffect, rfl⟩
    · have hw' : ((Case.task s r).wait == WaitAttestation) = false := by simpa using hw
      dsimp only [held]
      rw [hw']
      exact ⟨q.s.lastEffect + 1, rfl⟩
  obtain ⟨last, hheldS⟩ := hheldS
  have hheldE : Same held.effects (closes s r ++ l ++ moots ++ heldPassEnd s t r) := by
    have hq : q.effects = closes s r ++ l ++ moots := by
      show (passAttested (passBase s t r) (Case.index s r)).2.effects = _
      rw [hP, hme, hl1, p5]
    by_cases hw : ((Case.task s r).wait == WaitAttestation) = true
    · dsimp only [held, heldPassEnd]
      simp only [hw, ↓reduceIte, List.append_nil]
      rw [hq]
      rfl
    · have hw' : ((Case.task s r).wait == WaitAttestation) = false := by simpa using hw
      dsimp only [held, heldPassEnd]
      simp only [hw', Bool.false_eq_true, ↓reduceIte, emit_eq]
      rw [hq]
      simp [Same, unId, List.map_append, List.append_assoc, endE]
  have hheld0 : Case.stands s r = Reviewing → (held.s.tasks.getD (Case.index s r) default).round = 0 := fun hR => by
    rw [hheldS]
    exact (passAttested_round hlen).trans (passBase_round hv ha hR)
  obtain ⟨⟨L, hL⟩, _, _⟩ := tail_eq (s := s) (t := t) (r := r) held (endsNoRound_zero hheld0)
  obtain ⟨l2, he, hmap⟩ := tail_app (s := s) (t := t) (r := r) held (endsNoRound_zero hheld0)
  have hW' : ((afterTaken s t r).s.tasks.getD (Case.index s r) default).wait = WaitAttestation := by
    rw [hm', hL, hheldS]; exact hW
  have hSF : ∃ m, (report s t r).2 = (afterTaken s t r).effects ++ m ∧
      (m ≠ [] ∨ KeptFrom s ((report s t r).1.tasks.getD (Case.index s r) default) (report s t r).1) := by
    rw [report_afterTaken hv.1]
    exact settle_keptFrom s _ _ hW'
  have hqP : q = waitAttestation M (Case.index s r) := hP
  have hmov : q.s.movedAt = t := by rw [hqP, hs]; exact f4.trans p4
  have hruns : q.s.runs = s.runs := by rw [hqP, hs]; exact f1.trans p1
  have hats : q.s.tasks.map (·.«at») = s.tasks.map (·.«at») := by
    rw [hqP, htk]
    exact (map_at_set (show ({ M.s.tasks.getD (Case.index s r) default with wait := WaitAttestation } : Task).«at» =
      (M.s.tasks.getD (Case.index s r) default).«at» from rfl)).trans (f5.trans (map_at_of_noTaskMoves p6))
  have hwd' : WithdrawsAt (Case.task s r) (owedLeft s r) q.s.owed moots := by
    rw [hqP, ← p2, ← f2]
    exact hwd.congr ((getD_id_of_noTaskMoves p6 _).symm.trans hidM.symm)
      ((getD_at_of_noTaskMoves0 p6 _).symm.trans hatM.symm)
  have hqS : q.s.movedAt = t ∧ q.s.runs = s.runs ∧ q.s.tasks.map (·.«at») = s.tasks.map (·.«at») ∧
      WithdrawsAt (Case.task s r) (owedLeft s r) q.s.owed moots := ⟨hmov, hruns, hats, hwd'⟩
  refine ⟨afterTaken s t r, by rw [report_afterTaken hv.1]; rfl, ?_, ?_, ?_, ?_, hW', ⟨l, moots, ?_, hall, ?_⟩, hSF⟩
  · rw [hm', hL, hheldS]
    exact ((HeldTaken.of_frameR (passBase_attestTaken hc ha) (passAttested_heldFrame hgate)).last _).last _
  · rw [hm', hL, hheldS]; exact hqS.1
  · rw [hm', hL, hheldS]; exact hqS.2.1
  · rw [hm', hL, hheldS]; exact hqS.2.2.1
  · unfold Same at hheldE ⊢
    rw [hm', he, hL]
    simp only [List.map_append, hmap, hheldE, List.append_assoc]
  · rw [hm', hL, hheldS]; exact hqS.2.2.2
end


/-- A review round is approved, but its input attestation does not hold. -/
def ReviewAttestRefused (s : State) (t : Core.Time) (r : Report) : Prop :=
  Case.stands s r = Reviewing ∧
    (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundApproved ∧
    (reviewApproves s t r).1 = false

instance (s : State) (t : Core.Time) (r : Report) : Decidable (ReviewAttestRefused s t r) := by
  unfold ReviewAttestRefused; infer_instance

section
variable {s : State} {t : Core.Time} {r : Report}

/-- A valid approved review whose input attestation does not hold moves nothing before settlement, and opens the round
(LEGION 2026-12-17 23:07Z). -/
theorem clause_reviewAttestRefused (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hR : ReviewAttestRefused s t r) : StaysAttest s t r (report s t r) (roundOf s t r) := by
  obtain ⟨h, hround, hap⟩ := hR
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  have hm := afterTaken_reviewing (t := t) hc hl (rerun_of_stands h (by decide))
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
  have hrr : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false :=
    reviewTask_rerun hv ha h
  have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r) t).outcome = .roundApproved := by
    rw [reviewRound_reviewBase]; exact RoundRules.copy_outcome hround
  rw [settleRound_approvedK hrr hout] at hm
  have hap' : (approveAttestation (reviewBase s t r) ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r)).1 = false := hap
  have hst := (approveAttestation_shape (reviewBase s t r)
    ((reviewBase s t r).s.tasks.getD (Case.index s r) default) (completedRow s t r)).2.1 hap'
  simp only [hap', Bool.false_eq_true, ↓reduceIte, hst, roundOpens_completion] at hm
  exact stays_attest_round hv ha h ⟨rfl, rfl⟩ hm

end


theorem joinedOf_onMain (u : Task) (r : Report) : onMain (joinedOf u r) = onMain u := by
  unfold joinedOf
  refine forIn_yields (fun x : Task => onMain x = onMain u) _ ?_ r.read.inputs _ rfl
  intro _ x hx
  dsimp only
  split <;> exact ⟨_, rfl, hx⟩

theorem keepAttestations_onMain (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (hi : ti < st.s.tasks.length) :
    onMain ((keepAttestations st ti r kept).s.tasks.getD ti default) =
      onMain (st.s.tasks.getD ti default) := by
  have hE := (keepEvidence_only st kept).1
  rw [keepAttestations_eq]
  split
  · rw [hE]
  · show onMain ((putTask (keepEvidence st kept).s.tasks ti
        (joinedOf ((keepEvidence st kept).s.tasks.getD ti default) r)).getD ti default) = _
    rw [putTask, getD_set_self_proof (by rw [hE]; exact hi), joinedOf_onMain, hE]

/-- The task the review round reads stands on main by its own pull request as the report's task does. -/
theorem reviewTask_onMain (hv : Valid s r) (ha : s.attests = true) :
    onMain (reviewTask s t r) = onMain (Case.task s r) := by
  obtain ⟨hlt, _⟩ := hv.found
  rw [reviewTask_eq (takenSt_lt hv ha), onMain_round, takenSt_attests hv.2 ha]
  exact keepAttestations_onMain _ _ _ _ hlt

theorem keepAttestations_linked (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.linked = st.s.linked := by
  have hE : (keepEvidence st kept).s.linked = st.s.linked := by
    unfold keepEvidence
    refine forIn_yields (fun x : Stepping => x.s.linked = st.s.linked) _ ?_ kept st rfl
    intro _ x hx
    exact ⟨_, rfl, hx⟩
  rw [keepAttestations_eq]
  split <;> exact hE

theorem getD_state_of_noTaskMoves_a8 {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).state = (a.getD i default).state := by
  have h' := congrArg (fun m => (m[i]?).map fun p : String × Int64 × String × String × Int64 => p.2.2.1) h
  simp only [List.getElem?_map, Option.map_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all [Function.comp]

theorem getD_at_of_noTaskMoves_a8 {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).«at» = (a.getD i default).«at» := by
  have h' := congrArg (fun m => (m[i]?).map fun p : String × Int64 × String × String × Int64 => p.2.1) h
  simp only [List.getElem?_map, Option.map_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all [Function.comp]

theorem joinedOf_reruns (u : Task) (r : Report) : (joinedOf u r).reruns = u.reruns := by
  unfold joinedOf
  refine forIn_yields (fun x : Task => x.reruns = u.reruns) _ ?_ r.read.inputs _ rfl
  intro _ x hx
  dsimp only
  split <;> exact ⟨_, rfl, hx⟩

theorem keepAttestations_reruns (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (hi : ti < st.s.tasks.length) :
    ((keepAttestations st ti r kept).s.tasks.getD ti default).reruns = (st.s.tasks.getD ti default).reruns := by
  have hE := (keepEvidence_only st kept).1
  rw [keepAttestations_eq]
  split
  · rw [hE]
  · show ((putTask (keepEvidence st kept).s.tasks ti
        (joinedOf ((keepEvidence st kept).s.tasks.getD ti default) r)).getD ti default).reruns = _
    rw [putTask, getD_set_self_proof (by rw [hE]; exact hi), joinedOf_reruns, hE]

/-- The review round reads the same task, pull request and linked requests after attestation keeping. -/
theorem reviewRound_taken (hv : Valid s r) (ha : s.attests = true) :
    reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t = round s t r := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨hlt, _⟩ := hv.found
  obtain ⟨_, _, _, _, _, hNT⟩ := takenSt_frame (t := t) hc ha
  have hstate := getD_state_of_noTaskMoves_a8 hNT (Case.index s r)
  have hat := getD_at_of_noTaskMoves_a8 hNT (Case.index s r)
  have hid := getD_id_of_noTaskMoves hNT (Case.index s r)
  rw [reviewTask_eq (takenSt_lt hv ha), reviewRound_round]
  have hline : ((takenSt s t r).s.tasks.getD (Case.index s r) default).line = (Case.task s r).line := by
    rw [takenSt_attests hc ha]
    exact keepAttestations_line _ _ _ _ hlt
  have hpr := (takenSt_fields (t := t) hc ha).2.2.2
  have hlinked : (takenSt s t r).s.linked = s.linked := by
    rw [takenSt_attests hc ha, keepAttestations_linked]
    rfl
  have hs : standing ((takenSt s t r).s.tasks.getD (Case.index s r) default) = standing (Case.task s r) := by
    unfold standing stepAt
    rw [hstate, hat, hline]
  have hw : worksLinks ((takenSt s t r).s.tasks.getD (Case.index s r) default) = worksLinks (Case.task s r) := by
    unfold worksLinks
    rw [hid, hline]
  have hrr : ((takenSt s t r).s.tasks.getD (Case.index s r) default).reruns = (Case.task s r).reruns := by
    rw [takenSt_attests hc ha]
    exact keepAttestations_reruns _ _ _ _ hlt
  have hrp : rolePlace ((takenSt s t r).s.tasks.getD (Case.index s r) default) Reviewer =
      rolePlace (Case.task s r) Reviewer := by
    unfold rolePlace stepAt
    rw [hat, hline]
  have hst : roundStands ((takenSt s t r).s.tasks.getD (Case.index s r) default) = roundStands (Case.task s r) := by
    simp only [roundStands, reviewRerun, hs, hrr, hrp]
  unfold round reviewRound
  simp only [hs, hpr, hlinked, hw, hst]

/-- The rule's round reads the same task, pull request and linked requests after attestation keeping. -/
theorem roundRule_taken (hv : Valid s r) (ha : s.attests = true) :
    RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t =
      RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t := by
  rw [← RoundRules.reviewRound_rule, ← RoundRules.reviewRound_rule, reviewRound_taken hv ha]
  rfl

/-- R6 on an attesting plan (N4, LEGION 2026-12-17 23:05Z, confirmed 2026-12-18 07:39Z; the on-main fact `onMain`,
00:51Z and 03:00Z; R7: "its step passes"): the rejected review round of a task whose work is on main tells the reviewer
once that the failure is main's (`TellsOnly`), from rule 17's taken step with its task's round cleared (`reviewBase`,
INFRA-6532 spec R7 revised 2026-12-19), and then its step passes as an attesting pass does: where the merge's gate lets
it through (`passAttested`), `T` moves on from the stepping the gate leaves, as clause 7 states; where the gate holds,
the stepping before the settle is the gate's but for the last effect id, `T` waits for its attestation, and its effects
are the closes, the reviewer's tell, the gate's tells and reads, the moots of the starts its wait withdraws
(`WithdrawsAt`), the held pass's end and the round's wait on GitHub, as `HeldAnyOutcome` states them; then the
attestations settle. -/
def MovesOnMainAttestWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ X pre : Stepping, TellsOnly (reviewBase s t r) X ∧ S pre out ∧
    ((passAttested X (Case.index s r)).1 = false →
      AdvancesFrom (passAttested X (Case.index s r)).2
        ((passAttested X (Case.index s r)).2.s.tasks.getD (Case.index s r) default) s t r pre.s pre.effects) ∧
    ((passAttested X (Case.index s r)).1 = true →
      (∃ L, pre.s = { (passAttested X (Case.index s r)).2.s with lastEffect := L }) ∧
      (pre.s.tasks.getD (Case.index s r) default).wait = WaitAttestation ∧
      ∃ msgs l moots, ReviewerTells msgs ∧
        Same pre.effects (closes s r ++ msgs ++ l ++ moots ++ heldPassEnd s t r ++ rated s t r ++ waitRead s t r) ∧
        (∀ f ∈ l, f.kind = EffectTell ∨ f.kind = EffectReadInputs) ∧
        WithdrawsAt (Case.task s r) (owedLeft s r) pre.s.owed moots)

/-- `MovesOnMainAttestWith` with the copy's settle (`Settles`). -/
abbrev MovesOnMainAttest := MovesOnMainAttestWith Settles

/-- R6 on an attesting plan: the rejected review round of a task whose work is on main moves on after the reviewer is
told, through the merge's gate. -/
theorem clause_mergedRejected_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hm : MergedRejected s t r) : MovesOnMainAttest s t r (report s t r) := by
  obtain ⟨h, hround, hmain⟩ := hm
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  obtain ⟨hlt, -⟩ := hv.found
  have hA := afterTaken_reviewing (t := t) hc hl (rerun_of_stands h (by decide))
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
  have hmn : onMain ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = true :=
    (reviewTask_onMain hv ha).trans hmain
  have hrr : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false :=
    reviewTask_rerun hv ha h
  have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r) t).outcome = .roundRejected := by
    rw [reviewRound_reviewBase]
    show (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome = _
    rw [reviewRound_taken hv ha]; exact RoundRules.copy_outcome hround
  rw [settleRound_mergedRejected hmn hrr hout, reviewRound_reviewBase] at hA
  have hT := tellRejection_shape (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
    (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).other
  replace hA : afterTaken s t r = readStep s t r (rateStep s t r (moveOn
      (tellRejection (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
        (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).other byCompletion)
      (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := hA
  generalize tellRejection (reviewBase s t r) (reviewTask s t r) (completedRow s t r)
    (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).other byCompletion = X at hA hT
  obtain ⟨⟨told, last, hs⟩, ⟨msgs, he, hmsgs⟩, -⟩ := id hT
  obtain ⟨-, k2, -, -, k5, k6⟩ := takenSt_frame (t := t) hc ha
  have hlt' := takenSt_lt (t := t) hv ha
  have hXt : X.s.tasks = putTask (takenSt s t r).s.tasks (Case.index s r)
      { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 } := by
    rw [hs, reviewBase_s]
  have hXids : X.s.tasks.map (·.id) = s.tasks.map (·.id) := by
    rw [hXt]; exact ids_of_noTaskMoves (NoTaskMoves.round k6 _ _)
  have hlen : Case.index s r < X.s.tasks.length := by
    have := congrArg List.length hXids
    simp only [List.length_map] at this
    rw [this]; exact hlt
  have hX0 : ((passAttested X (Case.index s r)).2.s.tasks.getD (Case.index s r) default).round = 0 := by
    rw [passAttested_round hlen, hXt, getD_putTask_self hlt']
  refine ⟨X, afterTaken s t r, hT, by rw [report_afterTaken hv.1]; rfl, fun hg => ?_, fun hg => ?_⟩
  · exact advancesFrom_through hv (((passAttested_frameAt _ _).2.1).trans hXids) hg (fun _ => hX0) hA
  · have hW := passAttested_held_wait hlen hg
    obtain ⟨M, hF, hP, hlM, hidM, hatM⟩ := passAttested_held hlen hg
    obtain ⟨f1, f2, f3, f4, f5, l, hl1, hall⟩ := hF
    obtain ⟨moots, hme, hwd, -, -, -⟩ := waitAttestation_withdraws M (Case.index s r)
    have hXo : X.s.owed = owedLeft s r := by rw [hs, reviewBase_s]; exact k2
    have hwait : (X.s.tasks.getD (Case.index s r) default).wait = (Case.task s r).wait := by
      rw [hXt, getD_putTask_self hlt']; exact getD_wait_of_noTaskMoves k6 _
    rw [moveOn_held hg, workedEnd_worked, hwait] at hA
    let q := (passAttested X (Case.index s r)).2
    let endE := endStepOf { worked s t r with result := ResultPassed }
    let held := if (Case.task s r).wait == WaitAttestation then q else (emit q endE).2
    have hm' : afterTaken s t r = readStep s t r (rateStep s t r held) := by
      simpa [held, q, endE, endStepOf] using hA
    have hheldS : ∃ L, held.s = { q.s with lastEffect := L } := by
      by_cases hw : ((Case.task s r).wait == WaitAttestation) = true
      · dsimp only [held]
        rw [hw]
        exact ⟨q.s.lastEffect, rfl⟩
      · have hw' : ((Case.task s r).wait == WaitAttestation) = false := by simpa using hw
        dsimp only [held]
        rw [hw']
        exact ⟨q.s.lastEffect + 1, rfl⟩
    obtain ⟨last', hheldS⟩ := hheldS
    have hheldE : Same held.effects (closes s r ++ msgs ++ l ++ moots ++ heldPassEnd s t r) := by
      have hq : q.effects = closes s r ++ msgs ++ l ++ moots := by
        show (passAttested X (Case.index s r)).2.effects = _
        rw [hP, hme, hl1, he, reviewBase_effects, k5]
      by_cases hw : ((Case.task s r).wait == WaitAttestation) = true
      · dsimp only [held, heldPassEnd]
        simp only [hw, ↓reduceIte, List.append_nil]
        rw [hq]
        rfl
      · have hw' : ((Case.task s r).wait == WaitAttestation) = false := by simpa using hw
        dsimp only [held, heldPassEnd]
        simp only [hw', Bool.false_eq_true, ↓reduceIte, emit_eq]
        rw [hq]
        simp [Same, unId, List.map_append, List.append_assoc, endE]
    have hheld0 : (held.s.tasks.getD (Case.index s r) default).round = 0 := by rw [hheldS]; exact hX0
    obtain ⟨⟨L, hL⟩, _, _⟩ := tail_eq (s := s) (t := t) (r := r) held (endsNoRound_zero fun _ => hheld0)
    obtain ⟨l2, he2, hmap⟩ := tail_app (s := s) (t := t) (r := r) held (endsNoRound_zero fun _ => hheld0)
    have hqP : q = waitAttestation M (Case.index s r) := hP
    refine ⟨⟨L, ?_⟩, ?_, msgs, l, moots, hmsgs, ?_, hall, ?_⟩
    · rw [hm', hL, hheldS]
    · rw [hm', hL, hheldS]; exact hW
    · unfold Same at hheldE ⊢
      rw [hm', he2, hL]
      simp only [List.map_append, hmap, hheldE, List.append_assoc]
    · rw [hm', hL, hheldS]
      show WithdrawsAt (Case.task s r) (owedLeft s r) q.s.owed moots
      rw [hqP, ← hXo, ← f2]
      rw [hXt, getD_putTask_self hlt'] at hidM hatM
      exact hwd.congr ((getD_id_of_noTaskMoves k6 _).symm.trans hidM.symm)
        ((getD_at_of_noTaskMoves0 k6 _).symm.trans hatM.symm)



/-- A review round requests changes, but its rejection of the input attestation does not hold, of a task whose work is
not on main: since S3 such a task's step passes before the attestation is read (R6, `MergedRejected`). -/
def ReviewRejectRefused (s : State) (t : Core.Time) (r : Report) : Prop :=
  Case.stands s r = Reviewing ∧
    (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundRejected ∧
    (reviewRejects s t r).1 = false ∧ onMain (Case.task s r) = false

instance (s : State) (t : Core.Time) (r : Report) : Decidable (ReviewRejectRefused s t r) := by
  unfold ReviewRejectRefused; infer_instance

section
variable {s : State} {t : Core.Time} {r : Report}

/-- A valid rejected review whose input rejection does not hold moves nothing before settlement, and tells the
reviewer once where LEGION's rule says so (2026-12-17 22:48Z (i)(b), (iii), (iv); `tellRejection`). -/
theorem clause_reviewRejectRefused (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hR : ReviewRejectRefused s t r) : StaysToldAttest s t r (report s t r) := by
  obtain ⟨h, hround, hrej, hmain⟩ := hR
  have hc : Case.current s r = true := hv.2
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  have hm := afterTaken_reviewing (t := t) hc hl (rerun_of_stands h (by decide))
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
    (by rw [stands_beq h, stands_beq h]; decide) (by rw [stands_beq h]; decide)
  have hmn : onMain ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false :=
    (reviewTask_onMain hv ha).trans hmain
  have hrr : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false :=
    reviewTask_rerun hv ha h
  have hout : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r) t).outcome = .roundRejected := by
    rw [reviewRound_reviewBase]; exact RoundRules.copy_outcome hround
  rw [settleRound_rejectedK hmn hrr hout, roundOpens_completion] at hm
  have hrej' : (rejectedAttestation (reviewBase s t r) ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
      (completedRow s t r)).1 = false := hrej
  have hsame := (rejectedAttestation_shape (reviewBase s t r)
    ((reviewBase s t r).s.tasks.getD (Case.index s r) default) (completedRow s t r)).2.1 hrej'
  simp only [hrej', Bool.false_eq_true, ↓reduceIte, hsame] at hm
  exact stays_told_attest_round hv ha h (tellRejection_shape _ _ _ _) hm

end


/-! ## The report clauses on either kind of plan -/

/-- A clause's two outcomes, without excluding either kind of plan. On a plan that does not attest the outcome is the
report's move alone, where the settle after it has no sign-off to move: the tasks' ids are distinct (the plan's builder
refuses a repeated id, WF-1/PG-C1) and, before the report, no task stands signed off, or the linger or a hold on the
acceptance holds the owner's sign-off pass (`SignOffVisit.SignIdle`). A report's settle runs that pass, which moves each
task signed off (INFRA-6532 S4). -/
def PlanCases (s : State) (plain attesting : Prop) : Prop :=
  (s.attests = false → (s.tasks.map (·.id)).Nodup → SignOffVisit.SignIdle s → plain) ∧ (s.attests = true → attesting)


/-- A passing report on an attesting plan either passes the attestation check or its approved review does not. -/
theorem passingAttest_cases (hv : Valid s r) (ha : s.attests = true) (hp : Passing s t r) :
    PassingStep s t r ∨ ReviewAttestRefused s t r := by
  rcases hp with h | h | h | h | ⟨h, hr⟩
  · exact Or.inl (Or.inl h)
  · exact Or.inl (Or.inr (Or.inl h))
  · exact Or.inl (Or.inr (Or.inr (Or.inl h)))
  · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inl h))))
  · have hround : (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 =
        .roundApproved := by rw [roundRule_taken hv ha]; exact hr
    cases hap : (reviewApproves s t r).1
    · exact Or.inr ⟨h, hround, hap⟩
    · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr ⟨h, hround, hap⟩))))

/-- A failing report on an attesting plan either rejects the inputs or its rejected review cannot do so. -/
theorem failedAttest_cases (hv : Valid s r) (ha : s.attests = true) (hf : Failed s t r) :
    FailedAttest s t r ∨ ReviewRejectRefused s t r := by
  rcases hf with h | ⟨h, hr, hm⟩
  · exact Or.inl (Or.inl h)
  · have hround : (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 =
        .roundRejected := by rw [roundRule_taken hv ha]; exact hr
    cases hrej : (reviewRejects s t r).1
    · exact Or.inr ⟨h, hround, hrej, hm⟩
    · exact Or.inl (Or.inr ⟨h, hround, hrej⟩)
section
variable {s : State} {t : Core.Time} {r : Report}

theorem clause7_any (hv : Valid s r) (hp : Passing s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ Advances s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ AttestAdvances s t r (report s t r) ∨
       HeldAnyOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) (roundOf s t r)) := by
  refine ⟨fun h hN hI => clause7 hv h hN hI hp, fun ha => ?_⟩
  by_cases hlate : LateReviewed s r
  · exact Or.inl (clause_late hv.1 hlate)
  · rcases passingAttest_cases hv ha hp with hpass | hreview
    · by_cases hg : GateLets s t r
      · exact Or.inr (Or.inl (clause7_attest hv ha hlate hpass hg))
      · exact Or.inr (Or.inr (Or.inl (clause_heldAny hv ha hlate hpass hg)))
    · exact Or.inr (Or.inr (Or.inr (clause_reviewAttestRefused hv ha hlate hreview)))

theorem clause8_any (hv : Valid s r) (hf : Failed s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ Returns s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ NormalReturnOutcome s t r (report s t r) ∨
       (ReturnsInputs s t r (report s t r) ∨ HoldsInputs s t r (report s t r)) ∨
         StaysToldAttest s t r (report s t r)) := by
  refine ⟨fun h hN hI => clause8 hv h hN hI hf, fun ha => ?_⟩
  by_cases hlate : LateReviewed s r
  · exact Or.inl (clause_late hv.1 hlate)
  · rcases failedAttest_cases hv ha hf with hfail | hreject
    · by_cases hnormal : NormalReturnAttest s t r
      · exact Or.inr (Or.inl (clause_normalReturnAttest hv ha hlate hfail hnormal))
      · have himp : implements (failTask s t r) = false := by
          cases h : implements (failTask s t r)
          · rfl
          · exact absurd (Or.inl h) hnormal
        have hin : attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [] :=
          fun h => hnormal (Or.inr h)
        by_cases hempty : failedOf (failBase s t r) (Case.index s r) = []
        · exact Or.inr (Or.inl (clause_emptyFailedAttest hv ha hlate hfail ⟨himp, hin, hempty⟩))
        · rcases Bool.eq_false_or_eq_true (aTaskVerifies (failBase s t r).s.tasks) with hvt | hvt
          · exact Or.inr (Or.inr (Or.inl (Or.inr (clause_holdsInputs hv ha hlate hfail himp hin hempty hvt))))
          · exact Or.inr (Or.inr (Or.inl (Or.inl (clause_inputsReturn hv ha hlate hfail himp hin hempty hvt))))
    · exact Or.inr (Or.inr (Or.inr (clause_reviewRejectRefused hv ha hlate hreject)))

/-- R6 on either kind of plan (N4, LEGION 2026-12-17 23:05Z, confirmed 2026-12-18 07:39Z; R7: "its step passes"): the
rejected review round of a task whose work is on main tells the reviewer once that the failure is main's, and its step
passes (`MovesOnMain`, `MovesOnMainAttest`). -/
theorem clauseMergedRejected_any (hv : Valid s r) (hm : MergedRejected s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ MovesOnMain s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ MovesOnMainAttest s t r (report s t r)) := by
  refine ⟨fun ha => clause_mergedRejected hv ha hm, fun ha => ?_⟩
  by_cases hlate : LateReviewed s r
  · exact Or.inl (clause_late hv.1 hlate)
  · exact Or.inr (clause_mergedRejected_attest hv ha hlate hm)


theorem stillAttest_of_still (hv : Valid s r) (ha : s.attests = true) (hs : Still s t r) : StillAttest s t r := by
  obtain ⟨hnp, hnf, hnh, hns, hnm, hrr⟩ := hs
  by_cases hP : Case.stands s r = Planning
  · exact absurd (Or.inl hP) hnp
  by_cases hR : Case.stands s r = Retro
  · exact absurd (Or.inr (Or.inl hR)) hnp
  by_cases hI : reportImplements s r = true
  · have hlm : appliesImplementation s.pullRequest = false := by
      cases h : appliesImplementation s.pullRequest
      · rfl
      · exact absurd (Or.inr (Or.inr (Or.inl ⟨hI, h, fun hh => hnh ⟨hI, hh⟩⟩))) hnp
    exact Or.inl ⟨hI, hlm, fun hh => hnh ⟨hI, hh⟩⟩
  by_cases hT : Case.stands s r = Testing ∨ Case.stands s r = StepPhase
  · have hpass : r.verdict ≠ VerdictPass := fun h =>
      hnp (Or.inr (Or.inr (Or.inr (Or.inl ⟨hT, h, Bool.eq_false_iff.mpr hI⟩))))
    have hfail : r.verdict ≠ VerdictFail := fun h => hnf (Or.inl ⟨hT, h⟩)
    exact Or.inr (Or.inl ⟨hT, hpass, hfail⟩)
  by_cases hV : Case.stands s r = Reviewing
  · have hopen : (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1 = .roundOpen := by
      cases h : (RoundRules.roundRule (reviewState s r) (Case.task s r) (completedRow s t r) t).1
      · rfl
      · exact absurd (Or.inr (Or.inr (Or.inr (Or.inr ⟨hV, h⟩)))) hnp
      · cases hm : onMain (Case.task s r)
        · exact absurd (Or.inr ⟨hV, h, hm⟩) hnf
        · exact absurd ⟨hV, h, hm⟩ hnm
      · exact absurd ⟨hV, h⟩ hns
    exact Or.inr (Or.inr (Or.inl ⟨hV, by rw [roundRule_taken hv ha]; exact hopen⟩))
  · obtain ⟨hTe, hSt⟩ := not_or.mp hT
<<<<<<< HEAD
    exact Or.inr (Or.inr (Or.inr ⟨hP, hR, hI, hTe, hSt, hV, hrr⟩))

||||||| merged common ancestors
    exact Or.inr (Or.inr (Or.inr ⟨hP, hR, hI, hTe, hSt, hV⟩))
=======
    have hi : Case.stands s r ≠ Implementing := fun h =>
      hI (by simp [reportImplements, implementationCompletion, h])
    exact Or.inr (Or.inr (Or.inr ⟨hP, hR, hi, hTe, hSt, hV⟩))
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
theorem clauseHeld_any (hv : Valid s r) (hh : HeldImplementation s r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧
        Stays s t r (report s t r).1 (report s t r).2 (fun _ => [missingNotice s r]))
      (LateReviewOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) (fun _ => [missingNotice s r])) := by
  refine ⟨fun ha => clause_held hv ha hh, fun ha => ?_⟩
  by_cases hl : LateReviewed s r
  · exact Or.inl (clause_late hv.1 hl)
  · exact Or.inr (clause_held_attest hv ha hl hh)

theorem clauseStill_any (hv : Valid s r) (hs : Still s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 (roundOf s t r))
      (LateReviewOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) (roundOf s t r)) := by
  refine ⟨fun ha hN hI => clause_still hv ha hN hI hs, fun ha => ?_⟩
  by_cases hl : LateReviewed s r
  · exact Or.inl (clause_late hv.1 hl)
  · exact Or.inr (clause_still_attest hv ha hl (stillAttest_of_still hv ha hs))

theorem clauseMerger_any (hT : Taken s r) (hnc : ¬ Current s r) (hm : MergerCompletes s r) :
    PlanCases s (MergerOutcome s t r (report s t r).1 (report s t r).2)
      (∃ pre : Stepping, Settles pre (report s t r) ∧ MergerOutcome s t r pre.s pre.effects) :=
  ⟨fun ha hN hI => (clause_left hT hnc ha hN hI).1 hm, fun _ => (clause_left_any hT hnc).1 hm⟩

theorem clauseLeft_any (hT : Taken s r) (hnc : ¬ Current s r) (hm : ¬ MergerCompletes s r) :
    PlanCases s (LeftOutcome s t r (report s t r).1 (report s t r).2)
      (∃ pre : Stepping, Settles pre (report s t r) ∧ LeftOutcome s t r pre.s pre.effects) :=
  ⟨fun ha hN hI => (clause_left hT hnc ha hN hI).2 hm, fun _ => (clause_left_any hT hnc).2 hm⟩

theorem clauseStuck_any (hv : Valid s r) (hs : Stuck s t r) :
    PlanCases s (StuckOutcome s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ StuckAttest s t r (report s t r)) := by
  refine ⟨fun ha hN hI => clause_stuck hv ha hN hI hs, fun ha => ?_⟩
  by_cases hl : LateReviewed s r
  · exact Or.inl (clause_late hv.1 hl)
  · exact Or.inr (clause_stuck_attest hv ha hl hs.1
      (by rw [reviewRound_taken hv ha]; exact RoundRules.copy_outcome hs.2))

theorem clauseDefer_any (hv : Valid s r) (hd : DeferredRound s t r) :
    PlanCases s (DeferOutcome s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) (roundOf s t r)) := by
  refine ⟨fun ha hN hI => clause_defer hv ha hN hI hd, fun ha => ?_⟩
  by_cases hl : LateReviewed s r
  · exact Or.inl (clause_late hv.1 hl)
  · refine Or.inr (clause_defer_attest hv ha hl ?_)
    unfold DeferredRoundAttest
    rw [roundRule_taken hv ha]
    exact hd


/-- What a stale step's pass at the merge leaves, from the stepping `B`, `p` the passed place: where `p` heads the
reruns of the task `T` at `i`, every task as it stood but `T`, which keeps its place and leaves `p` from its reruns
(`Rows.passedRerun`), and `T`'s run ends passed right after `B`'s effects; what follows (the next stale step's start, or
with none left the merger's tell, A8) moves no task, but where that was the last rerun of a task whose own pull request
merged to main with no close held (`Rows.rerunTakes`), the merge already made is taken: `T`, verifying, is written at
the index of its id (CoreDeletions-2's bc1627a4; Go `approval.go:224-247` at 1d26d7c0). Where `p` does not head them,
no task moves and the effects only grow. -/
def RerunPassesFrom (B : Stepping) (i : Nat) (p : Int64) (w : StepRecord) (pre : Stepping) : Prop :=
  ((B.s.tasks.getD i default).reruns.head? = some p →
    (pre.s.tasks = putTask B.s.tasks i (Rows.passedRerun B i) ∨
      Rows.rerunTakes B i w = true ∧
        pre.s.tasks = putTask (putTask B.s.tasks i (Rows.passedRerun B i))
          (taskIndex (putTask B.s.tasks i (Rows.passedRerun B i)) (Rows.passedRerun B i).id).1
          { Rows.passedRerun B i with state := TaskVerifying }) ∧
    ∃ l, Same pre.effects (B.effects ++ endStepOf { w with result := ResultPassed } :: l)) ∧
  ((B.s.tasks.getD i default).reruns.head? ≠ some p → pre.s.tasks = B.s.tasks ∧ B.effects <+: pre.effects)

/-- What a stale step's fail at the merge leaves: its task returned out of the merge owing no rerun (LEGION's Q2: "that
return leaves the merge"). -/
def RerunReturns (i : Nat) (pre : Stepping) : Prop := (pre.s.tasks.getD i default).reruns = []

/-- R5 (LEGION 2026-12-17 23:31Z, point 2: a stale step runs again in place at its task's merge, and the merger merges
once it passed again; LEGION's Q2: "that return leaves the merge"; 2026-12-18 15:32Z: at a rerun on work on main a
request for changes passes the run): the report of such a step (`Case.rerun`), on either kind of plan, before the
attestations settle, from rule 17's taken step (`takenSt`, with the read head kept at a step's phase, `rerunTaken`).
A pass of a test or step leaves its place from the task's reruns and ends its run passed (`RerunPassesFrom`); so does a
fail on work on main (LEGION 2026-12-18 15:32Z (b): "its step passes" at a rerun means that run passes; the copy's fix of
2026-12-18, Main's decision on `S3Sheet.MergedWalk`'s finding); a fail on other work returns the task out of the merge
owing no rerun (`RerunReturns`). Since S3Sheet's copy change of 2026-12-18 (LEGION
2026-12-17 23:31Z, point 2: "a pass records and moves nothing"), the report of a planning, retro or implementing step
that runs again is its pass too (`RerunPassesFrom`), the implementing one after the tell of the pull request's other
head, which moves no task. A reviewer's round at its review step's rerun
(`reviewRerun`) settles there: an approval passes the run, and so does a request for changes on work on main after the
reviewer is told once (`TellsOnly`); one on other work returns the task owing no rerun where its rejection of the inputs
holds, else the round opens; any other round, or a review step that is not the first stale one, moves no task. -/
def RerunOutcomeWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧
    ((phaseOf s r = Testing ∨ phaseOf s r = StepPhase) → r.verdict = VerdictPass →
      RerunPassesFrom (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r) pre) ∧
    ((phaseOf s r = Testing ∨ phaseOf s r = StepPhase) → r.verdict = VerdictFail → onMain (Case.task s r) = true →
      RerunPassesFrom (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r) pre) ∧
    ((phaseOf s r = Testing ∨ phaseOf s r = StepPhase) → r.verdict = VerdictFail → onMain (Case.task s r) = false →
      (s.tasks.map (·.id)).Nodup → RerunReturns (Case.index s r) pre) ∧
    ((phaseOf s r = Planning ∨ phaseOf s r = Retro) →
      RerunPassesFrom (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r) pre) ∧
    (phaseOf s r = Implementing →
      (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = false →
      RerunPassesFrom (rerunTaken s t r) (Case.index s r) (Case.place s r) (worked s t r) pre) ∧
    (phaseOf s r = Implementing →
      (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = true →
      pre.s.tasks = (takenSt s t r).s.tasks) ∧
    (phaseOf s r = Reviewing →
      let T := (takenSt s t r).s.tasks.getD (Case.index s r) default
      let rd := reviewRound (takenSt s t r).s T (completedRow s t r) t
      (reviewRerun T = false → RoundSet (takenSt s t r).s.tasks pre.s.tasks (Case.index s r)) ∧
      (reviewRerun T = true → rd.outcome = .roundApproved →
        RerunPassesFrom (reviewBase s t r) (Case.index s r) (rolePlace T Reviewer) (worked s t r) pre) ∧
      (reviewRerun T = true → rd.outcome = .roundRejected → onMain T = true →
        ∃ X, TellsOnly (reviewBase s t r) X ∧
          RerunPassesFrom X (Case.index s r) (rolePlace T Reviewer) (worked s t r) pre) ∧
      (reviewRerun T = true → rd.outcome = .roundRejected → onMain T = false →
        (reviewRejects s t r).1 = true →
        (s.tasks.map (·.id)).Nodup → RerunReturns (Case.index s r) pre) ∧
      (reviewRerun T = true → rd.outcome = .roundRejected → onMain T = false →
        (reviewRejects s t r).1 = false →
        RoundSet (takenSt s t r).s.tasks pre.s.tasks (Case.index s r)) ∧
      (rd.outcome ≠ .roundApproved → rd.outcome ≠ .roundRejected →
        RoundSet (takenSt s t r).s.tasks pre.s.tasks (Case.index s r)))

/-- `RerunOutcomeWith` with the copy's settle (`Settles`). -/
abbrev RerunOutcome := RerunOutcomeWith Settles

theorem rerunPassed_passes {B Y : Stepping} {i : Nat} {p : Int64} {w : StepRecord}
    (ht : Y.s.tasks = (rerunPassed B i p w).s.tasks) (he : (rerunPassed B i p w).effects <+: Y.effects) :
    RerunPassesFrom B i p w Y := by
  refine ⟨fun hh => ?_, fun hh => ?_⟩
  · have hc : ((B.s.tasks.getD i default).reruns.head? != some p) = false := by
      rw [hh]; exact bne_self_eq_false _
    rw [Rows.rerunPassed_eq] at ht he
    simp only [hc, Bool.false_eq_true, ↓reduceIte] at ht he
    have hsame : ∀ l, (Rows.rerunEnded B i w).effects ++ l = Y.effects →
        ∃ l, Same Y.effects (B.effects ++ endStepOf { w with result := ResultPassed } :: l) := by
      intro l hl
      refine ⟨l, ?_⟩
      unfold Same
      rw [← hl]
      simp [Rows.rerunEnded, emit_eq, unId, endStepOf, List.map_append, Rows.forgetRunningAgent_effects]
    by_cases htk : Rows.rerunTakes B i w = true
    · simp only [htk, ↓reduceIte] at ht he
      refine ⟨Or.inr ⟨htk, ?_⟩, ?_⟩
      · rw [ht, Rows.takeMerge_tasks, Rows.rerunEnded_tasks]
      · obtain ⟨l, hl⟩ := List.IsPrefix.trans (Rows.ext_takeMerge _ _ _ _ _ (List.prefix_refl _)) he
        exact hsame l hl
    · simp only [htk, Bool.false_eq_true, ↓reduceIte] at ht he
      refine ⟨Or.inl ?_, ?_⟩
      · rw [ht, Rows.tellMerger_tasks, Rows.oweRerun_tasks, Rows.rerunEnded_tasks]
      · obtain ⟨l, hl⟩ := List.IsPrefix.trans
          (Rows.ext_tellMerger _ i (Rows.ext_oweRerun _ i _ (List.prefix_refl _))) he
        exact hsame l hl
  · have hc : ((B.s.tasks.getD i default).reruns.head? != some p) = true := by simpa using hh
    rw [Rows.rerunPassed_eq] at ht he
    simp only [hc, ↓reduceIte] at ht he
    exact ⟨ht, he⟩

theorem endRound_prefix (st : Stepping) (ti : Nat) : st.effects <+: (endRound st ti).effects := by
  unfold endRound
  dsimp only
  split
  · exact Rows.ext_emit _ _ (List.prefix_refl _)
  · exact List.prefix_refl _

/-- Where its task holds no round, the end of the round obligation ends none: it writes no task. -/
theorem endRound_tasks_zero {X : Stepping} {ti : Nat} (h : (X.s.tasks.getD ti default).round = 0) :
    (endRound X ti).s.tasks = X.s.tasks := by
  have he : endRound X ti = X := by
    unfold endRound
    dsimp only
    rw [if_neg (by rw [h]; simp)]
  rw [he]

/-- The end of the round obligation keeps the reruns of its task: it writes at most its round. -/
theorem endRound_reruns (X : Stepping) (ti : Nat) :
    ((endRound X ti).s.tasks.getD ti default).reruns = (X.s.tasks.getD ti default).reruns := by
  obtain ⟨y, hy⟩ := (endRound_tasks X ti).getD ti
  rw [hy]

/-- A stale step's pass keeps the round of its task, the take of a merge already made included. -/
theorem rerunPassed_round {B : Stepping} {i : Nat} {p : Int64} {w : StepRecord} (hi : i < B.s.tasks.length) :
    ((rerunPassed B i p w).s.tasks.getD i default).round = (B.s.tasks.getD i default).round := by
  have hP : (putTask B.s.tasks i (Rows.passedRerun B i)).getD i default = Rows.passedRerun B i :=
    getD_putTask_self hi
  rcases Rows.rerunPassed_tasks B i p w with e | e | ⟨-, -, e⟩
  · rw [e]
  · rw [e, hP]; rfl
  · rw [e]
    generalize (taskIndex (putTask B.s.tasks i (Rows.passedRerun B i)) (Rows.passedRerun B i).id).1 = k
    by_cases hk : k = i
    · subst hk
      simp only [putTask]
      rw [getD_set_self_proof (by simpa using hi)]
      rfl
    · simp only [putTask]
      rw [getD_set_ne_proof (fun h => hk h.symm), getD_set_self_proof hi]
      rfl

theorem roundSet_roundOpens {a : List Task} {X : Stepping} {ti : Nat} (h : X.s.tasks = a) (by_ : String)
    (_w : StepRecord) : RoundSet a (roundOpens X ti by_).s.tasks ti := by
  rw [← h]
  exact C5Reach.roundOpens_tasks X ti by_

/-- A round neither approved nor rejected moves no task: it writes at most the round of its task (`roundOpens`). -/
theorem settleRound_roundSet {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord}
    (h1 : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome ≠ .roundApproved)
    (h2 : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome ≠ .roundRejected) :
    RoundSet st.s.tasks (settleRound st ti row by_ at' c n w).s.tasks ti := by
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  generalize hrd : reviewRound st.s (st.s.tasks.getD ti default) row at' = rd at h1 h2
  obtain ⟨o, c', hd, oth, b⟩ := rd
  cases o <;> simp_all <;> first
    | exact C5Reach.roundOpens_tasks _ _ _ _
    | (split
       · exact roundSet_roundOpens (C5Reach.tellStuckMergeState_tasks _ _ _ _ _) _ _
       · exact roundSet_roundOpens (C5Reach.stuckRound_tasks _ _ _ _ _) _ _)

theorem rolePlace_round (T : Task) (k : Int64) (role : String) :
    rolePlace { T with round := k } role = rolePlace T role := rfl

theorem reviewRerun_round (T : Task) (k : Int64) : reviewRerun { T with round := k } = reviewRerun T := rfl

theorem rerunTaken_tasks : (rerunTaken s t r).s.tasks = (takenSt s t r).s.tasks := by
  unfold rerunTaken
  split <;> rfl

theorem takenSt_ids (hc : Case.current s r = true) :
    (takenSt s t r).s.tasks.map (·.id) = s.tasks.map (·.id) := by
  cases ha : s.attests
  · unfold takenSt
    simp only [hc, ha, Bool.and_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, closeOwed_eq, spend]
  · exact ids_of_noTaskMoves (takenSt_frame (t := t) hc ha).2.2.2.2.2

/-- Rule 17's taken task stands where the report's task stands, on either kind of plan. -/
theorem takenTask_standing (hv : Valid s r) :
    standing ((takenSt s t r).s.tasks.getD (Case.index s r) default) = standing (Case.task s r) := by
  cases ha : s.attests
  · unfold takenSt
    simp only [hv.2, ha, Bool.and_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, closeOwed_eq,
      spend]
  · exact (standing_round _ 0).symm.trans
      ((congrArg standing (reviewTask_eq (t := t) (takenSt_lt hv ha))).symm.trans (reviewTask_standing hv ha))

/-- R5: the report of a stale step that runs again in place at its task's merge, on either kind of plan. -/
theorem clause_rerun (hv : Valid s r) (hnl : ¬ LateReviewed s r) (hr : Case.rerun s r = true) :
    RerunOutcome s t r (report s t r) := by
  have hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ hnl
  obtain ⟨hlt, -⟩ := hv.found
  have hids := takenSt_ids (t := t) (rerun_current hr)
  have hlen : Case.index s r < (takenSt s t r).s.tasks.length := by
    have := congrArg List.length hids
    simp only [List.length_map] at this
    rw [this]; exact hlt
  have hN' : ∀ (X : Stepping), X.s.tasks = (takenSt s t r).s.tasks → (s.tasks.map (·.id)).Nodup →
      (X.s.tasks.map (·.id)).Nodup := fun X hX hN => by rw [hX, hids]; exact hN
  refine ⟨afterTaken s t r, by rw [report_afterTaken hv.1]; rfl, fun hT hp => ?_, fun hT hf hm => ?_,
    fun hT hf hm hN => ?_, fun hT => ?_, fun hI hg => ?_, fun hI hg => ?_, fun hR => ?_⟩
  · have h1 : (phaseOf s r == Planning || phaseOf s r == Retro) = false := by
      rcases hT with h | h <;> rw [h] <;> decide
    have h2 : (phaseOf s r == Implementing) = false := by rcases hT with h | h <;> rw [h] <;> decide
    have h3 : (phaseOf s r == Testing || phaseOf s r == StepPhase) = true := by
      rcases hT with h | h <;> rw [h] <;> decide
    rw [afterTaken_rerun_test hl hr h1 h2 h3]
    simp only [hp, beq_self_eq_true, ↓reduceIte]
    exact rerunPassed_passes rfl (List.prefix_refl _)
  · have h1 : (phaseOf s r == Planning || phaseOf s r == Retro) = false := by
      rcases hT with h | h <;> rw [h] <;> decide
    have h2 : (phaseOf s r == Implementing) = false := by rcases hT with h | h <;> rw [h] <;> decide
    have h3 : (phaseOf s r == Testing || phaseOf s r == StepPhase) = true := by
      rcases hT with h | h <;> rw [h] <;> decide
    have hnp : (VerdictFail == VerdictPass) = false := by decide
    rw [afterTaken_rerun_test hl hr h1 h2 h3]
    simp only [hf, hm, hnp, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte]
    exact rerunPassed_passes rfl (List.prefix_refl _)
  · have h1 : (phaseOf s r == Planning || phaseOf s r == Retro) = false := by
      rcases hT with h | h <;> rw [h] <;> decide
    have h2 : (phaseOf s r == Implementing) = false := by rcases hT with h | h <;> rw [h] <;> decide
    have h3 : (phaseOf s r == Testing || phaseOf s r == StepPhase) = true := by
      rcases hT with h | h <;> rw [h] <;> decide
    have hnp : (VerdictFail == VerdictPass) = false := by decide
    rw [afterTaken_rerun_test hl hr h1 h2 h3]
    simp only [hf, hm, hnp, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte]
    exact MergeKept.returnWork_cleared _ _ _ _ _ _ _ (hN' _ rerunTaken_tasks hN) (by rw [rerunTaken_tasks]; exact hlen)
  · have h1 : (phaseOf s r == Planning || phaseOf s r == Retro) = true := by
      rcases hT with h | h <;> rw [h] <;> decide
    rw [afterTaken_rerun_plan hl hr h1]
    exact rerunPassed_passes rfl (List.prefix_refl _)
  · have h1 : (phaseOf s r == Planning || phaseOf s r == Retro) = false := by rw [hI]; decide
    have h2 : (phaseOf s r == Implementing) = true := by rw [hI]; decide
    rw [afterTaken_rerun_implementing hl hr h1 h2]
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    exact rerunPassed_passes rfl (List.prefix_refl _)
  · have h1 : (phaseOf s r == Planning || phaseOf s r == Retro) = false := by rw [hI]; decide
    have h2 : (phaseOf s r == Implementing) = true := by rw [hI]; decide
    rw [afterTaken_rerun_implementing hl hr h1 h2]
    simp only [hg, ↓reduceIte]
    rfl
  · rw [afterTaken_rerun_review hl hr (by rw [hR]; decide),
      show (clearRound (takenSt s t r) (Case.index s r)).2 = reviewBase s t r from rfl]
    dsimp only
    have hBR : RoundSet (takenSt s t r).s.tasks (reviewBase s t r).s.tasks (Case.index s r) :=
      clearRound_tasks _ _
    have hBlen : Case.index s r < (reviewBase s t r).s.tasks.length := by rw [hBR.length]; exact hlen
    have hNB : (s.tasks.map (·.id)).Nodup → ((reviewBase s t r).s.tasks.map (·.id)).Nodup := fun hN => by
      rw [hBR.ids, hids]; exact hN
    have hrej := (rejectedAttestation_shape (reviewBase s t r)
      ((reviewBase s t r).s.tasks.getD (Case.index s r) default) (completedRow s t r)).1
    have hrt : (rejectedAttestation (reviewBase s t r) ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
        (completedRow s t r)).2.s.tasks = (reviewBase s t r).s.tasks := by rw [hrej.2]
    have hBT : (reviewBase s t r).s.tasks.getD (Case.index s r) default =
        { (takenSt s t r).s.tasks.getD (Case.index s r) default with round := 0 } := getD_putTask_self hlen
    generalize hT : (takenSt s t r).s.tasks.getD (Case.index s r) default = T at hBT ⊢
    have hX0 : ∀ X : Stepping, X.s.tasks = (reviewBase s t r).s.tasks → ∀ p,
        ((rerunPassed X (Case.index s r) p (worked s t r)).s.tasks.getD (Case.index s r) default).round = 0 :=
      fun X hX p => by rw [rerunPassed_round (by rw [hX]; exact hBlen), hX, hBT]
    refine ⟨fun hrr => ?_, fun hrr ho => ?_, fun hrr ho hm => ?_, fun hrr ho hm hj hN => ?_,
      fun hrr ho hm hj => ?_, fun h1 h2 => ?_⟩
    · have hrd : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r) t).outcome = .roundOpen := by
        rw [hBT, reviewRound_reviewBase, reviewRound_round]
        have hrd0 : reviewRound (takenSt s t r).s T (completedRow s t r) t = default := by
          unfold reviewRound roundStands
          have hsm : (standing T == Reviewing) = false := by
            have h1 : standing T = Merging := by
              rw [← hT]
              exact (takenTask_standing (t := t) hv).trans (rerun_stands hr)
            rw [h1]
            decide
          simp [hsm, hrr]
        exact (congrArg Round.outcome hrd0).trans rfl
      exact hBR.trans (RoundSet.trans (settleRound_roundSet (by rw [hrd]; decide) (by rw [hrd]; decide))
        (endRound_tasks _ _))
    · have hrr' : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = true := by
        rw [hBT, reviewRerun_round]; exact hrr
      have ho' : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r) t).outcome = .roundApproved := by
        rw [hBT, reviewRound_reviewBase, reviewRound_round]; exact ho
      rw [settleRound_rerunApproved hrr' ho', hBT, rolePlace_round]
      exact rerunPassed_passes (endRound_tasks_zero (hX0 _ rfl _)) (endRound_prefix _ _)
    · have hrr' : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = true := by
        rw [hBT, reviewRerun_round]; exact hrr
      have ho' : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r) t).outcome = .roundRejected := by
        rw [hBT, reviewRound_reviewBase, reviewRound_round]; exact ho
      have hm' : onMain ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = true := by
        rw [hBT, onMain_round]; exact hm
      rw [settleRound_rerunMergedRejected hm' hrr' ho', hBT, rolePlace_round]
      exact ⟨_, tellRejection_shape _ _ _ _, rerunPassed_passes
        (endRound_tasks_zero (hX0 _ (tellRejection_tasks _ _ _ _ _) _)) (endRound_prefix _ _)⟩
    · have hrr' : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = true := by
        rw [hBT, reviewRerun_round]; exact hrr
      have ho' : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r) t).outcome = .roundRejected := by
        rw [hBT, reviewRound_reviewBase, reviewRound_round]; exact ho
      have hm' : onMain ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false := by
        rw [hBT, onMain_round]; exact hm
      have hj' : (rejectedAttestation (reviewBase s t r) ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r)).1 = true := hj
      rw [settleRound_rerunRejected hm' hrr' ho']
      simp only [hj', ↓reduceIte]
      unfold RerunReturns
      rw [endRound_reruns]
      exact MergeKept.returnWork_cleared _ _ _ _ _ _ _ (by rw [hrt]; exact hNB hN) (by rw [hrt]; exact hBlen)
    · have hrr' : reviewRerun ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = true := by
        rw [hBT, reviewRerun_round]; exact hrr
      have ho' : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r) t).outcome = .roundRejected := by
        rw [hBT, reviewRound_reviewBase, reviewRound_round]; exact ho
      have hm' : onMain ((reviewBase s t r).s.tasks.getD (Case.index s r) default) = false := by
        rw [hBT, onMain_round]; exact hm
      have hj' : (rejectedAttestation (reviewBase s t r) ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r)).1 = false := hj
      rw [settleRound_rerunRejected hm' hrr' ho']
      simp only [hj', Bool.false_eq_true, ↓reduceIte]
      exact hBR.trans ((roundSet_roundOpens ((tellRejection_tasks _ _ _ _ _).trans hrt) _ _).trans
        (endRound_tasks _ _))
    · have h1' : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r) t).outcome ≠ .roundApproved := by
        rw [hBT, reviewRound_reviewBase, reviewRound_round]; exact h1
      have h2' : (reviewRound (reviewBase s t r).s ((reviewBase s t r).s.tasks.getD (Case.index s r) default)
          (completedRow s t r) t).outcome ≠ .roundRejected := by
        rw [hBT, reviewRound_reviewBase, reviewRound_round]; exact h2
      exact hBR.trans (RoundSet.trans (settleRound_roundSet h1' h2') (endRound_tasks _ _))
end


/-! ## The statement -/

/-- INFRA-6532 R9 of one answer `out` to a report `r` at time `t` in state `s`. -/
def ValidReportAdvancesOn (out : State × List Effect) (s : State) (t : Core.Time) (r : Report) : Prop :=
    let s' := out.1
    let effs := out.2
    (InvalidReturnTo r → Refused s 400 "INVALID_RETURN_TO" out) ∧
    (Taken s r → (appliedOf s.applied r.key).2 = false →
      (appliedOf s'.applied r.key).2 = true ∧ (appliedOf s'.applied r.key).1.report = r.body) ∧
    ((appliedOf s.applied r.key).2 = false → (appliedOf s'.applied r.key).2 = false →
      ∃ l f, effs = l ++ [f] ∧ f.kind = EffectRefuse) ∧
    (NoRun s r → RepeatsReceipt s r → Refused s 409 "HANDOFF_ALREADY_RECORDED" out) ∧
    (NoRun s r → ¬ RepeatsReceipt s r → Refused s 409 "HANDOFF_NO_RUN" out) ∧
    (StaleAttempt s r → RefusedSpent s r "HANDOFF_STALE_GENERATION" out) ∧
    (AnotherAuthor s r → Refused s 409 "HANDOFF_NOT_THE_STEPS_WORKER" out) ∧
    (StaleEntryAhead s r → ∃ code, Refused s 409 code out) ∧
    (StaleEntryBehind s r → BehindOutcome s r out) ∧
    (Invalid s r → InvalidOutcome s r out) ∧
    (Fenced s r → RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" out) ∧
    (AttestRefused s r → Refused s 409 (AttestRules.attestCodeAt s (Case.task s r) (Case.attestingRow s r)
      (Case.entry s r) r (Case.attestingPlace s r) (Case.current s r) (Case.late s r)) out) ∧
    (Valid s r → Passing s t r →
      PlanCases s (TakenBase s t r s' ∧ Advances s t r s' effs)
        (LateReviewOutcome s t r out ∨ AttestAdvances s t r out ∨
          HeldAnyOutcome s t r out ∨ StaysAttest s t r out (roundOf s t r))) ∧
    (Valid s r → Failed s t r →
      PlanCases s (TakenBase s t r s' ∧ Returns s t r s' effs)
        (LateReviewOutcome s t r out ∨ NormalReturnOutcome s t r out ∨
          (ReturnsInputs s t r out ∨ HoldsInputs s t r out) ∨ StaysToldAttest s t r out)) ∧
    (Valid s r → HeldImplementation s r →
      PlanCases s (TakenBase s t r s' ∧ Stays s t r s' effs (fun _ => [missingNotice s r]))
        (LateReviewOutcome s t r out ∨ StaysAttest s t r out (fun _ => [missingNotice s r]))) ∧
    (Valid s r → Still s t r →
      PlanCases s (TakenBase s t r s' ∧ Stays s t r s' effs (roundOf s t r))
        (LateReviewOutcome s t r out ∨ StaysAttest s t r out (roundOf s t r))) ∧
    (Taken s r → ¬ Current s r → MergerCompletes s r →
      PlanCases s (MergerOutcome s t r s' effs)
        (∃ pre : Stepping, Settles pre out ∧ MergerOutcome s t r pre.s pre.effects)) ∧
    (Taken s r → ¬ Current s r → ¬ MergerCompletes s r →
      PlanCases s (LeftOutcome s t r s' effs)
        (∃ pre : Stepping, Settles pre out ∧ LeftOutcome s t r pre.s pre.effects)) ∧
    (Valid s r → Stuck s t r →
      PlanCases s (StuckOutcome s t r s' effs)
        (LateReviewOutcome s t r out ∨ StuckAttest s t r out)) ∧
    (Taken s r → LateReviewed s r → LateReviewOutcome s t r out) ∧
    (Valid s r → DeferredRound s t r →
      PlanCases s (DeferOutcome s t r s' effs)
        (LateReviewOutcome s t r out ∨ StaysAttest s t r out (roundOf s t r))) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) →
      r.verdict = VerdictPass → GateHolds s t r → GateHoldOutcome s t r out) ∧
    Numbered s out ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → PassingStep s t r → GateLets s t r → AttestAdvances s t r out) ∧
    (Taken s r → ¬ Current s r → MergerCompletes s r → ∃ pre : Stepping, Settles pre out ∧
      MergerOutcome s t r pre.s pre.effects) ∧
    (Taken s r → ¬ Current s r → ¬ MergerCompletes s r → ∃ pre : Stepping, Settles pre out ∧
      LeftOutcome s t r pre.s pre.effects) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → HeldImplementation s r →
      StaysAttest s t r out (fun _ => [missingNotice s r])) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → StillAttest s t r → StaysAttest s t r out (roundOf s t r)) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → Case.stands s r = Reviewing →
      (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundStuck →
      StuckAttest s t r out) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → DeferredRoundAttest s t r →
      StaysAttest s t r out (roundOf s t r)) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → FailedAttest s t r →
      NormalReturnAttest s t r → NormalReturnOutcome s t r out) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → FailedAttest s t r →
      implements (failTask s t r) = false →
      attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [] →
      failedOf (failBase s t r) (Case.index s r) ≠ [] →
      (aTaskVerifies (failBase s t r).s.tasks = false → ReturnsInputs s t r out) ∧
        (aTaskVerifies (failBase s t r).s.tasks = true → HoldsInputs s t r out)) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → FailedAttest s t r →
      EmptyFailedAttest s t r → NormalReturnOutcome s t r out) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → PassingStep s t r →
      GateHoldsAny s t r → HeldAnyOutcome s t r out) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → ReviewAttestRefused s t r →
      StaysAttest s t r out (roundOf s t r)) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → ReviewRejectRefused s t r → StaysToldAttest s t r out) ∧
    (Valid s r → MergedRejected s t r →
      PlanCases s (TakenBase s t r s' ∧ MovesOnMain s t r s' effs)
        (LateReviewOutcome s t r out ∨ MovesOnMainAttest s t r out)) ∧
    (RunSuperseded s r → Refused s 409 "HANDOFF_RUN_SUPERSEDED" out) ∧
    (StalePlace s r → Refused s 409 "HANDOFF_NOT_CURRENT_STEP" out) ∧
    (Valid s r → ¬ LateReviewed s r → Case.rerun s r = true → RerunOutcome s t r out)

/-- INFRA-6532 R9 over a step function, at `NewReport t r`. -/
def ValidReportAdvancesAt (stepFn : State → Event → State × List Effect)
    (s : State) (t : Core.Time) (r : Report) : Prop :=
  ValidReportAdvancesOn (stepFn s (NewReport t r)) s t r

/-- INFRA-6532 R9 over a step function: its answer to every event of kind `Report`, whatever its other fields, at the
event's time and report. -/
def ValidReportAdvances (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventReport → ValidReportAdvancesOn (stepFn s e) s e.«at» e.report

/-- `ValidReportAdvances` read at `NewReport t r`. -/
theorem ValidReportAdvances.at {stepFn : State → Event → State × List Effect} (h : ValidReportAdvances stepFn)
    (s : State) (t : Core.Time) (r : Report) : ValidReportAdvancesAt stepFn s t r :=
  h s (NewReport t r) rfl



namespace Witness

def stepOf (phase role claim : String) (implements : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements }

def line : List LineStep :=
  [stepOf Planning Planner "p", stepOf Implementing Implementer "i" true, stepOf Testing Tester "t",
   stepOf Reviewing Reviewer "v", stepOf Retro Implementer "i", stepOf Merging Merger "m"]

def run (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry, given := true }

def runs : List Run :=
  [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1,
   run 5 Implementer "i" 2, run 6 Merger "m" 1]

def task : Task := { (default : Task) with id := "a", line, state := TaskRunning }

/-- Task `a` running at `place`, each step before it and its own entered once; its pull request open at `h2`,
GitHub's merge state of it clean. -/
def at_ (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
    tasks := [{ task with «at» := place }],
    runs := runs.take place.toNatClampNeg }

/-- The report of `role`'s claim at entry `entry`, its handoff record written where it writes one. -/
def by_ (role claim : String) (entry : Int64) (body : String) : Report :=
  { (default : Report) with
    key := role ++ "-" ++ toString entry, claim, role, task := "a", generation := 3, serving := 3, entry,
    commit := "h2", body, record := "rec",
    version := 1, session := "s" }

def planner : Report := by_ Planner "p" 1 "{}"
def implementer : Report := by_ Implementer "i" 1 "{}"
def tester (verdict : String) : Report := { by_ Tester "t" 1 "{}" with verdict }
def reviewer : Report := by_ Reviewer "v" 1 "{}"
def retro : Report := by_ Implementer "i" 2 ""
def merger : Report := by_ Merger "m" 1 ""

/-- At reviewing, the reviewer's row holding `d`. -/
def reviewing (d : ReviewDecision) : State :=
  { at_ 4 with rows := [{ (default : Row) with task := "a", place := 4, role := Reviewer, decision := d }] }

def approved : ReviewDecision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }
def changes : ReviewDecision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := "fix" }

/-- At testing, the tester's phase entered again (entry 2) by a move that did not move it back. -/
def reentered : State :=
  { at_ 3 with runs := (at_ 3).runs ++ [run 3 Tester "t" 2] }

/-- Task `b`, whose first step, an auditor's step of the type review, has no implementing step before it. -/
def auditing : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with
      id := "b", «at» := 1, state := TaskRunning,
      line := [{ (stepOf StepPhase "auditor" "x") with type := TypeReview }, stepOf Implementing Implementer "i" true] }],
    runs := [{ (run 1 "auditor" "x" 1) with task := "b" }] }

/-- Task `b` at its auditor's step of the type review, after its implementation. -/
def audited : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with
      id := "b", «at» := 2, state := TaskRunning,
      line := [stepOf Implementing Implementer "i" true, { (stepOf StepPhase "auditor" "x") with type := TypeReview }] }],
    runs := [{ (run 1 Implementer "i" 1) with task := "b" }, { (run 2 "auditor" "x" 1) with task := "b" }] }

def auditor (verdict : String) : Report :=
  { (default : Report) with
    key := "x-" ++ verdict, claim := "x", role := "auditor", task := "b", generation := 3, serving := 3,
    entry := 1, commit := "h2", verdict }

/-- Task `d`, which implements nothing and needs no task, at its tester's step, which attests, before a review: no
input is named, and no implementing step stands before the tester's. -/
def noInputs : State :=
  { at_ 1 with
    attests := true
    tasks := [{ (default : Task) with
      id := "d", «at» := 1, state := TaskRunning,
      line := [{ (stepOf Testing Tester "t") with attests := true }, stepOf Reviewing Reviewer "v"] }],
    runs := [{ (run 1 Tester "t" 1) with task := "d" }] }

def noInputsTester : Report := { tester VerdictFail with task := "d" }

/-- Task `c` at testing, its last step, or before the owner's acceptance where `accepts`. -/
def lastTest (accepts : Bool) : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with
      id := "c", «at» := 2, state := TaskRunning,
      line := [stepOf Implementing Implementer "i" true, stepOf Testing Tester "t"] ++
        if accepts then [stepOf Accepting Architect "o"] else [] }],
    runs := [{ (run 1 Implementer "i" 1) with task := "c" }, { (run 2 Tester "t" 1) with task := "c" }] }

def lastTester : Report := { tester VerdictPass with task := "c" }

/-- Task `a` at verifying, waiting for its merger's completion. -/
def verifying : State :=
  { at_ 6 with mergerOwed := true, tasks := [{ task with «at» := 6, state := TaskVerifying }] }

/-- Task `a` at reviewing, whose owner works its retro, the owner's architect `own`. -/
def ownersRetro : State :=
  { reviewing approved with ownArchitect := "own", tasks := [{ task with «at» := 4, ownersRetro := true }] }

def busyReview : State :=
  { at_ 3 with tasks := (at_ 3).tasks ++
      [{ (default : Task) with
          id := "b", «at» := 1, state := TaskRunning,
          line := [stepOf Reviewing Reviewer "v"] }] }

/-- `busyReview` after its tester's pass: task `a` waits at reviewing for its reviewer, whom task `b` holds. -/
def busyHeld : State := (step busyReview (NewReport 200 (tester VerdictPass))).1

/-- `busyHeld` with task `b` done, so `a`'s reviewer is free. -/
def busyFreed : State :=
  { busyHeld with tasks := busyHeld.tasks.set 1 { busyHeld.tasks.getD 1 default with state := TaskDone } }

/-- The work point of `a`'s held start. -/
def startPointA : Event := NewWorkPoint 300 "start" "L-7/a/4/reviewer/agent-wait" 1

/-- A task of id `a` at the implementer's step, in state `state`, waiting for `wait`. -/
def dupTask (state wait : String) : Task :=
  { (default : Task) with id := "a", line := [stepOf Implementing Implementer "i"], «at» := 1, state, wait }

/-- Three tasks of id `a`: the first waits for its agent, the second is done, the third waits for nothing. -/
def dupState : State :=
  { (default : State) with
    tasks := [dupTask TaskRunning WaitAgent, dupTask TaskDone "", dupTask TaskRunning ""] }

/-- A wait of task `a` at its implementer's step. -/
def dupWaiter : AgentWaiter := { (default : AgentWaiter) with task := "a", place := 1, role := Implementer, claim := "i" }

def mergeOnlyTask : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning, retroHeldTold := ["old"],
  line := [{ (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }

def mergeOnlyState : State := { (default : State) with
  tasks := [mergeOnlyTask],
  pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true } }

def mergeOnlyStepping : Stepping := { s := mergeOnlyState, effects := [], «at» := 0 }

end Witness

section Coverage

open Witness

theorem merge_entry_clears_retro_hold :
    HoldPoint mergeOnlyTask ∧ (stepAt mergeOnlyTask 1).1.phase ≠ Retro ∧
    (retroHoldOf mergeOnlyState mergeOnlyTask).2 = false ∧
    childrenHold mergeOnlyStepping mergeOnlyTask "testing" = false ∧
    ((enter mergeOnlyStepping mergeOnlyTask false default ""
      { (default : Notice) with kind := "phase-finished" }).s.tasks.getD 0 default).retroHeldTold = [] ∧
    mergeOnlyTask.retroHeldTold = ["old"] := by
  decide +kernel

/-- The busy-review entry holds the task's start for its agent: `await_agent`, the start's `open` for that wait,
then the phase-finished notice and the run's end. -/
theorem busy_review_entry :
    Valid busyReview (tester VerdictPass) ∧
    ((step busyReview (NewReport 200 (tester VerdictPass))).1.tasks.getD 0 default).«at» = 4 ∧
    ((step busyReview (NewReport 200 (tester VerdictPass))).1.tasks.getD 0 default).wait = WaitAgent ∧
    (step busyReview (NewReport 200 (tester VerdictPass))).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen, EffectNotice, EffectEndStep] ∧
    ((step busyReview (NewReport 200 (tester VerdictPass))).2.getD 1 default).«open».kind = "start" ∧
    ((step busyReview (NewReport 200 (tester VerdictPass))).2.getD 1 default).«open».subject =
      "L-7/a/4/reviewer/agent-wait" ∧
    ((step busyReview (NewReport 200 (tester VerdictPass))).2.getD 1 default).«open».episode = 1 ∧
    ((step busyReview (NewReport 200 (tester VerdictPass))).2.getD 1 default).«open».workLimit = Core.StartBound := by
  decide +kernel

theorem valid_report_advances_coverage_0 : InvalidReturnTo { planner with returnTo := -1 } := by decide

theorem valid_report_advances_coverage_3 :
    (NoRun { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }
        { merger with serving := 0 } ∧
      RepeatsReceipt { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }
        { merger with serving := 0 }) ∧
    (NoRun (at_ 1) { planner with serving := 0 } ∧ ¬ RepeatsReceipt (at_ 1) { planner with serving := 0 }) ∧
    StaleAttempt (at_ 1) { planner with serving := 2 } ∧ StaleAttempt (at_ 1) { planner with generation := 4 } := by
  decide

/-- The table case of rule 3's repeat (INFRA-6532 (c)): a merger's completion that serves no run (`serving` 0), at the
receipt the merger's taken completion kept in this generation while its task stands in verifying, is refused 409
`HANDOFF_ALREADY_RECORDED`, unspent: the state as it was but for the allocator, and the one refusal, its last effect,
which the route's `AnswerOf` reads. Sent again it is refused the same way. -/
theorem repeated_receipt_refused :
    (step { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }
        (NewReport 300 { merger with serving := 0 })).1 =
      { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }],
                       lastEffect := verifying.lastEffect + 1 } ∧
    ((step { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }
        (NewReport 300 { merger with serving := 0 })).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code))) =
      [(EffectRefuse, 409, "HANDOFF_ALREADY_RECORDED")] ∧
    ((step (step { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }
        (NewReport 300 { merger with serving := 0 })).1 (NewReport 400 { merger with serving := 0 })).2.map
        (fun f => (f.kind, f.refuse.code))) = [(EffectRefuse, "HANDOFF_ALREADY_RECORDED")] := by
  decide +kernel

theorem valid_report_advances_coverage_4 : AnotherAuthor (at_ 1) { planner with claim := "q" } := by
  decide

theorem valid_report_advances_coverage_5a :
    StaleEntryAhead reentered { tester VerdictPass with entry := 3 } ∧
    StaleEntryAhead { reentered with tasks := (at_ 4).tasks } (tester VerdictPass) := by
  decide

theorem valid_report_advances_coverage_5b :
    StaleEntryBehind reentered { tester VerdictPass with commit := "h1" } ∧
    StaleEntryBehind
      { reentered with owed := [{ effect := 9, claim := "t", task := "a", place := 3, role := Tester, entry := 2 }] }
      { tester VerdictPass with commit := "h1" } := by
  decide

theorem valid_report_advances_coverage_6 :
    Invalid (at_ 1) { planner with role := Architect } ∧
    Invalid (at_ 1) { planner with task := "z" } ∧
    Invalid { at_ 1 with tasks := (at_ 1).tasks.map ({ · with state := TaskPassed }) } planner ∧
    Invalid { at_ 3 with rows := [{ (default : Row) with task := "a", place := 1, role := Planner, completed := 50 }] }
      planner ∧
    Invalid { at_ 1 with lingers := true } planner ∧
    Invalid { at_ 3 with tasks := (at_ 3).tasks.map ({ · with state := TaskDone }) } (tester VerdictFail) ∧
    Invalid (at_ 3) { tester VerdictFail with returnTo := 3 } ∧
    Invalid (at_ 1) { planner with body := "" } ∧
    Invalid (at_ 5) { retro with body := "{}" } ∧
    Invalid (at_ 5) { retro with mustRate := true } ∧
    Invalid (at_ 1) { planner with rating := 3 } := by
  decide

/-- The merge forward's fence (rule 14a) and the inputs a step attests (rule 14c). -/
theorem valid_report_advances_coverage_6b :
    Fenced { at_ 1 with pullRequest := { (at_ 1).pullRequest with
      mergeForward := { (default : MergeForward) with head := "h2", landed := "h3" } } } { planner with commit := "" } ∧
    AttestRefused (at_ 1) { planner with failedTasks := ["b"] } := by
  decide

theorem valid_report_advances_coverage_7 :
    (Valid (at_ 1) planner ∧ (at_ 1).attests = false ∧ Passing (at_ 1) 200 planner) ∧
    (Valid (at_ 2) implementer ∧ Passing (at_ 2) 200 implementer) ∧
    (Valid (at_ 3) (tester VerdictPass) ∧ Passing (at_ 3) 200 (tester VerdictPass)) ∧
    (Valid (reviewing approved) reviewer ∧ Passing (reviewing approved) 200 reviewer) ∧
    (Valid (at_ 5) retro ∧ Passing (at_ 5) 200 retro) ∧
    (Valid auditing (auditor VerdictPass) ∧ Passing auditing 200 (auditor VerdictPass)) ∧
    (Valid reentered (tester VerdictPass) ∧ Passing reentered 200 (tester VerdictPass)) ∧
    (Valid (lastTest false) lastTester ∧ Passing (lastTest false) 200 lastTester ∧
      (Case.task (lastTest false) lastTester).«at» + 1 >
        Int64.ofNat (Case.task (lastTest false) lastTester).line.length) ∧
    (Valid (lastTest true) lastTester ∧ Passing (lastTest true) 200 lastTester ∧
      (stepAt (Case.task (lastTest true) lastTester) 3).1.phase = Accepting) := by
  decide

/-- Clause 7 at the holds a move meets (doc.go "A move holds the start"), and at an owner's retro. -/
theorem valid_report_advances_coverage_7_holds :
    (Valid { reviewing approved with beneath := ["L-8"] } reviewer ∧
      Passing { reviewing approved with beneath := ["L-8"] } 200 reviewer ∧
      (retroHoldOf { reviewing approved with beneath := ["L-8"] } { task with «at» := 5 }).2 = true) ∧
    (Valid { at_ 1 with openChildren := [{ key := "L-9", status := "todo", cycle := "" }] } planner ∧
      Passing { at_ 1 with openChildren := [{ key := "L-9", status := "todo", cycle := "" }] } 200 planner ∧
      childrenHold ⟨{ at_ 1 with openChildren := [{ key := "L-9", status := "todo", cycle := "" }] }, [], 200⟩
        { task with «at» := 2 } Planning = true) ∧
    (Valid ownersRetro reviewer ∧ Passing ownersRetro 200 reviewer ∧
      claimOf ownersRetro { task with «at» := 5, ownersRetro := true } 5 = "own") := by
  decide

theorem valid_report_advances_coverage_8 :
    (Valid (at_ 3) (tester VerdictFail) ∧ Failed (at_ 3) 200 (tester VerdictFail) ∧
      target (at_ 3) (tester VerdictFail) = 2) ∧
    (Valid (at_ 3) { tester VerdictFail with returnTo := 1 } ∧
      Failed (at_ 3) 200 { tester VerdictFail with returnTo := 1 } ∧
      target (at_ 3) { tester VerdictFail with returnTo := 1 } = 1) ∧
    (Valid (reviewing changes) reviewer ∧ Failed (reviewing changes) 200 reviewer) ∧
    (Valid audited (auditor VerdictFail) ∧ Failed audited 200 (auditor VerdictFail) ∧
      target audited (auditor VerdictFail) = 1) ∧
    (Valid auditing (auditor VerdictFail) ∧ Failed auditing 200 (auditor VerdictFail) ∧
      target auditing (auditor VerdictFail) = 1) := by
  decide

/-- v-live-n3, doc.go "To return": a fail that names no step, with no implementing step before it, runs its step
again. Task `b` stays at its place, its pass count raised; the place is entered moved back
(`owe_task` and its open), the owner is told the phase finished, and the run ends failed, returning to that place. -/
theorem n3_failed_report_runs_its_step_again :
    (step auditing (NewReport 200 (auditor VerdictFail))).1.tasks.map (fun t => (t.id, t.«at», t.state, t.pass)) =
      [("b", 1, TaskRunning, 1)] ∧
    (step auditing (NewReport 200 (auditor VerdictFail))).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 0 default).owe.place = 1 ∧
    ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 0 default).owe.movedBack = true ∧
    ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 3 default).step.result = ResultFailed ∧
    ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 3 default).step.returnedTo = 1 := by
  decide +kernel

/-- Case (ii) of a fail on an attesting plan, doc.go "To return": task `d` implements nothing and needs no task, so its
tester's step attests no input (`NormalReturnAttest`), and no implementing step stands before it. Its fail naming no
step runs that step again: `d` stays at its place, running, its pass count raised, the place entered moved back
(`owe_task` and its open), the owner told the phase finished, and the run ends failed, returning to that place. -/
theorem no_inputs_runs_its_step_again :
    Valid noInputs noInputsTester ∧ FailedAttest noInputs 200 noInputsTester ∧
    NormalReturnAttest noInputs 200 noInputsTester ∧
    (step noInputs (NewReport 200 noInputsTester)).1.tasks.map (fun t => (t.id, t.«at», t.state, t.pass)) =
      [("d", 1, TaskRunning, 1)] ∧
    (step noInputs (NewReport 200 noInputsTester)).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    ((step noInputs (NewReport 200 noInputsTester)).2.getD 0 default).owe.place = 1 ∧
    ((step noInputs (NewReport 200 noInputsTester)).2.getD 0 default).owe.movedBack = true ∧
    ((step noInputs (NewReport 200 noInputsTester)).2.getD 3 default).step.result = ResultFailed ∧
    ((step noInputs (NewReport 200 noInputsTester)).2.getD 3 default).step.returnedTo = 1 := by
  decide +kernel

end Coverage



section Coverage

open Witness

/-- Group 5: an implementer's completion the route read no pull request for, while the pull request is open at
another head, is held. -/
theorem valid_report_advances_coverage_9 :
    Valid (at_ 2) { implementer with gitHubUnread := true, commit := "h9" } ∧
    HeldImplementation (at_ 2) { implementer with gitHubUnread := true, commit := "h9" } := by
  decide

/-- A valid report that moves nothing: an implementation with no pull request known yet, held as on main (LEGION
2026-12-18 09:36Z), and a test with no verdict. An implementation whose own pull request is closed without merging is
refused HANDOFF_NO_PULL_REQUEST, and the copy answers with that one refusal. -/
theorem valid_report_advances_coverage_9b :
    (Valid { at_ 2 with pullRequest := default } implementer ∧
      Still { at_ 2 with pullRequest := default } 200 implementer) ∧
    (AttestRefused { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } } implementer ∧
      ((step { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } }
        (NewReport 200 implementer)).2.map fun f => f.refuse.code) = ["HANDOFF_NO_PULL_REQUEST"]) ∧
    (Valid (at_ 3) (tester "") ∧ Still (at_ 3) 200 (tester "")) := by
  decide

/-- An attesting plan: task `a` (implementing, testing, merging) at testing, and task `z` still running. -/
def gated : State :=
  { at_ 1 with
    attests := true,
    tasks := [
      { (default : Task) with
        id := "a", «at» := 2, state := TaskRunning,
        line := [stepOf Implementing Implementer "i" true, stepOf Testing Tester "t", stepOf Merging Merger "m"] },
      { (default : Task) with
        id := "z", «at» := 1, state := TaskRunning, line := [stepOf Planning Planner "q"] }],
    runs := [run 1 Implementer "i" 1, run 2 Tester "t" 1] }

/-- A held pass leaves the task at testing, asks its ancestry read and ends the reporting run. The gate, which task
`z` keeps shut, asks `a`'s read wherever it is read (doc.go:569-574, as LEGION ruled on 2026-12-15, 22:33Z). -/
theorem attesting_pass_waits :
    Valid gated (tester VerdictPass) ∧ Passing gated 200 (tester VerdictPass) ∧
    (step gated (NewReport 200 (tester VerdictPass))).1.tasks.map (fun u => (u.«at», u.wait)) =
      [(2, WaitAttestation), (1, "")] ∧
    completedRow gated 200 (tester VerdictPass) ∈
      (step gated (NewReport 200 (tester VerdictPass))).1.rows ∧
    (step gated (NewReport 200 (tester VerdictPass))).2.map unId =
      [{ (default : Effect) with
          kind := EffectReadInputs, inputs := { task := "a", attempt := 0, position := 2, entry := 1 } },
        unId (endStepOf { worked gated 200 (tester VerdictPass) with result := ResultPassed })] := by
  decide +kernel

/-- Group 4: the merger's completion at verifying while the issue waits for it; and a report of a phase its task
left. -/
theorem valid_report_advances_coverage_10 :
    (Taken verifying merger ∧ ¬ Current verifying merger ∧ MergerCompletes verifying merger) ∧
    (Taken (at_ 3) implementer ∧ ¬ Current (at_ 3) implementer ∧ ¬ MergerCompletes (at_ 3) implementer) := by
  decide

/-- Task `a` at reviewing, its reviewer's row already completed at the head `h2` with no decision, the round already
told stuck undecided at that head: its decision carries the mark `undecided@h2` (R4: N2, LEGION 2026-12-17 23:05Z). -/
def stuckAgain : State :=
  { reviewing default with
    rows := [{ (default : Row) with
      task := "a", place := 4, role := Reviewer, completed := 100, commit := "h2", record := "rec", version := 1,
      report := "{}", claim := "v", session := "s",
      decision := { (default : ReviewDecision) with stuck := ["undecided@h2"] } }] }

/-- Group 2: a reviewer's approval of other code is stuck and tells the owner; a round stuck the same way it was
before the completion, its decision marked with that cause and head, tells nothing (R4). -/
theorem valid_report_advances_coverage_11 :
    (Valid (reviewing { approved with head := "h1" }) reviewer ∧
      Stuck (reviewing { approved with head := "h1" }) 200 reviewer ∧
      StuckTells (reviewing { approved with head := "h1" }) 200 reviewer) ∧
    (Valid stuckAgain reviewer ∧ Stuck stuckAgain 200 reviewer ∧ StuckToldBefore stuckAgain 200 reviewer) := by
  decide

/-- An attesting plan: task `a` implemented and passed at `h1`; task `d`, a review of `a`, waits for attestation
after its reviewer requested changes at `h2`, and the evidence of `a` at `d` fails. -/
def lateCase : State :=
  { at_ 1 with
    attests := true,
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskPassed, passedHead := "h1", line := [stepOf Implementing Implementer "i" true] },
      { (default : Task) with
        id := "d", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"],
        line := [{ stepOf Reviewing Reviewer "v" with attests := true }] }],
    runs := [{ run 1 Implementer "i" 1 with task := "a" }, { run 1 Reviewer "v" 1 with task := "d" }],
    rows := [{ (default : Row) with task := "d", place := 1, role := Reviewer, decision := changes }],
    evidence := [{ (default : Attestation) with
      task := "a", attester := "d", position := 1, entry := 1, verdict := VerdictFail }] }

/-- A late review writes its run's record when present and emits no `report_step` when absent. -/
theorem valid_report_advances_coverage_12 :
    Taken lateCase { reviewer with task := "d" } ∧ LateReviewed lateCase { reviewer with task := "d" } ∧
    (step lateCase (NewReport 200 { reviewer with task := "d" })).2.map (·.kind) =
      [EffectLateReview, EffectReportStep, EffectReadInputs, EffectJoin] ∧
    (step lateCase (NewReport 200 { reviewer with task := "d", record := "" })).2.map (·.kind) =
      [EffectLateReview, EffectReadInputs, EffectJoin] := by
  decide +kernel

/-- Task `a` at reviewing; its pull request open at `h2`, the head GitHub reports conflicting. -/
def conflicting : State :=
  { reviewing default with
    pullRequest := { (reviewing default).pullRequest with conflictingHead := "h2" } }

/-- Group 3: the reviewer's completion at the conflicting head defers a technical read; its round is stuck undecided
on the issue's own pull request and waits on GitHub's merge state, so the step reads the merge state and asks no round
(INFRA-6532 spec R7 revised 2026-12-19: a round that waits on GitHub holds no obligation; changed by that rule from
`[EffectRound, EffectReadMergeState]`). -/
theorem valid_report_advances_coverage_13 :
    Valid conflicting reviewer ∧ DeferredRound conflicting 200 reviewer ∧
    ((step conflicting (NewReport 200 reviewer)).2.map fun f => f.kind) = [EffectReadMergeState] := by
  decide

/-- Group 4: on the attesting plan `gated`, the tester's valid pass at the last step of a task that merges is held
by the merge's gate. -/
theorem valid_report_advances_coverage_14 :
    Valid gated (tester VerdictPass) ∧ gated.attests = true ∧ ¬ LateReviewed gated (tester VerdictPass) ∧
    Case.stands gated (tester VerdictPass) = Testing ∧ GateHolds gated 200 (tester VerdictPass) := by
  decide

private def coderAtGate (implementation : Bool) : State :=
  { gated with
    pullRequest := default
    tasks := [{ task with
      «at» := 2
      line := [stepOf Implementing Implementer "i" true,
               stepOf StepPhase "coder" "c" implementation, stepOf Merging Merger "m"] },
      gated.tasks.getD 1 default]
    runs := [run 1 Implementer "i" 1,
             { run 2 "coder" "c" 1 with reviewType := true, reviewed := "old-head" }] }

private def coderPass : Report :=
  { by_ "coder" "c" 1 "" with verdict := VerdictPass, commit := String.ofList (List.replicate 40 'a') }

/-- A custom implementation must first clear its own pull-request hold. Even a row that could
record a reviewed head can only do so in the ordinary step branch. -/
theorem custom_implementation_completion_witnesses :
    let s := coderAtGate true
    let ordinary := coderAtGate false
    let r := coderPass
    let held := (report s 200 r).1
    let base := takenSt s 200 r
    let reviewed := reviewedHead (completedRow s 200 r) (Case.entry s r) r
    let oldBase := { base with s.rows := putRow base.s.rows reviewed }
    let closed := { s with pullRequest := { (default : PullRequest) with state := PullRequestClosed } }
    let own := { (default : PullRequest) with state := PullRequestOpen, head := r.commit, repo := "o/r", number := 7 }
    let loaded := { held with pullRequest := own, attests := false }
    let resumed := pullRequestEvent loaded 300 { (default : PullRequestEvent) with task := "a", pullRequest := own }
    Valid s r ∧ Case.stands s r = StepPhase ∧ ¬ Passing s 200 r ∧ ¬ PassingStep s 200 r ∧
      GateShut oldBase (Case.index s r) ∧ ¬ GateHolds s 200 r ∧
      (held.tasks.getD 0 default).«at» = 2 ∧ (held.tasks.getD 0 default).wait = "" ∧
      (rowAt held.rows "a" 2 "coder").commit = r.commit ∧
      (rowAt held.rows "a" 2 "coder").reviewedHead = "" ∧
      reviewsReportStep s { r with verdict := VerdictFail } = true ∧
      (rowAt oldBase.s.rows "a" 2 "coder").reviewedHead = r.commit ∧
      (report closed 200 r).2.map (·.refuse.code) = ["HANDOFF_NO_PULL_REQUEST"] ∧
      (resumed.1.tasks.getD 0 default).«at» = 3 ∧
      (resumed.2.any fun e => e.kind == EffectEndStep && e.step.role == "coder") = true ∧
      GateHolds ordinary 200 r ∧
      (rowAt (report ordinary 200 r).1.rows "a" 2 "coder").reviewedHead = r.commit ∧
      (Case.stands (at_ 2) implementer = Implementing ∧ reportImplements (at_ 2) implementer = true) := by
  decide +kernel

/-- Clause 15: a taken report's effects (the planner's pass: the owed task, its open, the phase-finished notice, the
run's end) numbered from the allocator on, and a refusal's numbered after an allocator that is not 0. -/
theorem valid_report_advances_coverage_15 :
    Taken (at_ 1) planner ∧ (step (at_ 1) (NewReport 200 planner)).2.length = 4 ∧
    Numbered (at_ 1) (step (at_ 1) (NewReport 200 planner)) ∧
    Numbered { at_ 1 with lastEffect := 7 } (step { at_ 1 with lastEffect := 7 } (NewReport 200 planner)) ∧
    Numbered { at_ 1 with lastEffect := 7 }
      (step { at_ 1 with lastEffect := 7 } (NewReport 200 { planner with returnTo := -1 })) := by
  decide +kernel

/-- Task `c`: implementing, then a review, on an attesting plan, its reviewer's row approving at `h2`. -/
def reviewNoMerge : State :=
  { at_ 1 with
    attests := true,
    tasks := [{ (default : Task) with
      id := "c", «at» := 2, state := TaskRunning,
      line := [stepOf Implementing Implementer "i" true, stepOf Reviewing Reviewer "v"] }],
    runs := [{ run 1 Implementer "i" 1 with task := "c" }, { run 2 Reviewer "v" 1 with task := "c" }],
    rows := [{ (default : Row) with task := "c", place := 2, role := Reviewer, decision := approved }] }

/-- Clause 16: on an attesting plan, the planner's valid pass (no gate read at the plan), the tester's valid pass of a
task whose line holds no merge, and the reviewer's approval of a task whose line holds no merge are let through by the
gate; the copy moves the planner's task on and passes the reviewed task. -/
theorem valid_report_advances_coverage_16 :
    (Valid { at_ 1 with attests := true } planner ∧ ¬ LateReviewed { at_ 1 with attests := true } planner ∧
      PassingStep { at_ 1 with attests := true } 200 planner ∧ GateLets { at_ 1 with attests := true } 200 planner ∧
      ((step { at_ 1 with attests := true } (NewReport 200 planner)).1.tasks.map (·.«at»)) = [2]) ∧
    (Valid { lastTest false with attests := true } lastTester ∧
      PassingStep { lastTest false with attests := true } 200 lastTester ∧
      GateLets { lastTest false with attests := true } 200 lastTester) ∧
    (Valid reviewNoMerge { reviewer with task := "c" } ∧ PassingStep reviewNoMerge 200 { reviewer with task := "c" } ∧
      GateLets reviewNoMerge 200 { reviewer with task := "c" } ∧
      ((step reviewNoMerge (NewReport 200 { reviewer with task := "c" })).1.tasks.map (·.state)) = [TaskPassed]) := by
  decide +kernel

/-- Clauses 17 and 18: the merger's completion, and a report of a phase its task left, on an attesting plan; a held
implementation on an attesting plan. -/
theorem valid_report_advances_coverage_17 :
    (Taken { verifying with attests := true } merger ∧ ¬ Current { verifying with attests := true } merger ∧
      MergerCompletes { verifying with attests := true } merger) ∧
    (Taken { at_ 3 with attests := true } implementer ∧ ¬ Current { at_ 3 with attests := true } implementer ∧
      ¬ MergerCompletes { at_ 3 with attests := true } implementer) ∧
    (Valid { at_ 2 with attests := true } { implementer with gitHubUnread := true, commit := "h9" } ∧
      ¬ LateReviewed { at_ 2 with attests := true } { implementer with gitHubUnread := true, commit := "h9" } ∧
      HeldImplementation { at_ 2 with attests := true } { implementer with gitHubUnread := true, commit := "h9" }) := by
  decide +kernel

/-- Clauses 19 and 20 on an attesting plan: an implementation with no pull request known yet is held (LEGION
2026-12-18 09:36Z) and a tester's report with no verdict moves nothing; a reviewer's approval of other code is stuck.
An implementation whose own pull request is closed without merging is refused HANDOFF_NO_PULL_REQUEST. -/
theorem valid_report_advances_coverage_19 :
    (Valid { at_ 2 with attests := true, pullRequest := default } implementer ∧
      ¬ LateReviewed { at_ 2 with attests := true, pullRequest := default } implementer ∧
      StillAttest { at_ 2 with attests := true, pullRequest := default } 200 implementer) ∧
    (AttestRefused { at_ 2 with attests := true, pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } }
        implementer ∧
      ((step { at_ 2 with attests := true, pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } }
        (NewReport 200 implementer)).2.map fun f => f.refuse.code) = ["HANDOFF_NO_PULL_REQUEST"]) ∧
    (Valid { at_ 3 with attests := true } (tester "") ∧ ¬ LateReviewed { at_ 3 with attests := true } (tester "") ∧
      StillAttest { at_ 3 with attests := true } 200 (tester "")) ∧
    (Valid { reviewing { approved with head := "h1" } with attests := true } reviewer ∧
      ¬ LateReviewed { reviewing { approved with head := "h1" } with attests := true } reviewer ∧
      Case.stands { reviewing { approved with head := "h1" } with attests := true } reviewer = Reviewing ∧
      (reviewRound (takenSt { reviewing { approved with head := "h1" } with attests := true } 200 reviewer).s
        (reviewTask { reviewing { approved with head := "h1" } with attests := true } 200 reviewer)
        (completedRow { reviewing { approved with head := "h1" } with attests := true } 200 reviewer) 200).outcome =
        .roundStuck) := by
  decide +kernel

/-- Clause 21: on an attesting plan, the reviewer's completion at the head GitHub reports conflicting defers a
technical read, so the step reads the merge state; the round waits on GitHub and asks no round (INFRA-6532 spec R7
revised 2026-12-19; changed by that rule from `[EffectRound, EffectReadMergeState]`). -/
theorem valid_report_advances_coverage_21 :
    Valid { conflicting with attests := true } reviewer ∧ ¬ LateReviewed { conflicting with attests := true } reviewer ∧
    DeferredRoundAttest { conflicting with attests := true } 200 reviewer ∧
    ((step { conflicting with attests := true } (NewReport 200 reviewer)).2.map fun f => f.kind) =
      [EffectReadMergeState] := by
  decide +kernel

/-- An attesting task `d` tests input `a`, which passed after implementation and testing. -/
def returnInputsCase : State :=
  { at_ 1 with
    attests := true,
    tasks := [
      { (default : Task) with
        id := "a", «at» := 2, state := TaskPassed, passedHead := "h2",
        line := [stepOf Implementing Implementer "i" true, stepOf Testing Tester "t2"] },
      { (default : Task) with
        id := "d", «at» := 1, state := TaskRunning, needs := ["a"],
        line := [{ stepOf Testing Tester "t" with attests := true }] }],
    runs := [{ run 1 Implementer "i" 1 with task := "a" }, { run 1 Tester "t" 1 with task := "d" }] }

def inputsFailReport : Report := { tester VerdictFail with task := "d" }

/-- Clauses 22 and 23: the implementing task's failed test returns normally; another failed test returns its input,
which passed and is not done. -/
theorem valid_report_advances_coverage_22 :
    (Valid { at_ 3 with attests := true } (tester VerdictFail) ∧
      ¬ LateReviewed { at_ 3 with attests := true } (tester VerdictFail) ∧
      FailedAttest { at_ 3 with attests := true } 200 (tester VerdictFail) ∧
      NormalReturnAttest { at_ 3 with attests := true } 200 (tester VerdictFail)) ∧
    (Valid returnInputsCase inputsFailReport ∧ ¬ LateReviewed returnInputsCase inputsFailReport ∧
      FailedAttest returnInputsCase 200 inputsFailReport ∧
      implements (failTask returnInputsCase 200 inputsFailReport) = false ∧
      attestedInputs (failBase returnInputsCase 200 inputsFailReport).s
        (failTask returnInputsCase 200 inputsFailReport) (failTask returnInputsCase 200 inputsFailReport).«at» ≠ [] ∧
      failedOf (failBase returnInputsCase 200 inputsFailReport) (Case.index returnInputsCase inputsFailReport) = ["a"] ∧
      (∀ id ∈ failedOf (failBase returnInputsCase 200 inputsFailReport) (Case.index returnInputsCase inputsFailReport),
        (failTask returnInputsCase 200 inputsFailReport).id ≠ id) ∧
      ((step returnInputsCase (NewReport 200 inputsFailReport)).1.tasks.map (·.«at»)) = [1, 1]) := by
  decide +kernel

/-- Later-attempt pass evidence survives the failed report's older attestation. -/
def laterEvidenceCase : State :=
  { returnInputsCase with
    evidence := [{ (default : Attestation) with
      task := "a", attester := "d", position := 1, entry := 1, attempt := 1, verdict := VerdictPass,
      readHead := "h2", sourceHead := "h2" }] }

/-- Clause 24: this valid fail leaves no matching failed evidence, so it returns `d` to its own step, which runs
again; `d`'s join is not current, so the same step's settle withdraws that start and rejoins `d`. -/
theorem valid_report_advances_coverage_24 :
    Valid laterEvidenceCase inputsFailReport ∧ ¬ LateReviewed laterEvidenceCase inputsFailReport ∧
    FailedAttest laterEvidenceCase 200 inputsFailReport ∧ EmptyFailedAttest laterEvidenceCase 200 inputsFailReport ∧
    ((step laterEvidenceCase (NewReport 200 inputsFailReport)).2.map (·.kind)) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectMoot, EffectJoin] := by
  decide +kernel

/-- Clause 25: an approved reviewing pass on an attesting plan is held by the gate. -/
theorem valid_report_advances_coverage_25 :
    Valid { reviewing approved with attests := true } reviewer ∧
    Passing { reviewing approved with attests := true } 200 reviewer ∧
    PassingStep { reviewing approved with attests := true } 200 reviewer ∧
    ¬ LateReviewed { reviewing approved with attests := true } reviewer ∧
    GateHoldsAny { reviewing approved with attests := true } 200 reviewer := by
  decide +kernel

/-- An implementation input passed at h1, while its reviewer approved h2 and reports at h1. -/
def reviewHeadGap : State :=
  { at_ 1 with
    attests := true,
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskPassed, passedHead := "h1", line := [stepOf Implementing Implementer "i" true] },
      { (default : Task) with
        id := "d", «at» := 1, state := TaskRunning, needs := ["a"],
        line := [{ stepOf Reviewing Reviewer "v" with attests := true }] }],
    runs := [{ run 1 Implementer "i" 1 with task := "a" }, { run 1 Reviewer "v" 1 with task := "d" }],
    rows := [{ (default : Row) with task := "d", place := 1, role := Reviewer, decision := approved }] }

def reviewHeadGapReport : Report := { reviewer with task := "d", commit := "h1" }

/-- Clause 26: a valid approved review whose input attestation does not hold: the round opens, and the settle rejoins
`d`, whose join is not current, which moots the round it just opened (`rejoinAttester`, INFRA-6532 spec R7 revised
2026-12-19; changed by that rule from `[EffectRound, EffectReadInputs, EffectJoin]`). -/
theorem valid_report_advances_coverage_26 :
    Valid reviewHeadGap reviewHeadGapReport ∧ Passing reviewHeadGap 200 reviewHeadGapReport ∧
    ¬ LateReviewed reviewHeadGap reviewHeadGapReport ∧
    ReviewAttestRefused reviewHeadGap 200 reviewHeadGapReport ∧
    ¬ PassingStep reviewHeadGap 200 reviewHeadGapReport ∧
    ((step reviewHeadGap (NewReport 200 reviewHeadGapReport)).2.map (·.kind)) =
      [EffectRound, EffectReadInputs, EffectMoot, EffectJoin] := by
  decide +kernel

/-- The same heads and inputs, but the reviewer requests changes at h2. -/
def rejectHeadGap : State := { reviewHeadGap with rows :=
  [{ (default : Row) with task := "d", place := 1, role := Reviewer, decision := changes }] }

/-- Clause 27: a valid rejected review whose input rejection does not hold: the round opens, and the settle's rejoin of
`d` moots it (INFRA-6532 spec R7 revised 2026-12-19; changed by that rule from
`[EffectRound, EffectReadInputs, EffectJoin]`). -/
theorem valid_report_advances_coverage_27 :
    Valid rejectHeadGap reviewHeadGapReport ∧ Failed rejectHeadGap 200 reviewHeadGapReport ∧
    ¬ LateReviewed rejectHeadGap reviewHeadGapReport ∧
    ReviewRejectRefused rejectHeadGap 200 reviewHeadGapReport ∧
    ¬ FailedAttest rejectHeadGap 200 reviewHeadGapReport ∧
    ((step rejectHeadGap (NewReport 200 reviewHeadGapReport)).2.map (·.kind)) =
      [EffectRound, EffectReadInputs, EffectMoot, EffectJoin] := by
  decide +kernel

end Coverage

/-! ## The start of a held start: its work point, or the fact its agent is free -/

/-- Closes a start's state or effects equation once `rw` has put the start's result in. -/
macro "start_close" h:term : tactic => `(tactic| first
  | exact ⟨_, _, rfl⟩
  | rfl
  | (simp only [emit_eq, putTask, $h:term, List.set_set]; exact ⟨_, _, rfl⟩)
  | (simp only [emit_eq, putTask, $h:term, List.set_set, List.append_assoc, List.cons_append, List.nil_append,
      List.append_nil]; done)
  | (simp only [emit_eq, putTask, $h:term, List.set_set, List.append_assoc, List.cons_append, List.nil_append,
      List.append_nil]; rfl))

theorem childrenHold_default (st : Stepping) (t : Task) : childrenHold st t (default : Notice).phase = false := by
  have h : openChildHolds "" = false := by decide
  show childrenHold st t "" = false
  unfold childrenHold
  simp [h]

theorem default_notice_kind : (default : Notice).kind = "" := rfl

/-- Closes a start's effect counter equation: the copy's counter, one past the input's for each effect it emits,
against the input's counter plus the number of the start's effects. -/
macro "start_count" : tactic => `(tactic|
  (simp only [emit_eq, lastAfter_eq, List.length_append, List.length_cons, List.length_nil, List.length_singleton,
      Nat.zero_add, Nat.add_zero, emitted_length, owedEffects, Int64.ofNat_add, Int64.add_assoc,
      show Int64.ofNat 1 = 1 from rfl, show Int64.ofNat 2 = 1 + 1 from rfl,
      show Int64.ofNat 3 = 1 + 1 + 1 from rfl] <;>
    rfl))

/-- Closes one conjunct `StartOutput.intro` leaves, once `rw` has put the start's result in. -/
macro "start_out" h:term : tactic => `(tactic| first | start_close $h | rfl | start_count)

/-- A start's output state is `next` with its counter past `added` where it is `next` but for its counter and running
agents, its counter is past `added`, and its running agents are `next`'s. -/
theorem StartOutput.intro {next s' : State} {before added effs : List Effect}
    (hf : ∃ last ra, s' = { next with lastEffect := last, runningAgents := ra })
    (hl : s'.lastEffect = next.lastEffect + Int64.ofNat added.length) (hr : s'.runningAgents = next.runningAgents)
    (he : effs = before ++ added) : StartOutput next before added s' effs := by
  obtain ⟨l, r, rfl⟩ := hf
  simp only at hl hr
  subst hl hr
  exact ⟨rfl, he⟩

/-- A start leaves the waits but its own, the issue and the generation. -/
theorem StartFrom.frame {B : Stepping} {j : Nat} {s' : State} {effs : List Effect} (h : StartFrom B j s' effs) :
    s'.agentWaiters = B.s.agentWaiters.take j ++ B.s.agentWaiters.drop (j + 1) ∧ s'.issue = B.s.issue ∧
      s'.generation = B.s.generation := by
  unfold StartFrom at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  let w := B.s.agentWaiters.getD j default
  let T := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  let step := (stepAt T T.«at»).1
  let T₀ := { T with wait := "" }
  let waiting := if HoldPoint T₀ then { T₀ with retroHeldTold := [] } else T₀
  let take := step.phase == Merging && takesMergeNow B.s waiting
  let mergedBase := step.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  let V := { T with «at» := w.place }
  let vstep := (stepAt T w.place).1
  let vtake := vstep.phase == Merging && takesMergeNow B.s V
  let vbase := vstep.phase == Merging && V.pullState == PullRequestMerged && V.pullMergedIntoIssueBase
  by_cases hrw : RerunWaitsAt T w.place
  · by_cases ht : vtake = true
    · obtain ⟨hs, -⟩ := h5 hrw ht
      rw [hs]
      exact ⟨rfl, rfl, rfl⟩
    · have ht' : vtake = false := by simpa using ht
      by_cases hm : vbase = true
      · obtain ⟨hs, -⟩ := h6 hrw ht' hm
        rw [hs]
        exact ⟨rfl, rfl, rfl⟩
      · have hm' : vbase = false := by simpa using hm
        obtain ⟨hs, -⟩ := h7 hrw ht' hm'
        rw [hs]
        exact ⟨rfl, rfl, rfl⟩
  rcases hr : (retroHoldOf B.s T₀).2 with _ | _
  · by_cases ht : take = true
    · obtain ⟨hs, -⟩ := h2 hrw hr ht
      rw [hs]
      exact ⟨rfl, rfl, rfl⟩
    · have ht' : take = false := by simpa using ht
      by_cases hm : mergedBase = true
      · obtain ⟨hs, -⟩ := h3 hrw hr ht' hm
        rw [hs]
        exact ⟨rfl, rfl, rfl⟩
      · have hm' : mergedBase = false := by simpa using hm
        obtain ⟨hs, -⟩ := h4 hrw hr ht' hm'
        rw [hs]
        exact ⟨rfl, rfl, rfl⟩
  · obtain ⟨hs, -⟩ := h1 hrw hr
    rw [hs]
    exact ⟨rfl, rfl, rfl⟩

set_option maxHeartbeats 4000000 in
/-- What `agentAvailable` makes of the held start `j` it starts from the stepping `B`, where the start is no stale
step's held start at its own place (`rerunWaits`, R2; `starts_rerun` states that one). -/
theorem starts (B : Stepping) (j : Nat)
    (hf : (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).2 = true)
    (hnr : rerunWaits (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
      (B.s.agentWaiters.getD j default).place = false) :
    let w := B.s.agentWaiters.getD j default
    let ti := (taskIndex B.s.tasks w.task).1
    let T := B.s.tasks.getD ti default
    let step := (stepAt T T.«at»).1
    let close : Core.Close := { kind := "start", subject := agentWaitSubject B.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    let st1 := removeAgentWait (emit B { (default : Effect) with kind := EffectClose, close }).2 j
    let st2 : Stepping := { st1 with s.tasks := putTask st1.s.tasks ti { T with wait := "" } }
    let H := holdsStart st2 { T with wait := "" } w.start.movedBack w.start.report default w.start.reason
    let S := if H.1 = true then rememberHeldRetroAgent H.2 ({ T with wait := "" } : Task).id
      else enterReady H.2 (H.2.s.tasks.getD ti default) step w.claim w.start.movedBack w.start.report
        w.start.reason default true w.start.failed w.start.fresh
    StartFrom B j S.s S.effects := by
  intro w ti T step close st1 st2 H S
  have hnr' : ¬ RerunWaitsAt T w.place := by
    rw [← rerunWaits_iff]
    exact fun h => absurd (h.symm.trans hnr) (by decide)
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof hf
  have hti2 : (taskIndex st2.s.tasks ({ T with wait := "" } : Task).id).1 = ti := by
    show (taskIndex (B.s.tasks.set ti { T with wait := "" }) T.id).1 = ti
    rw [taskIndex_set (l := B.s.tasks) (i := ti) (x := { T with wait := "" }) rfl]
    show (taskIndex B.s.tasks T.id).1 = ti
    rw [hid]
  have hrh : retroHoldOf st2.s { T with wait := "" } = retroHoldOf B.s { T with wait := "" } := rfl
  unfold StartFrom
  dsimp only
  rcases hr : (retroHoldOf B.s { T with wait := "" }).2 with _ | _
  · -- No hold: the task's place is entered from the wait.
    obtain ⟨TT, hTTdef⟩ : ∃ TT : List Task,
        TT = if ((heldBefore { T with wait := "" }).2 && ({ T with wait := "" } : Task).retroHeldTold != []) = true
          then st2.s.tasks.set ti { T with wait := "", retroHeldTold := [] } else st2.s.tasks := ⟨_, rfl⟩
    have hH : H = (false, { st2 with s.tasks := TT }) := by
      show holdsStart st2 _ _ _ _ _ = _
      rw [holdsStart_none hti2 (by rw [hrh, hr]) (childrenHold_default _ _), hTTdef]
      split <;> rfl
    obtain ⟨W, hW⟩ : ∃ W : Task, W = (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
        else { T with wait := "" }) := ⟨_, rfl⟩
    have hTT : TT = B.s.tasks.set ti W := by
      rw [hTTdef, hW]
      by_cases h1 : HoldPoint { T with wait := "" }
      · have hp : (heldBefore { T with wait := "" }).2 = true := (heldBefore_iff_holdPoint _).2 h1
        by_cases h2 : T.retroHeldTold = []
        · have : ({ T with wait := "", retroHeldTold := [] } : Task) = { T with wait := "" } := by rw [← h2]
          simp [h1, hp, h2, this, st2, st1, removeAgentWait, emit_eq, putTask]
        · simp [h1, hp, h2, st2, st1, removeAgentWait, emit_eq, putTask, List.set_set]
      · have hp : (heldBefore { T with wait := "" }).2 = false := by
          cases h : (heldBefore { T with wait := "" }).2
          · rfl
          · exact absurd ((heldBefore_iff_holdPoint _).1 h) h1
        simp [h1, hp, st2, st1, removeAgentWait, emit_eq, putTask]
    subst hTT
    have hwid : W.id = T.id := by rw [hW]; split <;> rfl
    have hS : S = enterReady { st2 with s.tasks := B.s.tasks.set ti W } W step w.claim w.start.movedBack
        w.start.report w.start.reason default true w.start.failed w.start.fresh := by
      show (if H.1 = true then _ else _) = _
      rw [hH]
      simp only [Bool.false_eq_true, ↓reduceIte]
      rw [getD_set_self_proof hlt]
    have hYti : (taskIndex (B.s.tasks.set ti W) W.id).1 = ti := by
      have h1 := taskIndex_set (l := B.s.tasks) (i := ti) (x := W) (by rw [hwid])
      rw [h1, hwid, hid]
    have hWt : takesMergeNow ({ st2 with s.tasks := B.s.tasks.set ti W } : Stepping).s W = takesMergeNow B.s T := by
      rw [hW]; split <;> rfl
    rw [← hW]
    refine ⟨fun _ h => by simp at h, fun _ _ ht => ?_, fun _ _ ht hm => ?_, fun _ _ ht hm => ?_,
      fun h => absurd h hnr', fun h => absurd h hnr', fun h => absurd h hnr'⟩
    · -- The merge is taken.
      rw [enterReady_agent_take { st2 with s.tasks := B.s.tasks.set ti W } W step w.claim _ _ _ _ _ ht,
        takeMerge_eq, tellEnded_spec] at hS
      by_cases hHP : HoldPoint { T with wait := "" }
      all_goals simp only [hHP, ↓reduceIte] at hW
      all_goals subst hW
      all_goals refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;>
        simp only [afterTold, toldAt, default_notice_kind, ↓reduceIte, st2, st1, removeAgentWait] <;> start_out hYti
    · -- The merge is already in the issue's base.
      rw [enterReady_agent_mergedBase { st2 with s.tasks := B.s.tasks.set ti W } W step w.claim _ _ _ _ _ ht hm,
        tellEnded_spec] at hS
      by_cases hHP : HoldPoint { T with wait := "" }
      all_goals simp only [hHP, ↓reduceIte] at hW
      all_goals subst hW
      all_goals refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;>
        simp only [afterTold, toldAt, default_notice_kind, ↓reduceIte, st2, st1, removeAgentWait] <;> start_out hYti
    · -- The task is owed from the wait.
      rw [enterReady_agent_owe { st2 with s.tasks := B.s.tasks.set ti W } W step w.claim _ _ _ _ _ ht hm] at hS
      rw [rememberRunningAgent_started, tellEnded_spec] at hS
      by_cases hHP : HoldPoint { T with wait := "" }
      all_goals simp only [hHP, ↓reduceIte] at hW
      all_goals subst hW
      all_goals simp only [w, ti, T, step, st2, st1, removeAgentWait, emit_eq] at hS hYti
      all_goals
        cases hch : ((stepAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
          (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).«at»).1.phase ==
          Merging && ((B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1
            default).pullState == PullRequestMerged && !(B.s.tasks.getD (taskIndex B.s.tasks
            (B.s.agentWaiters.getD j default).task).1 default).pullMergedIntoIssueBase))
      all_goals
        have hch' : ((stepAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
          (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).«at»).1.phase ==
          Merging && (T.pullState == PullRequestMerged && !T.pullMergedIntoIssueBase)) = _ := hch
      all_goals simp only [onMainByOwnPullRequest, hch, hch', Bool.false_eq_true, ↓reduceIte] at hS ⊢
      all_goals refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;>
        simp only [afterTold, toldAt, default_notice_kind, ↓reduceIte] <;> start_out hYti
  · -- The retro's hold.
    have hH : H = (true, holdRetro st2 ti { T with wait := "", retroHeldMovedBack := w.start.movedBack } (retroHoldOf B.s { T with wait := "" }).1 default) := by
      show holdsStart st2 _ _ _ _ _ = _
      rw [holdsStart_retro hti2 (by rw [hrh, hr]), hrh]
    -- The task the hold writes at its index, and the running agents the start reads from it.
    have hX : ∃ t₁ : Task, t₁.id = T.id ∧ t₁.state = TaskHeldForChildren ∧
        (holdRetro st2 ti { T with wait := "", retroHeldMovedBack := w.start.movedBack } (retroHoldOf B.s { T with wait := "" }).1 default).s.tasks =
          (B.s.tasks.set ti { T with wait := "" }).set ti t₁ ∧
        heldRetroAgents
          (holdRetro st2 ti { T with wait := "", retroHeldMovedBack := w.start.movedBack } (retroHoldOf B.s { T with wait := "" }).1 default).s t₁ =
          heldRetroAgents B.s T := by
      refine ⟨{ T with
        wait := "", state := TaskHeldForChildren,
        retroHeldTold := if (!({ T with wait := "" } : Task).retroHeldTold.contains
            (retroHoldOf B.s { T with wait := "" }).1.code) = true
          then sortStrings (({ T with wait := "" } : Task).retroHeldTold ++
            [(retroHoldOf B.s { T with wait := "" }).1.code])
          else ({ T with wait := "" } : Task).retroHeldTold,
        retroHeldMovedBack := w.start.movedBack }, rfl, rfl, ?_⟩
      rw [holdRetro_eq]
      split <;> refine ⟨rfl, heldRetroAgents_congr ?_ ?_ ?_ rfl rfl rfl rfl⟩ <;>
        simp only [emit_eq, tellEnded_spec, st2, st1, removeAgentWait]
    have hidx : ∀ x : Task, x.id = T.id →
        taskIndex ((B.s.tasks.set ti { T with wait := "" }).set ti x) T.id = taskIndex B.s.tasks w.task := by
      intro x hx
      have e1 := taskIndex_set (l := B.s.tasks.set ti { T with wait := "" }) (i := ti) (x := x)
        (by rw [getD_set_self_proof hlt, hx])
      have e2 := taskIndex_set (l := B.s.tasks) (i := ti) (x := { T with wait := "" }) rfl
      rw [hx] at e1
      exact e1.trans (e2.trans (congrArg (taskIndex B.s.tasks) hid))
    have hra : (rememberHeldRetroAgent
        (holdRetro st2 ti { T with wait := "", retroHeldMovedBack := w.start.movedBack } (retroHoldOf B.s { T with wait := "" }).1 default)
        ({ T with wait := "" } : Task).id).s.runningAgents = heldRetroAgents B.s T := by
      obtain ⟨t₁, hid₁, hs₁, hXt, hXh⟩ := hX
      have hlt' : ti < (B.s.tasks.set ti { T with wait := "" }).length := by rw [List.length_set]; exact hlt
      rw [rememberHeldRetroAgent_agents _ _ t₁ (by rw [hXt, hidx t₁ hid₁]; exact hf)
        (by rw [hXt, hidx t₁ hid₁]; exact getD_set_self_proof hlt') hs₁, hXh]
    obtain ⟨ra', hra'⟩ := rememberHeldRetroAgent_eq
      (holdRetro st2 ti { T with wait := "", retroHeldMovedBack := w.start.movedBack } (retroHoldOf B.s { T with wait := "" }).1 default)
      ({ T with wait := "" } : Task).id
    have hra'' : ra' = heldRetroAgents B.s T := by rw [← hra, hra']
    subst hra''
    have hS : S = { holdRetro st2 ti { T with wait := "", retroHeldMovedBack := w.start.movedBack } (retroHoldOf B.s { T with wait := "" }).1 default with
        s.runningAgents := heldRetroAgents B.s T } := by
      show (if H.1 = true then _ else _) = _
      rw [hH]
      exact hra'
    rw [holdRetro_eq, tellEnded_spec] at hS
    refine ⟨fun _ _ => ?_, fun _ h => by simp at h, fun _ h => by simp at h, fun _ h => by simp at h,
      fun h => absurd h hnr', fun h => absurd h hnr', fun h => absurd h hnr'⟩
    split
    · rename_i hfr
      have hf' : (!({ T with wait := "", retroHeldMovedBack := w.start.movedBack } : Task).retroHeldTold.contains
          (retroHoldOf B.s { T with wait := "" }).1.code) = true := hfr
      simp only [hf', ↓reduceIte, afterTold, toldAt, default_notice_kind] at hS
      try simp only [hfr, ↓reduceIte]
      refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;> simp only [st2, st1, removeAgentWait, putTask] <;>
        start_out hti2
    · rename_i hfr
      have hf' : (!({ T with wait := "", retroHeldMovedBack := w.start.movedBack } : Task).retroHeldTold.contains
          (retroHoldOf B.s { T with wait := "" }).1.code) = false := Bool.eq_false_iff.mpr hfr
      simp only [hf', Bool.false_eq_true, ↓reduceIte, afterTold, toldAt, default_notice_kind] at hS
      refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;> simp only [st2, st1, removeAgentWait, putTask] <;>
        start_out hti2

set_option maxHeartbeats 4000000 in
/-- R2 (LEGION, 2026-12-17 23:31Z, point 3: the held start of a stale step is keyed to the step's own place, and its
task stays at its merge): what `agentAvailable` makes of such a held start `j` (`rerunWaits`): the start closed and its
wait dropped, then that place entered from the wait's owe on the task as it stood there, every task kept. -/
theorem starts_rerun (B : Stepping) (j : Nat)
    (hf : (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).2 = true)
    (hrw : rerunWaits (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
      (B.s.agentWaiters.getD j default).place = true) :
    let w := B.s.agentWaiters.getD j default
    let ti := (taskIndex B.s.tasks w.task).1
    let T := B.s.tasks.getD ti default
    let close : Core.Close := { kind := "start", subject := agentWaitSubject B.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    let st1 := removeAgentWait (emit B { (default : Effect) with kind := EffectClose, close }).2 j
    let R : Stepping := { enterReady st1 { T with «at» := w.place } (stepAt T w.place).1 w.claim w.start.movedBack
      w.start.report w.start.reason default true w.start.failed with s.tasks := st1.s.tasks }
    StartFrom B j R.s R.effects := by
  intro w ti T close st1 R
  have hrw' : RerunWaitsAt T w.place := (rerunWaits_iff _ _).mp hrw
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof hf
  have hVti : (taskIndex st1.s.tasks ({ T with «at» := w.place } : Task).id).1 = ti := by
    show (taskIndex B.s.tasks T.id).1 = ti
    rw [hid]
  have hS : R = { enterReady st1 { T with «at» := w.place } (stepAt T w.place).1 w.claim w.start.movedBack
      w.start.report w.start.reason default true w.start.failed with s.tasks := st1.s.tasks } := rfl
  unfold StartFrom
  dsimp only
  refine ⟨fun h => absurd hrw' h, fun h => absurd hrw' h, fun h => absurd hrw' h, fun h => absurd hrw' h,
    fun _ ht => ?_, fun _ ht hm => ?_, fun _ ht hm => ?_⟩
  · rw [enterReady_agent_take st1 { T with «at» := w.place } (stepAt T w.place).1 w.claim _ _ _ _ _ ht,
      takeMerge_eq, tellEnded_spec] at hS
    refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;>
      simp only [afterTold, toldAt, default_notice_kind, ↓reduceIte, st1, removeAgentWait] <;> start_out hVti
  · rw [enterReady_agent_mergedBase st1 { T with «at» := w.place } (stepAt T w.place).1 w.claim _ _ _ _ _ ht hm,
      tellEnded_spec] at hS
    refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;>
      simp only [afterTold, toldAt, default_notice_kind, ↓reduceIte, st1, removeAgentWait] <;> start_out hVti
  · rw [enterReady_agent_owe st1 { T with «at» := w.place } (stepAt T w.place).1 w.claim _ _ _ _ _ ht hm] at hS
    rw [rememberRunningAgent_started, tellEnded_spec] at hS
    simp only [w, ti, T, st1, removeAgentWait, emit_eq] at hS hVti
    cases hch : ((stepAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
      (B.s.agentWaiters.getD j default).place).1.phase == Merging &&
      ((B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).pullState ==
        PullRequestMerged && !(B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1
        default).pullMergedIntoIssueBase))
    all_goals
      have hch' : ((stepAt T w.place).1.phase == Merging &&
        (T.pullState == PullRequestMerged && !T.pullMergedIntoIssueBase)) = _ := hch
    all_goals simp only [onMainByOwnPullRequest, hch, hch', Bool.false_eq_true, ↓reduceIte] at hS ⊢
    all_goals refine StartOutput.intro ?_ ?_ ?_ ?_ <;> rw [hS] <;>
      simp only [afterTold, toldAt, default_notice_kind, ↓reduceIte] <;> start_out hVti

/-- The copy's test for passing over the held start `j` fails exactly where the event names a held start that may
start. -/
theorem start_cond (point : Option WorkPoint) (B : State) (j : Nat) (generation : Int64)
    (hg : B.generation = generation) :
    ((B.agentWaiters.getD j default).episode == 0 || (B.agentWaiters.getD j default).generation != generation ||
      invalidAgentWait B (B.agentWaiters.getD j default) != "" ||
      point.any (fun p => p.episode != (B.agentWaiters.getD j default).episode ||
        p.subject != agentWaitSubject B.issue (B.agentWaiters.getD j default)) ||
      !agentWaitReady B j) = false ↔ StartReady B j ∧ Names point B j := by
  subst hg
  unfold StartReady Names
  rw [waitReady_iff, staleWait_eq]
  cases point with
  | none => simp [and_assoc]
  | some p =>
    simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne, bne_eq_false_iff_eq, Option.any_some,
      Bool.not_eq_eq_eq_not, Bool.not_false, Option.some.injEq, forall_eq']
    constructor
    · rintro ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4, h5⟩, h6⟩
      exact ⟨⟨h1, h2, h3, h6⟩, h4, h5⟩
    · rintro ⟨⟨h1, h2, h3, h6⟩, h4, h5⟩
      exact ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4, h5⟩, h6⟩

/-- A starting pass whose every pass starts the held start at its index or passes over it. -/
theorem startPass_loop (point : Option WorkPoint) (generation : Int64) (at_ : Core.Time)
    (f : AgentWaiter → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a (b : Stepping × Nat), b.1.s.generation = generation → ∃ b', f a b = pure (ForInStep.yield b') ∧
      b'.1.s.generation = generation ∧
      (StartReady b.1.s b.2 ∧ Names point b.1.s b.2 ∧ StartFrom b.1 b.2 b'.1.s b'.1.effects ∧ b'.2 = b.2 ∨
        ¬ (StartReady b.1.s b.2 ∧ Names point b.1.s b.2) ∧ b' = (b.1, b.2 + 1))) :
    ∀ (xs : List AgentWaiter) (b : Stepping × Nat), b.1.s.generation = generation →
      StartPass point xs.length b.2 { s := b.1.s, effects := b.1.effects, «at» := at_ }
        { s := (forIn xs b f).run.1.s, effects := (forIn xs b f).run.1.effects, «at» := at_ }
  | [], _, _ => rfl
  | a :: xs, b, hg => by
    obtain ⟨b', hfb, hg', hcase⟩ := hf a b hg
    have ih := startPass_loop point generation at_ f hf xs b' hg'
    have hrun : (forIn (a :: xs) b f).run = (forIn xs b' f).run := by
      rw [List.forIn_cons, hfb]
      rfl
    rw [hrun]
    rcases hcase with ⟨hr, hn, hs, hj⟩ | ⟨hn, rfl⟩
    · refine ⟨fun _ => ⟨b'.1.s, b'.1.effects, hs, ?_⟩, fun h => absurd ⟨hr, hn⟩ h⟩
      rw [← hj]
      exact ih
    · exact ⟨fun h => absurd h hn, fun _ => ih⟩

/-- The reconciling pass of an agent-available fact drops the waits of the stale held starts and withdraws each of
them, in order. -/
theorem reconcile_loop (s : State) (f : AgentWaiter → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a (q : Stepping) (i : Nat), f a (q, i) =
      if ((q.s.agentWaiters.getD i default).episode != 0) = true then
        if (invalidAgentWait q.s (q.s.agentWaiters.getD i default) != "") = true then
          pure (ForInStep.yield (mootAgentWait q i (invalidAgentWait q.s (q.s.agentWaiters.getD i default)), i))
        else pure (ForInStep.yield (q, i + 1))
      else pure (ForInStep.yield (q, i + 1))) :
    ∀ (rest xs pre : List AgentWaiter) (q : Stepping), xs.length = rest.length →
      q.s.agentWaiters = pre ++ rest → (∀ w, invalidAgentWait q.s w = staleWait s w) → q.s.issue = s.issue →
      let ms := staleWithdrawals s q.s.lastEffect rest
      forIn xs (q, pre.length) f = ({ q with
        s.agentWaiters := pre ++ rest.filter (fun w => w.episode == 0 || staleWait s w == ""),
        s.lastEffect := q.s.lastEffect + Int64.ofNat ms.length,
        effects := q.effects ++ ms }, (pre ++ rest.filter (fun w => w.episode == 0 || staleWait s w == "")).length)
  | [], xs, pre, q, hl, hq, _, _ => by
    obtain rfl : xs = [] := List.length_eq_zero_iff.mp hl
    rcases q with ⟨qs, qe, qa⟩
    simp only [List.append_nil] at hq
    subst hq
    simp [staleWithdrawals, id_pure]
    try rfl
  | w :: rest, xs, pre, q, hl, hq, hinv, hiss => by
    obtain ⟨x, xs, rfl⟩ : ∃ x xs', xs = x :: xs' := List.exists_cons_of_length_eq_add_one hl
    simp only [List.length_cons, Nat.add_right_cancel_iff] at hl
    have hw : q.s.agentWaiters.getD pre.length default = w := by simp [hq]
    have hrm : q.s.agentWaiters.take pre.length ++ q.s.agentWaiters.drop (pre.length + 1) = pre ++ rest := by
      simp [hq]
    have hrun : ∀ b', f x (q, pre.length) = pure (ForInStep.yield b') →
        forIn (x :: xs) (q, pre.length) f = forIn xs b' f := by
      intro b' hb
      rw [List.forIn_cons, hb]
      rfl
    by_cases he : (w.episode != 0) = true
    · by_cases hv : (staleWait s w != "") = true
      · have hs : f x (q, pre.length) =
            pure (ForInStep.yield (mootAgentWait q pre.length (staleWait s w), pre.length)) := by
          rw [hf, hw, hinv, ite_eq_left he, ite_eq_left hv]
        rw [hrun _ hs]
        have ih := reconcile_loop s f hf rest xs pre (mootAgentWait q pre.length (staleWait s w)) hl
          (by simp only [mootAgentWait, removeAgentWait, emit, hw]; exact hrm)
          (fun v => (invalidAgentWait_congr rfl rfl rfl v).trans (hinv v)) (by rw [← hiss]; rfl)
        rw [ih]
        have hc : (w.episode != 0 && staleWait s w != "") = true := by simp only [he, hv, Bool.and_self]
        have hk : (w.episode == 0 || staleWait s w == "") = false := by
          simp only [bne_iff_ne, ne_eq] at he hv
          simp [he, hv]
        rw [staleWithdrawals, ite_eq_left hc]
        refine Prod.ext ?_ (by simp [hk])
        simp only [List.length_cons, mootAgentWait, removeAgentWait, emit, hw, hiss,
          List.filter_cons, hk, Bool.false_eq_true, ↓reduceIte, List.append_assoc,
          List.cons_append, List.nil_append, Int64.ofNat_add, Int64.add_assoc]
        rw [Int64.add_comm 1]
        rfl
      · have hv' : (staleWait s w == "") = true := by simpa using hv
        have hs : f x (q, pre.length) = pure (ForInStep.yield (q, pre.length + 1)) := by
          rw [hf, hw, hinv, ite_eq_left he, ite_eq_right hv]
        rw [hrun _ hs]
        have ih := reconcile_loop s f hf rest xs (pre ++ [w]) q hl (by simp [hq]) hinv hiss
        simp only [List.length_append, List.length_singleton] at ih
        rw [ih]
        have hc : (w.episode != 0 && staleWait s w != "") = false := by simp [hv]
        rw [staleWithdrawals, ite_eq_right (by simp [hc])]
        simp only [hv', List.filter_cons, Bool.or_true, ↓reduceIte, List.append_assoc, List.cons_append,
          List.nil_append, Nat.add_assoc, Nat.add_comm 1, List.length_append, List.length_cons]
    · have he' : (w.episode == 0) = true := by simpa using he
      have hs : f x (q, pre.length) = pure (ForInStep.yield (q, pre.length + 1)) := by
        rw [hf, hw, ite_eq_right he]
      rw [hrun _ hs]
      have ih := reconcile_loop s f hf rest xs (pre ++ [w]) q hl (by simp [hq]) hinv hiss
      simp only [List.length_append, List.length_singleton] at ih
      rw [ih]
      have hc : (w.episode != 0 && staleWait s w != "") = false := by simp [he]
      rw [staleWithdrawals, ite_eq_right (by simp [hc])]
      simp only [he', List.filter_cons, Bool.true_or, ↓reduceIte, List.append_assoc, List.cons_append,
        List.nil_append, Nat.add_assoc, Nat.add_comm 1, List.length_append, List.length_cons]

theorem reconcile_eq (s : State) (at_ : Core.Time) (f : AgentWaiter → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a (q : Stepping) (i : Nat), f a (q, i) =
      if ((q.s.agentWaiters.getD i default).episode != 0) = true then
        if (invalidAgentWait q.s (q.s.agentWaiters.getD i default) != "") = true then
          pure (ForInStep.yield (mootAgentWait q i (invalidAgentWait q.s (q.s.agentWaiters.getD i default)), i))
        else pure (ForInStep.yield (q, i + 1))
      else pure (ForInStep.yield (q, i + 1))) :
    forIn s.agentWaiters (({ s, effects := [], «at» := at_ } : Stepping), 0) f =
      (reconciled s at_, (s.agentWaiters.filter fun w => w.episode == 0 || staleWait s w == "").length) := by
  exact reconcile_loop s f hf s.agentWaiters s.agentWaiters [] _ rfl rfl (fun w => (staleWait_eq s w).symm) rfl

set_option hygiene false in
/-- One pass of a starting pass of the copy, from the stepping `B` at the waiter `j` (`hgB` its generation): it starts
the held start there or passes over it. -/
macro "start_hf" pt:term "," gen:term : tactic => `(tactic| (
  rintro a ⟨B, j⟩ hgB
  dsimp only at hgB ⊢
  split
  · next hc =>
    refine ⟨(B, j + 1), rfl, hgB, Or.inr ⟨fun h => ?_, rfl⟩⟩
    have hc' := (start_cond $pt B.s j $gen hgB).mpr h
    rw [hc'] at hc
    exact absurd hc (by decide)
  · next hc =>
    have hready := (start_cond $pt B.s j $gen hgB).mp (Bool.eq_false_iff.mpr hc)
    have hfnd := invalidAgentWait_found ((staleWait_eq _ _).symm.trans hready.1.2.2.1)
    split
    · next hrw =>
      have hst := starts_rerun B j hfnd hrw
      dsimp only at hst
      try simp only [hrw, ↓reduceIte]
      exact ⟨_, rfl, (StartFrom.frame hst).2.2.trans hgB, Or.inl ⟨hready.1, hready.2, hst, rfl⟩⟩
    · next hrw =>
      have hst := starts B j hfnd (Bool.eq_false_iff.mpr hrw)
      dsimp only at hst
      try simp only [hrw, Bool.false_eq_true, ↓reduceIte]
      split
      · next hH =>
        refine ⟨_, rfl, ?_⟩
        split at hst
        · exact ⟨(StartFrom.frame hst).2.2.trans hgB, Or.inl ⟨hready.1, hready.2, hst, rfl⟩⟩
        · next hH' => exact absurd hH hH'
      · next hH =>
        refine ⟨_, rfl, ?_⟩
        split at hst
        · next hH' => exact absurd hH' hH
        · exact ⟨(StartFrom.frame hst).2.2.trans hgB, Or.inl ⟨hready.1, hready.2, hst, rfl⟩⟩))

theorem step_start_point {s : State} {e : Event} (hk : e.kind = EventWorkPoint) (hp : e.point.kind = "start") :
    step s e = agentAvailable s e.«at» s.generation (some e.point) := by
  have h1 : (e.kind == EventReport) = false := by rw [hk]; decide
  have h2 : (e.kind == EventDelivered) = false := by rw [hk]; decide
  have h3 : (e.kind == EventPullRequest) = false := by rw [hk]; decide
  have h4 : (e.kind == EventAgentAvailable) = false := by rw [hk]; decide
  have h6 : (e.kind == EventAwaitAgent) = false := by rw [hk]; decide
  have h7 : (e.kind == EventSettle) = false := by rw [hk]; decide
  have h8 : (e.kind == EventSettleStart) = false := by rw [hk]; decide
  have h9 : (e.kind == EventWorkPoint && e.point.kind == "start") = true := by rw [hk, hp]; decide
  unfold step
  simp only [h1, h2, h3, h4, h6, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]

theorem step_agent_available {s : State} {e : Event} (hk : e.kind = EventAgentAvailable) :
    step s e = agentAvailable s e.«at» e.agentGeneration none := by
  have h1 : (e.kind == EventReport) = false := by rw [hk]; decide
  have h2 : (e.kind == EventDelivered) = false := by rw [hk]; decide
  have h3 : (e.kind == EventPullRequest) = false := by rw [hk]; decide
  have h4 : (e.kind == EventAgentAvailable) = true := by rw [hk]; decide
  unfold step
  simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]

/-- One pass of the held starts (`startPass`) from the stepping `B` of the event's generation is a starting pass
(`StartPass`): in turn, each held start the event names whose agent is free is started, every other one passed
over. -/
theorem startPass_spec (B : Stepping) (generation : Int64) (point : Option WorkPoint)
    (hg : B.s.generation = generation) :
    StartPass point B.s.agentWaiters.length 0 B
      { s := (startPass B generation point).s, effects := (startPass B generation point).effects,
        «at» := B.«at» } := by
  unfold startPass
  refine startPass_loop point generation B.«at» _ ?hf B.s.agentWaiters (B, 0) hg
  start_hf point, generation

/-- A start's work point (doc.go "A held start", INFRA-6532 R7): where the issue lingers the step does nothing; else
it is the passes over the held starts from the state as it is, naming only the work point's start (`startPasses`,
LEGION's ruling of 2026-12-19 11:23:24Z: a pass runs again while the one before it freed an agent; each pass is a
`StartPass`, `startPass_spec`). -/
theorem start_point (s : State) (e : Event) (hk : e.kind = EventWorkPoint) (hp : e.point.kind = "start") :
    (s.lingers = true → step s e = (s, [])) ∧
    (s.lingers = false → step s e =
      ((startPasses s.generation (some e.point) (s.agentWaiters.length + 1) { s, effects := [], «at» := e.«at» }).s,
        (startPasses s.generation (some e.point) (s.agentWaiters.length + 1)
          { s, effects := [], «at» := e.«at» }).effects)) := by
  rw [step_start_point hk hp]
  unfold agentAvailable
  simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Option.isNone_some]
  cases hl : s.lingers
  · simp only [Bool.false_eq_true, ↓reduceIte]
    exact ⟨fun h => absurd h (by decide), fun _ => rfl⟩
  · simp only [↓reduceIte]
    exact ⟨fun _ => rfl, fun h => absurd h (by decide)⟩

/-- An agent-available fact of the state's generation (doc.go "AgentAvailable reconciles retained starts", INFRA-6532
R7): the stale held starts withdrawn (`reconciled`); then, where the issue does not linger, the passes over the held
starts left, naming every one (`startPasses`, LEGION's ruling of 2026-12-19 11:23:24Z; each pass is a `StartPass`,
`startPass_spec`). -/
theorem agent_available (s : State) (e : Event) (hk : e.kind = EventAgentAvailable)
    (hg : e.agentGeneration = s.generation) :
    (s.lingers = true → step s e = ((reconciled s e.«at»).s, (reconciled s e.«at»).effects)) ∧
    (s.lingers = false → step s e =
      ((startPasses e.agentGeneration none ((reconciled s e.«at»).s.agentWaiters.length + 1) (reconciled s e.«at»)).s,
        (startPasses e.agentGeneration none ((reconciled s e.«at»).s.agentWaiters.length + 1)
          (reconciled s e.«at»)).effects)) := by
  rw [step_agent_available hk]
  unfold agentAvailable
  have hg' : (e.agentGeneration != s.generation) = false := by rw [hg]; exact bne_self_eq_false _
  simp only [hg', Bool.false_eq_true, ↓reduceIte, Option.isNone_none]
  rw [reconcile_eq s e.«at» _ ?hrec]
  case hrec => intro a q i; rfl
  simp only [id_bind]
  have hrl : (reconciled s e.«at»).s.lingers = s.lingers := rfl
  rw [hrl]
  cases hl : s.lingers
  · simp only [Bool.false_eq_true, ↓reduceIte]
    exact ⟨fun h => absurd h (by decide), fun _ => rfl⟩
  · simp only [↓reduceIte]
    exact ⟨fun _ => rfl, fun h => absurd h (by decide)⟩

section Coverage

open Witness

/-- A held start is started by its work point once its agent is free, and not while the agent is busy: the start
closed `started`, then the reviewer owed from the wait, with its open. -/
theorem start_point_coverage :
    StartReady busyFreed 0 ∧ startPointA.point.episode = (busyFreed.agentWaiters.getD 0 default).episode ∧
    startPointA.point.subject = agentWaitSubject busyFreed.issue (busyFreed.agentWaiters.getD 0 default) ∧
    (step busyFreed startPointA).2.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen] ∧
    ((step busyFreed startPointA).2.getD 0 default).close.outcome = Core.Started ∧
    ((step busyFreed startPointA).2.getD 1 default).owe.fromAgentWait = true ∧
    (step busyFreed startPointA).1.agentWaiters = [] ∧
    ¬ StartReady busyHeld 0 ∧ (step busyHeld startPointA).2 = [] := by
  decide +kernel

/-- Why the rules read the task with the start's id as the first one: with three tasks of one id, the first still
waiting, the start is not stale, yet one of the others is stopped and another keeps the wait no longer, so a reading
over any task of that id would make the same start stale by two different words. -/
theorem stale_reads_the_first_task :
    staleWait dupState dupWaiter = "" ∧ invalidAgentWait dupState dupWaiter = "" ∧
    taskWithId dupState "a" = some (dupState.tasks.getD 0 default) ∧
    (dupState.tasks.getD 1 default).id = "a" ∧ (dupState.tasks.getD 1 default).state = TaskDone ∧
    (dupState.tasks.getD 2 default).id = "a" ∧ ¬ KeepsWaitAt (dupState.tasks.getD 2 default) dupWaiter.place := by
  refine ⟨by decide, by decide, by decide, rfl, rfl, rfl, fun h => ?_⟩
  exact absurd h.1 (by decide)

end Coverage

/-! ## The theorem -/

/-- INFRA-6532 R9 (v51 R7, R34) over the workflow core's copy: clauses 0 to 27, the merged-rejection clause and the
rerun clause, at every event of kind `Report`, which `step` answers with `report` at the event's time and report
(`step_report_eq`). A busy agent's entry is the busy case of `Entry`. The told outcome of the refused rejection is
LEGION's rule of 2026-12-17 22:48Z and 22:52Z (INFRA-3570); since S3 the merged-rejection clause moves on (R6) and a
stale step's report at its task's merge is the rerun clause (R5). -/
theorem valid_report_advances : ValidReportAdvances step := by
  intro s e he
  unfold ValidReportAdvancesOn
  simp only [step_report_eq he]
  exact ⟨clause0, clause_spends, clause_unspent, clause3_repeats, clause3_noRun, clause3_stale, clause4, clause5a,
    clause5b, clause6, clause_fenced,
    fun h => AttestRules.attestationOfAt_code _ _ _ _ _ _ _ _ ▸ clause_attestRefused h, clause7_any, clause8_any,
    clauseHeld_any, clauseStill_any,
    clauseMerger_any, clauseLeft_any, clauseStuck_any, clause_late, clauseDefer_any, clause_gate,
    report_numbered s e.«at» e.report, clause7_attest,
    fun hT hnc => (clause_left_any hT hnc).1, fun hT hnc => (clause_left_any hT hnc).2, clause_held_attest,
    clause_still_attest, fun hv ha hl hR h => clause_stuck_attest hv ha hl hR (RoundRules.copy_outcome h),
    clause_defer_attest, clause_normalReturnAttest,
    fun h1 h2 h3 h4 h5 h6 h7 => ⟨clause_inputsReturn h1 h2 h3 h4 h5 h6 h7, clause_holdsInputs h1 h2 h3 h4 h5 h6 h7⟩,
    clause_emptyFailedAttest, clause_heldAny, clause_reviewAttestRefused, clause_reviewRejectRefused,
    clauseMergedRejected_any, clause4a, clause3a, clause_rerun⟩

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Workflow.valid_report_advances' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid_report_advances
/-- info: 'Workflow.revoke_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revoke_holds
/-- info: 'Workflow.revoke_returns_or_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revoke_returns_or_holds
/-- info: 'Workflow.Leaves_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Leaves_owed
/-- info: 'Workflow.moveOn_leaves_place' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_leaves_place
/-- info: 'Workflow.returnWork_leaves_place' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_leaves_place
/-- info: 'Workflow.returnInput_leaves_place' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_leaves_place
/-- info: 'Workflow.clause4a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clause4a
/-- info: 'Workflow.clause3a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clause3a
/-- info: 'Workflow.ValidReportAdvances.at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ValidReportAdvances.at
/-- info: 'Workflow.mem_put_cases' depends on axioms: [propext] -/
#guard_msgs in #print axioms mem_put_cases
/-- info: 'Workflow.linkedMarked_set' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms linkedMarked_set
/-- info: 'Workflow.tellStuckMergeState_marks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellStuckMergeState_marks
/-- info: 'Workflow.withoutDeferred_marks' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms withoutDeferred_marks
/-- info: 'Workflow.stuckOther_marks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuckOther_marks
/-- info: 'Workflow.rowsMarked_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowsMarked_of
/-- info: 'Workflow.waitAgent_agentWaiters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgent_agentWaiters
/-- info: 'Workflow.valid_report_advances_coverage_0' depends on axioms: [propext] -/
#guard_msgs in #print axioms valid_report_advances_coverage_0
/-- info: 'Workflow.valid_report_advances_coverage_3' depends on axioms: [propext] -/
#guard_msgs in #print axioms valid_report_advances_coverage_3
/-- info: 'Workflow.repeated_receipt_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repeated_receipt_refused
/--
info: 'Workflow.valid_report_advances_coverage_4' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_4
/--
info: 'Workflow.valid_report_advances_coverage_5a' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_5a
/--
info: 'Workflow.valid_report_advances_coverage_5b' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_5b
/--
info: 'Workflow.valid_report_advances_coverage_6' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_6
/--
info: 'Workflow.valid_report_advances_coverage_6b' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_6b
/--
info: 'Workflow.valid_report_advances_coverage_7' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_7
/--
info: 'Workflow.valid_report_advances_coverage_7_holds' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_7_holds
/--
info: 'Workflow.valid_report_advances_coverage_8' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_8
/-- info: 'Workflow.n3_failed_report_runs_its_step_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms n3_failed_report_runs_its_step_again
/-- info: 'Workflow.no_inputs_runs_its_step_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_inputs_runs_its_step_again
/-- info: 'Workflow.workedEnd_failed' depends on axioms: [propext] -/
#guard_msgs in #print axioms workedEnd_failed
/-- info: 'Workflow.worked_result' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worked_result
/-- info: 'Workflow.workedEnd_worked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workedEnd_worked
/-- info: 'Workflow.failedInputs_nil' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failedInputs_nil
/-- info: 'Workflow.returnPlace_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnPlace_eq
/-- info: 'Workflow.returnWork_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_back
/-- info: 'Workflow.stepAt_ok_of_standing' depends on axioms: [propext] -/
#guard_msgs in #print axioms stepAt_ok_of_standing
/-- info: 'Workflow.at_ne_zero_of_stepAt' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms at_ne_zero_of_stepAt
/-- info: 'Workflow.targetOf_ne' depends on axioms: [propext] -/
#guard_msgs in #print axioms targetOf_ne
/-- info: 'Workflow.target_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms target_ne
/-- info: 'Workflow.failedAttest_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failedAttest_at
/-- info: 'Workflow.movesOnFrom_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms movesOnFrom_ne
/-- info: 'Workflow.returns_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returns_from
/-- info: 'Workflow.clause8' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clause8
/-- info: 'Workflow.clause_spends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clause_spends
/-- info: 'Workflow.clause_unspent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clause_unspent
/--
info: 'Workflow.valid_report_advances_coverage_9' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_9
/--
info: 'Workflow.valid_report_advances_coverage_9b' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_9b
/--
info: 'Workflow.valid_report_advances_coverage_10' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_10
/-- info: 'Workflow.attesting_pass_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_pass_waits
/--
info: 'Workflow.valid_report_advances_coverage_11' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_11
/--
info: 'Workflow.valid_report_advances_coverage_12' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_12
/--
info: 'Workflow.valid_report_advances_coverage_13' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_13
/--
info: 'Workflow.valid_report_advances_coverage_14' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_14
/--
info: 'Workflow.valid_report_advances_coverage_15' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_15
/--
info: 'Workflow.valid_report_advances_coverage_16' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_16
/--
info: 'Workflow.valid_report_advances_coverage_17' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_17
/--
info: 'Workflow.valid_report_advances_coverage_19' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_19
/--
info: 'Workflow.valid_report_advances_coverage_21' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_21
/--
info: 'Workflow.valid_report_advances_coverage_22' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_22
/--
info: 'Workflow.valid_report_advances_coverage_24' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_24
/--
info: 'Workflow.valid_report_advances_coverage_25' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_25
/--
info: 'Workflow.valid_report_advances_coverage_26' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_26
/--
info: 'Workflow.valid_report_advances_coverage_27' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_27
/-- info: 'Workflow.start_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_point
/-- info: 'Workflow.agent_available' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_available
/-- info: 'Workflow.startPass_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startPass_spec
/-- info: 'Workflow.start_point_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_point_coverage
/-- info: 'Workflow.rememberRunningAgent_agents' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rememberRunningAgent_agents
/-- info: 'Workflow.rememberRunningAgent_started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rememberRunningAgent_started
/-- info: 'Workflow.rememberHeldRetroAgent_agents' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rememberHeldRetroAgent_agents
/-- info: 'Workflow.heldRetroAgents_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms heldRetroAgents_congr
/-- info: 'Workflow.StartOutput.intro' does not depend on any axioms -/
#guard_msgs in #print axioms StartOutput.intro
/-- info: 'Workflow.stale_reads_the_first_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_reads_the_first_task

end Workflow

/-! ## The statement with its cases read from doc.go

`ValidReportAdvancesOn` reads where a report stands through `ProofsBase`'s `Case.*`, the copy's own functions, which the
proofs above unfold `report` with. `ValidReportAdvancesRuleOn` is the same statement with every case read from doc.go:
T, phase(T), rolePlace(T, role), entry, row, the step's worker, reported, current, left its phase and the late review are
`CaseRules`' definitions (`scopeOf`, `taskNamed`, `phaseOf`, `rolePlaceOf`, `entryOf`, `rowOn`, `workerOf`,
`reportedOf`, `IsCurrent`, `LeftItsPhase`, `LateReview`, `RunsAt`, `stepPlaceOf`, doc.go:402-494), and each case
predicate (`ReportRule.*`) is built from them as doc.go's rules 1 to 17 name it. `ReportRule.*_iff` proves each equal to
the copy's reading by `CaseRules`' `*_rule` theorems, so `validReportAdvancesRuleOn_iff` makes the two statements equal
for every answer, `validReportAdvancesRule_iff` for every step function at every event of kind `Report`, and
`valid_report_advances_rule` proves the doc.go reading of the copy's `step`.

Not read from doc.go here: the copy's lookups of an applied key (`appliedOf`) and a receipt (`newestReceipt`), the words
of rules 13 and 14a (`returnRefusal`, `mergedForwardRefusal`) and a phase's handoff word (`handoffOf`), and the cases of
an attesting plan that read the stepping rule 17 took (`StillAttest`, `FailedAttest`, `PassingStep`, ...). The merge's
gate (`GateHolds`, `GateLets`) is read from `GateRules` (`GateShut`, doc.go:562-569). The settle stays the copy's
function here (`Settles`); `ReportRuleSettle.lean` states the rule with `settle_moves`' relation in its place.
-/

namespace Workflow.ReportRule

open CaseRules

section Readings

variable (s : State) (r : Report)

/-- doc.go:402-407, the ID of T, the task of r's scope (`CaseRules.scopeOf`); where r's scope is no task, the ID "",
which names a task only on an issue with no plan rows (doc.go:90-93), as the copy's `scopeTask` reads it. -/
def scopeId : String := (scopeOf s r).getD ""

/-- doc.go rule 5: r's scope is a task of the state. -/
def Found : Prop := (taskNamed s.tasks (scopeId s r)).isSome = true

/-- T, the task of r's scope (doc.go:402-407). Every case below that reads T also requires `Found`; where r's scope is
no task the value is the first task, as the copy's lookup leaves it, and no case reads it there. -/
def task : Task := (taskNamed s.tasks (scopeId s r)).getD (s.tasks.getD 0 default)

/-- phase(T) (doc.go:411-413). -/
def stands : Phase := CaseRules.phaseOf (task s r)

/-- The place of the exact reporting run, or the ordinary role place when no such run is selected. -/
def place : Int64 := selectedPlace s (task s r) r

/-- The latest run at the selected place, or the role's latest run when it has no place. -/
def entry : Run := (entryAtPlace s (task s r) r.role (place s r)).getD default

/-- The role's row at the selected place, or at its latest run's place when it has no place. -/
def row : Row := rowAtPlace s (task s r) r.role (place s r)

/-- The step's worker (doc.go rule 7). -/
def worker : String := workerAtPlace s (task s r) r.role (place s r)

/-- reported (doc.go rule 9, 460-463). -/
def reported : Phase := reportedOf s r (stands s r)

/-- S3 (LEGION, 2026-12-17 23:31Z, point 2): r reports a stale step that runs again in place while T stands at its merge:
T stands at its merge and runs, r's place is not T's and heads T's reruns, and r's run was given. -/
def Rerun : Prop :=
  stands s r = Merging ∧ (task s r).state = TaskRunning ∧ place s r ≠ (task s r).«at» ∧
    (task s r).reruns.head? = some (place s r) ∧ (entryOf s (task s r) r.role).isSome = true ∧ (entry s r).given = true

/-- current (doc.go rule 9, 463-464); since S3 also a rerun's report at its own place (`Rerun`). -/
def Current : Prop := IsCurrent s (task s r) r ∨ Rerun s r

/-- r left its phase (doc.go rule 10, 465-469). -/
def Left : Prop := LeftItsPhase s (task s r) (row s r) (entry s r) r

/-- r is a late review (doc.go rule 14b, 492-496): current, and the late review of T's own run and row. -/
def Late : Prop := Current s r ∧ CaseRules.LateReview s (task s r) (row s r) (entry s r) r

/-- r is of an active place of T and of T's own current run there (doc.go rule 9a). -/
def Placed : Prop := CaseRules.PlacedAt s (task s r) r (place s r)

/-- The acceptance report guard (INFRA-3570 S4): the report would write the row of an acceptance, T's or, through
r.Role's highest-entry run, another task's (the copy's `writesAcceptance` on `row`). -/
def WritesAcceptance : Prop := writesAcceptance s (task s r) (row s r) = true

instance : Decidable (Found s r) := by unfold Found; infer_instance
instance : Decidable (Rerun s r) := by unfold Rerun; infer_instance
instance : Decidable (Current s r) := by unfold Current; infer_instance
instance : Decidable (Left s r) := by unfold Left; infer_instance
instance : Decidable (Late s r) := by unfold Late; infer_instance
instance : Decidable (Placed s r) := by unfold Placed; infer_instance
instance : Decidable (WritesAcceptance s r) := by unfold WritesAcceptance; infer_instance

def reviews : Bool := effectiveReview (task s r) (place s r) (entry s r) r

def decidesReview : Bool := reviews s r && decide (Current s r) && !decide (Late s r)

def reviewGate : Option (Int64 × String × String) :=
  reviewAdmission (reviews s r) (entryOf s (task s r) r.role).isSome (decidesReview s r) (row s r) (entry s r) r
    (!decide (Rerun s r) || decide (ReviewEntryRaised s (task s r) (place s r) (entry s r)))

def reviewBasis : Option (String × String) :=
  reviewBasisRefusal (decidesReview s r) s.pullRequest (entry s r) r
    (decide (ReviewBasisBound (task s r) (entry s r) s.pullRequest (decide (Rerun s r))))

def attestingRow : Row := reviewRow (decidesReview s r) (row s r) (entry s r) r

def attestingPlace : Int64 := if decide (Rerun s r) then place s r else (task s r).«at»

end Readings

section Equal

variable {s : State} {r : Report}

theorem named_iff (tasks : List Task) (id : String) :
    (taskNamed tasks id).isSome = true ↔ (taskIndex tasks id).2 = true := by
  rw [← taskIndex_rule]
  cases (taskIndex tasks id).2 <;> simp

theorem named_getD (tasks : List Task) (id : String) :
    (taskNamed tasks id).getD (tasks.getD 0 default) = tasks.getD (taskIndex tasks id).1 default := by
  rw [← taskIndex_rule]
  rcases h : taskIndex tasks id with ⟨i, _ | _⟩
  · have hi : i = 0 := by
      have := taskIndex_eq_proof tasks id
      rw [h] at this
      split at this <;> simp_all
    simp [hi]
  · simp

theorem scopeId_eq : scopeId s r = scopeTask s r := (scopeTask_rule s r).symm

theorem found_iff : Found s r ↔ (taskIndex s.tasks (scopeTask s r)).2 = true := by
  rw [Found, scopeId_eq, named_iff]

theorem task_eq : task s r = Case.task s r := by
  rw [task, scopeId_eq, named_getD]

theorem stands_eq : stands s r = Case.stands s r := by
  rw [stands, task_eq, Case.stands, standing_rule]

theorem place_eq : place s r = Case.place s r := by
  rw [place, task_eq, Case.place, reportPlace_rule]

theorem entry_eq : entry s r = Case.entry s r := by
  rw [entry, task_eq, place_eq]
  exact (congrArg Prod.fst (entryAtPlace_rule s (Case.task s r) r.role (Case.place s r))).symm

theorem row_eq : row s r = Case.row s r := by
  unfold row rowAtPlace Case.row
  rw [task_eq, place_eq, Case.entry, Case.entryOf, Case.entryAt, entryAtPlace_rule]
  by_cases h : Case.place s r = 0
  · cases entryAtPlace s (Case.task s r) r.role (Case.place s r) <;> simp [h, rowAt_rule]
  · simp [h, rowAt_rule]

theorem worker_eq : worker s r = Case.worker s r := by
  unfold worker workerAtPlace Case.worker
  rw [task_eq, place_eq, Case.entry, Case.entryOf, Case.entryAt, entryAtPlace_rule, stepAt_rule, claimOf_rule]
  cases entryAtPlace s (Case.task s r) r.role (Case.place s r) with
  | some e => simp
  | none =>
    unfold stepClaim
    cases stepOf (Case.task s r) (Case.place s r) <;> rfl

theorem reported_eq : reported s r = Case.reported s r := by
  rw [reported, stands_eq, Case.reported, reportedPhase_rule]

theorem rerun_iff : Rerun s r ↔ Case.rerun s r = true := by
  have h := entry_rule s (Case.task s r) r.role
  have hf : (entryOf s (Case.task s r) r.role).isSome = (Case.entryOf s r).2 := (congrArg Prod.snd h).symm
  simp only [Rerun, stands_eq, task_eq, place_eq, entry_eq, hf, Case.rerun, Bool.and_eq_true, beq_iff_eq, bne_iff_ne,
    ne_eq, and_assoc]

theorem rerun_eq : decide (Rerun s r) = Case.rerun s r := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff]
  exact rerun_iff

theorem current_eq : decide (Current s r) = Case.current s r := by
  show decide (IsCurrent s (task s r) r ∨ Rerun s r) = _
  rw [Bool.decide_or, rerun_eq, task_eq, ← current_rule]

theorem current_iff : Current s r ↔ Workflow.Current s r := by
  show _ ↔ Case.current s r = true
  rw [← current_eq, decide_eq_true_iff]

theorem left_iff : Left s r ↔ Workflow.Left s r := by
  show _ ↔ leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true
  rw [leftItsPhase_rule, decide_eq_true_iff, ← task_eq, ← row_eq, ← entry_eq]
  rfl

theorem writesAcceptance_iff : WritesAcceptance s r ↔ Workflow.WritesAcceptance s r := by
  show _ ↔ writesAcceptance s (Case.task s r) (Case.row s r) = true
  rw [WritesAcceptance, task_eq, row_eq]

theorem late_eq : decide (Late s r) = Case.late s r := by
  show decide (Current s r ∧ CaseRules.LateReview s (task s r) (row s r) (entry s r) r) = _
  rw [Bool.decide_and, current_eq, task_eq, row_eq, entry_eq, ← lateReviewReport_rule]

theorem reviews_eq : reviews s r = Case.reviews s r := by
  simp only [reviews, Case.reviews, task_eq, place_eq, entry_eq]

theorem decidesReview_eq : decidesReview s r = Case.decidesReview s r := by
  simp only [decidesReview, Case.decidesReview, reviews_eq, current_eq, late_eq]

theorem reviewGate_eq : reviewGate s r = Case.reviewGate s r := by
  have he := congrArg Prod.snd (entry_rule s (Case.task s r) r.role)
  have hr : decide (ReviewEntryRaised s (Case.task s r) (Case.place s r) (Case.entry s r)) =
      rerunEntryRaised s (Case.task s r) (Case.place s r) (Case.entry s r) := by
    rw [Bool.eq_iff_iff, decide_eq_true_iff, rerunEntryRaised_iff]
  simp only [reviewGate, Case.reviewGate, reviews_eq, decidesReview_eq, task_eq, place_eq, row_eq, entry_eq, rerun_eq,
    ← he, hr]

theorem reviewBasis_eq : reviewBasis s r = Case.reviewBasis s r := by
  simp only [reviewBasis, Case.reviewBasis, decidesReview_eq, task_eq, entry_eq, rerun_eq, reviewBasisBound_eq]

theorem placed_eq : decide (Placed s r) = Case.placed s r := by
  rw [Bool.eq_iff_iff, decide_eq_true_iff]
  change PlacedAt s (task s r) r (place s r) ↔
    reportPlaced s (Case.task s r) (Case.place s r) r = true
  rw [task_eq, place_eq, reportPlacedAt_rule, decide_eq_true_iff]

theorem runsAt_iff (s : State) (p : Phase) (role : String) :
    RunsAt s p role ↔ runsAt s p role = true := by
  rw [runsAt_rule, decide_eq_true_iff]

end Equal

section Cases

variable (s : State) (r : Report)

/-- Past rule 3 (doc.go:433-441): the claim serves this run, or serves none and r.Task names no task. -/
def Serves : Prop :=
  Fresh s r ∧ (r.serving = 0 ∧ ¬ (taskNamed s.tasks r.task).isSome = true ∨
    r.serving ≠ 0 ∧ r.serving = s.generation ∧ r.generation = s.generation)

/-- Rule 3 (doc.go:433): the claim serves no run, and r.Task names a task. -/
def NoRun : Prop := Fresh s r ∧ r.serving = 0 ∧ (taskNamed s.tasks r.task).isSome = true

/-- Past rules 4 to 6 (doc.go:442-445): not the architect, r's scope a task of the state, T not passed. -/
def OfTask : Prop := Serves s r ∧ r.role ≠ Architect ∧ Found s r ∧ (task s r).state ≠ TaskPassed

/-- Rule 7 (doc.go:446-449): on a task of a plan, a worker that is not r.Claim, both named. -/
def AnotherAuthor : Prop :=
  OfTask s r ∧ (task s r).id ≠ "" ∧ worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ worker s r

/-- Rule 7a (LEGION 2026-12-19 04:37:14Z, #10082 design row 3): Owed holds a start of T at rolePlace(T, r.Role) and
r.Role whose Entry is above entry's, a start whose run the record does not hold: entry's run is superseded. -/
def Supersedes : Prop :=
  ∃ o ∈ s.owed, o.task = (task s r).id ∧ o.place = place s r ∧ o.role = r.role ∧ o.entry > (entry s r).entry

/-- Past rule 7, and not superseded (rule 7a). -/
def OfTheWorker : Prop :=
  OfTask s r ∧ ((task s r).id = "" ∨ worker s r = "" ∨ r.claim = "" ∨ r.claim = worker s r) ∧ ¬ Supersedes s r

/-- Rule 7a refuses r: past rule 7, and superseded. -/
def RunSuperseded : Prop :=
  OfTask s r ∧ ((task s r).id = "" ∨ worker s r = "" ∨ r.claim = "" ∨ r.claim = worker s r) ∧ Supersedes s r

/-- Rule 8 (doc.go:451): r.Entry and entry's Entry both above 0 and differing. -/
def EntryDiffers : Prop :=
  OfTheWorker s r ∧ r.entry ≠ 0 ∧ (entry s r).entry ≠ 0 ∧ r.entry ≠ (entry s r).entry

/-- Rules 8a and 8b (doc.go:452-454): not runsAt(phase(T), r.Role), or r.Entry above entry's. -/
def StaleEntryAhead : Prop :=
  EntryDiffers s r ∧ (¬ RunsAt s (stands s r) r.role ∨ r.entry > (entry s r).entry)

/-- Rule 8c's exception (doc.go:455-456): phase(T) ends with a handoff record, entry was not raised by a move back,
and r.Commit is named and is PullRequest.Head. -/
def Answers : Prop :=
  (handoffOf (stands s r)).1 ≠ "" ∧ (entry s r).movedBack = false ∧ r.commit ≠ "" ∧ r.commit = s.pullRequest.head

/-- Rule 8c (doc.go:455-458). -/
def StaleEntryBehind : Prop :=
  EntryDiffers s r ∧ RunsAt s (stands s r) r.role ∧ ¬ r.entry > (entry s r).entry ∧ ¬ Answers s r

/-- Rule 9a refuses an ordinary report with a placement mismatch, not the selected in-place rerun. -/
def OtherPlace : Prop := ¬ Rerun s r ∧ reported s r = stands s r ∧ ¬ Placed s r

/-- Past rules 8 and 9a. -/
def Judged : Prop := OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧ ¬ OtherPlace s r

/-- Rule 9a refuses r: past rule 8, of T's phase at another place, of another task's run or a run at another place, or
of T with no current run there. -/
def StalePlace : Prop := OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧ OtherPlace s r

<<<<<<< HEAD
/-- A failing review rerun returns from the review place. Other current reports return from the task's place. -/
def site : Int64 :=
  reportReturnSite (task s r) (place s r) (decide (Rerun s r)) (reviews s r) (decide (Current s r)) r
||||||| merged common ancestors
/-- Rule 13's site (doc.go:475): T's place where current, stepOfRole(T, r.Role) otherwise. -/
def site : Int64 := if Current s r then (task s r).«at» else stepPlaceOf (task s r) r.role
=======
/-- Rule 13 validates a named return against the selected reporting place. -/
def site : Int64 := place s r
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- Rule 13 (doc.go:475-477). -/
def ReturnRefused : Prop :=
  r.returnTo > 0 ∧ returnRefusal s.issue (task s r) (site s r) (reported s r) r.returnTo ≠ ""

/-- Rule 14a (doc.go:483-486). -/
def ForwardFenced : Prop := (mergedForwardRefusal s (task s r) r (reported s r) (decide (Current s r))).2 = true

/-- Rule 14c's code (doc.go:497-510, `AttestRules.attestCode`), "" where it refuses nothing. -/
def attestCode : String :=
  AttestRules.attestCodeAt s (task s r) (attestingRow s r) (entry s r) r
    (attestingPlace s r) (decide (Current s r)) (decide (Late s r))

/-- Rule 14c refuses r. -/
def AttestationRefused : Prop := attestCode s r ≠ ""

/-- Rule 15 (doc.go:514): reported ends with a handoff record its writer is r.Role. -/
def Takes : Prop := (handoffOf (reported s r)).1 ≠ "" ∧ (handoffOf (reported s r)).2 = r.role

/-- Rule 15 refuses r (doc.go:514-515). -/
def BodyMismatch : Prop := Takes s r ∧ r.body = "" ∨ ¬ Takes s r ∧ r.body ≠ ""

/-- Rule 16 (doc.go:516): r ends the retro (current at retro). -/
def EndsRetro : Prop := Current s r ∧ stands s r = Retro

/-- Rule 16 refuses r (doc.go:516-517). -/
def RatingMismatch : Prop := EndsRetro s r ∧ r.rating = 0 ∧ r.mustRate = true ∨ ¬ EndsRetro s r ∧ r.rating ≠ 0

/-- Rules 10 to 16 refuse r, with the acceptance report guard between rules 10 and 11; rule 12 is no rule, since no task
stops (doc.go:473-474). -/
def RefusedLater : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∨ WritesAcceptance s r ∨ s.lingers = true ∨ ReturnRefused s r ∨ ForwardFenced s r ∨
  AttestationRefused s r ∨ BodyMismatch s r ∨ RatingMismatch s r ∨
  (reviewGate s r).isSome = true ∨ (reviewBasis s r).isSome = true

/-- An invalid report: rules 4 to 6, or, past rule 8, rules 10 to 16. -/
def Invalid : Prop :=
  Serves s r ∧ (r.role = Architect ∨ ¬ Found s r ∨ (task s r).state = TaskPassed) ∨
  Judged s r ∧ RefusedLater s r

/-- Rule 17: taken. -/
def Taken : Prop := Judged s r ∧ ¬ RefusedLater s r

instance : Decidable (Takes s r) := by unfold Takes; infer_instance
instance : Decidable (EndsRetro s r) := by unfold EndsRetro; infer_instance

end Cases

section CasesEqual

variable {s : State} {r : Report}

theorem serves_iff : Serves s r ↔ Workflow.Serves s r := by
  simp only [Serves, Workflow.Serves, named_iff, Bool.not_eq_true]
theorem noRun_iff : NoRun s r ↔ Workflow.NoRun s r := by
  simp only [NoRun, Workflow.NoRun, named_iff]
theorem ofTask_iff : OfTask s r ↔ Workflow.OfTask s r := by
  simp only [OfTask, Workflow.OfTask, serves_iff, found_iff, task_eq]
theorem anotherAuthor_iff : AnotherAuthor s r ↔ Workflow.AnotherAuthor s r := by
  simp only [AnotherAuthor, Workflow.AnotherAuthor, ofTask_iff, task_eq, worker_eq]
theorem supersedes_iff : Supersedes s r ↔ Workflow.Supersedes s r := by
  unfold Supersedes Workflow.Supersedes
  rw [supersedingEntry_gt_iff, task_eq, place_eq, entry_eq]
theorem ofTheWorker_iff : OfTheWorker s r ↔ Workflow.OfTheWorker s r := by
  simp only [OfTheWorker, Workflow.OfTheWorker, ofTask_iff, task_eq, worker_eq, supersedes_iff]
theorem runSuperseded_iff : RunSuperseded s r ↔ Workflow.RunSuperseded s r := by
  simp only [RunSuperseded, Workflow.RunSuperseded, ofTask_iff, task_eq, worker_eq, supersedes_iff]
theorem entryDiffers_iff : EntryDiffers s r ↔ Workflow.EntryDiffers s r := by
  simp only [EntryDiffers, Workflow.EntryDiffers, ofTheWorker_iff, entry_eq]
theorem staleEntryAhead_iff : StaleEntryAhead s r ↔ Workflow.StaleEntryAhead s r := by
  simp only [StaleEntryAhead, Workflow.StaleEntryAhead, entryDiffers_iff, runsAt_iff, stands_eq, entry_eq,
    Bool.not_eq_true]
theorem answers_iff : Answers s r ↔ Workflow.Answers s r := by
  simp only [Answers, Workflow.Answers, stands_eq, entry_eq]
theorem staleEntryBehind_iff : StaleEntryBehind s r ↔ Workflow.StaleEntryBehind s r := by
  simp only [StaleEntryBehind, Workflow.StaleEntryBehind, entryDiffers_iff, runsAt_iff, stands_eq, entry_eq,
    answers_iff]
theorem otherPlace_iff : OtherPlace s r ↔ Workflow.OtherPlace s r := by
  unfold OtherPlace Workflow.OtherPlace
  rw [reported_eq, stands_eq, ← rerun_eq, ← placed_eq, decide_eq_false_iff_not, decide_eq_false_iff_not]
theorem judged_iff : Judged s r ↔ Workflow.Judged s r := by
  simp only [Judged, Workflow.Judged, ofTheWorker_iff, staleEntryAhead_iff, staleEntryBehind_iff, otherPlace_iff]
theorem stalePlace_iff : StalePlace s r ↔ Workflow.StalePlace s r := by
  simp only [StalePlace, Workflow.StalePlace, ofTheWorker_iff, staleEntryAhead_iff, staleEntryBehind_iff,
    otherPlace_iff]
<<<<<<< HEAD
theorem site_eq : site s r = Workflow.site s r := by
  simp only [site, Workflow.site, task_eq, place_eq, rerun_eq, reviews_eq, current_eq]
||||||| merged common ancestors
theorem site_eq : site s r = Workflow.site s r := by
  unfold site Workflow.site
  rw [task_eq, ← stepOfRole_rule]
  by_cases h : Current s r
  · have h' : Case.current s r = true := current_iff.mp h
    simp only [h, h', ↓reduceIte]
  · have h' : Case.current s r = false := Bool.eq_false_iff.mpr fun h2 => h (current_iff.mpr h2)
    simp only [h, h', ↓reduceIte, Bool.false_eq_true]
=======
theorem site_eq : site s r = Workflow.site s r := place_eq
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
theorem returnRefused_iff : ReturnRefused s r ↔ Workflow.ReturnRefused s r := by
  simp only [ReturnRefused, Workflow.ReturnRefused, task_eq, site_eq, reported_eq]
theorem forwardFenced_iff : ForwardFenced s r ↔ Workflow.ForwardFenced s r := by
  simp only [ForwardFenced, Workflow.ForwardFenced, task_eq, reported_eq, current_eq]
theorem attestCode_eq : attestCode s r =
    AttestRules.attestCodeAt s (Case.task s r) (Case.attestingRow s r) (Case.entry s r) r
      (Case.attestingPlace s r) (Case.current s r) (Case.late s r) := by
  simp only [attestCode, attestingRow, attestingPlace, Case.attestingRow, Case.attestingPlace,
    task_eq, row_eq, entry_eq, place_eq, current_eq, late_eq, rerun_eq, decidesReview_eq]
theorem attestationRefused_iff : AttestationRefused s r ↔ Workflow.AttestationRefused s r := by
  simp only [AttestationRefused, Workflow.AttestationRefused, attestCode_eq]
theorem takes_iff : Takes s r ↔ Workflow.Takes s r := by
  simp only [Takes, Workflow.Takes, reported_eq]
theorem bodyMismatch_iff : BodyMismatch s r ↔ Workflow.BodyMismatch s r := by
  simp only [BodyMismatch, Workflow.BodyMismatch, takes_iff]
theorem endsRetro_iff : EndsRetro s r ↔ Workflow.EndsRetro s r := by
  simp only [EndsRetro, Workflow.EndsRetro, current_iff, stands_eq]
theorem ratingMismatch_iff : RatingMismatch s r ↔ Workflow.RatingMismatch s r := by
  simp only [RatingMismatch, Workflow.RatingMismatch, endsRetro_iff]
theorem refusedLater_iff : RefusedLater s r ↔ Workflow.RefusedLater s r := by
  simp only [RefusedLater, Workflow.RefusedLater, current_iff, left_iff, writesAcceptance_iff, returnRefused_iff,
    forwardFenced_iff, attestationRefused_iff, bodyMismatch_iff, ratingMismatch_iff, reviewGate_eq, reviewBasis_eq]
theorem invalid_iff : Invalid s r ↔ Workflow.Invalid s r := by
  simp only [Invalid, Workflow.Invalid, serves_iff, found_iff, task_eq, judged_iff, refusedLater_iff,
    Bool.not_eq_true]
theorem taken_iff : Taken s r ↔ Workflow.Taken s r := by
  simp only [Taken, Workflow.Taken, judged_iff, refusedLater_iff]

end CasesEqual

section Steps

variable (s : State) (t : Core.Time) (r : Report)

/-- Clauses 7 and 8: taken, and current. -/
def Valid : Prop := Taken s r ∧ Current s r

/-- A valid report passes the ordinary placement check or names the exact selected rerun
(`core/workflow/step.go:135–141`). A selected rerun reports at its own place, not at the merge. -/
theorem valid_placed {s : State} {r : Report} (h : Valid s r) : Placed s r ∨ Rerun s r := by
  by_cases hr : Rerun s r
  · exact Or.inr hr
  · have hs := h.2.resolve_right hr
    exact Or.inl (Classical.byContradiction fun hp => h.1.1.2.2.2 ⟨hr, hs, hp⟩)

/-- Rule 17, the phases that move on (doc.go:534-541), with LEGION's ruling of 2026-12-18 15:40Z that a completion at a
merged pull request's head applies whichever branch it merged into, and the review round approved (doc.go:744-746). -/
def Passing : Prop :=
  stands s r = Planning ∨ stands s r = Retro ∨
  implementationCompletion (task s r) (stands s r) r.verdict = true ∧ appliesImplementation s.pullRequest = true ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
<<<<<<< HEAD
  (stands s r = Testing ∨ stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
  stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (task s r) (completedRow s t r) t).1 = .roundApproved
||||||| merged common ancestors
  (stands s r = Testing ∨ stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
  stands s r = Reviewing ∧ (RoundRules.roundRule s (task s r) (completedRow s t r) t).1 = .roundApproved
=======
  (stands s r = Testing ∨ stands s r = StepPhase) ∧ r.verdict = VerdictPass ∧
    implementationCompletion (task s r) (stands s r) r.verdict = false ∨
  stands s r = Reviewing ∧ (RoundRules.roundRule s (task s r) (completedRow s t r) t).1 = .roundApproved
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- Rule 17, the phases that return at fail (doc.go:539-540), and the review round rejected (doc.go:744-745) for a task
whose own pull request did not merge to main (LEGION 2026-12-17 22:52Z). -/
def Failed : Prop :=
  (stands s r = Testing ∨ stands s r = StepPhase) ∧ r.verdict = VerdictFail ∨
  stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (task s r) = false

/-- LEGION 2026-12-17 22:52Z and 22:48Z (iii): the review round rejected for a task whose own pull request merged to
main. -/
def MergedRejected : Prop :=
  stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (task s r) = true

/-- Rule 3 (doc.go:433-436): the merger's newest receipt at r.Commit is of s.Generation and the task r.Task names stands
at verifying. -/
def RepeatsReceipt : Prop :=
  r.role = Merger ∧ CaseRules.phaseOf ((taskNamed s.tasks r.task).getD (s.tasks.getD 0 default)) = Verifying ∧
  (newestReceipt s.receipts r.claim r.commit).generation ≠ 0 ∧
  (newestReceipt s.receipts r.claim r.commit).generation = s.generation

/-- Rule 14a's case. -/
def Fenced : Prop :=
  Judged s r ∧ Current s r ∧ ¬ WritesAcceptance s r ∧ s.lingers = false ∧ reviewGate s r = none ∧
    ¬ ReturnRefused s r ∧ ForwardFenced s r

/-- Rule 14c's case. -/
def AttestRefused : Prop :=
  Judged s r ∧ (Current s r ∨ Left s r) ∧ ¬ WritesAcceptance s r ∧ s.lingers = false ∧
    reviewGate s r = none ∧ ¬ ReturnRefused s r ∧ ¬ ForwardFenced s r ∧
    reviewBasis s r = none ∧ AttestationRefused s r

/-- Rule 17 (doc.go:536-538): implementing, GitHubUnread, and the pull request open at another head. -/
def HeldImplementation : Prop :=
  implementationCompletion (task s r) (stands s r) r.verdict = true ∧
    r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧
    s.pullRequest.head ≠ r.commit

/-- The review round stuck (doc.go:746-755). -/
def Stuck : Prop :=
  stands s r = Reviewing ∧ (RoundRules.roundRule (reviewState s r) (task s r) (completedRow s t r) t).1 = .roundStuck

/-- A valid report that moves no task; since S3 no rerun's report (`Rerun`, R5), which `RerunOutcome` states. -/
def Still : Prop :=
  ¬ Passing s t r ∧ ¬ Failed s t r ∧ ¬ HeldImplementation s r ∧ ¬ Stuck s t r ∧ ¬ MergedRejected s t r ∧ ¬ Rerun s r

/-- Rule 17 (doc.go:525-527): the merger's report at verifying while MergerOwed. -/
def MergerCompletes : Prop := r.role = Merger ∧ stands s r = Verifying ∧ s.mergerOwed = true

/-- Rule 17 (doc.go:543-548): a technical read owed, the round stuck undecided on the issue's own pull request. -/
def DeferredRound : Prop :=
  deferredRead s t r = true ∧
    (RoundRules.roundRule (reviewState s r) (task s r) (completedRow s t r) t).1 = .roundStuck ∧
    (RoundRules.roundRule (reviewState s r) (task s r) (completedRow s t r) t).2.1 = .stuckUndecided ∧
    (RoundRules.roundRule (reviewState s r) (task s r) (completedRow s t r) t).2.2 = 0

/-- Clause 10's outcome (`Workflow.InvalidOutcome`), its cases read from doc.go. -/
def InvalidOutcome (out : State × List Effect) : Prop :=
  (Serves s r → r.role = Architect → RefusedSpent s r "ACCEPTANCE_IS_SIGN_OFF" out) ∧
  (Serves s r → r.role ≠ Architect → ¬ Found s r → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Serves s r → r.role ≠ Architect → Found s r → (task s r).state = TaskPassed →
    RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → ¬ Current s r → ¬ Left s r → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → Current s r ∨ Left s r → WritesAcceptance s r → RefusedSpent s r "ACCEPTANCE_IS_SIGN_OFF" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = true →
    RefusedSpent s r "TREE_LINGERING" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false →
    ∀ status code words, reviewGate s r = some (status, code, words) → Refused s status code out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → reviewGate s r = none →
    ReturnRefused s r → RefusedSpent s r "RETURN_REFUSED" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → reviewGate s r = none →
    ¬ ReturnRefused s r → ForwardFenced s r → RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r →
    ∀ code words, reviewBasis s r = some (code, words) → Refused s 409 code out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → reviewBasis s r = none → AttestationRefused s r →
    Refused s 409 (attestCode s r) out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → reviewBasis s r = none → ¬ AttestationRefused s r →
    BodyMismatch s r → Refused s 400 (if Takes s r then "HANDOFF_REPORT_REQUIRED" else "HANDOFF_REPORT_UNEXPECTED") out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ WritesAcceptance s r → s.lingers = false → reviewGate s r = none →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → reviewBasis s r = none → ¬ AttestationRefused s r → ¬ BodyMismatch s r →
    RatingMismatch s r → Refused s 400 (if EndsRetro s r then "PLAN_RATING_REQUIRED" else "PLAN_RATING_UNEXPECTED") out)

end Steps

section StepsEqual

variable {s : State} {t : Core.Time} {r : Report}

theorem valid_iff : Valid s r ↔ Workflow.Valid s r := by
  simp only [Valid, Workflow.Valid, taken_iff, current_iff]
theorem passing_iff : Passing s t r ↔ Workflow.Passing s t r := by
  simp only [Passing, Workflow.Passing, stands_eq, task_eq]
theorem failed_iff : Failed s t r ↔ Workflow.Failed s t r := by
  simp only [Failed, Workflow.Failed, stands_eq, task_eq]
theorem mergedRejected_iff : MergedRejected s t r ↔ Workflow.MergedRejected s t r := by
  simp only [MergedRejected, Workflow.MergedRejected, stands_eq, task_eq]
theorem repeatsReceipt_iff : RepeatsReceipt s r ↔ Workflow.RepeatsReceipt s r := by
  simp only [RepeatsReceipt, Workflow.RepeatsReceipt, named_getD, standing_rule]
theorem fenced_iff : Fenced s r ↔ Workflow.Fenced s r := by
  simp only [Fenced, Workflow.Fenced, judged_iff, current_iff, writesAcceptance_iff, returnRefused_iff,
    forwardFenced_iff, reviewGate_eq]
theorem attestRefused_iff : AttestRefused s r ↔ Workflow.AttestRefused s r := by
  simp only [AttestRefused, Workflow.AttestRefused, judged_iff, current_iff, left_iff, writesAcceptance_iff,
    returnRefused_iff, forwardFenced_iff, attestationRefused_iff, reviewGate_eq, reviewBasis_eq]
theorem heldImplementation_iff : HeldImplementation s r ↔ Workflow.HeldImplementation s r := by
  simp only [HeldImplementation, Workflow.HeldImplementation, stands_eq, task_eq]
theorem stuck_iff : Stuck s t r ↔ Workflow.Stuck s t r := by
  simp only [Stuck, Workflow.Stuck, stands_eq, task_eq]
theorem still_iff : Still s t r ↔ Workflow.Still s t r := by
  simp only [Still, Workflow.Still, passing_iff, failed_iff, heldImplementation_iff, stuck_iff, mergedRejected_iff,
    rerun_iff, Bool.not_eq_true]
theorem mergerCompletes_iff : MergerCompletes s r ↔ Workflow.MergerCompletes s r := by
  simp only [MergerCompletes, Workflow.MergerCompletes, stands_eq]
theorem late_iff : Late s r ↔ Workflow.LateReviewed s r := by
  rw [← decide_eq_true_iff (p := Late s r), late_eq, Case.late, Bool.and_eq_true]
  rfl
theorem deferredRound_iff : DeferredRound s t r ↔ Workflow.DeferredRound s t r := by
  simp only [DeferredRound, Workflow.DeferredRound, task_eq]
theorem invalidOutcome_iff (out : State × List Effect) :
    InvalidOutcome s r out ↔ Workflow.InvalidOutcome s r out := by
  simp only [InvalidOutcome, Workflow.InvalidOutcome, serves_iff, found_iff, task_eq, judged_iff, current_iff,
    left_iff, writesAcceptance_iff, returnRefused_iff, forwardFenced_iff, attestationRefused_iff, attestCode_eq,
    bodyMismatch_iff, reviewGate_eq, reviewBasis_eq,
    takes_iff, ratingMismatch_iff, endsRetro_iff, Bool.not_eq_true]

end StepsEqual

end Workflow.ReportRule

namespace Workflow

/-- INFRA-6532 R9 of one answer `out` to a report, every case read from doc.go (`ReportRule`), the attestations' settle
read through `S`: `ValidReportAdvancesOn` with `ReportRule`'s case predicates in place of the copy's. -/
def ValidReportAdvancesRuleWithOn (S : Stepping → State × List Effect → Prop)
    (out : State × List Effect) (s : State) (t : Core.Time) (r : Report) : Prop :=
    let s' := out.1
    let effs := out.2
    (InvalidReturnTo r → Refused s 400 "INVALID_RETURN_TO" out) ∧
    (ReportRule.Taken s r → (appliedOf s.applied r.key).2 = false →
      (appliedOf s'.applied r.key).2 = true ∧ (appliedOf s'.applied r.key).1.report = r.body) ∧
    ((appliedOf s.applied r.key).2 = false → (appliedOf s'.applied r.key).2 = false →
      ∃ l f, effs = l ++ [f] ∧ f.kind = EffectRefuse) ∧
    (ReportRule.NoRun s r → ReportRule.RepeatsReceipt s r → Refused s 409 "HANDOFF_ALREADY_RECORDED" out) ∧
    (ReportRule.NoRun s r → ¬ ReportRule.RepeatsReceipt s r → Refused s 409 "HANDOFF_NO_RUN" out) ∧
    (StaleAttempt s r → RefusedSpent s r "HANDOFF_STALE_GENERATION" out) ∧
    (ReportRule.AnotherAuthor s r → Refused s 409 "HANDOFF_NOT_THE_STEPS_WORKER" out) ∧
    (ReportRule.StaleEntryAhead s r → ∃ code, Refused s 409 code out) ∧
    (ReportRule.StaleEntryBehind s r → BehindOutcome s r out) ∧
    (ReportRule.Invalid s r → ReportRule.InvalidOutcome s r out) ∧
    (ReportRule.Fenced s r → RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" out) ∧
    (ReportRule.AttestRefused s r → Refused s 409 (ReportRule.attestCode s r) out) ∧
    (ReportRule.Valid s r → ReportRule.Passing s t r →
      PlanCases s (TakenBase s t r s' ∧ Advances s t r s' effs)
        (LateReviewOutcomeWith S s t r out ∨ AttestAdvancesWith S s t r out ∨
          HeldAnyOutcomeWith S s t r out ∨ StaysAttestWith S s t r out (roundOf s t r))) ∧
    (ReportRule.Valid s r → ReportRule.Failed s t r →
      PlanCases s (TakenBase s t r s' ∧ Returns s t r s' effs)
        (LateReviewOutcomeWith S s t r out ∨ NormalReturnOutcomeWith S s t r out ∨
          (ReturnsInputsWith S s t r out ∨ HoldsInputsWith S s t r out) ∨ StaysToldAttestWith S s t r out)) ∧
    (ReportRule.Valid s r → ReportRule.HeldImplementation s r →
      PlanCases s (TakenBase s t r s' ∧ Stays s t r s' effs (fun _ => [missingNotice s r]))
        (LateReviewOutcomeWith S s t r out ∨ StaysAttestWith S s t r out (fun _ => [missingNotice s r]))) ∧
    (ReportRule.Valid s r → ReportRule.Still s t r →
      PlanCases s (TakenBase s t r s' ∧ Stays s t r s' effs (roundOf s t r))
        (LateReviewOutcomeWith S s t r out ∨ StaysAttestWith S s t r out (roundOf s t r))) ∧
    (ReportRule.Taken s r → ¬ ReportRule.Current s r → ReportRule.MergerCompletes s r →
      PlanCases s (MergerOutcome s t r s' effs)
        (∃ pre : Stepping, S pre out ∧ MergerOutcome s t r pre.s pre.effects)) ∧
    (ReportRule.Taken s r → ¬ ReportRule.Current s r → ¬ ReportRule.MergerCompletes s r →
      PlanCases s (LeftOutcome s t r s' effs)
        (∃ pre : Stepping, S pre out ∧ LeftOutcome s t r pre.s pre.effects)) ∧
    (ReportRule.Valid s r → ReportRule.Stuck s t r →
      PlanCases s (StuckOutcome s t r s' effs)
        (LateReviewOutcomeWith S s t r out ∨ StuckAttestWith S s t r out)) ∧
    (ReportRule.Taken s r → ReportRule.Late s r → LateReviewOutcomeWith S s t r out) ∧
    (ReportRule.Valid s r → ReportRule.DeferredRound s t r →
      PlanCases s (DeferOutcome s t r s' effs)
        (LateReviewOutcomeWith S s t r out ∨ StaysAttestWith S s t r out (roundOf s t r))) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r →
      (ReportRule.stands s r = Testing ∨ ReportRule.stands s r = StepPhase) →
      r.verdict = VerdictPass → GateHolds s t r → GateHoldOutcomeWith S s t r out) ∧
    Numbered s out ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → PassingStep s t r → GateLets s t r →
      AttestAdvancesWith S s t r out) ∧
    (ReportRule.Taken s r → ¬ ReportRule.Current s r → ReportRule.MergerCompletes s r → ∃ pre : Stepping,
      S pre out ∧ MergerOutcome s t r pre.s pre.effects) ∧
    (ReportRule.Taken s r → ¬ ReportRule.Current s r → ¬ ReportRule.MergerCompletes s r → ∃ pre : Stepping,
      S pre out ∧ LeftOutcome s t r pre.s pre.effects) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → ReportRule.HeldImplementation s r →
      StaysAttestWith S s t r out (fun _ => [missingNotice s r])) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → StillAttest s t r →
      StaysAttestWith S s t r out (roundOf s t r)) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → ReportRule.stands s r = Reviewing →
      (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundStuck →
      StuckAttestWith S s t r out) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → DeferredRoundAttest s t r →
      StaysAttestWith S s t r out (roundOf s t r)) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → FailedAttest s t r →
      NormalReturnAttest s t r → NormalReturnOutcomeWith S s t r out) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → FailedAttest s t r →
      implements (failTask s t r) = false →
      attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [] →
      failedOf (failBase s t r) (Case.index s r) ≠ [] →
      (aTaskVerifies (failBase s t r).s.tasks = false → ReturnsInputsWith S s t r out) ∧
        (aTaskVerifies (failBase s t r).s.tasks = true → HoldsInputsWith S s t r out)) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → FailedAttest s t r →
      EmptyFailedAttest s t r → NormalReturnOutcomeWith S s t r out) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → PassingStep s t r →
      GateHoldsAny s t r → HeldAnyOutcomeWith S s t r out) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → ReviewAttestRefused s t r →
      StaysAttestWith S s t r out (roundOf s t r)) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → ReviewRejectRefused s t r →
      StaysToldAttestWith S s t r out) ∧
    (ReportRule.Valid s r → ReportRule.MergedRejected s t r →
      PlanCases s (TakenBase s t r s' ∧ MovesOnMain s t r s' effs)
        (LateReviewOutcomeWith S s t r out ∨ MovesOnMainAttestWith S s t r out)) ∧
    (ReportRule.RunSuperseded s r → Refused s 409 "HANDOFF_RUN_SUPERSEDED" out) ∧
    (ReportRule.StalePlace s r → Refused s 409 "HANDOFF_NOT_CURRENT_STEP" out) ∧
    (ReportRule.Valid s r → ¬ ReportRule.Late s r → ReportRule.Rerun s r → RerunOutcomeWith S s t r out)

/-- `ValidReportAdvancesRuleWithOn` over a step function, at `NewReport t r`. -/
def ValidReportAdvancesRuleWithAt (S : Stepping → State × List Effect → Prop)
    (stepFn : State → Event → State × List Effect) (s : State) (t : Core.Time) (r : Report) : Prop :=
  ValidReportAdvancesRuleWithOn S (stepFn s (NewReport t r)) s t r

/-- `ValidReportAdvancesRuleWithOn` with the copy's settle (`Settles`). -/
abbrev ValidReportAdvancesRuleOn := ValidReportAdvancesRuleWithOn Settles

/-- `ValidReportAdvancesRuleWithAt` with the copy's settle (`Settles`). -/
abbrev ValidReportAdvancesRuleAt := ValidReportAdvancesRuleWithAt Settles

/-- INFRA-6532 R9 over a step function, every case read from doc.go: its answer to every event of kind `Report`,
whatever its other fields, at the event's time and report. -/
def ValidReportAdvancesRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventReport → ValidReportAdvancesRuleOn (stepFn s e) s e.«at» e.report

/-- `ValidReportAdvancesRule` read at `NewReport t r`. -/
theorem ValidReportAdvancesRule.at {stepFn : State → Event → State × List Effect} (h : ValidReportAdvancesRule stepFn)
    (s : State) (t : Core.Time) (r : Report) : ValidReportAdvancesRuleAt stepFn s t r :=
  h s (NewReport t r) rfl

/-- The doc.go reading of the statement is the copy's: each case predicate is equal to the one the proofs read through
the copy's functions (`ReportRule.*_iff`, from `CaseRules`' `*_rule`), so the two statements agree on every answer. -/
theorem validReportAdvancesRuleOn_iff (out : State × List Effect) (s : State) (t : Core.Time) (r : Report) :
    ValidReportAdvancesRuleOn out s t r ↔ ValidReportAdvancesOn out s t r := by
  simp only [ValidReportAdvancesRuleOn, ValidReportAdvancesRuleWithOn, ValidReportAdvancesOn, LateReviewOutcome,
    AttestAdvances, HeldAnyOutcome, StaysAttest, StaysToldAttest, NormalReturnOutcome, ReturnsInputs, HoldsInputs,
    StuckAttest, GateHoldOutcome, MovesOnMainAttest, RerunOutcome,
    ReportRule.noRun_iff, ReportRule.repeatsReceipt_iff,
    ReportRule.anotherAuthor_iff, ReportRule.runSuperseded_iff, ReportRule.staleEntryAhead_iff,
    ReportRule.staleEntryBehind_iff, ReportRule.stalePlace_iff,
    ReportRule.invalid_iff, ReportRule.invalidOutcome_iff, ReportRule.fenced_iff, ReportRule.attestRefused_iff,
    ReportRule.attestCode_eq, ReportRule.valid_iff, ReportRule.passing_iff, ReportRule.failed_iff,
    ReportRule.heldImplementation_iff, ReportRule.still_iff, ReportRule.taken_iff, ReportRule.current_iff,
    ReportRule.mergerCompletes_iff, ReportRule.stuck_iff, ReportRule.late_iff, ReportRule.deferredRound_iff,
    ReportRule.stands_eq, ReportRule.mergedRejected_iff, ReportRule.rerun_iff]

/-- `validReportAdvancesRuleOn_iff` at `NewReport t r`: the two statements agree on every step function. -/
theorem validReportAdvancesRuleAt_iff (stepFn : State → Event → State × List Effect) (s : State) (t : Core.Time)
    (r : Report) : ValidReportAdvancesRuleAt stepFn s t r ↔ ValidReportAdvancesAt stepFn s t r :=
  validReportAdvancesRuleOn_iff _ s t r

theorem validReportAdvancesRule_iff (stepFn : State → Event → State × List Effect) :
    ValidReportAdvancesRule stepFn ↔ ValidReportAdvances stepFn :=
  forall_congr' fun s => forall_congr' fun e => forall_congr' fun _ =>
    validReportAdvancesRuleOn_iff (stepFn s e) s e.«at» e.report

/-- INFRA-6532 R9 for the copy's `step`, every case read from doc.go, at every event of kind `Report`. -/
theorem valid_report_advances_rule : ValidReportAdvancesRule step :=
  (validReportAdvancesRule_iff step).2 valid_report_advances

end Workflow

/-! ## The axioms of the theorems the report rows added -/

/-- info: 'Workflow.clause6' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause6
/-- info: 'Workflow.ReportRule.valid_placed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.valid_placed
/-- info: 'Workflow.joinedOf_loop' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.joinedOf_loop
/-- info: 'Workflow.joinedOf_eq' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.joinedOf_eq
/-- info: 'Workflow.keepEvidence_evidence' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.keepEvidence_evidence
/-- info: 'Workflow.keepAttestations_taken1' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.keepAttestations_taken1
/-- info: 'Workflow.takenSt_state' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.takenSt_state
/-- info: 'Workflow.AttestTaken.last' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.AttestTaken.last
/-- info: 'Workflow.AttestTaken.evidence' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.AttestTaken.evidence
/-- info: 'Workflow.takenSt_attestTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.takenSt_attestTaken
/-- info: 'Workflow.stepTaken_attestTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.stepTaken_attestTaken
/-- info: 'Workflow.tellLateReview_state' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.tellLateReview_state
/-- info: 'Workflow.HeldFrame.refl' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.HeldFrame.refl
/-- info: 'Workflow.HeldFrame.trans' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.HeldFrame.trans
/-- info: 'Workflow.HeldFrame.emit' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.HeldFrame.emit
/-- info: 'Workflow.HeldFrame.tasks' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.HeldFrame.tasks
/-- info: 'Workflow.HeldFrame.told' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.HeldFrame.told
/-- info: 'Workflow.queueAttestationRead_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.queueAttestationRead_held
/-- info: 'Workflow.tellInputHead_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.tellInputHead_held
/-- info: 'Workflow.finishPass_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.finishPass_held
/-- info: 'Workflow.finishRounds_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.finishRounds_held
/-- info: 'Workflow.mergeAttested_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.mergeAttested_held
/-- info: 'Workflow.waitAttestation_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.waitAttestation_held
/-- info: 'Workflow.passGate_heldFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.passGate_heldFrame
/-- info: 'Workflow.passAttested_heldFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.passAttested_heldFrame
/-- info: 'Workflow.HeldTaken.of_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.HeldTaken.of_frame
/-- info: 'Workflow.HeldTaken.last' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.HeldTaken.last
/-- info: 'Workflow.passBase_attestTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.passBase_attestTaken
/-- info: 'Workflow.failBase_attestTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.failBase_attestTaken
/-- info: 'Workflow.clause_left' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_left
/-- info: 'Workflow.clause_left_any' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_left_any
/-- info: 'Workflow.clause_late' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_late
/-- info: 'Workflow.clause_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_gate
/-- info: 'Workflow.clause_heldAny' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_heldAny
/-- info: 'Workflow.clause_stuck_attest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_stuck_attest
/-- info: 'Workflow.stays_attest_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.stays_attest_from
/-- info: 'Workflow.stays_attest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.stays_attest
/-- info: 'Workflow.clause_emptyFailedAttest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_emptyFailedAttest
/-- info: 'Workflow.ReportRule.named_iff' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.named_iff
/-- info: 'Workflow.ReportRule.named_getD' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.named_getD
/-- info: 'Workflow.ReportRule.scopeId_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.scopeId_eq
/-- info: 'Workflow.ReportRule.found_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.found_iff
/-- info: 'Workflow.ReportRule.task_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.task_eq
/-- info: 'Workflow.ReportRule.stands_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.stands_eq
/-- info: 'Workflow.ReportRule.place_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.place_eq
/-- info: 'Workflow.ReportRule.entry_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.entry_eq
/-- info: 'Workflow.ReportRule.row_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.row_eq
/-- info: 'Workflow.ReportRule.worker_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.worker_eq
/-- info: 'Workflow.ReportRule.reported_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.reported_eq
/-- info: 'Workflow.ReportRule.current_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.current_eq
/-- info: 'Workflow.ReportRule.current_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.current_iff
/-- info: 'Workflow.ReportRule.left_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.left_iff
/-- info: 'Workflow.ReportRule.late_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.late_eq
/-- info: 'Workflow.ReportRule.runsAt_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.runsAt_iff
/-- info: 'Workflow.ReportRule.serves_iff' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.serves_iff
/-- info: 'Workflow.ReportRule.noRun_iff' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.noRun_iff
/-- info: 'Workflow.ReportRule.ofTask_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.ofTask_iff
/-- info: 'Workflow.ReportRule.anotherAuthor_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.anotherAuthor_iff
/-- info: 'Workflow.ReportRule.ofTheWorker_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.ofTheWorker_iff
/-- info: 'Workflow.ReportRule.entryDiffers_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.entryDiffers_iff
/-- info: 'Workflow.ReportRule.staleEntryAhead_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.staleEntryAhead_iff
/-- info: 'Workflow.ReportRule.answers_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.answers_iff
/-- info: 'Workflow.ReportRule.staleEntryBehind_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.staleEntryBehind_iff
/-- info: 'Workflow.ReportRule.judged_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.judged_iff
/-- info: 'Workflow.ReportRule.site_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.site_eq
/-- info: 'Workflow.ReportRule.returnRefused_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.returnRefused_iff
/-- info: 'Workflow.ReportRule.forwardFenced_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.forwardFenced_iff
/-- info: 'Workflow.ReportRule.attestCode_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.attestCode_eq
/-- info: 'Workflow.ReportRule.attestationRefused_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.attestationRefused_iff
/-- info: 'Workflow.ReportRule.takes_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.takes_iff
/-- info: 'Workflow.ReportRule.bodyMismatch_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.bodyMismatch_iff
/-- info: 'Workflow.ReportRule.endsRetro_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.endsRetro_iff
/-- info: 'Workflow.ReportRule.ratingMismatch_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.ratingMismatch_iff
/-- info: 'Workflow.ReportRule.refusedLater_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.refusedLater_iff
/-- info: 'Workflow.ReportRule.invalid_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.invalid_iff
/-- info: 'Workflow.ReportRule.taken_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.taken_iff
/-- info: 'Workflow.ReportRule.valid_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.valid_iff
/-- info: 'Workflow.ReportRule.passing_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.passing_iff
/-- info: 'Workflow.ReportRule.failed_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.failed_iff
/-- info: 'Workflow.ReportRule.repeatsReceipt_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.repeatsReceipt_iff
/-- info: 'Workflow.ReportRule.fenced_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.fenced_iff
/-- info: 'Workflow.ReportRule.attestRefused_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.attestRefused_iff
/-- info: 'Workflow.ReportRule.heldImplementation_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.heldImplementation_iff
/-- info: 'Workflow.ReportRule.stuck_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.stuck_iff
/-- info: 'Workflow.ReportRule.still_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.still_iff
/-- info: 'Workflow.ReportRule.mergerCompletes_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.mergerCompletes_iff
/-- info: 'Workflow.ReportRule.late_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.late_iff
/-- info: 'Workflow.ReportRule.deferredRound_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.deferredRound_iff
/-- info: 'Workflow.ReportRule.invalidOutcome_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.invalidOutcome_iff
/-- info: 'Workflow.validReportAdvancesRuleOn_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.validReportAdvancesRuleOn_iff
/-- info: 'Workflow.ValidReportAdvancesRule.at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ValidReportAdvancesRule.at
/-- info: 'Workflow.validReportAdvancesRuleAt_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.validReportAdvancesRuleAt_iff
/-- info: 'Workflow.validReportAdvancesRule_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.validReportAdvancesRule_iff
/-- info: 'Workflow.valid_report_advances_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.valid_report_advances_rule
/-- info: 'Workflow.gateShut_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.gateShut_iff
/-- info: 'Workflow.gateHolds_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.gateHolds_copy
/-- info: 'Workflow.gateLets_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.gateLets_copy
/-- info: 'Workflow.clause_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_rerun
/-- info: 'Workflow.clause_mergedRejected_attest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clause_mergedRejected_attest
/-- info: 'Workflow.clauseMergedRejected_any' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.clauseMergedRejected_any
/-- info: 'Workflow.starts_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.starts_rerun
/-- info: 'Workflow.settleRound_rerunMergedRejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.settleRound_rerunMergedRejected
/-- info: 'Workflow.settleRound_rerunApproved' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.settleRound_rerunApproved
/-- info: 'Workflow.settleRound_rerunRejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.settleRound_rerunRejected
/-- info: 'Workflow.ReportRule.rerun_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReportRule.rerun_iff
