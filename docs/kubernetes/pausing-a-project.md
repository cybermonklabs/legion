# Pausing a project

A project can be paused and resumed as a whole.
During Pause the daemon holds new admissions, launches and task delivery.
The controller can still launch and receive work during a pause it made.
Running sessions keep their processes and conversations, and their pods stay, unless the pause suspends the project's running Sandboxes (`suspendRunning`, below).
The daemon spreads the released work out only when a positive wake rate is configured.
Move an issue to `backlog` in Dispatch to stop its work.
Move it back to `todo` to make that work eligible again.
Run `legion claims stop --claim <token>` to stop one agent.

Three callers pause and resume, and none names a project, because each acts on the project of the daemon it calls:

- the project's controller, with the `pause` operation of its `legion` tool, which takes a `reason`, and the `resume` operation.
  They post `POST /legion/v1/project/pause` and `POST /legion/v1/project/resume` with a controller grant, and any other grant is refused 403 `CONTROLLER_REQUIRED`;

- the operator, with `legion project pause --reason <text> --operator-token-file <file>` and `legion project resume --operator-token-file <file>`.
  They post `POST /legion/v1/operator/project/pause` and `POST /legion/v1/operator/project/resume` with the operator's bearer.
  Each also takes `--config` and `--port`, and `--json`, which prints the daemon's answer as it served it;

- a person or a program with a Dispatch token that holds the settings scope, such as a personal agent token minted with `settings`.
  It posts `POST /legion/v1/project/pause` with `Authorization: Bearer <token>` and the body `{"reason": "<text>"}`, and `POST /legion/v1/project/resume` with the same header and the body `{}`, to the daemon's API port (`port`, 13370 by default).
  A body with a `grantId` key, whatever its value, takes the controller's path instead.
  The daemon asks its `dispatch_url` `GET /api/v2/me` with that token and none of its own, follows no redirect, and takes the call only when Dispatch answers 200 with a `scopes` list of strings that holds `settings` and a `project` that is null or the daemon's own.
  No Dispatch route shows the projects a personal token lists, so that list does not limit the call, as it does not limit the token's writes to a public project in Dispatch.
  Otherwise it refuses and changes nothing: 403 `DISPATCH_TOKEN_REFUSED` when Dispatch refuses the token, 403 `SETTINGS_SCOPE_REQUIRED` when the token lacks the scope or is limited to another project, and 502 `DISPATCH_UNVERIFIED` when Dispatch gives no answer within the client's bound, another status, or a body that is not the route's JSON.
  The pause or resume is recorded as the operator's.
  Neither the daemon's API nor Dispatch's check of a personal token uses the Envoy hub, so a daemon that is already serving takes the call while NATS is down or full, as long as Dispatch answers.
  A daemon that starts while NATS is down does not serve its API, and launches nothing, until NATS answers.

**Suspending the running Sandboxes.**
The body of `POST /legion/v1/project/pause`, from the controller's grant or from a settings token, also takes the optional boolean `suspendRunning`, false by default; the operator's route does not take it.
With `true`, the pause also sets `operatingMode: Suspended` on each Sandbox of the project (label `legion.dev/project`) that is not Suspended, one whose role is in a turn included, so that turn stops with its pod (`SuspendProject`, `internal/runtime/sandbox/project_suspend.go`).
The same write names the pause on the Sandbox in the annotation `legion.dev/suspended-by-pause`.
That annotation is the record of what the pause suspended, and it is on the Sandbox itself, so it holds across a daemon restart.
The pause's row keeps `suspend_running`.
While such a pause stands, the daemon holds the controller as under an operator's pause, and it makes or starts no pod of the project: a launch or relaunch, a repository cache's pod, a round's replacement pod and the warm pool are each refused or skipped (`startHeld`, `internal/runtime/sandbox/sandbox.go`).
Suspending a Sandbox ends its pod, and a disk that the pod owns goes with it ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), so work that the pod did not push is lost, as when an issue stops.
The resume first sets `Running` again each Sandbox whose annotation names the pause and that is still Suspended, takes the annotation off in the same write, and only then ends the pause.
A Sandbox that was Suspended before the pause stays Suspended, and one that is gone stays gone.
Each stopped role comes back by the daemon's usual relaunch once the pause has ended, in the pod that Agent Sandbox makes again.
When a write fails, the pause stands, and the call answers 502 `SANDBOXES_NOT_SUSPENDED` (the pause) or 502 `SANDBOXES_NOT_RESTORED` (the resume), with the `pause` and an error that names each Sandbox it could not write; a later resume tries the restore again.
On a daemon whose runtime runs no Kubernetes Sandboxes, such as tmux, a pause with `suspendRunning` stands and answers 502 `SANDBOXES_NOT_SUSPENDED`.
A pause without `suspendRunning` does not become one: resume, then pause again with it.
Its limits:

