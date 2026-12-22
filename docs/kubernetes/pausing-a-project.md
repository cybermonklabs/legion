# Pausing a project

A project can be paused and resumed as a whole.
While it is paused, its daemon admits no issue, and it launches no session and hands none a task, except the controller's while the controller's own pause stands.
Every other session stops with its conversation kept, and its pod stays.
Each task, notice, start and wake that arrives meanwhile waits, and a resume lets the held work out through the wake pacing, so a resume starts no wave of sessions that each read their whole context again.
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
After the resume each pod is decided as at any other time, except that each removal of a pod in which the pause stopped a role first reads every head of its disk (below): a resumed role works on in the pod it left.

**A pod in which a pause stopped a role.**
A pause's stop protects the pod it stopped its role in after the pause too.
The daemon asks each stop of a role before the claim's machine ends that role's session, and ends it `stopped` after (`AskPauseStops` and `EndPauseStop`, `internal/store`), and the store writes no pod on the stop's row at either moment.
A stop covers the pod its row names until that pod goes, however many roles of the pod have run since, because a role that ran need not have pushed what it held when the pause stopped it (`pods.PauseStopPods.Covers`, `internal/pods/pods.go`).
The stops that count are the rows that ended `stopped` and the rows still open, of any pause, ended or open (`Store.PauseStopPodsOf`, `internal/store/pause_stops.go`): an open row may be a stop whose session has already ended and whose end has not landed.
A stop that was cancelled, taken over or failed has stopped no role and covers nothing.
A row that names no pod (`NULL`), as every row does until it is bound, is bound to the issue's live pod as the runtime reads it at the daemon's first reading of the stops in an update sweep or a launch (`pauseStopPods`, `internal/daemon/podupdate.go`, and `Store.BindPauseStopPods`).
The daemon logs `supervise: stops of a project's pause that stopped a role of this issue name no pod; they now name the pod the issue runs, which they cover until that pod goes`, with the issue and the pod.
From then on the row covers that pod and not the issue's next one, after a restart too, and a row bound while the issue had no pod covers none.
Until a row is bound, it covers whatever pod the issue has.

Where a stop covers the pod, each removal of the pod that the daemon makes on its own account first waits for the launcher's read of every head of its disk (`workspace.ReadAllWork`), whatever drift or reason asks for the removal, and keeps the pod where that read finds work that origin lacks or cannot be made.
That read counts every visible jj commit, a side head that no working copy and no bookmark reaches among them.
It counts every commit Git reaches from a ref outside jj's own `refs/jj/*` as well: a ref that jj never imported, each Git worktree's `HEAD`, and each entry of the `refs/stash` reflog.
It counts no commit that origin's branches or tags reach, and no commit with no change and no description.
Git, which reads each commit's parents from the commit itself, decides which of jj's commits those refs reach, since jj records a commit it read while `.git/shallow` listed it with no parent; on a shallow clone whose Git lacks part of the history origin's refs reach, a read that still finds work cannot be made (`lessGitReaches` and `historyWhole`, `internal/workspace/work.go`).
jj's hidden commits, the rewritten, abandoned and undone ones that only `refs/jj/*` keep, are not counted, and go with the disk.
A commit that a fetch left visible after origin rewrote or deleted a branch counts too, since this read does not tell it from a side head a role made, so a disk that holds one keeps its pod.
The launcher runs Git's plumbing alone for that read, with no pager, no signature check, no file monitor and no lazy fetch, so no program that a role writes into the clone's Git configuration runs as the launcher.
No replace ref, entry of `shallow` or commit-graph file in the clone changes which parents the read walks (`gitReadOptions`, `internal/workspace/work.go`), and no entry of `info/grafts` does either, since the read names a graft file that does not exist (`launcherReadEnv`, `internal/launcher/workspaceread.go`).
The read trusts the rest of the clone, which a role can also write: its objects, its refs under `refs/remotes/origin` and jj's own view of the commits (`ReadAllWork` says what each could hide).
A launcher that cannot make the read, as on a worker image older than it, is a read that cannot be made.
These are the removals:

