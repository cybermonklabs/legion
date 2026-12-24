# Releasing a pod nothing uses

The daemon releases no issue pod for idle time while a claim of the issue is live: such a pod stands from the issue's first role start until one of the ends in [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod).
Once a minute, on every runtime that runs a pod per issue, its pod pass (`tickIdle`, `internal/daemon/idle.go`) decides two kinds of pod that nothing uses:

- the pod of an issue in the workflow whose every claim is `failed` or `queued`, which no role can take a turn in and which holds its reservation, 2 CPU and 8 GiB at the defaults: the release of a pod no claim owns (`workflow.UnownedPodRelease`, `releaseUnownedPods`);

- the pod of a child that left the workflow while its tree runs on, which an operator's task or retry, or the controller's fresh session, built again after the child's own close: the close of a left pod (`workflow.LeftPodClose`, `closeLeftPods`).

Each acts only once the pod has recorded nothing for the quiet period, 10 minutes, read as the newest write to any claim row of the issue.
The period is a constant of the code (`podQuietPeriod`), and no setting changes it.
A `legion.yaml` with the obsolete `runtime.kubernetes.idle_release` block loads with a warning. Remove that block from the configuration.
Neither act runs while the project is paused (`paused`, [Pausing a project](pausing-a-project.md#pausing-a-project)).

**The release of a pod no claim owns.**
It changes no claim, so each claim keeps its state, its phase, its budgets and its pending task.
It deletes the pod, the disk that pod owns, and the issue's Sandbox with the role Secrets it owns.
Where the Sandbox owns a kept volume, it deletes the pod and the Secrets the Sandbox owns, keeps the Sandbox `Suspended` with its volume, and reads no disk ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The next claim start creates a pod. A pod with a new disk provisions a workspace from the repository; a pod that remounts a kept volume reuses the workspace on it.
A start that waits for a pod built before its role waits on this release, and the next pod is built with every role.
The rule keeps the pod, and names the first of these that holds as the hold:

- a claim of the issue is live (`unowned_claim_live`), or the record holds no claim of it (`unowned_no_claim`);

- a release of the pod is already running (`unowned_releasing`);

- the issue or its tree root has left the workflow or lingers (`unowned_tree_not_live`), which makes the pod a close's to stop;

- the runtime holds no Sandbox of the issue, or holds only a kept Sandbox that an earlier release left `Suspended` (`unowned_sandbox_gone`);

- a stopped claim still records a process (`unowned_claim_process`);

- a task, notice, message or start waits for delivery to a role of the issue (`unowned_delivery_waiting`); a start that waits for its pod is none, and neither is a worker start that waits for an admission slot;

- the pod did something inside the quiet period (`unowned_not_idle`);

- the project is paused (`paused`);

- the issue is in `verifying` (`verifying`): a merged issue keeps its pod while its close waits on its checks, even with no live claim, and its close or withdrawal still cleans the pod up.

The daemon writes each hold to its hold records (`pod_holds`) but six, which the pass's log line counts and no record holds: `unowned_claim_live`, `unowned_no_claim`, `unowned_releasing`, `unowned_tree_not_live`, `unowned_sandbox_gone` and `unowned_not_idle`.
`unowned_sandbox_gone` is the word an operator reads most, and it is no fault: the release changes no claim, so every later pass reads the issue again and holds it under that word, once a minute, until a start makes a claim of the issue live or the issue leaves the workflow.
The runtime answers a kept Sandbox that carries the release's record `legion.dev/secrets-released` as absent (`IssueSandbox`, `podimage.go`), so the pass does not release it again.

A start or turn after the release's mark cancels the teardown (`overtaken`), as does loss of authorization (`unauthorized`).
The release binds the pod's UID at the decision. If the runtime holds a different pod at teardown, the release is cancelled as `overtaken`.
Once the store marks the release committed under the pod's launch turn, no cause cancels it, and every start of a role of the issue waits for the teardown (`CommitIssueRelease`, `internal/store/issue_release.go`).

**The close of a left pod.**
When a child leaves the workflow, its close stops or closes its claims and deletes its Sandbox. Its running tree does not close that child a second time.
Once a pod built again for it has had no turn in progress, no delivery waiting for a role of it and no background work reported for the quiet period, the pass finishes that close:
it stops each live claim and suspends the issue's Sandbox, which deletes it with the pod and the disk.
The pass queues the stops and suspension together. If no live claim stands, it queues only the suspension.
The stop and suspension rows carry the target pod's UID and the newest turn start. A later turn can prevent the stop or suspension from acting on that pod.
The pass excludes a child whose production check is open, even when no look of that check is open. The close also waits while a role stop, a Sandbox suspension or a retro after the close is pending (`tree_not_live`);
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
The key is absent where no hold stands: a pod the rules have not held, a pod they released, a pod whose streak a later pass ended, a pod a project release deleted, and a pod held for a reason the daemon writes to no record.
A caller whose plugin declares a contract below 246 is served every issue without the key (`withoutPodHold` in `internal/api/shaping.go`).
No operator claim route reports a release, because it changes no claim.
`outbox: released the issue's pod` names the issue, the Sandbox and the state of each claim.
`unowned release: decided every pod of the project no claim owns` counts the pods the pass decided, released and held for each reason.
A pass line whose `held` counts are mostly `unowned_sandbox_gone` is the ordinary state of a deployment that has released pods.