- after a rollback to a release that lacks `suspend_running`, whose way back drops the column, that release's resume leaves the suspended Sandboxes Suspended;

- a Sandbox that the daemon suspends for another cause while the pause stands, and that keeps the annotation, is set `Running` by the resume;

- a warm-pool pass or a repository cache write that read no hold just before the pause set it can still make a pod, and so can the warm pool at a boot before the daemon reads the open pause;

- the boot's probe Sandbox is not held, so a daemon can boot during such a pause.

The daemon's store keeps one row for each pause (`project_pauses`): when it began, who paused and why, and when it ended and who ended it.
Who is the controller, with the session it acted from, or the operator.
A project has at most one open pause, and any caller may end a pause that another made.
The record is in the store, so a pause holds across a daemon restart, and only a resume ends it.

**What the pause holds.**
Four gates hold the project's work:

- admission promotes no issue and starts no missing agent, and it tells nobody of a children-first wait (`promoteHolds` and `resumeSlottedEntries`, `internal/admit/admit.go`);

- no role launches, whatever asks for the launch: a phase start, a wake, a relaunch after a death, a displaced pod or a stale address, a stale-plugin refresh, or the boot's relaunch of an unfinished launch (`reserveWake` and `wakeNow`, `internal/supervise/wake.go`), but the controller under its own pause;
  A launch that reaches Pause before entering the wake pacing waits there without taking a place.
  A held role launch keeps its pacing turn if it had already reached it.
  A task start whose turn came during Pause joins the pacing again after Resume.

- no task leaves for a role but the controller under its own pause, so a task that a claim holds stays with that claim, the retry of a turn that a provider refused included (`sendPending`, `internal/supervise/delivery.go`);

- no outbox row that launches a role, hands it a task or a message, or starts a production check's look is claimable (`pauseHolds`, `internal/record/outbox.go`).
  These are the `supervise` rows whose op is `start`, and the rows of the kinds `notice`, `phase_ended`, `hook_prompt`, `cap_prompt` (a kept prompt to an agent of a task), `role_message`, `update_ask`, `agent_message`, `report_return`, `check_wake`, `check_bound`, `wait_due` and `goal_check_due`.
  A held row takes no lease, so it keeps its place and spends no retry.

**What still runs.**
An operator's pause holds new controller launches and tasks until Resume, while the controller's running process and turn continue.
The controller keeps its own launches and deliveries available during a pause it made, so it can answer people and resume the project (`supervise.Deps.PausedController`).
Other running roles finish their turns and continue background work, unless the pause suspended their Sandboxes.
During Pause, `POST /legion/v1/claims/task` can still remind a live role of the task it already took or an architect of its open acceptance.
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

**Running roles and held launches.**
The pause creates no role stop records.
The daemon keeps the original process, session and generation while the pause holds a replacement before it releases the original claim.
If the replacement already released its original claim, the daemon finishes stopping that process before holding the replacement until Resume.
A launch that reaches the pause gate waits for Resume.
The same gate holds a claim that this daemon owns for another project's issue.

A stop of the issue still takes effect during Pause.
Resume asks for eligible work and respects an issue's Backlog, Close and other stop records.

On upgrade, a pending `pause_stop` row from an earlier daemon is cancelled without stopping the role.
Where the earlier daemon already stopped a role and recorded that the pause owes it a launch, Resume keeps the exact claim generation and releases the owed launch.
This includes a launch recorded after Resume when an earlier stop cut the worker's start short.
For a task worker, the roster reads the queued claim before starting the owed launch.

