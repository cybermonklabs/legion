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
//   - Attests: the issue's plan attests its tasks' inputs (plan_tasks' stored plan,
//     TaskAttestations).
//   - Evidence, by (Task, Attester, Position): each attestation of one input by one step, from
//     task_attestations (record.Store.Attestations): the input Task, the Attester task and the
//     Position of its step, the Entry and join Attempt it was read on, the input's SourceHead, the
//     ReadHead the step read, its Verdict ("pass", "fail" or "read", a reviewer's completed read
//     that only its round's approval makes a pass) and its Report, the handoff record.
//   - Told, by (Kind, Key): each message of an input's head already sent, from processed_events
//     (record.Store.MarkProcessed) under the source the Kind names.
//   - PullRequest: the pull request the record holds for the issue: State "" (none), "open",
//     "merged" or "closed", its Head, and, for the merge-forward fence, its Repo, Number, the
//     Task whose pull request it is, and MergeForward, the record's ask that a role merge Base
//     forward onto Head (record.PullRequest.MergeForward): the Role asked ("" the implementer's),
//     the Phase it was asked in, Own (asked at the task's implementation step), Landed (the head
//     the merge left, "" until it lands), Earlier (each merge forward of the same stretch of work
//     that landed before it, oldest first) and Withdrawn. Head "" is no ask.
//   - MovedAt: the time of the last report that moved the issue.
//   - Tasks, by ID: each task's Line, its steps in order, place 1 the first; At, the place the task
//     stands at, 0 before its first; State, "running", "passed" (its steps passed and it waits for
//     attestation), "stopped", "verifying" or "done"; StoppedReason; and Pass, the count of its
//     returns. A LineStep is the phase it runs as, its Role, the Claim its start runs under, and
//     Implements, whether its type is implementation. Steps stand first on a line; the retro and
//     the merge, where a line holds them, stand after its last step. A place whose phase is neither
//     retro nor merging is a step place. An issue with no plan rows is one task, ID "", whose line is
//     the default steps. A task also carries, from plan_tasks, what attestation reads: Needs, the
//     tasks it needs; PassedHead, the head of its last own pass; JoinedHead and
//     JoinedInputs (joined_head and joined_inputs, each key of that map with its head), the join
//     its work stands on and the heads a read proved it holds; JoinAttempt, the join it waits for;
//     Wait, what its step waits for ("" nothing, "join", "agent" or "attestation"); JoinBlocked,
//     its join conflicts or is unmerged; and PullState and PullHead, the pull request of its own
//     branch. A LineStep also carries Attests, whether its step attests its task's inputs
//     (record.AttestingStep: a testing or review step that is neither the acceptance nor an
//     owner's).
//   - Runs, by (Task, Place, Role, Entry): each start of a step: its Claim, the Entry it raised, one
//     above the highest entry its role held on the issue, whether the move that raised it moved the
//     task back (MovedBack), and whether the entry's task was written on it (Given).
//   - Rows, by (Task, Place, Role): each role's phases row at one place: the Claim that completed it,
//     the Commit, Verdict and Summary it reported, the handoff Record and Version the daemon wrote,
//     the Report body and the Session the record was written under, Completed (the time it was
//     applied), FailedTasks, the reviewer's Decision ("approved" or "changes_requested") with the
//     DecisionHead it was given at, its DecisionBody and whether a person decided it (ByPerson),
//     and the retro's Rating with its Reason.
//   - Applied, by Key: each report key applied, with the report body it was applied with. The
//     runner may load only the entry of the event's key: Step reads no other.
//   - Owed, by Effect: each task owed to a claim whose wait is open: the effect that owed it (also
//     its obligation's episode), the Claim, and the Task, Place, Role and Entry of the run it is for.
//   - LastEffect.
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
//     MustRate, whether the caller's plugin must rate; Read, the route's ancestry read of the
//     commit an attesting completion names (intake.AttestationRead: its Task, Position, Entry,
//     join Attempt, the Head it read and the Inputs it proved that head holds, by key), Head ""
//     no read.
//   - Delivered (NewDelivered): the task an owe effect owed was delivered; Effect names it.
//   - Restart (NewRestart): the runner started again.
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
//     Body. An owe_task of an input an attestation returned also carries Failed: the attesting
//     Task and the Place of its step, the Input and the Head it failed at, and the review's head
//     and body.
//   - owe_entry: the task of the entry the reporting claim is behind, the run's own given task, is
//     owed to that claim again: Owe names the run (Role, Task, Place, Phase, Entry, MovedBack) and
//     carries no Report.
//   - stop: a task stopped, or a report met its stop: Notice tells To (the Owner) of Kind
//     "task-stopped" or "late-report" why, naming the Task and Place.
//   - notice: Notice tells To of Kind "pull-request-at-another-head" or "review-stuck" why.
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
//   - tell: Tell tells the worker of a step of another task than the report's, by its Claim and
//     Role, Why, naming its Task: the head at which an input of its work passed or failed its
//     attestation.
//   - late_review: Late carries the report of a review whose request for changes returned its
//     inputs before the reviewer completed, to the worker of each input it failed: that input's
//     Claim, Role and Task, the Reviewed task, the Report the row now holds, and the review's head
//     and body.
//   - read_attestations: Read asks the ancestry read of a passed task's head, which its
//     attestation waits for: the Task, its join Attempt, and the Position and Entry of its step's
//     latest run.
//   - join: Join asks the join of a task's needs at its new Attempt and holds its step's start
//     until the join is made: the Task, the Role, Place and Phase of its step, the phase From the
//     move left, moved back, and the Reason the start carries.
//   - refuse: the caller is answered Refuse: Status, Code and Words.
//
// Within one step the effects come in this order: closes, then moots, then what the step owes or
// tells with its opens, then the answer to the caller, where there is one. A report already applied
// with the same body has no effect: the runner answers it HANDOFF_ALREADY_RECORDED (Recorded).
//
// # Rules of Step
//
// Delivered closes, as delivered, the wait of the owed task its Effect owed, and drops it; an
// Effect no owed task holds changes nothing. Restart changes nothing and emits nothing: no field
// lives only in memory, and the runner carries the effects it committed.
//
// A Report r at time t is judged by the first of these rules that answers. A refusal marked spent
// adds (r.Key, r.Body) to Applied, so the same report again is already recorded; an unspent one does
// not, so the same report is judged again. T is the task r.Task names.
//
// Where a task stands: phase(T) is admitted at place 0, the phase of its place while it runs or
// waits for attestation, held while stopped, verifying, or done. stoodAt(T) is the phase of its
// place while stopped, and phase(T) otherwise. runsAt(p, role) says some running task stands at p
// with role on its place. rolePlace(T, role) is T's place where role works it, else the first place
// of T whose role is role, else 0. stepOfRole(T, role) is the first step place of T whose role is
// role, else 0. row is role's row at rolePlace(T, role), the zero row where none is kept, and entry
// the run there of role with the highest Entry, the zero run where none is.
//
//  1. Applied holds r.Key: with r.Body, no effect; with another body, refuse 409
//     HANDOFF_RETRY_CHANGED, the state as it was.
//  2. r.Write is "key_reused": refuse 409 HANDOFF_RETRY_CHANGED; "failed": refuse 502
//     DISPATCH_WRITE_FAILED. Both unspent.
//  3. r.Serving or r.Generation is not s.Generation: refuse 409 HANDOFF_STALE_GENERATION, naming
//     Serving where it differs and Generation otherwise; spent.
//  4. r.Role is the architect: refuse 409 ACCEPTANCE_IS_SIGN_OFF; spent.
//  5. No task has ID r.Task: refuse 409 HANDOFF_NOT_CURRENT_PHASE (no step of the plan); spent.
//  6. T is passed: refuse 409 HANDOFF_NOT_CURRENT_PHASE (waits for attestation); spent.
//  7. The step's worker is entry's claim, or where no run is, the claim of the step at
//     rolePlace(T, role), or none at place 0. A worker that is not r.Claim, both named: refuse 409
//     HANDOFF_NOT_THE_STEPS_WORKER; unspent.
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
//     task's step there, or T's stopped step where T stopped there) and r.Role is none of them; and
//     in both cases r ran unreported: r.Claim named, row not completed, entry given. Else the report
//     is late where T is stopped, stoodAt(T) is reported, stepOfRole(T, r.Role) is T's place, a step
//     place, and r ran unreported. Neither: refuse 409 HANDOFF_NOT_CURRENT_PHASE; spent.
//  11. Lingers: refuse 409 TREE_LINGERING; spent.
//  12. Late: stop (late-report, T's place) to Owner, then refuse 409 TASK_STOPPED; spent.
//  13. r.ReturnTo above 0, judged from site, T's place where current and stepOfRole(T, r.Role)
//     otherwise: site 0, ReturnTo past T's last step, or ReturnTo not before site: refuse 409
//     RETURN_REFUSED; spent.
//  14. The merge forward's fence, the inputs of T the step attests, and the late review, which the
//     rules below read. Each reads attestedInputs(T, p), the work the step at p attests: none
//     unless Attests and that step Attests; T itself where T implements and p is at or past T's
//     last implementing place, since a step before it reads no implementation of T yet; else each
//     task that implements whose work T reads, through each need that implements nothing.
//     a. current, reported is planning, testing, reviewing, step or retro, PullRequest holds a
//     merge forward, and r.Commit is not PullRequest.Head: where a merge forward of the record's
//     stretch of work (its ask, else the newest that landed before it) replaced r.Commit, or where
//     r.Commit is "" and one landed, refuse 409 HANDOFF_HEAD_MERGED_FORWARD; spent. Its words tell
//     r.Role to work at the head the pull request stands at now, unless the record's ask still owes
//     its merge and its hold reaches r.Role (the worker of PullRequest.Task at reported, where that
//     is neither the role asked nor the architect nor an implementer): then to wait for the merge
//     to land, or, where T's worker of r.Role is also its worker of the role asked, to make that
//     merge itself.
//     b. late says r is the first report of the reviewer's run whose request for changes already
//     returned T's inputs: Attests, T implements nothing, entry is the reviewer's run of T's place,
//     given, a step place, T waits for attestation, row is of that place, not completed, and its
//     Decision is changes_requested at DecisionHead r.Commit, which is named.
//     c. The inputs r attests, where current, Attests and T is at a step place; otherwise none, and
//     r.FailedTasks named refuses 409 FAILED_TASKS_UNEXPECTED. fails says r fails them: its Verdict
//     is fail, or r.Role is the reviewer and it named failed tasks or its row requested changes.
//     failed is r.FailedTasks, each a distinct input, and the one input of a failure that names
//     none. Refusals, each 409 and unspent: FAILED_TASKS_UNEXPECTED (failed tasks named where the
//     step attests none), FAILED_TASKS_NEED_FAILURE (a pass names failed tasks), FAILED_TASK_INVALID
//     (a failed task is no distinct input), FAILED_TASKS_REQUIRED (a failure of several inputs names
//     none), FAILED_TASKS_NEED_REJECTION (an approval names failed tasks), ATTESTATION_WAITING (T's
//     step waits), ATTESTATION_INPUT_RUNNING (an input has not passed at a recorded head),
//     ATTESTATION_STALE_READ (r.Read is of another task, place, entry, attempt, head or inputs) and
//     ATTESTATION_OLD_HEAD (r.Commit is not an input's head, is not T's join holding it, and no read
//     proves it). Nothing is attested where the step reads no input and does not implement, or where
//     r is late. Else the evidence is one attestation of each input at r's entry and T's join
//     attempt, from the input's passed head to r.Commit: fail where failed names it, read where
//     r.Role is the reviewer and does not fail, else pass.
//  15. reported ends with a handoff record its writer is r.Role: no r.Body, refuse 400
//     HANDOFF_REPORT_REQUIRED; otherwise r.Body, refuse 400 HANDOFF_REPORT_UNEXPECTED. Unspent.
//  16. r ends the retro (current at retro) with no Rating while MustRate: refuse 400
//     PLAN_RATING_REQUIRED; any other with a Rating: refuse 400 PLAN_RATING_UNEXPECTED. Unspent.
//  17. Taken: Applied gains (r.Key, r.Body); row takes r's Claim, Commit, Verdict, Summary, Record,
//     Version, Body, Session and FailedTasks, Completed t, and the Rating and Reason where r ends the
//     retro; MovedAt is t; and the wait of a task still owed for entry, the run r reports on, closes
//     as advanced. Where current and Attests, the evidence rule 14c read is kept, each attestation
//     replacing the step's own of no later attempt or entry, and where r.Read read a head, T's
//     JoinedHead is r.Commit and its JoinedInputs the read's inputs, T's own left out.
//     Not current, the merger's report at verifying clears MergerOwed, and nothing
//     moves, then the attestations settle. Where r is late (14b), the report of the review reaches
//     the worker of the last implementing step of each input its evidence of r's entry failed
//     (late_review), nothing moves, and the attestations settle. Current, by phase(T):
//     planning and retro move on;
//     implementing moves on where PullRequest is open or merged, but where GitHubUnread and it is
//     open at another head than r.Commit, notice (pull-request-at-another-head) to Owner;
//     testing and step move on at pass and return at fail;
//     reviewing returns at row's Decision changes_requested, moves on at approved with DecisionHead
//     the PullRequest's Head, and otherwise notices (review-stuck) to Owner;
//     any other phase moves nothing. Then the attestations settle.
//
// To move on: on an attesting plan the pass is first recorded (below); past the last place T is
// done, or passed where Attests and T's line holds no merge, since only the merge's gate attests
// the task that merges; otherwise T stands at the next place, which is entered.
// To record a pass, where Attests and T is at a step place that does not wait for attestation and
// is T's last implementing place or its last step: the head is the row's Commit, the approved head
// where the step reviews and its row approved, else the pull request's; it becomes T's JoinedHead,
// and its PassedHead where that place implements or T implements nothing. Where T's line merges and
// the place is its last step, the merge's gate is read: where it is shut T waits for attestation
// and the move stops there.
// The merge's gate opens where each task of the issue but T is done, T's own head is current (its
// pull request stands at its JoinedHead and a read or its merge proves that head), its needs are
// done, its join is current, every attester of T and of each input they co-read covered its inputs,
// and T's join holds the head at which each input was attested by an attester that does not read T;
// before it is read, each task whose attestation is complete is made done, and the ancestry read
// T's attestation waits for is asked (read_attestations), once in a step.
// To return: where Attests, T implements nothing and its step attests inputs, the work goes back to
// the inputs instead (below); otherwise to place ReturnTo, else to the first step place before T's
// whose step Implements; T stands there, Pass rises by one, and the place is entered moved back.
// With no such place T is stopped and StoppedReason says why; every task still owed for T is mooted
// as task stopped; stop (task-stopped, T's place) tells Owner; and the stop's notice is opened.
// To return the inputs: T waits for attestation, and for each input its evidence of the step's
// entry failed, the tasks that need that input are told its failed head (tell, marked in Told under
// "attestation-input-told" so it is told once), and an input that stands passed is moved to its last
// implementing place, running, its Pass raised, and that place entered moved back, its owe_task
// carrying why it failed. A failure that failed no input returns nothing.
// To enter a place: its role's entry rises to one above the highest that role holds on any run of the
// issue; a run of the place's role and claim at that entry, given, is kept; that role's row there
// loses its completion (Commit, Verdict, Summary, Record, Version, Report, Session, Completed,
// FailedTasks, Decision, DecisionHead, Rating, Reason); every task still owed for that place and role
// is mooted as entry superseded; and owe_task owes the step's task, carrying the report row now
// holds, with its open, and Owed keeps it.
// To settle the attestations, where Attests and the tree does not linger: each task whose
// attestation is complete is made done; a task that implements nothing, whose join is ready and no
// longer current, goes back to its first attesting place, running, its Pass and JoinAttempt raised,
// its owed tasks mooted as entry superseded, and its join asked (join); and a task that waits for
// attestation at a step whose work stands - its row completed, or a reviewer's own approval, and at
// reviewing an approval of its pull request's head - moves on, carrying its row's report.
//
// # Words
//
// Each refusal's and notice's words are composed in words.go and words_attest.go from the values the
// rule read. Where the completion route answers the same refusal before the fact, its words are the
// route's.
//
// # What this step leaves to others
//
// The review round's linked pull requests and deferred technical read, a parent's wait for its
// children, an owner's retro, the next change a merger's completion lets start, and the Dispatch
// step records and ratings a run's end writes are not decided here.
package workflow
