# Pausing a project

A project can be paused and resumed as a whole.
While it is paused, its daemon admits no issue, and it launches no session and hands none a task, except the controller's.
Every other session stops with its conversation kept, and its pod stays.
Each task, notice, start and wake that arrives meanwhile waits, and a resume lets the held work out through the wake pacing, so a resume starts no wave of sessions that each read their whole context again.
A pause is not a drain: it cuts off no turn that runs when it begins.
`legion claims suspend --claim <token>` stops one claim at its stop timeout.

Two callers pause and resume, and neither names a project, because each acts on the project of the daemon it calls:

- the project's controller, with the `pause` operation of its `legion` tool, which takes a `reason`, and the `resume` operation.
  They post `POST /legion/v1/project/pause` and `POST /legion/v1/project/resume` with a controller grant, and any other grant is refused 403 `CONTROLLER_REQUIRED`;

- the operator, with `legion project pause --reason <text> --operator-token-file <file>` and `legion project resume --operator-token-file <file>`.
  They post `POST /legion/v1/operator/project/pause` and `POST /legion/v1/operator/project/resume` with the operator's bearer.
  Each also takes `--config` and `--port`, and `--json`, which prints the daemon's answer as it served it.

The daemon's store keeps one row for each pause (`project_pauses`): when it began, who paused and why, and when it ended and who ended it.
Who is the controller, with the session it acted from, or the operator.
A project has at most one open pause, and either caller may end a pause that the other made.
The record is in the store, so a pause holds across a daemon restart, and only a resume ends it.
When the operator pauses or resumes the project, the daemon tells the controller, where one is registered: a `project-paused` notice says who paused, when and why, and a `project-resumed` notice says who resumed and when.
The controller's own pause or resume sends it no notice.

**What the pause holds.**
Four gates hold the project's work:

- admission promotes no issue and sends no owed entry, and it tells nobody of a stalled tree or of a children-first wait (`promoteHolds` and `convergeEntries`, `internal/admit/admit.go`);

- no role but the controller launches, whatever asks for the launch: a phase start, a wake, a relaunch after a death, a displaced pod or a stale address, a stale-plugin refresh, the stall backstop, or the boot's relaunch of an unfinished launch (`reserveWake` and `wakeNow`, `internal/supervise/wake.go`).
  The launch takes no token from the wake pacing and arms no retry;

- no task leaves for a role but the controller, so a task that a claim holds stays with that claim, the retry of a turn that a provider refused included (`sendPending`, `internal/supervise/delivery.go`);

- no outbox row that launches a role, hands it a task or a message, or starts or ends a production check's look is claimable (`pauseHolds`, `internal/record/outbox.go`).
  These are the `supervise` rows whose op is `start`, and the rows of the kinds `notice`, `phase_ended`, `hook_prompt`, `cap_prompt` (a kept prompt to an agent of a task), `role_message`, `update_ask`, `merge_forward`, `merge_queue_removal`, `check_wake`, `check_look` and `check_bound`.
  A held row takes no lease, so it keeps its place and spends no retry.

**What still runs.**
The pause never stops the controller, and it holds none of the controller's tasks, notices or ticks: the controller is the session that resumes the project and answers people meanwhile.
Under `controller: operator` the daemon holds no controller claim, so nothing of this changes there.
Every outbox row outside the list above runs as before: a stop (a `supervise` row of any other op, `issue_suspend`, `issue_release`), the take-back of a stopped phase's task (a `supervise` row whose op is `retire_task`), a write to Dispatch (a status, a message, the published gate steps), every other row the list does not name, the Dispatch reads `pending_basis_seed` and `reparent_seed` among them, and each row of another project on the same database.
The reconcile of a tree's news of its approved design (`design_changes`) is such a row: it reads Dispatch and records what changed, and it tells a role only by a news-only start, a `start` row that waits with the other held rows.
The entry sweep's backstop for that news queues no reconcile while the project is paused, and its first tick after the resume queues one for each tree still owed news (`queueOwedDesignNews`, `internal/daemon/design_news.go`).
The workflow still records what happens.
A handoff, a review, a CI result or a merge moves its issue's phase as it does while the project runs, and the start that the move writes waits with the other held rows.
`legion claims suspend`, `legion claims stop`, `legion issue status` and the controller's `set_status` still work, because none of them starts a turn, and so do the controller's `stop` and `suspend`, two of the actions on an agent (stop, retry, suspend, resume_agent, compact and fresh session of one agent, named by its issue and role), which the daemon serves to the project's controller, and `resume_agent` also to the architect that owns the issue.
A suspension of the controller's or the operator's and the pause's stop each keep their own source: the pause stops no agent such a suspension already holds, an agent the pause stopped that such a suspension then takes over stays suspended by it after the resume, and the resume brings back only what the pause stopped.

