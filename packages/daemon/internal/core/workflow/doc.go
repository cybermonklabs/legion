// Package workflow is the pure step that applies a phase worker's report to its issue: the one
// completion call (handoff_complete) a worker of a step sends, with its report, once the daemon has
// written the report's Dispatch handoff record. Step decides whether the report is taken, refused or
// already recorded, which phases row it completes, where its task moves, and which task is owed to
// which claim. It reads no clock, database, network or random source and starts no goroutine; the
// runner (the daemon's handoff) builds State, applies one Event, commits the next State with the
// effects in one transaction, and carries the effects out.
//
// # Conventions
//
// Every number is an int64. Every list is a slice sorted by its key, and no map appears in a state,
// an event or an effect. The zero value of every field is its empty value: "" no text, 0 no number
// or no time, false no. Step returns nil for every list it empties. Time (core.Time) is the runner's
// monotone time in milliseconds, carried by each event and never read; every event's At is above 0,
// so a Completed time of 0 reads as not completed. An effect's id (core.EffectID) is minted from the
// state: LastEffect is the id of the last effect minted, the next effect takes LastEffect+1, and 0
// names no effect.
//
// The core holds no deadline and no Limits. It tells the composed step of the waits it begins and
// ends through three effects alone, open, close and moot (core.Open, core.Close, core.Moot); the
// composed step holds the obligation table, the deadlines it computes from the core.Bound an open
// names, and every notice of a wait past its work point. Every open of this core names its work
// limit by its Bound, so its Until is 0.
//
// # State
//
// State is one issue as the decision reads it:
//
//   - Issue, Tree: the issue's key and its tree's root key; Generation: the issue's run.
//   - Owner: the claim every notice of the issue's tasks is told to (the owning architect).
//   - Lingers: the tree's root left the workflow and the tree lingers.
//   - MergerOwed: the issue waits in verifying for its merger's completion of the merge.
//   - Receipts, by (Claim, Commit, Generation, Entry): each merger's completion the step took in
//     verifying while MergerOwed (rule 17): the Claim that sent it at Commit, the Generation it was
//     of, and the Entry of the merger's run it was recorded on. The runner reads and writes them as
//     the processed_events rows of source "merger-completed:<issue>:<claim>:<commit>", event
//     "<generation>:<entry>" (record.ReadMergerCompletion, record.MarkMergerCompletion), which
//     nothing deletes; it may load only those of the event's claim and commit: Step reads no other.
//   - Attests: the issue's plan attests its tasks' inputs.
//   - OutOfWorkflow: the issue is out of the workflow, record.InWorkflow false: its Dispatch status
//     (issues.status) is one record.OutOfWorkflow names, or its phase is done.
//   - PullRequest: the pull request the record holds for the task the event names (workflow's
//     scopePullRequestRow, a pull_requests row): State "" (none), "open", "merged" or "closed"; its
//     Head, Repo, Number and Branch; MergedIntoIssueBase, whether it merged into another issue's
//     branch (merged_into_issue_base); and WorkingCopy, the working copy a jj command of a remedy
//     names for Branch (workflow's Engine.WorkingCopyArg of the issue and Branch).
//   - Implementer: the claim the implementer of that task works under, whose topic a notice names:
//     the claim of the task's first open run of the implementer (record.Store.OpenRuns), where it is
//     a claim of the project, else the implementer's own claim (workflow's taskWorkerOf).
//   - MovedAt: the time of the last report or pull request event that moved the issue.
//   - Tasks, by ID: each task's Line, its steps in order, place 1 the first; At, the place the task
//     stands at, 0 before its first; State, "running", "passed" (its steps passed and it waits for
//     attestation), "stopped", "verifying" or "done"; StoppedReason; and Pass, the count of its
//     returns. A LineStep is the phase it runs as, its Role, the Claim its start runs under, and
//     Implements, whether its plan step's recorded type is implementation, the type a return reads
//     (Walk.returnTarget reads the plan's steps, not a run's). Steps stand first on a line; the
//     retro and the merge, where a line holds them, stand after its last step. A place whose phase is
//     neither retro nor merging is a step place. An issue with no plan rows is one task, ID "", whose
//     line is the default steps.
//   - Runs, by (Task, Place, Role, Entry): each start of a step: its Claim, the Entry it raised, one
//     above the highest entry its role held on the issue, whether the move that raised it moved the
//     task back (MovedBack), and whether the entry's task was written on it (Given).
//   - A run's ReviewType: the step record its start kept names the type review (record.Run.Kept.Type).
//   - Rows, by (Task, Place, Role): each role's phases row at one place: the Claim that completed it,
//     the Commit, Verdict and Summary it reported, the handoff Record and Version the daemon wrote,
//     the Report body and the Session the record was written under, Completed (the time it was
//     applied), FailedTasks, the reviewer's Decision ("approved" or "changes_requested") with the
//     DecisionHead it was given at, and the retro's Rating with its Reason.
//   - Applied, by Key: each report key applied, with the report body it was applied with. The
//     runner may load only the entry of the event's key: Step reads no other.
//   - Owed, by Effect: each task owed to a claim whose wait is open: the effect that owed it (also
//     its obligation's episode), the Claim, and the Task, Place, Role and Entry of the run it is for.
//   - LastEffect.
//
// The tree's facts, read by the runner's adapter until the tree core holds them:
//
//   - OwnArchitect: the claim of the issue's own architect (record.OwnerClaim), whichever architect
//     owns its notices: it works the retro of a task whose owner does it.
//   - ChildrenWait: the issue's wait on its open Dispatch children (record.Issue.ChildrenWait):
//     Owner, the task whose start it holds; Start, that start's phase ("" no wait); Reason; Since;
//     and Children, the keys of the children it is on.
//   - ChildrenWaitedAt: the time the issue last moved into awaiting_children
//     (record.Issue.ChildrenWaitedAt), which outlives the wait; 0 never.
//   - OpenChildren, by Key: each open Dispatch child of the issue, with the Status that holds it and
//     its Cycle, the issue above it its own blocked_by link names ("" none): the engine's
//     childrenOpen, record.OpenChildWaits over Store.DispatchChildren and Store.TreeIssues.
//   - Beneath: the keys of the issues beneath it whose work has still to happen (record.WorkBeneath
//     over Store.TreeIssues), in key order.
//   - Resting, by Key: each root still in the workflow whose design-gate step rests on the issue's
//     approval (record.RestingRoots): its Steps that rest, by name (record.StepNames), and its Phase.
//   - Of each task: State "held_for_children", held before its retro at its retro's place
//     (plan_tasks held with hold reason children, record.HoldForChildren), or "awaiting_children",
//     the owner of ChildrenWait at its start's place (record.Issue.WaitHolds); OwnersRetro, no step
//     of the task implements, so its owner does its retro (record.OwnersRetro of a stored walk's
//     steps); and RetroHeldTold, the codes of the holds its owner was told of in the latest run of
//     its retro (processed_events of kind retro-held-told), sorted.
//   - Of each run: BeforeWait, it started before ChildrenWaitedAt (step_starts.started_at before
//     issues.children_waited_at), which the runner derives at each load and writes nowhere.
//   - Of the pull request: MergedIntoIssueBase (record.PullRequest.MergedIntoIssueBase), a merge into
//     another issue's branch, which is no merge of the issue.
//
// No field lives only in memory.
//
// # Events
//
//   - Report (NewReport): one completion call. Key, the report's key (intake idempotency); Claim and
//     Role of the caller; Task, the task the route named; Generation, the issue's run the route read,
//     and Serving, the run the claim serves; Entry, the entry the claim serves (0 none); Commit,
//     Verdict, Summary; ReturnTo, the step a fail names to return to (0 none); FailedTasks; Body,
//     the report; Write, the outcome of the runner's write of its handoff record ("" none written,
//     "written", "key_reused", "failed"); Record and Version, the record written; Session, the
//     claim's session it was written under; GitHubUnread, the route could not read GitHub's pull
//     request of an implementer's completion; Rating and Reason, the plan's rating (0 none);
//     MustRate, whether the caller's plugin must rate; OwnClaim, whether Claim is the role's own claim
//     of the issue (claim.NewToken); ClaimHolds, where Serving is 0 (the claim serves no run), what
//     the claim holds, as the route reads it (api's heldTaskNotCurrent).
//   - Delivered (NewDelivered): the task an owe effect owed was delivered; Effect names it.
//   - WorkPoint (NewWorkPoint): the composed step reached the work point of an obligation this core
//     opened; Point names its Kind, Subject and Episode.
//   - Restart (NewRestart): the runner started again.
//   - PullRequest (NewPullRequest): an opened, a reopen or a synchronize of a pull request whose
//     handler reaches the task's implementing step (workflow's pullRequestOpened and
//     pullRequestSynchronized), applied after that handler's write of the record. Task, the task
//     whose branch it is on (workflow's pullRequestScope); PullRequest, the pull request as that
//     write left it, every field as State's; Own, whether it is that task's own (workflow's
//     ownOfTask: the pull request its applicable run names, else the task's own before any run,
//     compared under the configured repository renames); Tells, whether a pull request open at
//     another head than a held completion's commit is told: true for an opened or a reopen other
//     than the one the completion route applies for its own read
//     (intake.PullRequestOpened.ForCompletion), and for a synchronize that moved the head.
//
// # Effects
//
// Each effect has an ID minted from the state. The answer to the caller, where there is one, is the
// last effect of a step.
//
//   - owe_task: the next task is owed to Owe.Claim: the Role, Task, Place and Phase of the step,
//     its new Entry and MovedBack, and the Report the task carries, from the row the report just
//     completed: Word, the handoff word of the reported phase where r.Role writes its record and ""
//     otherwise, and the row's Version, Role, Session, Commit as Head, Verdict, Summary and Report as
//     Body.
//   - owe_entry: the task of the entry the reporting claim is behind, the run's own given task, is
//     owed to that claim again: Owe names the run (Role, Task, Place, Phase, Entry, MovedBack) and
//     carries no Report.
//   - stop: a task stopped, or a report met its stop: Notice tells To (the Owner) of Kind
//     "task-stopped" or "late-report" why, naming the Task and Place.
//   - notice: Notice tells To of Kind "pull-request-missing" or "review-stuck" why; or of Kind
//     "phase-finished" that a move ended the step at Place of Task: the step's Role, the Phase the
//     task left, and the step's Summary and Verdict (the engine's move notice). Where a move holds
//     the start of the place it reaches, it tells To, with the Role and Phase each kind names:
//     "retro-held", the hold before the retro (the implementer, retro, Why), after the move's
//     phase-finished; or "awaiting-children", the wait on open children (the architect, the phase
//     left, the report's Summary and Verdict, Why), in place of the move's phase-finished. None opens
//     an obligation.
//   - await_children: Owe names the start a wait on open children holds in place of owing it: Claim,
//     Role, Task, Place, Phase, MovedBack and Report, Entry 0, since no entry is raised. The runner
//     writes the issue's wait (record.Issue.SetChildrenWait) from ChildrenWait, with the task that
//     start would give, composed from Owe as owe_task's is and undecorated, that start's pull request
//     and the fact's re-admission; the issue's status where its tasks then put it; the cancel of the
//     pod's backstops where the issue stands in awaiting_children; and the drop of the merge forward
//     on the task's pull requests, telling the role it was asked of where it was the open ask.
//   - open: Open tells the composed step a wait began: Kind "step" for an owed task, Subject
//     "<issue>/<task>/<place>/<role>/<entry>" of the run it is for, Episode the owe effect's id,
//     Owner the issue's Owner, WorkLimit core.DeliverBound; or Kind "notice" for the notice of a stop
//     that a failed step made, Subject "<issue>/<task>", Episode the stop effect's id, Owner the
//     issue's Owner, WorkLimit core.NoticeBound. Until is 0. Each owe effect is followed by its open,
//     and that stop by its open.
//   - close: Close tells the composed step an owed task's wait ended in its work: Outcome
//     "delivered" (its delivery was applied) or "advanced" (its step's report was taken first).
//   - moot: Moot tells the composed step an owed task's wait was withdrawn: By "task stopped" (a
//     failed step stopped its task) or "entry superseded" (its place was entered again).
//   - read_merge_state: Read names the pull request (Repo, Number) whose merge state the runner asks
//     GitHub for once the step commits (the engine's Config.ReadMergeState): the read a deferred
//     technical review waits for.
//   - refuse: the caller is answered Refuse: Status, Code and Words.
//   - judge_close: the close of the issue is judged again (the engine's judgeClose), since a next
//     change waits for the merger's completion of the generation that merged (changeDue). It
//     carries nothing and opens no wait.
//
// Within one step the effects come in this order: closes, then moots, then what the step owes or
// tells with its opens (a held retro's phase-finished notice before its retro-held one, and
// await_children before its notice), then read_merge_state, then the answer to the caller, where
// there is one. A report already applied with the same body has no effect: the runner answers it
// HANDOFF_ALREADY_RECORDED (Recorded), as it answers a merger's repeat its receipt says was taken
// (rule 3).
//
// # Rules of Step
//
// Delivered closes, as delivered, the wait of the owed task its Effect owed, and drops it; an
// Effect no owed task holds changes nothing. Restart changes nothing and emits nothing: no field
// lives only in memory, and the runner carries the effects it committed.
//
// WorkPoint changes nothing and emits nothing, whatever obligation it names. A step's wait ends only
// at its outcome (closed as delivered or advanced) or by a moot, never at its work point. Sending
// the owed task again is the delivery core's, under the one delivery id of the task's entry, so a
// second owe here would hand delivery the same task twice. A wait no longer open, and a stop's
// notice, leave nothing for this core to do. The composed step applies this step first and then
// tells the owner of a wait still open.
//
// A Report r at time t is judged by the first of these rules that answers. A refusal marked spent
// adds (r.Key, r.Body) to Applied, so the same report again is already recorded; an unspent one does
// not, so the same report is judged again. T is the task of r's scope, the engine's completionScope:
// on an issue with no plan rows its one task, whatever r names; else the task r.Task names; for an r
// that names none, the task of r.Claim's run of the highest entry; where r.Claim is "", the first
// running task whose step is r.Role's; else the first stopped task whose step is r.Role's, and else,
// where OwnClaim, the first task whose line holds the merge. Otherwise r's scope is no task.
//
// Where a task stands: phase(T) is admitted at place 0, the phase of its place while it runs or
// waits for attestation, awaiting_children while the wait holds it, held while stopped or held for
// its children, verifying, or done. stoodAt(T) is the phase of its place while stopped or held for
// its children, and phase(T) otherwise. runsAt(p, role) says some running task stands at p
// with role on its place. rolePlace(T, role) is T's place where role works it, else the first place
// of T whose role is role, else 0. stepOfRole(T, role) is the first step place of T whose role is
// role, else 0. row is role's row at rolePlace(T, role), the zero row where none is kept, and entry
// the run there of role with the highest Entry, the zero run where none is.
//
//  1. Applied holds r.Key: with r.Body, no effect; with another body, refuse 409
//     HANDOFF_RETRY_CHANGED, the state as it was.
//  2. r.Write is "key_reused": refuse 409 HANDOFF_RETRY_CHANGED; "failed": refuse 502
//     DISPATCH_WRITE_FAILED. Both unspent.
//  3. r.Serving is 0, the claim serves no run, and T exists: where r.Role is the merger, newest is
//     the receipt of r.Claim at r.Commit of the highest Generation, then the highest Entry, and
//     another role's is none. Where newest is of s.Generation and T stands at verifying, r repeats
//     the merger's completion taken then: no effect, and Recorded says so. Where newest is of a
//     generation above 0 and below s.Generation, refuse 409 HANDOFF_NO_RUN, naming both
//     generations. Otherwise refuse 409 HANDOFF_NO_RUN, naming r.ClaimHolds, s.Generation and
//     phase(T). Each unspent. r.Serving above 0, and it or r.Generation is not s.Generation: refuse
//     409 HANDOFF_STALE_GENERATION, naming Serving where it differs and Generation otherwise; spent.
//  4. r.Role is the architect: refuse 409 ACCEPTANCE_IS_SIGN_OFF; spent.
//  5. r's scope is no task of the state: refuse 409 HANDOFF_NOT_CURRENT_PHASE (no step of the plan);
//     spent.
//  6. T is passed: refuse 409 HANDOFF_NOT_CURRENT_PHASE (waits for attestation); spent.
//  7. On a task of a plan (ID not ""), the step's worker is entry's claim, or where no run is, the
//     claim of the step at rolePlace(T, role) (OwnArchitect at the retro of a task whose owner does
//     it), or none at place 0. A worker that is not r.Claim, both named: refuse 409
//     HANDOFF_NOT_THE_STEPS_WORKER; unspent. An issue with no plan rows keeps one row of no step for
//     each role, so the engine holds none of its claims to a worker.
//  8. r.Entry and entry's Entry are both above 0 and differ, at = phase(T):
//     a. not runsAt(at, r.Role): refuse 409 HANDOFF_NOT_CURRENT_PHASE; unspent.
//     b. r.Entry is above entry's: refuse 409 HANDOFF_STALE_ENTRY (an entry no task carried);
//     unspent.
//     c. at ends with no handoff record, or entry was raised by a move back, or r.Commit is ""
//     or is not PullRequest.Head: owe_entry of entry to r.Claim with its open, unless Owed already
//     holds that claim, task, place and entry, then refuse 409 HANDOFF_STALE_ENTRY; unspent.
//     Otherwise the report goes on.
//  9. reported is the phase of r's run: the first run, in Runs' order, of r.Claim and r.Role at
//     r.Entry where r.Entry is above 0, else the first run of r.Claim of the highest entry, at its
//     place on its task's line; phase(T) where r.Claim is "", no run is found, or its place is off
//     the line. current says reported is phase(T), and at step, runsAt(step, r.Role).
//  10. Not current: the report left its phase where (stoodAt(T) is at') the merger reports at
//     verifying while MergerOwed, or else at' is not admitted, some role works at' (a running
//     task's step there, a step held for its children there, or T's stopped step where T stopped
//     there) and r.Role is none of them; and in both cases r ran unreported: r.Claim named, row not
//     completed, entry given and not BeforeWait. Else the report
//     is late where T is stopped, stoodAt(T) is reported, stepOfRole(T, r.Role) is T's place, a step
//     place, and r ran unreported. Neither: refuse 409 HANDOFF_NOT_CURRENT_PHASE; spent.
//  11. Lingers: refuse 409 TREE_LINGERING; spent.
//  12. Late: stop (late-report, T's place) to Owner, then refuse 409 TASK_STOPPED; spent.
//  13. r.ReturnTo above 0, judged from site, T's place where current and stepOfRole(T, r.Role)
//     otherwise: site 0, ReturnTo past T's last step, or ReturnTo not before site: refuse 409
//     RETURN_REFUSED; spent.
//  14. r.FailedTasks named, unless current, Attests and T at a step place: refuse 409
//     FAILED_TASKS_UNEXPECTED; unspent.
//  15. reported ends with a handoff record its writer is r.Role: no r.Body, refuse 400
//     HANDOFF_REPORT_REQUIRED; otherwise r.Body, refuse 400 HANDOFF_REPORT_UNEXPECTED. Unspent.
//  16. r ends the retro (current at retro) with no Rating while MustRate: refuse 400
//     PLAN_RATING_REQUIRED; any other with a Rating: refuse 400 PLAN_RATING_UNEXPECTED. Unspent.
//  17. Taken: Applied gains (r.Key, r.Body); row takes r's Claim, Commit, Verdict, Summary, Record,
//     Version, Body, Session and FailedTasks, Completed t, and the Rating and Reason where r ends the
//     retro; MovedAt is t; and the wait of a task still owed for entry, the run r reports on, closes
//     as advanced. Not current, the merger's report at verifying while MergerOwed clears MergerOwed,
//     Receipts gains (r.Claim, r.Commit, s.Generation, entry's Entry), and judge_close follows;
//     nothing moves. Current, by phase(T):
//     planning and retro move on;
//     implementing moves on where PullRequest lets an implementation move (open, or merged other
//     than into another issue's branch), but where GitHubUnread and it is open at another head than
//     r.Commit, T is held: notice (pull-request-missing) to Owner, and a pull request event moves it
//     on;
//     testing and step move on at pass and return at fail;
//     reviewing returns at row's Decision changes_requested, moves on at approved with DecisionHead
//     the PullRequest's Head, and otherwise notices (review-stuck) to Owner;
//     any other phase moves nothing.
//     Current at reviewing, a technical read is owed where OutOfWorkflow is false, the PullRequest
//     is open at its ConflictingHead, row now names a Record and its Commit is the PullRequest's
//     Head, row's Decision has no State, and no merge forward is owed for that head: row's Decision
//     takes Deferred (the PullRequest's Repo, Number and Head, and row's Record and Version), the
//     round tells no review-stuck notice for it, and the step ends with read_merge_state of the
//     pull request.
//     Current at step, before the task moves, where entry, the run r reports on, is given, is of
//     entry r.Entry and kept the type review at its start, row keeps the commit r read: for a role
//     neither Legion's own (plan.IsLegionName) nor in PlanRoles, a nonempty r.Commit becomes row's
//     ReviewedHead; for any other role, an r.Commit spelled as a head (forty lower-case hexadecimal
//     characters) is filed in row's Reviews under entry's Claim and Entry, replacing that claim's,
//     and becomes row's ReviewedHead.
//
// To move on: past the last place T is done; otherwise T stands at the next place, which is entered.
// Either way, notice (phase-finished) tells Owner that T's step it left finished: its role, the phase
// T stood in, and row's Summary and Verdict.
// To return: to place ReturnTo, else to the first step place before T's whose step Implements; T
// stands there, Pass rises by one, the place is entered moved back, and notice (phase-finished)
// tells Owner as a move on does. With no such place T is stopped and StoppedReason says why; every
// task still owed for T is mooted as task stopped; stop (task-stopped, T's place) tells Owner; the
// stop's notice is opened; and no phase-finished notice is sent.
// A move on, a return and a stop each end the run of the step T left: end_step names it (Task,
// Place, Role, row's Claim, entry's Entry, row's Record) with Result passed for a move on and failed
// otherwise, ReturnedTo the place a return goes to (0 for a stop), and Commit row's Commit, or the
// head of row's review Decision where T left reviewing.
// To enter a place, where the move holds no start there: its role's entry rises to one above the
// highest that role holds on any run of the issue; a run of the place's role and claim at that
// entry, given, is kept (its claim OwnArchitect at the retro of a task whose owner does it); that
// role's row there loses its completion (Commit, Verdict, Summary, Record, Version, Report, Session,
// Completed, FailedTasks, Decision, Rating, Reason); every task still owed for that place and role
// is mooted as entry superseded; owe_task owes the step's task, carrying the report row now holds,
// with its open, and Owed keeps it; the move's phase-finished notice follows; and at its retro, T's
// RetroHeldTold empties, since a new run of the retro begins. An accepting place is the owner's
// acceptance: its entry keeps a run of its role and claim with no entry, not given, and owes no
// task; the phase-finished notice of the move hands the architect the acceptance.
// A move holds the start of the place it reaches, entering nothing, in two cases, where from is the
// phase T stood at:
//   - The place is T's retro and one of the three holds on the issue's acceptance holds it, the
//     first in this order: Beneath (SIGNOFF_CHILD_IN_WORKFLOW), Resting
//     (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), OpenChildren (SIGNOFF_CHILD_OPEN). T is held_for_children
//     there; notice (phase-finished) tells Owner; and where RetroHeldTold lacks the hold's code, it
//     gains it and notice (retro-held) tells Owner. A sign-off is refused while a hold holds, which
//     exempts a task whose last step is the owner's acceptance; no report moves a task out of that
//     step.
//   - from and the place's phase are each one of planning, implementing, testing, reviewing, step
//     and accepting, PullRequest has not merged as the issue's own (merged, not
//     MergedIntoIssueBase), ChildrenWait holds no start, Tasks holds one task, and OpenChildren is
//     not empty. T is awaiting_children there; ChildrenWait is T's, the place's phase, the reason
//     (the review's approval or request for changes from reviewing, else the left role's completion
//     of from, and the open children), t and the children's keys; ChildrenWaitedAt is t, and every
//     run is BeforeWait; await_children names the start, and notice (awaiting-children) tells Owner
//     in place of the move's phase-finished.
//
// A PullRequest event p at time t changes nothing where p is not Own. Otherwise PullRequest becomes
// p's, the write its handler made, and T, the task p.Task names, is judged where it stands in
// implementing and row, Implementer's row at rolePlace(T, Implementer), holds a completion (a
// Commit or a Record): at p's Head equal to row's Commit, T moves on as a report's move does,
// carrying row's report under the implement word, telling Owner phase-finished and ending row's run,
// where the tree does not linger and PullRequest lets an implementation move, and MovedAt is t; at
// another head, where p.Tells and PullRequest is open, notice (pull-request-missing) to Owner.
// Anything else changes nothing more.
//
// # Words
//
// Each refusal's and notice's words are composed in words.go and words_tree.go from the values the
// rule read. Where the completion route answers the same refusal before the fact, its words are the
// route's.
//
// # What this step leaves to others
//
// Attestation of a task's inputs, the fence of a merge forward, the review round's linked pull
// requests, the end of a deferred technical read (the merge-state read that decides it, or the entry
// sweep at its deadline), the return of a parent out of its wait on its children and the release of
// a parent held before its retro (the admission pass's and the settle's), and the judge of a merged
// issue's close, which judge_close asks for, are not decided here.
package workflow
