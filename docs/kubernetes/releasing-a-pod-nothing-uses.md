# Releasing a pod nothing uses

The daemon releases no issue pod for idle time while a claim of the issue is live: such a pod stands from the issue's first role start until one of the ends in [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod).
Once a minute, on every runtime that runs a pod per issue, its pod pass (`tickIdle`, `internal/daemon/idle.go`) decides two kinds of pod that nothing uses:

- the pod of an issue in the workflow whose every claim is `failed` or `queued`, which no role can take a turn in and which holds its reservation, 2 CPU and 8 GiB at the defaults: the release of a pod no claim owns (`workflow.UnownedPodRelease`, `releaseUnownedPods`);

- the pod of a child that left the workflow while its tree runs on, which an operator's task or retry, or the controller's fresh session, built again after the child's own close: the close of a left pod (`workflow.LeftPodClose`, `closeLeftPods`).

Each acts only once the pod has recorded nothing for the quiet period, 10 minutes, read as the newest write to any claim row of the issue.
The period is a constant of the code (`podQuietPeriod`), and no setting changes it.
A `legion.yaml` that still sets `runtime.kubernetes.idle_release` loads with a warning that the setting changes nothing, and the daemon reads nothing from the block.
Neither act runs while the project is paused (`paused`, [Pausing a project](pausing-a-project.md#pausing-a-project)).

**The release of a pod no claim owns.**
It changes no claim, so each claim keeps its state, its phase, its budgets and its pending task.
It deletes the pod, the disk that pod owns, and the issue's Sandbox with the role Secrets it owns.
Where the Sandbox owns a kept volume, it deletes the pod and the Secrets the Sandbox owns, keeps the Sandbox `Suspended` with its volume, and reads no disk ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The pod comes back at the next start of a claim of the issue, which builds the Sandbox, the pod and the workspace again: an operator's `legion claims retry`, a phase start, a backward move or another start the daemon queues for a phase worker, or the start of a child's own architect.
A start that waits for a pod built before its role waits on this release, and the next pod is built with every role.
The rule keeps the pod, and names the first of these that holds as the hold:

- a claim of the issue is live (`unowned_claim_live`), or the record holds no claim of it (`unowned_no_claim`);

- a release of the pod is already running (`unowned_releasing`);

- the issue or its tree root has left the workflow or lingers (`unowned_tree_not_live`), which makes the pod a close's to stop;

- the runtime holds no Sandbox of the issue, or holds only a kept Sandbox that an earlier release left `Suspended` (`unowned_sandbox_gone`);

- a stopped claim still records a process (`unowned_claim_process`);

- a task, notice, message or start waits for delivery to a role of the issue (`unowned_delivery_waiting`); a start that waits for its pod is none, and neither is a worker start that waits for an admission slot;

- the pod did something inside the quiet period (`unowned_not_idle`);

- a decline on record says the disk holds work that no branch or tag on origin holds (`unowned_unpushed_work`), or, where the release would delete the disk, a read of it failed and that decline stands (`unowned_workspace_unread`) or no path can read it (`unowned_workspace_no_reader`, [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read));

- the project is paused (`paused`);

- the issue is in `verifying` (`verifying`): a merged issue keeps its pod while its close waits on its checks, even with no live claim, and its close or withdrawal still cleans the pod up.

The daemon writes each hold to its hold records (`pod_holds`) but six, which the pass's log line counts and no record holds: `unowned_claim_live`, `unowned_no_claim`, `unowned_releasing`, `unowned_tree_not_live`, `unowned_sandbox_gone` and `unowned_not_idle`.
`unowned_sandbox_gone` is the word an operator reads most, and it is no fault: the release changes no claim, so every later pass reads the issue again and holds it under that word, once a minute, until a start makes a claim of the issue live or the issue leaves the workflow.
The runtime answers a kept Sandbox that carries the release's record `legion.dev/secrets-released` as absent (`IssueSandbox`, `podimage.go`), so the pass does not release it again.

The release deletes the disk only after a read of the workspace finds nothing that no branch or tag on origin holds.
No role process runs in the pod, so the pod's launcher makes the read: the release queues that workspace check first, and its teardown waits for it.
Where a stop of a project's pause covers the pod, that read is the launcher's read of every head of the disk, its decline sends no `workspace-kept` notice (a read that found no reader still tells the architect and the controller), and the commit of the release reads the stops again ([Pausing a project](pausing-a-project.md#pausing-a-project), "A pod in which a pause stopped a role").
A read that finds work keeps the pod (`unowned_unpushed_work`), and so does a read that cannot be made (`unowned_workspace_unread`), such as one that runs out of time or one the launcher refuses.
The issue's architect, the one that owns the issue, gets one `workspace-kept` notice for each pod kept so, naming the state of each claim of the issue and what the read found; where that architect will not hold its role again, the project's controller gets the notice instead.
A read that found work holds the pod until a start or a turn of a claim of the issue after that read, until the runtime holds another pod for the issue, or until the issue or its tree leaves the workflow or lingers.
A failed read holds it the same way, and is asked again after an hour (`pods.DeclineUnreadRetry`).
The daemon pushes and saves nothing.
A start or a turn of a claim of the issue after the release's mark cancels the teardown (`overtaken`), and so does a store that no longer authorizes it (`unauthorized`), so a read that a later turn makes stale deletes nothing.
The release takes only the pod its launcher read: where the runtime holds another pod at the teardown, the release is cancelled as `overtaken`.
Once the store marks the release committed under the pod's launch turn, no cause cancels it, and every start of a role of the issue waits for the teardown (`CommitIssueRelease`, `internal/store/issue_release.go`).

**The close of a left pod.**
The child's park or close was its one close: it stopped or closed each of its claims and deleted its Sandbox, and nothing of its running tree closes it again.
Once a pod built again for it has had no turn in progress, no delivery waiting for a role of it and no background work reported for the quiet period, the pass finishes that close:
it stops each live claim and suspends the issue's Sandbox, which deletes it with the pod and the disk.
Where a live claim stands, the pass first queues the workspace check alone, through that role's shim:
a clean read queues the stops and the suspension, and a read that finds work, or fails, records a decline and keeps the pod under `unpushed_work` or `workspace_unread`, with the role told once.
Where no claim is live, the pod's launcher makes the read, and a clean read queues the Sandbox suspension alone;
a read that finds work, or cannot be made, keeps the pod as the release of a pod no claim owns keeps one (`unowned_unpushed_work`, `unowned_workspace_unread`), and the issue's architect is told once (`workspace-kept`).
The stops and the suspension carry the newest turn start the pass read, so a turn that starts after the read leaves them without acting, and the next pass decides the close again with a read of its own.
While that check waits on the lane, the pass holds the pod as its own act under way (`releasing`), which no record counts.
The close also keeps the pod while a role stop or a Sandbox suspension of the issue is still queued, or a look of the issue's production check or a retro after its close is open (`tree_not_live`);
while the project is paused (`paused`); while a live claim is in a turn, starting or stopping (`in_turn`);
while a stopped claim records a process (`unowned_claim_process`);
while a delivery waits for a role of the pod (`delivery_waiting`);
and while a live role has reported nothing since its last turn or reports background work of its own (`unreported`, `background_work`).
A background task or job of the role's own that has ended counts as background work until its result has reached the role's conversation, since that result can start a turn of its own in the issue's working copy.
On Claude Code that is a backgrounded command or a background subagent, until the `<task-notification>` prompt naming it, a `TaskStop` of it, or ten minutes after a `Stop` first no longer listed it (`UNREPORTED_TASK_BOUND_MS`, `packages/claude-envoy/src/background-tasks.ts`), whichever comes first.
A turn that ends in a `StopFailure` or an operator's stop carries no task list, so a task owed there, and the background work that turn end keeps for a tool call it saw, hold until a later `Stop`, the task's notification, or two hours, the longest a backgrounded command may run in Claude Code 2.1.311 (`UNLISTED_TASK_SAFETY_BOUND_MS`).
A background workflow or a remote subagent is not followed this way.
On Oh My Pi it is any job, until the job manager no longer lists it among the results it owes (`delivery.pendingJobIds`).
Every other pod of an issue that has left the workflow, or whose tree lingers, is held as `tree_not_live` while its close is still to come or still running.
When a tree starts lingering, it keeps a verifying member's production-check worker and any agent doing that member's retro.
The member's last open check or retro queues teardown of its Sandbox when it ends and neither kind of work remains open.
The pod does not wait for the tree's linger to end or for an idle timer.
A child whose Sandbox the runtime does not hold, which is nearly every such child, is passed over with no line and no record.

**What the read counts.**
The read counts every commit under a working copy, a local bookmark, a local tag or a side head the clone made that no branch or tag on origin reaches, and a change in the working copy (`workspace.ReadWork`, `internal/workspace/work.go`).
A side head the clone made is a visible head that no working copy and no bookmark reaches and that origin's branches and tags did not reach at the jj operation that made it, such as a role's change left behind when the role ran `jj new <base>` over it; jj's evolution log names that operation (`ownSideHeads`).
A commit with no change and no description counts for nothing, and so does a commit that an origin branch or a tag known to be on origin reaches.
So the heads of branches the remote deleted after their merge, which Legion's clones keep visible (`git.abandon-unreachable-commits = false`), and `main`'s commits newer than the issue's branch read as nothing unpushed.
An otherwise-unreferenced commit that an origin fetch left visible after origin rewrote or deleted its branch does not count: origin's branch reached it when the fetch brought it in, and it may be another issue's or person's work, so a release or a close can take it.
An older pod's reader can answer the ordinary read without counting side heads.
When such a reader answers clean, the daemon asks that pod's launcher for the all-head read instead.
That read also counts commits a fetch left visible, so it can keep a pod for those commits.
If the launcher cannot affirm the all-head read, the read fails.
A release that would delete the disk keeps the pod, while a release that retains its volume follows the retained-volume rule above.
Where jj lists work, Git reads each commit's actual parents and leaves out work reached by origin branches, origin tag targets recorded by jj or merged heads (`lessGitReaches`, `internal/workspace/work.go`).
If the jj query for origin tag targets fails, the read fails.
Issue pods do not fetch origin tags by default, so a tag a role fetches into the clone with Git can still count as local work until the daemon's [bounded live check of origin](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) confirms it.
The daemon sends the read the final head of each of the issue's merged pull requests that the issue's record names (`store.Store.MergedHeads`), and the read leaves each such head and its ancestors out, because a squash merge leaves a pull request's final head on no branch of `origin` once GitHub deletes the branch.
A check whose merged heads the daemon cannot read from its store makes no read and declines as a read that failed.
On an ephemeral disk nothing else is kept: `$TMPDIR`, every ignored file, every file jj does not snapshot, each role's home with its Oh My Pi state, a test Postgres and the workspace's CodeGraph index go with the pod, and a kept volume keeps those of them that are on it.
To take a pod whose workspace holds such work, follow [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).

**What an operator reads.**
Each issue of `GET /legion/v1/state` carries the standing hold of its pod as `podHold`: `{reason, firstAt, at, detail}`, the hold's recorded name, the first and the newest pass of its streak, and its detail cut to its first 200 characters, absent where the record holds none.
A streak stands until a later pass of its pod ends it, or until a project release deletes the pod ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), so a hold whose `at` is long past is one that no pass has read since.
The key is absent where no hold stands: a pod the rules have not held, a pod they released, a pod whose streak a later pass ended, a pod a project release deleted, and a pod held for a reason the daemon writes to no record.
A caller whose plugin declares a contract below 246 is served every issue without the key (`withoutPodHold` in `internal/api/shaping.go`).
No operator claim route reports a release, because it changes no claim.
The log carries one line that ends each release, `outbox: released the pod of an issue no role can use; the release suspended no role`, naming the issue, the Sandbox and the state of each claim, and one line for each pass that decided at least one pod no claim owns, `unowned release: decided every pod of the project no claim owns`, with how many pods it `decided`, how many it `released` and how many it `held` for each reason.
A pass line whose `held` counts are mostly `unowned_sandbox_gone` is the ordinary state of a deployment that has released pods.