- an update round's three replacements, through a role's process, by issue, and the one that a launch into the round's pod makes, whatever drift opened the round, a drift that breaks the pod included (`roundClock.needsAllHeads` in `internal/daemon/podupdate.go`, `roundKeeps` in `internal/daemon/podkeep.go`).
  Each reads the holds and the stops again after its read of the disk and under the pod's launch turn, and refuses the replacement over anything but a clean read of every head (`allHeadsRefusal`, read by `replacementDue`, `issueReplacementDue` and `launchReadAgain`).
  A replacement by issue reads whether a machine of the issue is in a decision, and keeps the pod for such a machine whether or not the project is paused (`issuePodKept`).
  While a pause of the project is in force, the launch's reading after its read of the disk also keeps the pod for a sibling claim whose machine is in a decision, which can be the pause's stop of it that is not published yet; the launching claim's own machine is in its launch's decision and keeps nothing (`decidingSiblingWhilePaused`).
  Each writes the replacement's record before the runtime acts (`pod_replacements`), and that record reads the store's stopped rows again in its own transaction, after the issue's pause lock, which a stop takes before it writes its row (`RecordPodReplacement` and `PauseStopFence`, `internal/store`): a stop that covers the pod and committed after the replacement's last reading refuses the record over anything but a clean read of every head, so nothing is recorded and the runtime is asked for nothing.
  The round's replacement logs `supervise: a project's pause stopped a role in the pod of this update round after the round's last reading of the stops, and the record of the replacement read the stop; the replacement was decided over no clean read of every head of the pod's disk, so nothing is replaced and the round stays open`, and the launch keeps the pod, saying the record read the stop;

- a launch's own replacement of the issue's live pod, for a reason of the launch's own: launchers not bound to the pod, a stored template that cannot be read, a facet fixed for the pod's life that moved, or another disk shape (`relaunch`, `internal/runtime/sandbox/relaunch.go`).
  Under the pod's launch turn the launch asks the daemon whether a stop covers the pod (`pauseStopCovers`, `internal/daemon/podupdate.go`), and where one does, a launcher of the pod reads every head before the launch touches anything (`pauseStopRead`).
  Where none did, the launch asks again after its own ordinary read of the disk, where it makes one, and before anything takes the pod, and a stop that covers the pod by then keeps it, since no read of every head was made (`pauseStopRecheck`).
  While a pause of the project is in force, the daemon keeps the pod at either reading, with no read, where a sibling claim of the issue has its machine in a decision, which can be the pause's stop of it that is not recorded yet, as the launch into the round's pod does (`decidingSiblingWhilePaused`).
  Where its ordinary read found work or could not be made, the daemon records the replacement before the launch takes anything, and the record reads the stops again in its own transaction: a stop that covers the pod refuses it (`runtime.ErrPauseStopCovers`), and the launch keeps the pod, waits for its update round and logs `sandbox runtime: a project's pause stopped a role in this pod after the launch's last reading of the stops, and the daemon's record of the replacement refused it; no read of every head of the pod's disk was made, so the launch keeps the pod and waits for its update round` (`pauseStopAtRecord`);

- a launch's suspension of a running Sandbox to relabel it for the issue's new tree, which sends no patch at all where the read keeps the pod (`ensureSandbox`, same file).
  It asks the daemon once, since it makes no read of its own that a later stop could come during, and the daemon keeps the pod at that reading for a sibling in a decision too;

- the release of a pod no claim owns, which makes that read where a stop covers the pod (`unownedReleaseRows`, same file).
  A Sandbox that keeps a volume the issue's next pod mounts keeps it, and that release reads no disk ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

A launch asks about a pod that is not live too, unless the pod is already being deleted or its Sandbox is already suspended: no launcher of such a pod can read every head, so where a stop covers it the read cannot be made, and the launch keeps it (`pauseStopRead`).
The release of a pod no claim owns reads the pod as covered only where the runtime names the issue's live pod (`pods.IdleView.PauseStopCovers`).
A release whose workspace check read the disk, since no stop covered the pod when its pass read the stops, or since one did and the check read every head, reads the claims' machines again under the pod's launch turn just before its teardown takes the pod, and the transaction that commits the release reads the store's stopped rows itself (`releaseIssue`, `internal/daemon/outbox.go`, and `CommitIssueRelease`).
A machine in a decision at that reading keeps the pod, the teardown waits for its next attempt, and this holds over a check that read every head too.
Where a stop committed before the commit now covers the pod over a check that did not read every head of the disk clean, as where a pause began after the check and stopped a role of the pod, the teardown takes nothing and cancels the release with the hold `pause_stopped_after_check`, which leaves the pod and its roles as any cancel leaves them.
It logs `outbox: a project's pause stopped a role in the pod after the release's workspace check, which did not read every head of its disk; the teardown takes nothing and the release is cancelled`, with the issue, the pod's UID, the check's scope (`workspaceReadScope`) and the hold.
The next pass decides the pod afresh and, since the stop covers it, reads every head of its disk.
A teardown run again after the runtime's read committed its release, or after its record landed, is past its point of no return and finishes the release whatever the stops say (`CommitIssueRelease`, `internal/store/issue_release.go`), and a stop whose transaction commits after that commit finds the release committed.

A window remains on each removal whose last check is a read of the daemon's under the pod's launch turn rather than a write of the store's before the runtime acts, as D4 of dispatch://INFRA-6576 has it: a stop whose record commits after that last check and before the runtime's act is not read.
These are the launch's own replacement over a clean read, which writes no record, after its reading of the stops (`pauseStopRead`, `pauseStopRecheck`); the launch's suspension to relabel a Sandbox, after its one reading (`ensureSandbox`); and the round's replacements through a process and by issue, after their last word under the launch turn (`replacementDue`, `issueReplacementDue`), which comes after their record.
A release's teardown and the replacements whose record is the last write before the act (the launch into the round's pod, and the launch's own replacement over a read that found work or failed) leave no such window for a stop whose record commits, since the stop and the write order on the same lock, and the record or the commit reads the committed stop.
The daemon opens a stop's row before the claim's machine ends the role's session, so no stop ends a session before its row is in the store.
Each launch's reading of the stops still keeps the pod, while a pause of the project is in force, for a sibling claim whose machine is in a decision (`decidingSiblingWhilePaused`), and a release's teardown keeps it for any machine in a decision, as above.
A close, a park or a linger of the issue's tree, the end of a production check's look and a tree's teardown are outside this rule, and take the pod as they take any other.

A keep tells no role of the issue, and the daemon starts no stopped role to push its work.
The round's keep ends the round with no replacement and logs `supervise: kept a pod in which a project's pause stopped a role; the read of every head of its disk found work that origin lacks, or could not be made, and the round ended with no replacement and started no stopped role`, with the `cause` `pause_stopped_round_keep` (`keepPodForRound`, `internal/daemon/podkeep.go`).
Where a launch waits for that round, the controller gets an update-stalled notice that names the pod, the waiting roles and the read's result.
Over drift that breaks the pod, the sweep then opens no round over it while the issue's decline of that pod stands (`podDeclineStands`, `internal/daemon/podkeep.go`).
At each such sweep it logs `supervise: a project's pause stopped a role in this issue's pod, and the issue's decline of the pod stands, after a read found work that origin lacks or could not be made; the sweep opens no update round over the pod until a live claim of the issue starts a turn, a claim's process is started again, the claims record another pod, or, for a read that could not be made, the retry time passes`, with the decline's reason, its last read and, for a read that could not be made, `retryAt`, an hour after that read (`logStoppedPodKept`, `internal/daemon/podupdate.go`).
A decline that told the controller nothing, such as a launch's silent keep below, holds the round back only while no claim of the issue waits for that round.
While one waits, the sweep opens the round over drift that breaks the pod all the same, so that the round's keep tells the controller, and the controller's decline that this keep writes holds the next sweeps back (`reconcileIssuePodUpdate`, `internal/daemon/podupdate.go`).
The controller's `replace_pod` still opens a round over such a pod where no hold keeps it, and that round's own read decides.
A launch that keeps the pod rather than replace or relabel it touches nothing of the pod and answers `AwaitingPodRound` naming the pod, so its claim waits for the pod's update round.
It logs `sandbox runtime: a project's pause stopped a role in this pod, and the read of every head of its disk found work that origin lacks or could not be made; the launch keeps the pod and waits for its update round`.
For a stop it finds only after its ordinary read, it logs `sandbox runtime: a project's pause stopped a role in this pod during the launch's read, after its first reading of the stops found none; no read of every head of the pod's disk was made, so the launch keeps the pod and waits for its update round`.
After a clean read it logs `sandbox runtime: a project's pause stopped a role in this pod, and the read of every head of its disk found nothing that origin lacks; the launch goes on with its act`, and goes on.
The daemon records a launch's keep over a read of every head as the issue's decline of the pod, as it records the round's keep, and tells nobody (`recordPauseStopKept`, `internal/daemon/podkeep.go`).
A read that found no reader is recorded as the decline of a pod no reader can read instead, under `workspace_no_reader`, so no timer reads the pod again, and its two notices go out once for the pod ([A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read)).
While that decline stands, the daemon answers the launch's next reading of the stops with a keep and no read (`pauseStopCovers`), so a claim that waits for the pod's update round, whose launch is tried again every minute, has the disk read and the keep logged once for each wait, until a live claim of the issue ends a turn that started after the decline's moment, a claim's process is started again, the issue has another pod, or, for a read that could not be made, an hour has passed.
The decline's moment is the start of the read, or just before the start of every turn that ran during the read, one still running or one that ended before the keep was recorded, since such a turn can change the disk after the read (`keptMoment`).
A turn that still runs ends no decline for a launch, so the launch reads the disk again once that turn has ended, and not at each try while the turn runs (`launchDeclineView`, `internal/daemon/podkeep.go`).
The sweep and the release of a pod no claim owns read the same decline as ended as soon as such a turn starts.
A try that the daemon keeps so, or keeps for a sibling in a decision, makes no read of every head of the pod's disk: it makes no read after the daemon's answer, and none at all where that answer comes at the launch's first reading of the stops.
It logs only `sandbox runtime: the daemon keeps this pod for a stop of a project's pause without a read of every head of its disk; the launch keeps the pod and waits for its update round`, at Debug, with the daemon's `reason`.
Each of these lines names the pod's `uid` and the `act` the launch would make.
The release of a pod no claim owns keeps the pod as a decline under `unowned_unpushed_work`, `unowned_workspace_unread` or `unowned_workspace_no_reader`.
That decline tells nobody, except one over a read that found no reader, which tells the architect and the controller once for the pod ([A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read)).
It logs `outbox: the release of an issue's pod is declined, and the pod stays with its workspace`, with the hold and its reason, and a decline over a read that found no reader logs that no path of the pod can read its workspace.
That decline holds the pod until a live claim of the issue starts a turn, a claim's process is started again, the runtime holds another pod, or, for a read that could not be made, an hour has passed (`pods.IdleDecline.Stands`), and its next read is again of every head.
A read that found no reader is not read again on a timer, and no confirmation ends its decline while the stop covers the pod.

