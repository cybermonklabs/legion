# Pausing a project

A project can be paused and resumed as a whole.
While it is paused, its daemon admits no issue, and it launches no session and hands none a task, except the controller's while the controller's own pause stands.
Every other session stops with its conversation kept, and its pod stays.
Each task, notice, start and wake that arrives meanwhile waits.
A resume releases held work at once when pacing is off, or through the wake pacing when a rate is set.
Set `worker_wakes_per_minute` before resuming a large project if you need to bound that wave.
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

`start_paused: true`, a top-level key of `legion.yaml` (default `false`), makes the daemon open a pause by the operator at its boot, before its first admission pass and before it restores or launches any claim, where no pause is open.
A daemon on an empty database then admits nothing and starts nothing until `legion project resume`.
It is how a project moves to a new release paused: set the key, start the new release, read its state, and resume.
A deployment that leaves the key set pauses again at each boot, so take it out once the project runs.

**What the pause holds.**
Four gates hold the project's work:

- admission promotes no issue and sends no owed entry, and it tells nobody of a stalled tree or of a children-first wait (`promoteHolds` and `convergeEntries`, `internal/admit/admit.go`);

- no role launches, whatever asks for the launch: a phase start, a wake, a relaunch after a death, a displaced pod or a stale address, a stale-plugin refresh, the stall backstop, or the boot's relaunch of an unfinished launch (`reserveWake` and `wakeNow`, `internal/supervise/wake.go`), but the controller under its own pause;
  The launch takes no token from the wake pacing and arms no retry;

- no task leaves for a role but the controller under its own pause, so a task that a claim holds stays with that claim, the retry of a turn that a provider refused included (`sendPending`, `internal/supervise/delivery.go`);

- no outbox row that launches a role, hands it a task or a message, or starts or ends a production check's look is claimable (`pauseHolds`, `internal/record/outbox.go`).
  These are the `supervise` rows whose op is `start`, and the rows of the kinds `notice`, `phase_ended`, `hook_prompt`, `cap_prompt` (a kept prompt to an agent of a task), `role_message`, `update_ask`, `merge_forward`, `merge_queue_removal`, `check_wake`, `check_look` and `check_bound`.
  A held row takes no lease, so it keeps its place and spends no retry.

**What still runs.**
A person stops the controller by pausing its project: an operator's pause stops the controller as it stops every other role (`store.Pause.HoldsController`).
Its stop waits for the end of the turn the controller is in, since a pause cuts no running turn, and the pause holds the controller's launches and tasks until the resume.
The controller's own pause never stops the controller, and holds none of its tasks, notices or ticks:
the controller is the session that resumes that pause and answers people meanwhile (`supervise.Deps.PausedController`).
Under `controller: operator` the daemon holds no controller claim, so nothing of this changes there.
Every outbox row outside the list above runs as before:
a stop (a `supervise` row of any other op, `issue_suspend`, `issue_release`), the take-back of a stopped phase's task (a `supervise` row whose op is `retire_task`), a write to Dispatch (a status, a message, the published gate steps), every other row the list does not name, the Dispatch reads `pending_basis_seed` and `reparent_seed` among them, and each row of another project on the same database.
The reconcile of a tree's news of its approved design (`design_changes`) is such a row:
it reads Dispatch and records what changed, and it tells a role only by a news-only start, a `start` row that waits with the other held rows.
The entry sweep's backstop for that news queues no reconcile while the project is paused, and its first tick after the resume queues one for each tree still owed news (`queueOwedDesignNews`, `internal/daemon/design_news.go`).
The workflow still records what happens.
A handoff, a review, a CI result or a merge moves its issue's phase as it does while the project runs, and the start that the move writes waits with the other held rows.
`legion claims stop`, `legion issue status` and the controller's `set_status` still work, because none of them starts a turn, and so does the controller's `stop`, one of the actions on an agent (stop, retry, compact and fresh session of one agent, named by its issue and role), which the daemon serves to the project's controller alone.

**How each role stops.**
The pause's transaction asks for the stop of each live role of the project, the controller's under an operator's pause alone: one stop record (`project_pause_stops`, whose stop of the controller names no issue) and one `pause_stop` row in the outbox for each.
A live role is one whose claim has not failed to start.
A claim of another project's issue, which `legion claims spawn` makes under this daemon's own project, is part of the pause as every other claim is: the gates hold it, the pause stops it, and the resume launches it only for work that the pause held for it.
Its `pause_stop` row is keyed by the project rather than by the claim's issue, because the daemon's outbox serves only the rows of its own project's keys, and the row names the claim's issue in its payload (`pause.StopKey`, `internal/pause/pause.go`).
Once the transaction has committed, the daemon asks the stop of each live role that the transaction did not name, such as a launch that had passed the gate a moment before.
The pause is answered then.
The stops themselves run in the outbox, so a pause of several hundred roles does not wait on each of them.

- An idle or ready role stops at once.

- A role in a turn is not cut off: its claim answers that it is in a turn (`supervise.ErrInTurn`), and the role stops when that turn ends, with no deadline.
  The end of the turn asks the role's `pause_stop` row again at once (`supervise.Deps.TurnOver`, `projectPause.turnOver` in `internal/daemon/pause.go`), so a turn the agent starts after the pause puts the stop off only to that turn's end.
  A turn whose prompt's result is still to come ends when that result comes.
  The row also asks again ten minutes after each such answer (`pauseStopWait`), for a turn whose end no daemon saw, and a boot while the project is paused asks each such stop again at once.