**How each role stops.**
The pause's transaction asks for the stop of each live role of the project but the controller: one stop record (`project_pause_stops`) and one `pause_stop` row in the outbox for each.
A live role is one whose claim is not `suspended`, `failed` or `retired`.
A claim of another project's issue, which `legion claims spawn` makes under this daemon's own project, is part of the pause as every other claim is: the gates hold it, the pause stops it, and the resume launches it only for work that the pause held for it.
Its `pause_stop` row is keyed by the project rather than by the claim's issue, because the daemon's outbox serves only the rows of its own project's keys, and the row names the claim's issue in its payload (`pause.StopKey`, `internal/pause/pause.go`).
Once the transaction has committed, the daemon asks the stop of each live role that the transaction did not name, such as a launch that had passed the gate a moment before.
The pause is answered then.
The stops themselves run in the outbox, so a pause of several hundred roles does not wait on each of them.

- An idle or ready role stops at once.

- A role in a turn stops when that turn ends, with no deadline.
  The stop waits for the result of the turn's prompt, so a role whose turn a provider refused keeps its task and is owed a launch for it.

- A start still in flight is cancelled, and its claim is stopped at once.
  A launch whose start has finished is stopped when its agent is ready, before it gets a task.

- A launch that waits in the wake pacing with no process behind it is stopped at once.
  So is a relaunch that waits there over a process that has died: the daemon stops what is left of that process and owes the role the launch.

- A launch that reaches the gate while the project is paused runs nothing.
  The daemon stops its claim in that claim's next decision and owes the role the launch.

Background work that a session still runs ends with its process.
A stopped role's claim is `suspended` with the source `released`, the idle release's own (`supervise.SuspendedByReleased`), so `legion claims list` prints it as `suspended:released`.
Every rule of the daemon reads it as a released claim: it keeps its phase and the task it holds, the boot does not resume its agent, a wake starts that agent again, and a park, a close, a linger, or a suspension by the operator or the controller takes the stopped agent over.
Each stop is one store transaction (`projectPause.stopped`, `internal/daemon/pause.go`).
It writes the claim and the stop's record, and with them:

- the hold of the role's pod (below);

- for a role that is owed a launch, a held `start` row, which the resume launches through the wake pacing.
  A role is owed a launch when it holds a task that no turn has taken, or when the stop met a launch of it: a wake parked in the pacing, a start that the stop cancelled, a launch held until its agent was ready, a relaunch waiting for its retry, or a launch that the gate held.
  An operator's spawn, whose issue the daemon keeps no record of, gets no `start` row, and the resume launches it itself (below).
  A record of the issue that another project's daemon keeps on the same database is no record of this daemon's, because its project is another: every read of an issue record by its key goes through the daemon's project-scoped records (`projectRecords.Issue`, `internal/daemon/daemon_records.go`), so the pause, its stop, a wake, the resume, a launch's ready and each failure after it read no such record.
  The daemon also queues no outbox row keyed by another project's issue, since only that project's daemon runs such a row, against its own claims: every write of an outbox row by its key takes one rule (`claim.KeyOfProject`, `internal/claim/token.go`), so neither the stop of such a spawn nor its agent's ready queues a row of that issue or changes one;

