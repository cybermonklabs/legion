# Releasing a project's pods

`legion project release --operator-token-file <file> [--config <legion.yaml>] [--port <port>] [--bound <duration>] [--wait <duration>] [--dry-run] [--json]` empties the daemon's cluster of its project's pods before those pods move to another Kubernetes cluster ([Moving a project's pods to another cluster](moving-a-projects-pods-to-another-cluster.md#moving-a-projects-pods-to-another-cluster)).
It reads no workspace and asks no role anything: it waits for each role in a turn or reporting background work, up to a bound, and for each started agent with an unfinished task, with no bound, then stops every role process of the project and deletes every Sandbox of the project in its namespace.
It saves no workspace, so work that no role pushed goes with its pod, and the daemon itself does not move.
Run it as the first step of that move.
It does not serve a move onto tmux: no test of it boots a daemon of the tmux runtime after a release, and a daemon on the tmux runtime refuses it (`409 PROJECT_RELEASE_NO_POD`), since that runtime runs no pod.
That move has its own steps (docs/deployment.md, "Moving a project onto tmux").
A daemon that runs no workflow, whose `legion.yaml` names no `dispatch_url`, refuses it too (`409 PROJECT_RELEASE_NO_WORKFLOW`) and deletes nothing, since it has no boot step that starts the claims a release stops.
A move made without the release, with the daemon stopped and the Sandboxes deleted by hand, charges claims a launch failure or a death at the restart (`handDeletion`, `packages/daemon/internal/daemon/project_move_test.go`); like the release, it loses the work no role pushed.

The command finds the daemon as every operator command does (`--config`, `--port`) and starts the release with `POST /legion/v1/operator/project/release`.
`GET` on the same route answers the newest release of the project, with its progress while it runs and its result once it finished, and `404` when none ran.
A second `POST` to the same daemon process, a dry run's included, answers the release that process ran and starts no other, so the command run again reads the release.

While the project is paused ([Pausing a project](pausing-a-project.md#pausing-a-project)), a daemon process that has run no release answers the release `409 PROJECT_PAUSED`, its dry run included, and records, stops and deletes nothing.
The refusal names the pause that stands under `pause`.
The command prints the refusal and exits 1.
Resume the project (`legion project resume`) to release eligible work, then run the release again.
The daemon reads the pause before the release sets its mark, and again in the transaction that records the release, which takes the same lock as the pause's own transaction, so of a pause and a release asked at the same moment one is refused.
A daemon process that has run a release answers that release, its dry run included, before it reads the pause, as it does with no pause, since that answer starts nothing: a pause is refused while the release runs (below), so a pause that holds the project then was taken once the release had finished, and the command run again prints that release and exits as it does with no pause.

The release does five things, in this order:

1. It sets a mark in the daemon's memory, and then records itself in the daemon's database.
   The mark comes first, before the record and before the release reads which claims it stops, and every role start reads the mark once more just before its role starts, so a start either sees the mark or is among the claims the release stops.
   Once the mark is set, the release waits for an orphan sweep that began before the mark to end its orphan reconciliation, its stale-plugin refresh and its pod update rounds, before it records itself or stops or deletes anything; every sweep after reads the mark and skips those three (`sweepOnce`, `packages/daemon/internal/daemon/daemon_reconciliation.go`).
   So no pod update round writes the record of a replacement after the release has settled the records of the round's pod (step 4), and no round ends as replaced over a pod the release deleted.
   A command stopped while the release waits for that sweep ends the wait: the daemon clears the mark again and records nothing, and every sweep after runs those three again.

   - A record that does not commit clears the mark again, and the command prints the daemon's refusal: so does one whose transaction finds that a pause committed after the first read of the pause, which the release answers `409 PROJECT_PAUSED` as above.
     The record's start is the moment of the write that commits, and the bound counts from that start.
     The daemon tries to record the release for a tenth of the bound, and for at least 2 seconds, and waits up to 2 seconds more for a commit it has already sent.
     A record whose commit the daemon has not sent by then, or that the store says did not commit, is refused as one that does not commit, above.
     A record whose commit the daemon has sent, and whose outcome the store has still not said by then, is refused too: the daemon clears the mark, and the command prints the daemon's refusal, which says `the store did not say whether the transaction committed`.
     But that record may have committed, or may still commit, and a record that commits so has no release that runs it.
     It refuses every pause (`409 PROJECT_RELEASING`) until a release that the operator runs again finishes, and every close of a left pod until the daemon's next boot.
     So run `legion project release` again: since the earlier start was refused, the daemon sets the mark again and records and runs a new release, as at a first run.
     Once that release has finished, its record is the project's newest, and a pause is taken again; the earlier record stays unfinished until the next boot ends it.

   - From the mark until the release finishes, the daemon starts nothing of the project: it creates no Sandbox, pod, repository cache or image probe, starts no role process, and hands no claim a task.
     The operator's spawn, retry and deliver, a fresh session and a compaction, and the controller's `retry` and `replace_pod` (`POST /legion/v1/agents/retry` and `issues/pod-update`) are refused `409 PROJECT_RELEASED` (`… refused: the project release holds every start until it finishes`); the controller's `stop`, `set_p0_bound` and `clear_p0_bound`, and the operator's `legion project set-p0-bound` and `clear-p0-bound`, start nothing directly and still run (any start a P0 bound change's pass queues waits in the outbox until the release finishes).
     A pause is refused `409 PROJECT_RELEASING` until the release has finished, and taken once it has ([Pausing a project](pausing-a-project.md#pausing-a-project)), so a project is paused under the mark only once the release has finished.
     A project that is paused as well gets the same refusal, not the pause's `PROJECT_PAUSED`, because each of those routes asks the release's refusal first ([Pausing a project](pausing-a-project.md#pausing-a-project)).
     A task, notice, message or start that comes due waits in the database until the release finishes.
     The finish ends the hold at once, with no boot (`projectReleaser.completed`, `internal/daemon/projectrelease.go`): it makes each start the release held due (`expediteReleaseHeldStarts`, `internal/daemon/outbox_lanes.go`), sends each task the supervisor held for a running role, and asks the task roster to read every issue again, so each task start the release held goes once; any other held row keeps its due time.
     A delivery to a claim the release stopped still waits for that claim's next start (below).
     The finish of a release ends that release's hold only: an earlier release's finish whose notice comes late leaves a later release's hold standing.
     A finish the database recorded but whose notice this process missed ends the hold at the next read of the task roster, which a gap in Dispatch's event stream asks for (`recoverReleaseEnd`, `internal/daemon/projectrelease_stop.go`), and a restart reads it from the database.
     So a finished release no longer keeps the project's roles off this cluster: when the project moves, stop the daemon as soon as the command exits 0 ([Moving a project's pods to another cluster](moving-a-projects-pods-to-another-cluster.md#moving-a-projects-pods-to-another-cluster)).
     An alert does not wait: a controller notice of an alert kind (`claim-write-refused`, `session-store-fault`, `worker-stalled`, `stall-stopped` or `core-obligation-alert`, `record.ClassAlert`) prompts no role and goes to the deployment's alert route while the release runs, which posts it where the route has a topic and logs it as undelivered where it has none (`record.HeldByProjectRelease`).
     The queued workspace check of the close of a pod whose issue left the workflow is finished and acts on nothing more: the first idle pass after the release finishes checks again each such pod that still stands.
     The daemon still serves its API, and `legion state --json` shows the release and its result as `projectRelease`.
     The daemon's state events do not wait: they start or prompt no role, so each claim the release stops goes out as a change of that claim's state on the project's state lane.
     `projectRelease` is no part of what Dispatch observes of the daemon, so the release's start, its pods' lines and its end at the next boot publish no event of their own.

2. It reads no issue pod's workspace, through a role's shim or through the pod's launcher, and it asks no role to push its work or to answer.
   So nothing a pod's workspace holds keeps the pod: a commit no role pushed and a changed working copy go with the pod, and the pod's line counts neither.

3. Each issue pod, on its own and all pods at the same time, waits while a role of it is in a turn or its last activity report names a running subagent or background job, until none of its roles does or until the bound.
   A report that has not come holds nothing, and neither does a report the daemon cannot read.
   The release reads the roles' activity reports again every 5 seconds.
   A pod none of whose roles is in a turn or reports such work is not held, and neither is a pod in which no role runs.
   The bound is `--bound`, or the daemon's `pod_update_grace_minutes` (30 minutes by default), one moment for every pod, counted from the release's start, and at it the release cuts each turn that still runs.
   A pod is held as well while a started agent of it has begun a task that is unfinished, between its turns and in a declared wait too, and no bound ends that hold: the bound comes, the release logs once that the task still holds the pod, and it goes on waiting.
   The hold is the one an update round reads ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), `unfinishedTask`): it ends when Dispatch takes the task's report, when another attempt replaces the task, when the task leaves the plan, when the agent's process ends, or when a person or the controller stops the agent.
   An agent whose report Dispatch took holds nothing, though it stays idle in the pod.
   The release logs which hold keeps the pod, an unfinished task or a turn or background work, and logs it again when that changes: a task can end while a turn goes on, and from then on the bound ends the wait.

4. As each pod's wait ends, it stops its role processes.
   It waits until the database holds each of the pod's claims queued, which the release's end leaves with its session kept and the release's mark set (`claims.release_stopped`), or until `worker_stop_timeout_seconds` passed after the later of the stop and the bound.
   A role in a turn is stopped at once: the release's end cuts the turn off and keeps its task for the claim's next start, so the release does not wait for the turn.
   It reads each claim from the database, not from the daemon's memory, so a claim whose end the database did not take keeps the pod from being deleted, and the pod is left.
   A claim that failed meanwhile, or that another end left queued first, holds no process, so the release does not wait for it, and its line names how it ended.
   Then it deletes the pod's Sandbox, with the pod and its disk.
   A kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) is a volume claim the Sandbox owns, so it goes with the Sandbox too, as at a suspension of the issue (`SuspendIssue`).

   - Under the pod's launch turn, which the delete holds, and before the delete writes anything, it settles each standing record of a replacement of the pod that an update round or a launch wrote before acting (`pod_replacements`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), reading each act from the Kubernetes API as the next boot's sweep would.
     A record whose act was not made, the pod still running as the issue's own, is forgotten, and the daemon logs one line naming the issue, the pod and the record's operation: such a record is one the release's mark left standing, a launch that read the round's pod as replaced just before the mark and was then refused, or a round's replacement whose call failed, one that ran out waiting for the pod's launch turn among them, which no sweep reads while the mark holds.
     Left standing, it would read as made once the pod is gone, and the next boot would finish it, and end as replaced the round it belongs to, where it has one, although that replacement never took the pod.
     A record whose act was made took an earlier pod, and it stands: the next boot finishes it and ends the round it belongs to, where it has one.
     A record the daemon cannot say was made, or whose read failed, leaves the pod, with a reason that names the record's operation and what was uncertain or failed, and the release forgets no record of the pod then, since it reads every record of the pod before it forgets any.
     A forget that fails leaves the pod too, with a reason that names that record's operation and the error, and each record the release forgot before it stays forgotten.
     When the daemon cannot read the records from its database, the pod is left with a reason that says the records could not be read, with the error, and names no record.

   Then it ends the pod's hold streaks; when it cannot end them, it logs the error and goes on, and the streaks stand until the idle pass reads the issue after the release finishes.
   A pod no role held is deleted as soon as its stop is done.
   What a turn the bound cuts wrote goes with the pod.
   The daemon pushes nothing for a role.
   The release opens no pod update round, replaces no pod, and takes each claim it stops out of any round it was in.
   A pod update round still open over the pod passes over a claim the release stopped, as it passes over every claim whose session the daemon ended: it neither asks that claim nor waits for it, since only that claim's next start brings it back ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
   A claim of the project whose issue has no Sandbox, one whose role is starting where no pod stands yet, is stopped at the same time as the pods and waited for in the same way, and its line says so when it was not stored stopped in that time.

5. Once every issue pod ended, it lists the project's Sandboxes again, from the Kubernetes API rather than the daemon's watch of it, since a Sandbox whose create the daemon sent just before the mark can land after the first list.
   Each Sandbox that the first list did not hold gets a line: an issue's pod is taken as in steps 3 and 4, from its claims as they stand then, and every other Sandbox goes with the rest of this step.
   A list that fails here is tried again, up to four tries 10 seconds apart, as the release's first list is, and one that fails each time stops the release short.
   Then it stops the claim of the project's controller, where the daemon runs one, and waits for it as for an issue pod's claims; a controller in a turn has its turn cut off at once.
   Then it deletes the project's other Sandboxes one at a time, in the order of their names, those of the second list after those of the first: the repository caches (`legion-<project>-cache-…`) come before the controller's pod (`legion-<project>-controller`), and any image-probe Sandbox (`legion-probe-<project>-…`) takes its place in that order.

Then the release finishes: it writes its finish and its result to the daemon's database, and a finish the database does not take is written again, a second later and then up to 10 seconds apart, until the database takes it or the daemon stops.
The command reads the release every 5 seconds until it finishes.
Then it prints one line for each Sandbox, `sandbox <name> <kind> <issue> <outcome>`, and one for each claim it stopped, `claim <token> <issue> <role> <session> <how it ended>`, or with `--json` the daemon's object.
Every Sandbox's outcome is `deleted` or `left` (with its reason).
An issue pod's line counts no commit and names no asked role.
A release an earlier daemon recorded can still read `deleted_clean`, `deleted_unread`, `deleted_lost` or `deleted_read_refused`, the outcomes of that daemon's read of the pod's workspace, with the counts and asked roles it recorded.
While the release has not ended a Sandbox's line yet, its outcome is `waiting`, and a line still `waiting` when the release finishes, stops short, or is ended by a boot counts as a Sandbox left.
The line of a claim the release stopped ends `project_release (the next boot starts it)` when the next boot starts it (below), and `legion claims list` shows such a claim `queued`, its session kept, until a start brings it back: in a daemon left running, that can be the read of the task roster that the finish asks for (below).
A claim of an issue that left the workflow which the next boot leaves stopped carries `project_release (the next boot does not start it)`, and so does a claim of a tree that lingers or waits in the line, which the next boot leaves to the re-admission or the promotion that starts it (below), or one whose root has no record.
So does a claim on the step of a stopped task, which the next boot leaves to the task's restart (below).
A root architect whose issue's task custody holds it is left by the next boot to the issue's task roster, so its line says the next boot starts it only where the roster would: a ready task runs on the architect, because its attempt already has a launch or an imported delivery on the architect or because Dispatch opens its attempt on the architect, the issue holds an admission slot, and no stop a person gave after the architect's last start holds that task.
Where only Dispatch can tell which worker a ready task gets, or only admission can tell when the issue gets the slot the roster needs, the release cannot tell, and the line ends `project_release (whether the next boot starts it is not known)` and gives the reason in parentheses; `legion state --json` shows such a line with `bootStartUnknown` true and `bootStarts` false.
A root architect that waits for a task import of its issue that the daemon has still to finish gets that line too, with that wait as the reason: the import alone decides whether the next boot starts the architect.
A claim that failed during the release, or that another end left queued first, names that state and carries `(the next boot does not start it)`.
When the release recorded a detail for a claim, such as a stop that was not stored in time, the line appends that detail in parentheses after those words.
When the release could not read the claims at its end, each claim's line says that how the claim stands is not known, and names the error.
When it read the claims but not which of them the next boot starts, each line keeps how its claim ended, and the line of each claim the release stopped says whether the next boot starts it is not known, and names the error.
Where it could not read the next start of one root architect alone, as where Dispatch has not caught up with the architect's issue, only that architect's line says so, and names the error.
The command exits 0 once the release finished and left no Sandbox of the project.
It exits 1 when the release left a Sandbox, stopped short, or was ended by a boot before it finished, when the daemon refused, and when `--wait` ended first, which it says.
By default `--wait` is the release's bound plus 30 minutes once the daemon answers with a release, and `--bound` plus 30 minutes (30 minutes with no `--bound`) before the daemon answers and for a dry run.
When the wait ends after the daemon answered with the release, between two reads or inside one, the command prints the release as it last read it and says that the release goes on in the daemon.
When the wait ends before the daemon answered the `POST`, the command says that the release may not have started: a request that ends while the release waits for the sweep, or before its record commits, makes the daemon clear the mark again and run no release (step 1), and a release whose record committed first goes on with its answer lost.
Run the command again: it starts the release, or reads the one the daemon started.
A release that stopped short names why (`result.failure`), such as a list of the project's Sandboxes that it could not read, and still has a line for each claim of the project it was to stop.
Work no role pushed, which goes with its pod, does not change the exit code.
`--dry-run` reads no workspace either, and prints each Sandbox with the outcome a release would give it now (without the settle of replacement records, below) and the claims it would stop, each line ending `project_release (the next boot would start it)`, or `project_release (the next boot does not start it)` for a claim of an issue that left the workflow which the next boot would leave stopped, of a tree that lingers or waits in the line, whose root has no record, of the role whose step a stopped task stands at while that stop holds the issue, or of a root architect the issue's task roster would not start, or `project_release (whether the next boot would start it is not known)` where the release cannot tell, as above.
It reads no record of a replacement (`pod_replacements`), so it does not show a pod that a release would leave over such a record (step 4).
It stops and saves nothing, and exits 0 when the daemon answers with a dry run.
When `--wait` ends before the daemon answers, it exits 1 and says that a dry run records and starts nothing.
A daemon process that already ran a release answers `--dry-run` with that release instead: the command says so, and prints that release and exits on it as on a release.

The release lives in the process that started it, and only a boot of the daemon on the same database ends it: the boot stamps it ended (`endedBy` is `boot`), and a later `GET` says so.
A restart while the release still runs ends it the same way.
The restarted daemon waits up to about 90 seconds for the stopping daemon's hold on the project, before it reads or writes the database ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)).
It stops if that daemon still holds the project at the end of the wait (`takeProjectHold` and `projectLockWait`, `packages/daemon/internal/daemon/project_lock.go`).
So the release stays unended while the restarted daemon waits, and its boot ends the release only once it holds the project.

A daemon left running does not wait for that boot.
The finish asks the task roster to read every issue again, and that read starts the task of each claim the release stopped whose task is owed, in this cluster, on the session it kept; the controller keeper starts the controller again too.
That start clears the claim's mark, so no boot starts the claim a second time.
The boot then starts each claim the release stopped that still carries the mark, once, at the daemon's wake pace, each on the session it kept, with the daemon's spawn: an owner of an open step through the boot's start of each queued owner (`startQueuedOwners`, `packages/daemon/internal/workflow/resume.go`), and every other claim through `startReleaseStopped` (`packages/daemon/internal/workflow/resume_release.go`):

- a phase owner that stands behind the entry its phases row names is sent that entry's work;

- a phase owner level with its entry starts with its phase's resume task, unless its session completed that assignment;

- a claim whose turn the bound cut is sent the task of that turn again, which it kept;

- the agent of an issue's open retro after its close gets that retro's start again, with no new task: the retro's task it kept is sent at that start where no turn had taken that task before the release or where the release cut the turn that held it, and a task a turn took and ended is not sent again;

- the architect of a closed tree's root, while its tree takes a retro's wake (a retro after a close in the tree is open, or the last one ended within the hour), gets that wake's start again, with no new task;

- every other claim, an architect's, a sub-architect's, one of an earlier phase's role or a role of a parent waiting in `awaiting_children`, starts with no new task;

- the project's controller is started again by the daemon's controller keeper, in a fresh session where the keeper replaces its session: one older than `controller_session_max_age_hours`, or one whose second end in a row came before a finished turn.

Those starts go through each new issue pod's start gate as starts no request raised ([One session load at a time in an issue pod](one-session-load-at-a-time-in-an-issue-pod.md#one-session-load-at-a-time-in-an-issue-pod)): the first to reach the pod starts at once, whatever its role, and of those that wait behind a load the role working the issue's phase goes first.
A claim that admission's pass starts at the same boot gets no second start.
Any other claim of an issue that left the workflow is left to the close that stops it, and a claim of a tree that lingers or waits in the line to the re-admission or the promotion that starts it, as the boot's start of queued owners leaves it.
At boot, a task can have a retained stop or still need a role on a model the deployment no longer lists.
Before starting agents, `stopLostRoles` stops tasks that still need such a role.
While that stop holds the issue, the boot does not start the claim of the role whose step that task stands at, and that claim gets its work when the task, started again, reaches that step (`LeftToTaskRestart`, `packages/daemon/internal/workflow/resume_release.go`).
A task stopped at the architect's acceptance stands at no role's step, so the boot starts the architect's claim as it starts any other.
A claim whose current session records a name it does not hold, which only a daemon from before the session hold can leave, is named by the same boot, and the hold refuses its start, so the boot does not start it ([Operator configuration](operator-configuration.md#operator-configuration) says how to settle it); a name only its abandoned session records holds nothing back, and the boot starts it.
Each new pod builds its workspace from the issue's pushed branch.
The daemon keeps no copy of a workspace, so a new pod restores none.
A delivery that waited reaches its claim after the start.
Six deliveries wait until the new session holds the claim's role again: a notice, a role message, a phase-ended message, a hook prompt, a kept prompt to an agent of a task and a merge-queue removal message (`bootStartComing`, `packages/daemon/internal/daemon/projectrelease_mark.go`).
A role message published while nobody holds the role would end undelivered, and a phase-ended message, a hook prompt or a kept prompt to an agent of a task would be refused by a listener that keeps nothing for a publish naming no sender session, or kept, for a daemon that presents its broker token or by an earlier listener, for an hour that could lapse before the session is back, so none of the four is published before then.
The hour that the row of a phase-ended message, a hook prompt or a kept prompt to an agent of a task waits for a session does not run while the release holds the row or while the row waits for the start, and runs from the started session's ready after it ([A message to a role no live session holds](a-message-to-a-role-no-live-session-holds.md#a-message-to-a-role-no-live-session-holds), the item on the daemon's kept messages).
One for a claim that failed, or whose mark a later end or launch cleared, is handled as any delivery for a role nobody holds, and so is one for a claim of an issue that left the workflow which the boot leaves stopped, except that a phase-ended message, a hook prompt or a kept prompt ends without a send there.
So is one for a claim of a tree that lingers or waits in the line, which the boot leaves to the re-admission or the promotion that starts it, or of a tree whose root has no record.
So is one for a claim of the role whose step a stopped task stands at while that stop holds the issue, since the boot leaves that claim to the task's restart.
Nothing wakes a claim the release stopped before that start.
While the wake pacing holds the start, every one of those deliveries looks again at its turn or five minutes later, whichever comes first.
The wake the Envoy listener reports for a message to the claim's session or role starts nothing, since no wake starts again a claim the release stopped ([Liveness rules](liveness-rules.md#liveness-rules)), but for a closed tree's root architect while its tree takes a retro's wake: a message to its role queues that wake's start, which a release still running holds until it finishes, and the boot writes no second start of it.
The listener reads such a claim's session `gone` from the release's stop on, because that stop deletes the session's registration once the process has ended, as every stop of the daemon's own that ends a live process does ([Liveness rules](liveness-rules.md#liveness-rules)).
Dispatch's role holders still name that session: a claim the release stopped holds its role (`supervise.HoldsRole`), so neither the stop nor the boot's start on the same session changes the set Dispatch reads.
The release and the starts charge no launch failure and no death.
The release changes no claim that was queued or failed before it, except that it takes each claim of a pod it leaves out of its update round (below).
A restart on the configuration of the release's own cluster also adopts each pod the release did not reach, as after any restart.
A restart on another cluster's configuration finds none of those pods, so the move changes the configuration only once the release ended with no pod left.

A pod is left when its claims were not stored stopped in time (`worker_stop_timeout_seconds` after the later of the stop and the bound), when a recorded replacement of it could not be settled before its delete (step 4), or when its delete failed.
The release then gives each claim that ran there the daemon's stop: it ends the claim's session, keeps the task of its phase for the start that brings it back, and clears the release's mark, so no boot starts it, and the pod keeps its disk and the work on it.
A claim in a turn is stopped at once, which cuts the turn off.
It also takes each claim of the pod out of any pod update round, so a round opened before the release does not replace the pod once its claims start again.
The release waits up to twice `worker_stop_timeout_seconds` for each such stop to be stored before it finishes.
Each such claim's line ends `queued (the next boot does not start it)`.
When the stop was not stored in that time, the line names how the claim's own record stands instead and whether the next boot starts it, and adds why the stop was not stored, in parentheses.
In a daemon left running, the read of the task roster that the finish asks for can start such a claim again in the pod it left, where the release reopened the task its phase held: it runs there on its disk, as the retry in step 2 below starts it.
The controller's pod, a repository cache or an image probe is left when the volume guard refuses its delete or when the Sandbox was written after the release read it.
The controller's pod is left too when the controller's claim was not stored stopped in time, and so is a Sandbox whose labels name no kind that the release deletes.
When the controller's pod is left, the release gives the controller's claim the daemon's stop, as it gives a left issue pod's claims, and waits for that stop in the same way, so the controller's line ends `queued (the next boot does not start it)`.
Move nothing while such a pod stands, and recover it in this order:

1. Restart the daemon on the configuration of the cluster that holds the pod.
   The boot ends the release and starts each claim it stopped again in that cluster, except the claims the boot leaves stopped, as this section says above, and the left pod's claims stay queued, which no boot starts.
   If the daemon already runs on another cluster's configuration, release the project there first, so that the restart leaves no pod behind in that cluster.

2. For each claim of that pod that is still queued (its line ends `queued (the next boot does not start it)`), run `legion claims retry --operator-token-file <file> --claim <token>`, which starts its role again in that pod, on its disk and on the session it kept, so it can push its work.
   Leave a claim queued to give its unpushed work up: the next release deletes the pod with it.

3. Run the release again.
   It stops the pod's roles and deletes the pod, and it exits 0 once no pod is left.
   Where a claim left queued ran an issue's task workflow that the daemon had still to import, the import, and with it the issue's task work, waits until it knows that claim's process ended.
   It counts this release's delete of the issue's pod as that end once a boot has ended this release, because each release records the cluster and namespace it ran in (the UID of the cluster's Sandbox CRD and the namespace) and this one ran where the earlier release left the pod.
   A release in another cluster or namespace never counts, since the pod it deletes is another Sandbox of the issue; one an earlier daemon recorded, or one after an earlier release that read no pod of the issue, counts only where no role of the issue started after the earlier release.
   Only then restart the daemon on the configuration of the cluster the project moves to.

A release that stopped short, or that a boot ended before it finished, can leave Sandboxes of the project too: list them (`kubectl -n <namespace> get sandboxes -l legion.dev/project=<project>`) before the project moves.
