# Releasing a project's pods

`legion project release --operator-token-file <file> [--config <legion.yaml>] [--port <port>] [--bound <duration>] [--wait <duration>] [--dry-run] [--json]` empties the daemon's cluster of its project's pods before those pods move to another Kubernetes cluster ([Moving a project's pods to another cluster](moving-a-projects-pods-to-another-cluster.md#moving-a-projects-pods-to-another-cluster)).
It asks each role with unpushed work to push it, then stops every role process of the project and deletes every Sandbox of the project in its namespace.
It saves no workspace, and the daemon itself does not move.
Run it as the first step of that move.
It does not serve a move onto tmux: no test of it boots a daemon of the tmux runtime after a release, and a daemon on the tmux runtime refuses it (`409 PROJECT_RELEASE_NO_POD`), since that runtime runs no pod.
That move has its own steps (docs/deployment.md, "Moving a project onto tmux").
A daemon that runs no workflow, whose `legion.yaml` names no `dispatch_url`, refuses it too (`409 PROJECT_RELEASE_NO_WORKFLOW`) and deletes nothing, since it has no outbox to ask a pod's roles through and no boot step that starts the claims a release stops.
A move made without the release, with the daemon stopped and the Sandboxes deleted by hand, charges claims a launch failure or a death at the restart and loses the unpushed work no role was asked to push (`handDeletion`, `packages/daemon/internal/daemon/project_move_test.go`).

The command finds the daemon as every operator command does (`--config`, `--port`) and starts the release with `POST /legion/v1/operator/project/release`.
`GET` on the same route answers the newest release of the project, with its progress while it runs and its result once it finished, and `404` when none ran.
A second `POST` to the same daemon process, a dry run's included, answers the release that process ran and starts no other, so the command run again reads the release.

While the project is paused, and while a pod that a pause stopped is still held after the resume ([Pausing a project](pausing-a-project.md#pausing-a-project)), a daemon process that has run no release answers the release `409 PROJECT_PAUSED`, its dry run included, and records, stops and deletes nothing.
A release reads a pod in which no role process runs only through the pod's launcher, which counts fewer of the commits its roles did not push than the release's read through a role (step 2 below), and it asks nobody of such a pod to push; a pod whose roles a pause stopped is such a pod, with the work its roles did not push on its disk, until a role of it runs again.
The refusal names the pause that stands under `pause`, and under `heldPods` each pod a pause still holds: its issue, the pause that holds it, when the hold began (`heldAt`), and the claims of the pod stored suspended by `released`, the source a pause stops a role by.
The command prints the refusal and exits 1.
Resume the project (`legion project resume`), which ends the hold of every pod that still has a live role.
For each other held pod, resume one claim of the pod (`legion claims resume --operator-token-file <file> --claim <token>`): the hold ends at that role's ready.
A worker of an open phase comes back on its own within the idle release's backstop, and its ready ends its pod's hold as well.
A hold also ends with no role resumed when a close, a park, a linger, the end of a production check's look, a tree's teardown, a pod replacement, or the release of a pod no claim owns deletes the pod ([Pausing a project](pausing-a-project.md#pausing-a-project)).
Then run the release again.
The daemon reads the pause before the release sets its mark, and again in the transaction that records the release, which takes the same lock as the pause's own transaction, so of a pause and a release asked at the same moment one is refused.
A daemon process that has run a release answers that release, its dry run included, before it reads the pause, as it does with no pause, since that answer starts nothing: a pause is refused while the release runs (below), so a pause that holds the project then was taken once the release had finished, and the command run again prints that release and exits as it does with no pause.

The release does five things, in this order:

1. It sets a mark in the daemon's memory, and then records itself in the daemon's database.
   The mark comes first, before the record and before the release reads which claims it stops, and every role start reads the mark once more just before its role starts, so a start either sees the mark or is among the claims the release stops.
   Once the mark is set, the release waits for an orphan sweep that began before the mark to end its orphan reconciliation, its stale-plugin refresh and its pod update rounds, before it records itself or reads, asks or deletes anything; every sweep after reads the mark and skips those three (`sweepOnce`, `packages/daemon/internal/daemon/daemon_reconciliation.go`).
   So no pod update round writes the record of a replacement after the release has settled the records of the round's pod (step 4), and none ends as a replacement over a pod the release deleted, which would tell the issue's architect of a replacement that never took the pod.
   A command stopped while the release waits for that sweep ends the wait: the daemon clears the mark again and records nothing, and every sweep after runs those three again.

   - A record that does not commit clears the mark again, and the command prints the daemon's refusal: so does one whose transaction finds that a pause committed after the first read of the pause, which the release answers `409 PROJECT_PAUSED` as above.
     The record's start is the moment of the write that commits, and the bound counts from that start.
     The daemon tries to record the release for a tenth of the bound, and for at least 2 seconds, and waits up to 2 seconds more for a commit it has already sent.
     A record whose commit the daemon has not sent by then, or that the store says did not commit, is refused as one that does not commit, above.
     A record whose commit the daemon has sent, and whose outcome the store has still not said by then, is refused too: the daemon clears the mark, and the command prints the daemon's refusal, which says `the store did not say whether the transaction committed`.
     But that record may have committed, or may still commit, and a record that commits so has no release that runs it.
     It refuses every pause (`409 PROJECT_RELEASING`) until a release that the operator runs again finishes, and every idle release until the daemon's next boot.
     No backstop is armed for the claims that the idle releases it took over had stopped, so each of those claims waits for a delivery alone.
     So run `legion project release` again: since the earlier start was refused, the daemon sets the mark again and records and runs a new release, as at a first run.
     Once that release has finished, its record is the project's newest, and a pause is taken again; the earlier record stays unfinished until the next boot ends it.

   - From the mark until the daemon's process ends, the daemon starts nothing of the project: it creates no Sandbox, pod, repository cache or image probe, starts no role process, and hands no claim a task.
     The operator's spawn, retry, resume and deliver, a fresh session and a compaction, and the controller's `retry`, `resume_agent` and `replace_pod` (`POST /legion/v1/agents/retry`, `agents/resume` and `issues/pod-update`) are refused `409 PROJECT_RELEASED` (`… refused: the project release holds every start until the daemon's next boot`), except at the agent door, whose read of an operator's hold (`agentDoor`, `packages/daemon/internal/api/agentdoor.go`) answers an agent that hold is over `409 SUSPENDED_BY_OPERATOR` first, at every action but the compaction, which the door lets past that hold; the controller's `stop`, `suspend`, `set_p0_bound` and `clear_p0_bound`, and the operator's `legion project set-p0-bound` and `clear-p0-bound`, start nothing directly and still run (any start a P0 bound change's pass queues waits in the outbox until the next boot).
     A pause is refused `409 PROJECT_RELEASING` until the release has finished, and taken once it has ([Pausing a project](pausing-a-project.md#pausing-a-project)), so a project is paused under the mark only once the release has finished.
     A project that is paused as well gets the same refusal, not the pause's `PROJECT_PAUSED`, because each of those routes asks the release's refusal first ([Pausing a project](pausing-a-project.md#pausing-a-project)).
     A task, notice, message, backstop or start that comes due waits in the database until after the next boot.
     An alert does not wait: a controller notice of an alert kind (`claim-write-refused`, `session-store-fault`, `worker-stalled` or `stall-stopped`, `record.ClassAlert`) prompts no role and goes to the deployment's alert route while the release runs, which posts it where the route has a topic and logs it as undelivered where it has none (`record.HeldByProjectRelease`).
     An idle release still in flight is taken over and stops nothing more, and so is the queued workspace check of the close of a pod whose issue left the workflow: the first idle pass after the next boot checks again each such pod that still stands.
     The daemon still serves its API, and `legion state --json` shows the release and its result as `projectRelease`.
     The daemon's state events do not wait: they start or prompt no role, so each claim the release stops goes out as a change of that claim's state on the project's state lane ([Rolling out and rolling back the release that publishes the daemon's state events](../rollbacks/20261126163320_state_events.md#rolling-out-and-rolling-back-the-release-that-publishes-the-daemons-state-events)).
     `projectRelease` is no part of what Dispatch observes of the daemon, so the release's start, its pods' lines and its end at the next boot publish no event of their own.

2. It reads each issue pod's workspace through the shim of one running role other than the reviewer, each pod on its own and all pods at the same time.
   The read counts the issue's unpushed commits (`unpushedRevset`, `packages/daemon/internal/shim/unpushed.go`).
   Of the commits that no remote branch and no tag holds, less the root and each commit with no change and no description, it counts each commit under a working copy or a local bookmark, the working copy's own commit among them when it holds a change or a description, and each commit with a change and no description.
   Until the issue's pull request merges, it also counts each commit whose description has a line `Omp-Session: <session>` naming a session that a claim of the issue holds (`claim_sessions`), or `Dispatch: <KEY>` naming the issue.
   The daemon sends the shim the issue's key, whether the record holds the pull request merged, and those session names; where the issue's claims hold more than 256 of them (`shimwire.MaxReadUnpushedSessions`), or the daemon cannot read them or whether the pull request merged, it makes no read and treats the pod as one whose shim refused the read.
   Any other commit is another issue's: a clone keeps every head visible (`git.abandon-unreachable-commits = false`), so after a fetch it holds the commits of each branch the remote deleted or rewrote.
   A described commit with no trailer that no working copy and no bookmark reaches is not counted.
   A commit pushed with no description that no remote branch holds now, a commit of the issue that a rewrite of `legion/<KEY>` replaced, and, after a merge, the first pull request's commits once a second one opens, are counted, and each makes the release ask the pod's roles.
   The pod update round and the idle release read a narrower set, the commits under a working copy or a local bookmark ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), [Idle release](idle-release.md#idle-release)): each keeps a pod whose workspace holds such work, and a round over a drift that breaks the pod replaces it and tells the issue's architect what went with it, where the project release asks that pod's roles to push and then deletes the pod.
   It runs no git and sends no commit.
   A pod in which no role process runs has no shim to read: the release reads it through the pod's launcher instead, just before its delete (step 4), with the launcher's `workspace-work` read, the one the idle release makes of a pod no claim owns ([Idle release](idle-release.md#idle-release)).
   A pod where only the reviewer runs is read through its launcher too, once, before its delete, as a pod where no role process runs, since a reviewer an earlier own-clone deployment started may still work in its private clone of the issue rather than the issue workspace.
   That read counts the narrower set, the commits under a working copy or a local bookmark (`workspace.WorkRevset`), not the release's own Unpushed work, the issue's unpushed commits this step counts through a shim: a commit with a change and no description that no working copy and no bookmark reaches, and a commit that only an `Omp-Session` or `Dispatch` trailer names as the issue's, go uncounted.
   The pod's line names that read as its reason, `no role process other than the reviewer's ran in it, so its launcher read its workspace (workspace-work), which counts only the commits under a working copy or a local bookmark, …`, beside the count and the working-copy flag that read found.
   A launcher that does not answer the read or refuses it, and a pod the runtime holds no pod of, leave the workspace unread: the line's reason is `no role process other than the reviewer's ran in it, and its launcher did not read its workspace (workspace-work): …`, with the error.
   A pod that holds a claim an operator or the project's controller suspended is left with its disk, and the release reads and asks nothing there.

3. As soon as a pod's own read is done, it asks each running role of that pod when its workspace holds unpushed commits, its shim refused the read, a role of it is in a turn, or a role of it reports running background work.
   So a slow shim in one pod delays the ask of no other pod.
   A shim of an image older than the read refuses it.
   A pod where only the reviewer runs has no read to ask on: its reviewer is asked when it is in a turn or reports running background work.
   A role reports running background work when its activity report names a running subagent or background job, or when it has sent no report since its last turn: it is asked and waited for as a role in a turn is, as an update round reads that report since cybermonklabs/legion#4556 ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
   The ask reaches each running claim once, on that claim's own Envoy topic, as an update round's ask does, so it can arrive in the middle of a turn (`supervise.ReleaseTask`), and the pod's line keys each asked entry by its claim token (`token`), telling two agents of one role apart.
   It gives the moment the daemon deletes the pod, and says that work not pushed by then goes with the pod.
   It asks the role to push to `legion/<KEY>`, to let its subagents and background jobs finish and push what they made, to answer with the `legion` tool's `ready_for_update` naming the ask's round (`release:<id>`), and to end its turn.
   Every role of a pod is given the same text, the reviewer's included, as an update round's ask does.
   Each asked pod waits until each asked role answered and no role of it is in a turn or reports running background work, or until the bound.

   - A role that said it is ready takes its Envoy topic only at its session's first turn, or 30 seconds after it said so, and the release holds every task that would start that turn, so the ask can find no session on the topic.
     The daemon then publishes the ask again, a second later and then up to 64 seconds apart, until a session takes the topic or the bound comes.
     A role counts as asked only once the ask reached its session before the bound, or once it answered.
     Until the bound the pod's line names each role the ask was written to, and at the bound it keeps only the roles the ask reached and those that answered, so a role whose session never took its topic by then is not named as asked.
     A pod whose ask reached no session of its roles by the bound, and none of whose roles answered, is left, and its line names no asked role and gives the reason `the ask reached no session of its running roles by the bound`.
     An answer that comes after the bound changes nothing, and the pod's line keeps the bound.

   - When the ask cannot be written to the daemon's database, the release writes it again, a second after the first try and then up to 10 seconds apart, until the bound, each time to the roles running then.
     A try that finds no role of the pod running asks nobody, and the pod goes on to step 4 with no ask.
     An ask that still cannot be written at the bound reached no role, so nobody was asked to push the pod's work: the release leaves the pod, and the pod's line names no asked role and gives the reason `the ask to its running roles could not be written: …`.
     An ask written only at the bound or after it, at any try, left its roles no time to push, so the release leaves that pod too: no session can have had the ask by the bound, so the pod's line names no asked role, and it gives the reason `the ask to its running roles was written only at the bound, which left them no time to answer`.

   A pod that the first read did not ask is read once more just before its stop, and a commit, a refusal, a turn or a role reporting running background work found then makes the release ask it and wait for it as for any other pod.
   The bound is `--bound`, or the daemon's `pod_update_grace_minutes` (30 minutes by default), one moment for every pod, counted from the release's start, and at it the release cuts each turn that still runs.

4. As each pod's wait ends, it reads that pod's workspace one last time and stops its role processes.
   When that last read finds no role process other than the reviewer's running, as when the asked role's process ended during the wait, the pod's line keeps what the earlier read found.
   It waits until the database holds each of the pod's claims suspended, by `project_release` or by any source that took the claim over meanwhile, or until `worker_stop_timeout_seconds` passed after the later of the stop and the bound.
   A role in a turn is stopped when its turn ends or at the bound, whichever comes first, so the release waits for that turn rather than leave the pod while the turn may still run.
   It reads each claim from the database, not from the daemon's memory, so a claim whose suspension the database did not take keeps the pod from being deleted, and the pod is left.
   A claim that failed or retired meanwhile holds no process, so the release does not wait for it, and its line names how it ended.
   Then it asks once more for each claim stored suspended by an idle release's `released`, so that the release's suspension takes that claim over by rank and the next boot starts it.
   A claim held by the daemon's own suspension keeps it, since that source ranks above `project_release`, and the next boot does not start that claim.
   A pod no read through a role reached, since no role process ran there at any read or only the reviewer's did, is read through its launcher now, once its claims are stopped (step 2), and that read is its last.
   Then it deletes the pod's Sandbox, with the pod and its disk.
   A kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) is a volume claim the Sandbox owns, so it goes with the Sandbox too, as at a suspension of the issue (`SuspendIssue`).

   - Under the pod's launch turn, which the delete holds, and before the delete writes anything, it settles each standing record of a replacement of the pod that an update round or a launch wrote before acting (`pod_replacements`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), reading each act from the Kubernetes API as the next boot's sweep would.
     A record whose act was not made, the pod still running as the issue's own, is forgotten, and the daemon logs one line naming the issue, the pod and the record's operation: such a record is one the release's mark left standing, a launch that read the round's pod as replaced just before the mark and was then refused, or a round's replacement whose call failed, one that ran out waiting for the pod's launch turn among them, which no sweep reads while the mark holds.
     Left standing, it would read as made once the pod is gone, and the next boot would tell the issue's architect of a replacement that never took the pod.
     A record whose act was made took an earlier pod, and it stands: the next boot tells the architect of it, as before.
     A record the daemon cannot say was made, or whose read failed, leaves the pod, with a reason that names the record's operation and what was uncertain or failed, and the release forgets no record of the pod then, since it reads every record of the pod before it forgets any.
     A forget that fails leaves the pod too, with a reason that names that record's operation and the error, and each record the release forgot before it stays forgotten.
     When the daemon cannot read the records from its database, the pod is left with a reason that says the records could not be read, with the error, and names no record.

   Then it ends the pod's hold streaks; when it cannot end them, it logs the error and goes on, and the streaks stand until the idle pass reads the issue after the next boot.
   A pod it asked nothing is deleted as soon as its last read and its stop are done.
   A turn the bound cuts can write between the last read and the stop, and that write goes with the pod with no line that names it.
   The daemon pushes nothing for a role.
   The release opens no pod update round, replaces no pod, and takes each claim it stops out of any round it was in.
   A pod update round still open over the pod passes over a claim the release stopped, as it passes over every claim the daemon suspended: it neither asks that claim nor waits for it, since only the next boot starts it ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
   A claim of the project whose issue has no Sandbox, one whose role is starting where no pod stands yet, is stopped at the same time as the pods and waited for in the same way, and its line says so when it was not stored suspended in that time.

5. Once every issue pod ended, it lists the project's Sandboxes again, from the Kubernetes API rather than the daemon's watch of it, since a Sandbox whose create the daemon sent just before the mark can land after the first list.
   Each Sandbox that the first list did not hold gets a line: an issue's pod is taken as in steps 2 to 4, from its claims as they stand then, and every other Sandbox goes with the rest of this step.
   A list that fails here is tried again, up to four tries 10 seconds apart, as the release's first list is, and one that fails each time stops the release short.
   Then it stops the claim of the project's controller, where the daemon runs one, and waits for it as for an issue pod's claims, so a controller in a turn is stopped when its turn ends or at the bound.
   Then it deletes the project's other Sandboxes one at a time, in the order of their names, those of the second list after those of the first: the repository caches (`legion-<project>-cache-…`) come before the controller's pod (`legion-<project>-controller`), and any image-probe Sandbox (`legion-probe-<project>-…`) takes its place in that order.

Then the release finishes: it writes its finish and its result to the daemon's database, and a finish the database does not take is written again, a second later and then up to 10 seconds apart, until the database takes it or the daemon stops.
The command reads the release every 5 seconds until it finishes.
Then it prints one line for each Sandbox, `sandbox <name> <kind> <issue> <outcome>`, and one for each claim it stopped, `claim <token> <issue> <role> <session> <how it ended>`, or with `--json` the daemon's object.
An issue pod's outcome is `deleted_clean` (its last read found no unpushed commit), `deleted_unread` (no role process other than the reviewer's ran there at any read, and its launcher did not read it: the reason gives the error), `deleted_lost` (deleted with the unpushed commits the line counts), `deleted_read_refused` (its workspace went unread at the end) or `left` (with its reason).
A pod no role process other than the reviewer's ran in at any read is `deleted_clean` or `deleted_lost` by its launcher's read, whose count is step 2's narrower set, and its line's reason says that its launcher read it.
A `deleted_read_refused` pod's shim refused the last read, and the line gives the refusal, or no role process other than the reviewer's ran at the last read after an earlier read reached one: the line then gives what that earlier read found, its count `at an earlier read`, and the reason `no role process other than the reviewer's ran at the last read`.
Every other Sandbox is `deleted` or `left`.
While the release has not ended a Sandbox's line yet, its outcome is `waiting`, and a line still `waiting` when the release finishes, stops short, or is ended by a boot counts as a Sandbox left.
Until the bound, the line of an asked pod names each role the ask was written to, and when it answered.
At the bound it keeps only the roles the ask reached and those that answered, and for each of them that did not answer it says that the bound passed first.
The line of a claim stored suspended by `project_release` carries `(the next boot starts it)` when the next boot starts it (below), and `legion claims list` shows such a claim `suspended:project_release`.
A claim of an issue that left the workflow which the next boot leaves stopped carries `project_release (the next boot does not start it)`, and so does a claim of a tree that lingers or waits in the line, which the next boot leaves to the re-admission or the promotion that starts it (below), or one whose root has no record.
So does a claim on the step of a stopped task, which the next boot leaves to the task's restart (below).
A claim that failed or retired during the release names that state and carries `(the next boot does not start it)`.
When the release recorded a detail for a claim, such as a stop that was not stored suspended in time, the line appends that detail in parentheses after those words.
When the release could not read the claims, or which of them the next boot starts, at its end, each claim's line says that how the claim stands is not known, and names the error.
The command exits 0 once the release finished and left no Sandbox of the project.
It exits 1 when the release left a Sandbox, stopped short, or was ended by a boot before it finished, when the daemon refused, and when `--wait` ended first, which it says.
By default `--wait` is the release's bound plus 30 minutes once the daemon answers with a release, and `--bound` plus 30 minutes (30 minutes with no `--bound`) before the daemon answers and for a dry run.
When the wait ends after the daemon answered with the release, between two reads or inside one, the command prints the release as it last read it and says that the release goes on in the daemon.
When the wait ends before the daemon answered the `POST`, the command says that the release may not have started: a request that ends while the release waits for the sweep, or before its record commits, makes the daemon clear the mark again and run no release (step 1), and a release whose record committed first goes on with its answer lost.
Run the command again: it starts the release, or reads the one the daemon started.
A release that stopped short names why (`result.failure`), such as a list of the project's Sandboxes that it could not read, and still has a line for each claim of the project it was to stop.
A pod deleted with work lost does not change the exit code.
`--dry-run` reads the workspaces as the release would, a pod in which no role process runs, or only the reviewer, through its launcher, and prints each Sandbox with the outcome a release would give it from the reads now (without the settle of replacement records, below), the roles it would ask (`a release would ask …`), and the claims it would stop, each line ending `(the next boot would start it)`, `operator (the next boot does not start it)` for a claim of a pod a release would leave, or `project_release (the next boot does not start it)` for a claim of an issue that left the workflow which the next boot would leave stopped, of a tree that lingers or waits in the line, whose root has no record, or of the role whose step a stopped task stands at while that stop holds the issue.
It reads no record of a replacement (`pod_replacements`), so it does not show a pod that a release would leave over such a record (step 4).
It names the roles a release would ask for each pod whose workspace holds unpushed commits, whose shim refused the read, that has a role in a turn, or that has a role reporting running background work, as step 3 reads them.
It asks, stops and saves nothing, and exits 0 when the daemon answers with a dry run.
When `--wait` ends before the daemon answers, it exits 1 and says that a dry run records and starts nothing.
A daemon process that already ran a release answers `--dry-run` with that release instead: the command says so, and prints that release and exits on it as on a release.

The release lives in the process that started it, and only a boot of the daemon on the same database ends it: the boot stamps it ended (`endedBy` is `boot`), and a later `GET` says so.
A restart while the release still runs ends it the same way.
The restarted daemon waits up to about 90 seconds for the stopping daemon's hold on the project, before it reads or writes the database ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)).
It stops if that daemon still holds the project at the end of the wait (`takeProjectHold` and `projectLockWait`, `packages/daemon/internal/daemon/project_lock.go`).
So the release stays unended while the restarted daemon waits, and its boot ends the release only once it holds the project.
The boot then starts each claim the release stopped, once, at the daemon's wake pace, each on the session it had (`startReleaseStopped`, `packages/daemon/internal/workflow/resume.go`):

- a phase owner that stands behind the entry its phases row names is sent that entry's work, as admission's pass sends it;

- a phase owner level with its entry starts with its phase's resume task, unless its session completed that assignment: the release's taking its answer marks the assignment that answer's turn held as interrupted, as an update round's answer does (`ReleaseAnswered`, `packages/daemon/internal/supervise/release_task.go`), so a turn the release's ask ended counts as no completion and the owner is given the task again;

- a claim whose turn the bound cut is sent the task of that turn again, which it kept;

- the role of an open production-check look gets that look's start again, which gives the look's own id and no new task, so the look's task it kept, which gives the same id, is sent on the resume; a start of that look already queued with that id is its one start;

- the agent of an issue's open retro after its close gets that retro's start again, with no new task: the retro's task it kept is sent on the resume where no turn had taken that task before the release or where the release cut the turn that held it, and a task a turn took and ended is not sent again;

- a claim that is both the role of an open production-check look and the agent of its issue's open retro after its close gets both of those starts, each unless one of its own is already queued, so it is still started where the look ends before the look's start runs; the boot's own starts carry no task, so one of them that runs second finds the claim already started and gives it nothing, while a start the release held keeps its own task and delivers it when it runs, first or second;

- the architect of a closed tree's root, while its tree takes a retro's wake (a retro after a close in the tree is open, or the last one ended within the hour), gets that wake's start again, with no new task;

- every other claim, an architect's, a sub-architect's, one of an earlier phase's role or a role of a parent waiting in `awaiting_children`, starts with no new task;

- the project's controller is resumed by the daemon's controller keeper, in a fresh session where the keeper replaces its session: one older than `controller_session_max_age_hours`, or one whose second end in a row came before a finished turn.

Those starts go through each new issue pod's start gate as starts no request raised ([One session load at a time in an issue pod](one-session-load-at-a-time-in-an-issue-pod.md#one-session-load-at-a-time-in-an-issue-pod)): the first to reach the pod starts at once, whatever its role, and of those that wait behind a load the role working the issue's phase goes first.
A claim that admission's pass or the cutover's repair starts at the same boot gets no second start.
Any other claim of an issue that left the workflow is left to the close that stops it, and a claim of a tree that lingers or waits in the line to the re-admission or the promotion that starts it, as the boot's resume by rule leaves it.
At the boot, a task can stand stopped at a step: its architect stopped it with `stop_task`, before the boot or during the release, or the boot stopped it because it still has a step to run of a role the deployment no longer defines (`stopLostRoles`, which runs before the boot's starts).
While that stop holds the issue, the boot does not start the claim of the role whose step that task stands at, and that claim gets its work when the task, started again, reaches that step (`LeftToTaskRestart`, `packages/daemon/internal/workflow/resume.go`).
A task stopped at the architect's acceptance stands at no role's step, so the boot starts the architect's claim as it starts any other.
A claim whose current session records a name it does not hold, which only a daemon from before the session hold can leave, is suspended by the same boot with the operator's suspend before that start, which takes it over from the release, so the boot does not start it ([Operator configuration](operator-configuration.md#operator-configuration) says how to settle it); a name only its abandoned session records suspends nothing, and the boot starts it.
The release's ask is no task, and no daemon sends it again.
Each new pod builds its workspace from the issue's pushed branch.
The daemon keeps no copy of a workspace, so a new pod restores none ([Rolling back the release that keeps no saved workspace](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace)).
A delivery that waited reaches its claim after the start.
Seven deliveries for such a claim wait for the start, each until the start's session holds the claim's role again (`bootStartComing`, `packages/daemon/internal/daemon/projectrelease_mark.go`): a notice, a role message, a phase-ended message, a hook prompt, a kept prompt to an agent of a task, a merge-queue removal message and a merge-forward message.
A role message published while nobody holds the role would end undelivered, and a phase-ended message, a hook prompt or a kept prompt to an agent of a task would be refused by a listener that keeps nothing for a publish naming no sender session, or kept by an earlier listener for an hour that could lapse before the session is back, so none of the four is published before then.
The hour that the row of a phase-ended message, a hook prompt or a kept prompt to an agent of a task waits for a session does not run while the release holds the row or while the row waits for the start, and runs from the started session's ready after it ([Idle release](idle-release.md#idle-release), the bullet on a message published to the role topic).
One for a claim that failed, retired or was suspended again by an operator, the controller or the daemon is handled as any delivery for a role nobody holds, and so is one for a claim of an issue that left the workflow which the boot leaves stopped.
So is one for a claim of a tree that lingers or waits in the line, which the boot leaves to the re-admission or the promotion that starts it, or of a tree whose root has no record.
So is one for a claim of the role whose step a stopped task stands at while that stop holds the issue, since the boot leaves that claim to the task's restart.
Nothing wakes a claim the release stopped before that start.
While the wake pacing holds the start, every one of those deliveries looks again at its turn or five minutes later, whichever comes first.
The wake the Envoy listener reports for a message to the claim's session or role starts nothing, since that wake acts only on a claim an idle release suspended, but for a closed tree's root architect while its tree takes a retro's wake: a message to its role queues that wake's start, which a release still running holds until the boot, and the boot writes no second start of it.
The listener reads such a claim's session `gone` from the release's stop on, because that stop deletes the session's registration once the process has ended, as the stop of every suspended claim that holds its session does ([Liveness rules](liveness-rules.md#liveness-rules)).
Dispatch's role holders still name that session: a claim the release stopped holds its role (`supervise.HoldsRole`), so neither the stop nor the boot's start on the same session changes the set Dispatch reads ([Rolling back the release that publishes each issue's role sessions to Dispatch](../rollbacks/20261116165926_role_holders_publish.md#rolling-back-the-release-that-publishes-each-issues-role-sessions-to-dispatch)).
The release and the starts charge no launch failure and no death.
The release changes no claim that was suspended, failed or retired before it, except that it takes each claim of a pod it leaves out of its update round (below).
A claim an idle release suspended before the release stays `released` and waits for its role's wake, which comes after the next boot; one that an idle release suspends while the release runs is taken over by the release's own suspension when its pod is stopped, and the boot starts it.
A restart on the configuration of the release's own cluster also adopts each pod the release did not reach, as after any restart.
A restart on another cluster's configuration finds none of those pods, so the move changes the configuration only once the release ended with no pod left.

A pod is left when a claim of it was suspended by an operator or by the project's controller, before the release or during it, when its ask could not be written by the bound, was written only at the bound or reached no session of its roles by the bound, when its claims were not stored suspended in time (`worker_stop_timeout_seconds` after the later of the stop and the bound), when a recorded replacement of it could not be settled before its delete (step 4), or when its delete failed.
The release then holds each claim that ran there as an operator's suspension, so no boot starts it, and the pod keeps its disk and the work on it.
It also takes each claim of the pod out of any pod update round, the claim an operator or the controller suspended before the release included, so a round opened before the release does not replace the pod once its claims are resumed.
The release waits up to twice `worker_stop_timeout_seconds` for each such hold to be stored before it finishes.
Each such claim's line ends `operator (the next boot does not start it)`.
When the hold was not stored in that time, the line names how the claim's own record stands instead and whether the next boot starts it, and adds why the hold was not stored, in brackets.
The controller's pod, a repository cache or an image probe is left when the volume guard refuses its delete or when the Sandbox was written after the release read it.
The controller's pod is left too when the controller's claim was not stored suspended in time, and so is a Sandbox whose labels name no kind that the release deletes.
When the controller's pod is left, the release holds the controller's claim as an operator's suspension, as it holds a left issue pod's claims, and waits for that hold in the same way, so the controller's line ends `operator (the next boot does not start it)`.
Move nothing while such a pod stands, and recover it in this order:

1. Restart the daemon on the configuration of the cluster that holds the pod.
   The boot ends the release and starts each claim it stopped again in that cluster, except the claims the boot leaves stopped, as this section says above, and the left pod's claims stay held.
   If the daemon already runs on another cluster's configuration, release the project there first, so that the restart leaves no pod behind in that cluster.

2. For each claim of that pod an operator or the project's controller suspended (`legion claims list` prints it `suspended` or `suspended:controller`), run `legion claims resume --operator-token-file <file> --claim <token>`, which starts its role again in that pod, on its disk, so it can push, or `legion claims stop --operator-token-file <file> --claim <token>`, which gives its unpushed work up.

3. Run the release again.
   It asks the pod's roles and deletes the pod, and it exits 0 once no pod is left.
   Only then restart the daemon on the configuration of the cluster the project moves to.

A release that stopped short, or that a boot ended before it finished, can leave Sandboxes of the project too: list them (`kubectl -n <namespace> get sandboxes -l legion.dev/project=<project>`) before the project moves.
