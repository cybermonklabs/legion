// Package workflow is the pure step that applies a phase worker's report to its issue: the one
// completion call (handoff_complete) a worker of a step sends, with its report, once the daemon has
// written the report's Dispatch handoff record. Step decides whether the report is taken, refused or
// already recorded, which phases row it completes, where its task moves, and which task is owed to
// which claim. It reads no clock, database, network or random source and starts no goroutine; the
// runner (internal/corerun, through this core's adapter, internal/corerun/workflowcore) builds
// State, applies one Event, commits the next State with the effects in one transaction, and carries
// the effects out.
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
//   - Attests: the issue's plan attests its tasks' inputs (plan_tasks' stored plan,
//     TaskAttestations).
//   - Evidence, by (Task, Attester, Position): each attestation of one input by one step, from
//     task_attestations (record.Store.Attestations): the input Task, the Attester task and the
//     Position of its step, the Entry and join Attempt it was read on, the input's SourceHead, the
//     ReadHead the step read, its Verdict ("pass", "fail" or "read", a reviewer's completed read
//     that only its round's approval makes a pass) and its Report, the handoff record.
//   - Told, by (Kind, Key): each message of an input's head already sent, from processed_events
//     (record.Store.MarkProcessed) under the source the Kind names.
//   - OutOfWorkflow: the issue is out of the workflow, record.InWorkflow false: its Dispatch status
//     (issues.status) is one record.OutOfWorkflow names, or its phase is done.
//   - PullRequest: the pull request the record holds for the task the event names (workflow's
//     scopePullRequestRow, a pull_requests row): State "" (none), "open", "merged" or "closed"; its
//     Head, Repo, Number and Branch, and the Task whose pull request it is; MergedIntoIssueBase,
//     whether it merged into another issue's branch (merged_into_issue_base), which is no merge of
//     the issue; WorkingCopy, the working copy a jj command of a remedy names for Branch (workflow's
//     Engine.WorkingCopyArg of the issue and Branch); and MergeForward, the record's ask that a role
//     merge Base forward onto Head (record.PullRequest.MergeForward), which the merge-forward fence
//     reads: the Role asked ("" the implementer's), the Phase it was asked in, Own (asked at the
//     task's implementation step), Landed (the head the merge left, "" until it lands), Earlier
//     (each merge forward of the same stretch of work that landed before it, oldest first) and
//     Withdrawn. A MergeForward whose Head is "" is no ask.
//   - Implementer: the claim the implementer of that task works under, whose topic a notice names:
//     the claim of the task's first open run of the implementer (record.Store.OpenRuns), where it is
//     a claim of the project, else the implementer's own claim (workflow's taskWorkerOf).
//   - MovedAt: the time the issue last moved: its last report taken, its last pull request event
//     that moved a task, or its last settle that released its held retro.
//   - Tasks, by ID: each task's Line, its steps in order, place 1 the first; At, the place the task
//     stands at, 0 before its first; State, "running", "passed" (its steps passed and it waits for
//     attestation), "held" (held for another cause than its children, its worker's claim failed
//     for one), "verifying", "done" or "cancelled" (a HeadFailed found no return that could take
//     its work back, R16's cancellation, which the runner carries out); Pass, the count of its
//     returns; Reruns, the count of the runs again of the step at At, in a row, which the adapter
//     sets to 0 at a new generation; LastReturn, the Head of its last head_failed return and the
//     Failing checks that return has carried so far, which the runner clears when the head of the
//     task's pull request moves; and, from plan_tasks, what attestation reads: Needs, the tasks it
//     needs; PassedHead,
//     the head of its last own pass; JoinedHead and JoinedInputs (joined_head and joined_inputs,
//     each key of that map with its head), the join its work stands on and the heads a read proved
//     it holds; JoinAttempt, the join it waits for; Wait, what its step waits for ("" nothing,
//     "join", "agent" or "attestation"); JoinBlocked, its join conflicts or is unmerged;
//     JoinUnqueued, for a running task whose step waits for its join, that no task_branch row of
//     the issue's generation makes the join of JoinAttempt (record.Store.TaskBranchQueued), as a
//     re-admission leaves the join wait it carries from a generation the issue left; and
//     PullState, PullHead and PullMergeForward, the pull request of its own branch and the record's
//     merge-forward ask on it (as PullRequest.MergeForward). A LineStep is the phase it runs
//     as, its Role, the Claim its start runs under, Implements, whether its plan step's recorded
//     type is implementation, the type a return reads (Walk.returnTarget reads the plan's steps,
//     not a run's), and Attests, whether its step attests its task's inputs (record.AttestingStep:
//     a testing or review step that is neither the acceptance nor an owner's); Agent and ClaimAgent,
//     the plan's logical agent and the agent of the claim that runs it (record.PlaceAgents). The core
//     reads no step as lost: the daemon refuses to boot with a deployment that loses a role or a
//     model a registered plan uses. AgentHeldByChildren says the issue's children
//     wait holds the task's current start (record.StartHeldByChildren). Steps stand first on a line;
//     the retro and the merge, where a line holds them, stand
//     after its last step. A place whose phase is neither retro nor merging is a step place. A step
//     place and a retro place each wait for their own agent while it is busy, never for another
//     agent of the issue (the agent wait, below). An
//     issue with no plan rows is one task, ID "", whose line is the default steps.
//   - Runs, by (Task, Place, Role, Entry): each start of a step: its Claim, the Entry it raised, one
//     above the highest entry its role held on the issue, whether the move that raised it moved the
//     task back (MovedBack), whether the entry's task was written on it (Given), Phase, the phase
//     its start recorded (record.Run.Phase), which a later version of the plan does not change, and
//     ReviewType, whether the step record its start kept names the type review (record.Run.Kept.Type).
//   - Rows, by (Task, Place, Role): each role's phases row at one place: the Claim that completed it,
//     the Commit, Verdict and Summary it reported, the handoff Record and Version the daemon wrote,
//     the Report body and the Session the record was written under, Completed (the time it was
//     applied), FailedTasks, the reviewer's Decision of the round (a ReviewDecision, below), the
//     review history (below), and the retro's Rating with its Reason.
//   - Applied, by Key: each report key applied, with the report body it was applied with. The
//     runner may load only the entry of the event's key: Step reads no other.
//   - Owed, by Effect: each task owed to a claim whose wait is open: the effect that owed it (also
//     its obligation's episode), the Claim, and the Task, Place, Role and Entry of the run it is for.
//   - AgentWaiters, by (Since, Task, Episode): the issue's agent waiters in the record's FIFO order
//     (StepWaitSince, task), including legacy waiters whose Episode is 0. Each names Generation,
//     Task, Place, Role, Claim, planned Agent and actual ClaimAgent, Since, whether children hold
//     its start, and for a core-owned waiter its Episode (the await_agent effect's id) and Start
//     (the Owe payload). The runner keeps a core-owned await_agent until its Close or Moot and loads
//     it even if the record has already cleared StepWait, so withdrawal cannot orphan the wait.
//   - RunningAgents, by Task, and RunningAgentsKnown: the current record's running-step snapshot,
//     including held steps, with each step's planned Agent, actual ClaimAgent and ChildrenHeld
//     (record.RunningSteps, record.StartHeldByChildren). Known distinguishes a read that found none
//     from a pure caller that did not supply this snapshot; the latter derives reservations from
//     Tasks. Each move updates this derived snapshot inside the step; the runner reloads it.
//   - LastEffect.
//   - PlanRoles: the roles the plan in force defines (record.StoredPlan.Roles), sorted.
//   - RoundCap: review_round_cap (the engine's Config.ReviewRoundCap); 0 is no cap.
//   - Linked: each pull request the issue links, its link not refused, whose row is the issue's,
//     other than the own pull request of the task the event names, in the order of the links
//     (record.Store.PullRequestLinksOf: repositories compared without case, then numbers), each
//     read as PullRequest is.
//   - CloseHeld: a link of the issue's set holds its close (workflow's setHolds: an open linked pull
//     request, a link whose read is owed, or one refused as unserved or unreadable), or this
//     process's boot has not yet taken the links of the running issues (the engine's awaitsBoot).
//   - Entries, by Role: the highest entry the record holds for each role, over its runs of every
//     generation and step and its phases rows (record.RoleEntryRun and record.PhaseRowsEntry, as the
//     engine's enter reads them), which a generation's clear does not lower.
//   - RerunFreshAfter: the deployment's rerun_fresh_after (design row 4 of INFRA-3570): a step that
//     runs again this many times in a row starts a fresh agent, and twice this many tells the
//     controller; 0 is never, and the config refuses a value below 1.
//   - OpenDefects, in the order they were recorded: each defect the issue recorded whose next change
//     has not started (record.OpenDefects). A failure that would record one of them again records
//     nothing new: record_defect is idempotent on {Task, Place, Why}.
//
// What the review round reads beside these:
//
//   - PullRequest and each of Linked, from its pull_requests row (record.PullRequest): Pushes, the
//     pushes it holds (Before, SHA); MergeState, Mergeability and HeadChecks as GitHub spells them;
//     ReviewRequests, with ReviewRequestsRead false where the count is unread; NullMergeableReads
//     and NullMergeableSince; StateReadAt and EvidenceReadAt; ConflictRead, the head of a first
//     conflicting read waiting for its second; ConflictingHead; Checks, the line naming each check
//     run GitHub reported on the head (workflow's headChecks), "" for none; and, for a linked pull
//     request, Decision, the round's decision it holds of its own. Times are the runner's
//     milliseconds since the Unix epoch.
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
// What a move's holds and an owner's retro read beside these, the tree's facts:
//
//   - OwnArchitect: the claim of the issue's own architect (record.OwnerClaim), whichever architect
//     owns its notices: it works the retro of a task whose owner does it.
//   - ChildrenWait: the issue's wait on its open Dispatch children (record.Issue.ChildrenWait):
//     Owner, the task whose start it holds; Start, that start's phase ("" no wait); Reason; Since;
//     Children, the keys of the children it is on; and Fresh, that the start it holds begins a new
//     session of its claim once the children close (design row 4 of INFRA-3570).
//   - ChildrenWaitedAt: the time the issue last moved into awaiting_children
//     (record.Issue.ChildrenWaitedAt), which outlives the wait; 0 never.
//   - OpenChildren, by Key: each open Dispatch child of the issue, with the Status that holds it and
//     its Cycle, the issue above it its own blocked_by link names ("" none): the engine's
//     childrenOpen, record.OpenChildWaits over Store.DispatchChildren and Store.TreeIssues.
//   - Beneath: the keys of the issues beneath it whose work has still to happen (record.WorkBeneath
//     over Store.TreeIssues), in key order.
//   - Resting, by Key: each root still in the workflow whose design-gate step rests on the issue's
//     approval (record.RestingRoots): its Steps that rest, by name (record.StepNames), and its Phase.
//     A root that names no step still rests, and its hold's words name it by its Phase alone.
//   - Of each task: State "held_for_children", held before its retro at its retro's place
//     (plan_tasks held with hold reason children, record.HoldForChildren), or "awaiting_children",
//     the owner of ChildrenWait at its start's place (record.Issue.WaitHolds); OwnersRetro, no step
//     of the task implements, so its owner does its retro (record.OwnersRetro of a stored walk's
//     steps); and RetroHeldTold, the codes of the holds its owner was told of in the latest run of
//     its retro (processed_events of kind retro-held-told), sorted.
//   - Of each run: BeforeWait, it started before ChildrenWaitedAt (step_starts.started_at before
//     issues.children_waited_at), which the runner derives at each load and writes nowhere.
//
// What a settle reads beside these (Settle and SettleStart, below):
//
//   - OpenRuns, by (Generation, Task, Place, Role, Entry): each run of the issue's own steps the
//     record holds open, of any generation, opened by a start or by the boot for a run no start
//     counted (record.Store.OpenRuns, OpenUncountedRuns): the Generation it is of, its Task, its
//     Place read on the line of the issue's plan in force whatever its generation, so it compares
//     with a place starting again as the engine compares the record's places (0 where that line
//     holds none, the retro beside the merge among them), its Role, Claim and Entry (0 where no
//     start raised one), and RetroOpen, that it is its generation's retro and that retro of no
//     phase, after the close or beside the merge, is open (record.RunRetro.Open). The runner loads
//     it for a Settle, a SettleStart and a HeadFailed: Step reads it nowhere else.
//   - TreeWaits: the tree runs nothing yet for a cause other than its linger (record.TreeRunning
//     false while Lingers is false): its lifecycle is not open under the workflow, or its root
//     waits in the line for the promotion that opens it (record.QueuedRoot).
//   - MergeCannotLand: the issue's merge, awaiting its landing in the tree its root lingers in, can
//     no longer land there (the engine's mergeCanLand false): the linger has run out at the
//     event's time (record.Lingering) or a fact closed it, the pull request of the task that merges
//     is neither open nor merged while a link of its set holds the close (mergeToLand), and the
//     close of the root's linger handed the issue over to no tree (record.Handover of the root's
//     tree and generation). The runner may load it only for a Settle or a SettleStart, from the
//     fact the settle follows, which alone knows whether it closed the linger.
//
// No field lives only in memory.
//
// # Events
//
//   - Report (NewReport): one completion call. Key, the report's key (intake idempotency); Claim and
//     Role of the caller; Task, the task the route named; Generation, the issue's run the route read,
//     and Serving, the run the claim serves; Entry, the entry the claim serves (0 none); Commit,
//     Verdict, Summary; ReturnTo, the step a fail names to return to (0 none); FailedTasks; Body,
//     the report; Write, the outcome of the route's write of its handoff record before the fact (""
//     none written, "written", "key_reused", "failed"); Record and Version, the record written;
//     Session, the claim's session it was written under; GitHubUnread, the route could not read
//     GitHub's pull request of an implementer's completion; Rating and Reason, the plan's rating (0
//     none); MustRate, whether the caller's plugin must rate; OwnClaim, whether Claim is the role's
//     own claim of the issue (claim.NewToken); ClaimHolds, where Serving is 0 (the claim serves no
//     run), what the claim holds, as the route reads it (api's heldTaskNotCurrent); and Read, the
//     route's ancestry read of the commit an attesting completion names (intake.AttestationRead:
//     its Task, Position, Entry, join Attempt, the Head it read and the Inputs it proved that head
//     holds, by key), Head "" no read.
//   - Delivered (NewDelivered): the task an owe effect owed was delivered; Effect names it.
//   - WorkPoint (NewWorkPoint): the composed step reached the work point of an obligation this core
//     opened; Point names its Kind, Subject and Episode.
//   - Restart (NewRestart): the runner started again.
//   - Settle (NewSettle): a fact of the engine decided the issue, and the runner asks the core to
//     settle what that decision leaves of the issue's own runs, retro and joins.
//   - SettleStart (NewSettleStart): a start of a step is about to begin at Starting, the Task and
//     the Place on the line of the plan in force (0 for a place that line does not hold), and the
//     runner asks the core to end the issue's own runs that are over before it (the engine's
//     settleStart).
//   - AgentAvailable (NewAgentAvailable): after a run ends or a task changes, the runner loads the
//     current issue, running steps and ordered waiters and asks the core to reconcile and hand on
//     the agents. AgentGeneration is the fact's generation; a stale generation does nothing.
//   - AgentWaitsWithdrawn (NewAgentWaitsWithdrawn): a lifecycle fact withdraws the retained waits
//     of AgentGeneration, with AgentWithdrawal RunEnd, Backlog or ProjectPause.
//   - AwaitAgent (NewAwaitAgent): the engine's start found a step's agent busy, and hands the core
//     the start it was about to make, AgentStart, an Owe: its Claim, Role, Task, Place and Phase,
//     MovedBack, the Report it carries, its Reason and the input it is Failed for (its Entry,
//     Resent and FromAgentWait are not read). The engine writes no wait of its own.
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
//   - HeadFailed (NewHeadFailed): a check of CI (Kind "ci", the runner's settlement of the checks
//     at the head the record holds) or the merge (Kind "merge", the merge queue's removal of the
//     task's entry with no merge) failed at Head, the head of Task's own pull request when the
//     runner saw it. Failing and Cancelled are the checks that settlement read, which the words of
//     the start it owes name.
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
//     Body; Reason, the move's reason the task names: a request for changes' Body; and, owed for an
//     input an attestation returned, Failed: the attesting Task and the Place of its step, the Input
//     and the Head it failed at, and the review's head and body. Fresh makes the start begin a new
//     session of its claim (To start a fresh agent, below).
//   - owe_entry: the task of the entry the reporting claim is behind, the run's own given task, is
//     owed to that claim again: Owe names the run (Role, Task, Place, Phase, Entry, MovedBack) and
//     carries no Report; Resent marks one Owed still holds, which opens no wait.
//   - record_defect: Defect names a defect of the issue that a failed step, or a HeadFailed, found
//     where no return can take its work back: the Task and Place of that step and Why, the defect's
//     text (To record a defect, below, and the HeadFailed rule). The runner records it as a role's
//     report_defect records one, which starts the issue's next change (R22). A defect OpenDefects
//     already holds is recorded no second time. It opens, closes and moots nothing.
//   - cancel_task: Defect names the task a HeadFailed cancelled, its place and the defect's words,
//     the same Defect as the record_defect before it. The runner cancels the task as R16's
//     cancellation does: its pushed head kept under an archival tag, with the defect's words as the
//     reason. It opens, closes and moots nothing, and owes no start.
//   - notice: Notice tells To of Kind "pull-request-missing", "review-stuck", "pr-blocked",
//     "rerun-fresh" or "rerun-controller" why; a rerun-controller notice is addressed to no one
//     (To ""), and the runner routes it to the project's controller (To start a fresh agent,
//     below). A
//     review-stuck notice's Summary names the fact that wrote it (the reviewer's completion) and its
//     Topic the reviewer's role topic, "" for a round stuck on a merge state. Of Kind
//     "phase-finished", it tells that a move ended the step at Place of Task: the step's Role, the
//     Phase the task left, and the step's Summary and Verdict (the engine's move notice). Where a
//     move holds the start of the place it reaches, it tells To, with the Role and Phase each kind
//     names: "retro-held", the hold before the retro (the implementer, retro, Why), after the move's
//     phase-finished; or "awaiting-children", the wait on open children (the architect, the phase
//     left, the report's Summary and Verdict, Why), in place of the move's phase-finished. None opens
//     an obligation.
//   - await_agent: Owe names the start a step's busy agent holds (Claim, Role, Task, Place, Phase,
//     MovedBack, Report, Reason, Failed and Fresh, Entry 0), at a move's entry or at an AwaitAgent's
//     hand-off. AgentWait keeps its Generation, Since, logical Agent and actual ClaimAgent even if
//     the task row later disappears or clears its wait. The runner keeps the original start,
//     including its pull selection and readmission, and the core opens a bounded start obligation.
//     A later owe_task with FromAgentWait starts that same kept work, not a reconstruction of it.
//   - await_children: Owe names the start a wait on open children holds in place of owing it: Claim,
//     Role, Task, Place, Phase, MovedBack, Report and Fresh, Entry 0, since no entry is raised. The runner
//     writes the issue's wait (record.Issue.SetChildrenWait) from ChildrenWait, with the task that
//     start would give, composed from Owe as owe_task's is and undecorated, that start's pull request
//     and the fact's re-admission; the issue's status where its tasks then put it; the cancel of the
//     pod's backstops where the issue stands in awaiting_children; and the drop of the merge forward
//     on the task's pull requests, telling the role it was asked of where it was the open ask.
//   - post: Message.Body is posted on the issue (record.MessagePost).
//   - role_message: Message.Body is sent to the claim Message.To (record.RoleMessage).
//   - tell: Tell.Why is told, kept, to the claim Tell.Claim of an agent of Tell.Role on Tell.Task
//     (record.CapPrompt): the round cap's prompt to an agent of the task's steps, or, to the worker
//     of a step of another task than the report's, the head at which an input of its work passed or
//     failed its attestation.
//   - open: Open tells the composed step a wait began: Kind "step" for an owed task, Subject
//     "<issue>/<task>/<place>/<role>/<entry>" of the run it is for, Episode the owe effect's id,
//     WorkLimit core.DeliverBound; or Kind "start" for a busy agent's held start, Subject
//     "<issue>/<task>/<place>/<role>/agent-wait", Episode the await_agent effect's id, WorkLimit
//     core.StartBound. Owner is the issue's Owner; Until is 0. Each new owe and held start is
//     followed by its open, but an owe_entry of a task Owed still holds (rule 8c).
//   - close: Close tells the composed step an owed task's wait ended in its work: Outcome
//     "delivered" (its delivery was applied) or "advanced" (its step's report was taken first); or a
//     held start's wait ended in "started" when its agent became free and its entry was raised.
//   - moot: Moot withdraws an obligation with the shared leaf's reason: EntrySuperseded,
//     TaskWithdrawn, NoLongerWanted, RunEnd, Backlog and ProjectPause.
//   - read_merge_state: Read names the pull request (Repo, Number) whose merge state the runner asks
//     GitHub for once the step commits (the engine's Config.ReadMergeState): the read a deferred
//     technical review waits for.
//   - late_review: Late carries the report of a review whose request for changes returned its
//     inputs before the reviewer completed, to the worker of each input it failed: that input's
//     Claim, Role and Task, the Reviewed task, the Report the row now holds, and the review's head
//     and body.
//   - read_attestations: Inputs asks the ancestry read of a passed task's head, which its
//     attestation waits for: the Task, its join Attempt, and the Position and Entry of its step's
//     latest run.
//   - join: Join asks the join of a task's needs at its new Attempt and holds its step's start
//     until the join is made: the Task, the Role, Place and Phase of its step, the phase From the
//     move left, moved back, and the Reason the start carries. A join a settle makes again is
//     Carried, at the task's own Attempt: the start the task's row keeps stands, and the join names
//     no From, MovedBack or Reason.
//   - end_step, report_step and rate_retro: Step asks for a write to the Dispatch step record of one
//     run, named by its Task, Place, Role, Claim and Entry: end_step, the end a move gave the run
//     (its Result, the place it ReturnedTo, its completion's Record and the Commit it ends at), or
//     the end, Result stopped, of a run a settle finds over, which names the run's Generation too
//     (0 on every other write); report_step, the Record of a report of a run a move already ended;
//     rate_retro, the retro's Rating of the plan and its Reason.
//   - refuse: the caller is answered Refuse: Status, Code and Words.
//   - judge_close: the close of the issue is judged again (the engine's judgeClose), since a next
//     change waits for the merger's completion of the generation that merged (changeDue). It
//     carries nothing and opens no wait.
//   - tell_close_holds: Merge names the pull request (Repo, Number) merged as the issue's own at a
//     move into merging that owes the merger because CloseHeld: the runner tells the owner each link
//     of the set that holds the close and no notice named yet (the engine's tellHolds), or nothing
//     while this process's boot has not taken the links. It opens no wait.
//   - take_merge: the runner takes, at T's move into merging, the merge GitHub already made of
//     Merge, the pull request (Repo, Number), as the issue's own: the merge step's record written
//     whole on Step (Task, Place, Role and Claim of the merge), and what the engine's take of the
//     merge writes beside the move into verifying (its merge snapshot, the change it ends, the
//     stored wait, the merge forward cleared, the row that writes close-wait.md, the first read of
//     the checks and the close-waits notice). It opens no wait.
//
// Within one step the effects come in this order: closes; then a move's moots; then a recorded
// defect, and the cancel_task that carries it; then what it owes, each owe with its open; then the
// move's phase-finished notice (a held retro's before its retro-held notice,
// await_children with its awaiting-children notice in its place, and take_merge after it); then the
// round's tells (a return that counts a review round posts the cap's message, tells the owner
// pr-blocked and prompts the agents; a round stuck on a merge state messages the reviewer, then
// tells the owner); then the rerun notice of a run again at the limit or at twice it (To start a
// fresh agent); then end_step; then rate_retro; then read_merge_state; then the answer to the
// caller, where there is one. A report that is not current emits, after its closes, its judge_close,
// then its report_step, and a late review its late_review effects. On an attesting plan the merge's
// gate tells input heads and asks reads before the moots of the move it gates, a return of the inputs
// tells their failed heads before it enters them and an input's round after the input's owe, and
// the settle of the attestations emits its effects last (a step that answers the caller settles
// nothing). A Settle emits the attestation settle's effects first; then, for each run it ends, in
// OpenRuns' order, the withdrawal of the task still owed for that run and the run's end_step; then
// the release of its held retro, as an entry emits it, or the retro-held notice of a hold that
// still holds it; then each carried join. A SettleStart emits, for each run it ends, in OpenRuns'
// order, the withdrawal of the task still owed for that run and the run's end_step, and nothing
// else. A report already applied with the same body has no effect: the runner answers it
// HANDOFF_ALREADY_RECORDED (Recorded), as it answers a merger's repeat its receipt says was taken
// (rule 3).
//
// # Rules of Step
//
// Delivered closes, as delivered, the wait of the owed task its Effect owed, and drops it; an
// Effect no owed task holds changes nothing. Restart changes nothing and emits nothing: no field
// lives only in memory, and the runner carries the effects it committed.
//
// A WorkPoint of a step's delivery wait changes nothing: delivery resends under the entry's single
// delivery id. A WorkPoint of an agent-wait start rechecks only that start against the current
// agent and FIFO snapshot: if it can start, Close (started) ends its wait and owe_task opens its
// step wait; otherwise it emits nothing, so the composed step tells the owner of the still-open
// wait. An unknown or already ended work point changes nothing.
//
// AgentAvailable reconciles retained starts: a removed, superseded or changed-claim task moots its
// old start; a prior generation moots it by RunEnd. If the tree does not linger, eligible
// core-owned waiters start in Since/task order. A running step or an earlier eligible legacy or
// core waiter sharing either the logical agent or claim agent blocks it; a start held by children
// does not. AgentWaitsWithdrawn moots the named generation's core-owned starts on an actual run
// end, backlog or project pause. Duplicate events cannot start or withdraw an ended wait again.
//
// AwaitAgent at time t takes AgentStart where its Task runs at its Place and the task's step there
// is its Role and Phase on its Claim (claimOf); otherwise it changes nothing. Where AgentWaiters
// holds a core-owned wait (Episode above 0) of that task, place and Generation that is still
// valid, nothing changes: a start found busy again opens no second wait, and its one start
// obligation stays open under its kind, subject and episode. Otherwise each task Owed still holds
// at that place and role is mooted as entry superseded (the start the busy agent kept from being
// made), the task leaves RunningAgents, and the start waits for its agent as a move's busy entry
// waits (await_agent with its open, the task's Wait "agent", its earlier waits withdrawn), from
// the Since of a wait of no episode the engine kept for that task, place and Generation, which
// keeps its place in the queue and leaves, and from t where none is.
//
// A Report r at time t is judged by the first of these rules that answers. A refusal marked spent
// adds (r.Key, r.Body) to Applied, so the same report again is already recorded; an unspent one does
// not, so the same report is judged again. T is the task of r's scope, the engine's completionScope:
// on an issue with no plan rows its one task, whatever r names; else the task r.Task names; for an r
// that names none, the task of r.Claim's run of the highest entry; where r.Claim is "", the first
// running task whose step is r.Role's; else the first held task (held for its children too) whose
// step is r.Role's, and else, where OwnClaim, the first task whose line holds the merge.
// Otherwise r's scope is no task.
//
// Where a task stands: phase(T) is admitted at place 0, the phase of its place while it runs or
// waits for attestation, awaiting_children while the wait holds it, held while held (for its
// children or another cause), verifying, or done. stoodAt(T) is the phase of its place while held
// for its children, and phase(T) otherwise, so no role works where a task held for another cause
// stands. runsAt(p, role) says some running task stands at p with role on its place.
// rolePlace(T, role) is T's place where role works it, else the first place
// of T whose role is role, else 0. stepOfRole(T, role) is the first step place of T whose role is
// role, else 0. row is role's row at rolePlace(T, role), the zero row where none is kept, and entry
// the run there of role with the highest Entry, the zero run where none is; where rolePlace(T, role)
// is 0, T giving role no place, entry is role's run of its highest entry on the issue, of the later
// task and then the later place where entries are equal, and row is role's row at entry's task and
// place, the step that run ran.
//
// Before every rule below, r.ReturnTo below 0 is refused 400 INVALID_RETURN_TO with the words of
// intake.InvalidReturnTo, unspent, the state as it was: no step has a place below 1, and the route
// refuses such a report before the fact. r.ReturnTo 0 names no step: a fail returns to the first
// step before it that implements (To return, below).
//
//  1. Applied holds r.Key: with r.Body, no effect; with another body, refuse 409
//     HANDOFF_RETRY_CHANGED, the state as it was.
//  2. r.Write is "key_reused": refuse 409 HANDOFF_RETRY_CHANGED; "failed": refuse 502
//     DISPATCH_WRITE_FAILED. Both unspent.
//  3. r.Serving is 0, the claim serves no run, and r.Task names a task, T in this rule: where r.Role
//     is the merger, newest is the receipt of r.Claim at r.Commit of the highest Generation, then the
//     highest Entry, and another role's is none. Where newest is of s.Generation and T stands at
//     verifying, r repeats the merger's completion taken then: no effect, and Recorded says so.
//     Where newest is of a generation above 0 and below s.Generation, refuse 409 HANDOFF_NO_RUN,
//     naming both generations. Otherwise refuse 409 HANDOFF_NO_RUN, naming r.ClaimHolds,
//     s.Generation and phase(T). Each unspent. r.Serving above 0, and it or r.Generation is not
//     s.Generation: refuse 409 HANDOFF_STALE_GENERATION, naming Serving where it differs and
//     Generation otherwise; spent.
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
//     or is not PullRequest.Head: owe_entry of entry to r.Claim, at every such refusal as the engine
//     re-sends it, with its open unless Owed already holds that claim, task, place and entry; then
//     refuse 409 HANDOFF_STALE_ENTRY; unspent.
//     Otherwise the report goes on.
//  9. reported is the phase of r's run: the first run, in Runs' order, of r.Claim and r.Role at
//     r.Entry where r.Entry is above 0, else the first run of r.Claim of the highest entry; the
//     phase its start recorded, else the phase of its place on its task's line; phase(T) where
//     r.Claim is "", no run is found, or it records no phase and its place is off the line. current
//     says reported is phase(T), and at step, runsAt(step, r.Role).
//  10. Not current: the report left its phase where (stoodAt(T) is at') the merger reports at
//     verifying while MergerOwed, or else at' is not admitted, some role works at' (a running
//     task's step there, or a step held for its children there) and r.Role is none of them; and in
//     both cases r ran unreported: r.Claim named, row not completed, entry given and not
//     BeforeWait. Otherwise refuse 409 HANDOFF_NOT_CURRENT_PHASE; spent. So a late report of a run
//     whose fail moved its task is a retry (rule 1) or refused here: no fail leaves its task where
//     it stands.
//  11. Lingers: refuse 409 TREE_LINGERING; spent.
//  12. No rule: no task stops, and every fail has a place to return to (To return), so no report
//     meets a stopped step.
//  13. r.ReturnTo above 0, judged from site, T's place where current and stepOfRole(T, r.Role)
//     otherwise: T is the one task of an issue with no plan rows, which has no step to name, site 0,
//     ReturnTo past T's last step, or ReturnTo not before site: refuse 409 RETURN_REFUSED; spent.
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
//     b. r is a late review where it is the first report of the reviewer's run whose request for
//     changes already returned T's inputs: current, Attests, T implements nothing, entry is the
//     reviewer's run of T's place, given, a step place, T waits for attestation, row is of that
//     place, not completed, and its Decision is changes_requested at the Head r.Commit, which is
//     named.
//     c. The inputs r attests, where current, Attests and T is at a step place; otherwise none, and
//     r.FailedTasks named refuses 409 FAILED_TASKS_UNEXPECTED. fails says r fails them: its Verdict
//     is fail, or r.Role is the reviewer and it named failed tasks or its row requested changes.
//     failed is r.FailedTasks, each a distinct input, and the one input of a failure that names
//     none. Refusals, each 409 and unspent, in this order: FAILED_TASKS_UNEXPECTED (failed tasks
//     named where the step attests none), FAILED_TASKS_NEED_FAILURE (a pass names failed tasks),
//     FAILED_TASK_INVALID (a failed task is no distinct input), FAILED_TASKS_REQUIRED (a failure of
//     several inputs names none) and FAILED_TASKS_NEED_REJECTION (an approval whose report fails an
//     input: failed holds, whether r.FailedTasks named it or a fail verdict implied it);
//     then nothing is attested, and nothing more refused, where the step reads no input and does
//     not implement, or where r is a late review; else ATTESTATION_WAITING (T's step waits),
//     ATTESTATION_INPUT_RUNNING (an input has not passed at a recorded head),
//     ATTESTATION_STALE_READ (r.Read is of another task, place, entry, attempt, head or inputs) and
//     ATTESTATION_OLD_HEAD (r.Commit is not an input's head, is not T's join holding it, and no read
//     proves it). Else the evidence is one attestation of each input at r's entry and T's join
//     attempt, from the input's passed head to r.Commit: fail where failed names it, read where
//     r.Role is the reviewer and does not fail, else pass.
//  15. reported ends with a handoff record its writer is r.Role: no r.Body, refuse 400
//     HANDOFF_REPORT_REQUIRED; otherwise r.Body, refuse 400 HANDOFF_REPORT_UNEXPECTED. Unspent.
//  16. r ends the retro (current at retro) with no Rating while MustRate: refuse 400
//     PLAN_RATING_REQUIRED; any other with a Rating: refuse 400 PLAN_RATING_UNEXPECTED. Unspent.
//  17. Taken: before row is written, found is the review round of T as r found it, and row's
//     history credits a head it holds from before the history (Reviews, below). Applied gains
//     (r.Key, r.Body); row takes r's Claim, Commit, Verdict, Summary, Record, Version, Body, Session
//     and FailedTasks, Completed t, and the Rating and Reason where r ends the retro; MovedAt is t;
//     and the wait of a task still owed for entry, the run r reports on, closes as advanced. Where
//     current and Attests, the evidence rule 14c read is kept, each attestation replacing the
//     step's own of no later attempt or entry, and where r.Read read a head, T's JoinedHead is
//     r.Commit and its JoinedInputs the read's inputs, T's own left out. Not current, the merger's
//     report at verifying while MergerOwed clears MergerOwed, Receipts gains (r.Claim, r.Commit,
//     s.Generation, entry's Entry), and judge_close follows; a report of a run a move already ended
//     writes that run's step record (report_step: entry's Task and Place, Role, row's Claim, entry's
//     Entry, row's Record) where row names a Record; nothing moves. A late review (14b) sends the
//     review's report to the worker of the last implementing step of each input its evidence of r's
//     entry failed (late_review), then writes the reviewer's run's step record (report_step, as a
//     report of an ended run's) where row names a Record; nothing moves. Otherwise, current, by
//     phase(T):
//     planning and retro move on, the retro's Rating written (rate_retro) where r rates the plan;
//     implementing moves on where PullRequest lets an implementation move (open, or merged other
//     than into another issue's branch), but where GitHubUnread and it is open at another head than
//     r.Commit, T is held: notice (pull-request-missing) to Owner, and a pull request event moves it
//     on;
//     testing and step move on at pass and return at fail, a fail at step, of a step of the type
//     review of a task of the plan, not the architect's, counting a review round;
//     reviewing settles the round (below);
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
//     Last, whatever r moved, the attestations settle (below).
//
// To move on: on an attesting plan the pass is first recorded (below), and a pass the merge's gate
// holds moves and tells nothing. Past the last place T is done, or passed where Attests and
// T's line holds no merge, since only the merge's gate attests the task that merges; otherwise T
// stands at the next place, which is entered. Either way, notice (phase-finished) tells Owner that
// T's step it left finished: its role, the phase T stood in, and row's Summary and Verdict. The
// move sets T's count of runs again (Reruns) to 0, whether it moves to its next place, is done, or
// waits for attestation.
// To start a fresh agent, where the step ran again, RerunFreshAfter (H) is above 0 and T's count
// of runs again reaches H: the start the return makes (owe_task, await_agent or await_children,
// the last of T's starts the entry added) is Fresh, and with it the start an agent wait or the
// wait on open children stores for T, so the start the runner later makes from either is fresh
// too; and notice (rerun-fresh) tells Owner that the step ran again that many times in a row, so
// it starts a fresh agent, naming T, its place and the step's role. Where the owner works the
// step, that notice is of kind rerun-controller, addressed to no one, with the same words, and
// the runner routes it to the project's controller. Where the count reaches twice H on a step the
// owner does not work, the start is not fresh and notice (rerun-controller, addressed to no one)
// tells that the step ran again that many times in a row and still fails; where the owner works
// the step, twice H tells no one. The rerun notice is the last effect before the run's end_step.
// To record a pass, where Attests and T is at a step place that does not wait for attestation and
// is T's last implementing place or its last step: the head is the row's Commit, or the approved
// head where the step reviews and its row approved, or else, where that leaves none, the head of
// T's own pull request; it becomes T's JoinedHead, and its PassedHead where that place implements
// or T implements nothing. Where T's line merges and the place is its last step, the merge's gate
// is read: where it is shut T waits for attestation and the move stops there. A task that moves
// on leaves its step's Wait behind.
// The merge's gate opens where each task of the issue but T is done, T's own head is current (its
// pull request stands at its JoinedHead and a read or its merge proves that head), its needs are
// done, its join is current, every attester of T and of each input they co-read covered its inputs,
// and T's join holds the head at which each input was attested by an attester that does not read T;
// before it is read, each task whose attestation is complete is made done, and the ancestry read
// T's attestation waits for is asked (read_attestations), once in a step.
// To return: a failure of an attesting step of a task that implements nothing, where no return can
// take its work back, records a defect instead (below). Where Attests, T implements nothing and its
// step attests inputs, the work goes back to the inputs instead (below). Otherwise to place
// ReturnTo, a return that does not count; else to the first step place before T's whose step
// Implements, a return that counts a review round where T's own step Implements (a failed fix);
// else, where no such step stands before it, to T's place itself: the step runs again, which
// counts a review round. A failed fix, or a failed first step, with no step of the type
// implementation before it so runs again. T
// stands at the place, Pass rises by one, its count of runs again (Reruns) rises by one where the
// place is the one it left and is 0 where it is another, the place is entered moved back with the
// move's reason, a return that counts a review round counts it (below), the run again at the limit
// starts a fresh agent (To start a fresh agent, above), and notice (phase-finished) tells Owner as
// a move on does. So every fail has a place to return to, and no task stops.
// To record a defect: T implements nothing, its step attests (Attests), and either its run attests
// no input and r names no step to return to, or each input its failure failed (its evidence of the
// step's entry and T's join attempt) is on main (done, with its own merge). record_defect names T,
// T's place and the defect's words (the step, its role and the failure's Summary, and the inputs it
// failed, each done and merged on its own); then T moves on as a pass would (To move on), with no
// wait for attestation, and its run ends failed, returning nowhere. record_defect opens, closes and
// moots nothing. A step that does not attest records no defect: it runs again.
// To return the inputs: T waits for attestation, and for each input its evidence of the step's
// entry failed, the tasks that need that input are told its failed head (tell, marked in Told under
// "attestation-input-told" so it is told once), and an input that stands passed, or is done with no
// merge of its own (its work reaches main only through the tasks that read it), and has a step that
// implements is moved to its last implementing place, running, its Pass raised, a review round
// counted on it where the return counts one or it was done (To count a review round, ended at the
// place it left, read on its own pull request), and that place entered moved back, with no
// phase-finished notice and its owe_task carrying why it failed. An input on main stays as it is. A
// failure that failed no input returns nothing.
// A move on, a return and a recorded defect each end the run of the step T left; so do a pass the
// merge's gate holds and a return of the inputs, where T did not already wait for attestation (the
// engine's waitAttestation). end_step names the run (Task, Place, Role, row's Claim, entry's Entry,
// row's Record) with Result passed for a move on and a held pass, failed otherwise, ReturnedTo the
// place a return goes to (0 for a recorded defect and a return of the inputs), and Commit row's
// Commit, or the Head of row's review Decision where T left reviewing on a decision.
// A step or retro place, not the owner's and not the merge, of a task of a plan waits for its own
// agent instead of being entered where another task runs under either the same logical agent or the
// same claim agent, or already waits for one; it never waits for another agent of the issue, and a
// retro's agent is the implementer (R13), who does one step at a time.
// Its old completion is cleared, T's Wait becomes "agent",
// await_agent keeps the start and opens its bounded start obligation, and the move's phase-finished
// notice follows; no entry rises and no task is owed until the agent is free.
// To enter a place, where the move holds no start there: its role's row there loses its completion
// (Commit, Verdict, Summary, Record, Version, Report, Session, Completed, FailedTasks, Decision,
// Rating, Reason) and keeps its Claim, ReviewedHead and Reviews; where the issue's key is an issue
// key and the role keeps a history of each agent's reviews (not keepsOneCommit: Legion's roles and
// the plan's), a head from before the history is credited, and for a task of the plan the row names
// the head of the newest review the place's claim read on the task, at any place of its role
// (Reviews gains it at this place), "" where the row holds only other claims' history; a place with
// no row gains one only where that names a head or a history. Its role's entry rises to one above
// the highest that role holds on any run of the issue or in Entries; a run of the place's role and
// claim at that entry, given, is kept (its claim OwnArchitect at the retro of a task whose owner does
// it); a reviewer's start drops every linked pull request's decision; every task still owed for that
// place and role is mooted as entry superseded; owe_task owes the step's task, carrying the report
// row now holds and the move's reason, with its open, and Owed keeps it; the move's phase-finished
// notice follows; and at its retro, T's RetroHeldTold empties, since a new run of the retro begins. An
// accepting place is the owner's acceptance: it keeps a run of its role and claim with no entry,
// not given, touches no row, raises no entry and owes no task; the phase-finished notice of the move
// hands the architect the acceptance. A merging place takes a merge already made where PullRequest
// merged as the issue's own (not MergedIntoIssueBase) and CloseHeld is false (the engine's
// mergeClosesAtMove; where CloseHeld, the merger is owed as at any place, and after the move's
// phase-finished notice tell_close_holds has the runner tell the owner what holds the close, as the
// engine's closeMerged does through tellHolds): its role's row there loses its completion; no
// entry rises and no task is owed; every task still owed for that
// place and role is mooted as entry superseded; T stands verifying at its merge; MergerOwed is
// whether a run of the merger given its task stands there, the highest entry (the engine's
// mergedEntry); the move's phase-finished notice follows; and take_merge asks the runner to take the
// merge. Where PullRequest merged into another issue's branch (MergedIntoIssueBase), a merging place
// starts no merger and takes nothing (the engine's startStandingStep): the row loses its completion,
// a task still owed there is mooted, T stands running at its merge with no entry raised and no task
// owed, and the move's phase-finished notice follows.
// A move holds the start of the place it reaches, entering nothing, in two cases, where from is the
// phase T stood at:
//   - The place is T's retro, or its merge on the line of the retro beside the merge, which holds
//     no retro place (the engine's retroHeld at Walk.afterSteps), and one of the three holds on the
//     issue's acceptance holds it, the first in this order: Beneath (SIGNOFF_CHILD_IN_WORKFLOW),
//     Resting (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), OpenChildren (SIGNOFF_CHILD_OPEN). T is
//     held_for_children there; notice (phase-finished) tells Owner; and where RetroHeldTold lacks
//     the hold's code, it gains it and notice (retro-held) tells Owner, naming what the hold holds
//     T before: its retro, or its merge and its retro. A sign-off is refused while a hold holds,
//     which exempts a task whose last step is the owner's acceptance; no report moves a task out of
//     that step.
//   - from and the place's phase are each one of planning, implementing, testing, reviewing, step
//     and accepting, PullRequest has not merged as the issue's own (merged, not
//     MergedIntoIssueBase), ChildrenWait holds no start, Tasks holds one task, and OpenChildren is
//     not empty. T is awaiting_children there; ChildrenWait is T's, the place's phase, the reason
//     (the review's approval or request for changes from reviewing, else the left role's completion
//     of from, and the open children), t and the children's keys; ChildrenWaitedAt is t, and every
//     run is BeforeWait; await_children names the start, and notice (awaiting-children) tells Owner
//     in place of the move's phase-finished.
//
// To settle the attestations, where Attests and the tree does not linger: each task whose
// attestation is complete is made done; then each task whose join is ready (each input it joins
// passed at a recorded head) is settled, where a step's work stands once its row completed, or on a
// reviewer's own approval. One that implements nothing goes back to its first attesting place,
// running, its Pass and JoinAttempt raised, its count of runs again kept where that place is the
// one it stands at and 0 where it moves, its owed tasks mooted as entry superseded, and its join
// asked (join), where its join is no longer current and it is passed or runs with no wait and an
// unblocked join, or where it waits for attestation at a step whose work stands and that work failed
// or requested changes or its join is no longer current. Any other task that waits for attestation
// at a step whose work stands moves on, carrying its row's report, at reviewing only on an approval
// of its pull request's head.
//
// A PullRequest event p at time t changes nothing where p is not Own. Otherwise PullRequest becomes
// p's, the write its handler made, and T, the task p.Task names, is judged where it stands in
// implementing and row, the implementer's row at rolePlace(T, implementer), holds a completion (a
// Commit or a Record): at p's Head equal to row's Commit, T moves on as a report's move does,
// carrying row's report under the implement word, telling Owner phase-finished and ending row's run,
// where the tree does not linger and PullRequest lets an implementation move, and MovedAt is t; at
// another head, where p.Tells and PullRequest is open, notice (pull-request-missing) to Owner.
// Anything else changes nothing more.
//
// A HeadFailed event h at time t changes nothing where h.Task is no task of the state, Lingers, h's
// Head is "" or is not T's PullHead (the failure is stale: T's own pull request has moved since), or
// T neither runs nor is passed, or stands at no place of its line. Where h's Head is the Head of
// T's LastReturn, the failure is a settlement repeated at the head T already returned for: it makes
// no second return, so nothing moves, no round is counted, no task is mooted and no run ends. The
// checks of h.Failing that LastReturn.Failing does not hold (newly) join it, the union in order;
// where none is new, nothing changes at all. The newly failing checks reach the work: T where it
// implements, else each implementation input of T that runs. Where a start of that work is still
// owed or held on an agent wait, nothing more is emitted, since the runner delivers that start
// naming LastReturn.Failing; otherwise tell tells the claim of the step it stands at, and its role
// and task, that more checks fail at h's head, naming the newly failing ones, and the fix under way
// is not restarted. Otherwise each task Owed still holds for T is mooted as entry superseded, and:
//   - Where T implements, it goes back as a failed step that names no step does (To return): to the
//     first step place before T's whose step Implements, else T's own place. T runs there, Pass rises
//     by one, a review round is counted (To count a review round, ended at the place T left, read on
//     T's own pull request), its count of runs again rises by one where it goes back to the place
//     it stands at and is 0 where it goes back to another, so a return to its own place at the
//     limit starts a fresh agent and tells as any run again does (To start a fresh agent),
//     PassedHead and Wait are cleared, LastReturn becomes h's Head and
//     Failing, and the place is entered moved back, its reason the failure's words ("a CI check
//     failed at head <Head> of task <T> of <issue>", or "the merge of task <T> of <issue> failed at
//     head <Head>", then "; failing: <Failing>" and "; cancelled: <Cancelled>", each where that list
//     holds a check), with no phase-finished notice.
//   - Where T implements nothing and each task it reads (its implementation inputs, through each
//     need that implements nothing) is on main (done, with its own merge), record_defect names T,
//     T's place and the failure's words, then that the work of each task T reads is on main, so no
//     return takes it back, unless OpenDefects already holds that defect, which records nothing new;
//     T is cancelled, its Wait, PassedHead, JoinedHead and JoinedInputs cleared; and cancel_task
//     carries the same Defect. No start of any task is owed.
//   - Otherwise T is passed, its Wait, JoinedHead and JoinedInputs cleared and its LastReturn h's
//     Head and Failing, so the settle joins it again once its inputs passed and reruns it from its
//     first attesting place (To settle the attestations). Each implementation input of T that is
//     passed, or done with no merge of its own, and has a step that implements returns as an input a
//     failure failed returns (To return the inputs), a review round counted on it, its owed task
//     carrying Failed (T, T's place, the input and its PassedHead) and the failure's words as its
//     reason. An input on main stays as it is.
//
// In each of the three, each run of OpenRuns of T, of any entry and generation, ends: end_step names
// the run (its Task, Place, Role, Claim, Entry and Generation) with Result failed and ReturnedTo the
// place T returns to for the run at T's place, 0 for every other run and where T implements nothing,
// and those runs leave OpenRuns. A return to T's own place raises a new entry there, which no
// end_step of this event names.
//
// A Settle at time t settles the issue's own objects, in this order:
//
//   - The attestations settle (To settle the attestations, above).
//   - Each run of OpenRuns that is over ends, in OpenRuns' order. A run is over where it is of
//     another generation than Generation, where its Task is no task of the state, where that task
//     stands in no step at its Place, or, where it stands in that step, while Lingers, unless that
//     step is the task's merge and MergeCannotLand is false; and never where RetroOpen. A task
//     stands in a step at At where it is running, or held for a cause other than its children, its
//     Wait is "" and At is a place of its line. A run a move of the same step already
//     ended (an end_step of its Task and Place) is not ended again. For every other run that is
//     over, each task Owed still holds for it (its Task, Role and Entry, where Entry is above 0) is
//     mooted as run end, then end_step names the run (its Task, Place, Role, Claim, Entry and
//     Generation) with Result stopped. Every run that is over leaves OpenRuns. The end of the runs
//     of the tree's other members at its linger stays the engine's.
//   - Where OutOfWorkflow, Lingers and TreeWaits are false, each task held_for_children at its
//     retro, or at its merge on the line of the retro beside the merge, is released. Where one of
//     the three holds on the acceptance still holds it, the first in their order, that hold is told
//     as a move tells it, with no phase-finished notice before it. Where none holds it, the task
//     runs again where it stands, MovedAt is t, and its place is entered as a move enters it, not
//     moved back, with no reason and no notice of the move, carrying the report of its last step:
//     that step's row's Version, Role, Session, Commit as Head, Verdict, Summary and Report as
//     Body, under its phase's handoff word where the step's role writes that record.
//   - Where Lingers is false, each running task whose Wait is join, JoinUnqueued and not
//     AgentHeldByChildren is joined again (join, Carried) at its JoinAttempt, with the Role, Place
//     and Phase of its step at At, and JoinUnqueued becomes false.
//
// A settle reads no other issue: what the engine's settle of a fact decides of the tree's other
// members (the end of their runs at a linger, their joins, and the release of a held parent above
// the issue) stays the engine's.
//
// A SettleStart at time t ends, as a Settle's second pass does, each run of OpenRuns that is over,
// where, before every other clause, a run of Starting's Task at Starting's Place, whatever its
// Generation and whether or not RetroOpen, is over (the engine's runOver of a place starting
// again). It runs no other pass of a Settle: no attestation settle, no release and no join.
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
// Settled by the reviewer's completion: rejected returns the work (To return, naming no ReturnTo)
// with the round's reason, as a return that counts a review round, and approved moves on, each
// only where what the round attests lets it (below), else nothing moves; stuck on a merge state,
// unless the decision it is stuck on (the row's, or the linked pull request's) was told the same
// finding at that head, role_message to the reviewer's claim where the issue's key is an issue
// key, the decision marked told (ToldHead, ToldState, Told gains the finding), and notice
// (review-stuck) to Owner; stuck otherwise, nothing where the round is undecided on a pull request
// whose stuck notice the row's Deferred defers (that pull request, open at that head, and the row's
// Record and Version), where the row completed with no decision at a conflicting head whose merge
// forward is owed, or where found was stuck the same way at the same head; a Deferred of anything
// else is dropped first, with the decision where it held no State and no Refused; else notice
// (review-stuck) to Owner, with the reviewer's role topic where the issue's key is an issue key.
// Open moves nothing.
//
// To count a review round of T, ended at place p: Rounds rises; with an open, unwithdrawn merge
// forward of the head of T's own pull request (PullRequest; for an input a return of the inputs
// counts it on, its PullState, PullHead and PullMergeForward) ConflictRounds rises and nothing is
// told. Else, with counted = Rounds - ConflictRounds, at or above RoundCap: where CapTold is not
// RoundCap, CapTold becomes RoundCap and the cap's message is posted on the issue, naming the agents
// it prompts; notice (pr-blocked, p) to Owner at every such round; and where CapTold changed, tell
// of the cap's prompt to each agent of T's steps of the type planning, implementation, testing or
// review the owner does not work, by the claim of the step's run of the highest entry, else its
// step's, one agent per claim.
//
// What the round attests, where the step at T's place attests work (attestedInputs, rule 14): an
// approval moves on only once it attests each input — the approval names a head, T waits for
// nothing, no evidence of this entry and join attempt failed the input, and the input is passed at
// a head the approval read (the head itself, the head T's join took for it, or a read of this entry
// and attempt recorded at that pair) — and each input it reads is recorded passed, attested by the
// row's handoff record. A request for changes returns the work only once it names what failed:
// evidence of this entry and attempt, read at the decision's head and of the input's passed head;
// or, where the step attests one input alone and the decision's head is that input's work, that
// input is recorded failed. Else nothing returns: a completion that fails several inputs and names
// none is refused before the round (rule 14c), so the engine's ask that the reviewer name them,
// which only its review event sends, is no rule of this step. A task that implements its own work
// returns as any other.
//
// The round emits no close and no moot of its own: the ones a settled round leads to are the moves'
// (enter), each naming the episode of an owe effect the core emitted before and still holds in Owed.
//
// # Words
//
// Each refusal's and notice's words are composed in words.go, words_attest.go, words_held.go,
// words_review.go, words_tree.go and merger.go from the values the rule read. Where the completion
// route answers the same refusal before the fact, its words are the route's.
//
// # What this step leaves to others
//
// The end of a deferred technical read (the merge-state read that decides it, or the entry sweep at
// its deadline), the return of a parent out of its wait on its children, the release of a parent
// held before its retro at the admission pass, what the engine's settle of a fact decides of the
// tree's other issues (the end of their runs at a linger, their joins and the release of the held
// parents above the issue), and the judge of a merged issue's close, which judge_close asks for,
// are not decided here.
package workflow
