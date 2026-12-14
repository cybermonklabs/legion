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
//   - Attests: the issue's plan attests its tasks' inputs.
//   - PullRequest: the pull request the record holds for the issue: State "" (none), "open",
//     "merged" or "closed", and its Head.
//   - MovedAt: the time of the last report that moved the issue.
//   - Tasks, by ID: each task's Line, its steps in order, place 1 the first; At, the place the task
//     stands at, 0 before its first; State, "running", "passed" (its steps passed and it waits for
//     attestation), "stopped", "verifying" or "done"; StoppedReason; and Pass, the count of its
//     returns. A LineStep is the phase it runs as, its Role, the Claim its start runs under, and
//     Implements, whether its type is implementation. Steps stand first on a line; the retro and
//     the merge, where a line holds them, stand after its last step. A place whose phase is neither
//     retro nor merging is a step place. An issue with no plan rows is one task, ID "", whose line is
//     the default steps.
//   - Runs, by (Task, Place, Role, Entry): each start of a step: its Claim, the Entry it raised, one
//     above the highest entry its role held on the issue, whether the move that raised it moved the
//     task back (MovedBack), and whether the entry's task was written on it (Given).
//   - Rows, by (Task, Place, Role): each role's phases row at one place: the Claim that completed it,
//     the Commit, Verdict and Summary it reported, the handoff Record and Version the daemon wrote,
//     the Report body and the Session the record was written under, Completed (the time it was
//     applied), FailedTasks, the reviewer's Decision of the round (a ReviewDecision, below), the
//     review history (below), and the retro's Rating with its Reason.
//   - Applied, by Key: each report key applied, with the report body it was applied with. The
//     runner may load only the entry of the event's key: Step reads no other.
//   - Owed, by Effect: each task owed to a claim whose wait is open: the effect that owed it (also
//     its obligation's episode), the Claim, and the Task, Place, Role and Entry of the run it is for.
//   - LastEffect.
//   - PlanRoles: the roles the plan in force defines (record.StoredPlan.Roles), sorted.
//   - RoundCap: review_round_cap (the engine's Config.ReviewRoundCap); 0 is no cap.
//   - Linked: each pull request the issue links, its link not refused, whose row is the issue's,
//     other than the own pull request of the task the event names, in the order of the links
//     (record.Store.PullRequestLinksOf: repositories compared without case, then numbers), each
//     read as PullRequest is.
//
// What the review round reads beside these:
//
//   - PullRequest and each of Linked, from its pull_requests row (record.PullRequest): Repo and
//     Number; Pushes, the pushes it holds (Before, SHA); MergeState, Mergeability and HeadChecks as
//     GitHub spells them; ReviewRequests, with ReviewRequestsRead false where the count is unread;
//     NullMergeableReads and NullMergeableSince; StateReadAt and EvidenceReadAt; ConflictRead, the
//     head of a first conflicting read waiting for its second; ConflictingHead; Checks, the line
//     naming each check run GitHub reported on the head (workflow's headChecks), "" for none; and,
//     for a linked pull request, Decision, the round's decision it holds of its own. Times are the
//     runner's milliseconds since the Unix epoch.
//   - Each task's Rounds, ConflictRounds and CapTold (record.Store.ReturnCounts: its plan_tasks
//     row, or the implementer's phases row for a run with no plan rows).
//   - Each LineStep's Type, the plan step's type ("" for the retro and the merge), and Owner,
//     whether the owner works the step.
//   - Each run's Reviewed: the head its ended run is proven to have reviewed (the run ended at that
//     end commit, and its kept step record, of its own task, step, generation, role and claim, is of
//     the type review with a session, that end commit, an end and a passed or failed result), else
//     "".
//   - A ReviewDecision (phases review_decision; a pull request's review_decision; none is the zero
//     value): State "approved", "changes_requested" or "" none, the Head it was given at, its Body,
//     Person (a person's approval), Refused (why a review that would have decided it was set
//     aside), Deferred (the stuck notice a technical handoff defers: pull request, head, and the
//     handoff record and version that deferred it), and ToldHead, ToldState and Told, the head and
//     findings a stuck merge state was told for.
//   - Each row's ReviewedHead and Reviews, by Claim: the head each claim's review read at the place
//     and the entry it read it on (phases reviewed_head and reviews).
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
//     MustRate, whether the caller's plugin must rate.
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
//     Body; and Reason, the move's reason the task names: a request for changes' Body.
//   - owe_entry: the task of the entry the reporting claim is behind, the run's own given task, is
//     owed to that claim again: Owe names the run (Role, Task, Place, Phase, Entry, MovedBack) and
//     carries no Report.
//   - stop: a task stopped, or a report met its stop: Notice tells To (the Owner) of Kind
//     "task-stopped" or "late-report" why, naming the Task and Place.
//   - notice: Notice tells To of Kind "pull-request-at-another-head", "review-stuck" or
//     "pr-blocked" why. A review-stuck notice's Summary names the fact that wrote it (the reviewer's
//     completion) and its Topic the reviewer's role topic, "" for a round stuck on a merge state.
//   - post: Message.Body is posted on the issue (record.MessagePost).
//   - role_message: Message.Body is sent to the claim Message.To (record.RoleMessage).
//   - tell: Tell.Why is told, kept, to the claim Tell.Claim of an agent of Tell.Role on Tell.Task
//     (record.CapPrompt): the round cap's prompt and the reviewer's ask to name its failed inputs.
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
//   - refuse: the caller is answered Refuse: Status, Code and Words.
//
// Within one step the effects come in this order: closes, then moots, then what the step owes or
// tells with its opens, then the answer to the caller, where there is one. A return that counts a
// review round owes its task with its open, then posts the cap's message, tells the owner and
// prompts the agents; a round stuck on a merge state messages the reviewer, then tells the owner.
// A report already applied with the same body has no effect: the runner answers it
// HANDOFF_ALREADY_RECORDED (Recorded).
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
//  14. r.FailedTasks named, unless current, Attests and T at a step place: refuse 409
//     FAILED_TASKS_UNEXPECTED; unspent.
//  15. reported ends with a handoff record its writer is r.Role: no r.Body, refuse 400
//     HANDOFF_REPORT_REQUIRED; otherwise r.Body, refuse 400 HANDOFF_REPORT_UNEXPECTED. Unspent.
//  16. r ends the retro (current at retro) with no Rating while MustRate: refuse 400
//     PLAN_RATING_REQUIRED; any other with a Rating: refuse 400 PLAN_RATING_UNEXPECTED. Unspent.
//  17. Taken: before row is written, found is the review round of T as r found it, and row's
//     history credits a head it holds from before the history (Reviews, below). Applied gains
//     (r.Key, r.Body); row takes r's Claim, Commit, Verdict, Summary, Record, Version, Body, Session
//     and FailedTasks, Completed t, and the Rating and Reason where r ends the retro; MovedAt is t;
//     and the wait of a task still owed for entry, the run r reports on, closes as advanced. Not
//     current, the merger's report at verifying clears MergerOwed, and nothing moves. Current, by
//     phase(T):
//     planning and retro move on;
//     implementing moves on where PullRequest is open or merged, but where GitHubUnread and it is
//     open at another head than r.Commit, notice (pull-request-at-another-head) to Owner;
//     testing and step move on at pass and return at fail, a fail of a step of the type review of a
//     task of the plan, not the architect's, counting a review round;
//     reviewing settles the round (below);
//     any other phase moves nothing.
//
// To move on: past the last place T is done; otherwise T stands at the next place, which is entered.
// To return: to place ReturnTo, else to the first step place before T's whose step Implements; T
// stands there, Pass rises by one, the place is entered moved back with the move's reason, and a
// return that counts a review round counts it (below). With no such place T is stopped and
// StoppedReason says why; every task still owed for T is mooted as task stopped; stop
// (task-stopped, T's place) tells Owner; and the stop's notice is opened.
// To enter a place: its role's row there loses its completion (Commit, Verdict, Summary, Record,
// Version, Report, Session, Completed, FailedTasks, Decision, Rating, Reason) and keeps its Claim,
// ReviewedHead and Reviews; where the issue's key is an issue key and the role keeps a history of
// each agent's reviews (not keepsOneCommit: Legion's roles and the plan's), a head from before the
// history is credited, and for a task of the plan the row names the head of the newest review the
// place's claim read on the task, at any place of its role (Reviews gains it at this place), ""
// where the row holds only other claims' history; a place with no row gains one only where that
// names a head or a history. Its role's entry rises to one above the highest that role holds on
// any run of the issue; a run of the place's role and claim at that entry, given, is kept; a
// reviewer's start drops every linked pull request's decision; every task still owed for that
// place and role is mooted as entry superseded; and owe_task owes the step's task, carrying the
// report row now holds and the move's reason, with its open, and Owed keeps it.
//
// # The review round
//
// The round of T, at time t, is open unless T stands at reviewing. It is judged on the reviewer's
// row (completed where it holds a Commit or a Record) for T's own pull request, with the row's
// Decision, and, where T works the issue's links (its line holds the merge, or T is the one task
// of a run with no plan rows), for each open pull request of Linked, with that one's Decision. A
// request for changes on any rejects the round (its Body the reason); else a round stuck on any,
// the own first, is stuck; else an open one keeps it open; else it is approved. One pull request's
// round, with decision d:
//
//   - d changes_requested: rejected. No pull request: open.
//   - d approved and the approval stands (d's Head is the pull request's head and no push it holds
//     leaves that head or names none it replaced, a deletion aside): a person's approval is open
//     until the row is completed, and on the own pull request stuck on other code where the row's
//     Commit is not d's Head; closed is open; merged is approved; an open one is approved unless the
//     approval waits on GitHub's merge state (read at StateReadAt, not ending the round and no
//     confirmed conflict), and then, by the merge state at t, open where it waits quietly and stuck
//     on the merge state, naming its hold, where it is told.
//   - The row not completed: open. d none: stuck undecided. d's Head set aside (it does not stand
//     and no push is on its way): stuck on other code. Else open.
//
// The merge state at time t: clean, unstable or has_hooks end the round; unread, a first
// conflicting read of the head, or no Checks wait quietly; other than blocked or unknown is told.
// Blocked or unknown read their evidence as unread unless EvidenceReadAt is StateReadAt: checks
// running wait quietly; UNKNOWN with a run of null reads two or more of which span 90 seconds, or
// whose first is 30 minutes old at t, is told (mergeable-null); unknown, not MERGEABLE, no rollup
// or an unread count wait quietly; open review requests are told (review-requested); else the
// round ends.
//
// Settled by the reviewer's completion: rejected returns the work (to the first step before that
// implements) with the round's reason, counting a review round; approved moves on; stuck on a merge
// state, unless the decision it is stuck on (the row's, or the linked pull request's) was told the
// same finding at that head, role_message to the reviewer's claim where the issue's key is an
// issue key, the decision marked told (ToldHead, ToldState, Told gains the finding), and notice
// (review-stuck) to Owner; stuck otherwise, nothing where the round is undecided on a pull request
// whose stuck notice the row's Deferred defers (that pull request, open at that head, and the row's
// Record and Version), where the row completed with no decision at a conflicting head whose merge
// forward is owed, or where found was stuck the same way at the same head; a Deferred of anything
// else is dropped first, with the decision where it held no State and no Refused; else notice
// (review-stuck) to Owner, with the reviewer's role topic where the issue's key is an issue key.
// Open moves nothing.
//
// To count a review round of T, ended at place p: Rounds rises; with an open, unwithdrawn merge
// forward of the own pull request's head ConflictRounds rises and nothing is told. Else, with
// counted = Rounds - ConflictRounds, at or above RoundCap: where CapTold is not RoundCap, CapTold
// becomes RoundCap and the cap's message is posted on the issue, naming the agents it prompts;
// notice (pr-blocked, p) to Owner at every such round; and where CapTold changed, tell of the cap's
// prompt to each agent of T's steps of the type planning, implementation, testing or review the
// owner does not work, by the claim of the step's run of the highest entry, else its step's, one
// agent per claim.
//
// What the round attests, where the step at T's place attests work (its inputs are T itself where T
// implements, else each task that implements whose work T's needs reach): an approval moves on only
// once it attests each input — the approval names a head, T waits for nothing, no evidence of this
// entry and join attempt failed the input, and the input is passed at a head the approval read (the
// head itself, the head T's join took for it, or a read of this entry and attempt recorded at that
// pair) — and each input it reads is recorded passed, attested by the row's handoff record. A
// request for changes returns the work only once it names what failed: evidence of this entry and
// attempt, read at the decision's head and of the input's passed head; or, where the step attests
// one input alone and the decision's head is that input's work, that input is recorded failed. Else
// the reviewer is told, once for the task, entry, attempt and head (State.Told), to complete again
// naming every failed input, and nothing returns. A task that implements its own work returns as
// any other.
//
// The round emits no close and no moot of its own: the ones a settled round leads to are the moves'
// (enter, the return's stop), each naming the episode of an owe effect the core emitted before and
// still holds in Owed.
//
// # Words
//
// Each refusal's and notice's words are composed in words.go from the values the rule read. Where the
// completion route answers the same refusal before the fact, its words are the route's.
//
// # What this step leaves to others
//
// Attestation of a task's inputs, the fence of a merge forward, the review round's deferred
// technical read, a parent's wait for its children, an owner's retro, the next change a merger's
// completion lets start, and the Dispatch step records and ratings a run's end writes are not
// decided here.
package workflow
