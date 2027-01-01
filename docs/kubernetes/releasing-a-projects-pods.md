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

While the project is paused ([Pausing a project](pausing-a-project.md#pausing-a-project)), a daemon process that has run no release answers the release `409 PROJECT_PAUSED`, its dry run included, and records, stops and deletes nothing.
The pause ended each role's session, and a release reads a pod in which no role process runs only through the pod's launcher, which does not use the issue's attribution trailers (step 2 below), and asks nobody in that pod to push.
The refusal names the pause that stands under `pause`.
The command prints the refusal and exits 1.
Resume the project (`legion project resume`), which starts again each queued owner of an open step whose issue is still in the workflow, and run the release again.
The daemon reads the pause before the release sets its mark, and again in the transaction that records the release, which takes the same lock as the pause's own transaction, so of a pause and a release asked at the same moment one is refused.
A daemon process that has run a release answers that release, its dry run included, before it reads the pause, as it does with no pause, since that answer starts nothing: a pause is refused while the release runs (below), so a pause that holds the project then was taken once the release had finished, and the command run again prints that release and exits as it does with no pause.

The release does five things, in this order:

1. It sets a mark in the daemon's memory, and then records itself in the daemon's database.
   The mark comes first, before the record and before the release reads which claims it stops, and every role start reads the mark once more just before its role starts, so a start either sees the mark or is among the claims the release stops.
   Once the mark is set, the release waits for an orphan sweep that began before the mark to end its orphan reconciliation, its stale-plugin refresh and its pod update rounds, before it records itself or reads, asks or deletes anything; every sweep after reads the mark and skips those three (`sweepOnce`, `packages/daemon/internal/daemon/daemon_reconciliation.go`).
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

   - From the mark until the daemon's process ends, the daemon starts nothing of the project: it creates no Sandbox, pod, repository cache or image probe, starts no role process, and hands no claim a task.
     The operator's spawn, retry and deliver, a fresh session and a compaction, and the controller's `retry` and `replace_pod` (`POST /legion/v1/agents/retry` and `issues/pod-update`) are refused `409 PROJECT_RELEASED` (`… refused: the project release holds every start until the daemon's next boot`); the controller's `stop`, `set_p0_bound` and `clear_p0_bound`, and the operator's `legion project set-p0-bound` and `clear-p0-bound`, start nothing directly and still run (any start a P0 bound change's pass queues waits in the outbox until the next boot).
     A pause is refused `409 PROJECT_RELEASING` until the release has finished, and taken once it has ([Pausing a project](pausing-a-project.md#pausing-a-project)), so a project is paused under the mark only once the release has finished.
     A project that is paused as well gets the same refusal, not the pause's `PROJECT_PAUSED`, because each of those routes asks the release's refusal first ([Pausing a project](pausing-a-project.md#pausing-a-project)).
     A task, notice, message or start that comes due waits in the database until after the next boot.
     That boot makes each start the release held due at once (`expediteReleaseHeldStarts`, `internal/daemon/outbox_lanes.go`); any other held row keeps its due time.
     An alert does not wait: a controller notice of an alert kind (`claim-write-refused`, `session-store-fault`, `worker-stalled`, `stall-stopped` or `core-obligation-alert`, `record.ClassAlert`) prompts no role and goes to the deployment's alert route while the release runs, which posts it where the route has a topic and logs it as undelivered where it has none (`record.HeldByProjectRelease`).
     The queued workspace check of the close of a pod whose issue left the workflow is finished and acts on nothing more: the first idle pass after the next boot checks again each such pod that still stands.
     The daemon still serves its API, and `legion state --json` shows the release and its result as `projectRelease`.
     The daemon's state events do not wait: they start or prompt no role, so each claim the release stops goes out as a change of that claim's state on the project's state lane.
     `projectRelease` is no part of what Dispatch observes of the daemon, so the release's start, its pods' lines and its end at the next boot publish no event of their own.

2. It reads each issue pod's workspace through the shim of one running role other than the reviewer, each pod on its own and all pods at the same time.
   The shim counts ordinary workspace work: commits under working copies, local bookmarks, local tags or side heads that the clone made, excluding commits that origin's branches or tags hold and commits with no change or description.
   A head left behind by an unrelated fetch is not ordinary work.
   Until the issue's pull request merges, the shim also counts commits whose `Omp-Session: <session>` trailer names a session of the issue's claims, or whose `Dispatch: <KEY>` trailer names the issue.
   After the merge, the trailer alone is not evidence of unpublished work, but ordinary local work still counts.

   - The daemon sends the issue key, merge status, session names, and only confirmed final heads of merged pull requests in the issue's own repository.
     A confirmed head is either a confirmed merge snapshot or a confirmed merged pull request row, compared case-insensitively with the issue's `github_repo`, or with `repo` when that field is empty.
     A missing repository identity, a linked repository, a queued start, a pending delivery and a next-change start authorize no exclusion.
     The shim leaves out each confirmed head and its ancestors even if a squash merge and branch deletion left them visible locally.
     The request can carry 40-digit and 64-digit heads.
     If a role's reader refuses exactly a 64-digit merged head by index in the read's own result frame, the daemon repeats that first read once to the same reader without 64-digit merged heads and keeps every 40-digit head.
     A timeout, malformed answer, generic error or other refusal is not repeated.
     Current daemon code sets neither `merge_head_confirmed` nor `head_confirmed`, so unconfirmed squash-merge heads do not suppress work in the release's read.
     The release can ask running roles to push and report `deleted_lost` for such historical work, while still deleting the pod under the existing project-release deletion policy.
     A new commit on top of a merged head can still count.
     If the stored information cannot be read or exceeds the frame's bounds, the daemon treats the read as refused and asks the pod's roles.
     If the pod is deleted without a successful read, its outcome is `deleted_read_refused`.
     The shim counts each commit once, runs no Git commands, and sends no commit contents.
     This covers the ordinary work the pod update round and the close of a left pod count ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), [Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
     A workspace read that fails does not report a clean workspace.

   - A pod in which no role process runs has no shim to read: the release reads it through the pod's launcher instead, just before its delete (step 4), with the launcher's `workspace-work` read, the one the close of a left pod makes where no role process runs ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
     A pod where only the reviewer runs is read through its launcher too, once, before its delete, as a pod where no role process runs, since a reviewer an earlier own-clone deployment started may still work in its private clone of the issue rather than the issue workspace.
     The launcher uses that ordinary workspace read rather than the release's issue-attributed shim read.
     Its result can include a local tag or a side head the clone made, but it does not use the release's `Omp-Session` or `Dispatch` trailer rules.
     The pod's line names the launcher read as its reason, beside the count and the working-copy flag that read found.
     A launcher that does not answer the read or refuses it, and a pod the runtime holds no pod of, leave the workspace unread: the line's reason is `no role process other than the reviewer's ran in it, and its launcher did not read its workspace (workspace-work): …`, with the error.

3. As soon as a pod's own read is done, it asks each running role of that pod when its workspace holds unpushed commits, its shim refused the read, a role of it is in a turn, or a role of it reports running background work.
   So a slow shim in one pod delays the ask of no other pod.
   A shim of an image older than the read refuses it.
   A pod where only the reviewer runs has no read to ask on: its reviewer is asked when it is in a turn or reports running background work.
   If a role reports a running subagent or background job, or has sent no activity report since its last turn, the release asks it and waits as it would for a role in a turn.
   The ask reaches each running claim once, on that claim's own Envoy topic, as an update round's ask does, so it can arrive in the middle of a turn (`supervise.ReleaseTask`), and the pod's line keys each asked entry by its claim token (`token`), telling two agents of one role apart.
   It gives the moment the daemon deletes the pod, and says that work not pushed by then goes with the pod.
   It asks the role to push deliverable work to its assigned branch when safe and permitted.
   If the role cannot safely push its own work there and wants to keep it, it saves that work on a new recovery branch.
   The role records the repository, full branch ref and exact commit on the Dispatch task.
   The role fetches the ref into `$LEGION_WORKSPACE` if that copy has the same origin as the recovery branch's repository.
   It asks the role to let its subagents and background jobs finish, have each subagent save its own work the same way, answer `ready_for_update` with the ask's round (`release:<id>`), then end its turn.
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
   It waits until the database holds each of the pod's claims queued, which the release's end leaves with its session kept and the release's mark set (`claims.release_stopped`), or until `worker_stop_timeout_seconds` passed after the later of the stop and the bound.
   A role in a turn is stopped at once: the release's end cuts the turn off and keeps its task for the claim's next start, so the release does not wait for the turn.
   It reads each claim from the database, not from the daemon's memory, so a claim whose end the database did not take keeps the pod from being deleted, and the pod is left.
   A claim that failed meanwhile, or that another end left queued first, holds no process, so the release does not wait for it, and its line names how it ended.
   A pod no read through a role reached, since no role process ran there at any read or only the reviewer's did, is read through its launcher now, once its claims are stopped (step 2), and that read is its last.
   Then it deletes the pod's Sandbox, with the pod and its disk.
   A kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) is a volume claim the Sandbox owns, so it goes with the Sandbox too, as at a suspension of the issue (`SuspendIssue`).

   - Under the pod's launch turn, which the delete holds, and before the delete writes anything, it settles each standing record of a replacement of the pod that an update round or a launch wrote before acting (`pod_replacements`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), reading each act from the Kubernetes API as the next boot's sweep would.
     A record whose act was not made, the pod still running as the issue's own, is forgotten, and the daemon logs one line naming the issue, the pod and the record's operation: such a record is one the release's mark left standing, a launch that read the round's pod as replaced just before the mark and was then refused, or a round's replacement whose call failed, one that ran out waiting for the pod's launch turn among them, which no sweep reads while the mark holds.
     Left standing, it would read as made once the pod is gone, and the next boot would finish it, and end as replaced the round it belongs to, where it has one, although that replacement never took the pod.
     A record whose act was made took an earlier pod, and it stands: the next boot finishes it and ends the round it belongs to, where it has one.
     A record the daemon cannot say was made, or whose read failed, leaves the pod, with a reason that names the record's operation and what was uncertain or failed, and the release forgets no record of the pod then, since it reads every record of the pod before it forgets any.
     A forget that fails leaves the pod too, with a reason that names that record's operation and the error, and each record the release forgot before it stays forgotten.
     When the daemon cannot read the records from its database, the pod is left with a reason that says the records could not be read, with the error, and names no record.

   Then it ends the pod's hold streaks; when it cannot end them, it logs the error and goes on, and the streaks stand until the idle pass reads the issue after the next boot.
   A pod it asked nothing is deleted as soon as its last read and its stop are done.
   A turn the bound cuts can write between the last read and the stop, and that write goes with the pod with no line that names it.
   The daemon pushes nothing for a role.
   The release opens no pod update round, replaces no pod, and takes each claim it stops out of any round it was in.
   A pod update round still open over the pod passes over a claim the release stopped, as it passes over every claim whose session the daemon ended: it neither asks that claim nor waits for it, since only the next boot starts it ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
   A claim of the project whose issue has no Sandbox, one whose role is starting where no pod stands yet, is stopped at the same time as the pods and waited for in the same way, and its line says so when it was not stored stopped in that time.

5. Once every issue pod ended, it lists the project's Sandboxes again, from the Kubernetes API rather than the daemon's watch of it, since a Sandbox whose create the daemon sent just before the mark can land after the first list.
   Each Sandbox that the first list did not hold gets a line: an issue's pod is taken as in steps 2 to 4, from its claims as they stand then, and every other Sandbox goes with the rest of this step.
   A list that fails here is tried again, up to four tries 10 seconds apart, as the release's first list is, and one that fails each time stops the release short.
   Then it stops the claim of the project's controller, where the daemon runs one, and waits for it as for an issue pod's claims; a controller in a turn has its turn cut off at once.
   Then it deletes the project's other Sandboxes one at a time, in the order of their names, those of the second list after those of the first: the repository caches (`legion-<project>-cache-…`) come before the controller's pod (`legion-<project>-controller`), and any image-probe Sandbox (`legion-probe-<project>-…`) takes its place in that order.

Then the release finishes: it writes its finish and its result to the daemon's database, and a finish the database does not take is written again, a second later and then up to 10 seconds apart, until the database takes it or the daemon stops.
The command reads the release every 5 seconds until it finishes.
Then it prints one line for each Sandbox, `sandbox <name> <kind> <issue> <outcome>`, and one for each claim it stopped, `claim <token> <issue> <role> <session> <how it ended>`, or with `--json` the daemon's object.
An issue pod's outcome is `deleted_clean` (its last read found no unpushed commit), `deleted_unread` (no role process other than the reviewer's ran there at any read, and its launcher did not read it: the reason gives the error), `deleted_lost` (deleted with the unpushed commits the line counts), `deleted_read_refused` (its workspace went unread at the end) or `left` (with its reason).
A pod no role process other than the reviewer's ran in at any read is `deleted_clean` or `deleted_lost` according to its launcher's workspace read, and its line says that its launcher read it.
A `deleted_read_refused` pod's shim refused the last read, and the line gives the refusal, or no role process other than the reviewer's ran at the last read after an earlier read reached one: the line then gives what that earlier read found, its count `at an earlier read`, and the reason `no role process other than the reviewer's ran at the last read`.
Every other Sandbox is `deleted` or `left`.
While the release has not ended a Sandbox's line yet, its outcome is `waiting`, and a line still `waiting` when the release finishes, stops short, or is ended by a boot counts as a Sandbox left.
Until the bound, the line of an asked pod names each role the ask was written to, and when it answered.
At the bound it keeps only the roles the ask reached and those that answered, and for each of them that did not answer it says that the bound passed first.
The line of a claim the release stopped ends `project_release (the next boot starts it)` when the next boot starts it (below), and `legion claims list` shows such a claim `queued`, its session kept.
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
A pod deleted with work lost does not change the exit code.
`--dry-run` reads the workspaces as the release would, a pod in which no role process runs, or only the reviewer, through its launcher, and prints each Sandbox with the outcome a release would give it from the reads now (without the settle of replacement records, below), the roles it would ask (`a release would ask …`), and the claims it would stop, each line ending `project_release (the next boot would start it)`, or `project_release (the next boot does not start it)` for a claim of an issue that left the workflow which the next boot would leave stopped, of a tree that lingers or waits in the line, whose root has no record, of the role whose step a stopped task stands at while that stop holds the issue, or of a root architect the issue's task roster would not start, or `project_release (whether the next boot would start it is not known)` where the release cannot tell, as above.
It reads no record of a replacement (`pod_replacements`), so it does not show a pod that a release would leave over such a record (step 4).
It names the roles a release would ask for each pod whose workspace holds unpushed commits, whose shim refused the read, that has a role in a turn, or that has a role reporting running background work, as step 3 reads them.
It asks, stops and saves nothing, and exits 0 when the daemon answers with a dry run.
When `--wait` ends before the daemon answers, it exits 1 and says that a dry run records and starts nothing.
A daemon process that already ran a release answers `--dry-run` with that release instead: the command says so, and prints that release and exits on it as on a release.

**What the launcher's read counts.**
Where the pod's launcher makes the read (steps 2 and 4), it counts every commit under a working copy, a local bookmark, a local tag or a side head the clone made that no branch or tag on origin reaches, and a change in the working copy (`workspace.ReadWork`, `internal/workspace/work.go`).
A side head the clone made is a visible head that no working copy and no bookmark reaches and that origin's branches and tags did not reach at the jj operation that made it, such as a role's change left behind when the role ran `jj new <base>` over it; jj's evolution log names that operation (`ownSideHeads`).
A commit with no change and no description counts for nothing, and so does a commit that an origin branch or a tag known to be on origin reaches.
So the heads of branches the remote deleted after their merge, which Legion's clones keep visible (`git.abandon-unreachable-commits = false`), read as nothing unpushed.
An otherwise-unreferenced commit that an origin fetch left visible after origin rewrote or deleted its branch does not count: origin's branch reached it when the fetch brought it in.
Where jj lists work, Git reads each commit's actual parents and leaves out work reached by origin branches, origin tag targets recorded by jj or merged heads (`lessGitReaches`).
If the jj query for origin tag targets fails, the read fails.
On a clone with a `.git/shallow` whose Git lacks part of the history `origin`'s refs reach, a read that still lists work fails, naming `git fetch --unshallow origin` (`historyWhole`).
Issue pods do not fetch origin tags by default, so a tag a role fetches into the clone with Git, or pushes directly to origin, is absent from the clone's view of origin.
So where a read lists a commit or a changed working copy, the daemon reads `origin`'s branches, tags and notes of the pod's repository as they stand, with every commit the notes reach (`workspace.NewOriginTips`).
It then reads the workspace again, leaving out each listed commit that `origin` names, and the commit of a changed working copy where `origin` names it, each with its ancestors (`leaveOutOriginHeld`, `internal/runtime/sandbox/origin_held.go`).
It does so again for each such commit the next read lists, while the read has room for more heads: the merged heads and the origin tips share the request's limit of 100 heads.
A read lists the first 20 of the commits it counts.
So a commit that `origin` holds can still count as unpushed: where no read lists it, where the request has no room for it, or where `origin` holds it only below a branch or tag whose own commit no read lists.
A commit below one that is left out is left out with it, listed or not.
To take such a commit out of the count before a release, first check that `origin` holds it.
Then delete its local tag with `git tag -d <name>`.
Where jj still lists it as a side head, run `jj abandon 'commit_id(<commit-id>)'`, but only after you check that no unpushed work descends from it.
A read of `origin` that fails leaves the count as it is, except where only the read of its notes failed: the branches and tags it read are still weighed.
A read again that fails leaves the count of the last read that succeeded.
The one exception is a pod whose reader refuses a 64-digit head: nothing counts as unpushed where its last answer lists every commit it counts and says that it read the side heads, its working copy is unchanged, and `origin` names each listed commit (`originHoldsWhole`).
A launcher of a release that had no such read says nothing of it when it connects, and the daemon sends it none, so the read of that pod fails.

The release lives in the process that started it, and only a boot of the daemon on the same database ends it: the boot stamps it ended (`endedBy` is `boot`), and a later `GET` says so.
A restart while the release still runs ends it the same way.
The restarted daemon waits up to about 90 seconds for the stopping daemon's hold on the project, before it reads or writes the database ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)).
It stops if that daemon still holds the project at the end of the wait (`takeProjectHold` and `projectLockWait`, `packages/daemon/internal/daemon/project_lock.go`).
So the release stays unended while the restarted daemon waits, and its boot ends the release only once it holds the project.
The boot then starts each claim the release stopped, once, at the daemon's wake pace, each on the session it kept, with the daemon's spawn: an owner of an open step through the boot's start of each queued owner (`startQueuedOwners`, `packages/daemon/internal/workflow/resume.go`), and every other claim through `startReleaseStopped` (`packages/daemon/internal/workflow/resume_release.go`):

- a phase owner that stands behind the entry its phases row names is sent that entry's work;

- a phase owner level with its entry starts with its phase's resume task, unless its session completed that assignment: the release's taking its answer marks the assignment that answer's turn held as interrupted, as an update round's answer does (`ReleaseAnswered`, `packages/daemon/internal/supervise/release_task.go`), so a turn the release's ask ended counts as no completion and the owner is given the task again;

- a claim whose turn the bound cut is sent the task of that turn again, which it kept;

- the role of an open production-check look gets that look's start again, which gives the look's own id and no new task, so the look's task it kept, which gives the same id, is sent at that start; a start of that look already queued with that id is its one start;

- the agent of an issue's open retro after its close gets that retro's start again, with no new task: the retro's task it kept is sent at that start where no turn had taken that task before the release or where the release cut the turn that held it, and a task a turn took and ended is not sent again;

- a claim that is both the role of an open production-check look and the agent of its issue's open retro after its close gets both of those starts, each unless one of its own is already queued, so it is still started where the look ends before the look's start runs; the boot's own starts carry no task, so one of them that runs second finds the claim already started and gives it nothing, while a start the release held keeps its own task and delivers it when it runs, first or second;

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
The release's ask is no task, and no daemon sends it again.
Each new pod builds its workspace from the issue's pushed branch.
The daemon keeps no copy of a workspace, so a new pod restores none.
A delivery that waited reaches its claim after the start.
Six deliveries wait until the new session holds the claim's role again: a notice, a role message, a phase-ended message, a hook prompt, a kept prompt to an agent of a task and a merge-queue removal message (`bootStartComing`, `packages/daemon/internal/daemon/projectrelease_mark.go`).
A role message published while nobody holds the role would end undelivered, and a phase-ended message, a hook prompt or a kept prompt to an agent of a task would be refused by a listener that keeps nothing for a publish naming no sender session, or kept by an earlier listener for an hour that could lapse before the session is back, so none of the four is published before then.
The hour that the row of a phase-ended message, a hook prompt or a kept prompt to an agent of a task waits for a session does not run while the release holds the row or while the row waits for the start, and runs from the started session's ready after it ([A message to a role no live session holds](a-message-to-a-role-no-live-session-holds.md#a-message-to-a-role-no-live-session-holds), the item on the daemon's kept messages).
One for a claim that failed, or whose mark a later end or launch cleared, is handled as any delivery for a role nobody holds, and so is one for a claim of an issue that left the workflow which the boot leaves stopped, except that a phase-ended message, a hook prompt or a kept prompt ends without a send there.
So is one for a claim of a tree that lingers or waits in the line, which the boot leaves to the re-admission or the promotion that starts it, or of a tree whose root has no record.
So is one for a claim of the role whose step a stopped task stands at while that stop holds the issue, since the boot leaves that claim to the task's restart.
Nothing wakes a claim the release stopped before that start.
While the wake pacing holds the start, every one of those deliveries looks again at its turn or five minutes later, whichever comes first.
The wake the Envoy listener reports for a message to the claim's session or role starts nothing, since no wake starts again a claim the release stopped ([Liveness rules](liveness-rules.md#liveness-rules)), but for a closed tree's root architect while its tree takes a retro's wake: a message to its role queues that wake's start, which a release still running holds until the boot, and the boot writes no second start of it.
The listener reads such a claim's session `gone` from the release's stop on, because that stop deletes the session's registration once the process has ended, as every stop of the daemon's own that ends a live process does ([Liveness rules](liveness-rules.md#liveness-rules)).
Dispatch's role holders still name that session: a claim the release stopped holds its role (`supervise.HoldsRole`), so neither the stop nor the boot's start on the same session changes the set Dispatch reads.
The release and the starts charge no launch failure and no death.
The release changes no claim that was queued or failed before it, except that it takes each claim of a pod it leaves out of its update round (below).
A restart on the configuration of the release's own cluster also adopts each pod the release did not reach, as after any restart.
A restart on another cluster's configuration finds none of those pods, so the move changes the configuration only once the release ended with no pod left.

A pod is left when its ask could not be written by the bound, was written only at the bound or reached no session of its roles by the bound, when its claims were not stored stopped in time (`worker_stop_timeout_seconds` after the later of the stop and the bound), when a recorded replacement of it could not be settled before its delete (step 4), or when its delete failed.
The release then gives each claim that ran there the daemon's stop: it ends the claim's session, keeps the task of its phase for the start that brings it back, and clears the release's mark, so no boot starts it, and the pod keeps its disk and the work on it.
A claim in a turn is stopped at once, which cuts the turn off.
It also takes each claim of the pod out of any pod update round, so a round opened before the release does not replace the pod once its claims start again.
The release waits up to twice `worker_stop_timeout_seconds` for each such stop to be stored before it finishes.
Each such claim's line ends `queued (the next boot does not start it)`.
When the stop was not stored in that time, the line names how the claim's own record stands instead and whether the next boot starts it, and adds why the stop was not stored, in parentheses.
The controller's pod, a repository cache or an image probe is left when the volume guard refuses its delete or when the Sandbox was written after the release read it.
The controller's pod is left too when the controller's claim was not stored stopped in time, and so is a Sandbox whose labels name no kind that the release deletes.
When the controller's pod is left, the release gives the controller's claim the daemon's stop, as it gives a left issue pod's claims, and waits for that stop in the same way, so the controller's line ends `queued (the next boot does not start it)`.
Move nothing while such a pod stands, and recover it in this order:

1. Restart the daemon on the configuration of the cluster that holds the pod.
   The boot ends the release and starts each claim it stopped again in that cluster, except the claims the boot leaves stopped, as this section says above, and the left pod's claims stay queued, which no boot starts.
   If the daemon already runs on another cluster's configuration, release the project there first, so that the restart leaves no pod behind in that cluster.

2. For each claim of that pod (its line ends `queued (the next boot does not start it)`), run `legion claims retry --operator-token-file <file> --claim <token>`, which starts its role again in that pod, on its disk and on the session it kept, so it can push.
   Leave a claim queued to give its unpushed work up: the next release reads a pod where no role process runs through its launcher, asks nobody, and deletes it (`deleted_lost` where that read finds work).

3. Run the release again.
   It asks the pod's roles and deletes the pod, and it exits 0 once no pod is left.
   Where a claim left queued ran an issue's task workflow that the daemon had still to import, the import, and with it the issue's task work, waits until it knows that claim's process ended.
   It counts this release's delete of the issue's pod as that end once a boot has ended this release, because each release records the cluster and namespace it ran in (the UID of the cluster's Sandbox CRD and the namespace) and this one ran where the earlier release left the pod.
   A release in another cluster or namespace never counts, since the pod it deletes is another Sandbox of the issue; one an earlier daemon recorded, or one after an earlier release that read no pod of the issue, counts only where no role of the issue started after the earlier release.
   Only then restart the daemon on the configuration of the cluster the project moves to.

A release that stopped short, or that a boot ended before it finished, can leave Sandboxes of the project too: list them (`kubectl -n <namespace> get sandboxes -l legion.dev/project=<project>`) before the project moves.
