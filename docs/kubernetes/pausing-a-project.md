# Pausing a project

A project can be paused and resumed as a whole.
While it is paused, its daemon admits no issue, and it launches no session and hands none a task, except the controller's while the controller's own pause stands.
Every other session stops with its conversation kept, and its pod stays.
Each task, notice, start and wake that arrives meanwhile waits for the resume.
The daemon spreads the released work out only when a positive wake rate is configured.
A pause is not a drain: it cuts off no turn that runs when it begins.
To stop one issue's work instead, move the issue to `backlog` in Dispatch, and back to `todo` to start the same work again; `legion claims stop --claim <token>` ends one agent at once.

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
An operator's pause stops the controller too, so its `project-paused` notice reaches the controller when the resume starts it again.
The controller's own pause or resume sends it no notice.

**What the pause holds.**
Four gates hold the project's work:

- admission promotes no issue and starts no missing agent, and it tells nobody of a children-first wait (`promoteHolds` and `resumeSlottedEntries`, `internal/admit/admit.go`);

- no role launches, whatever asks for the launch: a phase start, a wake, a relaunch after a death, a displaced pod or a stale address, a stale-plugin refresh, or the boot's relaunch of an unfinished launch (`reserveWake` and `wakeNow`, `internal/supervise/wake.go`), but the controller under its own pause;
  The launch takes no token from the wake pacing and arms no retry;

- no task leaves for a role but the controller under its own pause, so a task that a claim holds stays with that claim, the retry of a turn that a provider refused included (`sendPending`, `internal/supervise/delivery.go`);

- no outbox row that launches a role, hands it a task or a message, or starts a production check's look is claimable (`pauseHolds`, `internal/record/outbox.go`).
  These are the `supervise` rows whose op is `start`, and the rows of the kinds `notice`, `phase_ended`, `hook_prompt`, `cap_prompt` (a kept prompt to an agent of a task), `role_message`, `update_ask`, `merge_queue_removal`, `check_wake` and `check_bound`.
  A held row takes no lease, so it keeps its place and spends no retry.

**What still runs.**
A person stops the controller by pausing its project: an operator's pause stops the controller as it stops every other role (`store.Pause.HoldsController`).
Its stop waits for the end of the turn the controller is in, since a pause cuts no running turn, and the pause holds the controller's launches and tasks until the resume.
The controller's own pause never stops the controller, and holds none of its tasks, notices or ticks:
the controller is the session that resumes that pause and answers people meanwhile (`supervise.Deps.PausedController`).
Under `controller: operator` the daemon holds no controller claim, so nothing of this changes there.
Every outbox row outside the list above runs as before:
a stop (a `supervise` row of any other op, `issue_suspend`), the take-back of a stopped phase's task (a `supervise` row whose op is `retire_task`), a write to Dispatch (a status, a message, the published gate steps), every other row the list does not name, the Dispatch reads `pending_basis_seed` and `reparent_seed` among them, and each row of another project on the same database.
The reconcile of a tree's news of its approved design (`design_changes`) is such a row:
it reads Dispatch and records what changed, and it tells a role only by a news-only start, a `start` row that waits with the other held rows.
The entry sweep's backstop for that news queues no reconcile while the project is paused, and its first tick after the resume queues one for each tree still owed news (`queueOwedDesignNews`, `internal/daemon/design_news.go`).
The workflow still records what happens.
A handoff, a review, a CI result or a merge moves its issue's phase as it does while the project runs, and the start that the move writes waits with the other held rows.
Dispatch status writes still work during a pause.
`legion claims stop` still works, because it starts no turn.
The controller's `stop` still works too, with the agent's claim token.