- for a role that is owed none and is the worker of its issue's open phase, the release's backstop, `runtime.kubernetes.idle_release.backstop_minutes` after the stop.
  A worker that owes its phase nothing gets none, by the rule the idle release's backstop reads (`getsBackstop`, `internal/daemon/wake.go`, that rule's one statement), with that rule's two exceptions: a worker that holds a task of the issue's run and phase that no turn has confirmed, of its entry, of an earlier one or of no entry, while it is behind its entry or still serves an earlier run of the issue, and a worker that holds a task of news alone of the issue's run and phase that no turn has confirmed, whatever it owes and whatever entry it serves ([Idle release](idle-release.md#idle-release)).
  A cancel of its pod's release made while the project is paused, and a workspace check's decline of that release made then, each record it stopped by the pause and read the same rule (`cancelRelease`, `internal/daemon/outbox.go`, and `declineRelease`, `internal/daemon/workspace_check.go`, both through `pausedCancel`).

Every other stopped role stays stopped until its next wake, as the role of an idle-released pod does.

**The pods.**
The pause deletes no issue pod and saves no workspace.
From the moment the pause stops one role of a pod, it holds that pod (`project_pause_pod_holds`), although another role of the pod may still run its turn.
A held pod keeps its disk, with the work that its roles did not push.
These rules pass over it:

