# Releasing a pod nothing uses

The daemon ends no issue pod for idle time: the pod of an issue in the workflow stands from the issue's first role start until one of the ends in [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), whether or not a claim of the issue is live, and no timer reads how long it has been quiet.
Once a minute, on every runtime that runs a pod per issue, its pod pass (`tickIdle`, `internal/daemon/idle.go`) decides two kinds of pod:

- the pod of a child that left the workflow while its tree runs on;

- the pod of an issue that closed as `done` in a tree that lingers, the root's own pod included.

Such a pod stands because the issue's close left it to a retro that is a task in Dispatch, or because an operator's task or retry, or the controller's fresh session, built it again after the close.
The pass finishes that close (`workflow.LeftPodClose`, `closeLeftPods`).
A `legion.yaml` that still sets `runtime.kubernetes.idle_release` loads with a warning that the setting changes nothing, and the daemon reads nothing from the block.
The pass takes no pod while the project is paused (`paused`, [Pausing a project](pausing-a-project.md#pausing-a-project)).

**The close of a left pod.**
The issue's park or close was its one close: it stopped or closed each of its claims but the agent of such a retro, and deleted its Sandbox where no such agent kept it.
Nothing else of its tree closes it again before the tree's cleanup: where a root leaves the workflow, its linger passes over each child that the daemon had recorded as closed (`beginLinger`, `internal/workflow/linger.go`).
Once a pod that stands after the close has no turn in progress, no delivery waiting for a role of it and no background work reported, the pass finishes that close:
it stops each live claim and suspends the issue's Sandbox, which deletes it with the pod and the disk.
Where a live claim stands, the pass first queues the workspace check alone, through that role's shim:
a clean read queues the stops and the suspension, and a read that finds work, or fails, records a decline and keeps the pod under `unpushed_work` or `workspace_unread`, with the role told once.
Where no claim is live, the pod's launcher makes the read, and a clean read queues the Sandbox suspension alone;
a read that finds work, or cannot be made, keeps the pod (`unowned_unpushed_work`, `unowned_workspace_unread`), and the issue's architect, or the project's controller where that architect will not hold its role again, is told once (`workspace-kept`).
Such a decline holds the pod until a start or a turn of a claim of the issue after its read, until the runtime holds another pod for the issue, or, for a failed read, for an hour (`pods.DeclineUnreadRetry`), and no path that cannot read the workspace takes it (`unowned_workspace_no_reader`, [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read)).
The daemon pushes and saves nothing.
The stops and the suspension carry the newest turn start the pass read, so a turn that starts after the read leaves them without acting, and the next pass decides the close again with a read of its own.
While that check waits on the lane, the pass holds the pod as its own act under way (`releasing`), which no record counts.
The close also keeps the pod while a role stop or a Sandbox suspension of the issue is still queued, or a look of the issue's production check or a retro after its close is open (`tree_not_live`).
A retro that is a task in Dispatch is open until it has reported, as long as its attempt is current and its team holds its plan.
The pass asks Dispatch for it once nothing in the daemon's own rows holds the pod, and only where the pod exists; without an answer it keeps the pod and asks again a minute later (`retroOfClosedIssueStands`, `internal/daemon/idle.go`).
The close keeps the pod too while the project is paused (`paused`); while a live claim is in a turn, starting or stopping (`in_turn`);
while a stopped claim records a process (`unowned_claim_process`);
while a delivery waits for a role of the pod (`delivery_waiting`);
and while a live role has reported nothing since its last turn or reports background work of its own (`unreported`, `background_work`).
A background task or job of the role's own that has ended counts as background work until its result has reached the role's conversation, since that result can start a turn of its own in the issue's working copy.
On Claude Code that is a backgrounded command or a background subagent, until the `<task-notification>` prompt naming it, a `TaskStop` of it, or ten minutes after a `Stop` first no longer listed it (`UNREPORTED_TASK_BOUND_MS`, `packages/claude-envoy/src/background-tasks.ts`), whichever comes first.
A turn that ends in a `StopFailure` or an operator's stop carries no task list, so a task owed there, and the background work that turn end keeps for a tool call it saw, hold until a later `Stop`, the task's notification, or two hours, the longest a backgrounded command may run in Claude Code 2.1.311 (`UNLISTED_TASK_SAFETY_BOUND_MS`).
A background workflow or a remote subagent is not followed this way.
On Oh My Pi it is any job, until the job manager no longer lists it among the results it owes (`delivery.pendingJobIds`).
The pod of any other issue that has left the workflow, or whose tree lingers, is held as `tree_not_live` while its close is still to come or still running.
When a tree starts lingering, it keeps a verifying member's production-check worker and any agent doing that member's retro.
The member's last open check or retro queues teardown of its Sandbox when it ends and neither kind of work remains open.
The pod does not wait for the tree's linger to end or for an idle timer.
An issue whose Sandbox the runtime does not hold, which is nearly every such issue, is passed over with no line and no record.

**What the read counts.**
The read counts every commit under a working copy, a local bookmark, a local tag or a side head the clone made that no branch or tag on origin reaches, and a change in the working copy (`workspace.ReadWork`, `internal/workspace/work.go`).
A side head the clone made is a visible head that no working copy and no bookmark reaches and that origin's branches and tags did not reach at the jj operation that made it, such as a role's change left behind when the role ran `jj new <base>` over it; jj's evolution log names that operation (`ownSideHeads`).
A commit with no change and no description counts for nothing, and so does a commit that an origin branch or a tag known to be on origin reaches.
So the heads of branches the remote deleted after their merge, which Legion's clones keep visible (`git.abandon-unreachable-commits = false`), and `main`'s commits newer than the issue's branch read as nothing unpushed.
An otherwise-unreferenced commit that an origin fetch left visible after origin rewrote or deleted its branch does not count: origin's branch reached it when the fetch brought it in, and it may be another issue's or person's work, so a close can take it.
An older pod's reader can answer the ordinary read without counting side heads.
When such a reader answers clean, the daemon asks that pod's launcher for the all-head read instead.
That read also counts commits a fetch left visible, so it can keep a pod for those commits.
If the launcher cannot affirm the all-head read, the read fails.
A close keeps the pod.
Where jj lists work, Git reads each commit's actual parents and leaves out work reached by origin branches, origin tag targets recorded by jj or merged heads (`lessGitReaches`, `internal/workspace/work.go`).
If the jj query for origin tag targets fails, the read fails.
Issue pods do not fetch origin tags by default, so a tag a role fetches into the clone with Git can still count as local work until the daemon's [bounded live check of origin](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) confirms it.
The daemon sends the read only confirmed final heads of merged pull requests in the issue's own repository (`store.Store.MergedHeads`), validated as whole SHA-1 or SHA-256 commit ids and never all zeros.
The repository match ignores case and uses `github_repo`, or `repo` when `github_repo` is empty.
A queued start, pending delivery, next-change start, linked repository or missing repository identity authorizes no exclusion.
The read leaves each confirmed head in the workspace's object format and its ancestors out, because a squash merge leaves a pull request's final head on no branch of `origin` once GitHub deletes the branch, and ignores merged heads of another object format before excluding commits or traversing Git history.
Current daemon code sets neither `merge_head_confirmed` nor `head_confirmed`, so historical unconfirmed squash-merge heads are not excluded.
A check whose merged heads the daemon cannot read from its store makes no read and declines as a read that failed.
On an ephemeral disk nothing else is kept: `$TMPDIR`, every ignored file, every file jj does not snapshot, each role's home with its Oh My Pi state, a test Postgres and the workspace's CodeGraph index go with the pod, and a kept volume keeps those of them that are on it.
To take a pod whose workspace holds such work, follow [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).

**What an operator reads.**
Each issue of `GET /legion/v1/state` carries the standing hold of its pod as `podHold`: `{reason, firstAt, at, detail}`, the hold's recorded name, the first and the newest pass of its streak, and its detail cut to its first 200 characters, absent where the record holds none.
A streak stands until a later pass of its pod ends it, or until a project release deletes the pod ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), so a hold whose `at` is long past is one that no pass has read since.
The key is absent where no hold stands: a pod the rules have not held, a pod they closed, a pod whose streak a later pass ended, a pod a project release deleted, and a pod held for a reason the daemon writes to no record.
A caller whose plugin declares a contract below 246 is served every issue without the key (`withoutPodHold` in `internal/api/shaping.go`).
The log carries one line for each close the pass queues, `left pod close: reading the workspace of the pod of an issue that left the workflow ...`, naming the issue and how many live roles the close stops.
