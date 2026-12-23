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
//     that only its round's approval makes a pass, or "", a testing step's report on a serial record
//     whose testing decision has not decided it) and its Report, the handoff record.
//   - Told, by (Kind, Key): each message the core sends once already sent, from
//     processed_events (record.Store.MarkProcessed) under the source the Kind names: an input's head
//     told to the tasks that need it, a rejection that returns nothing told to the reviewer, and,
//     of the testing decision, a fail of work on main and a wait's bound told to the owner.
//   - OutOfWorkflow: the issue is out of the workflow, record.InWorkflow false: its Dispatch status
//     (issues.status) is one record.OutOfWorkflow names, or its phase is done.
//   - PullRequest: the pull request the record holds for the task the event names (workflow's
//     scopePullRequestRow, a pull_requests row): State "" (none), "open", "merged" or "closed"; its
//     Head, Repo, Number and Branch, and the Task whose pull request it is; MergedIntoIssueBase,
//     whether it merged into another issue's branch or a join branch (merged_into_issue_base),
//     which is no merge of the issue; WorkingCopy, the working copy a jj command of a remedy names
//     for Branch (workflow's Engine.WorkingCopyArg of the issue and Branch); and MergeForward, the
//     record's ask that a role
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
//     for one), "verifying" or "done"; Pass, the count of its
//     returns; and, from plan_tasks, what attestation reads: Needs, the tasks it needs; PassedHead,
//     the head of its last own pass; JoinedHead and JoinedInputs (joined_head and joined_inputs,
//     each key of that map with its head), the join its work stands on and the heads a read proved
//     it holds; JoinAttempt, the join it waits for; Wait, what its step waits for ("" nothing,
//     "join", "agent" or "attestation"), or, for a passed task or a running one that waited for
//     its attestation, "verifying": the verifying of another task holds its rejoin or its return;
//     JoinBlocked, its join conflicts or is unmerged;
//     JoinUnqueued, for a running task whose step waits for its join, that no task_branch row of
//     the issue's generation makes the join of JoinAttempt (record.Store.TaskBranchQueued), as a
//     re-admission leaves the join wait it carries from a generation the issue left;
//     PullState, PullHead and PullMergeForward, the pull request of its own branch and the record's
//     merge-forward ask on it (as PullRequest.MergeForward); PullMergedIntoIssueBase, that the
//     pull request merged into another issue's branch or a join branch, which is no merge of the
//     task's work (record.PullRequest.MergedIntoIssueBase, which the engine decides when it records
//     the merge);
//     and PassedHeadOnMain, that its last passed head is an ancestor of the head of the issue's base
//     branch, the fact the loader reads with each task. Its work is on main (onMain) by either of
//     two ways: its own pull request merged to main (PullState merged, not PullMergedIntoIssueBase),
//     or a person merged that work outside Legion's merge (PassedHeadOnMain). Every rule of merged
//     work below reads that one fact; the move that takes a merge (take_merge) reads the own pull
//     request alone, since it takes that pull request's merge. PullRepo and PullNumber name that
//     pull request (record.PullRequest.Repo and Number), which take_merge and tell_close_holds name.
//     Forward is Dispatch's answer, of that pull request's newest forward-merge observation, to
//     whether only merges of main lead From one head To another (record.PullRequest.ForwardRead,
//     the conflict worker's base_merges_only): Carries where they do, whatever each changes; From ""
//     where no answer read the pair.
//     A LineStep is the phase it runs as, its Role, the Claim its start runs under, Implements,
//     whether its plan step's recorded type is implementation, the type a return reads
//     (Walk.returnTarget reads the plan's steps, not a run's), and Attests, whether its step attests
//     its task's inputs (record.AttestingStep:
//     a testing or review step that is neither the acceptance nor an owner's); Agent and ClaimAgent,
//     the plan's logical agent and the agent of the claim that runs it (record.PlaceAgents). The
//     core reads a stored step as written; the engine refuses to start a step that needs a model
//     the deployment no longer lists. AgentHeldByChildren says the issue's children wait holds the
//     task's current start (record.StartHeldByChildren). ReadCompared, where
//     ReadComparedKnown, is the inputs the read of the task's own head compared, in key order: the
//     loader sets them where the record names them under that read's digest (record.ReadCompared:
//     read:<task>.compared beside read:<task>, or, for a digest-only read, the inputs its answer
//     found, where their digest is the read's), else where that digest is of the inputs the read
//     compares at load (record.ReadInputsDigest of record.StoredPlan.ReadInputs), and to none, not
//     known, otherwise. Steps stand first on a line;
//     the retro and the merge, where a line holds them, stand
//     after its last step. A place whose phase is neither retro nor merging is a step place. A step
//     place and a retro place each wait for their own agent while it is busy, never for another
//     agent of the issue (the agent wait, below). An
//     issue with no plan rows is one task, ID "", whose line is the default steps.
//   - Runs, by (Task, Place, Role, Entry): each start of a step: its Claim, the Entry it raised, one
//     above the highest entry its role held on the issue, or 0 where it raised none,
//     whether the move that raised it moved the task back (MovedBack), whether the entry's task was
//     written on it (Given), Phase, the phase its start recorded (record.Run.Phase), which a later
//     version of the plan does not change, and ReviewType, whether the step record its start kept
//     names the type review (record.Run.Kept.Type). A place's current run is its run of the highest
//     Entry. An Entry-0 run stands only at the place its task stands, as that place's latest run, or
//     as the reported claim's own run, and never beside another run of its Task, Place and Role: of
//     two such runs the loader gives the later alone, by their start.
//   - Rows, by (Task, Place, Role): each role's phases row at one place: the Claim that completed it,
//     the Commit, Verdict and Summary it reported, the handoff Record and Version the daemon wrote,
//     the Report body and the Session the record was written under, Completed (the time it was
//     applied), FailedTasks, the reviewer's Decision of the round (a ReviewDecision, below), the
//     review history (below), and the retro's Rating with its Reason.
//   - Applied, by Key: each report key applied, with the report body it was applied with. Step
//     judges no report by it (the runner answers a spent key before the step); Spent reads it.
//   - Owed, by Effect: each task owed to a claim whose wait is open: the effect that owed it (also
//     its obligation's episode), the Claim, and the Task, Place, Role and Entry of the run it is for.
//   - AgentWaiters, by (Since, Task, Episode): the issue's agent waiters in the record's FIFO order
//     (StepWaitSince, task), each core-owned (Episode above 0: a wait row whose mark names no open
//     start obligation is none). Each names Generation, Task, Place, Role, Claim, planned Agent and
//     actual ClaimAgent, Since, whether children hold
//     its start, and for a core-owned waiter its Episode (the await_agent effect's id) and Start
//     (the Owe payload). The runner keeps a core-owned await_agent until its Close or Moot and loads
//     it even if the record has already cleared StepWait, so withdrawal cannot orphan the wait.
//   - RunningAgents, by Task, and RunningAgentsKnown: the current record's running-step snapshot,
//     including held steps, with each step's Place on its task's line (its own place, else the
//     task's), planned Agent, actual ClaimAgent and ChildrenHeld
//     (record.RunningSteps, record.StartHeldByChildren). Known distinguishes a read that found none
//     from a pure caller that did not supply this snapshot; the latter derives reservations from
//     Tasks. Each move updates this derived snapshot inside the step; the runner reloads it.
//   - LastEffect.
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
//
// What the review round reads beside these:
//
//   - PullRequest and each of Linked, from its pull_requests row (record.PullRequest): Draft, GitHub's
//     draft flag; Pushes, the pushes it holds (Before, SHA); MergeState, Mergeability and HeadChecks
//     as GitHub spells them; ReviewRequests, with ReviewRequestsRead false where the count is unread;
//     NullMergeableReads and NullMergeableSince; StateReadAt and EvidenceReadAt; ConflictRead, the
//     head of a first conflicting read waiting for its second; ConflictingHead; Checks, the line
//     naming each check run GitHub reported on the head (workflow's headChecks), "" for none; and,
//     for a linked pull request, Decision, the round's decision it holds of its own. Times are the
//     runner's milliseconds since the Unix epoch.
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
//     A root that names no step still rests, and its hold's words name it by its Phase alone.
//   - Of each task: State "held_for_children", held before its retro at its retro's place
//     (plan_tasks held with hold reason children, record.HoldForChildren), or "awaiting_children",
//     the owner of ChildrenWait at its start's place (record.Issue.WaitHolds); OwnersRetro, no step
//     of the task implements, so its owner does its retro (record.OwnersRetro of a stored walk's
//     steps); RetroHeldTold, the codes of the holds told its owner in its retro's latest run
//     (retro-held-told), sorted; and RetroHeldMovedBack, a move back out of merging entered its hold.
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
//     phase, after the close or beside the merge, is open (record.RunRetro.Open). The runner may
//     load it only for a Settle or a SettleStart: Step reads it nowhere else.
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
// What the testing decision reads beside these (The testing decision, below):
//
//   - LeavesCI: the engine's Config.TestingLeavesCI, which the daemon wires off: the decision
//     judges only the checks no CI job runs.
//   - Tested, by Task: for each task whose testing step's report waits on the check states, what the
//     record holds at the head that report tested: its Repo, spelled as Dispatch keys its states,
//     and Head; FenceReached, the record holds every check.state_changed event of the issue from
//     serial 1 through the report's serial (record.Store.StatesFenceReached); SetKnown and Checks,
//     whether a set of checks is held at the head, and that set in its order; and States, by Check,
//     each state held there: State yes, no or unknown, its Reason, CICase, the case of the CI job
//     that runs the check ("" for none), and Ended, whether that job is known to have ended there.
//     The loader computes FenceReached and Ended, so the step reads no table and no CI case word.
//   - Of each row: Serial, where SerialKnown, the check states serial of the test record of a step
//     of the type testing, 0 included; ReturnTo, the step that report named for a fail; and
//     TestedHead, the head the states are read at (rule 17).
//   - Of each task: PullSentAt, when the daemon sent the latest read of its own pull request that
//     GitHub answered at the head the record holds (record.PullRequest.SentRead), 0 for none.
//
// No field lives only in memory.
//
// # Events
//
//   - Report (NewReport): one completion call. Key, the report's key (intake idempotency); Claim and
//     Role of the caller; Task, the task the route named, and Place, the step of that task whose run
//     the completion reports (0 for no step's run): the run whose start raised the entry the claim
//     serves (record.Store.RunOfEntry), where it is of another task or step than the claim's open
//     or latest run, else that run; Generation, the issue's run the route read,
//     and Serving, the run the claim serves; Entry, the entry the claim serves (0 none); Commit,
//     Verdict, Summary; ReturnTo, the step a fail names to return to (0 none); FailedTasks; Body,
//     the report; Record and Version, the record written; Session, the claim's session it was
//     written under; GitHubUnread, the route could not read GitHub's pull request of an
//     implementer's completion; Rating and Reason, the plan's rating (0 none); OwnClaim, whether
//     Claim is the role's own claim of the issue
//     (claim.NewToken); ClaimHolds, where Serving is 0 (the claim serves no run), what the claim
//     holds, as the route reads it (api's heldTaskNotCurrent); and Read, the route's ancestry read
//     of the commit an attesting completion names (intake.AttestationRead: its Task, Position,
//     Entry, join Attempt, the Head it read and the Inputs it proved that head holds, by key), Head
//     "" no read; and Serial, where SerialKnown, the check states serial of the test record the
//     route wrote for the report, 0 included. The serial changes no refusal: every rule before rule
//     17 judges r as sent, its Verdict and FailedTasks too. It changes only what a taken report does.
//   - Delivered (NewDelivered): the task an owe effect owed was delivered; Effect names it.
//   - WorkPoint (NewWorkPoint): the composed step reached the work point of an obligation this core
//     opened; Point names its Kind, Subject and Episode.
//   - No event restarts the core: a runner that starts again tells it nothing (Rules of Step).
//   - Settle (NewSettle): a fact of the engine decided the issue, and the runner asks the core to
//     settle what that decision leaves of the issue's own runs, retro and joins.
//   - SettleStart (NewSettleStart): a start of a step is about to begin at Starting, the Task and
//     the Place on the line of the plan in force (0 for a place that line does not hold), and the
//     runner asks the core to end the issue's own runs that are over before it (the engine's
//     settleStart).
//   - AgentAvailable (NewAgentAvailable): after a run ends or a task changes, the runner loads the
//     current issue, running steps and ordered waiters and asks the core to reconcile and hand on
//     the agents. AgentGeneration is the fact's generation; a stale generation does nothing.
//   - AwaitAgent (NewAwaitAgent): the engine's door Start hands the core every start it makes that
//     the core did not owe, busy or free, AgentStart, an Owe: its Claim, Role, Task, Place and
//     Phase, MovedBack, the Report it carries, its Reason and the input it is Failed for (its Entry,
//     Resent and FromAgentWait are not read). The core decides; the engine writes no wait of its own.
//   - PullRequest (NewPullRequest): an opened, a reopen, a synchronize, a merge or a close of a pull
//     request of the task, wherever the task stands (workflow's pullRequestOpened,
//     pullRequestSynchronized, merged and closed: the core alone judges where it stands), applied
//     after that handler's write of the record. Task, the task whose branch it is on (workflow's
//     pullRequestScope); PullRequest, the row the record holds for the pull request
//     (workflowcore's Events.PullRequest), every field as State's; Tells, whether a pull request
//     open at another head than a held completion's commit is told: true for an opened or a reopen
//     other than the one the completion route applies for its own read
//     (intake.PullRequestOpened.ForCompletion), and for a synchronize that moved the head; false
//     for a merge and a close.
//   - Testing (NewTesting): something that can decide a tester's report that waits on the check
//     states happened, and Testing.Cause names it: "state", a check.state_changed event of the
//     issue, which the record holds before the event applies; "head-move", a synchronize or a
//     reopen that moved the head of a task's own pull request; "head-read", a GitHub read of a pull
//     request of the issue at the head the record holds; "head-unread", the end, at its bound, of a
//     read_tested_head with no read GitHub answered; or "wait-bound", the bound of a wait_bound.
//     The last two carry Testing.Wait, the wait the effect named.
//
// # Effects
//
// Each effect has an ID minted from the state. The answer to the caller, where there is one, is the
// last effect of a step.
//
//   - owe_task: the next task is owed to Owe.Claim: the Role, Task, Place and Phase of the step,
//     its new Entry and MovedBack, and the Report the task carries, from the row the report just
//     completed: Word, the handoff word of the reported phase where r.Role writes its record and ""
//     otherwise, and the row's Version, Role, Session, Commit as Head, Verdict, Summary, Report as
//     Body and Record; Reason, the move's reason the task names: a request for changes' Body; and,
//     owed for an input an attestation returned, Failed: the attesting Task and the Place of its
//     step, the Input and the Head it failed at, the review's head and body, and Checks, the
//     decision's words where the check states decided the failure (The testing decision).
//   - owe_entry: the task of the entry the reporting claim is behind, the run's own given task, is
//     owed to that claim again: Owe names the run (Role, Task, Place, Phase, Entry, MovedBack) and
//     carries no Report; Resent marks one Owed still holds, which opens no wait.
//   - notice: Notice tells To of Kind "pull-request-missing" or "review-stuck" why. A
//     review-stuck notice's Summary names the fact that wrote it (the reviewer's completion) and its
//     Topic the reviewer's role topic, "" for a round stuck on a merge state. Of Kind
//     "phase-finished", it tells that a move ended the step at Place of Task: the step's Role, the
//     Phase the task left, and the step's Summary and Verdict (the engine's move notice). Where a
//     move holds the start of the place it reaches, it tells To, with the Role and Phase each kind
//     names: "retro-held", the hold before the retro (the implementer, retro, Why), after the move's
//     phase-finished; or "awaiting-children", the wait on open children (the architect, the phase
//     left, the report's Summary and Verdict, Why), in place of the move's phase-finished. The
//     tester's phase-finished notice of the testing decision holds no Verdict: its Why is the
//     decision's words, Head the tested head, and a wait names WaitsFor, what it waits for, and
//     Waiting, the checks whose states it waits for, and a return or a fail on main names Failing,
//     each check that does not pass (Check, State, Reason, and MovedTo, the head the pull request
//     moved to). None opens an obligation.
//   - await_agent: Owe names the start a step's busy agent holds (Claim, Role, Task, Place, Phase,
//     MovedBack, Report, Reason and Failed, Entry 0), at a move's entry or at an AwaitAgent's
//     hand-off. AgentWait keeps its Generation, Since, logical Agent and actual ClaimAgent even if
//     the task row later disappears or clears its wait. The runner keeps the original start,
//     including its pull selection and readmission, and the core opens a bounded start obligation.
//     A later owe_task with FromAgentWait starts that same kept work, not a reconstruction of it.
//   - await_children: Owe names the start a wait on open children holds in place of owing it: Claim,
//     Role, Task, Place, Phase, MovedBack, Report and Reason, the move's own reason, which the held
//     task names, Entry 0, since no entry is raised; Notice.Why is what the held start was for, which
//     names the record's wait. The runner
//     writes the issue's wait (record.Issue.SetChildrenWait) from ChildrenWait, with the task that
//     start would give, composed from Owe as owe_task's is and undecorated, that start's pull request
//     and the fact's re-admission; the issue's status where its tasks then put it; the cancel of the
//     pod's backstops where the issue stands in awaiting_children; and the drop of the merge forward
//     on the task's pull requests, telling the role it was asked of where it was the open ask.
//   - post: Message.Body is posted on the issue (record.MessagePost).
//   - role_message: Message.Body is sent to the claim Message.To (record.RoleMessage).
//   - round: asks for the obligation of a review round that answered nothing, sending nothing at
//     once: Owe names the reviewer's Claim, Role reviewer, the Task, its Place, Phase reviewing and
//     the reviewer run's Entry; Message.Body is what the obligation's work point tells the reviewer
//     later. The composed route opens the obligation (kind round, subject issue/task/role/round,
//     episode the effect's id) and closes it on the next report of that task by that role it takes;
//     the architect is told at its deadline where nothing closed it.
//   - tell: Tell.Why is told, kept, to the claim Tell.Claim of an agent of Tell.Role on Tell.Task
//     (record.CapPrompt): to the worker of a step of another task than the report's, the head at
//     which an input of its work passed or failed its attestation.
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
//     TaskWithdrawn, NoLongerWanted and RunEnd.
//   - read_merge_state: Read names the pull request (Repo, Number) whose merge state the runner asks
//     GitHub for once the step commits (the engine's Config.ReadMergeState): the read a deferred
//     technical review waits for.
//   - late_review: Late carries a report, its Record among it, to the worker of the input's last
//     implementation step. ReworkHead is the input's passed head under rework, and ReworkPlace is
//     that step's place. Together they attach the report to the task text sent for that rework. A
//     late review of an input that is no longer reworking the head it read carries neither. Checks
//     is the decision's words where the check states decided the failure. The runner tells what
//     Late carries and reads no row: the same step's settle may join the task again and clear that
//     row.
//   - read_attestations: Inputs asks the ancestry read of a passed task's head, which its
//     attestation waits for: the Task, its join Attempt, and the Position and Entry of its step's
//     latest run.
//   - read_forward: Forward asks, of a Task's own open pull request, whether only merges of main
//     lead From the head of a pass of the task To the head the pull request holds (the engine's
//     ReadForward, a Carry read of record.ForwardMergeRead), which that pass waits for.
//   - join: Join asks the join of a task's needs at its new Attempt and holds its step's start
//     until the join is made: the Task, the Role, Place and Phase of its step, the phase From the
//     move left, moved back, and the Reason the start carries. A join a settle makes again is
//     Carried, at the task's own Attempt, and so is the rejoin of a task whose step never started,
//     at its new Attempt: the start the task's row keeps stands, and the join names no From,
//     MovedBack or Reason.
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
//   - tell_close_holds: Merge names T's own pull request (Repo, Number: its PullRepo and PullNumber),
//     merged to main, at a move into merging that owes the merger because CloseHeld: the runner tells
//     the owner each link of the set that holds the close and no notice named yet (the engine's
//     tellHolds), or nothing while this process's boot has not taken the links. It opens no wait.
//   - take_merge: the runner takes, at T's move into merging, the merge GitHub already made of
//     Merge, T's own pull request (Repo, Number: its PullRepo and PullNumber), as the issue's own:
//     the merge step's record written whole on Step (Task, Place, Role and Claim of the merge), and
//     what the engine's take of the
//     merge writes beside the move into verifying (its merge snapshot, the change it ends, the
//     stored wait, the merge forward cleared, the row that writes close-wait.md and the first read
//     of the checks). It opens no wait.
//   - read_tested_head: Wait names the tester's report a testing decision waits on (its Task, the
//     Entry of the tester's run, Completed, Record, Serial and Tested head) and the pull request a
//     read is asked of (Repo, Number): the runner reads that pull request once its bound passes with
//     no read answered, and applies Testing "head-unread" with Wait where none came. It opens no
//     wait.
//   - wait_bound: Wait names the tester's report a testing decision waits on, as read_tested_head's
//     does: the runner applies Testing "wait-bound" with Wait at its bound, StrandedReleaseWake after
//     the report. It opens no wait.
//
// Within one step the effects come in this order: closes; then a move's moots; then what it owes,
// each owe with its open; then the move's phase-finished notice (a held
// retro's before its retro-held notice,
// await_children with its awaiting-children notice in its place, and take_merge after it); then the
// round's tells (a round stuck on a merge state messages the reviewer, then tells the owner); then
// end_step; then rate_retro; then read_merge_state; then the answer to the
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
// else. A testing decision emits, where the move a report makes would, first the read_tested_head it
// owes; then, where it waits, its wait_bound and its notice, and where it moves the task, that move's
// effects. A Testing event emits each decision in task order, then, where a decision moved a task,
// the attestation settle's effects. A report whose key the runner spent never reaches Step: the
// runner answers it HANDOFF_ALREADY_RECORDED itself. A merger's repeat its receipt says was taken is
// refused 409 HANDOFF_ALREADY_RECORDED by Step (rule 3), unspent.
//
// # Rules of Step
//
// Delivered closes, as delivered, the wait of the owed task its Effect owed, and drops it; an
// Effect no owed task holds changes nothing. A runner that starts again tells the core nothing:
// no field lives only in memory, and the runner carries the effects it committed.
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
// does not. Duplicate events cannot start or withdraw an ended wait again. No event of the core
// withdraws waits on a lifecycle word (a run end, a backlog move, a project pause):
// AgentAvailable moots each wait that no longer stands, as above.
//
// AwaitAgent at time t takes AgentStart where its Task runs at its Place and the task's step there
// is its Role and Phase on its Claim (claimOf); otherwise it changes nothing. Where AgentWaiters
// holds a core-owned wait (Episode above 0) of that task, place and Generation that is still
// valid, nothing changes: a start found busy again opens no second wait, and its one start
// obligation stays open under its kind, subject and episode. Otherwise, where the step's agent is
// free (the busy rule of a move's entry, under the agent the start runs as: the line's names, but
// the ClaimAgent of the task's own occupant of RunningAgents at its place where one holds one), and
// Owed already holds a task of that task, place, role and claim, nothing changes: that owe is the
// live start; where it is free and none is owed, the start is owed at once as a freed agent's wait
// owes it (owe_task with FromAgentWait). Where the agent is busy, each task Owed still holds at that
// place and role is mooted as entry superseded, the task leaves RunningAgents, and the start waits
// for its agent as a move's busy entry waits (await_agent with its open, the task's Wait "agent",
// its earlier waits withdrawn), from the Since of a wait of no episode the engine kept for that
// task, place and Generation, which keeps its place in the queue and leaves, and from t where none
// is. The hand-on of a wait reads the waiting start's agent the same way.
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
// stands. runsAt(p, role) says some running task stands at p with role on its place and runs that
// step (runsStep): it does not wait for its agent (a held start raises no run while its agent is
// busy), and no start of it there is owed above the run of the highest entry Runs holds there (a
// refused start, whose run the record does not hold; a task with no run and nothing owed still runs
// its step). Rule 8 reads it.
// rolePlace(T, role) is T's place where role works it, else the first place
// of T whose role is role, else 0. stepOfRole(T, role) is the first step place of T whose role is
// role, else 0. place, where r is judged on T, is r.Place, the step the route resolved for r (the
// step of the run whose start raised the entry r's claim serves), where r.Task is T and that place
// is a step place of T whose role is r.Role: Runs holds each place's run of the highest entry alone,
// so a later run of that step can hide the run of r's entry, which the route still finds. Else it is
// the place of r's own run, the first run in Runs' order of r.Claim and r.Role at r.Entry where
// r.Claim is named and r.Entry is above 0, where that run is of T at another place whose role is
// r.Role: entries count per issue and role, so the entry a claim still serves can be its run of
// another step of T. Otherwise place is rolePlace(T, role).
// row is role's row at place, the zero row where none is kept, and entry the run there of role with
// the highest Entry, the zero run where none is; where place is 0, T giving role no place, entry is
// role's run of its highest entry on the issue, of the later task and then the later place where
// entries are equal, and row is role's row at entry's task and place, the step that run ran.
//
// Before every rule below, r.ReturnTo below 0 is refused 400 INVALID_RETURN_TO with the words of
// intake.InvalidReturnTo, unspent, the state as it was: no step has a place below 1, and the route
// refuses such a report before the fact. r.ReturnTo 0 names no step: a fail returns to the first
// step before it that implements (To return, below).
//
//  1. No rule: Step reads no applied key. The runner answers a report whose key it spent before
//     the step (corerun's Result.Repeat), and the loader keeps Applied empty (workflowcore's Load).
//  2. No rule: the route refuses a handoff record Dispatch did not take, or holds under the key
//     with another report, before the fact, so no fact carries one.
//  3. r.Serving is 0, the claim serves no run, and r.Task names a task, T in this rule: where r.Role
//     is the merger, newest is the receipt of r.Claim at r.Commit of the highest Generation, then the
//     highest Entry, and another role's is none. Where newest is of s.Generation and T stands at
//     verifying, r repeats the merger's completion taken then: refuse 409 HANDOFF_ALREADY_RECORDED.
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
//     claim of the step at place (OwnArchitect at the retro of a task whose owner does it), or none
//     at place 0. A worker that is not r.Claim, both named: refuse 409
//     HANDOFF_NOT_THE_STEPS_WORKER; unspent. An issue with no plan rows keeps one row of no step for
//     each role, so the engine holds none of its claims to a worker.
//     7a. Owed holds a start of T at place and r.Role whose Entry is above entry's:
//     entry's run is superseded by a start whose run the record does not hold (its model is
//     unlisted, so the start was refused): refuse 409 HANDOFF_RUN_SUPERSEDED, naming both entries; unspent.
//  8. r.Entry and entry's Entry are both above 0 and differ, at = phase(T):
//     a. not runsAt(at, r.Role): refuse 409 HANDOFF_NOT_CURRENT_PHASE; unspent.
//     b. r.Entry is above entry's: refuse 409 HANDOFF_STALE_ENTRY (an entry no task carried);
//     unspent.
//     c. at ends with no handoff record, or entry was raised by a move back, or r.Commit is ""
//     or is not PullRequest.Head: where entry's task runs at entry's place and waits for nothing,
//     owe_entry of entry to r.Claim with the phase of entry's place on entry's task, at every such
//     refusal as the engine re-sends it, with its open unless Owed already holds that claim, task,
//     place and entry; at a task in any wait, nothing is owed (the wait's release owes a fresh
//     entry); then refuse 409 HANDOFF_STALE_ENTRY; unspent.
//     Otherwise the report goes on.
//  9. reported is the phase of r's run: the first run, in Runs' order, of r.Claim and r.Role at
//     r.Entry where r.Entry is above 0, else the first run of r.Claim of the highest entry; the
//     phase its start recorded, else the phase of its place on its task's line; phase(T) where
//     r.Claim is "", no run is found, or it records no phase and its place is off the line. current
//     says place is rolePlace(T, role), so r is no report of a step T left, and reported is
//     phase(T). 9a: reported is phase(T) and r is not Placed (below): refuse 409
//     HANDOFF_NOT_CURRENT_STEP; unspent.
//  10. Not current: the report left its phase where (stoodAt(T) is at') the merger reports at
//     verifying while MergerOwed, or else at' is not admitted, some role works at' (a running
//     task's step there, or a step held for its children there) and r.Role is none of them; and in
//     both cases r ran unreported: r.Claim named, row not completed, entry given and not
//     BeforeWait. Otherwise refuse 409 HANDOFF_NOT_CURRENT_PHASE, its words naming the step at place
//     and T's place where place is not rolePlace(T, role); spent. So a late report of a run
//     whose fail moved its task is a retry the runner answers (rule 1) or refused here: no fail
//     leaves its task where it stands.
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
//     named. The report goes to the worker of each returned input's last implementation step
//     (rule 17). Where the input is still reworking the head the reviewer read, the report is
//     attached to that rework by its head.
//     c. Current, two refusals come first, each 409 and unspent: FAILED_INPUTS_ON_MAIN where T's work
//     is on main (onMain) and r would send T back (at testing or step a fail verdict; at reviewing a
//     row that requested changes), whether or not Attests and whatever inputs it names: no step
//     changes a task whose work is on main except to close it; and HANDOFF_NO_PULL_REQUEST where T
//     stands at implementing and its own pull request can change no more and does not hold
//     r.Commit: closed without merging, or merged, into any branch, at another Head; the words give
//     the reason and, for a merge, name the merged head and the route that works: after a merge into
//     another issue's branch, a pull request of the task's branch to its base; after a merge to main,
//     the implementer tells its architect, which stops the task with stop_task and gives a plan version
//     with a new task in its place; and the issue stays in implementing, as the completion
//     route refuses it before the fact. A completion with no pull request known yet is taken and
//     held (rule 17) until a pull request at the commit it reports moves T on.
//     Then the inputs r attests, where current, Attests and T is at a step place; otherwise none, and
//     r.FailedTasks named refuses 409 FAILED_TASKS_UNEXPECTED. fails says r fails them: its Verdict
//     is fail, or r.Role is the reviewer and it named failed tasks or its row requested changes.
//     failed is r.FailedTasks, each a distinct input, and the one input of a failure that names
//     none. Refusals, each 409 and unspent, in this order: FAILED_TASKS_UNEXPECTED (failed tasks
//     named where the step attests none), FAILED_TASKS_NEED_FAILURE (a pass names failed tasks),
//     FAILED_TASK_INVALID (a failed task is no distinct input), FAILED_TASKS_REQUIRED (a failure of
//     several inputs names none), FAILED_TASKS_NEED_REJECTION (an approval whose report fails an
//     input: failed holds, whether r.FailedTasks named it or a fail verdict implied it) and
//     FAILED_INPUTS_ON_MAIN (r is no late review, failed names at least one task and every task it
//     names is on main, a task that implements and is failed by its own tester or reviewer
//     included, so no return can take that work back and the failure is main's; a late review is
//     not refused);
//     then nothing is attested, and nothing more refused, where the step reads no input and does
//     not implement, or where r is a late review; else ATTESTATION_WAITING (T's step waits),
//     ATTESTATION_INPUT_RUNNING (an input has not passed at a recorded head, unless the report
//     fails and the input is running or held in rework at the head T's join recorded),
//     ATTESTATION_STALE_READ (r.Read is of another task, place or entry than entry's, the entry of
//     the run r is read against, which the route reads, or of another attempt, head or inputs; or
//     r.Entry, the entry r's claim serves, stands for no entry of entry: both are above 0, as rule
//     8 requires, r.Entry is not entry's Entry, and it is not one below it that no run of another
//     step raised, where the step r.Task and r.Place name, or else a run in Runs of r's Claim and
//     Role at that entry, is of another task or place than entry. A claim that serves no entry,
//     and a run whose start raised none, are compared with nothing, as rule 8 leaves them. Its
//     words name the first that differs, and the run of another step that holds the entry, then
//     what the worker does: where r is of the run of another step than entry's (that step or that
//     run), the turn ends, as HANDOFF_NOT_CURRENT_STEP's words say, since the route reads a retry
//     against that step again while the claim serves its entry; else how to retry the completion;
//     the inputs of a task that implements are its JoinedInputs but the keys of what was read of
//     them, attestation:, head: and read:, as record.StoredPlan.CompletionInputs leaves them out)
//     and ATTESTATION_OLD_HEAD (r.Commit is not an input's head, is not T's join holding it, and no
//     read proves it).
//     Else the evidence is one attestation of each input at entry's Entry (the entry of the run r
//     is read against, not r's own) and T's join attempt, from the input's passed head to r.Commit:
//     fail where failed names it, read where r.Role is the reviewer and does not fail, else pass.
//     A failure leaves no new evidence for an unnamed input that is still reworking the head T
//     read.
//  15. reported ends with a handoff record its writer is r.Role: no r.Body, refuse 400
//     HANDOFF_REPORT_REQUIRED; otherwise r.Body, refuse 400 HANDOFF_REPORT_UNEXPECTED. Unspent.
//  16. A Rating refuses nothing: r ends the retro (current at retro) with one or with none, and
//     any other r's Rating is taken and dropped, since rule 17 writes it only where r ends the retro.
//  17. Taken: before row is written, found is the review round of T as r found it. If the row for
//     a non-built-in step has ReviewedHead but no Reviews, the row credits it to the highest-entry
//     given run of that task, role and place whose recorded Reviewed head matches. Applied gains
//     (r.Key, r.Body); row takes r's Claim, Commit, Verdict, Summary, Record, Version, Body, Session
//     and FailedTasks, Completed t, and the Rating and Reason where r ends the retro; MovedAt is t;
//     and the wait of a task still owed for entry, the run r reports on, closes as advanced. Where
//     r is a report of a step of the type testing by that step's role, reported is that step's phase
//     (testing for the tester's, step for a role the plan defines whose step is of the type testing),
//     and r.SerialKnown (a report on a serial record), row
//     takes no Verdict, and keeps r.Serial, SerialKnown, r.ReturnTo and TestedHead: r.Commit, else
//     the head of T's own pull request while it is open, else ""; every other report leaves row no
//     Serial, SerialKnown, ReturnTo or TestedHead. Where current and Attests, the evidence rule 14c
//     read is kept, each attestation replacing the step's own of no later attempt or entry, with no
//     verdict, pending the testing decision, where r is a report on a serial record; and where
//     r.Read read a head, T's JoinedHead is r.Commit and its JoinedInputs the read's inputs, T's own
//     left out. Not current, the merger's
//     report at verifying while MergerOwed clears MergerOwed, Receipts gains (r.Claim, r.Commit,
//     s.Generation, entry's Entry), and judge_close follows; a report of a run a move already ended
//     writes that run's step record (report_step: entry's Task and Place, Role, row's Claim, entry's
//     Entry, row's Record) where row names a Record; nothing moves. A late review (14b) sends the
//     report to the worker of the last implementation step of each input its evidence of r's
//     entry failed and whose work is not on main (late_review). If the input is reworking the
//     reviewed head, that head and step's place attach the report to the rework's task text.
//     Then it writes the reviewer's run's step record (report_step) where row names a Record;
//     nothing moves. Otherwise, current, by phase(T):
//     planning and retro move on, the retro's Rating written (rate_retro) where r rates the plan;
//     implementing moves on where PullRequest lets an implementation move (open, or merged other
//     than into another issue's branch) or is merged into another issue's branch (a merged one at
//     another head than r.Commit was refused at 14c), but where GitHubUnread and it is open at
//     another head than r.Commit, T is held: notice (pull-request-missing) to Owner, and a pull
//     request event moves it on;
//     testing and step move on at pass and return at fail, but a report on a serial record of a
//     step of the type testing moves nothing itself: the testing decision decides it (below), for
//     the cause report;
//     reviewing settles the round (below);
//     any other phase moves nothing.
//     Current at reviewing, a technical read is owed where OutOfWorkflow is false, the PullRequest
//     is open at its ConflictingHead, row now names a Record and its Commit is the PullRequest's
//     Head, row's Decision has no State, and no merge forward is owed for that head: row's Decision
//     takes Deferred (the PullRequest's Repo, Number and Head, and row's Record and Version), the
//     round tells no review-stuck notice for it, and the step ends with read_merge_state of the
//     pull request.
//     Current at step, before the task moves, if entry is of r's Role, was given, matches r.Entry
//     and kept the type review, a commit spelled as a head (forty lower-case hexadecimal
//     characters) goes into Reviews under entry's Claim and Entry, replacing that claim's review,
//     and becomes ReviewedHead.
//     Last, whatever r moved, the attestations settle (below).
//
// To move on: on an attesting plan the pass is first recorded (below), and a pass the merge's gate
// holds moves and tells nothing. T leaves its place: every task still owed to T at that place is
// mooted as no longer wanted, so no obligation outlives its task's standing. Past the last place T
// is done, or passed where Attests and
// T's line holds no merge, since only the merge's gate attests the task that merges; otherwise T
// stands at the next place, which is entered. Either way, notice (phase-finished) tells Owner that
// T's step it left finished: its role, the phase T stood in, and row's Summary and Verdict.
// To record a pass, where Attests and T is at a step place that does not wait for attestation and
// is T's last implementing place or its last step: the head is the row's Commit, or the approved
// head where the step reviews and its row approved, or else, where that leaves none, the head of
// T's own pull request. At the owner's acceptance the row read is the accepted step's (the step
// before it; none where the acceptance is T's first step, so the pull request's head alone), since
// the sign-off's own row names no head; and where T implements nothing and no head is named, the
// head is T's JoinedHead, last. The head becomes T's JoinedHead, and its PassedHead where that
// place implements or T implements nothing. Where T's line merges and the place is its last step,
// the merge's gate is read: where it is shut T waits for attestation and the move stops there. The
// wait withdraws the starts still owed at T's place and role (moot, entry superseded); the wait's
// release owes a fresh entry. A task that moves on leaves its step's Wait behind.
// The merge's gate opens where each task of the issue but T is done or stands as on main (its steps
// passed and its work on main, whoever put it there: such a task holds no task, and its needs read
// it as done too), and T's work is on main (T stands as merged at its gate, also where the read of
// its own head lacks an input or no read of it stands, so the move into its merge takes the merge
// already made) or T's attestation is complete: T's own head is current (its pull request stands at
// its JoinedHead, or at a head to which only merges of main lead from it, whatever they change, as
// Forward answers; each pass, the owner's acceptance included, carries across a merge of main),
// and an ancestry read of its JoinedHead stands for the inputs T needs now: JoinedInputs names it
// under "head:" and T's id, and the inputs it compared, ReadCompared where ReadComparedKnown, are
// T's join's inputs and the heads at which its inputs were attested by an attester that does not
// read T, all ready; neither the inputs a pass carried nor a merge of the pull request proves it,
// and a read answers only for the inputs it compared. T's needs are done, its join is current,
// every attester of T and of each input they co-read covered its inputs, and, where T implements or
// merges, T's join holds the head at which each input was attested by an attester that does not read
// T (a task that does neither is not held to those heads: the first task that implements or merges
// on each path from it to the merge is held to each of them, as an attester that does not read the
// task reads none of the tasks that build on it; the heads its read compares stay as above). A
// merge into another issue's branch is no merge to main. Before the gate is read, each task whose
// attestation is complete is made done, and, where T's work is not on main, the ancestry read T's
// attestation waits for is asked (read_attestations), once in a step, where no read of T's own
// current head stands for the inputs it needs now: a head is read once for those inputs. No read of
// a task on main is asked at its gate: no read can send merged work back.
// To return: where Attests, T implements nothing and its step attests inputs, the work goes back to
// the inputs instead (below). Otherwise to place
// ReturnTo; else to the first step place before T's whose step Implements; else, where no such step
// stands before it, to T's place itself: the step runs again. A failed fix, or a failed first step,
// with no step of the type implementation before it so runs again. A return to another place than
// T's own moots every task still owed to T at T's place as no longer wanted, as a move on does; a
// return to T's own place leaves nothing, and its entry moots as any entry does. T stands at the
// place, Pass rises by one, the place is entered moved back with the move's reason, and notice
// (phase-finished) tells Owner as a move on does. So every fail has a place to return to, and no
// task stops. The core counts no review round: the record's counts are the engine's.
// To return the inputs: T waits for attestation. First the tasks that need each failed input
// whose work is not on main are told its failed head (tell, marked in Told under
// "attestation-input-told" so it is told once). Then for each failed input in turn:
//
//   - An input reworking the head T read keeps that rework. The worker of its last implementation
//     step gets the report (late_review), attached to the rework by its head and that step's place,
//     and the decision's words where the check states decided the failure. This does not move or
//     hold the input, even while a task verifies.
//   - Otherwise an input whose steps passed (passed, verifying or done) and whose work is not on
//     main moves to its last implementation step, running, with Pass raised. Its moved-back entry
//     carries the failure (owe_task), the decision's words among it where the check states decided
//     it, with no phase-finished notice. An input leaving its place
//     first moots any starts still owed there as no longer wanted. A done input is done again
//     only when its attestation is complete again. While a task verifies, this return waits
//     instead: a passed input waits for verifying, a done or verifying one stays as it was, and
//     the next change returns it where it still would.
//
// An input on main stays where it is; a failure naming only such inputs is refused before it is
// taken (14c). A failure that failed no input returns as any failed step does (To return).
// A move on and a return each end the run of the step T left; so do a pass the
// merge's gate holds and a return of the inputs, where T did not already wait for attestation (the
// engine's waitAttestation). end_step names the run (Task, Place, Role, row's Claim, entry's Entry,
// row's Record) with Result passed for a move on and a held pass, failed otherwise, ReturnedTo the
// place a return goes to (0 for a return of the inputs), and Commit row's
// Commit, or the Head of row's review Decision where T left reviewing on a decision.
// A step or retro place, not the owner's and not the merge, of a task of a plan waits for its own
// agent instead of being entered where another task runs under either the same logical agent or the
// same claim agent, or already waits for one; it never waits for another agent of the issue, and a
// retro's agent is the implementer, who does one step at a time.
// Its old completion is cleared, T's Wait becomes "agent",
// await_agent keeps the start and opens its bounded start obligation, and the move's phase-finished
// notice follows; no entry rises and no task is owed until the agent is free.
// To enter a place, where the move holds no start there: its role's row there loses its completion
// (Commit, Verdict, Summary, Record, Version, Report, Session, Completed, FailedTasks, Decision,
// Rating, Reason) and keeps its Claim, ReviewedHead and Reviews. Where the issue has an issue key,
// a carried head without history is credited to a proven run as in rule 17. With a task ID and a
// step claim, the row names that claim's newest review on this task in this role, at any place;
// Reviews gains that review here. ReviewedHead is empty where only other claims have reviewed. A
// place with no row gains one only where that names a head or a history. Its role's entry rises to one above
// the highest that role holds on any run of the issue or in Entries; a run of the place's role and
// claim at that entry, given, is kept (its claim OwnArchitect at the retro of a task whose owner does
// it); a reviewer's start drops every linked pull request's decision; every task still owed for that
// place and role is mooted as entry superseded; owe_task owes the step's task, carrying the report
// row now holds and the move's reason, with its open, and Owed keeps it; the move's phase-finished
// notice follows; and at its retro, T's RetroHeldTold empties, since a new run of the retro begins. An
// accepting place is the owner's acceptance: it keeps a run of its role and claim with no entry,
// not given, touches no row, raises no entry and owes no task; the phase-finished notice of the move
// hands the architect the acceptance. A merging place takes a merge already made where T's own pull
// request merged to main (PullState merged, not PullMergedIntoIssueBase), never the pull request
// PullRequest holds, and CloseHeld is false (the engine's
// mergeClosesAtMove; where CloseHeld, the merger is owed as at any place, and after the move's
// phase-finished notice tell_close_holds has the runner tell the owner what holds the close, as the
// engine's closeMerged does through tellHolds): its role's row there loses its completion; no
// entry rises and no task is owed; every task still owed for that
// place and role is mooted as entry superseded; T stands verifying at its merge; MergerOwed is
// whether a run of the merger given its task stands there, the highest entry (the engine's
// mergedEntry); the move's phase-finished notice follows; and take_merge asks the runner to take the
// merge. Where T's own pull request merged into another issue's branch or a join branch
// (PullMergedIntoIssueBase), a merging place starts no merger and takes nothing (the engine's
// startStandingStep): the row loses its completion,
// a task still owed there is mooted, T stands running at its merge with no entry raised and no task
// owed, and the move's phase-finished notice follows.
// A move holds the start of the place it reaches, entering nothing, in two cases, where from is the
// phase T stood at:
//   - The place is T's retro, or its merge on the line of the retro beside the merge, which holds
//     no retro place (the engine's retroHeld at Walk.afterSteps), and one of the three holds on the
//     issue's acceptance holds it, the first in this order: Beneath (SIGNOFF_CHILD_IN_WORKFLOW),
//     Resting (SIGNOFF_RESTING_ROOT_IN_WORKFLOW), OpenChildren (SIGNOFF_CHILD_OPEN). T is
//     held_for_children there, RetroHeldMovedBack the move's movedBack; notice (phase-finished) tells
//     Owner; and where RetroHeldTold lacks the hold's code, it gains it and notice (retro-held) tells
//     Owner, naming the move that entered the hold (moved back from merging where RetroHeldMovedBack,
//     else passed its last step) and what it holds T before: its retro, or its merge and its retro.
//     A sign-off is refused while a hold holds, which exempts a task whose last step is the owner's
//     acceptance; no report moves a task out of that step.
//   - from and the place's phase are each one of planning, implementing, testing, reviewing, step
//     and accepting, PullRequest has not merged as the issue's own (merged, not
//     MergedIntoIssueBase), ChildrenWait holds no start, Tasks holds one task, and OpenChildren is
//     not empty. T is awaiting_children there; ChildrenWait is T's, the place's phase, the reason
//     (the words the move's own notice gives where it gives some, a request_backward_move's or the
//     testing decision's; else the review's approval or request for changes from reviewing, else the
//     left role's completion of from; and the open children), t and the children's keys;
//     ChildrenWaitedAt is t, and every run is BeforeWait; await_children names the start, its Reason
//     the move's own reason (the testing decision's words where that decision made the move) and its
//     Notice.Why that cause, and notice (awaiting-children) tells Owner, for the same cause, in place
//     of the move's phase-finished.
//
// To settle the attestations, where Attests and the tree does not linger: each task whose
// attestation is complete is made done; then each task whose join is ready (each input it joins
// passed at a recorded head) is settled, where a step's work stands once its row completed, or on a
// reviewer's own approval. One that implements nothing goes back to its first attesting place,
// running, its Pass and JoinAttempt raised, its owed tasks mooted as entry superseded, and its join
// asked (join), whether or not its own work is on main (it implements nothing, so the rejoin
// sends none of its merged work back), where its
// join is no longer current and it is passed or runs, started (At above 0), with no wait and an
// unblocked join, or where it waits for attestation at a step whose work stands and that work
// failed or requested changes, or its reviewer's row holds only the completion a rejoin kept
// (Completed, no Commit and no Record) and no reviewer's own approval decides it, whatever a person
// decided, or its join is no longer current, or where it waits for attestation before its first
// join (no JoinedHead, and no run of its own at its first attesting place: a request for changes
// sent an input back before its step ever ran) and its work does not stand, its join then Carried
// (LEGION 2026-12-19 11:30:16Z). The rejoin enters
// that place, so its role's row there loses its round as an entry's does (Commit, Summary, Record,
// Version, Report, Session, FailedTasks, Decision, Rating, Reason) and keeps its Claim, ReviewedHead
// and Reviews, and of its
// completion only Completed and Verdict, which this rule reads; a rejoin at a reviewer's step drops
// every linked pull request's decision. So a decision from before the rejoin neither passes nor
// rejects the new join, but for a person's approval on a row that held only a kept completion: it
// waited for a report on the join the rejoin replaces, and stays held for the new join's. A running
// task not yet started is not rejoined: its first start reads its inputs. While a task verifies, no
// task is rejoined: a passed one, or a running one that waits for its attestation, waits for that
// verifying ("verifying"), and an idle running one keeps its wait; the next change reads its
// inputs. Any other task that waits
// for attestation at a step whose work stands moves on, carrying its row's report, at reviewing
// only on an approval of its pull request's head, or of a head from which only merges of main lead
// to it as Forward answers, and on a person's approval only where the row holds a report (a Commit
// or a Record), unless its work is on main: the wait of a task whose work is on main is not held for
// its review. The review row is read as it is: this rule does not say how a review, a dismissal
// or a request for changes on GitHub acts. The whole of this, from the first made done, is one pass,
// and the attestations settle by repeating the pass until a pass emits no effect, makes no task
// done and sets no task waiting for a verifying, at most one pass more than the tasks: a task one
// pass's moves made finishable, rejoinable or releasable is settled in the same settle, so one more
// settle with nothing between moves nothing.
//
// A PullRequest event p at time t changes nothing where p is not Own: p is Own where its pull request
// is the task's own, the one PullRequest holds (PullRequest is held, its State not empty, and p's pull
// request has its Repo and its Number). Otherwise PullRequest becomes p's, the row the record holds
// after its handler's write, and T, the task p.Task names, is judged where it stands in implementing,
// its steps not passed (a passed task holds no completion, on main or not, and its event moves
// nothing), and row, the row of the step T stands at (that step's role's row at T's place, as the
// settle reads it), holds a completion (a Commit or a Record): where PullRequest is closed without
// merging (a reopen is a new pull request), or merged (into any branch) at another head than row's
// Commit, and the tree does not linger, the event ends the hold: where T's work is on main (T on
// main, or PullRequest merged to main), T moves on as a report's move does, carrying row's
// report at the head on main, and its PassedHead is that head, PassedHeadOnMain kept only where that
// head was already its PassedHead (the loader computes the fact at the passed head), the held Commit
// staying in row and in the run's end for the close's unmerged heads (no more work is
// asked of a merged task); else T, its Wait cleared and its Pass+1, enters its place again moved
// back with no report, its start owed with the words of the refusal the completion would have had
// (closed without merging, or naming the merged head), and row's run ends failed, returned to T's
// place. Else at p's Head equal to row's Commit, T moves on as a report's move does, carrying row's
// report under the implement word, telling Owner phase-finished and ending row's run, where the tree
// does not linger and PullRequest lets an implementation move or is merged, and MovedAt is t; at
// another head, where p.Tells and PullRequest is open, notice (pull-request-missing) to Owner. While
// the tree lingers, nothing ends a hold. Anything else changes nothing more.
//
// A Settle at time t settles the issue's own objects, in this order:
//
//   - Where no task verifies, each task that waits for a verifying waits again as it did before the
//     hold: a running one for its attestation, a passed one for nothing. So the passes below do what
//     the verifying held back, where the task still is in their case.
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
//     as a move tells it, in the words of the move RetroHeldMovedBack keeps, with no phase-finished
//     notice before it. Where none holds it, the task runs again where it stands, its
//     RetroHeldMovedBack false, MovedAt is t, and its place is entered as a move enters it, not
//     moved back, with no reason and no notice of the move, carrying the report of its last step:
//     that step's row's Version, Role, Session, Commit as Head, Verdict, Summary, Report as Body and
//     Record, under its phase's handoff word where the step's role writes that record.
//   - Where Lingers is false, each running task whose Wait is join, JoinUnqueued and not
//     AgentHeldByChildren is joined again (join, Carried) at its JoinAttempt, with the Role, Place
//     and Phase of its step at At, and JoinUnqueued becomes false.
//   - Where Attests and Lingers is false, each task of the state this pass begins with whose work is
//     not on main (a merge into another issue's branch is no merge of its work), that passed or
//     merges and waits for attestation at the merge's gate, that has an implementation step and
//     that is in one of three cases returns as To return the inputs returns an input: at its last
//     implementation step, running, its Pass raised, entered moved back, its start owed or held
//     carrying why. The first case: its own head's read stands and lacks an input (a read of its
//     JoinedHead stands for the inputs it needs now, its needs are done, and its join is not current
//     or does not hold an input's attestation head); its start carries its JoinedHead and, as
//     Lacking, each input that read compared that the head does not contain, in key order, which the
//     runner names in main's words ("inputs not contained: key=head"). The second: it implements and
//     cannot be read (its needs are done and its join is ready, so an input it reads through an
//     attester that still runs keeps it waiting; no read of its JoinedHead stands for the inputs it
//     needs now; and Runs holds no run of it at its place: Runs is the current generation's, and a
//     re-admission that carries the plan carries a task with none); its start carries its PassedHead,
//     Unread, which the runner words as a step with no run in this generation. The third: it
//     implements and its pass went stale (it passed or waits at the merge's gate, a read of its
//     JoinedHead stands, its pull request is open at another head, and Forward answers that a commit
//     that is no merge of main leads there); its start carries its JoinedHead and, as Moved, the
//     head the pull request moved to. If the read lacks an input, that reason takes precedence over
//     a stale pass. Task and Place are its own, Input its id. Each task of that state that implements
//     nothing, passed or waiting for attestation at the merge's gate, and cannot be read or whose
//     pass went stale, its work not on main, is rejoined as the attestation settle rejoins a task
//     where its line has a step (rejoinAttester: back at its first attesting place, its owed tasks
//     withdrawn as entry
//     superseded, its Pass and JoinAttempt raised, its round cleared but for Completed and Verdict,
//     its join asked). Each iteration reads the state this pass began with to decide these cases.
//     Where a task of that state verifies, an eligible return is held instead; rejoinAttester holds
//     an eligible rejoin while a task verifies. A held passed task, or a running task waiting for
//     attestation, waits for that verifying ("verifying"); the settle that finds none verifying
//     restores its earlier wait and acts where it still would.
//     Where neither the return nor the rejoin branch is taken, including where the line has no step
//     to rejoin, a due forward read is asked (read_forward), once in a step for that task and head
//     pair. It is due where the task's own pull request is open at a different head from the nonempty
//     head its pass waits on, and no Forward answer names the pair. That head is its JoinedHead where
//     it passed or waits at the merge's gate; at a review waiting for attestation it is the review's
//     approved head, where a person's approval has a report. A task whose work is on main stays:
//     passed, it stands as on main (below), and the checks at verifying raise the defect; at the
//     merge's gate, it stands as merged and the gate lets it through.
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
// A Testing event at time t decides again each tester's report that waits on the check states
// (The testing decision, below).
//
// # The review round
//
// The round of T, at time t, is open unless T stands at reviewing. It is judged on the reviewer's
// row (completed where it holds a Commit or a Record) for T's own pull request, with the row's
// Decision, and, where T works the issue's links (its line holds the merge, or T is the one task
// of a run with no plan rows), for each open pull request of Linked that merges in the round, with
// that one's Decision: a linked draft merges in no round, so it neither blocks nor decides it (the
// engine's mergesInRound). A request for changes on any rejects the round (its Body the reason);
// else a round stuck on any, the own first, is stuck; else an open one keeps it open; else it is
// approved. One pull request's round, with decision d:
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
// with the round's reason, and approved moves on, each
// only where what the round attests lets it (below), else nothing moves, and a rejection that
// returns nothing tells the reviewer once where it says so (below); stuck on a merge state,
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
// Every settle of the round that moves nothing (a rejection that returns nothing, an approval its
// attestation does not let move, a stuck round whether told or not, an open round) then asks for the
// round's obligation (round) where T runs, its step waits for nothing and Owed holds no task of T,
// with the words "task T's review round at place P has answered nothing: …".
// A move on or a return asks for none.
//
// What the round attests, where the step at T's place attests work (attestedInputs, rule 14): an
// approval moves on only once it attests each input — the approval names a head, T waits for
// nothing, no evidence of this entry and join attempt failed the input, and the input is passed at
// a head the approval read (the head itself, the head T's join took for it, or a read of this entry
// and attempt recorded at that pair) — and each input it reads is recorded passed, attested by the
// row's handoff record. A request for changes returns nothing where T's own pull request merged to
// main, a linked pull request's included: no step changes T except to close it. Otherwise a task
// that implements its own work returns as any other; a step that attests
// nothing returns; else a request for changes returns the work only once it names what failed:
// evidence of this entry and attempt, read at the decision's head and of the input's passed head;
// or, where the step attests one input alone and the decision's head is that input's work, that
// input is recorded failed. Where every input it so fails is on main by its own pull request, the
// failure is main's and nothing returns, no fail written. Else nothing returns: a completion that
// fails several inputs and names none is refused
// before the round (rule 14c), so the engine's ask that the reviewer name them, which only its
// review event sends, is no rule of this step.
// A rejection that returns nothing tells T's reviewer, by role_message to the reviewer's claim where
// the issue's key is an issue key, once for each key (Told gains the mark either way; the key is the
// issue, Generation, T, the entry of T's reviewer run, T's JoinAttempt, the pull request and the
// head; the pull request is the linked one that rejected the round, at its decision's head, else its
// head, or T's own, named "task T's pull request", at the row's decision's head):
// "attestation-failure-on-main" where T's work is on main (the failure names T), or
// where every input the rejection fails (its failed evidence where the row holds a decision, else the
// one input it attests, the row holding a decision) is on main by its own pull request; and
// "linked-rejection-undecided" where a linked pull request rejected the round, T implements nothing,
// its step attests inputs, and T's own row holds no decision.
//
// The round emits no close and no moot of its own: the ones a settled round leads to are the moves'
// (enter), each naming the episode of an owe effect the core emitted before and still holds in Owed.
//
// # The testing decision
//
// A report of T's step of the type testing (the tester's at testing, or a step of that type of a
// role the plan defines) stands on the check states where T runs at that step and waits
// neither for its attestation nor for a verifying, which holds it in place of that wait while a
// task of the state verifies, and that step's row is completed, SerialKnown and with no Verdict; it
// waits on them where T, besides, waits on nothing (Wait ""). A decided report is never decided
// again: a decision that moves T on or back takes T out of that step or enters it anew, and one the
// merge's gate holds leaves T waiting for attestation.
//
// The decision of a standing report, for a cause (report, at rule 17, or a Testing event's), reads
// the states at head, the row's TestedHead, by the first of these clauses that answers:
//
//   - head is "": at the report, notice (phase-finished) tells Owner, WaitsFor tested-head, that no
//     head holds the states and nothing moves T, and Told marks it under "testing-wait-bound" for the
//     report (its key, below), since no bound is asked of such a wait. Nothing else is emitted, and no
//     later cause decides the report.
//   - T waits for something of its own, its join: nothing is decided. At the report the decision
//     emits wait_bound with the report's wait, as a wait below does; at the first wait-bound of the
//     report, notice (phase-finished) tells Owner, WaitsFor task-wait, what T waits for, in the
//     bound's words, and Told marks it under "testing-wait-bound" for the report. No
//     other cause tells. A wait for the agent reaches no report of its own: rule 9a refuses a report
//     of a task that runs no step where it stands, which a wait for the agent leaves it.
//   - Tested holds no entry of T at head, or its FenceReached is false: T waits for the fence.
//   - SetKnown is false: T waits for the set.
//   - The checks are judged, each of Checks in its order: a check with no state held waits; with
//     LeavesCI, a check whose state names a CICase is not judged; yes passes; a check whose state
//     names a CICase, whose job has not Ended and whose Reason is no_result or read_failed waits,
//     but fails, naming former as its MovedTo, where observed (below); every other state fails. A
//     check that waits makes T wait for the checks, naming each of those checks and whether its
//     state is missing or its CI job has not ended, or for the head where a read is owed and the
//     same judgement with former as MovedTo leaves no check waiting. Else a check that fails
//     returns the work. Else every judged check passes.
//
// Before those clauses, where head is not "": former is the head of T's own pull request where it
// is open at another head than head, and observed says PullSentAt is after the row's Completed, so
// a read sent after the report shows the pull request left head; a recorded head alone proves
// nothing, since the tester's own cleanup push can move it before its synchronize arrives, and
// neither does a read sent before the report, whose answer can come after it with the head before
// that push. A read is owed where former is set, observed is false and LeavesCI is false: at the
// report and at a head-move, read_tested_head names the report's wait (T, the Entry of the
// tester's run, the row's Completed, Record and Serial, head, and T's PullRepo and PullNumber).
//
// A wait moves nothing. At the report it emits wait_bound with the report's wait, and notice
// (phase-finished) tells Owner what T waits for (WaitsFor fence, set, checks or head), the checks it
// waits on and head. Later only these tell: at a head-unread, a wait for the
// head, told as head-unread; and at the first wait-bound of the report, any wait, Told marking it
// under "testing-wait-bound" for the report (its key, below), a wait for the fence told as
// fence-unmet and any other told with its own WaitsFor in the bound's words. Any other cause tells
// nothing.
// The key of a report is the issue, Generation, T and the row's Completed: it names no run's entry,
// so a later run of the step, such as the agent's next hand-off, leaves the report and its bound
// as they are.
//
// A pass and a return each first decide the evidence the report kept pending: every input passes
// on a pass; on a return the inputs the row's FailedTasks names fail, or every input where it names
// none, and the others pass. Then MovedAt is t, and T moves as a report's move does, carrying the
// row's report with no verdict, its phase-finished notice naming none: a pass moves on (To move
// on), and the ReturnTo the row names is not used; a return goes back (To return) to ReturnTo where
// T's walk still takes it from T's place (rule 13), else by the walk's default, the decision's
// words its reason and its notice's Why, the notice naming head and each failing check. Where T's
// step attests inputs, the return goes to the inputs instead (To return the inputs), each told the
// decision's words (Failed.Checks, Late.Checks), since T's report holds no verdict that says why.
//
// No return takes work on main back. Where T's work is on main (onMain), or where T's step attests
// inputs and every input the fail names (row's FailedTasks), or every input it attests where it
// names none, is on main, the failing checks move nothing and end no run: notice (phase-finished)
// tells Owner once, naming those inputs, head and each failing check, and Told marks it under
// "testing-failure-on-main" for the report. A decision cannot refuse: this notice is the twin of
// the refusal FAILED_INPUTS_ON_MAIN the same report with a fail verdict would get (rule 14c).
//
// A Testing event e at time t decides, in task order, each report that waits, for e's cause; a
// head-unread or a wait-bound decides only the report its Wait names, while that report stands:
// the same task, Completed, Record and Serial. Where a decision moved a task, the attestations
// settle. Otherwise the event changes nothing more, and an event while no report waits changes
// nothing else.
// # Placed
//
// Rule 9a refuses, unspent, a report of the phase its task T stands at that is not Placed: of an
// active place of T and of T's own current run there. T's active places are, today, its place on its
// own line, never 0; a T whose own place is no active place (it stands at no place of its line) is
// outside rule 9a, which leaves its report to the rules after it. r is Placed where place, the place
// r is judged at on T (above), is an active place, T runs the step its line has there, if any
// (runsStep at that place: T waiting for its agent has no current run there), and r's run, where it
// is of r.Role, is at an active place of T (ReportPlaced, which the owed route reads with rule 7a's
// Superseded through StepStands, so a claim of a plan's task that either rule refuses owes nothing).
// So a report of T's phase of an earlier step of T that the route resolved is refused, though Runs
// no longer holds the run of its entry and its own run reads as the claim's newest. Every place rule
// 9a reads goes through ActivePlace(T, task, place), so a task that stands at several places at
// once widens that one function; T's wait for its agent is the task's (Task.Wait), not its step's.
// Rule 8 compares r's entry with that place's run of the highest entry only where both are above 0,
// and lets a report behind it at the pull request's head
// answer for it (8c). So neither phase alone nor another task running r.Role reads a report of T as
// current: another place of T in the same phase, a role T's line gives no place, and T waiting for
// its agent are each refused.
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