**The pods.**
The pause neither deletes a pod nor saves its workspace, unless it suspends the running Sandboxes.
Pods retain the work on their disks.
The [repository cache sweep](the-repository-cache.md#the-repository-cache) stops when it observes the pause, so the resume can reuse the caches.
While the project is paused, the close of a left pod takes no pod (`paused`, [Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)), and no update round opens over a pod or replaces one:
a round already open waits for the resume (`roundClock.held`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The controller's `replace_pod` is refused 409 `PROJECT_PAUSED` before the daemon is asked, and 409 `POD_HELD_BY_PAUSE` where the pause began after that check read the project running (`api.PodUpdatePauseHeld`).
After the resume each pod is decided as at any other time: a resumed role works on in the pod it left.

**Messages while the project is paused.**
A task, notice or message that the daemon's outbox holds waits in its own row.
Dispatch keeps a person's answer, and the outbox keeps the daemon's tasks and notices.
Envoy messages to a role with no running session follow the [usual retention rules](a-message-to-a-role-no-live-session-holds.md#a-message-to-a-role-no-live-session-holds).

**The resume.**
A resume is one transaction and then the daemon's own steps (`store.Resume`, and `projectPause.Resumed` in `internal/daemon/pause.go`).
The transaction ends the pause, marks the outbox rows it held with `outbox.held_by_pause`, and cancels any pending stops left by an earlier daemon.
It also queues the starts an earlier daemon already recorded as owed.
Then the daemon clears its flag and, in this order:

- posts the end of the pause to every machine of the project (`supervise.ResumePause`), which releases the claim's held launch and sends any held task where it may now go;

- asks the supervisor to launch roles owed a start for issues the project does not record.

- applies the resume's fact (`intake.ProjectResumed`), which runs one admission pass.

- wakes every outbox lane of the project with a row, so the starts just queued and the rows the pause held run now.

Every launch goes through the wake pacing where `worker_wakes_per_minute` sets a rate (with `worker_wake_burst`, 1 by default), and at once where none is set, so a resume launches each session it starts once.
By default, no wake waits for a pacing turn.
To spread those starts out, set a positive `worker_wakes_per_minute` and restart the daemon before resuming.
Several role launches that received their pacing turns during the pause can start together at Resume.
A role's held rows find it launching or live and are delivered to it.
An earlier daemon's `pause_stop` row that is still present after Resume ends without acting.
A held message waits for its role to hold its topic again while that role is still active or has a launch owed, including a role stopped by an earlier daemon.
Another pause holds that message again.
An exit, failure, retirement or departure from the workflow ends that delivery.
Any other role message to a role with no live session finishes undelivered, as at any other time.
`wakesWaiting` on `GET /legion/v1/state` lists the launches that still wait in the pacing.
`legion state` prints them as its `wakes waiting:` line, and the summary of the controller's `read_state` counts them in its `wakes waiting <n>` line, with the moment the next one is due.
The admission pass promotes issues again, and each launch that it causes follows the same rule.

**What the state and the log show.**
During Pause, `GET /legion/v1/state` carries `paused` with the pause's `id`, `since`, `by` and `reason`.
Its `held` list shows each held outbox row, its kind, issue, claim where present, and the seconds it has waited.
The `waitsOn` list can show pending stops left by an earlier daemon.
While the project runs after a pause has ended, the state carries `lastPause` instead, the last pause with its `endedAt` and `endedBy`.
`legion state` prints one line for each: `paused: pause <id> since <time> by <who>: <reason>; waits on <n> claims — <ISSUE> <role>, …`, which names a claim whose token's agent is not its role with `(claim <token>)` after its `<ISSUE> <role>`, ends `waits on no claim` where the pause waits on none, and `last pause: pause <id> since <time> by <who>: <reason>; ended <time> by <who>`.
`<who>` is `the controller (session <id>)` or `the operator`.
The summary of the controller's `read_state` prints each line in the same words, and adds how many rows the pause holds.
Its times are the daemon's own strings, where `legion state` prints each time at whole seconds.
A caller from a pod whose plugin speaks a contract below the one that added the two keys is served the state with neither (`withoutPause`, `internal/api/shaping.go`).

The daemon logs these messages, each with the claim it is about where it has one:

- `pause: the project is paused`, with the pause, who paused, the reason and `suspend_running`;

- `pause: suspended the project's running Sandboxes`, with the pause and the Sandboxes it suspended, and a warning where a write failed;

- `outbox pause stop ended its stop row`, for a pending row left by an earlier daemon, with its cancellation;

- `pause: set running again the Sandboxes the pause suspended`, with the pause and those Sandboxes, before the resume ends the pause, and a warning where a write failed;

- `pause: the project is resumed`, with the pause, who ended it and how many rows it held;

- `pause: a held row released`, once for each held row, with the row, its kind, its issue and its claim.

**Refusals.**

- A pause with a blank reason answers 400 `PAUSE_REASON_REQUIRED`.

- A second pause answers 409 `PROJECT_ALREADY_PAUSED`, with the pause that stands.

- A pause with `suspendRunning` whose suspension fails answers 502 `SANDBOXES_NOT_SUSPENDED`, and a resume whose restore fails 502 `SANDBOXES_NOT_RESTORED`, each with the pause that stands (**Suspending the running Sandboxes**, above).

- A resume of a project that runs answers 409 `PROJECT_NOT_PAUSED`, with the project's last pause where one has ended.

- A daemon that runs no workflow, because its `legion.yaml` names no `dispatch_url`, answers both a pause and a resume 409 `PAUSE_UNAVAILABLE`, with a sentence that says why (`refuseWithoutPause`, `internal/api/pause.go`).
  Every other daemon holds a pause on every runtime, tmux included, whatever its wake pacing, and never refuses a resume for its configuration.

- While the project is paused, an operation that would start a turn of a role other than the controller answers 409 `PROJECT_PAUSED`, with the pause that stands, and changes nothing.
  These are the controller's `compact`, `fresh_session`, `retry` and `replace_pod`, and the operator's `legion claims retry`, `compact`, `spawn` and `deliver`.
  The refusal's sentence ends by naming what lifts the pause: the controller's `resume` operation, which names no issue, or the operator's `legion project resume`.
  While a project release holds every start as well ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)), each of them answers 409 `PROJECT_RELEASED` instead, because each route asks the release's refusal before the pause's (`releaseRefused` and `refusedWhilePaused`, `internal/api/server_refusals.go`).

- While a [project release](releasing-a-projects-pods.md#releasing-a-projects-pods) runs, both Pause routes answer 409 `PROJECT_RELEASING` without writing a pause.
  The refusal names the release, when it started and its bound.
  A release runs from its record until it has finished its acts, or until a boot ended it: its record has no `finishedAt` and no `endedAt` (`ProjectRelease.Runs`, `internal/store/project_release.go`).
  The pause's transaction reads the release's record under the same lock as the release's own transaction, so of a pause and a release asked at the same moment one is refused.
  Pause can begin after the release has finished.
  The release's finish has already ended its hold of the project's starts: each claim it stopped is stored queued over the session it kept, with `claims.release_stopped` set, until the read of the task roster that the finish asks for starts it again where its task is owed.
  A claim which that read has started keeps running under the pause, and the pause holds the start of each claim still marked until Resume.

Against a daemon process that has run no release, `legion project release` answers 409 `PROJECT_PAUSED` during Pause, including a dry run, without recording a release or deleting a pod.
The refusal names the pause that stands.
Resume the project first, and run the release again.

**A restart or an upgrade.**
The daemon reads the open pause at boot, before it restores any claim, and again at every outbox sweep, which runs every 30 seconds.
No second daemon of the project boots beside a live one ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)), so the sweep's read is for a pause or a resume that a daemon of an earlier release made during an upgrade: it holds or frees this daemon's launches within one sweep.
The outbox's claim and the admission pass read the store each time they run, so they wait for no sweep.
A boot while the project is paused launches no session but the controller's, and the controller's only while its own pause stands.
Pending stop rows left by an earlier daemon are expedited so they can be cancelled.
A boot that cannot read the pause does not start.