- the idle release takes no pod of a project that is paused (`paused`) and no held pod (`pause_held`), and the release of a pod no claim owns takes no held pod while that pod is still needed (`unowned_pause_held`).
  A held pod is still needed while a pause of the project is in force, a claim of the issue may run, a row a pause held still waits for delivery (a role message whose publish failed among them), or a pause still owes a role of the pod a launch (`unusedPausePod`, `internal/store/pause_pod_holds.go`, the one statement of that rule).
  The release of a pod no claim owns also leaves a held pod alone while an update round is open over it.
  The daemon writes each of the three names to its hold records ([Idle release](idle-release.md#idle-release)).
  After the resume, the release of a pod no claim owns takes a held pod that nothing needs, with that rule's quiet period and its delivery and suspension checks, and starts none of its roles.
  A Sandbox that keeps a volume the issue's next pod mounts keeps it, suspended, and the release reads no disk.
  A pod-owned disk goes only after the launcher's all-heads read finds nothing on it that origin lacks (`workspace.ReadAllWork`).
  That read counts every visible jj commit, a side head that no working copy and no bookmark reaches among them.
  It counts every commit Git reaches from a ref outside jj's own `refs/jj/*` as well: a ref that jj never imported, each Git worktree's `HEAD`, and each entry of the `refs/stash` reflog.
  It counts no commit that origin's branches or tags reach, and no commit with no change and no description.
  Git, which reads each commit's parents from the commit itself, decides which of jj's commits those refs reach, since jj records a commit it read while `.git/shallow` listed it with no parent; on a shallow clone whose Git lacks part of the history origin's refs reach, a read that still finds work cannot be made (`lessGitReaches` and `historyWhole`, `internal/workspace/work.go`).
  jj's hidden commits, the rewritten, abandoned and undone ones that only `refs/jj/*` keep, are not counted, and go with the disk.
  A commit that a fetch left visible after origin rewrote or deleted a branch counts too, since this read does not tell it from a side head a role made, so a disk that holds one keeps its pod (`unowned_unpushed_work`).
  The launcher runs Git's plumbing alone for that read, with no pager, no signature check, no file monitor and no lazy fetch, so no program that a role writes into the clone's Git configuration runs as the launcher.
  No replace ref, entry of `shallow` or commit-graph file in the clone changes which parents the read walks (`gitReadOptions`, `internal/workspace/work.go`), and no entry of `info/grafts` does either, since the read names a graft file that does not exist (`launcherReadEnv`, `internal/launcher/workspaceread.go`).
  The read trusts the rest of the clone, which a role can also write: its objects, its refs under `refs/remotes/origin` and jj's own view of the commits (`ReadAllWork` says what each could hide).
  A read that finds work, or that cannot be made, keeps the pod and its hold and tells no role, and the daemon logs why.
  For the no-reader case during a pause, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
  A launcher that cannot make the read, as on a worker image older than it, is a read that cannot be made.
  Such a pod goes when one of its roles runs again: resume one role of it (`legion claims resume --claim <token>`) when the model budget allows, a few claims a minute, or let the issue's next work start one;

- an update round neither replaces a held pod nor reaches its bound while the pod is still needed, except where only launches that wait for that round need it.
  The round waits and tells nobody, and no round opens over such a pod, the one the controller's `replace_pod` asks for included.
  While the project is paused that request is refused 409 `PROJECT_PAUSED` before the daemon is asked.
  Over such a pod it is refused 409 `POD_HELD_BY_PAUSE` where a claim of the issue records the pod, by its process or a launch that waits on the pod, and 404 `NO_POD` where no claim records it (`openPodUpdateUnderLimits`, `internal/daemon/podupdate.go`, and `postRequestedPodUpdate`, `internal/daemon/podupdate_request.go`).
  The exception is a launch that the runtime refuses until the pod's round replaces the pod (`AwaitingPodRound`): it keeps its claim launching, which counts as a claim that may run, so a hold kept for it would keep the launch and the round waiting for ever.
  So a round reads a hold that only such launches need as it reads one that nothing needs (`podHolds.awaited`, `internal/daemon/podupdate.go`).
  After the resume, a held pod that nothing needs, or only such launches, holds no round: a round that was open goes on, and the controller's request opens one, and neither starts a role.
  A launch that the pause owes such a role keeps the pod until the round's bound.
  Such a round replaces the pod only after the same all-heads read finds nothing on it that origin lacks, whatever drift opened the round.
  A read that finds work, or that cannot be made, keeps the pod, ends the round and tells no role.
  Where a launch waits for that round, the daemon sends the issue's architect an update-stalled notice that names the pod, the waiting roles and the read's result.
  For the no-reader case and its notices, see [A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).
  The store suppresses a repeat only while it still records that it told of the same pod and reason (`recordDecline`, `internal/store/idle.go`).
  A failed read can open another round after an hour, and the end of a later pause can make the earlier decline stale (`podHolds.keptForWaitingLaunch`, `internal/daemon/podupdate.go`).
  If the read found work, push that work before requesting another round with `replace_pod`.
  If the disk remains unreadable to the launcher, use [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) instead of repeating the same request.
  The round's bound moves later by the time the pod was held, and a hold that ended at the resume or at a role's ready counts on until the wake pacing lets out the last launch that the pause held for a role of the pod (`roundBound` and `heldUntil`, `internal/daemon/podupdate.go`).
  So a round replaces no pod while a role of it whose launch the pause held still waits its turn in the pacing, and the roles get what was left of the round's grace from that let-out.
  The round's own ask (`update_ask`) is queued only for a role that is ready (`askRound`, `internal/daemon/podupdate.go`), so it brings back no role that the pause stopped before the ask was queued.
  An ask that was queued before the pause and that the pause held runs after the resume, and where the role it asks is still stopped, the claim's machine refuses the ask before any publish (`UpdateAskSuspended`, `supervise.Machine.PublishUpdateAsk`), so the ask wakes nothing and the round asks that role again once its agent is ready.
  A role of the pod that nothing wakes takes no turn before the round's bound.

An idle release that was under way when the pause began is decided at its workspace check (`store.IssueReleaseCheck`).
A release whose workspace check had not run by then is cancelled and keeps its pod, whatever had reached its roles first.
A release whose workspace check ran before the pause finishes as it does while the project runs, and its pod goes.
A wake that cancels a release while the project is paused queues no resume: the daemon records each role that the release had stopped as stopped by the pause.

A hold ends in one of three ways, and its record says which (`project_pause_pod_holds.ended_why`):

- `resumed`: the resume found a role of the pod live.
  A claim that is `launching` with no process recorded, a launch that still waits its turn in the wake pacing, is not live, and the hold stays (`EndLivePausePodHold`, `internal/store/pause_pod_holds.go`);

- `ready`: a role of the pod became ready again, at a launch the resume released or at any later wake;

- `deleted`: a close, a park, a linger, a tree's teardown, a replacement of the pod or the release of a pod no claim owns took the pod.
  The first four take a pod during a pause as they do at any other time.
  A replacement and the release take a held pod only after the resume, once nothing needs it, and each ends the hold only once the pod has gone: a replacement ends the hold its record names, where that hold still stands (`FinishPodReplacement`, `internal/store/pod_replacement.go`).
  A wake of a role that a pause stopped reads a hold of its pod that ended `deleted` after its stop as the pod gone, and its task is a release's (`StoppingPauseTx`, `internal/store/pause_stops.go`); the replacement's finish tells each wake still coming back in those words.

So a pod whose roles were all stopped stays after the resume, and holds its reservation, until one of its roles becomes ready, a round replaces it, or the release of a pod no claim owns takes it.
Once its hold has ended, the idle release decides the pod as it decides any other.

The pause keeps none of the project's repository caches, since no role that reads one runs while it stands: the orphan sweep makes no cache and deletes each one with its volume, and the first sweep after the resume makes them again ([The repository cache](the-repository-cache.md#the-repository-cache)).

**Wakes and messages while the project is paused.**
A wake for a stopped role is taken as it is for a released role.
An Envoy message that the listener reports, a CI settlement and the backstop each write the role's `start` row, and that row waits for the resume.
A task, a notice or a message of the daemon waits as its own outbox row.
One role holds at most one open wake, so many messages to one session make one launch.
The woken role's task says that the project was paused, and that its pod, its workspace and its unpushed work are as the session left them (`WakeTask`, `internal/workflow/wake.go`).
A wake after a release of the pod, or after the pod's deletion ended the pause's hold, says instead that the pod was released (`StoppingPauseTx`, `internal/store/pause_stops.go`).
The pause keeps no message itself.
Dispatch keeps a person's answer, and the outbox keeps the daemon's tasks and notices.
Envoy keeps a message sent to a role topic for one hour when no live session holds the role, unless its sender asked Envoy to keep nothing (`roleKeepWindow` and `keepForNextHolder`, `packages/envoy/cmd/listener/role_keep.go`).
A role that a pause stopped is such a role: its claim stays, and its holder does not answer, so Envoy keeps the message for that holder.
The kept message reaches the role's session when that session runs again inside the hour, and Envoy tells the sender's session when it drops one, where the publish named that session.
So a role-topic message that is more than an hour old when its role comes back is gone.
Its wake is not: the role still launches at the resume, and its task names the role topic that the message was sent to and says what Envoy keeps.

**The resume.**
A resume is one transaction and then the daemon's own steps (`store.Resume`, and `projectPause.Resumed` in `internal/daemon/pause.go`).
The transaction ends the pause, deletes its `pause_stop` rows that have not run, and cancels each stop that still waits for a turn to end, so that role runs on.
Then the daemon clears its flag and tells each claim that the pause has ended, which lets a launch that the gate held into the wake pacing and sends a task that the claim held.
It resumes each operator's spawn that the pause stopped with a launch owed, ends the hold of each pod in which a role is live, wakes every outbox lane of the project, and applies one admission pass.
A `pause_stop` row that read its pause open before the resume, and whose stop the claim decides after the flag is cleared, stops nothing and finishes.
A stop that the claim decided before the flag was cleared, and that ends after the resume commits, still ends: the role stops, and since the role was live when the resume ended the pause, it is owed a launch whatever it held, and its `start` row runs at once, through the pacing.
Each held row runs, and the first row to run for a role launches it with a token from the wake pacing (`worker_wakes_per_minute`, 8 by default, and `worker_wake_burst`, 1 by default).
The role's other held rows find it launching or live and are delivered to it.
A held role message launches nothing itself: its row publishes the message, and the Envoy listener's report of that publish is the role's wake (`wakeReleased`, `internal/workflow/wake.go`), whose `start` row launches the role through the same pacing.
The daemon's own role message to a role whose claim is released finishes undelivered and wakes nothing (`outbox.roleMessage`, [Idle release](idle-release.md#idle-release)), but not a row that a pause held for a role that a pause stopped: one with a stop that ended `stopped` after the issue's newest pod release, recorded or given up on its record (`StoppedByAPause`, `internal/store/pause_stops.go`, read by `heldMessageOwed`, `internal/daemon/outbox.go`).
Such a row waits until the role is back and its session holds the role's topic: at its launch's turn where the pacing holds that launch, and through the moment between the woken agent's ready and its plugin's claim of the role, when the listener still answers that the role has no live holder.
Then it reaches the role's session, once.
A second pause that begins before the role is back holds the row again, and the row still reaches the role once it is back.
A later stop of the role that is still open, or that ended cancelled, taken over or failed, changes nothing.
A later stop that stops the role carries the debt itself: the row is then owed under that stop's pause, and the pod release that ends it is one recorded, or given up on its record, after that stop.
A role message that a pause held for a role that no pause stopped, such as one that an idle release had released before the pause, finishes undelivered and wakes nothing, as on main.
A row that a pause held for a role that a pause stopped ends undelivered on these events alone: a pod release of the issue recorded, or given up on its record, after that stop, any suspension of the role but a release (a park, a close, a linger, a suspension by the operator or the controller, or a root's own exit), a failure, a retirement, and the issue leaving the workflow or its tree lingering while the role is released.
An operator's spawn, a claim of an issue the daemon keeps no record of, has no `start` row to carry the launch it is owed, because the `start` row needs the issue's record.
The resume launches such a claim itself, with the daemon's resume by rule, which takes a token from the same pacing, and a stop of one that ends after the resume launches it the same way.
So a resume launches each session that the pause held something for once, and never all of them at once.
`wakesWaiting` on `GET /legion/v1/state` lists the launches that still wait in the pacing.
`legion state` prints them as its `wakes waiting:` line, and the summary of the controller's `read_state` counts them in its `wakes waiting <n>` line, with the moment the next one is due.
Every other session that the pause stopped stays stopped until its next wake, which launches it in its own pod.
No wake launches an operator's spawn that the pause stopped owing nothing, whether its issue has no record or a record that another project's daemon keeps on the same database (`projectRecords.Issue`, `internal/daemon/daemon_records.go`, read by `wakeReleased`, `internal/workflow/wake.go`): such a session stays stopped until the operator resumes it or gives it a task (`legion claims resume`, `legion claims deliver`).
The admission pass promotes issues again, and each launch that it causes takes the same pacing.

A long queue at the resume is not reported as stuck.
A woken role's stuck clock (`pod_resumes.clock_at`) starts when the pacing lets its launch out, and the resume starts it again for each wake that the pause held.
The stuck warning and the stranded-claim report read that clock, and both pass over a project that is paused.
The architect-stalled wake reads none of its arms while the project is paused, and after a pause each arm counts its time from no earlier than the end of the latest pause (`stallFloor`, `internal/admit/architect_stall.go`).
Its took-nothing arm counts nothing while the architect's launch waits in the pacing, and its slow-before-gate arm counts from no earlier than the let-out of the launch that the pause held for the architect and, once the architect has confirmed its entry's task, than that confirmation (`tookNothingSince` and `architectSlowBeforeGate`), so the resume's queue counts against that arm only while an architect's entry stays unconfirmed.
The stalled-tree notice and the entry sweep's gate say nothing while the project is paused, because the admission pass promotes nothing then and the gate answers no (`promoteHolds` and `OwesEntryWork`, `internal/admit/admit.go`).
After a pause a tree is told it has stopped only once `stalled_tree_notice_hours` has passed since the pause ended, and the notice still names how long the tree has been quiet (`tellStalledTrees`, `internal/admit/stalled.go`).
A wake that a pause held is marked with its pause (`pod_resumes.pause_id`).
One rule says which pause holds a wake, and every wake but the stop's owed launch reads it (`PauseOfWake`, `internal/store/wake_take.go`): the project's open pause, else the pause that held the outbox row the wake is taken for, else the pause whose stop of the role is the role's newest stop and newer than both the issue's newest release, recorded or given up on its record, and the role's last ready (`StoppingPauseTx`, `internal/store/pause_stops.go`).
The launch that a stop owes a role is a wake of the pause that made the stop, which the stop transaction takes with that pause (`pods.WakePause`).
So a wake taken while the project is paused is the open pause's, the wake of a row that a lane took before the pause and ran while it stood among them.
The resume marks each row that its pause holds with the pause, whatever the row's due time (`outbox.held_by_pause`, `MarkPauseHeldRows`, `internal/record/store_outbox_readers.go`), and the wake that a notice, a hook's prompt, a phase-ended message, a kept prompt to an agent of a task, a merge-queue removal or a merge forward's message takes for such a row after the resume reads that mark (`Store.TakePodWake`, `internal/store/wake_take.go`, read by `wakeForDelivery`, `internal/daemon/delivery_wake.go`).
A listener's wake, a CI settlement's wake and a backstop's wake are taken for no row, so they read the open pause and the pause that stopped the role alone (`wakeReleased`, `internal/workflow/wake.go`).
A role message takes no wake for its row: after the resume, the outbox publishes a role message that the pause held for a role that a pause stopped, and the listener's report of that publish wakes the role.
After the resume, the wake of a role that the pause stopped is that pause's whichever path takes it, a delivery written after the resume and the listener's report of a role message that the pause held or of a message that another session sends included, until the role's agent is ready again or a release of its pod is recorded.
The task of such a wake that a listener's report, a CI settlement or a backstop takes says that the pause stopped the session (`WakeTask`, `internal/workflow/wake.go`); a delivery's wake resumes the role with no task, as on main, and the delivery itself is what the role reads.
A ready after the pause's stop is the agent of a launch since, so a wake that follows a later stop of the role, such as an idle release's, which suspends the role before its teardown records the release, is not the pause's.
`read_release_records` counts a held wake as `heldByPause` and leaves it out of its wake-to-first-turn seconds, because its wait measures the pause.
A held wake names no release.
Where its issue's pod was released before the wake, that report still ends the release at the wake, as any other wake of the pod would, in its pod-hours and in its share of releases woken within ten minutes.

**What the state and the log show.**
While the project is paused, `GET /legion/v1/state` carries `paused`: the pause's `id`, `since`, `by` and `reason`, then `waitsOn`, each claim whose stop the pause still waits on, and `held`, each row that the pause holds, with its kind, its issue, its claim where the row names one, and the seconds it has waited.
While the project runs after a pause has ended, the state carries `lastPause` instead, the last pause with its `endedAt` and `endedBy`.
`legion state` prints one line for each: `paused: pause <id> since <time> by <who>: <reason>; waits on <n> claims — <ISSUE> <role>, …`, which names a claim whose token's agent is not its role with `(claim <token>)` after its `<ISSUE> <role>`, ends `waits on no claim` where the pause waits on none, and `last pause: pause <id> since <time> by <who>: <reason>; ended <time> by <who>`.
`<who>` is `the controller (session <id>)` or `the operator`.
The summary of the controller's `read_state` prints each line in the same words, and adds how many rows the pause holds.
Its times are the daemon's own strings, where `legion state` prints each time at whole seconds.
A caller from a pod whose plugin speaks a contract below the one that added the two keys is served the state with neither (`withoutPause`, `internal/api/shaping.go`).

The daemon logs four messages, each with the claim it is about where it has one:

- `pause: the project is paused`, with the pause, who paused, the reason and the claims asked to stop;

- `pause: a role stopped`, once for each stop, with the claim, the pause and whether the role is owed a launch (`launch_owed`);

- `pause: the project is resumed`, with the pause, who ended it and how many rows it held;

- `pause: a held row released`, once for each held row, with the row, its kind, its issue and its claim.

**Refusals.**

- A pause with a blank reason answers 400 `PAUSE_REASON_REQUIRED`.

- A second pause answers 409 `PROJECT_ALREADY_PAUSED`, with the pause that stands.

- A resume of a project that runs answers 409 `PROJECT_NOT_PAUSED`, with the project's last pause where one has ended.

- A daemon that cannot hold a pause answers 409 `PAUSE_UNAVAILABLE`, with the setting that turns the pause off.
  There are three: `runtime: tmux`, `runtime.kubernetes.idle_release.idle_minutes: 0` and `worker_wakes_per_minute: 0`.
  The pause stops and wakes roles as the idle release does, and the resume lets the held work out through the wake pacing, so a daemon without either cannot hold a pause.
  `legion config check` prints `pause unavailable: <setting>` for such a file, and still exits 0.
  A daemon that runs no workflow, because its `legion.yaml` names no `dispatch_url`, answers both a pause and a resume with the same code and no setting (`refuseWithoutPause`, `internal/api/pause.go`).
  On every other daemon, a resume is never refused for the configuration.

- While the project is paused, an operation that would start a turn of a role other than the controller answers 409 `PROJECT_PAUSED`, with the pause that stands, and changes nothing.
  These are the controller's `compact`, `fresh_session` and `retry`, the `resume_agent` and `replace_pod` of the controller or of the architect that owns the issue, and the operator's `legion claims resume`, `retry`, `compact`, `spawn` and `deliver`.
  The refusal's sentence ends by naming what lifts the pause: the controller's `resume` operation, which names no issue, or the operator's `legion project resume`.
  While a project release holds every start as well ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), each of them answers 409 `PROJECT_RELEASED` instead, because each route asks the release's refusal before the pause's (`releaseRefused` and `refusedWhilePaused`, `internal/api/server_refusals.go`).

- While a project release runs ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), a pause answers 409 `PROJECT_RELEASING`, at both doors, and writes nothing and stops no role; its sentence names the release, when it started and its bound.
  The release reads each pod's unpushed work through a running role and asks those roles to push it, so a pause that stopped them would have the release read their pods only through their launchers, with a narrower count, and delete them with nobody asked.
  A release runs from its record until it has finished its acts, or until a boot ended it: its record has no `finishedAt` and no `endedAt` (`ProjectRelease.Runs`, `internal/store/project_release.go`).
  The pause's transaction reads the release's record under the same lock as the release's own transaction, so of a pause and a release asked at the same moment one is refused.
  A pause once the release has finished is taken, although the release's mark still holds every start until the daemon's next boot: a finished release reads, asks, stops and deletes nothing more, and every claim it stopped is stored suspended by `project_release` (or by `operator` for a pod it left), so the pause stops no role then, and the next boot comes up paused, holding the start of each `project_release` claim it starts as a held `start` row until the resume (the controller gets no boot start and no pause hold, and a left pod's claims stay held as an operator's suspension).

A caller whose plugin speaks a contract below the one that added the pause is served each of these refusals as the plain failure, its `code` and `error` alone, with no `setting`, `pause` or `lastPause`, and is served the release records' resumes without their `pause`.
The contract the caller states in its request decides that, or, where it states none, the claims of the pod it asks from, as on the state (`placedByPod`, `internal/api/shaping.go`).

Against a daemon process that has run no release, `legion project release` ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)) answers 409 `PROJECT_PAUSED` while the project is paused and while a pause's hold stands on a pod, its dry run included, and records, stops and deletes nothing: a release reads a held pod in which no role process runs only through its launcher, whose count is narrower than its read through a role, asks nobody of it and deletes it, so the work its roles did not push could go with the pod uncounted.
The refusal names the pause that stands and each pod a pause still holds (`heldPods`), with the claims of the pod stored suspended by `released`.
Resume the project first, then end each pod's hold by resuming one role of the pod (`legion claims resume --claim <token>`), which works once the project runs, and run the release again.
A hold also ends with no role resumed once nothing needs its pod after the resume, when the release of a pod no claim owns deletes the pod or an update round replaces it.

**A restart or an upgrade.**
The daemon reads the open pause at boot, before it restores any claim, and again at every outbox sweep, which runs every 30 seconds.
No second daemon of the project boots beside a live one ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)), so the sweep's read is for a pause or a resume that a daemon of an earlier release, which takes no hold, made during an upgrade: it holds or frees this daemon's launches within one sweep.
The outbox's claim and the admission pass read the store each time they run, so they wait for no sweep.
A boot while the project is paused launches no session but the controller's.
It asks the stop of each live role that the pause has not asked yet.
It also asks again, at once, each stop that the pause still waits on, because the daemon that stopped held those stops in memory alone.
A boot that cannot read the pause does not start.