**How each role stops.**
The pause's transaction asks for the stop of each live role of the project, the controller's under an operator's pause alone: one stop record (`project_pause_stops`, whose stop of the controller names no issue) and one `pause_stop` row in the outbox for each.
A live role is one whose claim has not failed to start.
A claim of another project's issue, which `legion claims spawn` makes under this daemon's own project, is part of the pause as every other claim is: the gates hold it, the pause stops it, and the resume launches it only for work that the pause held for it.
Its `pause_stop` row is keyed by the project rather than by the claim's issue, because the daemon's outbox serves only the rows of its own project's keys, and the row names the claim's issue in its payload (`pause.StopKey`, `internal/pause/pause.go`).
Once the transaction has committed, the daemon asks the stop of each live role that the transaction did not name, such as a launch that had passed the gate a moment before.
The pause is answered then.
The stops themselves run in the outbox, so a pause of several hundred roles does not wait on each of them.

- An idle or ready role stops at once.

- A role in a turn is not cut off: its claim answers that it is in a turn (`supervise.ErrInTurn`), and the role stops after that turn ends, with no deadline.
  A turn whose prompt's result is still to come ends when that result comes.
  The row asks again ten minutes after each such answer (`pauseStopWait`), and a boot while the project is paused asks each such stop again at once.

- A start still in flight is cancelled, and a launch under way (`launching`, `shim_connected` or `registered`) is stopped at once, since its agent has run no turn.

- A launch with no process behind it — a wake parked in the pacing, a launch at its issue pod's gate, or one waiting out the hour of its failed launches — has nothing to stop, and the stop takes that launch with it.

- A launch that reaches the gate while the project is paused runs nothing.
  The gate holds it with no timer, and the claim's next decision ends the claim's session for the pause (`pauseGate` and `pauseStopDue`, `internal/supervise/pause.go`).

Background work that a session still runs ends with its process.
A stopped role's claim is `queued` with its session kept.
A pause stop can retire the phase task the claim held.
A park, a close or a linger takes the issue out of the workflow, so the resume does not start it.
The record shows `stopped` when the role's session ended or the claim stood queued, `failed` when the daemon has no claim for the role or its claim failed to start, and `cancelled` when resume cancelled a stop that still waited.
When a worker's stop takes a parked launch, it records the launch it owes when it saves the claim's end.
Whichever transaction commits second, the resume or the stop, saves the start so it survives a daemon restart.
For an issue the project records, that transaction queues the workflow start in the outbox.
For an issue the project has no record of, it records the owed launch on the claim so the daemon can resume the same worker after a restart.
A start that the stop cuts short is owed its launch as a parked launch is, also when the resume commits before the stop's end, and also when that end fails once and the claim's own retry ends the start after the resume.
While the database does not take the write of the end that records that launch, or the end itself fails, the claim tries again at each probe interval, also after a probe whose decision failed before it reached the end.
For each launch the pause owes after the resume, the daemon also asks the task roster to read again once the end's decision has ended, since only the roster starts a Dispatch task worker's process.
A start that a project release cut after the resume is the release's: a late end of the stop does not take that cut as its own, ends nothing and owes no launch; the release's end ends the start, or, when the release cannot show that the start made no process, the start waits launching for the next boot's relaunch.
A record of the issue that another project's daemon keeps on the same database is no record of this daemon's, because its project is another: every read of an issue record by its key goes through the daemon's project-scoped records (`projectRecords.Issue`, `internal/daemon/daemon_records.go`), so the pause, its stop, the resume, a launch's ready and each failure after it read no such record.
The daemon also queues no outbox row keyed by another project's issue, since only that project's daemon runs such a row, against its own claims: every write of an outbox row by its key takes one rule (`claim.KeyOfProject`, `internal/claim/token.go`), so neither the stop of such a spawn nor its agent's ready queues a row of that issue or changes one.

