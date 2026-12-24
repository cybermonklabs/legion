# Idle release

## Actor runtime

With `runtime: actors`, quiet time can suspend an admitted issue without
stopping its roles or deleting its actor. The daemon uses the actor runtime's
quiet period (10 minutes by default). A turn, due task or local background job
keeps the actor running. Local changes do not hold a suspend: the memory and
volume are retained.

The daemon records the transition before closing turn admission. Each role
ends its own Envoy registration and hands back its claims before the launcher
freezes it. A wake received before the suspend call aborts the transition. A
wake that arrives during or after the call resumes the same actor. The daemon
refreshes credentials before thawing. The roles reconnect and ask for their
claims without displacing a new holder. Catch-up reads waiting Envoy mail
subject to its 72-hour retention.

## Kubernetes runtime

An issue pod that no role is using is released: the daemon ends it and starts another at the next wake for one of its roles.
A pod qualifies once it has had no turn in progress and no turn due for the idle period, `runtime.kubernetes.idle_release.idle_minutes` (10 minutes by default).
A turn is due when the next phase reminder of a phase worker that owes its phase falls inside the idle period:
the worker's session reports when its next reminder timer is due, and the daemon reads from its own record whether the claim owes its phase, by the rule the owed route reads (`record.PhaseOwed`), of the run and the entry the claim serves as that route reads them (`Claim.ServingAt`, `internal/supervise/machine.go`).
The reminder keeps no phase of its own: when its timer is due it asks the daemon what the claim owes (`POST /legion/v1/claims/owed`), and it reminds only when the answer says the claim owes work.
A reminder then carries the task the daemon records for the claim's step (`POST /legion/v1/claims/task`) where the daemon records one, so a worker that never received its task is given it again.
When the answer is that the claim owes nothing, the timer sends no reminder and clears the next reminder the session reports, so that reminder holds no pod.
When the read fails or gets no answer within 3 seconds (`OWED_READ_BOUND_MS`), the timer sends no reminder and arms the next one at the reminder's interval, whose time the session reports, so the claim is asked again; while the daemon cannot answer, that reported reminder holds the pod of a claim that owes its phase.
The agent of a retro after a close is reminded too, since the answer says it owes that retro, but its reminder holds no pod: its issue is done, so it owes no phase, and it is released once its turn ends and woken by a message to its role.
An architect's timer asks the daemon for the task it records for the architect, an open acceptance's owner step, and its reminder holds no pod either, since an architect owes no phase.
The daemon sends no task on its own to a worker that goes quiet: the reminder above, which asks for the claim's current task (`POST /legion/v1/claims/task`), is what gives such a worker the task the daemon's record holds, the task delivery the claim holds or else the phase's resume task.
`worker_silence_minutes` (30 minutes by default) bounds only what the daemon names and measures: the controller tick's list of silent workers, the stalled-tree measure, and the backstop of a released architect at an acceptance (below); none of them sends a worker a task.
A phase worker whose phase is open is reminded five minutes after a turn that did not complete it (`reminderMs`, `packages/pi-shared/src/stall-limits.ts`), a turn that ended with background work of its own still running included; that work's result wakes the session sooner.
A worker whose declared wait stands (`declare_wait`) is not reminded until the wait ends, so of the workers in an open phase only one that declared what it waits on is released.
Each live claim of the pod must also have reported to the daemon, after its last turn, that it runs no background work.
A background task or job of the worker's own that has ended counts as background work until its result has reached the worker's conversation, since that result can start a turn of its own in the issue's working copy.
On Claude Code that is a backgrounded command or a background subagent, until the `<task-notification>` prompt naming it, a `TaskStop` of it, or ten minutes after a `Stop` first no longer listed it (`UNREPORTED_TASK_BOUND_MS`, `packages/claude-envoy/src/background-tasks.ts`), whichever comes first.
A turn that ends in a `StopFailure` or an operator's stop carries no task list, so a task owed there, and the background work that turn end keeps for a tool call it saw, hold until a later `Stop`, the task's notification, or two hours, the longest a backgrounded command may run in Claude Code 2.1.311 (`UNLISTED_TASK_SAFETY_BOUND_MS`).
A background workflow or a remote subagent is not followed this way.
On Oh My Pi it is any job, until the job manager no longer lists it among the results it owes (`delivery.pendingJobIds`).
Neither the pod's image nor its claims' plugin contracts hold it: a pod on another image than the configuration names, a pod with a live claim on another plugin contract than the daemon's, Oh My Pi or Claude Code, and a pod with any other drift that drains are released as any other idle pod, and the issue's next pod is built from the configuration then, on the configured image ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The daemon must still read the pod's image, and holds the pod under `image` where it cannot: no Sandbox, no pod, a pod that is not the Sandbox's own, an ended pod, an issue key no Sandbox name can be built from, or a failed read of the runtime's store.
The pod of a root that waits on a person's answer in `awaiting_person` is kept until that answer comes; its children are not.
A pod held past the idle period is held for one of those reasons, and the daemon records which one.
One more reason holds a pod that is otherwise idle: its workspace holds work that no branch or tag on origin holds, which the release's first act reads (`unpushed_work`, below), or that act could not read the workspace (`workspace_unread`).
For the no-reader case, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
A project's pause holds a pod too, under `paused` or `pause_held` ([Pausing a project](pausing-a-project.md#pausing-a-project)).
An open look of the production check of an issue in `verifying` holds its pod until the look's report or its bound, under `check_look_open`, unless a pause holds the pod first.
Both idle release rules keep a merged issue's pod while the issue is in `verifying`, even after its last role stops.
The hold is `verifying` when no earlier hold applies.
The issue's normal close or withdrawal still cleans up the pod.