Such a kept pod stays on the image and the settings it was built with, under a drift that breaks it too, and holds its reservation.
A launch that waits for its update round waits as long, a reviewer's launch below the contract floor among them, since a reviewer starts in no pod below the floor (`internal/runtime/sandbox/relaunch.go`).
The pod can go once a read of every head finds nothing on its disk that origin's branches and tags do not reach, as the pod's own clone records them: its remote bookmarks and tags of `origin` (`workspace.ReadAllWork`, `internal/workspace/work.go`); otherwise only an act outside this rule takes it.
That read leaves out the issue's merged heads and their ancestors too, as the release of a pod no claim owns reads it: the daemon sends each read of every head the merged heads the issue's record names, and a launch sends them from its spec (`runtime.SpawnSpec.MergedHeads`), so a disk whose working copy stands on the issue's squash-merged head reads clean and the pod goes ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
A pod made below the contract entry `20261206024004_workspace-merged-heads` is the exception: its launcher makes the read of every head but ignores the merged heads it is sent, so it counts a working copy on the squash-merged head as work, the round keeps the pod over that read (`roundKeeps`), its decline holds the next rounds back, and the pod stays until an act outside this rule takes it.
To keep work that the read finds, or the work on a disk the launcher cannot read, carry it out by hand ([Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod)).
That procedure runs only `tar` in the pod and pushes from a clone of your own, so it moves no ref of the pod's clone, and the daemon, which pushes and saves nothing itself, keeps the pod until such an act takes it.
That procedure carries the workspace's own work alone: the commits below the workspace's working copy, and its files.
It carries no jj side head, no stash entry, no local tag and no other commit that the read of every head counts.
The keep's line names the commits the read counted in `workspaceCommits`, the first of them, and how many there are in `workspaceCommitCount`.
A pod whose read counted commits outside that bundle loses them when it goes, so it stays until a person has carried those commits out too.

