# Releasing a pod nothing uses

The daemon ends no issue pod for idle time: the pod of an issue in the workflow stands from the issue's first role start until one of the ends in [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), whether or not a claim of the issue is live, and no timer reads how long it has been quiet.
Once a minute, on every runtime that runs a pod per issue, its pod pass (`tickIdle`, `internal/daemon/idle.go`) decides one kind of pod: the pod of a child that left the workflow while its tree runs on, which an operator's task or retry, or the controller's fresh session, built again after the child's own close.
The pass finishes that close (`workflow.LeftPodClose`, `closeLeftPods`).
A `legion.yaml` that still sets `runtime.kubernetes.idle_release` loads with a warning that the setting changes nothing, and the daemon reads nothing from the block.
The pass takes no pod while the project is paused (`paused`, [Pausing a project](pausing-a-project.md#pausing-a-project)).

**The close of a left pod.**
When a child leaves the workflow, its close stops or closes its claims and deletes its Sandbox.
Its running tree does not close that child a second time.
Once a pod built again for it has no turn in progress, no delivery waiting for a role of it and no background work reported, the pass finishes that close:
it stops each live claim and suspends the issue's Sandbox, which deletes it with the pod and the disk.
The pass queues the stops and suspension together.
If no live claim stands, it queues only the suspension.
The stop and suspension rows carry the target pod's UID and the newest turn start.
A later turn can prevent the stop or suspension from acting on that pod.
The pass excludes a child whose production check is open, even when no look of that check is open.
The close also waits while a role stop, a Sandbox suspension or a retro after the close is pending (`tree_not_live`);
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

On an ephemeral disk nothing else is kept: `$TMPDIR`, every ignored file, every file jj does not snapshot, each role's home with its Oh My Pi state, a test Postgres and the workspace's CodeGraph index go with the pod, and a kept volume keeps those of them that are on it.
For a manual copy while a pod is still available, follow [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).

**What an operator reads.**
Each issue of `GET /legion/v1/state` carries the standing hold of its pod as `podHold`: `{reason, firstAt, at, detail}`, the hold's recorded name, the first and the newest pass of its streak, and its detail cut to its first 200 characters, absent where the record holds none.
A streak stands until a later pass of its pod ends it, or until a project release deletes the pod ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), so a hold whose `at` is long past is one that no pass has read since.
The key is absent where no hold stands: a pod the rules have not held, a pod they closed, a pod whose streak a later pass ended, a pod a project release deleted, and a pod held for a reason the daemon writes to no record.
A caller whose plugin declares a contract below 246 is served every issue without the key (`withoutPodHold` in `internal/api/shaping.go`).
The log carries one line for each close the pass queues, `left pod close: queued cleanup for the pod of an issue that left the workflow`, naming the issue and the roles the close stops.