The daemon releases a pod for a second reason: no claim of the issue is live at all, which leaves a pod no claim owns.
A claim is live while it is not `failed`, not `retired` and not `suspended`, so an issue whose claims have all stopped holds a pod in which no role can take a turn
— a root whose architect failed after three launch failures, for example, which holds its 2 CPU and 8 GiB at the defaults until the issue closes.
The daemon releases that issue's Sandbox once the issue has had no live claim for the same idle period, `runtime.kubernetes.idle_release.idle_minutes` (10 minutes by default), measured as the newest write to any claim row of the issue.
This release runs the first act through the pod's launcher, since no role's shim runs, and the third act below, and not the second: it deletes the pod, the disk that pod owns and the issue's Sandbox with the role Secrets it owns.
Where the Sandbox owns a kept volume, it deletes the pod and the Secrets that the Sandbox owns, the provisioning Secret and one role Secret for each role of its pod, and keeps the Sandbox, `Suspended`, with its volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
It changes no claim, so each claim keeps its state, its phase, its budgets and its pending task.
It deletes the disk only after a read of the workspace found nothing that no branch or tag on origin holds.
No role process runs in that pod, so the pod's launcher makes the read, with the count a role's shim makes, in its own namespace as [Contract discipline](contract-discipline.md#contract-discipline) describes: the release queues that workspace check first, and the teardown waits for it.
A read that finds work keeps the pod (`unowned_unpushed_work`), and so does a read that cannot be made (`unowned_workspace_unread`), such as one that runs out of time or one the launcher refuses.
For a launcher that does not support the read, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
The issue's architect, the one that owns the issue (the notice route walks up the tree), gets one `workspace-kept` notice for each pod kept so, naming the state of each claim of the issue and what the read found; where that architect will not hold its role again (its claim failed, or its tree lingers or has closed), the project's controller gets the notice instead.
The no-reader case has the notices described in [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
A read that found work holds the pod until a start or a turn of a claim of the issue after that read, and the read the release then makes finds nothing; until the runtime holds another pod for the issue; or until the issue or its tree leaves the workflow or lingers.
A failed read holds it the same way, and is also asked again after an hour.
The daemon pushes and saves nothing.
A start or a turn of a claim of the issue after the release's mark cancels the teardown, so a read a later turn could make stale deletes nothing.
Where the Sandbox keeps a volume the issue's next pod mounts, the release deletes no disk, and it reads nothing.
Before any read, the rule reads the decline of the issue's idle release:
where the last read that could read the workspace found a commit or a change that origin does not hold, and the pod is the one that read was made in, the rule keeps the pod (`unowned_unpushed_work`), since its disk holds that work.
A start of a claim of the issue, or a turn of one, after that read ends the hold, in whichever pod it ran, since the role can have pushed the work; the release then has the launcher read the disk before it deletes anything, and a read that finds the same work keeps the pod again.
A start inside the idle period therefore finds the workspace as the stopped roles left it, in the pod that is still there, unless that pod was built before the starting role ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), and a start after the release provisions the workspace afresh from the issue's pushed branch, except on a kept volume, where it finds the workspace as the stopped roles left it.

The daemon records these reasons for keeping an unowned pod past the idle period:
a claim of the issue still records a process (`unowned_claim_process`), a suspension that holds — the operator's or the controller's — is over a claim (`unowned_operator_suspended`, a name that says the operator's alone and stands for both), a task, notice, message or start waits for delivery to a role of the issue (`unowned_delivery_waiting`), a decline or the launcher's read says the disk holds unpushed work (`unowned_unpushed_work`), and the launcher could not read the disk (`unowned_workspace_unread`).
For the `unowned_workspace_no_reader` hold, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
The daemon also records `paused` and `verifying` for unowned pods.
A start that waits for its pod is not itself a hold.
Without another reason to keep the pod, the daemon releases it after the idle period and the role starts in a new pod.
A project's pause also records `unowned_pause_held` while that pod is still needed, which [Pausing a project](pausing-a-project.md#pausing-a-project) defines, or while an update round is open over the pod (`UnownedPodRelease`, `internal/workflow/idle.go`).
A held pod whose claim is live or queued is answered `unowned_claim_live` first, which writes no record, and one whose claim records a process is recorded under `unowned_claim_process`.
The daemon records a pod that is not held, and that this rule would release while the project is paused, under `paused` ([Pausing a project](pausing-a-project.md#pausing-a-project)).
Once nothing keeps a held pod under `unowned_pause_held`, the rule decides it as any other pod no claim owns, with one more step in the read.
The launcher reads every visible jj commit and every Git ref outside jj's own of the disk, not only the work the ordinary workspace read counts ([Pausing a project](pausing-a-project.md#pausing-a-project) says what that read counts).
A launcher that cannot make that read, as on an older worker image, keeps the pod as one that could not read the disk (`unowned_workspace_unread`).
For launchers that do not support the read, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
The rule answers six reasons more, which the daemon counts in the per-pass line of its log and writes to no record:
the issue's Sandbox has gone already (`unowned_sandbox_gone`), the issue or its tree root has left the workflow or lingers (`unowned_tree_not_live`), a release of the pod is already running (`unowned_releasing`), a live claim holds the pod again (`unowned_claim_live`), the record holds no claim of the issue at all (`unowned_no_claim`), and the pod did something inside the period (`unowned_not_idle`).
`unowned_sandbox_gone` is the word an operator reads most, and it is no fault.
It also names a kept Sandbox that a release left `Suspended`, which runs no pod and owns no Secret.
The runtime answers a `Suspended` kept Sandbox that carries the release's record `legion.dev/secrets-released` as absent (`IssueSandbox`, `podimage.go`), so the rule does not release it again at each pass.
A `Suspended` kept Sandbox that carries no such record can still own its Secrets: a launch that failed after it wrote them leaves it so.
The rule releases such a Sandbox once.
That release deletes its Secrets, keeps the Sandbox with its uid and writes the record, and the next pass holds the issue under `unowned_sandbox_gone`.
The runtime also answers absent a Sandbox whose stored object carries a `deletionTimestamp`, for as long as it does, and, from the moment the API server answered this runtime's write until the runtime's store of Sandboxes shows it, one its own delete has taken and a kept Sandbox its own release has just written `legion.dev/secrets-released` on (`IssueSandbox`, `podimage.go`).
The release learns from the API server that its write is done, and the store learns it only when the watch delivers it, so without that answer the pass after a release can read the Sandbox as it was and release the pod a second time.
Nothing takes a released issue out of the list the pass decides, because this release changes no claim, so the rule reads every issue whose pod it has taken on every later pass and holds it under that word, once a minute, until a start makes a claim of the issue live, which builds its pod again, or the issue or its tree root leaves the workflow or lingers.
A pass line whose `held` counts are mostly `unowned_sandbox_gone` is the ordinary state of a deployment that has released pods, and the two numbers to read beside it are `decided` and `released`.
A suspension that holds keeps the pod because it is one that the daemon never ends by itself (`RuleMayResume`).
Its holder ends that pod, or a resume or a stop that outranks the holder does: resuming the agent starts the role in the pod that is still there where that pod was built with the role, and stopping it retires the agent and leaves the issue to this rule.
Where a start waits for a pod such a suspension keeps, one built before the start's role, the project's controller is told once for each streak of that hold, with who suspended the claim (a `pod-wait-held` notice, `releaseUnownedPod`).
The notice is queued in the transaction that records the pass's hold, which opens the streak, so a write the store refuses leaves neither, and the next pass writes both again.

The daemon also closes the pod of a child that has left the workflow while its tree runs on, which neither release takes.
The child's park or close is its one close:
it suspends or closes each claim of the child and deletes the child's Sandbox, and nothing of its running tree closes it again.
An operator's resume, task or retry and the controller's fresh session start a claim without reading the standing of its issue, so a claim of such a child can run again after that close, in a pod built again for it.
Once that pod has had no turn in progress, no delivery waiting for a role of it and no background work reported for the idle period, the idle pass finishes the close (`workflow.LeftPodClose`):
it suspends each live claim for the daemon, which keeps the claim's session, and suspends the issue's Sandbox, which deletes it with the pod and the disk.
Where a live claim stands, the pass first queues the workspace check alone, through that role's shim, as the idle release reads it:
a read that finds nothing origin does not hold queues the stops and the suspension, and a read that finds work, or fails, records a decline and keeps the pod under `unpushed_work` or `workspace_unread`, with the role told once, as below.
For a read that finds no reader, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
While that check waits on the lane the pass holds the pod as its own act under way (`releasing`), which no record counts.
The pass over the pods no claim owns does the same for such a pod whose claims have all stopped, which no pass decided before, with the read made by the pod's launcher, since no role runs to read through:
the pass queues that workspace check alone, and a clean read queues the Sandbox suspension, fenced on the newest turn start the pass read, so a turn after the read leaves the suspension without acting.
A read that finds work, or cannot be made, keeps the pod, as the release of a pod no claim owns keeps one (`unowned_unpushed_work`, `unowned_workspace_unread`), and tells the issue's architect once for the pod (`workspace-kept`); so does a decline on record that says the disk holds work.
For the no-reader case, including its notices, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
A child whose Sandbox the runtime does not hold, which is nearly every such child, is passed over with no line and no record.
A pause keeps the pod (`paused`, `pause_held`), and so do a stopped claim that still records a process (`unowned_claim_process`) and an operator's suspension (`unowned_operator_suspended`).
Every other pod of an issue that has left the workflow, or whose tree lingers, is held as `tree_not_live` while its close is still to come or still running:
a lingering tree is closed when its linger ends, a root that has left the workflow has had its tree's close already or belongs to the operator, and a role stop or a Sandbox suspension of the issue that is still queued is that close at work.
A member of a lingering tree that stands in verifying is the one exception to the first: the linger spares its production check's worker and its retro's agent and suspends nothing of a pod it spared a claim in, and the member may stay in verifying after its check closes, after a fail, a check closed as not run, or a pass beside a check that has none.
So in a tree inside its linger, the close of the member's last open check queues its Sandbox's suspension where no retro of it is still open (`checkClosed`, `internal/workflow/check.go`), and the report or the bound of the member's retro closes its agent's claim and queues the suspension where no check of it is still open (`finishRetroAfterClose`, `internal/workflow/retro.go`).
No pass lists such a member once its claims have all stopped, and without those suspensions a pod a look woke after the linger began stood with nobody in it until the linger ended.
An open look of the issue's production check holds the pod as `tree_not_live` too, until the look's report or its bound.
Between looks, an open check on a done issue or lingering tree leaves the pod to the ordinary idle release, except while the issue is in `verifying`.
Where only that open check makes the pod the release's, the release keeps the pod while the operator or the controller holds a suspension over any claim of it (`unowned_operator_suspended`), as this pass keeps it.
The close of the issue's last open check keeps its own cleanup: it closes the checking claim, unless a retro after the close uses that role, and queues the Sandbox suspension (`checkClosed`, `internal/workflow/check.go`).

A release is three acts, in this order, and the daemon gives it an id (`issue_releases.id`) that its mark carries:

- the release reads the workspace through a live role's shim (the `workspace-work` frame, the read a pod update round makes too), and declines unless the workspace holds nothing that no branch or tag on origin holds (below).
  Where a stop of a project's pause covers the pod, the release reads it through the pod's launcher instead, with the read of every head of its disk, and its ordinary decline tells nobody, while a read that finds no reader tells the architect and the controller (`idleReleaseRows`, `internal/daemon/idle.go`; [Pausing a project](pausing-a-project.md#pausing-a-project); [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read));

- each live claim of the pod is suspended with a source of its own, `released` (`supervise.SuspendedByReleased`).
  That source keeps the claim's phase, its place in that phase and the task it holds, which every other source but the two that hold (the operator's and the controller's) and the project release's retires (`SuspendSource.RetiresPhaseTask`), and the boot's resume by rule passes it over (`booted`, `internal/workflow/resume.go`).
  A wake starts a released claim again, and two other steps do too, both below: admission's pass, for a claim that stands behind the entry its phases row names, and the first boot of this release, for each merger that the `awaiting_merge` cutover left stopped (`cutoverMergerRepair`).
  Once the runtime's stop of a claim's process has returned, the daemon deletes that session's Envoy registration with the clean stop ([Liveness rules](liveness-rules.md#liveness-rules)), so the listener reads the session `gone` at once, and a message to the session or to its role raises the wake.
  The exception is the daemon's own informational role message to a released role (`outbox.roleMessage`: the copy of a head's settled checks it sends to a role that settlement did not wake, a design gate's move, an approved round stuck on its merge state): the daemon does not publish it, so it raises no wake.
  A release that lands between the daemon's read of the claim and that publish is refused `holder_lapsed`, and the refusal wakes the role all the same.
  A role message that a project's pause held for a role that a pause stopped is not such an exception: the daemon publishes it after the resume, and that publish wakes the role ([Pausing a project](pausing-a-project.md#pausing-a-project)).
  An Envoy direct message to the session raises the wake, and the listener stores it for the stopped session, which its known-session store holds for 30 days: the answer says `state: stopped`, and the woken session reads the message.
  Until the listener's reaper frees the role claim, 5 to 10 minutes after the release, a message to the role's topic is answered `202`, kept with `kept_reason: holder_lapsed` and `holder_state: gone`; after that, it is answered `202` and kept with `kept_reason: unclaimed`.
  One sent with `keep: false` is not kept: it is answered `404` with `holder_lapsed` while the claim stands, and `404` with `unclaimed` once the reaper has freed it.
  A person's targeted Dispatch message to the session is recorded `queued`, and its card says so.
  The listener stores it for a session its known-session store holds.
  For a session that neither the listener's registry nor that store holds, Dispatch publishes the message on the session's agent subject itself.
  A copy on the session's agent subject (a person's answer, comment or message that a Dispatch claim routes there, or the targeted message Dispatch published there) stays in the stream: the listener finds no record of the session, waits once for its agent wait (`ENVOY_UNPLACEABLE_RETRY_WINDOW`, 60 seconds), and then reports the wake, and the woken session reads the copy;

- the issue's Sandbox is set `Suspended`, its pod is waited out, and the Sandbox and the role Secrets it owns are deleted (`ReleaseIssue`, `internal/runtime/sandbox/issue_suspend.go`), as an issue's stop deletes them ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
  A Sandbox that owns a kept volume is the exception: it stays, `Suspended` and with the same uid, and the release deletes the Secrets it owns, the provisioning Secret and the role Secret of each slot of its pod: Legion's six and each other slot the stored template still names, a plan agent's slot and the launching claim's own slot among them ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
  The release then logs `sandbox runtime: released the issue's pod and kept its Sandbox, which owns the issue's kept volume, Suspended; deleted the Secrets that the next launch writes again`.
  A teardown that finds no Sandbox of the issue to release, one another hand deleted after the release was marked or a kept Sandbox an earlier release already released, takes nothing and says so (`ReleaseIssue` answers false).
  The release of a pod no claim owns then logs `outbox: the release found no Sandbox of the issue to release and released nothing` in place of its release line and records no release; it still ends the pod's hold under a pause, runs the end of the pod and clears the release's mark.
  So a Sandbox another hand deleted after the release was marked leaves no release record, though its pod went away.
  Took nothing is a fact of the release and not of one attempt of its teardown: the daemon's teardown notes `reached` on the release's mark (`issue_releases.teardown`) from the runtime's callback, just before the runtime's first write to the Sandbox, so a retry of a teardown whose earlier attempt took the pod and then failed, or whose daemon stopped, before its record finds no Sandbox and still records the release once.
  The rule, how the note is written and the one window in which a retry records a release that no attempt made are stated on `store.ReleaseTeardown` (`internal/store/issue_release.go`).
  The column defaults to `reached`, and only this release's own mark insert writes the empty note, so a mark this release did not write reads `reached`: one standing when the migration (`20261124143026_issue_release_teardown.up.sql`) ran, and one that a daemon still on an earlier release writes after it, a daemon of another project that shares the database or the daemon of a rollback.
  That daemon recorded a release whatever its teardown found, so a teardown it began is recorded as before.
  The idle release logs its release line and records its release either way, because its stops suspended the roles that a wake brings back, and that wake is measured against the release's record.
  Either release records itself once: the record names the release's mark (`pod_releases.issue_release_id`, one record per mark), so a teardown that recorded its release and then failed, or whose daemon stopped, before it cleared the mark runs again and takes the record it already wrote.
  Its release line follows the record, and a teardown whose record was already written logs no second line.
  A record that cannot be written fails the teardown before its later steps: the mark stands, the row runs again on its backoff, and the attempt whose record lands logs the release line.

A teardown whose record cannot be written runs again on its backoff until 15 minutes after the release's mark (`issue_releases.marked_at`), the same bound a listener's wake report waits for a release.
The first attempt at or past that bound gives up on the record and finishes its later steps as after a record: it ends the pod's hold under a pause, runs the end of the pod and arms the idle release's backstop.
Its last write, in place of the clear of the mark, settles the wakes taken while the release stood, writes no release record, queues the worker lane's `release` event of each session the release suspended, as the record would have, and clears the mark, all in one transaction, so no wake is taken between the settle and the clear; the starts and messages that the release held then run.
The `release` events go under a savepoint of that transaction: the record may have failed for want of them, so a queue that fails is rolled back alone, and the rest of the settle commits.
Once that transaction commits, the daemon logs one line at ERROR, `outbox: the record of a release could not be written within 15 minutes of its mark; the teardown finishes without it and clears the mark, the release records hold no row of this release, and each wake taken during it starts once`, with the fields `issue`, `release` (the id of the release's mark, `issue_releases.id`, which no row holds by the time of this line: the transaction before it cleared the mark, wrote no pod release and paired each wake with release 0) and `error` (the write's error).
Where the `release` events could not be queued, a second ERROR line follows it, `outbox: the worker lane's release events of a release whose record could not be written could not be queued either; the lane holds no release of its sessions`, with the fields `issue`, `release`, `pod` and `error` (the queue's error).
An attempt whose later step fails before that last write logs no such line and leaves the mark: the row runs again, and its next attempt, still past the bound, writes the record, or gives up again where that write fails again.
A wake taken while the release stood keeps its one start, which brings its role back once in the new pod, and the role's next wake starts it no second time; its resume is recorded against no release (`pod_resumes.release_id` 0), as the first wake of an issue is, so the stranded report leaves it out and the stuck warning still reads it (`SettleUnrecordedRelease`, `internal/store/release_records.go`).
A role that a project's pause stopped before such a release is told at its next wake that its pod was released, as after a recorded release: the moment the teardown gave up is kept in place of the record (`pod_release_give_ups`), and the two reads that weigh a pause's stop against the issue's newest release read it (`StoppingPauseTx` and `StoppedByAPause`, `internal/store/pause_stops.go`), so a role message that the pause held for that role is no longer owed either.
The close of a resume whose pod went away reads it too (`ClosePodGoneResume`, `internal/store/wake_take.go`): it closes a role's resume written before the give-up, as it closes one written before a recorded release, so the role's next wake takes its own.
No other read counts it as a release: the newest release a wake pairs with (`LatestPodRelease`) and the release measurements read `pod_releases` alone.
The line means that every attempt to write the release's record failed, the last at or past 15 minutes after the mark: a teardown that reached its record only after that bound, because its role stops or its runtime steps took that long, gives up at its first failed record.
The release records count one release fewer than the daemon made: read its `error` and fix the database before the next release.

The pod's disk goes with the pod, as at every other end of a pod, and a released issue leaves nothing in the namespace: no Sandbox, no pod and no volume claim.
A kept volume is the exception: a released issue whose Sandbox owns one leaves that Sandbox, `Suspended`, and the claim of its volume, and no pod and no Secret.
Each role's session stays where it was, a row in the session database ([Selecting the store](selecting-the-store.md#selecting-the-store)), and the wake resumes each role in its own session.
A release moves no issue and ends no phase.

A wake brings the pod back and resumes, in its own session, each role the wake is for.
The wakes are these:

- a phase start, task, backward move, notice, merge-forward message, hook prompt, phase-ended message, kept prompt to an agent of a task, merge-queue removal message, production-check look or slot resume the daemon has for a role of the pod, a notice for a released sub-architect included, which stays that notice's owner;

- a CI settlement the daemon records for the head of the issue's pull request, while a phase worker of the pod has its phase open (the Envoy listener's settlement fact: the daemon reads no check run of its own, and its own reads of a pull request run at the moments [Running Legion](https://cybermonklabs.github.io/legion/legion/running-legion/) names).
  While the issue stands in `accepting`, which no worker holds, the settlement wakes the architect that owns the acceptance instead: the issue's own architect while its claim holds its role, a released claim included, else the nearest one above it whose claim does, else the tree root's; its task names the settlement, the pull request and the `sign_off` or move back it owes, and the architect gets no `CI settled` role message of it.
  One head can settle more than once as its checks finish, and each settlement wakes a released pod at most once;

- a message published to the role topic of a role of the pod, which the Envoy listener reports to the daemon, one sent with `keep: false` included.
  A message that Envoy kept for the role reaches the woken role, for one hour after Envoy kept it: until the `kept_until` its publish answers with.
  If the role is not back inside that hour, Envoy drops the message, and when the publish named a sender session, Envoy sends that session a message that names it, unless it dropped it more than an hour late.
  A publish through Envoy's API (`POST /v1/messages/publish`) that names no sender session is not kept: Envoy answers it `404`, since nothing could tell its sender if the copy expired, and it still wakes the role.
  Envoy can also keep a copy without a sender session from a direct role-subject publish, a takeover of unread messages, or a Dispatch message or comment mention sent as the role moves to a new live holder.
  While a kept message has at least 20 minutes of its hour left and no live session holds the role, the listener's sweep reports it again every five minutes.
  A message that Envoy did not keep, such as one sent with `keep: false`, does not reach the woken role, and its sender must send it again.
  The daemon sets `keep: false` on each of its publishes but three, a hook prompt, a phase-ended message and a kept prompt to an agent of a task, which it publishes with `keep: true` and no sender session (`publishKeptToRole`, `internal/daemon/kept_role_message.go`), so Envoy keeps none of them for a role with no live holder and each one's outbox row keeps it instead.
  Its informational role messages to a released role (`outbox.roleMessage`, above) are neither published nor sent again, so they wake nothing and no next try reaches the role, except one that a project's pause held for a role that a pause stopped, which it publishes after the resume and sends again until the role's session holds its topic ([Pausing a project](pausing-a-project.md#pausing-a-project)).
  Its other messages to a role (a notice, a hook prompt, a phase-ended message, a kept prompt to an agent of a task, a merge-queue removal message, a merge-forward message) wake a released role themselves before they publish (`wakeForDelivery`, `internal/daemon/delivery_wake.go`, the first bullet).
  While the wake pacing holds such a resume for its turn, the claim reads `launching` with no process, and each of these messages waits rather than publishing, because a kept copy's hour runs from its publish and can end before the pod starts.
  It looks again at its turn or five minutes later, whichever comes first, so a park that ends early, through an operator's resume or a restart, delays the message by five minutes at most.
  A hook prompt, a phase-ended message or a kept prompt to an agent of a task is then published once the resume has launched, while the woken session has not claimed its role yet, so Envoy answers it `404`, and its row tries again on its backoff until the woken session holds the role and takes it; a merge-queue removal message and a merge-forward message wait the same way until the woken session holds the role.

  - A role-marked send with no sender session can find no live holder and no Legion daemon that takes it.
    Envoy keeps nothing, raises the role's wake, and returns `404 role_not_kept`.
    The corresponding publish refusal does not carry the code.
    Dispatch retries a refused message or comment mention under its original key within an hour of the attempt's creation.
    Later events on the kept lane can arrive first, and separate retries can arrive out of order.
    After the hour, a refusal records the listener's reason on the failed attempt.

  - A kept copy that names no sender session and that Dispatch does not answer for can end without notice.
    This can happen at its hour, on a delivery-mode refusal, or at a terminal key conflict.
    The walk logs at ERROR and increments `envoy_role_kept_expired_unaccounted_total`.
    Only the hour-end drop also increments `envoy_role_kept_expired_total`.

  - A hook prompt's row waits while its role is being woken: its claim is released and its issue is still in the workflow with a tree that does not linger, so the row's own attempt wakes it, or its claim is launching under that wake or under the wake pacing's hold.
    Otherwise it waits for one hour from the later of the hook's firing and the role's last ready, so a released role of an issue that has left the workflow gets no wake, and its row ends at that hour; a role whose claim failed or was retired is never published to, and the row ends at once.
    The waiting row holds the pod from idle release only while its role has a claim on the issue that runs, is starting, or was suspended by an idle release, which the row's own first attempt wakes.
    A row whose role has no claim, or whose claim was suspended for any other cause, holds no pod: such a role comes back only by a start or a resume, the operator's or the controller's, or, for a claim the project release stopped, by the boot's start, and each brings a pod of its own; the hour does not end the row of a role the project release stopped while that start is coming.
    Either way the row tries again about once a minute on its backoff, so a role that does not come costs about 60 attempts in the hour, and Envoy answers each with a `404`, a WARN request line naming the outcome `role_no_source_session`, a refusal exception and a role wake report.
    The row is kept in the daemon's own database, so a daemon that restarts inside the hour delivers the prompt to a session that holds the role after the restart, and ends it at the hour otherwise.
    An ended prompt is named in a comment on the issue that says, for each prompt, the hook, the move back the prompt was for, why it was not delivered and its words, and that no session received them.
    That comment is held for one hour from the first such end, and every prompt to the same role on the same issue that ends in that hour is added to it, so a role that is not coming gets one comment an hour; the held comment is the outbox row itself, so a restart of the daemon inside the hour adds to the same comment.
    The prompt that opens such a comment also sends the issue's architect a `hook-prompt-undelivered` notice, which names the hook, the role, why, and when the comment posts, so a role that is not coming makes one notice an hour as well.
    A listener of an earlier release kept a hook prompt for the role's next holder and answered `202`, and the row ended there.
    A daemon of an earlier release ends the row at the `404` of a listener that refuses the keep, so the prompt is lost: the daemon that waits ships to every deployment that publishes to the listener before that listener does (`scripts/e2e/hook-prompt-two-builds.sh` proves both outcomes).
    Before a listener pin moves to that listener, run `packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> <commit>` with the commit that carries the waiting daemon, and move the pin only when it prints `GATE OPEN`: it reads each project's pinned daemon image in the deployment's stack and opens only when every one holds that commit.

  - A phase-ended message, which tells a parent's worker that the admission pass ended its phase, is published with keep and names no source session as a hook prompt is, so the listener that refuses such a keep answers it `404` too.
    Its row waits the same way, for the same hour and under the same pod-hold rule, and reaches a session that holds the role inside it.
    At its end it finishes with the log line `outbox phase-ended message finished undelivered: no live session holds the role` and a reason, and with no comment on the issue, since the role's next task from the daemon names its phase anyway.
    A listener of an earlier release kept the message on the role's kept lane for the role's next holder, and the row ended there.

  - A kept prompt to an agent of a task is published with keep and names no source session as a hook prompt is, to the claim of the worker on that agent's step, so the listener that refuses such a keep answers it `404` too.
    The workflow writes one for an attestation: the attested head of an input task to the implementation task that reads it, and a rejected review to its reviewer or to the implementation tasks it failed.
    Its row waits the same way and for the same hour, and reaches a session that holds the role inside it.
    It holds the pod from idle release only while the claim it carries runs, is starting, or was suspended by an idle release, which the row's own first attempt wakes.
    That claim is the one the prompt is published to, which can be another role's, as the planner's can work the implementer's step, and a later change of the role's run, such as a new generation's, does not move it.
    At its end it finishes with the log line `outbox cap prompt finished undelivered: no live session holds the role` and a reason, and with no comment on the issue.
    A listener of an earlier release keeps the prompt on the role's kept lane for the role's next holder, and the row ends there.

  - A hook prompt, a phase-ended message or a kept prompt to an agent of a task held by a project release waits unrun until the daemon's next boot and spends no attempt, and nothing ends it while the release holds it ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)).
    At that boot, a row for a role the release stopped and the boot starts again waits for that start until its session holds the role again; the hour cannot end it while that start is coming, and then runs from that session's ready.
    A row for any other role is counted from its making (the hook's firing, the phase's end or the prompt's writing), or from the role's last ready, as above, the release's time counting toward its hour, so one whose hour passed during the release ends at its first attempt after the boot.

- a message sent to the agent subject of a released session: an Envoy direct message, a person's answer, comment or message that a Dispatch claim routes to that session, or a person's targeted message that Dispatch queued on that subject itself because no store of the listener's held the session.
  A message that Envoy or Dispatch stored reaches the woken session from its own consumer, for 72 hours after it was stored.
  A message that neither stored, such as a direct send that Envoy refused, does not reach it, and its sender must send it again;

- a message published on a topic a released session follows, where the Envoy listener reports such messages.
  A shared listener reports a `followed_topic` wake to the daemon with the session ID and the message's subject, at most once per session and subject in each five-minute interval.
  If the session's interest row still names an edge listener, a message on a followed topic can wake it only after the reaper stops that row.
  Envoy keeps the released session's own subscriptions for 30 days after its last registration.
  When the session resumes, its own consumer delivers that message and every other message published on those topics while it was away, for as long as the stream keeps each message (72 hours).
  An earlier listener reports no followed-topic wakes, so the backstop remains a phase worker's guaranteed wake for this wait;

- the backstop, `runtime.kubernetes.idle_release.backstop_minutes` after the release (60 minutes by default), for each phase worker of the pod whose phase is open.
  It stands in for a wait that raises no event of its own, such as polling a deploy run or a Kubernetes Job whose status is not published to Envoy.
  An architect gets no backstop, since every wake of an architect is a daemon task or notice, a message, or a CI settlement of an issue it owns in `accepting`, with one exception: the issue's own architect, while the issue stands in `accepting` and the release left its claim released (`armOwnerBackstop`, `internal/daemon/wake.go`), since no plugin runs in a released pod to ask the daemon for the step it owes.
  Its fire tells it the acceptance and wakes it only where it is silent past `worker_silence_minutes` since the latest of its last step, the start of the acceptance's run and the end of the run's last `owner-step`, and otherwise arms the backstop again for the end of that bound (`ownerBackstopFired`, `internal/workflow/owner_acceptance.go`).
  Nor does a phase worker that owes its phase nothing: its completion of the phase's entry is recorded while the issue stays in the phase, a merge forward holds it, its merged pull request finished merging, it is behind that entry or still serves an earlier run, by the rule of the daemon's answer of what a claim owes (`record.PhaseOwed`, read by `armBackstops`, `internal/daemon/wake.go`).
  Such a worker is OSSV-732's reviewer, whose approval stood while GitHub held the merge for a code-owner review; a backstop would wake it every `backstop_minutes` to do nothing.
  Any work such a worker gets later comes as a task or a message of the daemon's, which wakes the pod once it is sent: admission's owed-entry repair sends the entry's task to a worker behind its entry that holds no task of the issue's run and phase that no turn has confirmed.
  The exception is a task of news alone (`NewsOnly`), the second kind below.
  Two kinds of worker that owe their phase nothing still get the backstop (`getsBackstop`):

  - The first is one that holds a task of the issue's run and phase that no turn has confirmed, of that entry, of an earlier one or of no entry, while it is behind its entry or still serves an earlier run of the issue, unless its completion is recorded, a merge forward holds its role or its merged pull request is finishing its merge (`holdsUndeliveredEntryTask`, `internal/daemon/wake.go`).
    A send can fail before any turn and then waits for the claim to come back.
    A relaunch of a failed or retired worker usually keeps the task of an earlier entry that it still holds, and does not deliver the new entry (`keepsStartTask`, `internal/daemon/outbox.go`).
    An untaken delivery of another plan task of the run gives way to a higher entry's start.
    `StartedBy` stores it under the claim lock (`Delivery.SupersededByPlanTask`) before a fast ready.
    Given work, an in-flight send, an outstanding prompt and another run's task keep their delivery.
    A task of no entry is a resume task (`Engine.ResumeTask`) or a task of news alone (`NewsOnly`), which names the issue's run and phase too but is no task of the phase, so the first kind does not count it (`Delivery.StillWorked`) and the second does.
    The daemon sends the resume task with no entry to a ready worker that holds its issue's phase with no work pending (`HoldsWork`, `internal/supervise/relaunch.go`; `readyWorkerTask`, `internal/workflow/catch_up.go`) and to a suspended owner that the boot resumes (`startSuspendedOwner`, `internal/workflow/resume.go`).
    Each of these two functions sends the resume task only to a claim level with the entry its phases row names.
    A claim behind that entry gets that entry's task instead (`sendOwedEntry`, `internal/workflow/effects_resumes.go`).
    Admission's owed-entry repair passes over every claim that holds an undelivered task of the issue's run and phase that it still works, of whatever entry (`Delivery.StillWorked`), so the backstop is then the one wake that brings the pod back for that delivery.

  - The second is one that holds a task of news alone of the issue's run and phase that no turn has confirmed, whatever it owes and whatever entry it serves; a confirmed news task, or one of another run or another phase, gets none (`holdsUndeliveredNewsTask`).
    The daemon sends such news to a worker level with its row's entry whatever it completed, such as a reviewer whose approval stands (`NewsClaimTakes`, `internal/record/news_holders.go`).
    Once a send of it fails before any turn, no news reconcile or repair sends it again, and no plugin runs in a released pod to ask for it, so for such a worker the backstop is the one wake that delivers it.

  A worker also gets no backstop when a wake of it came while the release ran, since that wake already brings the worker back in the new pod.

The run and the entry a worker serves are the ones the daemon's answer of what a claim owes reads (`Claim.ServingAt`, `internal/supervise/machine.go`), and the release, a pause's stop, a paused cancel of a release, a workspace check's paused decline of a release and the reminder hold read them the same way.
A fresh claim whose first task is not yet delivered serves that task's run and entry, so it owes its phase: it gets the backstop, and a past-due reminder wake it reported holds its pod.
A claim that still serves an earlier run is a live claim kept across a new generation of its issue whose first task of the new run is not yet delivered: it serves the run it was left serving (`ServingGeneration`), so it owes nothing and gets the backstop as the first kind.
Once a turn confirms that task, the claim serves the task's run and entry and owes its phase.

For an issue the daemon records as waiting on another issue (its admission slot given back for the wait), the backstop wakes the pod only `WaitSilenceBound`, 24 hours, after the release armed it (`pod_wake_backstops.armed_at`), in place of `backstop_minutes`.
The normal delay applies again at the first wake tick after the issue takes a slot, so a backstop already past it then wakes the pod at once.

A tree root's architect that its own exit suspended (`suspendedBy: exit`) is woken by the same events as a released claim, though no release took its pod: a message published to its role topic, a message to its session or on a topic it follows, a notice the daemon holds for it, and a task.
The listener's report queues one start of the architect, through the released claim's gate: its issue is in the workflow and its tree does not linger, a start already queued takes the wake, and a pause of the project holds the start (`listenerWakeExited`, `internal/workflow/wake.go`).
A notice resumes the claim by rule and waits until the woken session holds its role (`exitWake`, `internal/daemon/delivery_wake.go`), except while a pause of the project stands.
No such wake records a pod resume.
Only the start that a listener's report queues carries a task that says the architect's own exit stopped its session and this wake starts it again (`WakeTask` with `StoppedByExit`): a notice resumes the claim with no such task, and a task's start carries that task.
The suspension of an operator, of the controller and of the daemon still holds.
The stranded report still names such an architect, as every suspended tree architect, once no admission start of it is queued, because no later message, notice or task is certain to come for it.

The merge-queue removal message tells a merger that GitHub took its pull request out of the merge queue at the head the record holds, and that the daemon's read of the pull request found no merge, or that no read of it succeeded.
While the root's design gate is closed, that message wakes no released merger, and it waits for the gate to open.
It also waits while the merger is owed news of an approved new version whose change the daemon has not recorded yet.
It wakes the merger only once the gate is open and that change is recorded (`mergerWaitsForTheDesignGate` in `internal/daemon/outbox.go` reads `mergerNewsUnrecorded` in `internal/daemon/design_news.go`).
That wait has a bound: after the reconcile's bounded attempts, the daemon records a change that Dispatch cannot read as unavailable, and a review history that it cannot read as unread.
The message can also wait for a merger that has no claim yet, because the merger's start is still owed.
The message wakes no merger that the operator or the controller suspended, since a wake starts only an agent whose claim is still `released` (`wakeForDelivery`, `internal/daemon/delivery_wake.go`).
It waits for that merger too, and it reaches the merger when a resume lifts that suspension.
While it waits, the message holds the issue's pod, as any row of the role-message lane does.
The idle release does not take that pod, and the other roles of the issue keep running in it.

While an issue and its tree are in the workflow and do not linger, a wake acts only on a claim that is still `released`.
After the issue's close, or while its tree lingers, a wake acts on a `released` claim in two cases only.
The first is the worker claim of an open production check's checking role between looks, so a message reaches the check's saved session (`CheckWakeOf`, `internal/workflow/check_wait.go`).
It covers no other claim of the issue, no claim of a run started again after the check's merge, and no closed check.
The second is a claim that an eligible retro after the close uses: the retro's agent, and the tree root's architect while its tree takes the wake of a retro's finding (`RetroWakeOf`, `internal/workflow/wake.go`).
Every other path that suspends, resumes, stops or closes the agent of a released claim takes that agent over from the release, after which no wake acts on it: a linger, a park, a close, a hand-over, a production check's close, the operator's `legion claims` commands, and the controller's `suspend`, `resume_agent`, `stop` and `fresh_session`.
That holds for a checker's wake queued while the claim was `released` that runs after the claim failed or was stopped, a wake a project's pause held among them: it finishes without acting, so it records no start, provisions no workspace and retries nothing.
The boot's resume by rule passes over a released claim (`booted`), and a wake or a backstop that came due while the daemon was down acts once the daemon has started.
Two other boot steps can start a released claim.
Admission's pass at a boot does what each of its passes does: when a released claim stands behind the entry that its phases row names, the pass sends that entry's task to the claim (`owedEntryRoles`, `internal/admit/admit.go`).
The first boot of this release also queues, once, a start for each merger that the cutover from `awaiting_merge`, the phase of the builds before `legion-v20.5.0`, left stopped (`cutoverMergerRepair`, `internal/workflow/cutover_merger_repair.go`).
That merger starts when its tree's design gate allows it, as at any start of the `merging` phase, which holds no admission slot.
A wake that arrives while the release runs cancels it, up to the moment the first role process of the pod is stopped, and the roles go on in the same pod.
After that moment, the release's record of a role's claim as `released` is its point of no return for that role: a wake of that role no longer cancels the release.
The release's teardown runs to its end, and the wake's start waits for it, because no start of a role of the issue runs while the issue's teardown row is in the outbox.
The role then starts once, in the new pod.
Its task says that its pod was released and that this wake brought it back, and the wake's resume is recorded against that release, or against no release where the teardown gave up on the release's record (above).
A wake that a project's pause holds is recorded against no release, as every held wake is: the teardown's record moves only the release that wake saw and its times ([Pausing a project](pausing-a-project.md#pausing-a-project)).
A notice, hook prompt, phase-ended message, kept prompt to an agent of a task, merge-queue removal message or merge-forward message for a `released` role of the issue takes no wake while the release runs, whether or not the release stopped that role.
It waits in its outbox row, reads the role again every 30 seconds, and wakes the role in the new pod once the teardown has finished.
Such a message resumes the role inside the daemon, not through a start row, so nothing else keeps that resume out of the pod the teardown deletes.
A wake of a role that the release did not stop still cancels the release, for example a role message to an architect that an earlier release left `released`.
So do a phase start of any role of the pod and a claim of the pod that starts or holds a process again.
A release can still be cancelled after such a wake, for another cause: a role stop that meets another role's start or a turn that started after the release's mark, a later attempt of the workspace check that declines the release (below), or an issue that leaves the workflow.
The pod then never goes away, so the cancel deletes the wake's resume and its queued start, and the role starts once, in the same pod.
For a CI settlement or the backstop, that one start carries the wake's text under a preamble that says the release did not finish, because the role learns of either only from that text.
For a message wake, the start carries no task, since the message itself reaches the session.
A role whose stop suspended its claim and did not record it on the release's mark keeps its wake's start, which the cancel tells in the words of a release that did not finish, and the cancel queues no second start of it; where no start of that role is queued, as where no wake of it was taken, the cancel queues its resume, as it does for a role its mark recorded, so either way the role starts once, in the same pod.
A role that an earlier release left `released` keeps its wake's start as it was, since that earlier release did take its pod.
While the project is paused, the cancel keeps that wake and its start instead: they are the launch that the pause owes the role, and the pause's resume runs that start.
A cancel is one act: in one transaction the daemon queues the resume of each claim that release had suspended — the roles its own mark recorded, and a role whose stop suspended it without recording it there when no start of that role is queued, never a claim an earlier release left `released` — and deletes the mark.
A wake report of the Envoy listener, for a role message or a session message, that names a live claim of a pod whose release has not ended does not cancel the release, whether or not its role processes are stopped yet: that claim is not `released` yet, so the report has nothing to wake.
The daemon applies such a report again every 30 seconds until the release ends, for at most 15 minutes after the report's own time.
Once the release records the claim `released`, the report wakes the role.
A report still waiting 15 minutes after its time is dropped with one warning, `wake: a wake that came during a release was dropped: the release did not end within 15 minutes of the report`.
The workspace check's decline of the release (below) is a cancel, and it ends the release for this wait.
A decline at the check's first attempt removes the mark before any role stops, so the held wake is applied at its next delivery, within 30 seconds, as a wake for a claim in no release, with no further retry and no drop line.
When that first attempt fails and the same pass's role stop has already run, a later attempt that declines queues each stopped role's resume, as a cancel does, but for a role whose stop did not record it on the mark and whose start is already queued, which keeps that start; so the held wake counts that role as coming back and takes no second start.
This wait and the wait of the daemon's own messages through a parked resume (the role topic bullet above) hold different things.
A listener's report waits in the daemon's intake for a release that has not ended, and a message of the daemon's waits in its outbox row for a resume that the wake pacing holds, so no wake waits in both.
Each woken role is given one task or message that names the wake, so an agent reads why its pod came back.
A listener's wake report that finds the role's start already queued by a cancelled release adds no task and no second start, since the pod never went away:
the daemon logs `wake: the role is coming back on a start already queued; this wake takes nothing`.
From the wake to the woken role's first turn is 5 minutes or less for 90% of wakes and 10 minutes or less for each one; a resume with no first turn 10 minutes after its wake writes a warning naming the issue, the role and the step it waits on.
The 10 minutes of that warning run from the resume's stuck clock (`pod_resumes.clock_at`), which starts at the wake, stops while the role's launch waits in the wake pacing's queue (`pod_resumes.queued`), and starts again at the moment the pacing lets that launch out, so a launch that waits its turn in a long pacing queue is not warned about for that wait.
A daemon's boot starts every clock that the daemon before it left stopped, since the queue went with that daemon.

A cancel is possible only until the teardown's point of no return.
The runtime reads the issue's Sandbox under the pod's launch turn and then asks the store once more (`CommitIssueRelease`, `internal/store/issue_release.go`).
Where that read lets the teardown act, the same transaction marks the release committed (`issue_releases.committed`), and the runtime then takes the pod.
From then on no cause cancels the release.
From that commit until the teardown finishes, every start of a role of the issue waits for the teardown, a start queued before the teardown row included, such as a worker start whose admission slot comes while the teardown waits for its retry.
Each later attempt of the teardown row asks the runtime again, until the runtime answers with no error, and then records the release in a record that names the release's mark (`pod_releases.issue_release_id`) and finishes its own steps.
The release of a pod no claim owns takes only the pod its launcher read clean (`record.IssueRelease.PodUID`), so under the same launch turn the daemon first reads whether the runtime still holds that pod.
A release whose workspace check read the disk then reads, under the same launch turn, the claims' machines on their published views (`issueStopViews`, `internal/daemon/idle.go`), and never waits on a decision.
Where a machine of the issue's claims is in a decision at that reading, whatever the check read, the teardown takes nothing, commits nothing, and its row waits for its next attempt, logged as `outbox row waits` with `the release's teardown takes nothing while the machine of a claim of its issue is in a decision, which may be a pause's stop that it has not published yet`: that decision can be a pause's stop whose record has neither landed nor come to be owed.
A stop that a machine owes the store covers the pod it names, the pod the teardown takes: the pod the launcher read, else the pod the runtime holds for the issue.
The transaction that commits the release makes the one decision over the stops: it is handed the stops the machines owe, takes the release's mark for update and then the issue's pause lock, and reads the store's stopped rows after them (`CommitIssueRelease`, `PauseStopFence` in `internal/store/pause_stops.go`).
A pause's stop takes the mark for share and then that lock, so a stop whose transaction commits before the commit's read is read, and one that commits after finds the release committed.
Where a stop covers the pod, owed or committed as a row naming the pod or no pod before the commit, over a check that did not read every head of the disk clean, the commit cancels the release, commits nothing, and the cancel records the hold `pause_stopped_after_check`, since the check's read did not count a commit that the stopped role may have left on a head no working copy and no bookmark reaches.
That cancel logs `outbox: a project's pause stopped a role in the pod after the release's workspace check, which did not read every head of its disk; the teardown takes nothing and the release is cancelled` ([Pausing a project](pausing-a-project.md#pausing-a-project) says what follows).
Where the runtime no longer holds the pod the launcher read, the store is asked without a commit (`IssueRelease`), which cancels a release for two causes only, `overtaken` and `unauthorized` (`paused` is the workspace check's alone), and the daemon changes one answer of it:
an answer that the release acts, for a mark that is neither committed nor recorded as having taken its pod, becomes a cancel for `overtaken`, since the pod in the old pod's place is one no read showed clean.
That cancel logs `outbox: the pod the release's launcher read is no longer the issue's pod; the teardown takes nothing and the release is cancelled`, with the pod the launcher read and the scope of the check's read (`workspaceReadScope`, `unrecorded` for a row that an earlier release wrote with no scope over its launcher's read), which tells it from an `overtaken` cancel that the store decided itself.
Every other answer stands as the store gave it, with its own hold, recorded in `pod_holds` under the name the cancel's log line gives in its `hold` field:

- a release that is over (a cancel or a finish took its mark) does nothing and records no hold;

- a cancel for `overtaken`, which the store decides where the pod was given work after the mark, records the hold `overtaken`;

- a cancel for `unauthorized`, which the store decides where the run the release was taken against has moved on, the issue has left the workflow, its tree lingers or its cleanup is reserved, records the hold `unauthorized`;

- a release committed or recorded acts, since an earlier attempt was authorized to take that pod.

So no release is committed and then cancelled.
While a committed release has not finished, the whole workflow of its issue waits, not only its wakes:

- every start of a role of the issue waits behind the `issue_release` row: a phase start, an entry start, a wake's start and a cancel's resume;

- every notice, hook prompt, phase-ended message, kept prompt to an agent of a task, merge-queue removal message and merge-forward message to a `released` role of the issue waits in its outbox row, and reads the role again every 30 seconds, at debug level;

- the teardown row logs its error at each attempt, in its `outbox row failed` line.

So a Kubernetes step that keeps failing after the commit, such as the delete of a role Secret or of the Sandbox, stops the issue.
Fix the cluster first.
When the runtime's step succeeds, the next attempt of the teardown finishes the release, the daemon logs `outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake`, or, for a release that a person's confirmation of a pod no path could read let through, `outbox: released the idle pod of an issue that no path could read, on a person's confirmation that its workspace could go; its roles resume in the same sessions at the next wake`, and every row the release held runs.
A record of the release that the database keeps refusing stops the issue until the teardown's first attempt at or past 15 minutes after the mark, with no step by hand: that attempt gives up on the record, finishes, and then logs the ERROR line that the steps of a release above name.

If the step cannot succeed, end the release by hand.
This is the last way out: no backstop is armed for the release's roles, and where no record names the mark (the read below shows no `released`) the release records hold no row for this release.
Stop the project's daemon, and read the release's mark:

```sh
PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1 -c "select r.project, r.committed, p.id as released from issue_releases r left join pod_releases p on p.issue_release_id = r.id where r.issue = '<KEY>'"
```

Continue only where `committed` is `t`.
Then run, with `<project>` set to the `project` that row names, which is the project as the claims table spells it:

```sh
PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1 <<'SQL'
begin;
delete from outbox where kind = 'issue_release' and issue = '<KEY>'
  and exists (select 1 from issue_releases where project = '<project>' and issue = '<KEY>' and committed);
delete from issue_releases where project = '<project>' and issue = '<KEY>' and committed;
commit;
SQL
```

It prints `BEGIN`, `DELETE 1`, `DELETE 1` and `COMMIT`.
The first statement deletes the teardown row, so the starts it held run.
The second deletes the mark, so the messages that wait for the release go on and a listener's wake report finds the claim `released`.
Each statement acts only on a committed mark: an uncommitted release can still be cancelled, and its teardown is left to decide that.
The release's workspace check found nothing that origin does not hold before any role stopped, so the issue's next pod makes its workspace again from what was pushed.
Start the daemon.
The issue's claims stay `released`, and the next wake of each role brings it back.
The open phase's worker has no backstop, so list the released claims (`legion claims list --json`) and resume that worker (`legion claims resume --claim <token>`).

A release of a pod no claim owns suspends no claim, so it leaves no released claim and owes no wake.
Its pod comes back at the next start of a claim of that issue, and that start builds the Sandbox, the pod and the workspace again.
There are four such starts.
An operator's `legion claims retry` of a failed claim resumes the role's recorded session from the session database, or starts a new one once supervise's `forgetSession` has dropped it.
The same retry with `--fresh-session` forgets that session first and starts a new one.
A start the daemon queues for a phase worker also keeps the session: a phase start, a backward move, or a restart of the current entry after a worker fails.
The claim records which agent its session is (`supervise.Claim.SessionAgent`), so where a start names another agent than the one the claim records, such as a new agent a later version of the plan gave a stopped task's name, the machine leaves that session behind and starts the new agent in a session of its own.
A start the daemon queues for a child's own architect does as the first does too: the child's first phase start queues one, and each later phase start of the child queues one for an architect that failed, the move into `accepting` among them (`childArchitectStart` and `reviveArchitect`, `internal/workflow`).
Such a release arms no backstop, and it leaves the issue's wake marks and the open backstops of an earlier release as it found them.

What the read counts is every commit under a working copy, a local bookmark, a local tag or a side head the clone made that no branch or tag on origin reaches, and a change in the working copy (`workspace.ReadWork`, `internal/workspace/work.go`).
A side head the clone made is a visible head that no working copy and no bookmark reaches and that origin's branches and tags did not reach at the jj operation that made it, such as a role's change left behind when the role ran `jj new <base>` over it; jj's evolution log names that operation (`ownSideHeads`).
A commit with no change and no description counts for nothing, and so does a commit that an origin branch or a tag known to be on origin reaches.
So the heads of branches the remote deleted after their merge, which Legion's clones keep visible (`git.abandon-unreachable-commits = false`), and `main`'s commits newer than the issue's branch read as nothing unpushed.
An otherwise-unreferenced commit that an origin fetch left visible after origin rewrote or deleted its branch does not count: origin's branch reached it when the fetch brought it in, and it may be another issue's or person's work, so a release can take it.
An older pod's reader can answer the ordinary read without counting side heads.
When such a reader answers clean, the daemon asks that pod's launcher for the all-head read instead.
That read also counts commits a fetch left visible, so it can keep a pod for those commits.
If the launcher cannot affirm the all-head read, the read fails.
A release that would delete the disk keeps the pod, while a release that retains its volume follows the retained-volume rule described above.
jj alone can be wrong about which commits a remote branch reaches: jj records a commit that `.git/shallow` listed when jj first read it with no parent, and keeps that record after Git fetches the history under it.
A role's `git fetch --depth=1 origin main` in the pod's whole clone writes `main`'s new tip into `.git/shallow`, and jj then reads every older commit of `main` as one no remote branch reaches; Legion's own fetches ask for no depth.
Where jj lists work, Git reads each commit's actual parents and leaves out work reached by origin branches, origin tag targets recorded by jj or merged heads (`lessGitReaches`, `internal/workspace/work.go`).
If the jj query for origin tag targets fails, the read fails.
Issue pods do not fetch origin tags by default, so a tag a role fetches into the clone with Git can still count as local work until the daemon's [bounded live check of origin](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) confirms it.
Where the clone has a `.git/shallow` and work is still listed, the read checks that Git holds the whole history `origin`'s refs reach; where Git lacks part of it, the read fails, naming `git fetch --unshallow origin` in the clone, and the release declines as for any read that failed (`historyWhole`).
The wake task of a release and the plugin's recreated-workspace notice say so in the same words (`internal/workflow/workspace-after-release.txt`).
A pod in which a project's pause stopped a role is the exception: its release makes the launcher's read of every head of the disk, which counts such a side head and every commit that only Git reaches (`workspace.ReadAllWork`), and its decline tells no role ([Pausing a project](pausing-a-project.md#pausing-a-project)).
The daemon sends the read the final head of each of the issue's merged pull requests that the issue's record names (`store.Store.MergedHeads`): the merge snapshot's head, the head a start of a next change was written with, in a queued start or in a claim's pending task, and the head of each task's pull request that merged.
The read leaves each such head and its ancestors out (`shimwire.WorkspaceWork.MergedHeads`), because a squash merge leaves a pull request's final head on no branch of `origin` once GitHub deletes the branch, while the clone keeps it visible, so a working copy left on it would read as work and keep the pod.
A pod made below the contract entry `20261206024004_workspace-merged-heads` runs a shim and a launcher that ignore the heads and count such a head as work, so where the issue's record names a merged head the drift read gives that pod the kind `merged_heads`, which breaks, and its update round replaces it ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
Such a pod that a stop of a project's pause covers is the exception: its round replaces it only over a clean read of every head of its disk, and its launcher counts the squash-merged head as work in that read too, so the round keeps the pod, its decline holds the next rounds back, and the pod stays until an act outside that rule takes it ([Pausing a project](pausing-a-project.md#pausing-a-project)).
A check whose merged heads the daemon cannot read from its store makes no read and declines as a read that failed.
The read's answer names the working-copy commit and the commits it found, and the daemon takes an answer only where each is 40 lowercase hexadecimal digits:
the ids come from the pod's jj, and the daemon writes them into the hold record, the decline's log line and the role's message.
The hold record and the log line name the count, the working-copy change and commit, the commits the read listed (the first 20) and the merged heads the read was sent, `none` for an empty list (`..., commits [<id> <id>], merged heads sent [<head>]`).
A read that finds work declines the release:
the daemon cancels it, so the pod stays with the work in it, and the role the release read through
— the worker of the issue's open phase where it is live, else the first live role
— gets one Envoy message on its role topic naming the commits and the change and saying that the release waits for its push.
The daemon pushes nothing on a role's behalf and keeps no copy of the workspace.
A read that fails declines the release too, since it cannot show the workspace holds nothing, and tells nobody.
A decline at the check's first attempt comes before any role stops.
Where that attempt itself fails (the decline's write or the check's authorization does not complete), the role stop and the teardown of the same pass go on, the teardown waits until the check has left the outbox, and a later attempt that declines brings each stopped role back as a cancel does (the wait of a listener's wake report, above).
The decline is recorded in `idle_release_declines` in the cancel's own transaction, with the hold `unpushed_work` or `workspace_unread`, the work the read found and the pod it read.
For the no-reader decline and its notices, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
While it stands, every idle pass holds the pod under that reason and marks no release, writes no outbox row, asks no shim and sends no second message.
It ends when a role of the issue starts a turn after the last read began (`claims.last_turn_start` against `checked_at`, so a turn that starts while the read runs counts), when a role process is started again, or when the runtime holds another pod for the issue than the one the read was made in (a relaunch that rebuilt the pod);
a `workspace_unread` decline also ends an hour after the last read.
A read that finds nothing origin does not hold deletes the decline, so no rule keeps the pod for work that read found gone.
The next pass after its end that finds the pod idle again reads the workspace once more.
A read that finds the same work as the decline on record, through the same role (the same working-copy commit, count of commits and change), keeps the decline's moment, `declined_at`, and tells nobody:
the role was told already, and the turn its message starts is the turn that allowed this read, so the message, the turn and the read do not come back every idle period.
A role that takes over, such as the next phase's worker, is told once.
A read that fails keeps the work the read before it found, and the role it told.
For work kept after a read that finds no reader, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
A whole turn that starts after the release's mark cancels the release at its workspace check, at a role stop or at the teardown:
the mark records the newest turn of the pod's claims (`issue_releases.turn_start`), and a later one is the pod given work since.
The close of a left pod likewise stops no role after a clean read where a claim started a turn after the pass that queued its check: the check carries that pass's newest turn start, so a turn that began before the read and ended while it ran holds the close too.
Each `suspend` the close then queues, and its Sandbox suspension, carry that turn start too, so a role whose turn starts after the check decided and before the lane runs its stop is not stopped: the stop finishes without acting, the Sandbox suspension finishes without acting as well, so no row of the close is left to delete the disk once that role stops by another route, and the next idle pass decides the close again with a read of its own.
The check's own row finishes in the transaction that records what the check decided, the close's stops or a decline, fenced on the run's lease: a run whose lease another lane took writes nothing, and a check whose commit reply is lost is not run again, where a second read would come after the stop took the role's shim away, and would decline a close already done.
Before this release, the daemon saved the workspace's unpushed work as a git bundle in its database and restored it into the next pod;
nothing reads or writes such a bundle now ([Rolling back the release that keeps no saved workspace](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace)).
On an ephemeral disk nothing else is kept:
`$TMPDIR` and its contents, every ignored file, every file jj does not snapshot (above its `snapshot.max-new-file-size`), each role's home with the Oh My Pi state and `local://` files under it, a test Postgres with its databases, and the workspace's CodeGraph index all go with the pod.
A kept volume keeps the parts of that list that are on the volume: `$TMPDIR`, the ignored files, the files jj does not snapshot and the CodeGraph index.
Each role's home and a test Postgres are not on the volume, so they go with the pod there too.

The release carries nothing out of a pod: a pod whose workspace holds work that origin does not hold stays, and [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) stays the operator's procedure for a pod that must go with such work in it.
The release's read runs as a role's own process, with the configuration that role already has, or as the pod's launcher, whose read of every head runs Git's plumbing under the guards [Pausing a project](pausing-a-project.md#pausing-a-project) lists, where an operator's `kubectl exec` shell would read every role's credentials and obey configuration any role can write, which is why that procedure runs `tar` alone.
The release pushes nothing and brings no credential in.

One setting governs both periods:

```yaml
runtime:
  kubernetes:
    idle_release:
      idle_minutes: 10
      backstop_minutes: 60
```

Those are the defaults, and release is on under `runtime: kubernetes` wherever the file says nothing: every deployment on GKE Autopilot pays for an idle pod's requests.
`idle_minutes: 0` turns both rules off, and the deployment's pods then live as they did before, from an issue's first role start to its close.
The loader refuses a `backstop_minutes` below `idle_minutes`, which would wake a pod the daemon has only just released.
Each of the two is at most 35791 minutes, about 24 days, the same 32-bit timer bound every duration key of the file carries.
Whatever the setting says, the daemon releases no pod that has a live claim while the Envoy listener it uses does not report the role messages and direct messages of released sessions, since those two wakes would otherwise be lost.
A listener of this release also reports a message on a topic a released session follows, and a listener of an earlier release does not.
That gate holds the idle release alone.
A release of a pod no claim owns runs whether or not the listener reports, because it suspends no claim and leaves no role waiting for a message in a pod that is gone.
The two starts that build its pod again, an operator's retry and a start the daemon queues, read no listener.

`legion state` shows a released claim apart from a suspended or a failed one, reading which it is from the operator claim routes with the bearer `--operator-token-file` names, since the state body itself carries no suspender; without that flag every stranded claim reads as the plain suspension it is, which `legion claims list --json` tells apart.
The stranded-claim report counts a released claim only when its wake is more than 10 minutes old with no resume.
It measures that age from the resume's stuck clock, the one the stuck warning above reads, and it counts no released claim of a project that is paused ([Pausing a project](pausing-a-project.md#pausing-a-project)).
The daemon keeps a record of each release, each resume and each pod held past the idle period.
A role of an issue pod reads the deployment's records with the `legion` tool's `read_release_records`, whose one argument `since` is the RFC 3339 instant its window starts at.
The plugin posts them on `POST /legion/v1/claims/release-records` with the claim token and secret its registration left in the session's own process, so no role handles that credential and nothing writes it to disk; the route takes it in the body because a query string would put the secret in every proxy and access log between the pod and the daemon.
The op answers every release, resume and hold of the window, oldest first, and the counts a report is written from over them; what those are is in the tool's own description, which is where they are written out.
A release of a pod no claim owns writes a release record of its own, with no role in it, and `read_release_records` reports it with the rest; every release record this daemon writes has `bundleBytes` 0, which only a release before the workspace check filled.
No operator claim route reports it, because that release changes no claim, so the record and the daemon's log are the whole of what an operator reads about it.
The log carries one line that ends each such release, which names the issue, the Sandbox and the state of each claim of the issue.
It carries one more line for each pass that decided at least one pod, naming how many pods that pass decided, how many it released and how many it held for each reason.

Each issue of `GET /legion/v1/state` carries the standing hold of its pod as `podHold`, so a reader of the state learns why a quiet pod still runs without the pod's records or the database.
It is `{reason, firstAt, at, detail}`: the rule's name for the hold, as the hold records spell it; the first pass of the hold's streak; the newest pass; and the hold's detail, cut to its first 200 characters and absent when the record holds none.
A streak stands until a later pass of its pod ends it, or until a project release deletes the pod ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), so a hold whose `at` is long past is one that no pass has read since.
The key is absent when no hold stands on the pod: a pod the rule has not held, a pod it released, a pod whose streak a later pass ended, a pod a project release deleted, and a pod held for a reason the daemon writes to no record.
The daemon reads the holds from `pod_holds` in the state's own transaction, in one statement for the whole project.
A caller whose plugin declares a contract below 246 is served every issue without the key (`withoutPodHold` in `internal/api/shaping.go`).