The lines of these acts name the read before them in the words of an update round's lines: what it found (`workspaceRead`: `found no work`, `found work` or `failed`), its scope (`workspaceReadScope`: `allHeads` for the read of every head, `ordinary` for the read of the work under working copies and bookmarks) and the UID of the pod it read (`workspaceReadPod`).
`runtime.ReadAttrs` in `internal/runtime/runtime.go` writes them, for `workspaceRead.attrs` in `internal/daemon/podupdate.go` and `launchRead.attrs` in `internal/runtime/sandbox/relaunch.go`.
A round's replacement keeps the scope in its record (`heldRead.AllHeads`, `internal/daemon/podreplace.go`), so its finish after a daemon restart names it too, and a record written before this release reads as the ordinary read.
A release's teardown keeps the scope on its row (`record.IssueRelease.ReadScope`), and its line names the pod the read was made over: the pod the pass read the runtime holding, whoever made the read, and none where the runtime could not name it.
A release whose check found no reader and went on by a person's confirmation names `workspaceRead` `failed`, with `workspaceReadError` and `workspaceReadConfirmed` `true`, and logs `outbox: released the idle pod of an issue that no path could read, on a person's confirmation that its workspace could go; its roles resume in the same sessions at the next wake`, never that the read found nothing ([A pod no reader can read](a-pod-no-reader-can-read.md#a-pod-no-reader-can-read)).
Where no check read the disk, the line names `workspaceRead` `none`, and a teardown row that the release before wrote names the scope `ordinary` for an idle release and `unrecorded` for a release of a pod no claim owns that read the disk (`teardownRead`, `internal/daemon/outbox.go`).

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
