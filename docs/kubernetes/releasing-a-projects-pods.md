# Releasing a project's pods

`legion project release --operator-token-file <file> [--config <legion.yaml>] [--port <port>] [--bound <duration>] [--wait <duration>] [--dry-run] [--json]` stops a project's roles and deletes its Sandboxes.
It waits for each pod's running roles to end their turns and their background work, or for its bound, then stops the roles and deletes their Sandboxes.
The daemon does not inspect or save a workspace, and the daemon itself does not move.
To keep the source cluster empty while switching clusters, pause the project before releasing it and resume only on the destination.
See [Moving a project's pods to another cluster](moving-a-projects-pods-to-another-cluster.md#moving-a-projects-pods-to-another-cluster).
The command does not move a project onto tmux: that runtime runs no pods and returns `409 PROJECT_RELEASE_NO_POD`.
That move has its own steps (docs/deployment.md, "Moving a project onto tmux").
A daemon that runs no workflow, whose `legion.yaml` names no `dispatch_url`, refuses it too (`409 PROJECT_RELEASE_NO_WORKFLOW`) and deletes nothing, since it has no workflow to resume the claims a release stops.
A move made without the release, with the daemon stopped and the Sandboxes deleted by hand, charges claims a launch failure or a death at the restart (`handDeletion`, `packages/daemon/internal/daemon/project_move_test.go`).

The command finds the daemon as every operator command does (`--config`, `--port`) and starts the release with `POST /legion/v1/operator/project/release`.
`GET` on the same route answers the newest release of the project, with its progress while it runs and its result once it finished, and `404` when none ran.
A second `POST` on a daemon with the pod runtime and workflow answers the active release and starts no other.

An existing [operator pause](pausing-a-project.md#pausing-a-project) does not prevent a release.
The release does not end the pause.
A pause taken while a release is active holds starts without stopping roles itself.
The release continues to completion; the pause then keeps starts held until resume.

The release does five things, in this order:

1. It sets a mark in the daemon's memory, and then records itself in the daemon's database.
   The mark comes first, before the record and before the release reads which claims it stops, and every role start reads the mark once more just before its role starts, so a start either sees the mark or is among the claims the release stops.
   Once the mark is set, the release waits for an orphan sweep that began before the mark to end its orphan reconciliation, its stale-plugin refresh and its pod update rounds, before it records itself or reads or deletes anything; every sweep after reads the mark and skips those three (`sweepOnce`, `packages/daemon/internal/daemon/daemon_reconciliation.go`).
   So no pod update round writes the record of a replacement after the release has settled the records of the round's pod (step 4), and none ends as a replacement over a pod the release deleted, which would tell the issue's architect of a replacement that never took the pod.
   A command stopped while the release waits for that sweep ends the wait: the daemon clears the mark again and records nothing, and every sweep after runs those three again.

   - If the record does not commit, the daemon clears the mark and reports the error.
     The record's start is the moment of the write that commits, and the bound counts from that start.
     The daemon tries to record the release for a tenth of the bound, and for at least 2 seconds, and waits up to 2 seconds more for a commit it has already sent.
     A record whose commit the daemon has not sent by then, or that the store says did not commit, is refused as one that does not commit, above.
     If the store cannot confirm whether the record committed, the command reports `the store did not say whether the transaction committed`.
     The daemon keeps the mark while it cannot confirm the outcome.
     Run the command again on that daemon, or restart it with the pod runtime and workflow.
     If the release committed, the daemon continues the same episode with its original bound.

   - While the project's episode is active, the daemon starts no role process in that project and hands no claim a task.
     An operation that would start a role can receive `409 PROJECT_RELEASED`.
     Tasks, notices, messages and starts that come due remain in the database while the release holds them.
     An alert does not wait: a controller notice of an alert kind (`claim-write-refused`, `session-store-fault`, `worker-stalled`, `stall-stopped` or `core-obligation-alert`, `record.ClassAlert`) prompts no role and goes to the deployment's alert route while the release runs, which posts it where the route has a topic and logs it as undelivered where it has none (`record.HeldByProjectRelease`).
     A second project can continue to start work.
     `legion state --json` shows the release and its result as `projectRelease`.
     The completion notification goes to the daemon's recovery path, not to the controller.

2. It lists the project's Sandboxes without inspecting their workspaces.

3. For each pod with a running role, it waits until no role of the pod is in a turn and each role's last activity report names no subagent and no background job that runs, or until the bound.
   It asks no role anything: it sends no push request and takes no answer, so a role's `ready_for_update` answers only a pod update round.
   The release holds every task that would start a turn (step 1), so a role that ends its turn starts no other before the release stops it.
   Each pod's wait is independent of other pods, and a pod with no running role does not wait.

   The bound is `--bound`, or the daemon's `pod_update_grace_minutes` (30 minutes by default), one moment for every pod, counted from the release's start, and at it the release cuts each turn that still runs.

4. When a pod's wait ends, it stops the pod's role processes.
   It waits until the database holds each of the pod's claims queued, which the release's end leaves with its session kept and the release's mark set (`claims.release_stopped`), or until `worker_stop_timeout_seconds` passed after the later of the stop and the bound.
   A role in a turn is stopped at once: the release's end cuts the turn off and keeps its task for the claim's next start, so the release does not wait for the turn.
   It reads each claim from the database, not from the daemon's memory, so a claim whose end the database did not take keeps the pod from being deleted, and the pod is left.
   A claim that failed meanwhile, or that another end left queued first, holds no process, so the release does not wait for it, and its line names how it ended.
   Then it deletes the pod's Sandbox, with the pod and its disk: the Sandbox its line names, whether the issue's own or a task pod's, never one it resolves again from the issue (`SuspendIssueSandbox`).
   A kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) is a volume claim the Sandbox owns, so it goes with the Sandbox too, as at a suspension of the issue (`SuspendIssue`).

   - Under the pod's launch turn, which the delete holds, and before the delete writes anything, it settles each standing record of a replacement of the pod that an update round or a launch wrote before acting (`pod_replacements`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), reading each act from the Kubernetes API as the next boot's sweep would.
     A record whose act was not made, the pod still running as the issue's own, is forgotten, and the daemon logs one line naming the issue, the pod and the record's operation: such a record is one the release's mark left standing, a launch that read the round's pod as replaced just before the mark and was then refused, or a round's replacement whose call failed, one that ran out waiting for the pod's launch turn among them, which no sweep reads while the mark holds.
     Left standing, it would read as made once the pod is gone, and the next boot would tell the issue's architect of a replacement that never took the pod.
     A record whose act was made took an earlier pod, and it stands: the next boot tells the architect of it, as before.
     A record the daemon cannot say was made, or whose read failed, leaves the pod, with a reason that names the record's operation and what was uncertain or failed, and the release forgets no record of the pod then, since it reads every record of the pod before it forgets any.
     A forget that fails leaves the pod too, with a reason that names that record's operation and the error, and each record the release forgot before it stays forgotten.
     When the daemon cannot read the records from its database, the pod is left with a reason that says the records could not be read, with the error, and names no record.

   The daemon pushes nothing for a role.
   The release opens no pod update round, replaces no pod, and takes each claim it stops out of any round it was in.
   A pod update round still open over the pod passes over a claim the release stopped, as it passes over every claim whose session the daemon ended.
   A claim of the project whose issue has no Sandbox, one whose role is starting where no pod stands yet, is stopped at the same time as the pods and waited for in the same way, and its line says so when it was not stored stopped in that time.

5. Once every issue pod ended, it lists the project's Sandboxes again, from the Kubernetes API rather than the daemon's watch of it, since a Sandbox whose create the daemon sent just before the mark can land after the first list.
   Each Sandbox that the first list did not hold gets a line: an issue's pod is taken as in steps 2 to 4, from its claims as they stand then, and every other Sandbox goes with the rest of this step.
   A list that fails here is tried again, up to four tries 10 seconds apart, as the release's first list is, and one that fails each time stops the release short.
   Then it stops the claim of the project's controller, where the daemon runs one, and waits for it as for an issue pod's claims; a controller in a turn has its turn cut off at once.
   Then it deletes the project's other Sandboxes one at a time, in the order of their names, those of the second list after those of the first: the repository caches (`legion-<project>-cache-…`) come before the controller's pod (`legion-<project>-controller`), and any image-probe Sandbox (`legion-probe-<project>-…`) takes its place in that order.

Then the release finishes: it writes its finish and its result to the daemon's database, and a finish the database does not take is written again, a second later and then up to 10 seconds apart, until the database takes it or the daemon stops.
The command reads the release every 5 seconds until it finishes.
Then it prints one line for each Sandbox, `sandbox <name> <kind> <issue> <outcome>`, and one for each claim it stopped, `claim <token> <issue> <role> <session> <how it ended>`, or with `--json` the daemon's object.
A Sandbox's outcome is `deleted` or `left`.
A `left` outcome includes the reason the Sandbox stayed.
While the release has not ended a Sandbox's line yet, its outcome is `waiting`, and a line still `waiting` when the release finishes, stops short, or is ended by a boot counts as a Sandbox left.
The line of each claim the release stopped says whether it is eligible to start again.
An issue that left the workflow, a stopped task, or a tree waiting for admission keeps its own start rules.
If a stop was not stored or its record could not be read, the line reports the error.
The command exits 0 once the release finished and left no Sandbox of the project.
It exits 1 when the release left a Sandbox, stopped short, or was ended by a boot before it finished, when the daemon refused, and when `--wait` ended first, which it says.
By default `--wait` is the release's bound plus 30 minutes once the daemon answers with a release, and `--bound` plus 30 minutes (30 minutes with no `--bound`) before the daemon answers and for a dry run.
When the wait ends after the daemon answered with the release, between two reads or inside one, the command prints the release as it last read it and says that the release goes on in the daemon.
When the wait ends before the daemon answered the `POST`, the command says that the release may not have started: a request that ends while the release waits for the sweep, or before its record commits, makes the daemon clear the mark again and run no release (step 1), and a release whose record committed first goes on with its answer lost.
Read `projectRelease` in `legion state --json` before starting another release.
A release that stopped short names why (`result.failure`), such as a list of the project's Sandboxes that it could not read, and still has a line for each claim of the project it was to stop.
`--dry-run` lists the Sandboxes and the claims a release would stop and reports which stopped claims would be eligible to start again.
It does not settle replacement records, so it does not show whether one would prevent deletion.
It inspects no workspace, sends no requests, stops no roles, deletes no pods and saves nothing.
The command exits 0 when the daemon answers with a dry run.
When `--wait` ends before the daemon answers, it exits 1 and says that a dry run records and starts nothing.

The daemon reads the latest release recorded for this project.
An active release holds starts, as does a release start whose commit the daemon cannot yet confirm.
When the current episode ends, eligible claims start again with their existing sessions unless an independent project pause holds them.
On boot or after an event-stream gap the daemon reads the current episode from the database; a missing notification does not keep a finished episode active, and an old episode cannot end a newer one.
If a daemon starts without the pod runtime or without its workflow, it still serves the API and reports the unfinished release.
It holds starts and does not end or run the episode.
The episode remains unfinished until a daemon with the pod runtime and workflow starts again and completes it.

The start uses the queued-owner or release-stopped-claim path that boot also uses:

- a phase owner that stands behind the entry its phases row names is sent that entry's work, as admission's pass sends it;

- a phase owner level with its entry starts with its phase's resume task, unless its session completed that assignment;

- a claim whose turn the bound cut is sent the task of that turn again, which it kept;

- the role of an open production-check look gets that look's start again, which gives the look's own id and no new task, so the look's task it kept, which gives the same id, is sent at that start; a start of that look already queued with that id is its one start;

- the agent of an issue's open retro after its close gets that retro's start again, with no new task: the retro's task it kept is sent at that start where no turn had taken that task before the release or where the release cut the turn that held it, and a task a turn took and ended is not sent again;

- a claim that is both the role of an open production-check look and the agent of its issue's open retro can receive a request for each; only one process starts.

- the architect of a closed tree's root, while its tree takes a retro's wake (a retro after a close in the tree is open, or the last one ended within the hour), gets that wake's start again, with no new task;

- every other claim, an architect's, a sub-architect's, one of an earlier phase's role or a role of a parent waiting in `awaiting_children`, starts with no new task;

- the project's controller is started again by the daemon's controller keeper, in a fresh session where the keeper replaces its session: one older than `controller_session_max_age_hours`, or one whose second end in a row came before a finished turn.

Those starts go through each new issue pod's [start gate](one-session-load-at-a-time-in-an-issue-pod.md#one-session-load-at-a-time-in-an-issue-pod).
A claim that admission starts receives no second start from release recovery.
An earlier launch can still be ineligible under the current workflow or claim record.
Each new pod builds its workspace from the issue's pushed branch.
The daemon keeps no copy of a workspace, so a new pod restores none ([Rolling back the release that keeps no saved workspace](../rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace)).
A delivery that waited reaches its claim after the start.
A pending delivery for a role that must return waits until its session holds the role again.
The delivery follows the same expiry and pacing rules as after a restart.
Nothing wakes a claim the release stopped before that start.
While the wake pacing holds the start, every one of those deliveries looks again at its turn or five minutes later, whichever comes first.
An ordinary listener wake does not start a claim that the release stopped before its eligible start.
Dispatch's role holders still name the kept session across the stop and start.
The release and the starts charge no launch failure and no death.
The release changes no claim that was queued or failed before it, except that it takes each claim of a pod it leaves out of its update round (below).

A pod is left when its claims were not stored stopped in time (`worker_stop_timeout_seconds` after the later of the stop and the bound), when a recorded replacement of it could not be settled before its delete (step 4), or when its delete failed.
The daemon ends each affected claim's session, keeps its task for a later start and clears the release-stopped mark.
A claim in a turn is stopped at once, which cuts the turn off.
It also takes each claim of the pod out of any pod update round, so a round opened before the release does not replace the pod once its claims start again.
The release waits up to twice `worker_stop_timeout_seconds` for each such stop to be stored before it finishes.
Each such claim's line shows its queued state and that the release does not start it.
When the stop was not stored, the line shows the claim's recorded state and the reason.
The controller's pod, a repository cache or an image probe is left when the volume guard refuses its delete or when the Sandbox was written after the release read it.
The controller's pod is left too when the controller's claim was not stored stopped in time, and so is a Sandbox whose labels name no kind that the release deletes.
When the controller's pod is left, the release stops its claim without scheduling a start.
Do not switch clusters while a source pod remains.
Investigate the reported failure on the source cluster and run the release again under the operator pause.

A release that stopped short, or that an older daemon ended at boot, can leave Sandboxes of the project too: list them (`kubectl -n <namespace> get sandboxes -l legion.dev/project=<project>`) before the project moves.
