import Cores.ProgressLine.Workflow.ProofsBase
import Cores.ProgressLine.Workflow.C5
import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.ProofsReturn
import Cores.ProgressLine.Workflow.AgentWaitRules
import Cores.ProgressLine.Workflow.RoundRules
import Cores.ProgressLine.Workflow.GateRules
import Cores.ProgressLine.Workflow.CaseRules

namespace ProgressLine
open _root_.Workflow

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
The runner handles applied-key retries before the core, so the core has no same-body or changed-retry case.
3. A claim that serves no run: a merger's repeat of a completion its receipt says was taken is refused
   `HANDOFF_ALREADY_RECORDED`; any other is refused `HANDOFF_NO_RUN`, unspent. A stale attempt leaves the work
   unchanged, spends the key and gives `HANDOFF_STALE_GENERATION`.
4. Another author than the step's worker: the work unchanged, the key not spent, one refusal
   `HANDOFF_NOT_THE_STEPS_WORKER` (R34 "different author").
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
    (claim, commit, generation, entry) and asks the close judged; a repeat with that receipt is refused (clause 3).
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
    T still waits for its attestation or is done, unless the settle emitted something: every move the
    settle makes ends a run, and every rejoin tells its attester (`settle_soFar`). So a step that
    takes such a pass and then neither moves T nor leaves it waiting, emitting nothing, fails this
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
linger, the step is the starting pass (`StartPass`): in turn, each held start the event names whose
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
  let row := Case.row s r
  let row := { row with reviews := reviewHistory s (Case.task s r) row r.role }
  let row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  let row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  let row := { row with completed := max t 1, failedTasks := r.failedTasks }
  if (Case.current s r && Case.stands s r == Retro) = true then { row with rating := r.rating, reason := r.reason }
  else row

/-- A technical read is owed (rule 17, "Current at reviewing"). -/
def deferredRead (s : State) (t : Core.Time) (r : Report) : Bool :=
  Case.current s r && technicalReadOwed s (Case.task s r) (ratedRow s t r)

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
    session := row.session, head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }

/-- The phase-finished notice of the step `T` leaves. -/
def ended (s : State) (t : Core.Time) (r : Report) : Notice :=
  (endingOf s (Case.task s r) (Case.stands s r) (completedRow s t r) (Case.entry s r)).1

/-- The end of the run of the step `T` leaves. -/
def worked (s : State) (t : Core.Time) (r : Report) : StepRecord :=
  (endingOf s (Case.task s r) (Case.stands s r) (completedRow s t r) (Case.entry s r)).2

/-- The evidence rule 14c reads of `r`. -/
def keptOf (s : State) (r : Report) : List Attestation :=
  (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).1

/-- The step once rule 17 took `r`: the key spent, the row written, `movedAt` the time, the wait of the run's
owed task closed as advanced, and the evidence kept where the plan attests. -/
def takenSt (s : State) («at» : Core.Time) (r : Report) : Stepping := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  st := spend st r
  st := { st with s.rows := putRow st.s.rows (completedRow s «at» r) }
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
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := settleRound st ti row (reviewRound s t (Case.row s r) «at») «at» carried ended worked
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferredRead s «at» r then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return st