- A start still in flight is cancelled, and a launch under way (`launching`, `shim_connected` or `registered`) is stopped at once, since its agent has run no turn.

- A launch with no process behind it — a wake parked in the pacing, a launch at its issue pod's gate, or one waiting out the hour of its failed launches — has nothing to stop, and the stop takes that launch with it.

- A launch that reaches the gate while the project is paused runs nothing.
  The gate holds it with no timer, and the claim's next decision ends the claim's session for the pause (`pauseGate` and `pauseStopDue`, `internal/supervise/pause.go`).

Background work that a session still runs ends with its process.
A stopped role's claim is `queued` with its session kept, and nothing of the pause is stored on the claim.
The end retires the phase task the claim held, and the resume gives each phase owner its phase's work again (below).
A park, a close or a linger takes the issue out of the workflow, so the resume does not start it.
Each stop ends its stop record (`store.Store.EndPauseStop`): `stopped` where the role's session ended or the claim stood queued with nothing to stop, `failed` where the claim has failed to start, and `cancelled` where the resume came first.
A stop writes no `start` row, sets no timer and holds no pod.
A record of the issue that another project's daemon keeps on the same database is no record of this daemon's, because its project is another: every read of an issue record by its key goes through the daemon's project-scoped records (`projectRecords.Issue`, `internal/daemon/daemon_records.go`), so the pause, its stop, the resume, a launch's ready and each failure after it read no such record.
The daemon also queues no outbox row keyed by another project's issue, since only that project's daemon runs such a row, against its own claims: every write of an outbox row by its key takes one rule (`claim.KeyOfProject`, `internal/claim/token.go`), so neither the stop of such a spawn nor its agent's ready queues a row of that issue or changes one.

**The pods.**
The pause neither deletes a pod nor saves its workspace.
A stopped role's pod stays with the work on its disk that its roles did not push.
The pause keeps none of the project's repository caches, since no role that reads one runs while it stands:
the orphan sweep makes no cache and deletes each one with its volume, and the first sweep after the resume makes them again ([The repository cache](the-repository-cache.md#the-repository-cache)).
While the project is paused, the release of a pod no claim owns and the close of a left pod take no pod (`paused`, [Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)), and no update round opens over a pod or replaces one:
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
Then the daemon clears its flag and, in this order:

- posts the end of the pause to every machine of the project (`supervise.ResumePause`), which lets a launch that the gate held into the wake pacing and sends a task that the claim held where it may now go;

- applies the resume's fact (`intake.ProjectResumed`).
  Its workflow handler queues the start of each queued owner of an open step in a running tree, the ones the pause stopped among them, on the work of the entry it stands behind or else the phase's resume task, as a daemon's boot does (`workflow.Engine.projectResumed`).
  No record of what the pause stopped decides what starts.
  An issue out of the workflow, `backlog` among them, has no phase owner, so the resume queues no start of its claims.
  Its admission handler runs one pass;

- wakes every outbox lane of the project with a row, so the starts just queued and the rows the pause held run now.

Every launch goes through the wake pacing where `worker_wakes_per_minute` sets a rate (with `worker_wake_burst`, 1 by default), and at once where none is set, so a resume launches each session it starts once, and never all of them at once.
A role's held rows find it launching or live and are delivered to it.
A `pause_stop` row whose end its claim decides once the flag is cleared ends nothing and finishes (`supervise.ErrPauseEnded`).
A role message that a pause held for a role that a pause stopped waits until the role is back and its session holds the role's topic, and then reaches it once (`heldMessageOwed`, `internal/daemon/outbox.go`).
A second pause that begins before the role is back holds the row again, and the row still reaches the role once it is back.
The row ends undelivered on these events alone: a root's own exit, a failure, a retirement, and the issue leaving the workflow before the role is back, a lingering tree and a backlog included.
Any other role message to a role with no live session finishes undelivered, as at any other time.
`wakesWaiting` on `GET /legion/v1/state` lists the launches that still wait in the pacing.
`legion state` prints them as its `wakes waiting:` line, and the summary of the controller's `read_state` counts them in its `wakes waiting <n>` line, with the moment the next one is due.
The admission pass promotes issues again, and each launch that it causes takes the same pacing.

A long queue at the resume is not reported as stuck.
The architect-stalled wake reads none of its arms while the project is paused, and after a pause each arm counts its time from no earlier than the end of the latest pause (`stallFloor`, `internal/admit/architect_stall.go`).
Its took-nothing arm counts nothing while the architect's launch waits in the pacing, and its slow-before-gate arm counts from no earlier than the architect's last ready after the pause's end and, once the architect has confirmed its entry's task, than that confirmation (`tookNothingSince` and `architectSlowBeforeGate`).
The stalled-tree notice and the entry sweep's gate say nothing while the project is paused, because the admission pass promotes nothing then and the gate answers no (`promoteHolds` and `OwesEntryWork`, `internal/admit/admit.go`).
After a pause a tree is told it has stopped only once `stalled_tree_notice_hours` has passed since the pause ended, and the notice still names how long the tree has been quiet (`tellStalledTrees`, `internal/admit/stalled.go`).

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

- `outbox pause stop ended its stop row`, once for each stop, with the row, the issue, the claim, the pause, how the stop ended and why;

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

A caller whose plugin speaks a contract below the one that added the pause is served each of these refusals as the plain failure, its `code` and `error` alone, with no `pause` or `lastPause`.
The contract the caller states in its request decides that, or, where it states none, the claims of the pod it asks from, as on the state (`placedByPod`, `internal/api/shaping.go`).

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