**The pods.**
The pause neither deletes a pod nor saves its workspace.
A stopped role's pod stays with the work on its disk that its roles did not push.
The [repository cache sweep](the-repository-cache.md#the-repository-cache) stops when it observes the pause, so the resume can reuse the caches.
While the project is paused, the close of a left pod takes no pod (`paused`, [Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)), and no update round opens over a pod or replaces one:
a round already open waits for the resume (`roundClock.held`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The controller's `replace_pod` is refused 409 `PROJECT_PAUSED` before the daemon is asked, and 409 `POD_HELD_BY_PAUSE` where the pause began after that check read the project running (`api.PodUpdatePauseHeld`).
After the resume each pod is decided as at any other time: a resumed role works on in the pod it left.

**Messages while the project is paused.**
A task, a notice or a message of the daemon to a stopped role waits as its own outbox row, which the pause holds.
The pause keeps no message itself.
Dispatch keeps a person's answer, and the outbox keeps the daemon's tasks and notices.
Envoy keeps a message sent to a role topic for one hour when no live session holds the role, unless its sender asked Envoy to keep nothing (`roleKeepWindow` and `keepForNextHolder`, `packages/envoy/cmd/listener/role_keep.go`), and a role that a pause stopped is such a role.
The kept message reaches the role's session when that session runs again inside the hour, and Envoy tells the sender's session when it drops one, where the publish named that session.
So a role-topic message that is more than an hour old when its role comes back is gone, and no message to a stopped role starts it ([A message to a role no live session holds](a-message-to-a-role-no-live-session-holds.md#a-message-to-a-role-no-live-session-holds)).

**The resume.**
A resume is one transaction and then the daemon's own steps (`store.Resume`, and `projectPause.Resumed` in `internal/daemon/pause.go`).
The transaction ends the pause, marks each outbox row the pause holds with the pause (`outbox.held_by_pause`), deletes its `pause_stop` rows that have not run, and cancels each stop that still waits for a turn to end, so that role runs on.
The transaction also queues the starts already owed to issues the project records.
Then the daemon clears its flag and, in this order:

- posts the end of the pause to every machine of the project (`supervise.ResumePause`), which releases the claim's held launch and sends any held task where it may now go;

- asks the supervisor to launch roles owed a start for issues the project does not record.

- applies the resume's fact (`intake.ProjectResumed`), which runs one admission pass.

- wakes every outbox lane of the project with a row, so the starts just queued and the rows the pause held run now.

Every launch goes through the wake pacing where `worker_wakes_per_minute` sets a rate (with `worker_wake_burst`, 1 by default), and at once where none is set, so a resume launches each session it starts once.
By default, no wake waits for a pacing turn.
To spread those starts out, set a positive `worker_wakes_per_minute` and restart the daemon before resuming.
A role's held rows find it launching or live and are delivered to it.
A `pause_stop` row whose end its claim decides once the flag is cleared ends nothing and finishes (`supervise.ErrPauseEnded`), unless the stop cut the claim's start short: that end ends the start and records the launch the pause owes it, except for the controller, whose end records no launch (`oweLaunchAfterTheResume`, `internal/supervise/end.go`), and except for a start that a project release cut, which the end leaves to the release's end.
A role message that a pause held for a role that a pause stopped waits until the role is back and its session holds the role's topic, and then reaches it once (`heldMessageOwed`, `internal/daemon/outbox.go`).
A second pause that begins before the role is back holds the row again, and the row still reaches the role once it is back.
The row ends undelivered on these events alone: a root's own exit, a failure, a retirement, and the issue leaving the workflow before the role is back, a lingering tree and a backlog included.
Any other role message to a role with no live session finishes undelivered, as at any other time.
`wakesWaiting` on `GET /legion/v1/state` lists the launches that still wait in the pacing.
`legion state` prints them as its `wakes waiting:` line, and the summary of the controller's `read_state` counts them in its `wakes waiting <n>` line, with the moment the next one is due.
The admission pass promotes issues again, and each launch that it causes follows the same rule.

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

- `outbox pause stop ended its stop row`, with the issue, the claim, the pause, how the stop ended and why, and the outbox row where the stop's executor ended the stop.
  The executor logs it for each stop it ends.
  The claim's end can also end the stop, with the launch the pause owes the claim, or record a stopped stop for a claim the pause holds no open or stopped stop of.
  Where that end stopped a running process (a booting worker's among them), `projectPause.launchOwed` logs it, with no row, once that end commits, also when the machine retries a failed write.
  Such an end that stops no running process logs no line: a parked launch, a start the stop cancels before it records a process, and a claim whose process is already gone; its row in `project_pause_stops` records `launch_owed`;

- `pause: the project is resumed`, with the pause, who ended it and how many rows it held;

- `pause: a held row released`, once for each held row, with the row, its kind, its issue and its claim.

**Refusals.**

- A pause with a blank reason answers 400 `PAUSE_REASON_REQUIRED`.

- A second pause answers 409 `PROJECT_ALREADY_PAUSED`, with the pause that stands.

- A resume of a project that runs answers 409 `PROJECT_NOT_PAUSED`, with the project's last pause where one has ended.

- A daemon that runs no workflow, because its `legion.yaml` names no `dispatch_url`, answers both a pause and a resume 409 `PAUSE_UNAVAILABLE`, with a sentence that says why (`refuseWithoutPause`, `internal/api/pause.go`).
  Every other daemon holds a pause on every runtime, tmux included, whatever its wake pacing, and never refuses a resume for its configuration.

- While the project is paused, an operation that would start a turn of a role other than the controller answers 409 `PROJECT_PAUSED`, with the pause that stands, and changes nothing.
  These are the controller's `compact`, `fresh_session`, `retry` and `replace_pod`, and the operator's `legion claims retry`, `compact`, `spawn` and `deliver`.
  The refusal's sentence ends by naming what lifts the pause: the controller's `resume` operation, which names no issue, or the operator's `legion project resume`.
  While a project release holds every start as well ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), each of them answers 409 `PROJECT_RELEASED` instead, because each route asks the release's refusal before the pause's (`releaseRefused` and `refusedWhilePaused`, `internal/api/server_refusals.go`).

- While a project release runs ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), a pause answers 409 `PROJECT_RELEASING`, at both doors, and writes nothing and stops no role; its sentence names the release, when it started and its bound.
  The release reads each pod's unpushed work through a running role and asks those roles to push it, so a pause that stopped them would have the release read their pods only through their launchers, with a narrower count, and delete them with nobody asked.
  A release runs from its record until it has finished its acts, or until a boot ended it: its record has no `finishedAt` and no `endedAt` (`ProjectRelease.Runs`, `internal/store/project_release.go`).
  The pause's transaction reads the release's record under the same lock as the release's own transaction, so of a pause and a release asked at the same moment one is refused.
  A pause once the release has finished is taken, although the release's mark still holds every start until the daemon's next boot: a finished release reads, asks, stops and deletes nothing more, and every claim it stopped is stored queued over the session it kept, with `claims.release_stopped` set, so the pause stops no role then, and the next boot comes up paused, holding the start of each claim the release stopped as a held `start` row until the resume (the controller gets no boot start and no pause hold).

Against a daemon process that has run no release, `legion project release` ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)) answers 409 `PROJECT_PAUSED` while the project is paused, its dry run included, and records, stops and deletes nothing: the pause stopped each role's session, and a release reads a pod in which no role process runs only through its launcher, whose count is narrower than its read through a role, asks nobody of it and deletes it, so the work its roles did not push could go with the pod uncounted.
The refusal names the pause that stands.
Resume the project first, and run the release again.

**A restart or an upgrade.**
The daemon reads the open pause at boot, before it restores any claim, and again at every outbox sweep, which runs every 30 seconds.
No second daemon of the project boots beside a live one ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)), so the sweep's read is for a pause or a resume that a daemon of an earlier release made during an upgrade: it holds or frees this daemon's launches within one sweep.
The outbox's claim and the admission pass read the store each time they run, so they wait for no sweep.
A boot while the project is paused launches no session but the controller's, and the controller's only while its own pause stands.
It asks the stop of each live role that the pause has not asked yet.
It also asks again, at once, each stop that the pause still waits on, because the daemon that stopped held those stops in memory alone.
A boot that cannot read the pause does not start.