set_option maxHeartbeats 1000000 in
theorem report_afterTaken {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    report s t r = report.settleStep (afterTaken s t r) := by sorry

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

The runner handles write failures before the core.
- rule 4 (doc.go:442), the architect: 409 ACCEPTANCE_IS_SIGN_OFF, spent;
- rules 5 and 6 (doc.go:443-445), r's scope no task of the state, or T passed: 409 HANDOFF_NOT_CURRENT_PHASE, spent;
- rule 9a (LEGION 2026-12-19 18:27:35Z; `Step.lean:720-725` at da1894cd): a current report of a task that waits for
  its join (`JoinWaiting`) is refused 409 HANDOFF_JOIN_WAITING, with the key unspent and the state unchanged except
  for the effect allocator (`JoinWaitingRules.join_waiting_refused`). It comes before rules 11 to 16a, so each of
  their clauses below reads a report rule 9a passes (`¬ JoinWaiting`); rule 10 reads only a report that is not current;
- rule 10 (doc.go:465-469), neither current nor left its phase: 409 HANDOFF_NOT_CURRENT_PHASE, spent;
- rule 11 (doc.go:472), Lingers: 409 TREE_LINGERING, spent;
- rule 13 (doc.go:475-477): 409 RETURN_REFUSED, spent;
- rule 14a (doc.go:483-486): 409 HANDOFF_HEAD_MERGED_FORWARD, spent;
- rule 14c (doc.go:497-510): 409 and the code rule 14c names (`AttestRules.attestCode`), unspent;
- rule 15 (doc.go:514-515): 400 HANDOFF_REPORT_REQUIRED where reported ends with r.Role's handoff record and r has no
  Body, else HANDOFF_REPORT_UNEXPECTED, unspent;
- rule 16 (doc.go:516-517): 400 PLAN_RATING_REQUIRED where r ends the retro, else PLAN_RATING_UNEXPECTED, unspent;
- rule 16a (LEGION 2026-12-18 23:26Z; not yet in doc.go): the merger's current report at T's merge while the record
  holds no pull request of T (`NoPullMerge`): 409 MERGE_NO_PULL_REQUEST, unspent, so the merger's report stays owed.

The withdrawn headless-pass refusal is outside these outcomes. The resulting stall is `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
def InvalidOutcome (s : State) (r : Report) (out : State × List Effect) : Prop :=
  (Serves s r → r.role = Architect → RefusedSpent s r "ACCEPTANCE_IS_SIGN_OFF" out) ∧
  (Serves s r → r.role ≠ Architect → (taskIndex s.tasks (scopeTask s r)).2 = false →
    RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Serves s r → r.role ≠ Architect → (taskIndex s.tasks (scopeTask s r)).2 = true →
    (Case.task s r).state = TaskPassed → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → ¬ Current s r → ¬ Left s r → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = true →
    RefusedSpent s r "TREE_LINGERING" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ReturnRefused s r →
    RefusedSpent s r "RETURN_REFUSED" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ForwardFenced s r → RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → AttestationRefused s r →
    Refused s 409 (AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r
      (Case.current s r) (Case.late s r)) out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → ¬ AttestationRefused s r → BodyMismatch s r →
    Refused s 400 (if Takes s r then "HANDOFF_REPORT_REQUIRED" else "HANDOFF_REPORT_UNEXPECTED") out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → ¬ AttestationRefused s r → ¬ BodyMismatch s r → RatingMismatch s r →
    Refused s 400 (if EndsRetro s r then "PLAN_RATING_REQUIRED" else "PLAN_RATING_UNEXPECTED") out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → ¬ AttestationRefused s r → ¬ BodyMismatch s r → ¬ RatingMismatch s r → NoPullMerge s r →
    Refused s 409 "MERGE_NO_PULL_REQUEST" out) ∧
  (Judged s r → JoinWaiting s r → Refused s 409 "HANDOFF_JOIN_WAITING" out)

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

/-- The rows once rule 17 took `r`: the completed row, and, current at a step, the head it read. -/
def takenRows (s : State) (t : Core.Time) (r : Report) : List Row :=
  if Case.current s r = true ∧ Case.stands s r = StepPhase then
    putRow (putRow s.rows (completedRow s t r)) (reviewedHead s (completedRow s t r) (Case.entry s r) r)
  else putRow s.rows (completedRow s t r)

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

/-- read_merge_state, where a technical read is owed. -/
def readMerge (s : State) (t : Core.Time) (r : Report) : List Effect :=
  if deferredRead s t r = true then
    [{ (default : Effect) with
      kind := EffectReadMergeState, read := { repo := s.pullRequest.repo, number := s.pullRequest.number } }]
  else []

/-- LEGION's progress decision of 2026-12-17 23:07Z (INFRA-3570): the round a review round that answers nothing opens
(`openRound`), where `T` stands at its review, runs, waits for nothing and is owed to no one once rule 17 closed the
run's waits: the reviewer's claim, `T`'s task, place and entry, and the words to the reviewer; none otherwise. -/
def roundOf (s : State) (t : Core.Time) (r : Report) : List Effect :=
  if Case.stands s r = Reviewing ∧ (Case.task s r).state = TaskRunning ∧ (Case.task s r).wait = "" ∧
      (owedLeft s r).all (fun o => o.task != (Case.task s r).id) = true then
    [roundEffect (Case.task s r) (worked s t r)]
  else []

/-- The retro-held notice of the hold `hold` on `T`'s retro. -/
def retroHeldOf (s : State) (T : Task) (hold : RetroHold) : Effect :=
  noticeOf { (default : Notice) with
    to := s.owner, kind := NoticeRetroHeld, task := T.id, place := T.«at», role := Implementer, phase := Retro,
    why := retroHeldWords s.issue hold }

/-- A row's key: its task, place and role. -/
def keyOf (row : Row) : String × Int64 × String := (row.task, row.place, row.role)

/-- The step once rule 17 took a current report on a plan that does not attest: the key applied, the rows written,
`movedAt` the time, the run's owed tasks closed. -/
def taken0 (s : State) (t : Core.Time) (r : Report) : Stepping :=
  { s := { s with
      applied := putApplied s.applied { key := r.key, report := r.body }, rows := takenRows s t r, movedAt := t,
      owed := owedLeft s r, lastEffect := lastAfter s.lastEffect (s.owed.filter (runMatch s r)) },
    effects := closes s r, «at» := t }

/-- The work after the entry holds: the owner's acceptance, a busy agent's held start, or the ready entry. -/
def enterRest (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Stepping := Id.run do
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
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason } st.«at»
    return tellEnded st ended
  return enterReady st t step claim movedBack carried reason ended false default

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

/-- A retro, or a merge in a line with no retro, is where a retro hold applies.
A merge-only line also clears a finished hold: see `merge_entry_clears_retro_hold`. -/
def HoldPoint (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Retro ∨
    ((stepAt t t.«at»).1.phase = Merging ∧ ∀ line ∈ t.line, line.phase ≠ Retro)

instance (t : Task) : Decidable (HoldPoint t) := by unfold HoldPoint; infer_instance

theorem heldBefore_iff_holdPoint (t : Task) : (heldBefore t).2 = true ↔ HoldPoint t := by sorry

/--
An entry (doc.go "To enter a place", and "A move holds the start"): from the stepping `B`, `T'` is put at index `i`
and its place `T'.at` entered, moved back or not, carrying `c`, with `reason`, and the step left is told by the
notice `ended` when that has a kind. `suffix` is the effects that follow the entry. Where no hold applies, the start
works on `waiting`: `T'` with its retro hold's told record reset where a retro hold could apply.

Each case states the whole output (`EntryOutput`): every field of the state not named is `B`'s, the effects are
numbered from `B`'s last effect id one after another (doc.go:16-18), and the running agents are `B`'s with `T'`'s
occupant left (`leftAgents`, doc.go:114-118 and 397), then, at a ready entry, its step's agent put in
(`startedAgents`), or, held at its retro, the agent of its last implementing step (`heldRetroAgents`). The children's
keys are each open child's, once (`childKeys`).
-/
def Entry (B : Stepping) (i : Nat) (T' : Task) (movedBack : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (suffix : List Effect) (s' : State) (effs : List Effect) : Prop :=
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
  let take := step.phase == Merging && takesMergeAtMove working waiting
  let mergedBase := step.phase == Merging && working.pullRequest.state == PullRequestMerged &&
    working.pullRequest.mergedIntoIssueBase
  let closeHolds := step.phase == Merging && working.pullRequest.state == PullRequestMerged &&
    !working.pullRequest.mergedIntoIssueBase
  let left := leftAgents B.s T'.id
  let toldLast := afterTold ended B.s.lastEffect
  (hold.2 = true →
    let held := { T' with
      state := TaskHeldForChildren,
      retroHeldTold := if fresh = true then sortStrings (T'.retroHeldTold ++ [hold.1.code]) else T'.retroHeldTold }
    EntryOutput { B.s with tasks := B.s.tasks.set i held } (if fresh = true then toldLast + 1 else toldLast)
      (heldRetroAgents { B.s with tasks := B.s.tasks.set i held, runningAgents := left } held)
      (B.effects ++ toldAt ended (B.s.lastEffect + 1) ++
        (if fresh = true then [{ retroHeldOf B.s T' hold.1 with id := toldLast + 1 }] else [])) suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = true →
    let held := { T' with state := TaskAwaitingChildren }
    let cause := heldCause «from» ended.role movedBack
    EntryOutput { B.s with
        tasks := B.s.tasks.set i held,
        childrenWait :=
          { owner := T'.id, start := step.phase, reason := childrenWaitReason B.s.issue cause B.s.openChildren,
            since := B.«at», children := childKeys B.s.openChildren },
        childrenWaitedAt := B.«at», runs := B.s.runs.map ({ · with beforeWait := true }) }
      (B.s.lastEffect + 1 + 1) left
      (B.effects ++
      [{ (default : Effect) with
          id := B.s.lastEffect + 1, kind := EffectAwaitChildren
          owe := { (default : Owe) with
            claim := claimOf B.s held n, role := step.role, task := T'.id, place := n, phase := step.phase, movedBack,
            report := c } },
        { noticeOf { (default : Notice) with
          to := B.s.owner, kind := NoticeAwaitingChildren, task := T'.id, place := n, role := Architect,
          phase := «from», summary := c.summary, verdict := c.verdict,
          why := awaitingChildrenWords B.s.issue held cause B.s.openChildren } with id := B.s.lastEffect + 1 + 1 }])
      suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase = Accepting →
    EntryOutput { B.s with
        tasks := B.s.tasks.set i T',
        runs := putRun B.s.runs { (default : Run) with task := T'.id, place := n, role := step.role,
                                                         claim := claimOf B.s T' n } }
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
        claim, role := step.role, task := T'.id, place := n, phase := step.phase, movedBack, report := c, reason } }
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
              reason }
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
          merge := { repo := B.s.pullRequest.repo, number := B.s.pullRequest.number } }]) suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase ≠ Accepting → ¬ busy → take = false →
      mergedBase = true →
    EntryOutput { B.s with
      tasks := B.s.tasks.set i waiting, rows, owed, agentWaiters := B.s.agentWaiters.filter (·.task != T'.id) }
      (afterTold ended readyLast) left
      (B.effects ++ readyStarts ++ readyMoots ++ toldAt ended (readyLast + 1)) suffix s' effs) ∧
  (hold.2 = false → childrenHold B T' «from» = false → step.phase ≠ Accepting → ¬ busy → take = false →
      mergedBase = false →
    let entry := max (highestEntry B.s.runs step.role) (roleEntry B.s.entries step.role) + 1
    let owe : Owe := { (default : Owe) with
      claim, role := step.role, task := T'.id, place := n, phase := step.phase, entry, movedBack,
      report := c, reason }
    let close := if closeHolds then
      [{ (default : Effect) with
        id := afterTold ended (readyLast + 1 + 1) + 1, kind := EffectTellCloseHolds
        merge := { repo := B.s.pullRequest.repo, number := B.s.pullRequest.number } }] else []
    EntryOutput { B.s with
      tasks := B.s.tasks.set i waiting, rows
      runs := putRun B.s.runs { (default : Run) with
        task := T'.id, place := n, role := step.role, claim, entry, movedBack, given := true }
      linked := if step.role == Reviewer then withoutLinkedDecisions B.s.linked else B.s.linked
      owed := owed ++ [{ effect := readyLast + 1, claim, task := T'.id, place := n, role := step.role, entry }]
      agentWaiters := B.s.agentWaiters.filter (·.task != T'.id) }
      (if closeHolds = true then afterTold ended (readyLast + 1 + 1) + 1 else afterTold ended (readyLast + 1 + 1))
      (startedAgents { B.s with runningAgents := left } T' step claim)
      (B.effects ++ readyStarts ++ readyMoots ++ owedEffects working EffectOweTask (readyLast + 1) owe ++
        toldAt ended (readyLast + 1 + 1 + 1) ++ close) suffix s' effs)

/-- A move's entry from the stepping `B` the move starts at: `T` put as `T'` at its index, told the step's end,
followed by the effects `tail` after the run's end. -/
def EntersFrom (B : Stepping) (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) (T' : Task)
    (movedBack : Bool) (reason : String) (tail : List Effect) : Prop :=
  Entry B (Case.index s r) T' movedBack (carried s t r) reason (ended s t r) tail s' effs

/-- A move on from the stepping `B`, `T` the task with its wait left, its run ending as `w` says (doc.go "To move
on"): past the last place T is done (passed where the plan attests and T's line holds no merge), else it stands at
the next place, which is entered. -/
def MovesOnFrom (B : Stepping) (T : Task) (s : State) (t : Core.Time) (r : Report) (w : StepRecord) (s' : State)
    (effs : List Effect) : Prop :=
  let tail := endStepOf w :: rated s t r ++ readMerge s t r
  (T.«at» + 1 > Int64.ofNat T.line.length →
    s'.tasks = B.s.tasks.set (Case.index s r) { T with state := doneState B.s T } ∧ s'.runs = B.s.runs ∧
    s'.rows = B.s.rows ∧ s'.owed = B.s.owed ∧ Same effs (B.effects ++ [noticeOf (ended s t r)] ++ tail)) ∧
  (¬ T.«at» + 1 > Int64.ofNat T.line.length →
    EntersFrom B s t r s' effs { T with «at» := T.«at» + 1 } false "" tail)

/-- The move of a valid passing report from the stepping `B`, its run ending passed. -/
def AdvancesFrom (B : Stepping) (T : Task) (s : State) (t : Core.Time) (r : Report) (s' : State)
    (effs : List Effect) : Prop :=
  MovesOnFrom B T s t r { worked s t r with result := ResultPassed } s' effs

/-- The move puts `T` as `T'` at its place and enters it, from the step rule 17 took. -/
def Enters (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) (T' : Task) (movedBack : Bool)
    (reason : String) (tail : List Effect) : Prop :=
  EntersFrom (taken0 s t r) s t r s' effs T' movedBack reason tail

/-- Clause 7's outcome: the move on of a valid passing report, from the step rule 17 took, `T` with its wait left. -/
def Advances (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  AdvancesFrom (taken0 s t r) { Case.task s r with wait := "" } s t r s' effs

/-- The review round of the reviewer's completion `r` (doc.go "The review round"), on the row it completes. -/
def round (s : State) (t : Core.Time) (r : Report) : Round := reviewRound s (Case.task s r) (completedRow s t r) t

/-- A fail's `returnTo`: the report's, or 0 for a review round, whose rejection names no step. -/
def failRt (s : State) (r : Report) : Int64 := if Case.stands s r = Reviewing then 0 else r.returnTo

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
  let take := step.phase == Merging && takesMergeAtMove B.s waiting
  let mergedBase := step.phase == Merging && B.s.pullRequest.state == PullRequestMerged &&
    B.s.pullRequest.mergedIntoIssueBase
  let closeHolds := step.phase == Merging && B.s.pullRequest.state == PullRequestMerged &&
    !B.s.pullRequest.mergedIntoIssueBase
  (hold.2 = true →
    StartOutput { B.s with
        tasks := B.s.tasks.set ti { T₀ with
          state := TaskHeldForChildren,
          retroHeldTold := if fresh = true then sortStrings (T₀.retroHeldTold ++ [hold.1.code]) else T₀.retroHeldTold },
        agentWaiters := waiters, runningAgents := heldRetroAgents B.s T }
      B.effects
      ([closed] ++ (if fresh = true then [{ retroHeldOf B.s T₀ hold.1 with id := B.s.lastEffect + 1 + 1 }] else []))
      s' effs) ∧
  (hold.2 = false → take = true →
    let entry := entryRun B.s.runs T.id T.«at» step.role
    StartOutput { B.s with
        tasks := B.s.tasks.set ti { waiting with state := TaskVerifying }, agentWaiters := waiters, rows, owed,
        mergerOwed := entry.2 && entry.1.given }
      B.effects
      ([closed] ++ moots ++
        [{ (default : Effect) with
          id := last + 1, kind := EffectTakeMerge
          step := { (default : StepRecord) with task := T.id, place := T.«at», role := step.role, claim := w.claim }
          merge := { repo := B.s.pullRequest.repo, number := B.s.pullRequest.number } }]) s' effs) ∧
  (hold.2 = false → take = false → mergedBase = true →
    StartOutput { B.s with tasks := B.s.tasks.set ti waiting, agentWaiters := waiters, rows, owed }
      B.effects ([closed] ++ moots) s' effs) ∧
  (hold.2 = false → take = false → mergedBase = false →
    let entry := max (highestEntry B.s.runs step.role) (roleEntry B.s.entries step.role) + 1
    let owe : Owe := { (default : Owe) with
      claim := w.claim, role := step.role, task := T.id, place := T.«at», phase := step.phase, entry,
      movedBack := w.start.movedBack, report := w.start.report, reason := w.start.reason, failed := w.start.failed,
      fromAgentWait := true }
    let tellClose := if closeHolds then
      [{ (default : Effect) with
        id := last + 1 + 1 + 1, kind := EffectTellCloseHolds
        merge := { repo := B.s.pullRequest.repo, number := B.s.pullRequest.number } }] else []
    StartOutput { B.s with
        tasks := B.s.tasks.set ti waiting, agentWaiters := waiters, rows
        runs := putRun B.s.runs { (default : Run) with
          task := T.id, place := T.«at», role := step.role, claim := w.claim, entry, movedBack := w.start.movedBack,
          given := true }
        linked := if step.role == Reviewer then withoutLinkedDecisions B.s.linked else B.s.linked
        owed := owed ++ [{ effect := last + 1, claim := w.claim, task := T.id, place := T.«at», role := step.role, entry }]
        runningAgents := startedAgents B.s T step w.claim }
      B.effects ([closed] ++ moots ++ owedEffects B.s EffectOweTask (last + 1) owe ++ tellClose) s' effs)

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

/-- Clause 8's outcome: the return of a valid failed report (doc.go "To return"): `T`, its wait cleared, returns to
its place (`target`), its pass count raised, and the place entered moved back. -/
def Returns (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  let T := Case.task s r
  let n := target s r
  let tail := endStepOf { worked s t r with result := ResultFailed, returnedTo := n } :: rated s t r ++ readMerge s t r
  Enters s t r s' effs { T with wait := "", «at» := n, pass := T.pass + 1 } true (returnReason s t r) tail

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
  Case.stands s r = Implementing ∧ appliesImplementation s.pullRequest = true ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).1 = .roundApproved

/-- Clause 8: the report fails its phase. A review round rejected for a task whose own pull request merged to main is
no fail: no step changes such a task except to close it (LEGION 2026-12-17 22:52Z, INFRA-3570; `MergedRejected`). -/
def Failed : Prop :=
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictFail ∨
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (Case.task s r) = false

/-- LEGION's rule of 2026-12-17 22:52Z and its decision (iii) of 22:48Z: the review round of a task whose own pull
request merged to main is rejected (a linked pull request's request for changes, the own one's being refused before):
nothing returns, and the reviewer is told once. -/
def MergedRejected : Prop :=
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (Case.task s r) = true

/-- Group 4, rule 3: a merger's completion that serves no run repeats one its receipt says was taken. -/
def RepeatsReceipt : Prop :=
  r.role = Merger ∧ standing (s.tasks.getD (taskIndex s.tasks r.task).1 default) = Verifying ∧
  (newestReceipt s.receipts r.claim r.commit).generation ≠ 0 ∧
  (newestReceipt s.receipts r.claim r.commit).generation = s.generation

/-- Group 1, rule 14a: rules 9a and 10 to 13 pass a current report, and the merge forward's fence refuses it. -/
def Fenced : Prop :=
  Judged s r ∧ Current s r ∧ ¬ JoinWaiting s r ∧ s.lingers = false ∧ ¬ ReturnRefused s r ∧ ForwardFenced s r

/-- Group 1, rule 14c: rules 9a and 10 to 14a pass, and the inputs the step attests refuse the report. -/
def AttestRefused : Prop :=
  Judged s r ∧ (Current s r ∨ Left s r) ∧ ¬ JoinWaiting s r ∧ s.lingers = false ∧ ¬ ReturnRefused s r ∧
    ¬ ForwardFenced s r ∧ AttestationRefused s r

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

/-- Nothing moves: every task, run and owed task as rule 17 left them, and `notices` after the closes; the state is
rule 17's taken state. -/
def Stays (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) (notices : List Effect) : Prop :=
  s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.rows = takenRows s t r ∧ s'.owed = owedLeft s r ∧
    Same effs (closes s r ++ notices ++ readMerge s t r) ∧ ∃ L, s' = TakenState s t r L

/-- Nothing moves but the reviewer's tell: every task, run and owed task as rule 17 left them, the reviewer's tell
after the closes (`ReviewerTells`), and the state rule 17's taken state but for its told records. -/
def StaysTold (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.rows = takenRows s t r ∧ s'.owed = owedLeft s r ∧
    (∃ l, Same effs (closes s r ++ l ++ roundOf s t r ++ readMerge s t r) ∧ ReviewerTells l) ∧
    ∃ L told, s' = { TakenState s t r L with told }

section Cases

variable (s : State) (t : Core.Time) (r : Report)

/-- Group 5: an implementer's completion the route read no pull request for, open at another head. -/
def HeldImplementation : Prop :=
  Case.stands s r = Implementing ∧ r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧
    s.pullRequest.head ≠ r.commit

/-- Group 2: the round of the reviewer's completion is stuck. -/
def Stuck : Prop :=
  Case.stands s r = Reviewing ∧ (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).1 = .roundStuck

/-- A valid report that moves no task: none of the above. -/
def Still : Prop :=
  ¬ Passing s t r ∧ ¬ Failed s t r ∧ ¬ HeldImplementation s r ∧ ¬ Stuck s t r ∧ ¬ MergedRejected s t r

instance : Decidable (HeldImplementation s r) := by unfold HeldImplementation; infer_instance
instance : Decidable (Stuck s t r) := by unfold Stuck; infer_instance
instance : Decidable (Still s t r) := by unfold Still; infer_instance

end Cases

/-- The pull-request-missing notice a held implementation tells the owner. -/
def missingNotice (s : State) (r : Report) : Effect :=
  noticeOf { (default : Notice) with
    to := s.owner, kind := NoticePullRequestMissing, task := (Case.task s r).id, place := (Case.task s r).«at»,
    why := pullRequestAtAnotherHeadWords s.issue r.commit s.pullRequest s.implementer }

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

theorem step_report (s : State) (t : Core.Time) (r : Report) : step s (NewReport t r) = report s t r := by sorry

theorem refused_refuse (s : State) (t : Core.Time) (status : Int64) (code words : String) :
    Refused s status code (refuse { s, effects := [], «at» := t } status code words) := by sorry

theorem refused_spent (s : State) (t : Core.Time) (r : Report) (code words : String) :
    RefusedSpent s r code (refuseSpent { s, effects := [], «at» := t } r code words) := by sorry

theorem clause0 {s : State} {t : Core.Time} {r : Report} (h : InvalidReturnTo r) :
    Refused s 400 "INVALID_RETURN_TO" (report s t r) := by sorry

theorem recoversByReceipt_iff {s : State} {r : Report} (h : NoRun s r) :
    recoversByReceipt s r = true ↔ RepeatsReceipt s r := by sorry

theorem clause3_repeats {s : State} {t : Core.Time} {r : Report} (h : NoRun s r) (hr : RepeatsReceipt s r) :
    report s t r = (s, []) := by sorry

theorem clause3_noRun {s : State} {t : Core.Time} {r : Report} (h : NoRun s r) (hr : ¬ RepeatsReceipt s r) :
    Refused s 409 "HANDOFF_NO_RUN" (report s t r) := by sorry

theorem clause3_stale {s : State} {t : Core.Time} {r : Report} (h : StaleAttempt s r) :
    RefusedSpent s r "HANDOFF_STALE_GENERATION" (report s t r) := by sorry

theorem clause4 {s : State} {t : Core.Time} {r : Report} (h : AnotherAuthor s r) :
    Refused s 409 "HANDOFF_NOT_THE_STEPS_WORKER" (report s t r) := by sorry

theorem clause5a {s : State} {t : Core.Time} {r : Report} (h : StaleEntryAhead s r) :
    ∃ code, Refused s 409 code (report s t r) := by sorry

theorem clause5b {s : State} {t : Core.Time} {r : Report} (h : StaleEntryBehind s r) :
    BehindOutcome s r (report s t r) := by sorry

theorem clause_fenced {s : State} {t : Core.Time} {r : Report} (h : Fenced s r) :
    RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" (report s t r) := by sorry

theorem clause_attestRefused {s : State} {t : Core.Time} {r : Report} (h : AttestRefused s r) :
    Refused s 409 (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r)).2.1 (report s t r) := by sorry

/-- Clause 6 (clause 10 of the statement): an invalid report gets the refusal the first rule that answers it names.
A headless pass is outside these refusal cases; its stall is `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem clause6 {s : State} {t : Core.Time} {r : Report} (h : Invalid s r) : InvalidOutcome s r (report s t r) := by sorry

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

/-- read_merge_state where a technical read is owed (rule 17). -/
def readStep (s : State) (t : Core.Time) (r : Report) (st : Stepping) : Stepping :=
  if deferredRead s t r = true then
    (emit st { (default : Effect) with
      kind := EffectReadMergeState, read := { repo := s.pullRequest.repo, number := s.pullRequest.number } }).2
  else st

/-- The taken step, current at a step, once its row keeps the head the report read (rule 17). -/
def stepTaken (s : State) (t : Core.Time) (r : Report) : Stepping :=
  let st := takenSt s t r
  let row := reviewedHead s (completedRow s t r) (Case.entry s r) r
  if (Case.stands s r == StepPhase) = true then { st with s.rows := putRow st.s.rows row } else st

section
variable {s : State} {t : Core.Time} {r : Report}

theorem afterTaken_planning (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn (takenSt s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := by sorry

theorem afterTaken_implementing (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : (Case.stands s r == Implementing) = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (if (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) = true then
        tellPullRequestAtAnotherHead (takenSt s t r) (Case.task s r) r.commit s.pullRequest
      else if appliesImplementation s.pullRequest = true then
        moveOn (takenSt s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r)
      else takenSt s t r)) := by sorry

theorem afterTaken_testing (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : (Case.stands s r == Implementing) = false)
    (ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (if (r.verdict == VerdictPass) = true then
        moveOn (stepTaken s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r)
      else if (r.verdict == VerdictFail) = true then
        returnWork (stepTaken s t r) (Case.index s r) r.returnTo (carried s t r) "" (ended s t r) (worked s t r)
      else stepTaken s t r)) := by sorry

theorem afterTaken_reviewing (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : (Case.stands s r == Implementing) = false)
    (ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = false)
    (hv : (Case.stands s r == Reviewing) = true) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (settleRound (takenSt s t r) (Case.index s r) (completedRow s t r)
        (reviewRound s (Case.task s r) (Case.row s r) t) t (carried s t r) (ended s t r) (worked s t r))) := by sorry

end



/-! ## Lists -/

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  := by sorry

theorem taskIndex_loop_proof (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  := by sorry

theorem taskIndex_eq_proof (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by sorry

theorem taskIndex_found_proof {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by sorry

theorem taskIndex_map {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by sorry

theorem map_id_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id) :
    (l.set i x).map (·.id) = l.map (·.id) := by sorry

/-! ## The busy test reads no running agent of the task it tests -/

theorem forIn_found {α : Type} (c : α → Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option Bool), ()) fun a _ =>
      if c a = true then pure (ForInStep.done (some true, ())) else pure (ForInStep.yield (none, ()))) =
      if l.any c = true then (some true, ()) else (none, ())
  := by sorry

theorem agentBusy_runningAgents (s : State) (t : Task) (step : LineStep) (claim : String) (l : List AgentOccupant)
    (hl : ∀ c : AgentOccupant → Bool, (∀ a, a.task = t.id → c a = false) → l.any c = s.runningAgents.any c) :
    agentBusy { s with runningAgents := l } t step claim = agentBusy s t step claim := by sorry

theorem forgetRunningAgent_any (q : Stepping) (task : String) (c : AgentOccupant → Bool)
    (hc : ∀ a, a.task = task → c a = false) :
    (forgetRunningAgent q task).s.runningAgents.any c = q.s.runningAgents.any c := by sorry

/-- `enter` forgets `t`'s running agent before it asks whether `t`'s agent is busy, and the answer is the same. -/
theorem agentBusy_forgetRunningAgent (q : Stepping) (t : Task) (tasks : List Task) (step : LineStep) (claim : String) :
    agentBusy { (forgetRunningAgent q t.id).s with tasks } t step claim = agentBusy { q.s with tasks } t step claim := by sorry

/-! ## Moves on a plan that does not attest -/

theorem with_wait_self {T : Task} (h : T.wait = "") : { T with wait := "" } = T := by sorry

theorem passAttested_off {st : Stepping} {ti : Nat} (h : st.s.attests = false) :
    passAttested st ti =
      (false, { st with s.tasks := st.s.tasks.set ti { st.s.tasks.getD ti default with wait := "" } }) := by sorry

theorem getD_set_self_proof {α : Type} [Inhabited α] {l : List α} {i : Nat} {a : α} (h : i < l.length) :
    (l.set i a).getD i default = a := by sorry

/-- The run a move on ends: passed, unless the caller named its result. -/
def workedEnd (w : StepRecord) : StepRecord :=
  if (w.result == "") = true then { w with result := ResultPassed } else w

theorem workedEnd_failed (w : StepRecord) : workedEnd { w with result := ResultFailed } = { w with result := ResultFailed } := by sorry

theorem worked_result (s : State) (t : Core.Time) (r : Report) : (worked s t r).result = "" := by sorry

/-- The run a valid report's move on ends is passed: `worked` names no result. -/
theorem workedEnd_worked (s : State) (t : Core.Time) (r : Report) :
    workedEnd (worked s t r) = { worked s t r with result := ResultPassed } := by sorry

/-- A move on ends the task or enters the next step. -/
theorem moveOn_off {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : st.s.attests = false) (hi : ti < st.s.tasks.length) :
    let T := { st.s.tasks.getD ti default with wait := "" }
    let e : Effect := { (default : Effect) with kind := EffectEndStep, step := workedEnd w }
    moveOn st ti c n w =
      if T.«at» + 1 > Int64.ofNat T.line.length then
        (emit (tellEnded { forgetRunningAgent { st with s.tasks := st.s.tasks.set ti T } T.id with
          s.tasks := st.s.tasks.set ti { T with state := TaskDone } } n) e).2
      else
        let T' := { T with «at» := T.«at» + 1 }
        (emit (enter { st with s.tasks := st.s.tasks.set ti T' } T' false c "" n) e).2 := by sorry

theorem enter_eq (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    enter st t mb c reason n =
      let F := forgetRunningAgent st t.id
      let H := (holdsStart F t mb c n).2
      if (holdsStart F t mb c n).1 = true then rememberHeldRetroAgent H t.id
      else enterRest H (H.s.tasks.getD (taskIndex H.s.tasks t.id).1 default) mb c reason n := by sorry

theorem holdsStart_retro {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti) (hr : (retroHoldOf st.s t).2 = true) :
    holdsStart st t mb c n = (true, holdRetro st ti t (retroHoldOf st.s t).1 n) := by sorry

theorem holdsStart_children {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti) (hr : (retroHoldOf st.s t).2 = false)
    (hc : childrenHold st t n.phase = true) :
    holdsStart st t mb c n = (true, awaitChildren st ti t mb c n) := by sorry

theorem holdsStart_none {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti) (hr : (retroHoldOf st.s t).2 = false)
    (hc : childrenHold st t n.phase = false) :
    holdsStart st t mb c n =
      (false, if ((heldBefore t).2 && t.retroHeldTold != []) = true then
        { st with s.tasks := st.s.tasks.set ti { t with retroHeldTold := [] } } else st) := by sorry

theorem tellEnded_eq (st : Stepping) {n : Notice} (hk : n.kind ≠ "") :
    tellEnded st n = (emit st (noticeOf n)).2 := by sorry

theorem tellEnded_spec (st : Stepping) (n : Notice) :
    tellEnded st n =
      { st with s.lastEffect := afterTold n st.s.lastEffect, effects := st.effects ++ toldAt n (st.s.lastEffect + 1) } := by sorry

theorem enterRest_accepting (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (ha : ((stepAt t t.«at»).1.phase == Accepting) = true) :
    enterRest st t mb c reason n =
      tellEnded { st with s.runs := putRun st.s.runs { (default : Run) with
        task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := claimOf st.s t t.«at» } } n := by sorry

/-- A busy agent: the entered row written and the old entry withdrawn, then the start held for the agent. -/
theorem enterRest_busy (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (ha : ((stepAt t t.«at»).1.phase == Accepting) = false)
    (hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at») = true) :
    let step := (stepAt t t.«at»).1
    let er := enteredRow st.s t step
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterRest st t mb c reason n =
      tellEnded (waitAgent
        { s := { st.s with
            rows := if er.2 = true then putRow st.s.rows er.1 else st.s.rows,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } t step
        { (default : Owe) with claim := claimOf st.s t t.«at», movedBack := mb, report := c, reason } st.«at») n := by sorry

/-- A free agent: the ready entry. -/
theorem enterRest_ready (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (ha : ((stepAt t t.«at»).1.phase == Accepting) = false)
    (hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at») = false) :
    enterRest st t mb c reason n =
      enterReady st t (stepAt t t.«at»).1 (claimOf st.s t t.«at») mb c reason n false default := by sorry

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
                movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed }
              agentWait := { generation := q.s.generation, since, agent := a.planned, claimAgent := a.claim } },
           { (default : Effect) with
              id := L + 1 + 1, kind := EffectOpen
              «open» := { kind := "start", subject := agentWaitSubject q.s.issue w, episode := L + 1,
                          owner := q.s.owner, workLimit := Core.StartBound, «until» := 0 } }],
        «at» := q.«at» } := by sorry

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
          movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed } }
      fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) := by sorry

/-- `rememberRunningAgent` changes only the running agents, named by the call itself, so the equation rewrites. -/
theorem rememberRunningAgent_spec (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    rememberRunningAgent q t step claim =
      { q with s.runningAgents := (rememberRunningAgent q t step claim).s.runningAgents } := by sorry

/-- `forgetRunningAgent` changes only the running agents, named by the call itself, so the equation rewrites. -/
theorem forgetRunningAgent_spec (q : Stepping) (task : String) :
    forgetRunningAgent q task = { q with s.runningAgents := (forgetRunningAgent q task).s.runningAgents } := by sorry

theorem mootOwed_pr (st : Stepping) (m : Owed → Bool) (w : Core.Withdrawal) :
    (mootOwed st m w).s.pullRequest = st.s.pullRequest := by sorry

theorem takesMergeAtMove_mootOwed (st : Stepping) (m : Owed → Bool) (w : Core.Withdrawal) (t : Task) :
    takesMergeAtMove (mootOwed st m w).s t = takesMergeAtMove st.s t := by sorry

theorem takesMergeAtMove_rows (s : State) (rows : List Row) (t : Task) :
    takesMergeAtMove { s with rows } t = takesMergeAtMove s t := by sorry

theorem tellEnded_pr (st : Stepping) (n : Notice) : (tellEnded st n).s.pullRequest = st.s.pullRequest := by sorry

theorem takeMerge_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    takeMerge st t step claim n =
      (emit (tellEnded { st with
          s.mergerOwed := (entryRun st.s.runs t.id t.«at» step.role).2 &&
            (entryRun st.s.runs t.id t.«at» step.role).1.given,
          s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying } } n)
        { (default : Effect) with
          kind := EffectTakeMerge
          step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role, claim }
          merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2 := by sorry

theorem rememberRunningAgent_pr (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q t step claim).s.pullRequest = q.s.pullRequest := by sorry

theorem enteredRow_mootAgentTask (st : Stepping) (t : Task) (step : LineStep) (by_ : Core.Withdrawal) :
    enteredRow (mootAgentTask st t.id by_).s t step = enteredRow st.s t step := by sorry

theorem takesMergeAtMove_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) (t : Task) :
    takesMergeAtMove (mootAgentTask st task by_).s t = takesMergeAtMove st.s t := by sorry

theorem mootAgentTask_pr (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.pullRequest = st.s.pullRequest := by sorry

/-- A ready entry at a merge the issue may take: the task's held starts and old entry withdrawn, then the merge
taken. -/
theorem enterReady_take (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (ht : (step.phase == Merging && takesMergeAtMove st.s t) = true) :
    let ms := startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters
    let L0 := st.s.lastEffect + Int64.ofNat ms.length
    let er := enteredRow st.s t step
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n false default =
      takeMerge
        { s := { st.s with
            agentWaiters := st.s.agentWaiters.filter (·.task != t.id),
            rows := if er.2 = true then putRow st.s.rows er.1 else st.s.rows,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter L0 (st.s.owed.filter m) },
          effects := st.effects ++ ms ++ emitted (mootOf st.s.issue Core.EntrySuperseded) L0 (st.s.owed.filter m),
          «at» := st.«at» } t step claim n := by sorry

/-- A ready entry at a merge already in the issue's base: the task's held starts and old entry withdrawn, the phase
told. -/
theorem enterReady_mergedBase (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (ht : (step.phase == Merging && takesMergeAtMove st.s t) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = true) :
    let ms := startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters
    let L0 := st.s.lastEffect + Int64.ofNat ms.length
    let er := enteredRow st.s t step
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n false default =
      tellEnded
        { s := { st.s with
            agentWaiters := st.s.agentWaiters.filter (·.task != t.id),
            rows := if er.2 = true then putRow st.s.rows er.1 else st.s.rows,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter L0 (st.s.owed.filter m) },
          effects := st.effects ++ ms ++ emitted (mootOf st.s.issue Core.EntrySuperseded) L0 (st.s.owed.filter m),
          «at» := st.«at» } n := by sorry

/-- A ready entry at any other step: the task's held starts and old entry withdrawn and the new one owed, and where
the issue's pull request merged outside its base, the close's hold told. -/
theorem enterReady_owe (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (ht : (step.phase == Merging && takesMergeAtMove st.s t) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = false) :
    let ms := startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters
    let L0 := st.s.lastEffect + Int64.ofNat ms.length
    let er := enteredRow st.s t step
    let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    let L := lastAfter L0 (st.s.owed.filter m)
    let o : Owe := { (default : Owe) with
      claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
      report := c, reason }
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
    enterReady st t step claim mb c reason n false default =
      if (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
          !st.s.pullRequest.mergedIntoIssueBase) = true then
        (emit f { (default : Effect) with
          kind := EffectTellCloseHolds
          merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2
      else f := by sorry

/-- A held start's ready entry at a merge the issue may take: the reviewer's decision no person made cleared, the old
entry withdrawn, then the merge taken. -/
theorem enterReady_agent_take (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (failed : FailedInput) (ht : (step.phase == Merging && takesMergeAtMove st.s t) = true) :
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n true failed =
      takeMerge
        { s := { st.s with
            rows := agentRows st.s.rows t step,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } t step claim n := by sorry

/-- A held start's ready entry at a merge already in the issue's base: the reviewer's decision no person made
cleared, the old entry withdrawn, the phase told. -/
theorem enterReady_agent_mergedBase (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (n : Notice) (failed : FailedInput)
    (ht : (step.phase == Merging && takesMergeAtMove st.s t) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = true) :
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    enterReady st t step claim mb c reason n true failed =
      tellEnded
        { s := { st.s with
            rows := agentRows st.s.rows t step,
            owed := st.s.owed.filter (fun o => !m o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } n := by sorry

/-- A held start's ready entry at any other step: the reviewer's decision no person made cleared, the old entry
withdrawn and the task owed from the wait, and where the issue's pull request merged outside its base, the close's
hold told. -/
theorem enterReady_agent_owe (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (failed : FailedInput)
    (ht : (step.phase == Merging && takesMergeAtMove st.s t) = false)
    (hmb : (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
      st.s.pullRequest.mergedIntoIssueBase) = false) :
    let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
    let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == step.role
    let L := lastAfter st.s.lastEffect (st.s.owed.filter m)
    let o : Owe := { (default : Owe) with
      claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
      report := c, reason, failed, fromAgentWait := true }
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
    enterReady st t step claim mb c reason n true failed =
      if (step.phase == Merging && st.s.pullRequest.state == PullRequestMerged &&
          !st.s.pullRequest.mergedIntoIssueBase) = true then
        (emit f { (default : Effect) with
          kind := EffectTellCloseHolds
          merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2
      else f := by sorry

theorem holdRetro_eq (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    let fresh := !t.retroHeldTold.contains hold.code
    let t' := { t with
      state := TaskHeldForChildren,
      retroHeldTold := if fresh = true then sortStrings (t.retroHeldTold ++ [hold.code]) else t.retroHeldTold }
    let st1 := tellEnded { st with s.tasks := st.s.tasks.set ti t' } n
    holdRetro st ti t hold n =
      if fresh = true then (emit st1 (retroHeldOf st.s t' hold)).2 else st1 := by sorry

theorem runs_beforeWait (runs : List Run) :
    (if runs.any (fun run => !run.beforeWait) = true then runs.map ({ · with beforeWait := true }) else runs) =
      runs.map ({ · with beforeWait := true }) := by sorry

theorem awaitChildren_eq (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    let held := { t with state := TaskAwaitingChildren }
    let step := (stepAt t t.«at»).1
    let cause := heldCause n.phase n.role mb
    ∃ cs, awaitChildren st ti t mb c n =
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
                phase := step.phase, movedBack := mb, report := c } },
            { noticeOf { (default : Notice) with
                to := st.s.owner, kind := NoticeAwaitingChildren, task := t.id, place := t.«at», role := Architect,
                phase := n.phase, summary := c.summary, verdict := c.verdict,
                why := awaitingChildrenWords st.s.issue held cause st.s.openChildren } with
              id := st.s.lastEffect + 1 + 1 }],
        «at» := st.«at» } := by sorry

/-! ## An entry keeps the event's time -/

theorem forgetRunningAgent_at (q : Stepping) (task : String) : (forgetRunningAgent q task).«at» = q.«at» := by sorry

theorem rememberRunningAgent_at (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q t step claim).«at» = q.«at» := by sorry

theorem rememberHeldRetroAgent_at (q : Stepping) (task : String) : (rememberHeldRetroAgent q task).«at» = q.«at» := by sorry

theorem holdsStart_at (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.«at» = st.«at» := by sorry

theorem enterReady_at (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) : (enterReady st t step claim mb c reason n false default).«at» = st.«at» := by sorry

theorem enterRest_at (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enterRest st t mb c reason n).«at» = st.«at» := by sorry

theorem enter_at (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enter st t mb c reason n).«at» = st.«at» := by sorry

/-- Go's `for e in es do st = emit(st, e)`. -/
def emitAll (st : Stepping) (es : List Effect) : Stepping := es.foldl (fun st e => (emit st e).2) st

theorem forIn_emit (st : Stepping) (es : List Effect) :
    (forIn es st fun e r => (pure (ForInStep.yield (emit r e).2) : Id (ForInStep Stepping))) = emitAll st es := by sorry

theorem emitAll_eq (st : Stepping) (es : List Effect) :
    (∃ L, (emitAll st es).s = { st.s with lastEffect := L }) ∧
    (emitAll st es).effects.map unId = st.effects.map unId ++ es.map unId ∧ (emitAll st es).«at» = st.«at» := by sorry

theorem returnAttested_off {st : Stepping} {ti : Nat} {c : Handoff} (h : st.s.attests = false) :
    returnAttested st ti c = (false, st) := by sorry

theorem returnTarget_wait (t : Task) (w : String) : returnTarget { t with wait := w } = returnTarget t := by sorry

theorem stepAt_wait (t : Task) (w : String) (p : Int64) : stepAt { t with wait := w } p = stepAt t p := by sorry

theorem failedInputs_nil {s : State} {t : Task} {p e : Int64} (h : attestedInputs s t p = []) :
    failedInputs s t p e = [] := by sorry

theorem returnPlace_eq (t : Task) (rt : Int64) : returnPlace t rt = targetOf t rt := by sorry

/-- A fail whose inputs return nothing returns the task, its wait cleared, to its place (doc.go "To return"). -/
theorem returnWork_back {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : returnAttested st ti c = (false, st))
    (h0 : targetOf (st.s.tasks.getD ti default) rt ≠ 0) :
    let T := st.s.tasks.getD ti default
    let n' := targetOf T rt
    let T₂ := { T with wait := "", «at» := n', pass := T.pass + 1 }
    returnWork st ti rt c reason n w =
      (emit (enter { st with s.tasks := st.s.tasks.set ti T₂ } T₂ true c reason n)
        (endStepOf { w with result := ResultFailed, returnedTo := n' })).2 := by sorry

theorem attestedInputs_off {s : State} (h : s.attests = false) (t : Task) (p : Int64) : attestedInputs s t p = [] := by sorry

theorem approveAttestation_off {st : Stepping} {t : Task} {row : Row} (h : st.s.attests = false) :
    approveAttestation st t row = (true, st) := by sorry

theorem rejectedAttestation_off {st : Stepping} {t : Task} {row : Row} (h : st.s.attests = false)
    (hm : onMain t = false) : rejectedAttestation st t row = (true, st) := by sorry

/-- On a plan that does not attest, the review round of a task whose own pull request merged to main returns nothing
(LEGION 2026-12-17 22:52Z). -/
theorem rejectedAttestation_merged {st : Stepping} {t : Task} {row : Row} (hm : onMain t = true) :
    rejectedAttestation st t row = (false, st) := by sorry

theorem settleRound_rejected {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : st.s.attests = false)
    (hm : onMain (st.s.tasks.getD ti default) = false)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row before at' c n w =
      returnWork st ti 0 c (reviewRound st.s (st.s.tasks.getD ti default) row at').body n w := by sorry

/-- The review round of a task whose own pull request merged to main, rejected, tells the reviewer what
`rejectionTell` says, moves nothing, and opens the round (LEGION 2026-12-17 22:48Z (iii), 22:52Z, 23:07Z). -/
theorem settleRound_mergedRejected {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (hm : onMain (st.s.tasks.getD ti default) = true)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row before at' c n w =
      openRound (tellRejection st (st.s.tasks.getD ti default) row
        (reviewRound st.s (st.s.tasks.getD ti default) row at').other) ti w := by sorry

theorem settleRound_approved {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : st.s.attests = false)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundApproved) :
    settleRound st ti row before at' c n w = moveOn st ti c n w := by sorry

section
variable {s : State} {t : Core.Time} {r : Report}

/-! ## A valid report on a plan that does not attest -/

theorem Valid.found (hv : Valid s r) :
    Case.index s r < s.tasks.length ∧ taskIndex s.tasks (Case.task s r).id = (Case.index s r, true) := by sorry

theorem taskIndex_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = taskIndex l x.id := by sorry

theorem takenSt_off (ha : s.attests = false) (hst : (Case.stands s r == StepPhase) = false) :
    takenSt s t r = taken0 s t r := by sorry

theorem stepTaken_off (ha : s.attests = false) (hc : Case.current s r = true) :
    stepTaken s t r = taken0 s t r := by sorry

theorem emit_unId (st : Stepping) (e : Effect) :
    (emit st e).2.effects.map unId = st.effects.map unId ++ [unId e] ∧
      (emit st e).2.s = { st.s with lastEffect := st.s.lastEffect + 1 } ∧ (emit st e).2.«at» = st.«at» := by sorry

/-- rate_retro and read_merge_state, after the move. -/
theorem tail_eq (st : Stepping) :
    (∃ L, (readStep s t r (rateStep s t r st)).s = { st.s with lastEffect := L }) ∧
    (readStep s t r (rateStep s t r st)).effects.map unId =
      st.effects.map unId ++ (rated s t r ++ readMerge s t r).map unId ∧
    (readStep s t r (rateStep s t r st)).«at» = st.«at» := by sorry

theorem settle_off {st : Stepping} (h : st.s.attests = false) : settleAttestations st = st := by sorry

theorem settleStep_off {st : Stepping} (h : st.s.attests = false) : report.settleStep st = (st.s, st.effects) := by sorry

end



section
variable {s : State} {t : Core.Time} {r : Report}

/-- A move's end: the run's end, rate_retro and read_merge_state, then the settle. -/
def finish (s : State) (t : Core.Time) (r : Report) (E : Stepping) (endE : Effect) : State × List Effect :=
  report.settleStep (readStep s t r (rateStep s t r (emit E endE).2))

theorem finish_eq (E : Stepping) (endE : Effect) (h : E.s.attests = false) :
    (∃ L, (finish s t r E endE).1 = { E.s with lastEffect := L }) ∧
    (finish s t r E endE).2.map unId =
      E.effects.map unId ++ [unId endE] ++ (rated s t r ++ readMerge s t r).map unId := by sorry

theorem emitAll_app (st : Stepping) (es : List Effect) :
    ∃ l, (emitAll st es).effects = st.effects ++ l ∧ l.map unId = es.map unId := by sorry

/-- The round `openRound` emits from `X` for the task at `ti`, the run `w`: one where the task runs, waits for nothing
and is owed to no one (`roundDue`), none otherwise. -/
def roundList (X : Stepping) (ti : Nat) (w : StepRecord) : List Effect :=
  if roundDue X ti = true then [roundEffect (X.s.tasks.getD ti default) w] else []

theorem openRound_emitAll (X : Stepping) (ti : Nat) (w : StepRecord) :
    openRound X ti w = emitAll X (roundList X ti w) := by sorry

/-- The round reads only the tasks and the owed tasks of the stepping. -/
theorem roundList_frame {X Y : Stepping} (ht : X.s.tasks = Y.s.tasks) (ho : X.s.owed = Y.s.owed) (ti : Nat)
    (w : StepRecord) : roundList X ti w = roundList Y ti w := by sorry

theorem roundOf_nil {s : State} {t : Core.Time} {r : Report} (h : Case.stands s r ≠ Reviewing) : roundOf s t r = [] := by sorry

/-- Where the stepping's tasks are the input's and its owed tasks rule 17's, the round `openRound` emits for the
report's task is `roundOf`'s. -/
theorem roundList_of_tasks {s : State} {t : Core.Time} {r : Report} {X : Stepping} (ht : X.s.tasks = s.tasks)
    (ho : X.s.owed = owedLeft s r) (hv : Case.stands s r = Reviewing) :
    roundList X (Case.index s r) (worked s t r) = roundOf s t r := by sorry

theorem tail_app (st : Stepping) :
    ∃ l, (readStep s t r (rateStep s t r st)).effects = st.effects ++ l ∧
      l.map unId = (rated s t r ++ readMerge s t r).map unId := by sorry

theorem finish_app (E : Stepping) (endE : Effect) (h : E.s.attests = false) :
    ∃ rest, (finish s t r E endE).2 = E.effects ++ rest ∧
      rest.map unId = [unId endE] ++ (rated s t r ++ readMerge s t r).map unId := by sorry

theorem ended_phase : (ended s t r).phase = Case.stands s r := by sorry

theorem ended_kind : (ended s t r).kind ≠ "" := by sorry

theorem childrenHold_set (st : Stepping) (T : Task) (p : Phase) (i : Nat) (x : Task) :
    childrenHold { st with s.tasks := st.s.tasks.set i x } T p = childrenHold st T p := by sorry

theorem reviewedHead_key (s : State) (row : Row) (entry : Run) (r : Report) :
    keyOf (reviewedHead s row entry r) = keyOf row := by sorry

theorem keyOf_bind {α : Type} (x : Id α) (f : α → Id (Row × Bool)) (k : String × Int64 × String)
    (h : ∀ a, keyOf (f a).run.1 = k) : keyOf (x >>= f).run.1 = k := by sorry

theorem enteredRow_key (s : State) (t : Task) (step : LineStep) :
    keyOf (enteredRow s t step).1 = (t.id, t.«at», step.role) := by sorry

end



section
variable {s : State} {t : Core.Time} {r : Report}

theorem heldRow_mem (hc : Case.current s r = true) :
    (if Case.stands s r = StepPhase then reviewedHead s (completedRow s t r) (Case.entry s r) r
     else completedRow s t r) ∈ takenRows s t r := by sorry

theorem finish_of {out : State × List Effect} {E : Stepping} {endE : Effect}
    (h : out = finish s t r E endE) (ha : E.s.attests = false) :
    (∃ L, out.1 = { E.s with lastEffect := L }) ∧
    ∃ rest, out.2 = E.effects ++ rest ∧
      rest.map unId = [unId endE] ++ (rated s t r ++ readMerge s t r).map unId := by sorry

/-- A move's end before the attestations settle: the run's end, rate_retro and read_merge_state. -/
def preSettle (s : State) (t : Core.Time) (r : Report) (E : Stepping) (endE : Effect) : Stepping :=
  readStep s t r (rateStep s t r (emit E endE).2)

/-- Effects emitted one after another are `stamped` from the counter. -/
theorem emitAll_stamped (st : Stepping) (es : List Effect) :
    emitAll st es =
      { st with s.lastEffect := stampedLast st.s.lastEffect es, effects := st.effects ++ stamped st.s.lastEffect es } := by sorry

/-- rate_retro and read_merge_state are `rated` and `readMerge` emitted. -/
theorem tail_emitAll (st : Stepping) :
    readStep s t r (rateStep s t r st) = emitAll st (rated s t r ++ readMerge s t r) := by sorry

/-- A move's end before the attestations settle is the run's end, rate_retro and read_merge_state emitted one after
another. -/
theorem preSettle_eq (E : Stepping) (endE : Effect) :
    preSettle s t r E endE = emitAll E (endE :: rated s t r ++ readMerge s t r) := by sorry

theorem pre_of {S E : Stepping} {endE : Effect} (h : S = preSettle s t r E endE) :
    (∃ L, S.s = { E.s with lastEffect := L }) ∧
    ∃ rest, S.effects = E.effects ++ rest ∧
      rest.map unId = [unId endE] ++ (rated s t r ++ readMerge s t r).map unId := by sorry

theorem settleStep_pre {S : Stepping} (h : S.s.attests = false) : report.settleStep S = (S.s, S.effects) := by sorry

theorem entryOutput_of_eq {E : Stepping} {next : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before : List Effect} (hs : E.s = { next with lastEffect := last, runningAgents := ra })
    (he : E.effects = before) : EntryOutput next last ra before [] E.s E.effects := by sorry

theorem same_told (n : Notice) (x : Core.EffectID) : (toldAt n x).map unId = (told n).map unId := by sorry

/-- An entry's output followed by `post`, emitted from its counter, is the output with `post` as its suffix. -/
theorem entryOutput_extend {next e : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before effE : List Effect} (post : List Effect) (h : EntryOutput next last ra before [] e effE) :
    EntryOutput next last ra before post { e with lastEffect := stampedLast e.lastEffect post }
      (effE ++ stamped e.lastEffect post) := by sorry

/-- An entry followed by `post`, emitted from its counter, is the same entry with `post` as its suffix. -/
theorem enters_extend {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {e : State} {effE : List Effect} (post : List Effect)
    (h : Entry B i T' mb c reason ended [] e effE) :
    Entry B i T' mb c reason ended post { e with lastEffect := stampedLast e.lastEffect post }
      (effE ++ stamped e.lastEffect post) := by sorry

/-- `forgetRunningAgent` changes only the running agents, to what `leftAgents` states. -/
theorem forgetRunningAgent_left (q : Stepping) (task : String) :
    forgetRunningAgent q task = { q with s.runningAgents := leftAgents q.s task } := by sorry

theorem childKeys_forIn (cs : List OpenChild) (acc : List String) :
    (forIn (m := Id) cs acc fun child r =>
      if (!r.contains child.key) = true then (pure (ForInStep.yield (r ++ [child.key])) : Id _)
      else pure (ForInStep.yield r)) =
      cs.foldl (fun acc c => if acc.contains c.key then acc else acc ++ [c.key]) acc := by sorry

/-- The wait on open children names the keys of the open children, each once (`childKeys`). -/
theorem awaitChildren_keys (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (awaitChildren st ti t mb c n).s.childrenWait.children = childKeys st.s.openChildren := by sorry

theorem startedAgents_id {s : State} {t u : Task} (step : LineStep) (claim : String) (h : t.id = u.id)
    (hp : t.«at» = u.«at») : startedAgents s t step claim = startedAgents s u step claim := by sorry

/-- `rememberHeldRetroAgent` of a task not held for its children leaves the stepping. -/
theorem rememberHeldRetroAgent_other (st : Stepping) (task : String)
    (h : (st.s.tasks.getD (taskIndex st.s.tasks task).1 default).state ≠ TaskHeldForChildren) :
    rememberHeldRetroAgent st task = st := by sorry

theorem taskIndex_found_of {l : List Task} {i : Nat} {id : String} (hi : i < l.length)
    (h : (l.getD i default).id = id) : (taskIndex l id).2 = true := by sorry

/-- `rememberRunningAgent` puts in the running agents `startedAgents` states. -/
theorem rememberRunningAgent_agents (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.runningAgents = startedAgents st.s t step claim := by sorry

/-- `rememberRunningAgent` changes only the running agents, to what `startedAgents` states. -/
theorem rememberRunningAgent_started (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    rememberRunningAgent q t step claim = { q with s.runningAgents := startedAgents q.s t step claim } := by sorry

/-- `rememberHeldRetroAgent` of a task held for its children, the first with its id, puts in the running agents
`heldRetroAgents` states. -/
theorem rememberHeldRetroAgent_agents (st : Stepping) (id : String) (t : Task)
    (hf : (taskIndex st.s.tasks id).2 = true) (ht : st.s.tasks.getD (taskIndex st.s.tasks id).1 default = t)
    (hs : t.state = TaskHeldForChildren) :
    (rememberHeldRetroAgent st id).s.runningAgents = heldRetroAgents st.s t := by sorry

/-- `heldRetroAgents` reads only the running agents, whether they are known and the issue's own architect, and the
task's id, line and whether its owner does its retro. -/
theorem heldRetroAgents_congr {s s' : State} {t t' : Task} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hr : s'.runningAgents = s.runningAgents) (ho : s'.ownArchitect = s.ownArchitect) (hi : t'.id = t.id)
    (hl : t'.line = t.line) (hor : t'.ownersRetro = t.ownersRetro) (ha : t'.«at» = t.«at») :
    heldRetroAgents s' t' = heldRetroAgents s t := by sorry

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

set_option maxHeartbeats 4000000 in
/-- What `enter` makes of the stepping `B` when it puts `T'` at index `i` and enters its place. -/
theorem enters {B : Stepping} {i : Nat} {T' : Task}
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hti : (taskIndex B.s.tasks T'.id).1 = i)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    let X : Stepping := { B with s.tasks := B.s.tasks.set i T' }
    let E := enter X T' mb c reason ended
    E.s.applied = B.s.applied ∧ E.s.movedAt = B.s.movedAt ∧ E.s.attests = B.s.attests ∧
      Entry B i T' mb c reason ended [] E.s E.effects := by sorry

/-- What `enter` makes of the stepping `B` a move starts at, at the end of the move, before the attestations
settle. -/
theorem enters_from {B : Stepping} {T' : Task}
    (hidB : (B.s.tasks.getD (Case.index s r) default).id = T'.id)
    (hti : (taskIndex B.s.tasks T'.id).1 = Case.index s r) (hlt : Case.index s r < B.s.tasks.length)
    (mb : Bool) (reason : String) (endE : Effect) :
    let X : Stepping := { B with s.tasks := B.s.tasks.set (Case.index s r) T' }
    let S := preSettle s t r (enter X T' mb (carried s t r) reason (ended s t r)) endE
    S.s.applied = B.s.applied ∧ S.s.movedAt = B.s.movedAt ∧ S.s.attests = B.s.attests ∧
      EntersFrom B s t r S.s S.effects T' mb reason (endE :: rated s t r ++ readMerge s t r) := by sorry

end



section
variable {s : State} {t : Core.Time} {r : Report}

theorem lateReview_off (ha : s.attests = false) :
    lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by sorry

theorem stands_beq {X : Phase} (h : Case.stands s r = X) (Y : Phase) : (Case.stands s r == Y) = (X == Y) := by sorry

/-- A valid passing report moves on from the taken step (rule 17). -/
theorem afterTaken_moves (hv : Valid s r) (ha : s.attests = false) (hp : Passing s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn (taken0 s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := by sorry

theorem report_finish0 {E : Stepping} {endE : Effect}
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emit E endE).2)) (hv : Valid s r) :
    report s t r = finish s t r E endE := by sorry

/-- Clause 7: a valid passing report moves its task on. -/
theorem clause7 (hv : Valid s r) (ha : s.attests = false) (hp : Passing s t r) :
    TakenBase s t r (report s t r).1 ∧ Advances s t r (report s t r).1 (report s t r).2 := by sorry

/-- A valid failed report returns its task's work from the taken step (rule 17, "To return"). -/
theorem afterTaken_fails (hv : Valid s r) (ha : s.attests = false) (hf : Failed s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (returnWork (taken0 s t r) (Case.index s r) (failRt s r) (carried s t r) (returnReason s t r)
        (ended s t r) (worked s t r))) := by sorry

/-- A step that stands at a phase of a step stands at a place of its line. -/
theorem stepAt_ok_of_standing {T : Task} {X : Phase} (h : standing T = X) (hX : X ≠ Admitted) (hH : X ≠ Held)
    (hA : X ≠ AwaitingChildren) (hV : X ≠ Verifying) (hD : X ≠ Done) : (stepAt T T.«at»).2 = true := by sorry

theorem at_ne_zero_of_stepAt {T : Task} (h : (stepAt T T.«at»).2 = true) : T.«at» ≠ 0 := by sorry

/-- A fail always has a place to return to: the task stands at a place of its line. -/
theorem targetOf_ne {T : Task} (rt : Int64) (h : T.«at» ≠ 0) : targetOf T rt ≠ 0 := by sorry

theorem target_ne (hf : Failed s t r) : target s r ≠ 0 := by sorry

/-- The task a return puts at its target, its wait cleared and its pass count raised. -/
def returned (s : State) (r : Report) : Task :=
  { Case.task s r with wait := "", «at» := target s r, pass := (Case.task s r).pass + 1 }

/-- A return to a place, from the taken step, in the statement's terms. -/
theorem returnWork_taken0 (ha : s.attests = false) (h0 : target s r ≠ 0) {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} :
    returnWork (taken0 s t r) (Case.index s r) (failRt s r) c reason n w =
      (emit (enter { taken0 s t r with
            s.tasks := (taken0 s t r).s.tasks.set (Case.index s r) (returned s r) } (returned s r) true c reason n)
        (endStepOf { w with result := ResultFailed, returnedTo := target s r })).2 := by sorry

theorem report_tail {st : Stepping} (h : afterTaken s t r = readStep s t r (rateStep s t r st)) (hv : Valid s r)
    (ha : st.s.attests = false) :
    (∃ L, (report s t r).1 = { st.s with lastEffect := L }) ∧
    ∃ l, (report s t r).2 = st.effects ++ l ∧ l.map unId = (rated s t r ++ readMerge s t r).map unId := by sorry

theorem emitted_length (mk : Owed → Effect) : ∀ (last : Core.EffectID) (l : List Owed),
    (emitted mk last l).length = l.length
  := by sorry

theorem lastAfter_eq : ∀ (last : Core.EffectID) (l : List Owed), lastAfter last l = last + Int64.ofNat l.length
  := by sorry

/-- Clause 8: a valid failed report returns its task's work. -/
theorem clause8 (hv : Valid s r) (ha : s.attests = false) (hf : Failed s t r) :
    TakenBase s t r (report s t r).1 ∧ Returns s t r (report s t r).1 (report s t r).2 := by sorry

end


section
variable {s : State} {t : Core.Time} {r : Report}

theorem rated_nil (h : (Case.stands s r == Retro) = false) : rated s t r = [] := by sorry

theorem settleRound_open {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord}
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundOpen) :
    settleRound st ti row before at' c n w = openRound st ti w := by sorry

theorem afterTaken_other (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false)
    (hi : (Case.stands s r == Implementing) = false)
    (ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = false)
    (hv : (Case.stands s r == Reviewing) = false) :
    afterTaken s t r = readStep s t r (rateStep s t r (takenSt s t r)) := by sorry

/-- The outcome of a report whose step leaves `taken0` as it is but for `notices`, emitted in order. -/
theorem stays_of {notices : List Effect} (hv : Valid s r) (ha : s.attests = false)
    (hret : (Case.stands s r == Retro) = false)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll (taken0 s t r) notices))) :
    TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 notices := by sorry

/-- Group 5: a held implementation moves nothing and tells the owner the pull request is at another head. -/
theorem clause_held (hv : Valid s r) (ha : s.attests = false) (hh : HeldImplementation s r) :
    TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 [missingNotice s r] := by sorry

/-- A valid report that neither passes, fails, is held nor is stuck moves nothing (rule 17, "any other
phase moves nothing", an implementation the pull request lets not move, a verdict neither pass nor fail,
an open round). -/
theorem clause_still (hv : Valid s r) (ha : s.attests = false) (hs : Still s t r) :
    TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 (roundOf s t r) := by sorry

/-- The outcome of a report whose step leaves `taken0` as it is but for the reviewer's tell (`TellsOnly`) and the round
(`roundOf`). -/
theorem stays_told_of {X : Stepping} (hv : Valid s r) (ha : s.attests = false)
    (hret : (Case.stands s r == Retro) = false) (hX : TellsOnly (taken0 s t r) X)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll X (roundOf s t r)))) :
    TakenBase s t r (report s t r).1 ∧ StaysTold s t r (report s t r).1 (report s t r).2 := by sorry

/-- LEGION's rule of 2026-12-17 22:52Z and its decision (iii) of 22:48Z, on a plan that does not attest: the rejected
review round of a task whose own pull request merged to main moves nothing, the reviewer is told (`tellRejection`),
and the round opens (23:07Z). -/
theorem clause_mergedRejected (hv : Valid s r) (ha : s.attests = false) (hm : MergedRejected s t r) :
    TakenBase s t r (report s t r).1 ∧ StaysTold s t r (report s t r).1 (report s t r).2 := by sorry

/-- The step once rule 17 took a report that is not current. -/
theorem takenSt_left (hc : Case.current s r = false) : takenSt s t r = taken0 s t r := by sorry

theorem afterTaken_left (hc : Case.current s r = false) :
    afterTaken s t r =
      let st := if (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = true then
        mergerCompleted { takenSt s t r with s.mergerOwed := false } r (Case.entry s r) else takenSt s t r
      if ((completedRow s t r).record != "") = true then (emit st (reportStepEffect s t r)).2 else st := by sorry

/-- Group 4 and a report that left its phase, on a plan that does not attest. -/
theorem clause_left (hT : Taken s r) (hnc : ¬ Current s r) (ha : s.attests = false) :
    (MergerCompletes s r → MergerOutcome s t r (report s t r).1 (report s t r).2) ∧
    (¬ MergerCompletes s r → LeftOutcome s t r (report s t r).1 (report s t r).2) := by sorry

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

theorem Framed.refl (a : Stepping) : Framed a a := by sorry

theorem Framed.trans {a b c : Stepping} (h1 : Framed a b) (h2 : Framed b c) : Framed a c := by sorry

theorem framed_emit (st : Stepping) (e : Effect) : Framed st (emit st e).2 := by sorry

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
    tellStuckMergeState st T row rd =
      if toldBefore st.s row rd = true then st else
        let st1 := if (reviewerClaim st.s T != "" && isIssueKey st.s.issue) = true then
          (emit st (stuckMessage st.s T rd)).2 else st
        let st2 := if rd.other > 0 then
            { st1 with s.linked := withDecision st1.s.linked (rd.other - 1) (toldDecision st.s row rd) }
          else { st1 with s.rows := putRow st1.s.rows { row with decision := toldDecision st.s row rd } }
        (emit st2 (stuckNoticeOf st2.s.owner T rd "")).2 := by sorry

/-- What `settleRound` does with a round stuck other than on the merge state. -/
def stuckOther (st : Stepping) (T : Task) (row : Row) (before rd : Round) : Stepping := Id.run do
  let mut st := st
  let mut stuck := st.s.pullRequest
  let mut has := st.s.pullRequest.state != ""
  if rd.other > 0 then
    stuck := st.s.linked.getD (rd.other - 1) default
    has := true
  if rd.cause == .stuckUndecided && has then
    if row.decision.deferred != default then
      if deferredFor row stuck then
        return st
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    if reviewedConflictingHead row stuck && owedMergeForward st.s stuck Reviewing then
      return st
  if rd.stuckAs before then
    return st
  let mut topic := ""
  let reviewer := reviewerClaim st.s T
  if reviewer != "" && isIssueKey st.s.issue then
    topic := roleTopicPrefix ++ reviewer
  st := (emit st (stuckNoticeOf st.s.owner T rd topic)).2
  return st

theorem settleRound_stuck {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord}
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundStuck) :
    settleRound st ti row before at' c n w =
      openRound (if (reviewRound st.s (st.s.tasks.getD ti default) row at').cause = .stuckMergeState then
        tellStuckMergeState st (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at')
      else stuckOther st (st.s.tasks.getD ti default) row before (reviewRound st.s (st.s.tasks.getD ti default) row at'))
        ti w := by sorry

/-- What a stuck round's settling leaves and tells: no task, run or owed task moves, and it tells only the
reviewer's message and the owner's review-stuck notice. -/
def StuckSettles (st : Stepping) (T : Task) (out : Stepping) (told notice : Prop) : Prop :=
  Framed st out ∧ ∃ l, out.effects = st.effects ++ l ∧ (∀ f ∈ l, StuckTell st.s T f) ∧
    (told → l = []) ∧ (notice → ∃ f ∈ l, IsStuckNotice st.s T f)


def stuckOtherSends (st : Stepping) (row : Row) (before rd : Round) : Bool :=
  let pr := if rd.other > 0 then st.s.linked.getD (rd.other - 1) default else st.s.pullRequest
  let has := rd.other > 0 || st.s.pullRequest.state != ""
  let waits := rd.cause == .stuckUndecided && has &&
    ((row.decision.deferred != default && deferredFor row pr) ||
      (reviewedConflictingHead row pr && owedMergeForward st.s pr Reviewing))
  !waits && !rd.stuckAs before

theorem owedMergeForward_rows (s : State) (rows : List Row) (pr : PullRequest) (p : Phase) :
    owedMergeForward { s with rows } pr p = owedMergeForward s pr p := by sorry

theorem stuckOther_exact (st : Stepping) (T : Task) (row : Row) (before rd : Round) :
    StuckSettles st T (stuckOther st T row before rd) (stuckOtherSends st row before rd = false)
      (stuckOtherSends st row before rd = true) := by sorry

/-- A round stuck on the merge state tells the reviewer's message and the owner's review-stuck notice, unless it
told the same finding at the same head before. -/
theorem tellStuckMergeState_tells (st : Stepping) (T : Task) (row : Row) (rd : Round) :
    StuckSettles st T (tellStuckMergeState st T row rd) (toldBefore st.s row rd = true)
      (toldBefore st.s row rd = false) := by sorry

/-- A stuck round emits no new notice. -/
def StuckToldBefore (s : State) (t : Core.Time) (r : Report) : Prop :=
  if (round s t r).cause = .stuckMergeState then toldBefore s (completedRow s t r) (round s t r) = true
  else stuckOtherSends (taken0 s t r) (completedRow s t r)
    (reviewRound s (Case.task s r) (Case.row s r) t) (round s t r) = false

/-- A stuck round emits a new owner notice. -/
def StuckTells (s : State) (t : Core.Time) (r : Report) : Prop :=
  if (round s t r).cause = .stuckMergeState then toldBefore s (completedRow s t r) (round s t r) = false
  else stuckOtherSends (taken0 s t r) (completedRow s t r)
    (reviewRound s (Case.task s r) (Case.row s r) t) (round s t r) = true

instance (s : State) (t : Core.Time) (r : Report) : Decidable (StuckTells s t r) := by
  unfold StuckTells; infer_instance

instance (s : State) (t : Core.Time) (r : Report) : Decidable (StuckToldBefore s t r) := by
  unfold StuckToldBefore; infer_instance

/-- doc.go lines 736-746, what settling a stuck round may write into a decision `d`: it marks it told (ToldHead,
ToldState, Told), or drops its Deferred, with the whole decision where it held no State and no Refused. It writes no
review: a decision it keeps keeps its State, Head, Body and Person. -/
def StuckMarked (d d' : ReviewDecision) : Prop :=
  d' = { d with toldHead := d'.toldHead, toldState := d'.toldState, told := d'.told } ∨
    d' = { d with deferred := default } ∨ d.state = "" ∧ d.refused = "" ∧ d' = default

instance (d d' : ReviewDecision) : Decidable (StuckMarked d d') := by unfold StuckMarked; infer_instance

/-- The rows a stuck round's settle leaves: rule 17's rows, but the completed row's decision may be `StuckMarked`. -/
def RowsMarked (s : State) (t : Core.Time) (r : Report) (rows : List Row) : Prop :=
  (∀ y ∈ rows, y ∈ takenRows s t r ∨
    ∃ d, y = { completedRow s t r with decision := d } ∧ StuckMarked (completedRow s t r).decision d) ∧
  ∀ x ∈ takenRows s t r, x ∈ rows ∨
    x.task = (completedRow s t r).task ∧ x.place = (completedRow s t r).place ∧ x.role = (completedRow s t r).role

/-- The linked pull requests a stuck round's settle leaves: `linked`, but one's decision may be `StuckMarked`. -/
def LinkedMarked (linked linked' : List PullRequest) : Prop :=
  linked' = linked ∨ ∃ (i : Nat) (h : i < linked.length) (d : ReviewDecision),
    StuckMarked linked[i].decision d ∧ linked' = linked.set i { linked[i] with decision := d }

theorem mem_put_cases [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (h : y ∈ put l v cmp) :
    y = v ∨ y ∈ l := by sorry

theorem linkedMarked_set (linked : List PullRequest) (i : Nat) (d : ReviewDecision)
    (hd : StuckMarked (linked.getD i default).decision d) :
    LinkedMarked linked (linked.set i { linked.getD i default with decision := d }) := by sorry

/-- What a stuck round's settle leaves of the stepping: only the last effect id, the row it settles, whose decision
it may mark, and the linked pull requests, one of whose decisions it may mark. -/
def SettlesMarked (st out : Stepping) (row : Row) : Prop :=
  ∃ L rows linked, out.s = { st.s with lastEffect := L, rows := rows, linked := linked } ∧
    (rows = st.s.rows ∨ ∃ d, StuckMarked row.decision d ∧ rows = putRow st.s.rows { row with decision := d }) ∧
    LinkedMarked st.s.linked linked

theorem tellStuckMergeState_marks (st : Stepping) (T : Task) (row : Row) (rd : Round) :
    SettlesMarked st (tellStuckMergeState st T row rd) row := by sorry

theorem withoutDeferred_marks (row : Row) :
    ∃ d, StuckMarked row.decision d ∧ withoutDeferred row = { row with decision := d } := by sorry

theorem stuckOther_marks (st : Stepping) (T : Task) (row : Row) (before rd : Round) :
    SettlesMarked st (stuckOther st T row before rd) row := by sorry

theorem rowsMarked_of {s : State} {t : Core.Time} {r : Report} {rows : List Row}
    (h : rows = takenRows s t r ∨ ∃ d, StuckMarked (completedRow s t r).decision d ∧
      rows = putRow (takenRows s t r) { completedRow s t r with decision := d }) : RowsMarked s t r rows := by sorry

/-- Group 2's outcome: no task moves, and the round tells only the reviewer's message and the owner's review-stuck
notice; nothing where it was stuck the same way before, the notice where it tells. The state is rule 17's taken
state but for the decisions the stuck round marks (doc.go lines 736-746) and the last effect id: a stuck report
writes no review into a decision. -/
def StuckOutcome (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  TakenBase s t r s' ∧ s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.owed = owedLeft s r ∧
  (∃ l, Same effs (closes s r ++ l ++ roundOf s t r ++ readMerge s t r) ∧ (∀ f ∈ l, StuckTell s (Case.task s r) f) ∧
    (StuckToldBefore s t r → l = []) ∧ (StuckTells s t r → ∃ f ∈ l, IsStuckNotice s (Case.task s r) f)) ∧
  ∃ L rows linked, s' = { TakenState s t r L with rows := rows, linked := linked } ∧ RowsMarked s t r rows ∧
    LinkedMarked s.linked linked

section
variable {s : State} {t : Core.Time} {r : Report}

/-- Group 2: a valid reviewer's completion whose round is stuck, on a plan that does not attest: the stuck tells, then
the round (LEGION 2026-12-17 23:07Z). -/
theorem clause_stuck (hv : Valid s r) (ha : s.attests = false) (hs : Stuck s t r) :
    StuckOutcome s t r (report s t r).1 (report s t r).2 := by sorry

end



/-! ## Loops -/

/-- An invariant every pass of a `for` loop keeps, and that the loop never leaves early, holds after it. -/
theorem forIn_yields {α β : Type} (I : β → Prop) (f : α → β → Id (ForInStep β))
    (hf : ∀ a x, I x → ∃ y, f a x = pure (ForInStep.yield y) ∧ I y) :
    ∀ (xs : List α) (b : β), I b → I (forIn xs b f).run
  := by sorry

/-! ## Group 1: the late review (rule 14b) -/

/-- The late review's word to the worker of an input the review failed: `r`'s report and the decision it read. -/
def LateTell (s : State) (t : Core.Time) (r : Report) (f : Effect) : Prop :=
  f.kind = EffectLateReview ∧ f.late.reviewed = (Case.task s r).id ∧ f.late.report = carried s t r ∧
    f.late.reviewHead = (completedRow s t r).decision.head ∧ f.late.reviewBody = (completedRow s t r).decision.body

/-- No task moves: each task's id, place, state, wait and pass as they were. -/
def NoTaskMoves (a b : List Task) : Prop :=
  b.map (fun u => (u.id, u.«at», u.state, u.wait, u.pass)) = a.map (fun u => (u.id, u.«at», u.state, u.wait, u.pass))

theorem noTaskMoves_getD {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).id = (a.getD i default).id ∧ (b.getD i default).«at» = (a.getD i default).«at» ∧
      (b.getD i default).state = (a.getD i default).state ∧ (b.getD i default).wait = (a.getD i default).wait := by sorry

/-- Where no task moved from the input and the owed tasks are rule 17's, the round `openRound` emits for the report's
task is `roundOf`'s. -/
theorem roundList_of {s : State} {t : Core.Time} {r : Report} {X : Stepping} (hN : NoTaskMoves s.tasks X.s.tasks)
    (ho : X.s.owed = owedLeft s r) (hv : Case.stands s r = Reviewing) :
    roundList X (Case.index s r) (worked s t r) = roundOf s t r := by sorry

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
      if ((completedRow s t r).record != "") = true then (emit st (reportStepEffect s t r)).2 else st := by sorry

theorem noTaskMoves_set {l : List Task} {i : Nat} {x : Task}
    (h : (x.id, x.«at», x.state, x.wait, x.pass) =
      ((l.getD i default).id, (l.getD i default).«at», (l.getD i default).state, (l.getD i default).wait,
        (l.getD i default).pass)) :
    NoTaskMoves l (l.set i x) := by sorry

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
          (joinedOf ((keepEvidence st kept).s.tasks.getD ti default) r) } := by sorry

/-- What the evidence loop keeps of a stepping. -/
def EvidenceKept (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.runs = a.s.runs ∧ b.s.owed = a.s.owed ∧ b.s.applied = a.s.applied ∧
    b.s.movedAt = a.s.movedAt ∧ b.effects = a.effects

theorem keepEvidence_only (st : Stepping) (kept : List Attestation) : EvidenceKept st (keepEvidence st kept) := by sorry

/-- A task's place, state, wait and pass. -/
def standOf (u : Task) : String × Int64 × String × String × Int64 := (u.id, u.«at», u.state, u.wait, u.pass)

theorem joinedOf_stands (u : Task) (r : Report) : standOf (joinedOf u r) = standOf u := by sorry

/-- Keeping a report's attestations moves no task, closes and emits nothing. -/
theorem keepAttestations_frame (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    NoTaskMoves st.s.tasks (keepAttestations st ti r kept).s.tasks ∧
    (keepAttestations st ti r kept).s.runs = st.s.runs ∧ (keepAttestations st ti r kept).s.owed = st.s.owed ∧
    (keepAttestations st ti r kept).s.applied = st.s.applied ∧
    (keepAttestations st ti r kept).s.movedAt = st.s.movedAt ∧
    (keepAttestations st ti r kept).effects = st.effects := by sorry

/-- What `tellLateReview` keeps and tells so far, from `st0`: no task, run or owed task moves, and each effect is
the review's word to an input's worker. -/
def LateSoFar (st0 : Stepping) (T : Task) (carried : Handoff) (row : Row) (x : Stepping) : Prop :=
  x.s.tasks = st0.s.tasks ∧ x.s.runs = st0.s.runs ∧ x.s.owed = st0.s.owed ∧ x.s.applied = st0.s.applied ∧
    x.s.movedAt = st0.s.movedAt ∧ ∃ l, x.effects = st0.effects ++ l ∧
      ∀ f ∈ l, f.kind = EffectLateReview ∧ f.late.reviewed = T.id ∧ f.late.report = carried ∧
        f.late.reviewHead = row.decision.head ∧ f.late.reviewBody = row.decision.body

theorem tellLateReview_tells (st : Stepping) (ti : Nat) (entry : Int64) (carried : Handoff) (row : Row) :
    LateSoFar st (st.s.tasks.getD ti default) carried row (tellLateReview st ti entry carried row) := by sorry

/-- Group 1, rule 14b: a current report that is a late review. -/
def LateReviewed (s : State) (r : Report) : Prop :=
  Current s r ∧ lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = true

instance (s : State) (r : Report) : Decidable (LateReviewed s r) := by unfold LateReviewed; infer_instance

theorem getD_id_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).id = (a.getD i default).id := by sorry

theorem getD_wait_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).wait = (a.getD i default).wait := by sorry

theorem getD_at_of_noTaskMoves0 {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).«at» = (a.getD i default).«at» := by sorry

/-- The step once rule 17 took `r`, before an attesting plan keeps its evidence. -/
def taken1 (s : State) (t : Core.Time) (r : Report) : Stepping :=
  { s := { s with
      applied := putApplied s.applied { key := r.key, report := r.body }, rows := putRow s.rows (completedRow s t r),
      movedAt := t, owed := owedLeft s r, lastEffect := lastAfter s.lastEffect (s.owed.filter (runMatch s r)) },
    effects := closes s r, «at» := t }

theorem takenSt_attests (hc : Case.current s r = true) (ha : s.attests = true) :
    takenSt s t r = keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r) := by sorry

theorem joinedOf_loop (id : String) : ∀ (l : List Input) (u : Task), u.id = id →
    (forIn (m := Id) l u fun i (x : Task) =>
      if (i.key != x.id) = true then pure (ForInStep.yield { x with joinedInputs := x.joinedInputs ++ [i] })
      else pure (ForInStep.yield x)) =
      { u with joinedInputs := u.joinedInputs ++ l.filter (fun i => i.key != id) }
  := by sorry

/-- `keepAttestations`' second loop is doc.go's: the joined head is r.Commit and the joined inputs the read's, `T`'s
own left out. -/
theorem joinedOf_eq (u : Task) (r : Report) :
    joinedOf u r = { u with joinedHead := r.commit, joinedInputs := r.read.inputs.filter (fun i => i.key != u.id) } := by sorry

theorem keepEvidence_evidence (st : Stepping) (kept : List Attestation) :
    EvidenceOnly st (keepEvidence st kept) := by sorry

/-- An attesting plan's taken step: rule 17's, but for the evidence it keeps and `T`'s joined head and inputs. -/
theorem keepAttestations_taken1 (s : State) (t : Core.Time) (r : Report) :
    ∃ ev, (keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r)).s =
      { (taken1 s t r).s with evidence := ev, tasks := joinedTasks s r } := by sorry

theorem takenSt_state (hc : Case.current s r = true) (ha : s.attests = true) :
    ∃ ev, (takenSt s t r).s = { (taken1 s t r).s with evidence := ev, tasks := joinedTasks s r } := by sorry

theorem AttestTaken.last {x : State} (h : AttestTaken s t r x) (L : Core.EffectID) :
    AttestTaken s t r { x with lastEffect := L } := by sorry

theorem AttestTaken.evidence {x : Stepping} {p : Stepping} (h : AttestTaken s t r x.s) (hp : EvidenceOnly x p) :
    AttestTaken s t r p.s := by sorry

theorem takenSt_attestTaken (hc : Case.current s r = true) (ha : s.attests = true)
    (hst : (Case.stands s r == StepPhase) = false) : AttestTaken s t r (takenSt s t r).s := by sorry

theorem stepTaken_attestTaken (hc : Case.current s r = true) (ha : s.attests = true) :
    AttestTaken s t r (stepTaken s t r).s := by sorry

/-- The late review's words change only the last effect id of the state. -/
theorem tellLateReview_state (st : Stepping) (ti : Nat) (entry : Int64) (carried : Handoff) (row : Row) :
    ∃ L, (tellLateReview st ti entry carried row).s = { st.s with lastEffect := L } := by sorry

/-- Group 1, rule 14b: a late review moves no task and sends the review's report to each input it failed; then the
attestations settle. -/
theorem clause_late (hT : Taken s r) (hL : LateReviewed s r) : LateReviewOutcome s t r (report s t r) := by sorry

end



/-! ## Group 3: the technical read's deferral -/

/-- The read of the merge state a deferred technical read waits for. -/
def readMergeOf (s : State) : Effect :=
  { (default : Effect) with
    kind := EffectReadMergeState, read := { repo := s.pullRequest.repo, number := s.pullRequest.number } }

/-- Group 3's outcome where the round is stuck undecided on the issue's own pull request (doc.go rule 17, "Current at
reviewing, a technical read is owed"): the row keeps the deferral, the round tells no review-stuck notice for it,
no task moves, the step ends with read_merge_state of the pull request, and the state is rule 17's taken state. -/
def DeferOutcome (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  TakenBase s t r s' ∧ s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.owed = owedLeft s r ∧
    completedRow s t r ∈ s'.rows ∧ (completedRow s t r).decision.deferred = deferredStuck s.pullRequest (ratedRow s t r) ∧
    Same effs (closes s r ++ roundOf s t r ++ [readMergeOf s]) ∧ ∃ L, s' = TakenState s t r L

/-- The round of a deferred technical read stuck undecided on the issue's own pull request. -/
def DeferredRound (s : State) (t : Core.Time) (r : Report) : Prop :=
  deferredRead s t r = true ∧
    (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).1 = .roundStuck ∧
    (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).2.1 = .stuckUndecided ∧
    (RoundRules.roundRule s (Case.task s r) (completedRow s t r) t).2.2 = 0

instance (s : State) (t : Core.Time) (r : Report) : Decidable (DeferredRound s t r) := by
  unfold DeferredRound; infer_instance

section
variable {s : State} {t : Core.Time} {r : Report}

/-- Group 3: a deferred technical read, on a plan that does not attest. -/
theorem clause_defer (hv : Valid s r) (ha : s.attests = false) (hd : DeferredRound s t r) :
    DeferOutcome s t r (report s t r).1 (report s t r).2 := by sorry

end



/-! ## Group 4: an attesting plan's pass held by the merge -/

/-- What the attestation machinery keeps of a stepping from `a`: no run, owed task, key or time changes, every task
keeps its place, and it emits only tells and reads of inputs. -/
def AttestFrame (a b : Stepping) : Prop :=
  b.s.runs = a.s.runs ∧ b.s.owed = a.s.owed ∧ b.s.applied = a.s.applied ∧ b.s.movedAt = a.s.movedAt ∧
    b.s.tasks.map (·.«at») = a.s.tasks.map (·.«at») ∧
    ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectTell ∨ f.kind = EffectReadInputs

theorem AttestFrame.refl (a : Stepping) : AttestFrame a a := by sorry

theorem AttestFrame.trans {a b c : Stepping} (h1 : AttestFrame a b) (h2 : AttestFrame b c) : AttestFrame a c := by sorry

theorem AttestFrame.emit {a b : Stepping} (h : AttestFrame a b) (e : Effect)
    (he : e.kind = EffectTell ∨ e.kind = EffectReadInputs) : AttestFrame a (Workflow.emit b e).2 := by sorry

theorem map_at_set {l : List Task} {i : Nat} {x : Task} (h : x.«at» = (l.getD i default).«at») :
    (l.set i x).map (·.«at») = l.map (·.«at») := by sorry

theorem queueAttestationRead_frame (st : Stepping) (s : State) (T : Task) :
    AttestFrame st (queueAttestationRead st s T) := by sorry

theorem tellInputHead_frame (st : Stepping) (input source verdict head : String) :
    AttestFrame st (tellInputHead st input source verdict head) := by sorry

theorem finishPass_frame (st : Stepping) : AttestFrame st (finishPass st) := by sorry

theorem finishRounds_frame : ∀ (fuel : Nat) (st : Stepping), AttestFrame st (finishRounds fuel st)
  := by sorry

theorem finishAttested_frame (st : Stepping) : AttestFrame st (finishAttested st) := by sorry

theorem mergeAttested_frame (st : Stepping) (ti : Nat) : AttestFrame st (mergeAttested st ti).2 := by sorry

theorem length_of_frame {a b : Stepping} (h : AttestFrame a b) : b.s.tasks.length = a.s.tasks.length := by sorry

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
      else st := by sorry

/-- What a withdrawal of the starts owed at `T`'s place does to the owed tasks `before`, leaving `after` and emitting
`moots` (LEGION, 2026-12-16 17:05Z: the attestation wait withdraws the starts still owed at the task's place and
role): every task still owed was owed before; every task owed before at another task or place is still owed; and each
moot is the withdrawal, entry superseded, of a start owed before at `T`'s place that is no longer owed. -/
def WithdrawsAt (T : Task) (before after : List Owed) (moots : List Effect) : Prop :=
  (∀ o ∈ after, o ∈ before) ∧ (∀ o ∈ before, (o.task ≠ T.id ∨ o.place ≠ T.«at») → o ∈ after) ∧
  ∀ f ∈ moots, f.kind = EffectMoot ∧ f.moot.by_ = Core.EntrySuperseded ∧
    ∃ o ∈ before, o ∉ after ∧ o.task = T.id ∧ o.place = T.«at» ∧ f.moot.episode = o.effect

theorem WithdrawsAt.refl (T : Task) (l : List Owed) : WithdrawsAt T l l [] := by sorry

theorem WithdrawsAt.congr {T U : Task} {before after : List Owed} {moots : List Effect}
    (h : WithdrawsAt T before after moots) (hid : U.id = T.id) (hat : U.«at» = T.«at») :
    WithdrawsAt U before after moots := by sorry

/-- `waitAttestation` keeps everything but the tasks, the owed tasks, the running agents and the last effect id; puts
the task waiting at its index; and withdraws, as `WithdrawsAt`, the starts owed at that task's place, emitting their
moots after the effects it was handed. -/
theorem waitAttestation_withdraws (st : Stepping) (ti : Nat) :
    ∃ moots, (waitAttestation st ti).effects = st.effects ++ moots ∧
      WithdrawsAt (st.s.tasks.getD ti default) st.s.owed (waitAttestation st ti).s.owed moots ∧
      (∃ tasks ra L O, (waitAttestation st ti).s =
        { st.s with tasks, runningAgents := ra, lastEffect := L, owed := O }) ∧
      (waitAttestation st ti).s.tasks = st.s.tasks.set ti { st.s.tasks.getD ti default with wait := WaitAttestation } ∧
      (waitAttestation st ti).«at» = st.«at» := by sorry

attribute [local irreducible] mergeAttested in
/-- The hold's leaf: the task `x` put at its index, the gate read (`M`), then the task made to wait. -/
theorem hold_leaf (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) (x : Task)
    (hx : x.«at» = (st.s.tasks.getD ti default).«at») (hxid : x.id = (st.s.tasks.getD ti default).id) :
    ∃ M, AttestFrame st M ∧
      waitAttestation (mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2 ti = waitAttestation M ti ∧
      ti < M.s.tasks.length ∧ (M.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
      (M.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by sorry

theorem ite_eq_cases {α : Type} {P : Prop} [Decidable P] {a b c : α} (h : (if P then a else b) = c) :
    a = c ∨ b = c := by sorry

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
    let head := passHead t step row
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
    let head := passHead t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return k t changed

theorem recordThen_eq {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) :
    recordThen st ti k = k (passRecorded st ti).1 (passRecorded st ti).2 := by sorry

theorem passAttested_eq (st : Stepping) (ti : Nat) :
    passAttested st ti = recordThen st ti (passGate st ti (lastStepOf (st.s.tasks.getD ti default))) := by sorry

theorem passRecorded_at (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» := by sorry

-- The gate's result stays named: unfolding it would reduce its ancestry read on free tasks.
attribute [local irreducible] mergeAttested in
theorem passGate_held {st : Stepping} {ti : Nat} {ls : Bool} {t : Task} {ch : Bool} (hi : ti < st.s.tasks.length)
    (hx : t.«at» = (st.s.tasks.getD ti default).«at») (hxid : t.id = (st.s.tasks.getD ti default).id)
    (h : (passGate st ti ls t ch).1 = true) :
    ∃ M, AttestFrame st M ∧ (passGate st ti ls t ch).2 = waitAttestation M ti ∧
      ti < M.s.tasks.length ∧ (M.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
      (M.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by sorry

theorem passRecorded_id (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.id = (st.s.tasks.getD ti default).id := by sorry

/-- A pass the merge's gate holds (doc.go "To record a pass"): the gate's part keeps every task's place, owes and runs
nothing, and emits only tells and reads of attestations (`AttestFrame`); then the task waits for its attestation
(`waitAttestation`), which withdraws the starts still owed at its place. -/
theorem passAttested_held {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length)
    (h : (passAttested st ti).1 = true) :
    ∃ M, AttestFrame st M ∧ (passAttested st ti).2 = waitAttestation M ti ∧
      ti < M.s.tasks.length ∧ (M.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
      (M.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by sorry

/-- A pass the merge's gate holds leaves the task waiting for its attestation. -/
theorem passAttested_held_wait {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length)
    (h : (passAttested st ti).1 = true) :
    ((passAttested st ti).2.s.tasks.getD ti default).wait = WaitAttestation := by sorry

/-- `b`'s state is `a`'s but for its tasks, its told messages, its running agents and its last effect id. -/
def HeldFrame (a b : Stepping) : Prop :=
  ∃ tasks told ra L, b.s = { a.s with tasks, told, runningAgents := ra, lastEffect := L }

theorem HeldFrame.refl (a : Stepping) : HeldFrame a a := by sorry

theorem HeldFrame.trans {a b c : Stepping} (h1 : HeldFrame a b) (h2 : HeldFrame b c) : HeldFrame a c := by sorry

theorem HeldFrame.emit {a b : Stepping} (h : HeldFrame a b) (e : Effect) : HeldFrame a (Workflow.emit b e).2 := by sorry

theorem HeldFrame.tasks {a b : Stepping} (h : HeldFrame a b) (l : List Task) :
    HeldFrame a { b with s.tasks := l } := by sorry

theorem HeldFrame.told {a b : Stepping} (h : HeldFrame a b) (o : List Told) :
    HeldFrame a { b with s.told := o } := by sorry

theorem queueAttestationRead_held (st : Stepping) (s : State) (T : Task) :
    HeldFrame st (queueAttestationRead st s T) := by sorry

theorem tellInputHead_held (st : Stepping) (input source verdict head : String) :
    HeldFrame st (tellInputHead st input source verdict head) := by sorry

theorem finishPass_held (st : Stepping) : HeldFrame st (finishPass st) := by sorry

theorem finishRounds_held : ∀ (fuel : Nat) (st : Stepping), HeldFrame st (finishRounds fuel st)
  := by sorry

theorem mergeAttested_held (st : Stepping) (ti : Nat) : HeldFrame st (mergeAttested st ti).2 := by sorry

/-- `b`'s state is `a`'s but for its tasks, its told messages, its running agents, its last effect id and its owed
tasks (the attestation wait withdraws the starts still owed at the held task's place). -/
def HeldFrameW (a b : Stepping) : Prop :=
  ∃ tasks told ra L O, b.s = { a.s with tasks, told, runningAgents := ra, lastEffect := L, owed := O }

theorem HeldFrame.weak {a b : Stepping} (h : HeldFrame a b) : HeldFrameW a b := by sorry

theorem HeldFrame.transW {a b c : Stepping} (h1 : HeldFrame a b) (h2 : HeldFrameW b c) : HeldFrameW a c := by sorry

theorem waitAttestation_held (st : Stepping) (ti : Nat) : HeldFrameW st (waitAttestation st ti) := by sorry

attribute [local irreducible] mergeAttested in
theorem passGate_heldFrame {st : Stepping} {ti : Nat} {ls : Bool} {t : Task} {ch : Bool}
    (h : (passGate st ti ls t ch).1 = true) : HeldFrameW st (passGate st ti ls t ch).2 := by sorry

/-- A pass the merge's gate holds changes the state only in its tasks (the pass recorded, each task whose attestation
is complete made done, `T` waiting for attestation), its told messages (an input's head told once), its running agents
(the derived snapshot, doc.go:114-118), its last effect id and its owed tasks (the starts still owed at `T`'s place
withdrawn). -/
theorem passAttested_heldFrame {st : Stepping} {ti : Nat} (h : (passAttested st ti).1 = true) :
    HeldFrameW st (passAttested st ti).2 := by sorry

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
    (hf : HeldFrameW x p) : HeldTaken s t r p.s := by sorry

theorem HeldTaken.last {s : State} {t : Core.Time} {r : Report} {x : State} (h : HeldTaken s t r x)
    (L : Core.EffectID) : HeldTaken s t r { x with lastEffect := L } := by sorry

/-! ## What the settle of the attestations does to one task -/

/-- Task `i` of `b` is task `i` of `a`, or that task made done with its wait left (Go's `finishAttested`). -/
def DoneAt (a b : List Task) (i : Nat) : Prop :=
  b.getD i default = a.getD i default ∨ b.getD i default = { a.getD i default with state := TaskDone, wait := "" }

theorem DoneAt.refl (a : List Task) (i : Nat) : DoneAt a a i := by sorry

theorem DoneAt.trans {a b c : List Task} {i : Nat} (h1 : DoneAt a b i) (h2 : DoneAt b c i) : DoneAt a c i := by sorry

/-- Every task of `b` is that of `a` or made done, and the tasks keep their ids and number. -/
def DoneEvery (a b : List Task) : Prop :=
  b.length = a.length ∧ b.map (·.id) = a.map (·.id) ∧ ∀ i, DoneAt a b i

theorem DoneEvery.refl (a : List Task) : DoneEvery a a := by sorry

theorem DoneEvery.trans {a b c : List Task} (h1 : DoneEvery a b) (h2 : DoneEvery b c) : DoneEvery a c := by sorry

theorem getD_set_ne_proof {α : Type} [Inhabited α] {l : List α} {i j : Nat} {x : α} (h : i ≠ j) :
    (l.set j x).getD i default = l.getD i default := by sorry

theorem doneEvery_set_done (l : List Task) (k : Nat) :
    DoneEvery l (l.set k { l.getD k default with state := TaskDone, wait := "" }) := by sorry

theorem queueAttestationRead_tasks (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).s.tasks = st.s.tasks := by sorry

theorem tellInputHead_tasks (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.tasks = st.s.tasks := by sorry

theorem DoneEvery.of_eq {a b : List Task} (h : b = a) : DoneEvery a b := by sorry

theorem finishPass_tasks (st : Stepping) : DoneEvery st.s.tasks (finishPass st).s.tasks := by sorry

theorem finishRounds_tasks : ∀ (fuel : Nat) (st : Stepping), DoneEvery st.s.tasks (finishRounds fuel st).s.tasks
  := by sorry

theorem finishAttested_tasks (st : Stepping) : DoneEvery st.s.tasks (finishAttested st).s.tasks := by sorry

theorem mergeAttested_tasks (st : Stepping) (ti : Nat) : DoneEvery st.s.tasks (mergeAttested st ti).2.s.tasks := by sorry

/-! ### What a step function does to the tasks: one index, and tasks made done -/

/-- `b`'s tasks are `a`'s with their ids and number, but at index `j`, and any of them made done. -/
def FrameAt (a b : List Task) (j : Nat) : Prop :=
  b.length = a.length ∧ b.map (·.id) = a.map (·.id) ∧ ∀ i, i ≠ j → DoneAt a b i

theorem FrameAt.refl (a : List Task) (j : Nat) : FrameAt a a j := by sorry

theorem FrameAt.trans {a b c : List Task} {j : Nat} (h1 : FrameAt a b j) (h2 : FrameAt b c j) : FrameAt a c j := by sorry

theorem DoneEvery.frameAt {a b : List Task} (h : DoneEvery a b) (j : Nat) : FrameAt a b j := by sorry

theorem FrameAt.of_eq {a b : List Task} (h : b = a) (j : Nat) : FrameAt a b j := by sorry

theorem frameAt_set (l : List Task) (j : Nat) (x : Task) (hx : (l.getD j default).id = x.id) :
    FrameAt l (l.set j x) j := by sorry

theorem tellEnded_tasks (st : Stepping) (n : Notice) : (tellEnded st n).s.tasks = st.s.tasks := by sorry

theorem waitAttestation_frameAt (st : Stepping) (j : Nat) : FrameAt st.s.tasks (waitAttestation st j).s.tasks j := by sorry

theorem frameAt_putTask (l : List Task) (j : Nat) (x : Task) (hx : (l.getD j default).id = x.id) :
    FrameAt l (putTask l j x) j := by sorry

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
      else (false, st) := by sorry

attribute [local irreducible] mergeAttested in
theorem passGate_frameAt (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool)
    (ht : (st.s.tasks.getD j default).id = t.id) : FrameAt st.s.tasks (passGate st j ls t ch).2.s.tasks j := by sorry

theorem passAttested_frameAt (st : Stepping) (j : Nat) : FrameAt st.s.tasks (passAttested st j).2.s.tasks j := by sorry

/-! ## The settle of the attestations keeps a held task waiting, unless it emits -/

/-- `b`'s effects are `a`'s with more after them. -/
def Grows (a b : Stepping) : Prop := ∃ m, b.effects = a.effects ++ m

theorem Grows.refl (a : Stepping) : Grows a a := by sorry

theorem Grows.trans {a b c : Stepping} (h1 : Grows a b) (h2 : Grows b c) : Grows a c := by sorry

theorem grows_emit (a : Stepping) (e : Effect) : Grows a (emit a e).2 := by sorry

theorem grows_tellEnded (a : Stepping) (n : Notice) : Grows a (tellEnded a n) := by sorry

theorem grows_mootOwed (a : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Grows a (mootOwed a m by_) := by sorry

theorem grows_of_eq {a b : Stepping} (h : b.effects = a.effects) : Grows a b := by sorry

theorem grows_enter (a : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows a (enter a t mb c reason n) := by sorry

theorem grows_of_frame {a b : Stepping} (h : AttestFrame a b) : Grows a b := by sorry

/-- A kept task: waiting for its attestation, or done. -/
def Kept (t : Task) : Prop := t.wait = WaitAttestation ∨ t.state = TaskDone

/-- `b` grows `a`'s effects, and where it emits nothing it keeps task `i` kept. -/
def KeepsAt (i : Nat) (a b : Stepping) : Prop :=
  ∃ m, b.effects = a.effects ++ m ∧ (m = [] → Kept (a.s.tasks.getD i default) → Kept (b.s.tasks.getD i default))

instance (t : Task) : Decidable (Kept t) := by unfold Kept; infer_instance

theorem KeepsAt.refl (i : Nat) (a : Stepping) : KeepsAt i a a := by sorry

theorem keeps_of_emit {i : Nat} {a b : Stepping} (h : Grows a b) (hne : b.effects ≠ a.effects) : KeepsAt i a b := by sorry

theorem keeps_doneAt {i : Nat} {a b : Stepping} (h : Grows a b) (hd : DoneAt a.s.tasks b.s.tasks i) : KeepsAt i a b := by sorry

/-- What the settle keeps so far from `st0`: it grew `st0`'s effects, and where it emitted nothing task `i` is kept. -/
def SoFar (i : Nat) (st0 x : Stepping) : Prop :=
  ∃ m, x.effects = st0.effects ++ m ∧ (m ≠ [] ∨ Kept (x.s.tasks.getD i default))

theorem SoFar.step {i : Nat} {st0 x y : Stepping} (h1 : SoFar i st0 x) (h2 : KeepsAt i x y) : SoFar i st0 y := by sorry

theorem keeps_finishAttested (i : Nat) (st : Stepping) : KeepsAt i st (finishAttested st) := by sorry

theorem grows_waitAttestation (st : Stepping) (j : Nat) : Grows st (waitAttestation st j) := by sorry

theorem grows_forgetRunningAgent (st : Stepping) (task : String) : Grows st (forgetRunningAgent st task) := by sorry

theorem grows_with_tasks (st : Stepping) (l : List Task) : Grows st { st with s.tasks := l } := by sorry

attribute [local irreducible] mergeAttested in
theorem grows_passGate (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    Grows st (passGate st j ls t ch).2 := by sorry

theorem grows_passAttested (st : Stepping) (j : Nat) : Grows st (passAttested st j).2 := by sorry

theorem getD_out_of_range {l : List Task} {i : Nat} (h : ¬ i < l.length) : l.getD i default = default := by sorry

theorem keeps_passAttested (i : Nat) (st : Stepping) (ti : Nat) (hh : (passAttested st ti).1 = true) :
    KeepsAt i st (passAttested st ti).2 := by sorry

theorem keeps_end {i : Nat} {a b : Stepping} (h : Grows a b) (e : Effect) : KeepsAt i a (emit b e).2 := by sorry

theorem keeps_rejoinAttester (i : Nat) (st : Stepping) (ti : Nat) : KeepsAt i st (rejoinAttester st ti) := by sorry

theorem keeps_moveOn (i : Nat) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    KeepsAt i st (moveOn st ti c n w) := by sorry

/-- A review entered again starts its step (`SettleFrame.reenter_starts_of`), so it emits; where its task is not its
id's first or stands at no review, it leaves the stepping. -/
theorem keeps_reenterReview (i : Nat) (st : Stepping) (ti : Nat) : KeepsAt i st (reenterReview st ti) := by sorry

theorem KeepsAt.grows {i : Nat} {a b : Stepping} (h : KeepsAt i a b) : Grows a b := by sorry

/-- One pass of the settle of the attestations only appends effects. -/
theorem pass_grows (st : Stepping) : Grows st (settlePass st) := by sorry

/-- The rerun of the done attesters only appends effects. -/
theorem rerun_grows (st : Stepping) : Grows st (rerunDone st) := by sorry

/-- The settle of the attestations only appends effects. -/
theorem settle_grows (st : Stepping) : Grows st (settleAttestations st) := by sorry

/-- One pass of the settle of the attestations (doc.go rule 17, "Last, whatever r moved, the attestations settle")
keeps a task waiting for its attestation, or makes it done, unless it emits: every move it makes ends a run. -/
theorem pass_soFar (i : Nat) (st : Stepping) (hK : Kept (st.s.tasks.getD i default)) :
    SoFar i st (settlePass st) := by sorry

/-- The settle, its pass repeated until a pass changes nothing, keeps a task waiting for its attestation, or makes it
done, unless it emits: a pass that emitted nothing kept it so, and the next pass starts from it so. -/
theorem settle_soFar (i : Nat) (st : Stepping) (hK : Kept (st.s.tasks.getD i default)) :
    SoFar i st (settleAttestations st) := by sorry

theorem passRecorded_line (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.line = (st.s.tasks.getD ti default).line := by sorry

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
theorem gateShut_iff (st : Stepping) (ti : Nat) : GateShut st ti ↔ (passAttested st ti).1 = true := by sorry

/-- Group 4, doc.go "To record a pass": on an attesting plan the merge's gate holds the pass of `r`'s step, read on the
step rule 17 took (`GateShut`). -/
def GateHolds (s : State) (t : Core.Time) (r : Report) : Prop :=
  GateShut (stepTaken s t r) (Case.index s r)

instance (s : State) (t : Core.Time) (r : Report) : Decidable (GateHolds s t r) := by
  unfold GateHolds; infer_instance

/-- `GateHolds` as the copy reads it: its `passAttested` holds the pass. -/
theorem gateHolds_copy {s : State} {t : Core.Time} {r : Report} :
    GateHolds s t r ↔ (passAttested (stepTaken s t r) (Case.index s r)).1 = true := by sorry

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
    ∃ m, out.2 = st.effects ++ m ∧ (m ≠ [] ∨ Kept (out.1.tasks.getD (Case.index s r) default))

/-- `GateHoldOutcomeWith` with the copy's settle (`Settles`). -/
abbrev GateHoldOutcome := GateHoldOutcomeWith Settles

section
variable {s : State} {t : Core.Time} {r : Report}

theorem moveOn_held {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : (passAttested st ti).1 = true) :
    moveOn st ti c n w =
      if (st.s.tasks.getD ti default).wait == WaitAttestation then (passAttested st ti).2
      else (emit (passAttested st ti).2
        { (default : Effect) with kind := EffectEndStep, step := workedEnd w }).2 := by sorry

theorem stepTaken_attests (hc : Case.current s r = true) (ha : s.attests = true) :
    (stepTaken s t r).s.runs = s.runs ∧ (stepTaken s t r).s.owed = owedLeft s r ∧
    (stepTaken s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (stepTaken s t r).s.movedAt = t ∧ (stepTaken s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (stepTaken s t r).s.tasks := by sorry

theorem map_at_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) : b.map (·.«at») = a.map (·.«at») := by sorry

/-- Group 4: on an attesting plan, a valid pass at a test or step that the merge's gate holds. -/
theorem clause_gate (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hT : Case.stands s r = Testing ∨ Case.stands s r = StepPhase) (hp : r.verdict = VerdictPass)
    (hg : GateHolds s t r) : GateHoldOutcome s t r (report s t r) := by sorry

end



/-! ## The allocator: each new effect's id one past the last -/

/-- `effs` are numbered one after another from `L + 1`, and `L'` is the last number given. -/
def chainOk : Core.EffectID → List Effect → Core.EffectID → Bool
  | L, [], L' => L' == L
  | L, f :: fs, L' => f.id == L + 1 && chainOk (L + 1) fs L'

theorem chainOk_append : ∀ (L : Core.EffectID) (a : List Effect) (L1 : Core.EffectID) (b : List Effect)
    (L2 : Core.EffectID), chainOk L a L1 = true → chainOk L1 b L2 = true → chainOk L (a ++ b) L2 = true
  := by sorry

theorem chainOk_ids : ∀ (L : Core.EffectID) (a b : List Effect) (L' : Core.EffectID), a.map (·.id) = b.map (·.id) →
    chainOk L a L' = chainOk L b L'
  := by sorry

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

theorem al_init (s : State) (t : Core.Time) : Al s.lastEffect { s, effects := [], «at» := t } := by sorry

theorem al_emit {st : Stepping} {f : Effect} (h : Al L st) : Al L (emit st f).2 := by sorry

theorem al_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Al L a) (hb : Al L b) : Al L (if c then a else b) := by sorry

theorem al_update {x : Stepping} {tree : String} {generation : Int64}
    {lingers mergerOwed : Bool} {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation}
    {told : List Told} {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {applied : List Applied} {owed : List Owed} {planRoles : List String}
    {outOfWorkflow : Bool} {issue owner ownArchitect : String} {childrenWait : ChildrenWait}
    {childrenWaitedAt : Core.Time} {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant}
    {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {at' : Core.Time} (h : Al L x) :
    Al L ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, x.s.lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩,
      x.effects, at'⟩ := by sorry

theorem al_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Al L m) (hk : ∀ y, Al L y → Al L (k y)) :
    Al L (m >>= k) := by sorry

theorem alP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Al L m)
    (hk : ∀ y, Al L y → AlP L (k y)) : AlP L (m >>= k : Id (Bool × Stepping)) := by sorry

theorem al_pure {x : Stepping} (h : Al L x) : Al L (pure x : Id Stepping) := by sorry

theorem al_run {x : Id Stepping} (h : Al L x) : Al L (Id.run x) := by sorry

theorem alP_run {x : Id (Bool × Stepping)} (h : AlP L x) : AlP L (Id.run x) := by sorry

theorem alP_pure {b : Bool} {x : Stepping} (h : Al L x) : AlP L (pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem alP_mk {b : Bool} {x : Stepping} (h : Al L x) : AlP L (b, x) := by sorry

theorem alP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : AlP L a) (hb : AlP L b) :
    AlP L (if c then a else b) := by sorry

theorem al_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Al L init) (hf : ∀ a ∈ l, ∀ y, Al L y → AlStep L (f a y)) : Al L (forIn l init f) := by sorry

theorem al_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Al L init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Al L y.1 → AlStepM L (f a y)) : Al L (Id.run (forIn l init f)).1 := by sorry

theorem al_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Al L (Id.run m).1)
    (hk : ∀ y : Stepping × β, Al L y.1 → Al L (k y)) : Al L (m >>= k : Id Stepping) := by sorry

theorem alStepM_yield {β : Type} {a : Stepping} {b : β} (h : Al L a) :
    AlStepM L (pure (ForInStep.yield ⟨a, b⟩) : Id _) := by sorry

theorem alStepM_done {β : Type} {a : Stepping} {b : β} (h : Al L a) :
    AlStepM L (pure (ForInStep.done ⟨a, b⟩) : Id _) := by sorry

theorem alStepM_yield_var {β : Type} {y : Stepping × β} (h : Al L y.1) : AlStepM L (pure (ForInStep.yield y) : Id _) := by sorry

theorem alStepM_done_var {β : Type} {y : Stepping × β} (h : Al L y.1) : AlStepM L (pure (ForInStep.done y) : Id _) := by sorry

theorem alStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Al L m)
    (hk : ∀ y, Al L y → AlStep L (k y)) : AlStep L (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem alStep_yield {y : Stepping} (h : Al L y) : AlStep L (pure (ForInStep.yield y) : Id _) := by sorry

theorem alStep_done {y : Stepping} (h : Al L y) : AlStep L (pure (ForInStep.done y) : Id _) := by sorry

theorem alStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : AlStep L a) (hb : AlStep L b) :
    AlStep L (if c then a else b) := by sorry

theorem optAl_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptAl L init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAl L y.1 → OptAlStep L (f a y)) :
    OptAl L (Id.run (forIn l init f)).1 := by sorry

theorem alP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)} {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptAl L (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptAl L y.1 → AlP L (k y)) :
    AlP L (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optAlStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Al L x) :
    OptAlStep L (pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optAlStep_yield_none {β : Type} {c : β} : OptAlStep L (pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optAlStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptAl L o) :
    OptAlStep L (pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optAl_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAl L o) (hr : o = some r) :
    AlP L (pure r : Id (Bool × Stepping)) := by sorry

theorem optAl_none : OptAl L none := by sorry

theorem al_emit' {st : Stepping} {f : Effect} (h : Al L st) : Al L (emit st f).2 := by sorry

theorem al_oweFailedFrom {x : Stepping} {«from» : Nat} {id : String} {why : FailedInput} (h : Al L x) :
    Al L { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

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
  if pred == some ``_root_.ProgressLine.Workflow.OptAl then
    evalTactic (← `(tactic| first | exact optAl_none | apply optAl_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.AlStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply alStepM_done_var; assumption | apply alStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply alStepM_yield_var; assumption | apply alStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptAlStep then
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
      if pred == some ``_root_.ProgressLine.Workflow.Al then `(tactic| first | apply al_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.AlP then `(tactic| first | apply alP_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.AlStep then `(tactic| first | apply alStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.AlP then `(tactic| first | apply alP_bind | apply alP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.AlStep then `(tactic| apply alStep_bind)
        else `(tactic| first | apply al_bind | apply al_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply al_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply al_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.AlP then `(tactic| apply alP_run) else `(tactic| apply al_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.AlStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply alStep_yield)
          | _ => `(tactic| apply alStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.AlP then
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
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Al c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "al_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| first | apply al_update | apply al_oweFailedFrom)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Al c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "al_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

theorem Al.tellEnded {st : Stepping} {n : Notice} (h : Al L st) : Al L (tellEnded st n) := by sorry

theorem Al.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Al L st) : Al L (owe st k o) := by sorry

theorem Al.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Al L st) :
    Al L (mootOwed st m by_) := by sorry

theorem Al.forgetRunningAgent {st : Stepping} {task : String} (h : Al L st) : Al L (forgetRunningAgent st task) := by sorry

theorem Al.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Al L st) :
    Al L (rememberRunningAgent st t step claim) := by sorry

theorem Al.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Al L st) :
    Al L (rememberHeldRetroAgent st task) := by sorry

theorem Al.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Al L st) :
    Al L (setAgentWaitFailure st episode failed) := by sorry

theorem Al.removeAgentWait {st : Stepping} {i : Nat} (h : Al L st) : Al L (removeAgentWait st i) := by sorry

theorem Al.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Al L st) :
    Al L (mootAgentWait st i by_) := by sorry

theorem Al.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Al L st) :
    Al L (mootAgentTask st task by_) := by sorry

theorem Al.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Al L st) :
    Al L (waitAgent st t step start since) := by sorry

theorem Al.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Al L st) :
    Al L (closeOwed st m outcome) := by sorry

theorem Al.spend {st : Stepping} {r : Report} (h : Al L st) : Al L (spend st r) := by sorry

theorem Al.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Al L st) :
    Al L (tellPullRequestAtAnotherHead st t c pr) := by sorry

theorem Al.tellInputHead {st : Stepping} {input source verdict head : String} (h : Al L st) :
    Al L (tellInputHead st input source verdict head) := by sorry

theorem Al.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Al L st) :
    Al L (queueAttestationRead st s' t) := by sorry

theorem Al.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Al L st) :
    Al L (keepAttestations st ti r kept) := by sorry

theorem Al.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Al L st) :
    Al L (tellLateReview st ti entry c row) := by sorry

theorem Al.waitAttestation {st : Stepping} {ti : Nat} (h : Al L st) : Al L (waitAttestation st ti) := by sorry

theorem Al.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Al L st) :
    Al L (mergerCompleted st r entry) := by sorry

theorem Al.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Al L st) :
    Al L (holdRetro st ti t hold n) := by sorry

theorem Al.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Al L st) : Al L (awaitChildren st ti t mb c n) := by sorry

theorem Al.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Al L st) :
    Al L (holdsStart st t mb c n).2 := by sorry

theorem Al.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Al L st) :
    Al L (tellStuckMergeState st t row r) := by sorry

theorem Al.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Al L st) : Al L (tellReviewerOnce st t row other kind words) := by sorry

theorem Al.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Al L st) : Al L (openRound st ti w) := by sorry

theorem Al.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Al L st) :
    Al L (stuckRound st t row before r) := by sorry

theorem Al.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Al L st) :
    Al L (tellRejection st t row other) := by sorry

theorem Al.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Al L st) :
    Al L (approveAttestation st t row).2 := by sorry

theorem Al.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Al L st) :
    Al L (rejectedAttestation st t row).2 := by sorry

theorem Al.finishPass {st : Stepping} (h : Al L st) : Al L (finishPass st) := by sorry

theorem Al.finishRounds {st : Stepping} : ∀ {n : Nat}, Al L st → Al L (finishRounds n st)
  := by sorry

theorem Al.finishAttested {st : Stepping} (h : Al L st) : Al L (finishAttested st) := by sorry

theorem Al.mergeAttested {st : Stepping} {ti : Nat} (h : Al L st) : Al L (mergeAttested st ti).2 := by sorry

theorem Al.passAttested {st : Stepping} {ti : Nat} (h : Al L st) : Al L (passAttested st ti).2 := by sorry

theorem Al.rejoinAttester {st : Stepping} {ti : Nat} (h : Al L st) : Al L (rejoinAttester st ti) := by sorry

theorem Al.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Al L st) : Al L (takeMerge st t line claim n) := by sorry

theorem Al.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Al L st) :
    Al L (enterReady st t step claim mb c reason n fromAgent failed) := by sorry

theorem Al.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Al L st) : Al L (enter st t mb c reason n) := by sorry

theorem Al.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Al L st) :
    Al L (moveOn st ti c n w) := by sorry

theorem Al.reenterReview {st : Stepping} {ti : Nat} (h : Al L st) : Al L (reenterReview st ti) := by sorry

theorem Al.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Al L st) : Al L (returnInput st id place why c) := by sorry

theorem Al.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Al L st) : Al L (returnInputs st ids base c) := by sorry

theorem Al.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Al L st) :
    Al L (returnAttested st ti c).2 := by sorry

theorem Al.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Al L st) : Al L (returnWork st ti rt c reason n w) := by sorry

theorem Al.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Al L st) : Al L (settleRound st ti row before at' c n w) := by sorry

theorem Al.settlePass {st : Stepping} (h : Al L st) : Al L (settlePass st) := by sorry

theorem Al.settleAttestations {st : Stepping} (h : Al L st) : Al L (settleAttestations st) := by sorry

/-! ## Every report's effects numbered from the allocator on -/

/-- The step's effects are numbered one after another from `s.lastEffect + 1`, and its allocator holds the last
number given. Arithmetic wraps; this does not assert freshness against earlier live effects. -/
def Numbered (s : State) (out : State × List Effect) : Prop := chainOk s.lastEffect out.2 out.1.lastEffect = true

instance (s : State) (out : State × List Effect) : Decidable (Numbered s out) := by
  unfold Numbered; infer_instance

theorem numbered_refuse {s : State} {st : Stepping} {status : Int64} {code w : String} (h : Al s.lastEffect st) :
    Numbered s (refuse st status code w) := by sorry

theorem al_takenWith {s : State} {t : Core.Time} {r : Report} {row : Row} : Al s.lastEffect (takenWith s t r row) := by sorry

theorem Reach.al {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Al s.lastEffect st := by sorry

theorem report_numbered (s : State) (t : Core.Time) (r : Report) : Numbered s (report s t r) := by sorry

/-! ## Group 4: an attesting plan's pass the merge's gate lets through -/

theorem passRecorded_unchanged (st : Stepping) (ti : Nat) (h : (passRecorded st ti).2 = false) :
    (passRecorded st ti).1 = st.s.tasks.getD ti default ∧ (st.s.tasks.getD ti default).wait = "" := by sorry

theorem attestFrame_putTask (st : Stepping) (j : Nat) (x : Task) (hx : x.«at» = (st.s.tasks.getD j default).«at») :
    AttestFrame st { st with s.tasks := putTask st.s.tasks j x } := by sorry

/-- A pass the gate lets through: the gate's stepping keeps every run, owed task, key and time, every task at its
place, emits only tells and attestation reads, and leaves T at its place with its wait left. -/
theorem passGate_through {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (hj : j < st.s.tasks.length)
    (hat : t.«at» = (st.s.tasks.getD j default).«at»)
    (hch : ch = false → t = st.s.tasks.getD j default ∧ t.wait = "") (h : (passGate st j ls t ch).1 = false) :
    AttestFrame st (passGate st j ls t ch).2 ∧ ((passGate st j ls t ch).2.s.tasks.getD j default).wait = "" ∧
      ((passGate st j ls t ch).2.s.tasks.getD j default).«at» = t.«at» := by sorry

theorem passAttested_through {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length)
    (h : (passAttested st ti).1 = false) :
    AttestFrame st (passAttested st ti).2 ∧ ((passAttested st ti).2.s.tasks.getD ti default).wait = "" ∧
      ((passAttested st ti).2.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by sorry

/-- A pass the gate lets through finishes the task or enters its next step, its run ending as `w` says. -/
theorem moveOn_through {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : (passAttested st ti).1 = false) :
    let B := (passAttested st ti).2
    let T := B.s.tasks.getD ti default
    let e : Effect := { (default : Effect) with kind := EffectEndStep, step := workedEnd w }
    moveOn st ti c n w =
      if T.«at» + 1 > Int64.ofNat T.line.length then
        (emit (tellEnded { forgetRunningAgent B T.id with
          s.tasks := B.s.tasks.set ti { T with state := doneState B.s T } } n) e).2
      else
        (emit (enter { B with s.tasks := B.s.tasks.set ti { T with «at» := T.«at» + 1 } }
          { T with «at» := T.«at» + 1 } false c "" n) e).2 := by sorry

/-- The task the review round reads once rule 17 took the report (its attestations kept). -/
def reviewTask (s : State) (t : Core.Time) (r : Report) : Task := (takenSt s t r).s.tasks.getD (Case.index s r) default

/-- The review's attestation of its inputs (doc.go "The review round": an approval records a pass of each input). -/
def reviewApproves (s : State) (t : Core.Time) (r : Report) : Bool × Stepping :=
  approveAttestation (takenSt s t r) (reviewTask s t r) (completedRow s t r)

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
    GateLets s t r ↔ (passAttested (passBase s t r) (Case.index s r)).1 = false := by sorry

/-- A pass on an attesting plan: of a plan, a retro, an implementation, a test or a step, or a review round the
reviewer approves whose attestation of its inputs holds. -/
def PassingStep (s : State) (t : Core.Time) (r : Report) : Prop :=
  Case.stands s r = Planning ∨ Case.stands s r = Retro ∨
  Case.stands s r = Implementing ∧ appliesImplementation s.pullRequest = true ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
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
    (b.getD i default).id = (a.getD i default).id := by sorry

theorem ids_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) : b.map (·.id) = a.map (·.id) := by sorry

theorem passBase_attests (hc : Case.current s r = true) (ha : s.attests = true) :
    (passBase s t r).s.runs = s.runs ∧ (passBase s t r).s.owed = owedLeft s r ∧
    (passBase s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (passBase s t r).s.movedAt = t ∧ (passBase s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (passBase s t r).s.tasks := by sorry

/-- The stepping a pass moves on from is rule 17's taken state on an attesting plan, an approval's attestation kept. -/
theorem passBase_attestTaken (hc : Case.current s r = true) (ha : s.attests = true) :
    AttestTaken s t r (passBase s t r).s := by sorry

theorem settleRound_approvedK {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord}
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundApproved) :
    settleRound st ti row before at' c n w =
      if (approveAttestation st (st.s.tasks.getD ti default) row).1 = true then
        moveOn (approveAttestation st (st.s.tasks.getD ti default) row).2 ti c n w
      else openRound (approveAttestation st (st.s.tasks.getD ti default) row).2 ti w := by sorry

theorem afterTaken_passBase (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false) (hp : PassingStep s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r
      (moveOn (passBase s t r) (Case.index s r) (carried s t r) (ended s t r) (worked s t r))) := by sorry

/-- Clause 7 on an attesting plan: a valid pass of a plan, a retro, an implementation, a test or a step that the
merge's gate lets through moves T on. -/
theorem clause7_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r) (hp : PassingStep s t r)
    (hg : GateLets s t r) : AttestAdvances s t r (report s t r) := by sorry

theorem same_ne {effs l : List Effect} (h : Same effs l) (hl : l ≠ []) : effs ≠ [] := by sorry

theorem stamped_ne {l : List Effect} (last : Core.EffectID) (h : l ≠ []) : stamped last l ≠ [] := by sorry

theorem entryOutput_ne {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {before suffix : List Effect}
    {s' : State} {effs : List Effect} (h : EntryOutput next last ra before suffix s' effs) (hn : suffix ≠ []) :
    effs ≠ [] := by sorry

theorem entersFrom_ne {B : Stepping} {T' : Task} {s : State} {t : Core.Time} {r : Report}
    {s' : State} {effs tail : List Effect} {mb : Bool} {reason : String}
    (hE : EntersFrom B s t r s' effs T' mb reason tail) (hn : tail ≠ []) : effs ≠ [] := by sorry

/-- A move on emits: the phase-finished notice or the owed task, and the run's end. -/
theorem movesOnFrom_ne {B : Stepping} {T : Task} {s : State} {t : Core.Time} {r : Report} {w : StepRecord}
    {s' : State} {effs : List Effect} (h : MovesOnFrom B T s t r w s' effs) : effs ≠ [] := by sorry

theorem advancesFrom_ne {B : Stepping} {T : Task} {s : State} {t : Core.Time} {r : Report} {s' : State}
    {effs : List Effect} (h : AdvancesFrom B T s t r s' effs) : effs ≠ [] := by sorry

end



/-! ## Attesting plans: the reports that move no task, and those of a phase their task left -/

/-- What the settle of the attestations does to the stepping `pre` it settles into `out` (doc.go rule 17, "Last,
whatever r moved, the attestations settle"): it only appends effects, and each task is as `pre` left it, made done,
or, waiting for attestation or not implementing, waits for attestation or has its run ended, its attester rejoined, or
its review's start owed or held again (R13's stale-pass rerun, LEGION 2026-12-18 08:34Z) by an emitted effect. -/
def SettleFacts (pre : Stepping) (out : State × List Effect) : Prop :=
  out.1.tasks.map (·.id) = pre.s.tasks.map (·.id) ∧
  ∃ m, out.2 = pre.effects ++ m ∧
    ∀ j, out.1.tasks.getD j default = pre.s.tasks.getD j default ∨
         out.1.tasks.getD j default = { pre.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
         (((pre.s.tasks.getD j default).wait = WaitAttestation ∨ implements (pre.s.tasks.getD j default) = false) ∧
          ((out.1.tasks.getD j default).wait = WaitAttestation ∨
           ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (pre.s.tasks.getD j default).id) ∨
                    (f.kind = EffectJoin ∧ f.join.task = (pre.s.tasks.getD j default).id) ∨
                    ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                      f.owe.task = (pre.s.tasks.getD j default).id)))

theorem settleFacts_of {pre : Stepping} {out : State × List Effect} (hS : Settles pre out)
    (hN : (pre.s.tasks.map (·.id)).Nodup) : SettleFacts pre out := by sorry

theorem nodup_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) (hN : (a.map (·.id)).Nodup) :
    (b.map (·.id)).Nodup := by sorry

section
variable {s : State} {t : Core.Time} {r : Report}

theorem takenSt_frame (hc : Case.current s r = true) (ha : s.attests = true) :
    (takenSt s t r).s.runs = s.runs ∧ (takenSt s t r).s.owed = owedLeft s r ∧
    (takenSt s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (takenSt s t r).s.movedAt = t ∧ (takenSt s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (takenSt s t r).s.tasks := by sorry

/-- Group 4 and a report that left its phase, on any plan: the outcome of clause 10 before the attestations settle,
then they settle. -/
theorem clause_left_any (hT : Taken s r) (hnc : ¬ Current s r) :
    (MergerCompletes s r → ∃ pre : Stepping, Settles pre (report s t r) ∧ MergerOutcome s t r pre.s pre.effects) ∧
    (¬ MergerCompletes s r → ∃ pre : Stepping, Settles pre (report s t r) ∧ LeftOutcome s t r pre.s pre.effects) := by sorry

/-- Nothing moves but `notices`: the stepping before the settle is rule 17's taken state on an attesting plan
(`AttestTaken`: the key applied, the row written, `movedAt` the time, the run's owed tasks closed, the evidence kept,
`T`'s joined head and inputs, every other field as it was, MergerOwed, Receipts and the agent waits among them), no
task moved, and after the closes `notices` and the read of the merge state a deferred technical read asks; then the
attestations settle, which (the tasks' ids distinct) only append effects and move a task only as `SettleFacts`
states. -/
def StaysAttestWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) (notices : List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧ AttestTaken s t r pre.s ∧
    pre.s.movedAt = t ∧ pre.s.runs = s.runs ∧ pre.s.owed = owedLeft s r ∧ NoTaskMoves s.tasks pre.s.tasks ∧
    Same pre.effects (closes s r ++ notices ++ readMerge s t r) ∧
    ((s.tasks.map (·.id)).Nodup → SettleFacts pre out)

/-- `StaysAttestWith` with the copy's settle (`Settles`). -/
abbrev StaysAttest := StaysAttestWith Settles

/-- `AttestTaken` but for the told records (LEGION's reviewer tell of 2026-12-17 22:48Z writes one). -/
def AttestTakenTold (s : State) (t : Core.Time) (r : Report) (s' : State) : Prop :=
  ∃ L ev told, s' = { TakenState s t r L with evidence := ev, tasks := joinedTasks s r, told }

/-- Nothing moves but the reviewer's tell (LEGION 2026-12-17 22:48Z (i)(b), (iii), (iv) and 22:52Z): as
`StaysAttestWith` with no notice, but the stepping before the settle may hold a told record more, and after the closes
comes the reviewer's tell (`ReviewerTells`: at most one role message, to the reviewer's role). -/
def StaysToldAttestWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧ AttestTakenTold s t r pre.s ∧
    pre.s.movedAt = t ∧ pre.s.runs = s.runs ∧ pre.s.owed = owedLeft s r ∧ NoTaskMoves s.tasks pre.s.tasks ∧
    (∃ l, Same pre.effects (closes s r ++ l ++ roundOf s t r ++ readMerge s t r) ∧ ReviewerTells l) ∧
    ((s.tasks.map (·.id)).Nodup → SettleFacts pre out)

/-- `StaysToldAttestWith` with the copy's settle (`Settles`). -/
abbrev StaysToldAttest := StaysToldAttestWith Settles

theorem keepAttestations_fields (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.owner = st.s.owner ∧ (keepAttestations st ti r kept).s.issue = st.s.issue ∧
    (keepAttestations st ti r kept).s.implementer = st.s.implementer ∧
    (keepAttestations st ti r kept).s.pullRequest = st.s.pullRequest := by sorry

theorem takenSt_fields (hc : Case.current s r = true) (ha : s.attests = true) :
    (takenSt s t r).s.owner = s.owner ∧ (takenSt s t r).s.issue = s.issue ∧
    (takenSt s t r).s.implementer = s.implementer ∧ (takenSt s t r).s.pullRequest = s.pullRequest := by sorry

/-- A current report on an attesting plan whose step leaves a stepping `X` that keeps the taken step's frame as it
is but for `notices`. -/
theorem stays_attest_from {notices : List Effect} {X : Stepping} (hv : Valid s r)
    (hret : (Case.stands s r == Retro) = false)
    (k1 : X.s.runs = s.runs) (k2 : X.s.owed = owedLeft s r)
    (k3 : AttestTaken s t r X.s) (k4 : X.s.movedAt = t)
    (k5 : X.effects = closes s r) (k6 : NoTaskMoves s.tasks X.s.tasks)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll X notices))) :
    StaysAttest s t r (report s t r) notices := by sorry

theorem stays_attest {notices : List Effect} (hv : Valid s r) (ha : s.attests = true)
    (hret : (Case.stands s r == Retro) = false) (hst : (Case.stands s r == StepPhase) = false)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll (takenSt s t r) notices))) :
    StaysAttest s t r (report s t r) notices := by sorry

/-- A current report on an attesting plan whose step leaves a stepping `X` that keeps the taken step's frame, then
tells only the reviewer (`TellsOnly`), then opens the round (`roundOf`, LEGION 2026-12-17 23:07Z). -/
theorem stays_told_attest_from {X Y : Stepping} (hv : Valid s r)
    (hret : (Case.stands s r == Retro) = false)
    (k1 : X.s.runs = s.runs) (k2 : X.s.owed = owedLeft s r)
    (k3 : AttestTaken s t r X.s) (k4 : X.s.movedAt = t)
    (k5 : X.effects = closes s r) (k6 : NoTaskMoves s.tasks X.s.tasks) (hY : TellsOnly X Y)
    (h : afterTaken s t r = readStep s t r (rateStep s t r (emitAll Y (roundOf s t r)))) :
    StaysToldAttest s t r (report s t r) := by sorry

/-- Group 5 on an attesting plan: a held implementation moves no task and tells the owner the pull request is at
another head. -/
theorem clause_held_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hh : HeldImplementation s r) : StaysAttest s t r (report s t r) [missingNotice s r] := by sorry

/-- A valid report on an attesting plan that moves nothing: an implementation held while its pull request can still
change, a test or step with neither verdict, a review round still open, or a phase with no move. -/
def StillAttest (s : State) (t : Core.Time) (r : Report) : Prop :=
  Case.stands s r = Implementing ∧ appliesImplementation s.pullRequest = false ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict ≠ VerdictPass ∧ r.verdict ≠ VerdictFail ∨
  Case.stands s r = Reviewing ∧
    (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundOpen ∨
  Case.stands s r ≠ Planning ∧ Case.stands s r ≠ Retro ∧ Case.stands s r ≠ Implementing ∧
    Case.stands s r ≠ Testing ∧ Case.stands s r ≠ StepPhase ∧ Case.stands s r ≠ Reviewing

instance (s : State) (t : Core.Time) (r : Report) : Decidable (StillAttest s t r) := by
  unfold StillAttest; infer_instance

/-- On an attesting plan, a valid report that moves nothing (`StillAttest`): nothing moves, nothing is told, and an
open review round opens the round (LEGION 2026-12-17 23:07Z). -/
theorem clause_still_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hs : StillAttest s t r) : StaysAttest s t r (report s t r) (roundOf s t r) := by sorry

def attestingRound (s : State) (t : Core.Time) (r : Report) : Round :=
  reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t

def AttestingStuckToldBefore (s : State) (t : Core.Time) (r : Report) : Prop :=
  let rd := attestingRound s t r
  if rd.cause = .stuckMergeState then toldBefore (takenSt s t r).s (completedRow s t r) rd = true
  else stuckOtherSends (takenSt s t r) (completedRow s t r)
    (reviewRound s (Case.task s r) (Case.row s r) t) rd = false

def AttestingStuckTells (s : State) (t : Core.Time) (r : Report) : Prop :=
  let rd := attestingRound s t r
  if rd.cause = .stuckMergeState then toldBefore (takenSt s t r).s (completedRow s t r) rd = false
  else stuckOtherSends (takenSt s t r) (completedRow s t r)
    (reviewRound s (Case.task s r) (Case.row s r) t) rd = true

/-- On an attesting plan, the reviewer's completion whose round is stuck: what clause 11 states, before the
attestations settle, then they settle. The stepping before the settle is rule 17's taken state on an attesting plan
(`AttestTaken`) but for the decisions the stuck round marks (doc.go:744-755, `RowsMarked`, `LinkedMarked`) and the last
effect id: every other field is as it was, MergerOwed, Receipts and the agent waits among them (doc.go:112-113). -/
def StuckAttestWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧
    (∃ L ev rows linked,
      pre.s = { TakenState s t r L with evidence := ev, tasks := joinedTasks s r, rows := rows, linked := linked } ∧
      RowsMarked s t r rows ∧ LinkedMarked s.linked linked) ∧
    pre.s.movedAt = t ∧ pre.s.runs = s.runs ∧ pre.s.owed = owedLeft s r ∧ NoTaskMoves s.tasks pre.s.tasks ∧
    (∃ l, Same pre.effects (closes s r ++ l ++ roundOf s t r ++ readMerge s t r) ∧
      (∀ f ∈ l, StuckTell (takenSt s t r).s (reviewTask s t r) f) ∧
      (AttestingStuckToldBefore s t r → l = []) ∧
      (AttestingStuckTells s t r → ∃ f ∈ l, IsStuckNotice (takenSt s t r).s (reviewTask s t r) f)) ∧
    ((s.tasks.map (·.id)).Nodup → SettleFacts pre out)

/-- `StuckAttestWith` with the copy's settle (`Settles`). -/
abbrev StuckAttest := StuckAttestWith Settles

/-- On an attesting plan, the reviewer's completion whose round is stuck tells only the reviewer's message and the
owner's review-stuck notice; no task moves. -/
theorem clause_stuck_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hR : Case.stands s r = Reviewing)
    (hround : (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome = .roundStuck) :
    StuckAttest s t r (report s t r) := by sorry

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
23:07Z) and tells nothing else but read_merge_state. -/
theorem clause_defer_attest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hd : DeferredRoundAttest s t r) : StaysAttest s t r (report s t r) (roundOf s t r) := by sorry

end



/-! ## Attesting plans: a fail -/

/-- The review's rejection of its round, recorded on the attesting plan (`rejectedAttestation`). -/
def reviewRejects (s : State) (t : Core.Time) (r : Report) : Bool × Stepping :=
  rejectedAttestation (takenSt s t r) (reviewTask s t r) (completedRow s t r)

theorem keepAttestations_attests (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.attests = st.s.attests := by sorry

section
variable {s : State} {t : Core.Time} {r : Report}

theorem returnWork_returned {st st' : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : returnAttested st ti c = (true, st')) :
    returnWork st ti rt c reason n w =
      if (st.s.tasks.getD ti default).wait == WaitAttestation then st'
      else (emit st' { (default : Effect) with
        kind := EffectEndStep
        step := { w with result := ResultFailed } }).2 := by sorry

theorem returnWork_returned_shape {st st' : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : returnAttested st ti c = (true, st')) :
    ∃ last, (returnWork st ti rt c reason n w).s = { st'.s with lastEffect := last } ∧
      (returnWork st ti rt c reason n w).effects = st'.effects ++
        (if (st.s.tasks.getD ti default).wait == WaitAttestation then []
         else [{ endStepOf { w with result := ResultFailed } with id := st'.s.lastEffect + 1 }]) := by sorry

theorem settleRound_rejectedK {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord}
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundRejected) :
    settleRound st ti row before at' c n w =
      if (rejectedAttestation st (st.s.tasks.getD ti default) row).1 = true then
        returnWork (rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti 0 c
          (reviewRound st.s (st.s.tasks.getD ti default) row at').body n w
      else openRound (tellRejection (rejectedAttestation st (st.s.tasks.getD ti default) row).2
        (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at').other) ti w := by sorry

end



/-! ## Attesting plans: the return of a fail -/

/-- The return of a valid fail from the stepping `B` (doc.go "To return"): `T` returns to its place (`targetOf`), its
pass count raised, and the place entered moved back. -/
def ReturnsFrom (B : Stepping) (i : Nat) (rt : Int64) (reason : String) (s : State) (t : Core.Time)
    (r : Report) (s' : State) (effs : List Effect) : Prop :=
  let T := B.s.tasks.getD i default
  let n := targetOf T rt
  let tail := endStepOf { worked s t r with result := ResultFailed, returnedTo := n } :: rated s t r ++ readMerge s t r
  EntersFrom B s t r s' effs { T with wait := "", «at» := n, pass := T.pass + 1 } true reason tail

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
request, `revocable`) or has no implementing place stays as it is. Else it moves to its last implementing place,
running, its wait cleared and its pass count raised, and that place is entered moved back with no notice told
(`Entry`, whose cases are the owe, the agent wait, the children wait, the retro hold and the merge). Of that entry's
effects only the last `owe_task` or `await_agent` of the input changes, to carry why it failed (`FailureMark`). The
allocator and the agent waits are left to the effects.
-/
def InputReturn (B : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (s' : State) (effs : List Effect) : Prop :=
  let k := (taskIndex B.s.tasks id).1
  let input := B.s.tasks.getD k default
  let moved := { input with «at» := lastImplementation input, state := TaskRunning, wait := "",
                            pass := input.pass + 1 }
  let why : FailedInput := { task := t.id, place := t.«at», input := id, head := input.passedHead,
                             reviewHead := row.decision.head, reviewBody := row.decision.body }
  (revocable input = false ∨ lastImplementation input = 0 → s' = B.s ∧ effs = B.effects) ∧
  (revocable input = true → lastImplementation input ≠ 0 →
    ∃ s1 entered,
      Entry B k moved true carried "" default [] s1 (B.effects ++ entered) ∧
      FailureMark (B.effects ++ entered) effs B.effects.length id why ∧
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
        Same l (rated s t r ++ readMerge s t r)

/-- `ReturnsInputsWith` with the copy's settle (`Settles`). -/
abbrev ReturnsInputs := ReturnsInputsWith Settles

theorem taskIndex_getD_self {l : List Task} {id : String} (hne : l ≠ []) :
    (taskIndex l (l.getD (taskIndex l id).1 default).id).1 = (taskIndex l id).1 ∧ (taskIndex l id).1 < l.length := by sorry

theorem returnedInput_id (s : State) (id : String) :
    (returnedInput s id).id = (s.tasks.getD (taskIndex s.tasks id).1 default).id := by sorry

theorem tellState_emit {st p : Stepping} {e : Effect} {told' : Told}
    (h : (∃ told L, p.s = { st.s with told, lastEffect := L }) ∧ p.«at» = st.«at») :
    (∃ told L, (emit { p with s.told := putTold p.s.told told' } e).2.s = { st.s with told, lastEffect := L }) ∧
      (emit { p with s.told := putTold p.s.told told' } e).2.«at» = st.«at» := by sorry

theorem tellInputHead_state (st : Stepping) (input source verdict head : String) :
    (∃ told L, (tellInputHead st input source verdict head).s = { st.s with told, lastEffect := L }) ∧
      (tellInputHead st input source verdict head).«at» = st.«at» := by sorry

theorem failedTells_state (st : Stepping) (t : Task) (l : List String) :
    (∃ told L, (failedTells st t l).s = { st.s with told, lastEffect := L }) ∧
      (failedTells st t l).«at» = st.«at» := by sorry

/-- `waitAttestation` puts the task waiting at its index and withdraws, as `WithdrawsAt`, the starts still owed at its
place, emitting their moots after the effects it was handed; nothing else of the state changes but the running agents
and the last effect id. -/
theorem waitAttestation_state (st : Stepping) (ti : Nat) :
    (∃ ra L O, (waitAttestation st ti).s = { st.s with
      tasks := st.s.tasks.set ti { st.s.tasks.getD ti default with wait := WaitAttestation }, runningAgents := ra,
      lastEffect := L, owed := O }) ∧
      (∃ moots, (waitAttestation st ti).effects = st.effects ++ moots ∧
        WithdrawsAt (st.s.tasks.getD ti default) st.s.owed (waitAttestation st ti).s.owed moots) ∧
      (waitAttestation st ti).«at» = st.«at» := by sorry

/-- One failed input's return in the copy is the input's return the statement describes. -/
theorem inputReturn_step (p : Stepping) (t : Task) (row : Row) (c : Handoff) (id : String) :
    InputReturn p t row c id (returnInputStep p t row c id).s (returnInputStep p t row c id).effects ∧
      (returnInputStep p t row c id).«at» = p.«at» := by sorry

/-- The copy's returns of the failed inputs are the returns `InputReturns` describes. -/
theorem inputReturns_trace (t : Task) (row : Row) (c : Handoff) (a : Core.Time) :
    ∀ (ids : List String) (p : Stepping), p.«at» = a →
      InputReturns t row c ids { s := p.s, effects := p.effects, «at» := a }
        { s := (returnInputTrace p t row c ids).2.s, effects := (returnInputTrace p t row c ids).2.effects,
          «at» := a }
  := by sorry

section
variable {s : State} {t : Core.Time} {r : Report}

theorem failBase_frame (hc : Case.current s r = true) (ha : s.attests = true) :
    (failBase s t r).s.runs = s.runs ∧ (failBase s t r).s.owed = owedLeft s r ∧
    (failBase s t r).s.applied = putApplied s.applied { key := r.key, report := r.body } ∧
    (failBase s t r).s.movedAt = t ∧ (failBase s t r).effects = closes s r ∧
    NoTaskMoves s.tasks (failBase s t r).s.tasks ∧ (failBase s t r).s.attests = true := by sorry

/-- The fail's base is rule 17's taken state on an attesting plan, a rejection's attestation kept. -/
theorem failBase_attestTaken (hc : Case.current s r = true) (ha : s.attests = true) :
    AttestTaken s t r (failBase s t r).s := by sorry

theorem afterTaken_failAttest (hv : Valid s r) (_ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hF : FailedAttest s t r) :
    afterTaken s t r = readStep s t r (rateStep s t r (returnWork (failBase s t r) (Case.index s r) (failRt s r)
      (carried s t r) (failReason s t r) (ended s t r) (worked s t r))) := by sorry

theorem getD_at_of_noTaskMoves_base {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).«at» = (a.getD i default).«at» := by sorry

/-- A failed attestation returns its inputs before the attestations settle, wherever some input failed: each
revocable failed input goes back, and the task waits for attestation at its place (no rerun at the failing head). -/
theorem clause_inputsReturn (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hF : FailedAttest s t r)
    (himp : implements (failTask s t r) = false)
    (hin : attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [])
    (hf : failedOf (failBase s t r) (Case.index s r) ≠ []) :
    ReturnsInputs s t r (report s t r) := by sorry

/-- A fail that does not return its inputs returns its task, from the given base stepping. -/
theorem returns_from {B : Stepping} {i : Nat} {rt : Int64} {reason : String}
    (hret : returnAttested B i (carried s t r) = (false, B))
    (hidx : (taskIndex B.s.tasks (B.s.tasks.getD i default).id).1 = i) (hlt : i < B.s.tasks.length)
    (hat : (B.s.tasks.getD i default).«at» ≠ 0) (hi : i = Case.index s r) :
    let pre := readStep s t r (rateStep s t r
      (returnWork B i rt (carried s t r) reason (ended s t r) (worked s t r)))
    ReturnsFrom B i rt reason s t r pre.s pre.effects := by sorry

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
theorem failedAttest_at (hf : FailedAttest s t r) : (Case.task s r).«at» ≠ 0 := by sorry

/-- A fail whose inputs `returnAttested` does not return returns its task from the fail's base, then its attestations
settle. -/
theorem normalReturn_of_ret (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hf : FailedAttest s t r)
    (hret : returnAttested (failBase s t r) (Case.index s r) (carried s t r) = (false, failBase s t r)) :
    NormalReturnOutcome s t r (report s t r) := by sorry

theorem clause_normalReturnAttest (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hf : FailedAttest s t r) (hn : NormalReturnAttest s t r) : NormalReturnOutcome s t r (report s t r) := by sorry

/-- A normal return emits the entered task and the run's end. -/
theorem returnsFrom_ne {B : Stepping} {i : Nat} {rt : Int64} {reason : String}
    {s : State} {t : Core.Time} {r : Report} {s' : State} {effs : List Effect}
    (hi : i = Case.index s r) (h : ReturnsFrom B i rt reason s t r s' effs) : effs ≠ [] := by sorry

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
    NormalReturnOutcome s t r (report s t r) := by sorry

end



/-! ## Attesting passes held at any phase -/

/-- The gate holds a passing step of an attesting plan. -/
def GateHoldsAny (s : State) (t : Core.Time) (r : Report) : Prop := ¬ GateLets s t r
instance (s : State) (t : Core.Time) (r : Report) : Decidable (GateHoldsAny s t r) := by
  unfold GateHoldsAny; infer_instance

/-- A pass the gate holds before settling, including the retro rating or deferred merge read. The stepping before the
settle is rule 17's taken state but for what the held pass moves (`HeldTaken`); its attestation wait withdraws the
starts still owed at the task's place (`WithdrawsAt`, LEGION 2026-12-16 17:05Z), whose moots follow the gate's
effects. -/
def HeldAnyOutcomeWith (S : Stepping → State × List Effect → Prop) (s : State) (t : Core.Time) (r : Report)
    (out : State × List Effect) : Prop :=
  ∃ pre : Stepping, S pre out ∧
    HeldTaken s t r pre.s ∧ pre.s.movedAt = t ∧
    pre.s.runs = s.runs ∧ pre.s.tasks.map (·.«at») = s.tasks.map (·.«at») ∧
    (pre.s.tasks.getD (Case.index s r) default).wait = WaitAttestation ∧
    (∃ l moots, Same pre.effects (closes s r ++ l ++ moots ++ heldPassEnd s t r ++ rated s t r ++ readMerge s t r) ∧
      (∀ f ∈ l, f.kind = EffectTell ∨ f.kind = EffectReadInputs) ∧
      WithdrawsAt (Case.task s r) (owedLeft s r) pre.s.owed moots) ∧
    ∃ m, out.2 = pre.effects ++ m ∧ (m ≠ [] ∨ Kept (out.1.tasks.getD (Case.index s r) default))

/-- `HeldAnyOutcomeWith` with the copy's settle (`Settles`). -/
abbrev HeldAnyOutcome := HeldAnyOutcomeWith Settles

section
variable {s : State} {t : Core.Time} {r : Report}

/-- At every phase covered by `PassingStep`, a held gate makes the task wait before settling. -/
theorem clause_heldAny (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hp : PassingStep s t r) (hg : GateHoldsAny s t r) : HeldAnyOutcome s t r (report s t r) := by sorry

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
    (hR : ReviewAttestRefused s t r) : StaysAttest s t r (report s t r) (roundOf s t r) := by sorry

end


theorem joinedOf_line (u : Task) (r : Report) : (joinedOf u r).line = u.line := by sorry

theorem keepAttestations_line (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (hi : ti < st.s.tasks.length) :
    ((keepAttestations st ti r kept).s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line := by sorry

theorem joinedOf_onMain (u : Task) (r : Report) : onMain (joinedOf u r) = onMain u := by sorry

theorem keepAttestations_onMain (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (hi : ti < st.s.tasks.length) :
    onMain ((keepAttestations st ti r kept).s.tasks.getD ti default) =
      onMain (st.s.tasks.getD ti default) := by sorry

/-- The task the review round reads stands on main by its own pull request as the report's task does. -/
theorem reviewTask_onMain (hv : Valid s r) (ha : s.attests = true) :
    onMain (reviewTask s t r) = onMain (Case.task s r) := by sorry

theorem keepAttestations_linked (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.linked = st.s.linked := by sorry

theorem getD_state_of_noTaskMoves_a8 {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).state = (a.getD i default).state := by sorry

theorem getD_at_of_noTaskMoves_a8 {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).«at» = (a.getD i default).«at» := by sorry

/-- The review round reads the same task, pull request and linked requests after attestation keeping. -/
theorem reviewRound_taken (hv : Valid s r) (ha : s.attests = true) :
    reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t = round s t r := by sorry

/-- The rule's round reads the same task, pull request and linked requests after attestation keeping. -/
theorem roundRule_taken (hv : Valid s r) (ha : s.attests = true) :
    RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t =
      RoundRules.roundRule s (Case.task s r) (completedRow s t r) t := by sorry

/-- A review round requests changes, but its rejection of the input attestation does not hold. -/
def ReviewRejectRefused (s : State) (t : Core.Time) (r : Report) : Prop :=
  Case.stands s r = Reviewing ∧
    (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundRejected ∧
    (reviewRejects s t r).1 = false

instance (s : State) (t : Core.Time) (r : Report) : Decidable (ReviewRejectRefused s t r) := by
  unfold ReviewRejectRefused; infer_instance

section
variable {s : State} {t : Core.Time} {r : Report}

/-- A valid rejected review whose input rejection does not hold moves nothing before settlement, and tells the
reviewer once where LEGION's rule says so (2026-12-17 22:48Z (i)(b), (iii), (iv); `tellRejection`). -/
theorem clause_reviewRejectRefused (hv : Valid s r) (ha : s.attests = true) (hnl : ¬ LateReviewed s r)
    (hR : ReviewRejectRefused s t r) : StaysToldAttest s t r (report s t r) := by sorry

end


/-! ## The report clauses on either kind of plan -/

/-- A clause's two outcomes, without excluding either kind of plan. -/
def PlanCases (s : State) (plain attesting : Prop) : Prop :=
  (s.attests = false → plain) ∧ (s.attests = true → attesting)


/-- A passing report on an attesting plan either passes the attestation check or its approved review does not. -/
theorem passingAttest_cases (hv : Valid s r) (ha : s.attests = true) (hp : Passing s t r) :
    PassingStep s t r ∨ ReviewAttestRefused s t r := by sorry

/-- A failing report on an attesting plan either rejects the inputs or its rejected review cannot do so. -/
theorem failedAttest_cases (hv : Valid s r) (ha : s.attests = true) (hf : Failed s t r) :
    FailedAttest s t r ∨ ReviewRejectRefused s t r := by sorry

section
variable {s : State} {t : Core.Time} {r : Report}

theorem clause7_any (hv : Valid s r) (hp : Passing s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ Advances s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ AttestAdvances s t r (report s t r) ∨
       HeldAnyOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) (roundOf s t r)) := by sorry

theorem clause8_any (hv : Valid s r) (hf : Failed s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ Returns s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ NormalReturnOutcome s t r (report s t r) ∨
       ReturnsInputs s t r (report s t r) ∨ StaysToldAttest s t r (report s t r)) := by sorry

/-- LEGION's rule of 2026-12-17 22:52Z and its decision (iii) of 22:48Z on either kind of plan: the rejected review round
of a task whose own pull request merged to main moves nothing and tells the reviewer. On an attesting plan its rejection
of the inputs never holds (`rejectedAttestation`'s first answer), so it is `ReviewRejectRefused`. -/
theorem clauseMergedRejected_any (hv : Valid s r) (hm : MergedRejected s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ StaysTold s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ StaysToldAttest s t r (report s t r)) := by sorry

theorem stillAttest_of_still (hv : Valid s r) (ha : s.attests = true) (hs : Still s t r) : StillAttest s t r := by sorry

theorem clauseHeld_any (hv : Valid s r) (hh : HeldImplementation s r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 [missingNotice s r])
      (LateReviewOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) [missingNotice s r]) := by sorry

theorem clauseStill_any (hv : Valid s r) (hs : Still s t r) :
    PlanCases s (TakenBase s t r (report s t r).1 ∧ Stays s t r (report s t r).1 (report s t r).2 (roundOf s t r))
      (LateReviewOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) (roundOf s t r)) := by sorry

theorem clauseMerger_any (hT : Taken s r) (hnc : ¬ Current s r) (hm : MergerCompletes s r) :
    PlanCases s (MergerOutcome s t r (report s t r).1 (report s t r).2)
      (∃ pre : Stepping, Settles pre (report s t r) ∧ MergerOutcome s t r pre.s pre.effects) := by sorry

theorem clauseLeft_any (hT : Taken s r) (hnc : ¬ Current s r) (hm : ¬ MergerCompletes s r) :
    PlanCases s (LeftOutcome s t r (report s t r).1 (report s t r).2)
      (∃ pre : Stepping, Settles pre (report s t r) ∧ LeftOutcome s t r pre.s pre.effects) := by sorry

theorem clauseStuck_any (hv : Valid s r) (hs : Stuck s t r) :
    PlanCases s (StuckOutcome s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ StuckAttest s t r (report s t r)) := by sorry

theorem clauseDefer_any (hv : Valid s r) (hd : DeferredRound s t r) :
    PlanCases s (DeferOutcome s t r (report s t r).1 (report s t r).2)
      (LateReviewOutcome s t r (report s t r) ∨ StaysAttest s t r (report s t r) (roundOf s t r)) := by sorry

end


/-! ## The statement -/

/-- INFRA-6532 R9 of one answer `out` to a report `r` at time `t` in state `s`. Applied-key retries and write failures
are outside the core: the runner handles them before the core's report step. -/
def ValidReportAdvancesOn (out : State × List Effect) (s : State) (t : Core.Time) (r : Report) : Prop :=
    let s' := out.1
    let effs := out.2
    (InvalidReturnTo r → Refused s 400 "INVALID_RETURN_TO" out) ∧
    (NoRun s r → RepeatsReceipt s r → out = (s, [])) ∧
    (NoRun s r → ¬ RepeatsReceipt s r → Refused s 409 "HANDOFF_NO_RUN" out) ∧
    (StaleAttempt s r → RefusedSpent s r "HANDOFF_STALE_GENERATION" out) ∧
    (AnotherAuthor s r → Refused s 409 "HANDOFF_NOT_THE_STEPS_WORKER" out) ∧
    (StaleEntryAhead s r → ∃ code, Refused s 409 code out) ∧
    (StaleEntryBehind s r → BehindOutcome s r out) ∧
    (Invalid s r → InvalidOutcome s r out) ∧
    (Fenced s r → RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" out) ∧
    (AttestRefused s r → Refused s 409 (AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r
      (Case.current s r) (Case.late s r)) out) ∧
    (Valid s r → Passing s t r →
      PlanCases s (TakenBase s t r s' ∧ Advances s t r s' effs)
        (LateReviewOutcome s t r out ∨ AttestAdvances s t r out ∨
          HeldAnyOutcome s t r out ∨ StaysAttest s t r out (roundOf s t r))) ∧
    (Valid s r → Failed s t r →
      PlanCases s (TakenBase s t r s' ∧ Returns s t r s' effs)
        (LateReviewOutcome s t r out ∨ NormalReturnOutcome s t r out ∨
          ReturnsInputs s t r out ∨ StaysToldAttest s t r out)) ∧
    (Valid s r → HeldImplementation s r →
      PlanCases s (TakenBase s t r s' ∧ Stays s t r s' effs [missingNotice s r])
        (LateReviewOutcome s t r out ∨ StaysAttest s t r out [missingNotice s r])) ∧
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
      StaysAttest s t r out [missingNotice s r]) ∧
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
      ReturnsInputs s t r out) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → FailedAttest s t r →
      EmptyFailedAttest s t r → NormalReturnOutcome s t r out) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → PassingStep s t r →
      GateHoldsAny s t r → HeldAnyOutcome s t r out) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → ReviewAttestRefused s t r →
      StaysAttest s t r out (roundOf s t r)) ∧
    (Valid s r → s.attests = true → ¬ LateReviewed s r → ReviewRejectRefused s t r → StaysToldAttest s t r out) ∧
    (Valid s r → MergedRejected s t r →
      PlanCases s (TakenBase s t r s' ∧ StaysTold s t r s' effs)
        (LateReviewOutcome s t r out ∨ StaysToldAttest s t r out))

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
    (s : State) (t : Core.Time) (r : Report) : ValidReportAdvancesAt stepFn s t r := by sorry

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
    mergeOnlyTask.retroHeldTold = ["old"] := by sorry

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
    ((step busyReview (NewReport 200 (tester VerdictPass))).2.getD 1 default).«open».workLimit = Core.StartBound := by sorry

theorem valid_report_advances_coverage_0 : InvalidReturnTo { planner with returnTo := -1 } := by sorry

theorem valid_report_advances_coverage_3 :
    (NoRun { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }
        { merger with serving := 0 } ∧
      RepeatsReceipt { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }
        { merger with serving := 0 }) ∧
    (NoRun (at_ 1) { planner with serving := 0 } ∧ ¬ RepeatsReceipt (at_ 1) { planner with serving := 0 }) ∧
    StaleAttempt (at_ 1) { planner with serving := 2 } ∧ StaleAttempt (at_ 1) { planner with generation := 4 } := by sorry

theorem valid_report_advances_coverage_4 : AnotherAuthor (at_ 1) { planner with claim := "q" } := by sorry

theorem valid_report_advances_coverage_5a :
    StaleEntryAhead reentered { tester VerdictPass with entry := 3 } ∧
    StaleEntryAhead { reentered with tasks := (at_ 4).tasks } (tester VerdictPass) := by sorry

theorem valid_report_advances_coverage_5b :
    StaleEntryBehind reentered { tester VerdictPass with commit := "h1" } ∧
    StaleEntryBehind
      { reentered with owed := [{ effect := 9, claim := "t", task := "a", place := 3, role := Tester, entry := 2 }] }
      { tester VerdictPass with commit := "h1" } := by sorry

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
    Invalid (at_ 1) { planner with rating := 3 } := by sorry

/-- The merge forward's fence (rule 14a) and the inputs a step attests (rule 14c). -/
theorem valid_report_advances_coverage_6b :
    Fenced { at_ 1 with pullRequest := { (at_ 1).pullRequest with
      mergeForward := { (default : MergeForward) with head := "h2", landed := "h3" } } } { planner with commit := "" } ∧
    AttestRefused (at_ 1) { planner with failedTasks := ["b"] } := by sorry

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
      (stepAt (Case.task (lastTest true) lastTester) 3).1.phase = Accepting) := by sorry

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
      claimOf ownersRetro { task with «at» := 5, ownersRetro := true } 5 = "own") := by sorry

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
      target auditing (auditor VerdictFail) = 1) := by sorry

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
    ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 3 default).step.returnedTo = 1 := by sorry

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
    ((step noInputs (NewReport 200 noInputsTester)).2.getD 3 default).step.returnedTo = 1 := by sorry

/-! The runner handles applied-key retries before the core; the former `n3_applied_retry_changes_nothing`
core-step witness does not apply to main's report step. -/

/-- A merger's repeated receipt is refused, and a later repeat is refused the same way. -/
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
        (fun f => (f.kind, f.refuse.code))) = [(EffectRefuse, "HANDOFF_ALREADY_RECORDED")] := by sorry

end Coverage



section Coverage

open Witness

/-- Group 5: an implementer's completion the route read no pull request for, while the pull request is open at
another head, is held. -/
theorem valid_report_advances_coverage_9 :
    Valid (at_ 2) { implementer with gitHubUnread := true, commit := "h9" } ∧
    HeldImplementation (at_ 2) { implementer with gitHubUnread := true, commit := "h9" } := by sorry

/-- A valid report that moves nothing: an implementation with no pull request known yet, held as on main (LEGION
2026-12-18 09:36Z), and a test with no verdict. An implementation whose own pull request is closed without merging is
refused HANDOFF_NO_PULL_REQUEST, and the copy answers with that one refusal. -/
theorem valid_report_advances_coverage_9b :
    (Valid { at_ 2 with pullRequest := default } implementer ∧
      Still { at_ 2 with pullRequest := default } 200 implementer) ∧
    (AttestRefused { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } } implementer ∧
      ((step { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } }
        (NewReport 200 implementer)).2.map fun f => f.refuse.code) = ["HANDOFF_NO_PULL_REQUEST"]) ∧
    (Valid (at_ 3) (tester "") ∧ Still (at_ 3) 200 (tester "")) := by sorry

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
        unId (endStepOf { worked gated 200 (tester VerdictPass) with result := ResultPassed })] := by sorry

/-- Group 4: the merger's completion at verifying while the issue waits for it; and a report of a phase its task
left. -/
theorem valid_report_advances_coverage_10 :
    (Taken verifying merger ∧ ¬ Current verifying merger ∧ MergerCompletes verifying merger) ∧
    (Taken (at_ 3) implementer ∧ ¬ Current (at_ 3) implementer ∧ ¬ MergerCompletes (at_ 3) implementer) := by sorry

/-- Task `a` at reviewing, its reviewer's row already completed at the head `h2` with no decision. -/
def stuckAgain : State :=
  { reviewing default with
    rows := [{ (default : Row) with
      task := "a", place := 4, role := Reviewer, completed := 100, commit := "h2", record := "rec", version := 1,
      report := "{}", claim := "v", session := "s" }] }

/-- Group 2: a reviewer's approval of other code is stuck and tells the owner; a round stuck the same way it was
before the completion tells nothing. -/
theorem valid_report_advances_coverage_11 :
    (Valid (reviewing { approved with head := "h1" }) reviewer ∧
      Stuck (reviewing { approved with head := "h1" }) 200 reviewer ∧
      StuckTells (reviewing { approved with head := "h1" }) 200 reviewer) ∧
    (Valid stuckAgain reviewer ∧ Stuck stuckAgain 200 reviewer ∧ StuckToldBefore stuckAgain 200 reviewer) := by sorry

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
      [EffectLateReview, EffectReadInputs, EffectJoin] := by sorry

/-- Task `a` at reviewing; its pull request open at `h2`, the head GitHub reports conflicting. -/
def conflicting : State :=
  { reviewing default with
    pullRequest := { (reviewing default).pullRequest with conflictingHead := "h2" } }

/-- Group 3: the reviewer's completion at the conflicting head defers a technical read; its round is stuck undecided
on the issue's own pull request, so the step opens the round (LEGION 2026-12-17 23:07Z) and reads the merge state. -/
theorem valid_report_advances_coverage_13 :
    Valid conflicting reviewer ∧ DeferredRound conflicting 200 reviewer ∧
    ((step conflicting (NewReport 200 reviewer)).2.map fun f => f.kind) = [EffectRound, EffectReadMergeState] := by sorry

/-- Group 4: on the attesting plan `gated`, the tester's valid pass at the last step of a task that merges is held
by the merge's gate. -/
theorem valid_report_advances_coverage_14 :
    Valid gated (tester VerdictPass) ∧ gated.attests = true ∧ ¬ LateReviewed gated (tester VerdictPass) ∧
    Case.stands gated (tester VerdictPass) = Testing ∧ GateHolds gated 200 (tester VerdictPass) := by sorry

/-- Clause 15: a taken report's effects (the planner's pass: the owed task, its open, the phase-finished notice, the
run's end) numbered from the allocator on, and a refusal's numbered after an allocator that is not 0. -/
theorem valid_report_advances_coverage_15 :
    Taken (at_ 1) planner ∧ (step (at_ 1) (NewReport 200 planner)).2.length = 4 ∧
    Numbered (at_ 1) (step (at_ 1) (NewReport 200 planner)) ∧
    Numbered { at_ 1 with lastEffect := 7 } (step { at_ 1 with lastEffect := 7 } (NewReport 200 planner)) ∧
    Numbered { at_ 1 with lastEffect := 7 }
      (step { at_ 1 with lastEffect := 7 } (NewReport 200 { planner with returnTo := -1 })) := by sorry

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
      ((step reviewNoMerge (NewReport 200 { reviewer with task := "c" })).1.tasks.map (·.state)) = [TaskPassed]) := by sorry

/-- Clauses 17 and 18: the merger's completion, and a report of a phase its task left, on an attesting plan; a held
implementation on an attesting plan. -/
theorem valid_report_advances_coverage_17 :
    (Taken { verifying with attests := true } merger ∧ ¬ Current { verifying with attests := true } merger ∧
      MergerCompletes { verifying with attests := true } merger) ∧
    (Taken { at_ 3 with attests := true } implementer ∧ ¬ Current { at_ 3 with attests := true } implementer ∧
      ¬ MergerCompletes { at_ 3 with attests := true } implementer) ∧
    (Valid { at_ 2 with attests := true } { implementer with gitHubUnread := true, commit := "h9" } ∧
      ¬ LateReviewed { at_ 2 with attests := true } { implementer with gitHubUnread := true, commit := "h9" } ∧
      HeldImplementation { at_ 2 with attests := true } { implementer with gitHubUnread := true, commit := "h9" }) := by sorry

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
        .roundStuck) := by sorry

/-- Clause 21: on an attesting plan, the reviewer's completion at the head GitHub reports conflicting defers a
technical read, so the step opens the round (LEGION 2026-12-17 23:07Z) and reads the merge state. -/
theorem valid_report_advances_coverage_21 :
    Valid { conflicting with attests := true } reviewer ∧ ¬ LateReviewed { conflicting with attests := true } reviewer ∧
    DeferredRoundAttest { conflicting with attests := true } 200 reviewer ∧
    ((step { conflicting with attests := true } (NewReport 200 reviewer)).2.map fun f => f.kind) =
      [EffectRound, EffectReadMergeState] := by sorry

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
      ((step returnInputsCase (NewReport 200 inputsFailReport)).1.tasks.map (·.«at»)) = [1, 1]) := by sorry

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
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectMoot, EffectJoin] := by sorry

/-- Clause 25: an approved reviewing pass on an attesting plan is held by the gate. -/
theorem valid_report_advances_coverage_25 :
    Valid { reviewing approved with attests := true } reviewer ∧
    Passing { reviewing approved with attests := true } 200 reviewer ∧
    PassingStep { reviewing approved with attests := true } 200 reviewer ∧
    ¬ LateReviewed { reviewing approved with attests := true } reviewer ∧
    GateHoldsAny { reviewing approved with attests := true } 200 reviewer := by sorry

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

/-- Clause 26: a valid approved review whose input attestation does not hold. -/
theorem valid_report_advances_coverage_26 :
    Valid reviewHeadGap reviewHeadGapReport ∧ Passing reviewHeadGap 200 reviewHeadGapReport ∧
    ¬ LateReviewed reviewHeadGap reviewHeadGapReport ∧
    ReviewAttestRefused reviewHeadGap 200 reviewHeadGapReport ∧
    ¬ PassingStep reviewHeadGap 200 reviewHeadGapReport ∧
    ((step reviewHeadGap (NewReport 200 reviewHeadGapReport)).2.map (·.kind)) =
      [EffectRound, EffectReadInputs, EffectJoin] := by sorry

/-- The same heads and inputs, but the reviewer requests changes at h2. -/
def rejectHeadGap : State := { reviewHeadGap with rows :=
  [{ (default : Row) with task := "d", place := 1, role := Reviewer, decision := changes }] }

/-- Clause 27: a valid rejected review whose input rejection does not hold. -/
theorem valid_report_advances_coverage_27 :
    Valid rejectHeadGap reviewHeadGapReport ∧ Failed rejectHeadGap 200 reviewHeadGapReport ∧
    ¬ LateReviewed rejectHeadGap reviewHeadGapReport ∧
    ReviewRejectRefused rejectHeadGap 200 reviewHeadGapReport ∧
    ¬ FailedAttest rejectHeadGap 200 reviewHeadGapReport ∧
    ((step rejectHeadGap (NewReport 200 reviewHeadGapReport)).2.map (·.kind)) =
      [EffectRound, EffectReadInputs, EffectJoin] := by sorry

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

theorem childrenHold_default (st : Stepping) (t : Task) : childrenHold st t (default : Notice).phase = false := by sorry

theorem default_notice_kind : (default : Notice).kind = "" := by sorry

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
    (he : effs = before ++ added) : StartOutput next before added s' effs := by sorry

/-- A start leaves the waits but its own, the issue and the generation. -/
theorem StartFrom.frame {B : Stepping} {j : Nat} {s' : State} {effs : List Effect} (h : StartFrom B j s' effs) :
    s'.agentWaiters = B.s.agentWaiters.take j ++ B.s.agentWaiters.drop (j + 1) ∧ s'.issue = B.s.issue ∧
      s'.generation = B.s.generation := by sorry

set_option maxHeartbeats 4000000 in
/-- What `agentAvailable` makes of the held start `j` it starts from the stepping `B`. -/
theorem starts (B : Stepping) (j : Nat)
    (hf : (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).2 = true) :
    let w := B.s.agentWaiters.getD j default
    let ti := (taskIndex B.s.tasks w.task).1
    let T := B.s.tasks.getD ti default
    let step := (stepAt T T.«at»).1
    let close : Core.Close := { kind := "start", subject := agentWaitSubject B.s.issue w, episode := w.episode,
                                outcome := Core.Started }
    let st1 := removeAgentWait (emit B { (default : Effect) with kind := EffectClose, close }).2 j
    let st2 : Stepping := { st1 with s.tasks := putTask st1.s.tasks ti { T with wait := "" } }
    let H := holdsStart st2 { T with wait := "" } w.start.movedBack w.start.report default
    let S := if H.1 = true then rememberHeldRetroAgent H.2 ({ T with wait := "" } : Task).id
      else enterReady H.2 (H.2.s.tasks.getD ti default) step w.claim w.start.movedBack w.start.report
        w.start.reason default true w.start.failed
    StartFrom B j S.s S.effects := by sorry

/-- The copy's test for passing over the held start `j` fails exactly where the event names a held start that may
start. -/
theorem start_cond (point : Option WorkPoint) (B : State) (j : Nat) (generation : Int64)
    (hg : B.generation = generation) :
    ((B.agentWaiters.getD j default).episode == 0 || (B.agentWaiters.getD j default).generation != generation ||
      invalidAgentWait B (B.agentWaiters.getD j default) != "" ||
      point.any (fun p => p.episode != (B.agentWaiters.getD j default).episode ||
        p.subject != agentWaitSubject B.issue (B.agentWaiters.getD j default)) ||
      !agentWaitReady B j) = false ↔ StartReady B j ∧ Names point B j := by sorry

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
  := by sorry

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
  := by sorry

theorem reconcile_eq (s : State) (at_ : Core.Time) (f : AgentWaiter → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a (q : Stepping) (i : Nat), f a (q, i) =
      if ((q.s.agentWaiters.getD i default).episode != 0) = true then
        if (invalidAgentWait q.s (q.s.agentWaiters.getD i default) != "") = true then
          pure (ForInStep.yield (mootAgentWait q i (invalidAgentWait q.s (q.s.agentWaiters.getD i default)), i))
        else pure (ForInStep.yield (q, i + 1))
      else pure (ForInStep.yield (q, i + 1))) :
    forIn s.agentWaiters (({ s, effects := [], «at» := at_ } : Stepping), 0) f =
      (reconciled s at_, (s.agentWaiters.filter fun w => w.episode == 0 || staleWait s w == "").length) := by sorry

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
    have hst := starts B j (invalidAgentWait_found ((staleWait_eq _ _).symm.trans hready.1.2.2.1))
    dsimp only at hst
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
    step s e = agentAvailable s e.«at» s.generation (some e.point) := by sorry

theorem step_agent_available {s : State} {e : Event} (hk : e.kind = EventAgentAvailable) :
    step s e = agentAvailable s e.«at» e.agentGeneration none := by sorry

/-- A start's work point (doc.go "A held start", INFRA-6532 R7): where the issue lingers the step does nothing; else
it is the starting pass over the held starts from the state as it is, naming only the work point's start. -/
theorem start_point (s : State) (e : Event) (hk : e.kind = EventWorkPoint) (hp : e.point.kind = "start") :
    (s.lingers = true → step s e = (s, [])) ∧
    (s.lingers = false → StartPass (some e.point) s.agentWaiters.length 0 { s, effects := [], «at» := e.«at» }
      { s := (step s e).1, effects := (step s e).2, «at» := e.«at» }) := by sorry

/-- An agent-available fact of the state's generation (doc.go "AgentAvailable reconciles retained starts", INFRA-6532
R7): the stale held starts withdrawn (`reconciled`); then, where the issue does not linger, the starting pass over
the held starts left, naming every one. -/
theorem agent_available (s : State) (e : Event) (hk : e.kind = EventAgentAvailable)
    (hg : e.agentGeneration = s.generation) :
    (s.lingers = true → step s e = ((reconciled s e.«at»).s, (reconciled s e.«at»).effects)) ∧
    (s.lingers = false → StartPass none (reconciled s e.«at»).s.agentWaiters.length 0 (reconciled s e.«at»)
      { s := (step s e).1, effects := (step s e).2, «at» := e.«at» }) := by sorry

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
    ¬ StartReady busyHeld 0 ∧ (step busyHeld startPointA).2 = [] := by sorry

/-- Why the rules read the task with the start's id as the first one: with three tasks of one id, the first still
waiting, the start is not stale, yet one of the others is stopped and another keeps the wait no longer, so a reading
over any task of that id would make the same start stale by two different words. -/
theorem stale_reads_the_first_task :
    staleWait dupState dupWaiter = "" ∧ invalidAgentWait dupState dupWaiter = "" ∧
    taskWithId dupState "a" = some (dupState.tasks.getD 0 default) ∧
    (dupState.tasks.getD 1 default).id = "a" ∧ (dupState.tasks.getD 1 default).state = TaskDone ∧
    (dupState.tasks.getD 2 default).id = "a" ∧ ¬ KeepsWaitAt (dupState.tasks.getD 2 default) dupWaiter.place := by sorry

end Coverage

/-! ## The theorem -/

/-- INFRA-6532 R9 (v51 R7, R34) over the workflow core's copy: clauses 0 to 27 and the merged-rejection clause, at every
event of kind `Report`, which `step` answers with `report` at the event's time and report (`step_report_eq`). A busy
agent's entry is the busy case of `Entry`. The merged-rejection clause and the told outcomes of the failed report and of
the refused rejection are LEGION's rules of 2026-12-17 22:48Z and 22:52Z (INFRA-3570). -/
theorem valid_report_advances : ValidReportAdvances step := by sorry

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/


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

Not read from doc.go here: the copy's lookup of a receipt (`newestReceipt`), the words of rules 13 and 14a
(`returnRefusal`, `mergedForwardRefusal`) and a phase's handoff word (`handoffOf`), and the cases of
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
def stands : Phase := phaseOf (task s r)

/-- rolePlace(T, r.Role) (doc.go:416-417). -/
def place : Int64 := rolePlaceOf (task s r) r.role

/-- entry (doc.go:418-422): the run of r.Role at rolePlace(T, r.Role) with the highest Entry, or where that place is 0,
r.Role's run of its highest entry on the issue; the zero run where none is. -/
def entry : Run := (entryOf s (task s r) r.role).getD default

/-- row (doc.go:418-422). -/
def row : Row := rowOn s (task s r) r.role

/-- The step's worker (doc.go rule 7, 446-450). -/
def worker : String := workerOf s (task s r) r.role

/-- reported (doc.go rule 9, 460-463). -/
def reported : Phase := reportedOf s r (stands s r)

/-- current (doc.go rule 9, 463-464). -/
def Current : Prop := IsCurrent s (task s r) r

/-- r left its phase (doc.go rule 10, 465-469). -/
def Left : Prop := LeftItsPhase s (task s r) (row s r) (entry s r) r

/-- r is a late review (doc.go rule 14b, 492-496): current, and the late review of T's own run and row. -/
def Late : Prop := Current s r ∧ CaseRules.LateReview s (task s r) (row s r) (entry s r) r

instance : Decidable (Found s r) := by unfold Found; infer_instance
instance : Decidable (Current s r) := by unfold Current; infer_instance
instance : Decidable (Left s r) := by unfold Left; infer_instance
instance : Decidable (Late s r) := by unfold Late; infer_instance

end Readings

section Equal

variable {s : State} {r : Report}

theorem named_iff (tasks : List Task) (id : String) :
    (taskNamed tasks id).isSome = true ↔ (taskIndex tasks id).2 = true := by sorry

theorem named_getD (tasks : List Task) (id : String) :
    (taskNamed tasks id).getD (tasks.getD 0 default) = tasks.getD (taskIndex tasks id).1 default := by sorry

theorem scopeId_eq : scopeId s r = scopeTask s r := by sorry

theorem found_iff : Found s r ↔ (taskIndex s.tasks (scopeTask s r)).2 = true := by sorry

theorem task_eq : task s r = Case.task s r := by sorry

theorem stands_eq : stands s r = Case.stands s r := by sorry

theorem place_eq : place s r = Case.place s r := by sorry

theorem entry_eq : entry s r = Case.entry s r := by sorry

theorem row_eq : row s r = Case.row s r := by sorry

theorem worker_eq : worker s r = Case.worker s r := by sorry

theorem reported_eq : reported s r = Case.reported s r := by sorry

theorem current_eq : decide (Current s r) = Case.current s r := by sorry

theorem current_iff : Current s r ↔ _root_.ProgressLine.Workflow.Current s r := by sorry

theorem left_iff : Left s r ↔ _root_.ProgressLine.Workflow.Left s r := by sorry

theorem late_eq : decide (Late s r) = Case.late s r := by sorry

/-- `RunsAt` reads the state, as main's `runsAt` does (its `runsStep`, `Step.lean`); CaseRules' `runsAt_rule`. -/
theorem runsAt_iff (s : State) (p : Phase) (role : String) :
    RunsAt s p role ↔ _root_.Workflow.runsAt s p role = true := by sorry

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

/-- Past rule 7. -/
def OfTheWorker : Prop :=
  OfTask s r ∧ ((task s r).id = "" ∨ worker s r = "" ∨ r.claim = "" ∨ r.claim = worker s r)

/-- Rule 8 (doc.go:451): r.Entry and entry's Entry both above 0 and differing, after the superseded-run refusal. -/
def EntryDiffers : Prop :=
  OfTheWorker s r ∧ ¬ supersedingEntry s.owed (task s r).id (place s r) r.role (entry s r).entry > (entry s r).entry ∧
    r.entry ≠ 0 ∧ (entry s r).entry ≠ 0 ∧ r.entry ≠ (entry s r).entry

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

/-- Past rule 8 and the superseded-run refusal. -/
def Judged : Prop :=
  OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧
    ¬ supersedingEntry s.owed (task s r).id (place s r) r.role (entry s r).entry > (entry s r).entry

/-- Rule 13's site (doc.go:475): T's place where current, stepOfRole(T, r.Role) otherwise. -/
def site : Int64 := if Current s r then (task s r).«at» else stepPlaceOf (task s r) r.role

/-- Rule 13 (doc.go:475-477). -/
def ReturnRefused : Prop :=
  r.returnTo > 0 ∧ returnRefusal s.issue (task s r) (site s r) (reported s r) r.returnTo ≠ ""

/-- Rule 14a (doc.go:483-486). -/
def ForwardFenced : Prop := (mergedForwardRefusal s (task s r) r (reported s r) (decide (Current s r))).2 = true

/-- Rule 14c's code (doc.go:497-510, `AttestRules.attestCode`), "" where it refuses nothing. -/
def attestCode : String :=
  AttestRules.attestCode s (task s r) (row s r) (entry s r) r (decide (Current s r)) (decide (Late s r))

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

/-- Rule 16a (LEGION 2026-12-18 23:26Z; not yet in doc.go): r is current, T stands at its merge, r.Role is the merger,
and the record holds no pull request of T (PullRequest has no State). The headless-pass refusal is withdrawn; the stall
it exposed is `headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on
`infra-6532/progress-spec-path`. -/
def NoPullMerge : Prop :=
  Current s r ∧ stands s r = Merging ∧ r.role = Merger ∧ s.pullRequest.state = ""

/-- Rule 9a (LEGION 2026-12-19 18:27:35Z; not yet in doc.go): r is current and T waits for its join. -/
def JoinWaiting : Prop := Current s r ∧ (task s r).wait = WaitJoin

/-- Rules 9a, 10 to 16 and 16a refuse r; rule 12 is no rule, since no task stops (doc.go:473-474).
A headless pass is no longer a refusal; `headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on
`infra-6532/progress-spec-path` names the resulting stall. -/
def RefusedLater : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∨ s.lingers = true ∨ ReturnRefused s r ∨ ForwardFenced s r ∨
  AttestationRefused s r ∨ BodyMismatch s r ∨ RatingMismatch s r ∨ NoPullMerge s r ∨ JoinWaiting s r

/-- An invalid report: rules 4 to 6, or, past rule 8, rules 9a, 10 to 16 and 16a. Write failures are handled before
the core; a headless pass is not refused (`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on
`infra-6532/progress-spec-path`). -/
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

theorem serves_iff : Serves s r ↔ _root_.ProgressLine.Workflow.Serves s r := by sorry

theorem noRun_iff : NoRun s r ↔ _root_.ProgressLine.Workflow.NoRun s r := by sorry

theorem ofTask_iff : OfTask s r ↔ _root_.ProgressLine.Workflow.OfTask s r := by sorry

theorem anotherAuthor_iff : AnotherAuthor s r ↔ _root_.ProgressLine.Workflow.AnotherAuthor s r := by sorry

theorem ofTheWorker_iff : OfTheWorker s r ↔ _root_.ProgressLine.Workflow.OfTheWorker s r := by sorry

theorem entryDiffers_iff : EntryDiffers s r ↔ _root_.ProgressLine.Workflow.EntryDiffers s r := by sorry

theorem staleEntryAhead_iff : StaleEntryAhead s r ↔ _root_.ProgressLine.Workflow.StaleEntryAhead s r := by sorry

theorem answers_iff : Answers s r ↔ _root_.ProgressLine.Workflow.Answers s r := by sorry

theorem staleEntryBehind_iff : StaleEntryBehind s r ↔ _root_.ProgressLine.Workflow.StaleEntryBehind s r := by sorry

theorem judged_iff : Judged s r ↔ _root_.ProgressLine.Workflow.Judged s r := by sorry

theorem site_eq : site s r = _root_.ProgressLine.Workflow.site s r := by sorry

theorem returnRefused_iff : ReturnRefused s r ↔ _root_.ProgressLine.Workflow.ReturnRefused s r := by sorry

theorem forwardFenced_iff : ForwardFenced s r ↔ _root_.ProgressLine.Workflow.ForwardFenced s r := by sorry

theorem attestCode_eq : attestCode s r = AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r
    (Case.current s r) (Case.late s r) := by sorry

theorem attestationRefused_iff : AttestationRefused s r ↔ _root_.ProgressLine.Workflow.AttestationRefused s r := by sorry

theorem takes_iff : Takes s r ↔ _root_.ProgressLine.Workflow.Takes s r := by sorry

theorem bodyMismatch_iff : BodyMismatch s r ↔ _root_.ProgressLine.Workflow.BodyMismatch s r := by sorry

theorem endsRetro_iff : EndsRetro s r ↔ _root_.ProgressLine.Workflow.EndsRetro s r := by sorry

theorem ratingMismatch_iff : RatingMismatch s r ↔ _root_.ProgressLine.Workflow.RatingMismatch s r := by sorry

theorem noPullMerge_iff : NoPullMerge s r ↔ _root_.ProgressLine.Workflow.NoPullMerge s r := by sorry

theorem joinWaiting_iff : JoinWaiting s r ↔ _root_.ProgressLine.Workflow.JoinWaiting s r := by sorry

theorem refusedLater_iff : RefusedLater s r ↔ _root_.ProgressLine.Workflow.RefusedLater s r := by sorry

theorem invalid_iff : Invalid s r ↔ _root_.ProgressLine.Workflow.Invalid s r := by sorry

theorem taken_iff : Taken s r ↔ _root_.ProgressLine.Workflow.Taken s r := by sorry

end CasesEqual

section Steps

variable (s : State) (t : Core.Time) (r : Report)

/-- Clauses 7 and 8: taken, and current. -/
def Valid : Prop := Taken s r ∧ Current s r

/-- Rule 17, the phases that move on (doc.go:534-541), with LEGION's ruling of 2026-12-18 15:40Z that a completion at a
merged pull request's head applies whichever branch it merged into, and the review round approved (doc.go:744-746). -/
def Passing : Prop :=
  stands s r = Planning ∨ stands s r = Retro ∨
  stands s r = Implementing ∧ appliesImplementation s.pullRequest = true ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
  (stands s r = Testing ∨ stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
  stands s r = Reviewing ∧ (RoundRules.roundRule s (task s r) (completedRow s t r) t).1 = .roundApproved

/-- Rule 17, the phases that return at fail (doc.go:539-540), and the review round rejected (doc.go:744-745) for a task
whose own pull request did not merge to main (LEGION 2026-12-17 22:52Z). -/
def Failed : Prop :=
  (stands s r = Testing ∨ stands s r = StepPhase) ∧ r.verdict = VerdictFail ∨
  stands s r = Reviewing ∧ (RoundRules.roundRule s (task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (task s r) = false

/-- LEGION 2026-12-17 22:52Z and 22:48Z (iii): the review round rejected for a task whose own pull request merged to
main. -/
def MergedRejected : Prop :=
  stands s r = Reviewing ∧ (RoundRules.roundRule s (task s r) (completedRow s t r) t).1 = .roundRejected ∧
    onMain (task s r) = true

/-- Rule 3 (doc.go:433-436): the merger's newest receipt at r.Commit is of s.Generation and the task r.Task names stands
at verifying. -/
def RepeatsReceipt : Prop :=
  r.role = Merger ∧ phaseOf ((taskNamed s.tasks r.task).getD (s.tasks.getD 0 default)) = Verifying ∧
  (newestReceipt s.receipts r.claim r.commit).generation ≠ 0 ∧
  (newestReceipt s.receipts r.claim r.commit).generation = s.generation

/-- Rule 14a's case. -/
def Fenced : Prop :=
  Judged s r ∧ Current s r ∧ ¬ JoinWaiting s r ∧ s.lingers = false ∧ ¬ ReturnRefused s r ∧ ForwardFenced s r

/-- Rule 14c's case. -/
def AttestRefused : Prop :=
  Judged s r ∧ (Current s r ∨ Left s r) ∧ ¬ JoinWaiting s r ∧ s.lingers = false ∧ ¬ ReturnRefused s r ∧
    ¬ ForwardFenced s r ∧ AttestationRefused s r

/-- Rule 17 (doc.go:536-538): implementing, GitHubUnread, and the pull request open at another head. -/
def HeldImplementation : Prop :=
  stands s r = Implementing ∧ r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧
    s.pullRequest.head ≠ r.commit

/-- The review round stuck (doc.go:746-755). -/
def Stuck : Prop :=
  stands s r = Reviewing ∧ (RoundRules.roundRule s (task s r) (completedRow s t r) t).1 = .roundStuck

/-- A valid report that moves no task. -/
def Still : Prop :=
  ¬ Passing s t r ∧ ¬ Failed s t r ∧ ¬ HeldImplementation s r ∧ ¬ Stuck s t r ∧ ¬ MergedRejected s t r

/-- Rule 17 (doc.go:525-527): the merger's report at verifying while MergerOwed. -/
def MergerCompletes : Prop := r.role = Merger ∧ stands s r = Verifying ∧ s.mergerOwed = true

/-- Rule 17 (doc.go:543-548): a technical read owed, the round stuck undecided on the issue's own pull request. -/
def DeferredRound : Prop :=
  deferredRead s t r = true ∧
    (RoundRules.roundRule s (task s r) (completedRow s t r) t).1 = .roundStuck ∧
    (RoundRules.roundRule s (task s r) (completedRow s t r) t).2.1 = .stuckUndecided ∧
    (RoundRules.roundRule s (task s r) (completedRow s t r) t).2.2 = 0

/-- Clause 10's outcome (`Workflow.InvalidOutcome`), its cases read from doc.go. The runner handles write failures.
The headless-pass refusal is withdrawn; its stall is `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
def InvalidOutcome (out : State × List Effect) : Prop :=
  (Serves s r → r.role = Architect → RefusedSpent s r "ACCEPTANCE_IS_SIGN_OFF" out) ∧
  (Serves s r → r.role ≠ Architect → ¬ Found s r → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Serves s r → r.role ≠ Architect → Found s r → (task s r).state = TaskPassed →
    RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → ¬ Current s r → ¬ Left s r → RefusedSpent s r "HANDOFF_NOT_CURRENT_PHASE" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = true →
    RefusedSpent s r "TREE_LINGERING" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ReturnRefused s r →
    RefusedSpent s r "RETURN_REFUSED" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ForwardFenced s r → RefusedSpent s r "HANDOFF_HEAD_MERGED_FORWARD" out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → AttestationRefused s r → Refused s 409 (attestCode s r) out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → ¬ AttestationRefused s r → BodyMismatch s r →
    Refused s 400 (if Takes s r then "HANDOFF_REPORT_REQUIRED" else "HANDOFF_REPORT_UNEXPECTED") out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → ¬ AttestationRefused s r → ¬ BodyMismatch s r → RatingMismatch s r →
    Refused s 400 (if EndsRetro s r then "PLAN_RATING_REQUIRED" else "PLAN_RATING_UNEXPECTED") out) ∧
  (Judged s r → Current s r ∨ Left s r → ¬ JoinWaiting s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → ¬ AttestationRefused s r → ¬ BodyMismatch s r → ¬ RatingMismatch s r → NoPullMerge s r →
    Refused s 409 "MERGE_NO_PULL_REQUEST" out) ∧
  (Judged s r → JoinWaiting s r → Refused s 409 "HANDOFF_JOIN_WAITING" out)

end Steps

section StepsEqual

variable {s : State} {t : Core.Time} {r : Report}

theorem valid_iff : Valid s r ↔ _root_.ProgressLine.Workflow.Valid s r := by sorry

theorem passing_iff : Passing s t r ↔ _root_.ProgressLine.Workflow.Passing s t r := by sorry

theorem failed_iff : Failed s t r ↔ _root_.ProgressLine.Workflow.Failed s t r := by sorry

theorem mergedRejected_iff : MergedRejected s t r ↔ _root_.ProgressLine.Workflow.MergedRejected s t r := by sorry

theorem repeatsReceipt_iff : RepeatsReceipt s r ↔ _root_.ProgressLine.Workflow.RepeatsReceipt s r := by sorry

theorem fenced_iff : Fenced s r ↔ _root_.ProgressLine.Workflow.Fenced s r := by sorry

theorem attestRefused_iff : AttestRefused s r ↔ _root_.ProgressLine.Workflow.AttestRefused s r := by sorry

theorem heldImplementation_iff : HeldImplementation s r ↔ _root_.ProgressLine.Workflow.HeldImplementation s r := by sorry

theorem stuck_iff : Stuck s t r ↔ _root_.ProgressLine.Workflow.Stuck s t r := by sorry

theorem still_iff : Still s t r ↔ _root_.ProgressLine.Workflow.Still s t r := by sorry

theorem mergerCompletes_iff : MergerCompletes s r ↔ _root_.ProgressLine.Workflow.MergerCompletes s r := by sorry

theorem late_iff : Late s r ↔ _root_.ProgressLine.Workflow.LateReviewed s r := by sorry

theorem deferredRound_iff : DeferredRound s t r ↔ _root_.ProgressLine.Workflow.DeferredRound s t r := by sorry

theorem invalidOutcome_iff (out : State × List Effect) :
    InvalidOutcome s r out ↔ _root_.ProgressLine.Workflow.InvalidOutcome s r out := by sorry

end StepsEqual

end Workflow.ReportRule

namespace Workflow

/-- INFRA-6532 R9 of one answer `out` to a report, every case read from doc.go (`ReportRule`), the attestations' settle
read through `S`. Applied-key retries and write failures are outside the core and handled by the runner. -/
def ValidReportAdvancesRuleWithOn (S : Stepping → State × List Effect → Prop)
    (out : State × List Effect) (s : State) (t : Core.Time) (r : Report) : Prop :=
    let s' := out.1
    let effs := out.2
    (InvalidReturnTo r → Refused s 400 "INVALID_RETURN_TO" out) ∧
    (ReportRule.NoRun s r → ReportRule.RepeatsReceipt s r → out = (s, [])) ∧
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
          ReturnsInputsWith S s t r out ∨ StaysToldAttestWith S s t r out)) ∧
    (ReportRule.Valid s r → ReportRule.HeldImplementation s r →
      PlanCases s (TakenBase s t r s' ∧ Stays s t r s' effs [missingNotice s r])
        (LateReviewOutcomeWith S s t r out ∨ StaysAttestWith S s t r out [missingNotice s r])) ∧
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
      StaysAttestWith S s t r out [missingNotice s r]) ∧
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
      ReturnsInputsWith S s t r out) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → FailedAttest s t r →
      EmptyFailedAttest s t r → NormalReturnOutcomeWith S s t r out) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → PassingStep s t r →
      GateHoldsAny s t r → HeldAnyOutcomeWith S s t r out) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → ReviewAttestRefused s t r →
      StaysAttestWith S s t r out (roundOf s t r)) ∧
    (ReportRule.Valid s r → s.attests = true → ¬ ReportRule.Late s r → ReviewRejectRefused s t r →
      StaysToldAttestWith S s t r out) ∧
    (ReportRule.Valid s r → ReportRule.MergedRejected s t r →
      PlanCases s (TakenBase s t r s' ∧ StaysTold s t r s' effs)
        (LateReviewOutcomeWith S s t r out ∨ StaysToldAttestWith S s t r out))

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
    (s : State) (t : Core.Time) (r : Report) : ValidReportAdvancesRuleAt stepFn s t r := by sorry

/-- The doc.go reading of the statement is the copy's: each case predicate is equal to the one the proofs read through
the copy's functions (`ReportRule.*_iff`, from `CaseRules`' `*_rule`), so the two statements agree on every answer. -/
theorem validReportAdvancesRuleOn_iff (out : State × List Effect) (s : State) (t : Core.Time) (r : Report) :
    ValidReportAdvancesRuleOn out s t r ↔ ValidReportAdvancesOn out s t r := by sorry

/-- `validReportAdvancesRuleOn_iff` at `NewReport t r`: the two statements agree on every step function. -/
theorem validReportAdvancesRuleAt_iff (stepFn : State → Event → State × List Effect) (s : State) (t : Core.Time)
    (r : Report) : ValidReportAdvancesRuleAt stepFn s t r ↔ ValidReportAdvancesAt stepFn s t r := by sorry

theorem validReportAdvancesRule_iff (stepFn : State → Event → State × List Effect) :
    ValidReportAdvancesRule stepFn ↔ ValidReportAdvances stepFn := by sorry

/-- INFRA-6532 R9 for the copy's `step`, every case read from doc.go, at every event of kind `Report`. -/
theorem valid_report_advances_rule : ValidReportAdvancesRule step := by sorry

end Workflow

/-! ## The axioms of the theorems the report rows added -/


end ProgressLine
