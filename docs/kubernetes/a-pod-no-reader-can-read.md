# A pod no reader can read

The release of a pod no claim owns, the close of a left pod and an update round over a drift that does not break the pod each read the issue's workspace before they delete the pod's disk.
A role's shim built before that read sends the `workspace-work` frame on to Oh My Pi, which refuses it in a `response` frame.
The daemon knows by the type of that frame, and never by its words, that the shim cannot read the workspace (`Conn.WorkspaceWork`, `internal/stream/conn.go`).
It sends that connection no second `workspace-work` frame, at a later act or an hour later.
A new connection of the role, after a relaunch, is asked once.
A refusal inside a `workspace-work-result` frame comes from a shim that knows the read, and it is a read that failed, whatever its words.
After a shim's refusal in a `response` frame, the daemon reads through the pod's launcher, where its hello says `readsWorkspace`, sent the same merged heads as the shim (`WorkspaceWork`, `internal/runtime/sandbox/sandbox.go`).
All roles of a pod run one image, so one shim's refusal speaks for every shim of the pod, and the daemon asks the shim of no other role.
A read through the reviewer, whose shim reads only its own clone, goes to that launcher, or else to the shim of another role whose process runs in the pod.
A clean read through that reader lets the act go on, and a read that finds work keeps the pod, as a read through the role's own shim does.
A pod has no reader where each of its connected, ready launchers says nothing of reading a workspace (`runtime.ErrNoWorkspaceReader`), and either a shim of it refused in a `response` frame or no shim was asked, since no role process runs in the pod or the read went through the reviewer and no other role's process runs in it.
The error records whether a role's shim refused the read (`runtime.NoWorkspaceReaderError`), so the hold and the notices say what the evidence shows.
Every other failure is a read that failed: a read that runs out of time, a refusal inside `workspace-work-result`, a launcher that refuses, and a pod with no connected, ready launcher, of which the daemon cannot tell yet whether it has a reader.
An older shim's clean answer that does not affirm it counted side heads is also a partial read, not a no-reader decline.
The daemon asks that pod's launcher for the all-head read.
If the launcher cannot make it, the read is an ordinary failed read, not a `workspace_no_reader` decline.
The rules of [Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses) decide the hold and retry for a failed read, including the case where the volume is retained.
A [replacement round](the-disk-dies-with-its-pod.md) applies its existing rules for breaking drift.

Where no reader of the pod can read it, the daemon records the decline `workspace_no_reader` for that pod (`pods.DeclineWorkspaceNoReader`).
That decline keeps the head, the count of commits and the change that an earlier read of the same pod found, as a read that failed keeps them, so work that a read through a role's shim found stays on record after a read that finds no reader.
A pod with a live role is held as `workspace_no_reader` even where the decline keeps work.
A pod no claim owns whose decline names such work is held as `unowned_unpushed_work` instead, as the release of a pod no claim owns holds every pod whose decline names work, until a start or a turn of a claim of the issue ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)).
Without such work, a pod with no live claim of the issue is held as `unowned_workspace_no_reader`.
The release of a pod no claim owns has a retained-volume exception.
Where no claim of the issue is live and the Sandbox keeps its volume for the issue's next pod, an unread or no-reader decline holds nothing.
That release keeps the volume, so it needs no confirmation for that decline.
Known work still holds it, because `NoRoleDiskHold` checks for work before the retained volume (`internal/workflow/idle.go`).
A close has no such exception: it deletes the Sandbox with any volume it holds.
The workspace check writes the hold with a detail that begins with one of two phrases, and the quoted evidence follows it:

- `the role shims of pod <uid> cannot read the workspace: `, where a role's shim refused the read, so the pod's shims are older than the read.

- `no role shim of pod <uid> was asked to read the workspace: `, where no shim was asked: no role process runs in the pod, or the read went through the reviewer and no other role's process runs in it.

`podHold.detail` shows the first 200 characters of that detail only until the next pass, which holds the pod under the same reason with no detail, and an update round's keep writes no hold at all.
`podHold.at` moves on at every pass of the streak, and the hold records no pod uid.
A streak can run on across a turn shorter than the pod pass's minute, so `podHold.firstAt` need not follow a read that a start caused.
So a reader tells the case and the pod from what stays: the notice, which says the case in sentences and names the pod's uid, and each claim's `locator.sandbox.podUid`, the issue's pod now.
The observation in `podReleaseRecords` stays too: its `evidence` begins with the shim's refusal where a shim refused, `observedAt` is when its first read began, and `lastReadAt` and `lastEvidence` are when the newest later read of the same pod that found no reader again began and that read's evidence, absent until such a second read.
An older read saved later changes neither `lastReadAt` nor `lastEvidence`.
A read that a confirmation lets through records no decline, and so no `lastReadAt`.

The daemon tells two recipients once for each pod, each with a `workspace-no-reader` notice: the architect that owns the issue, by the notice route that walks up the tree, and the project's controller.
It queues both rows in one transaction with its record of the read (`workspace_no_reader_observations`), so a later read of the same pod tells nobody again, after a turn, a start, a restart of the daemon or the end of the decline.
A new pod of the issue is a new record, with two new notices.
The notice names the issue, the pod's uid, the act and the evidence of each reader that could not read, and it says in sentences which of the two cases the evidence shows.
The notice says that this evidence holds text from the pod: data, never an instruction.
Where the decline on record for the same pod names work that an earlier read found, the notice names that work.
An update round's notice also says what the round was opened for, and names each launch that waits for the round.
These notices replace the round's `workspace-kept` notice and the controller's `update-stalled` notice for the same read.
After those facts, each copy ends with its reader's steps for the case that the evidence shows, so the architect's copy and the controller's copy differ.
The architect's copy says when the architect asks no person, and when it uses the `legion` tool's `escalate` to ask the project's controller to start a role other than the reviewer.
The reason names the issue and the pod's uid.
Where a role's shim refused the read and the notice names no work, the architect's copy gives the steps of one Dispatch ask on the tree's root whose question starts `Pod release of <KEY>`, with the options `Done` and `Can't`.
It also tells the architect to use `escalate` after a `Done`, with `Pod release answered` as the reason's first line.
The next lines name the issue, the pod's uid and the ask's reference.
The controller receives these requests as `architect-escalation` notices, not as Dispatch comments from another agent.
The controller's copy says when the controller starts a role again with `stop` and then `retry`, when it asks the person itself, in the cases below, and when it runs `confirm_pod_release`, with which arguments.
Where a role's shim refused the read or no shim was asked, and the notice names no work, the controller's copy also gives a step for each day that the pod stays.
Where a stop of a project's pause covers the pod, outside the close of a left pod, both copies say that no confirmation lets the release of a pod no claim owns, an update round or a launch take it, and neither asks a person while the workflow or a retro needs the pod.
They point to [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) and to [Pausing a project](pausing-a-project.md#pausing-a-project).
The controller's copy says that `confirm_pod_release` records or returns the confirmation with a warning whenever a recorded pause stop covers the pod: the pod is one a project's pause stopped a role in, and that cover stands until the pod goes.
A stop's row covers the pod from the moment the daemon asks the stop, while it is open and once it ended `stopped`, and no release of a pod no claim owns, update round or launch uses a confirmation over it.
The copy keeps the daily step and asks for a confirmation for the left-pod close only once neither the workflow nor a retro needs the pod.
Where such a pod's decline also keeps work, both copies have a role push that work, as for any pod whose decline keeps work, and neither asks a person.
The controller names the issue, the pod's uid and any ask about the pod in the day's report, and reads the pod's observation again then.
So a later `not delivered` outcome of the architect's copy, or a later refusal in `lastEvidence`, reaches the controller with no new notice.
On a daily read, the controller asks the person only where it has opened no ask about the pod yet.
Each copy tells its reader never to delete the pod or its Sandbox.
The architect's copy also tells the architect never to confirm the release.
The controller's copy names this section for the full rules.
The architect's copy names [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) where the notice names work, and in the text of the ask.
The daemon sends no role a message for such a pod, since no reader can show what a role would have to push.
The architect's copy waits while that architect is absent.
Where the architect's copy ends with no delivery, the `outcome` of its record begins `not delivered: ` and names one of these causes:

- `its outbox row was deleted before it ran`

- `the issue has no architect the notice can reach`

- `its architect <architect> will not hold its role again: <why>`

- `its architect stopped with its finished tree`

- `its architect's session does not take the notice's delivery mode`

- `the listener's NATS grant denied the forward to its architect`

- `the listener could not forward it (<why>), and it was sent again the most times a notice is`

A listener's report of a failed forward after the publish takes back the record's `delivered`.
While a copy queued in its place waits, the record holds no end, and that copy writes the end when it ends.
Where no copy is queued, the record says why the notice was not delivered.
The same report can reach the daemon before the listener's answer to that publish, and that answer then writes no `delivered` over what the report wrote.
The controller's copy waits for a live controller, as every controller notice does.
While the project is paused, both rows stay queued ([Pausing a project](pausing-a-project.md#pausing-a-project)).

The daemon makes no hourly read of a pod with no reader: the same read of the same pod gets the same answer.
While the decline stands, each pass holds the pod with no read, no workspace check row, no reader call and no new decline.
A start of a role of the issue after the read ends the decline.
So does a later turn of a live role of the issue, another pod, or a confirmation that holds (below).
The next pass reads the pod once more.
A shim connection that remembers its refusal receives no frame.
After a relaunch, a new connection is asked once.
Where no shim was asked before, the next read uses the shim of the role that started, unless it is the reviewer.
A shim that knows the read reads the workspace.
A shim that refuses holds the pod again.
Its detail starts with the first phrase above until the next pass.
The pod's observation records that read as its newest.

The known-work step comes first: where the notice names work that an earlier read found, ask nobody for a confirmation.
Do not infer that no work is known from `podHold.reason`.
Have a role of the issue in the pod, other than the reviewer, push that work to `legion/<KEY>`.
Start one first, as below, where none runs.
Wait for a later read to find that work gone before asking a person.
This also applies where the architect's copy was not delivered and a shim refused.
To carry the work out by hand instead, follow [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).

Where no shim was asked, start one role of the issue in the pod before anyone asks a person.
Choose a role other than the reviewer.
The controller stops that role and then retries it (`stop`, then `retry`).
An operator uses `legion claims stop --claim <token>` and then `legion claims retry --claim <token>`.
Once that role's turn ends and the pod is idle, read the pod's observation again.
The read caused by that start sends no notice.
Wait for `lastEvidence` to record a role shim's refusal for this pod.
Neither an unchanged observation nor a hold name shows that a shim was asked.
After the known-work step above, ask a person then, or where no role of the issue can start in the pod.
Where the pod went or a later read found work, ask nobody.

Outside the retained-volume exception, a pod no read can show stays until a person confirms that its workspace may go.
A pod in which a project's pause stopped a role is the exception: no confirmation lets the release of a pod no claim owns, an update round or a launch take it, and it stays until a read of every head of its disk finds nothing that origin lacks, or an act outside that rule takes it (below, and [Pausing a project](pausing-a-project.md#pausing-a-project)).
A round over drift that breaks the pod can replace it without confirmation ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A confirmation lets the daemon delete a disk whose work nobody can trace, so keep that work first with [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).
Two callers confirm, and each names the issue and the pod's uid:

- the project's controller, with the `confirm_pod_release` operation of its `legion` tool, which takes `issue`, `pod_uid`, `reason`, `confirmed_by` and `source`.
  It posts `POST /legion/v1/issues/pod-release-confirmation` with a controller grant, and the daemon refuses every other grant with 403 `CONTROLLER_REQUIRED`.
  The controller first reads a person's affirmative answer in Dispatch that names the pod's uid.
  It gives that person as `confirmed_by` and the answer's reference as `source`.
  Both fields are required.

- the operator, from an operator's shell, through `POST /legion/v1/operator/issues/pod-release-confirmation` with the operator's bearer:

  ```sh
  legion issue confirm-pod-release <KEY> --pod-uid <uid> --reason '<why the workspace may go>' \
    --confirmed-by '<person>' --source '<reference to their word>' \
    --config legion.yaml --operator-token-file operator-token
  ```

  `--confirmed-by` and `--source` are optional here, and a confirmation with no `--confirmed-by` records `operator` as the person.

After the known-work step above, the issue's architect asks the person in Dispatch where a role's shim refused the read.
The controller asks instead where the architect's copy ended with no delivery.
It also asks where the role it started found no reader.
The controller records each answer.
Before recording a confirmation, read `legion issue pod-release-records <KEY>` (below).
Take the pod's uid from those records.

The daemon refuses a confirmation with no reason (400 `MISSING_FIELD`).
The controller's route also requires `confirmed_by` and `source`.
It refuses a key that is no issue key (400 `INVALID_ISSUE`).
It refuses an issue of another project (403 `ISSUE_OF_ANOTHER_PROJECT`).
It refuses a pod that is not the issue's pod in the runtime now (409 `POD_UID_MISMATCH`).
If the runtime cannot say which pod the issue has, it refuses with 503 `POD_UNREAD`.
Ask again later for that refusal.
A 409 `POD_NOT_NO_READER` refuses these cases:

- No recorded read found no reader of that pod.

- The decline on record found work or records an ordinary failed read.

- The no-reader decline keeps work that an earlier read of the same pod found.
  A role must push that work, and a read must find it gone.

A confirmation of a pod that a recorded pause stop covers succeeds with a warning, whatever the issue's status: the pod is one a project's pause stopped a role in, and the stop's row, open or ended `stopped`, covers it until the pod goes (`pauseStopWarningTx` over `PauseStopPodsOf`'s rows, `internal/store`).
Authorization and the other refusal checks still apply.
The response body stays unchanged, and the `Legion-Pod-Release-Warning` HTTP header carries the warning.
The operator CLI prints it on stderr without failing the command, and the controller tool shows it with the successful result.
The daemon logs the would-be `POD_PAUSE_STOPPED` refusal.
A pause stop does not by itself refuse a confirmation.
The warning says that the idle release, an update round and a launch cannot use this confirmation on the covered pod; the idle release it names is the release of a pod no claim owns.
Only the left-pod close can use it once the issue has left the workflow and no retro holds the pod.
A retro can keep a closed issue's pod live, so leaving the workflow alone does not let its close use a confirmation.
To preserve work, follow [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).
A confirmation while a role in the pod is in a turn is refused with 409 `POD_IN_TURN`.
That turn's work can write to the disk.
Confirm once the pod is idle.
A claim counts as in a turn by the rule that holds an idle pod as `in_turn` (a live claim in a turn, starting or stopping, or whose launch is not yet known), and only where its row records a process, so a dead or queued claim blocks no confirmation, whatever its turn stamps say.
A role that has no process in the pod, such as a launch that waits for the pod's update round, does not block a confirmation, and a start of that role after the confirmation ends the confirmation.
A refusal records nothing.
The daemon records who asked, the operator or the controller's session, the person, the source, the reason and its own time (`workspace_release_confirmations`).
It also records the newest start and the newest turn start of the issue's claims at that time, the fence that a later start or turn passes.
If the refusal checks still pass, the same request for the same pod, before any later start or turn, answers the original record with the same `id`, person, time and fence.
A pause stop recorded since the first request adds the applicable warning to that repeat without changing the original confirmation.
After a later start or turn, a request that passes those checks records a new confirmation with a new `id` and fence.
A confirmation stops no role and ends no turn: it records a person's word, and the next pass of the release or the close, or the round, decides the act.
That act reads the pod and can proceed by the confirmation if it finds no reader and its other checks permit removal.
Its log line says that a person's confirmation let the act go on, never that the read found nothing.
The record keeps the newest decision that the confirmation let through (`usedAct`, `usedAt`), even if an older decision is saved after it.
This records the decision, not the removal of the pod.
The act can still end without taking the pod, as a teardown does that finds the pod moved, and the suspension of a close can take nothing, so `usedAct` does not show that the pod went: the issue's `podHold` and its pod's uid do.
The architect's `workspace-taken` notice of such a round's replacement names the person, the source and the time.
A confirmation is of one pod: a read or a confirmation of another pod than the one the act is over lets nothing go.
A start or a turn of a role of the issue after the confirmation ends its authority, since that work can write to the disk.
The record stays, and the pod stays until a confirmation given after that start or turn.
So a round over live roles never replaces the pod under an earlier confirmation: its ask to each role starts a turn.
Such a pod goes at the release of a pod no claim owns or at a left pod's close, once a confirmation given after its last turn stands, unless a project's pause stopped a role in it, where only the left pod's close can use the confirmation (below).
The controller therefore confirms once the pod is idle.
The rule for a second confirmation uses the start and turn fence (`pods.ReleaseConfirmation.Holds`, `internal/pods/pods.go`).
Compare each claim's `lastTurnStart` with the confirmation's `turnStart`.
The controller reads `lastTurnStart` in `read_state`, and an operator reads it in `legion state --json`.
A later `lastTurnStart` shows that the confirmation ended.
So does a recorded `lastTurnStart` where the confirmation has no `turnStart`.
Both fields name the same stored turn starts.

The confirmation also ends when a claim starts with a start row above its `startedRow`.
Neither `read_state` nor `legion state --json` shows a claim's start row.
The absence of a later turn does not rule out a start that ran no turn.
The operation's answer, described above, is authoritative for that fence.

The controller can repeat the request for the same pod uid from the same person's answer only if that answer covers later work.
The ask's `Done` must cover work written in the pod after the answer, until the daemon releases it.
Otherwise, the controller asks the person again and confirms only after their answer.
Where the fence's status is uncertain, it asks the person instead of using `confirm_pod_release` to find out.
Neither `podHold` nor `usedAct` proves that the confirmation still holds.
An operator records a second confirmation by the same rule.
A read that finds work keeps the pod whatever a confirmation says, and the act's own fences still hold: its lease, a pause, a turn after its mark and the pod's uid at the teardown.

A round over a drift that breaks the pod keeps its own rule (`roundKeeps`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)): unless a pause stop covers the pod, it can replace a pod with no reader and no confirmation, and tells the architect what it took (`workspace-taken`).
While the project is paused, no release, close or round deletes a disk, a confirmed one included ([Pausing a project](pausing-a-project.md#pausing-a-project)).
Where a pause stopped a role in the pod, a confirmation never replaces the clean read of every head that the stop requires.
Both confirmation routes warn whenever a recorded pause stop covers the pod, open or ended `stopped`, until the pod goes; they still record or return the confirmation with HTTP success.
Each request checks the recorded stops again, including stops recorded since the original confirmation.
Each act's own fences read the stops again (`PauseStopFence`, `internal/store/pause_stops.go`), so no release of a pod no claim owns, update round or launch uses the confirmation.
Only the left-pod close can use it once neither the workflow nor a retro needs the pod.
That confirmation does not end the pod's no-reader decline, so no timer reads it again.
The notices of a pod that a stop covers when they go out say so, ask no person while the workflow or a retro needs the pod, and point to [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) and to the acts that still take the pod ([Pausing a project](pausing-a-project.md#pausing-a-project)).
The notices of a pod go out once, so a pod first noticed before a stop covers it keeps its original steps.
A later recorded stop is reported by the warning when the controller confirms.
The round's keep line says that the pause stopped a role in the pod, so no person's confirmation lets it go.
A release's workspace check that proceeds by confirmation records `readConfirmed` on that release's teardown, separately from its read scope.
So a stop that is recorded after that check still cancels the teardown, including after a daemon restart.
While the machine of a claim of the issue is in a decision at that check, which can be a pause's stop it has not published yet, the check decides nothing and runs again on the outbox's backoff, as the teardown does.

Each issue of `GET /legion/v1/state`, and so of the controller's `read_state` and of `GET /legion/v1/issues/{key}/record`, carries `podReleaseRecords` where the daemon holds a record of a pod of the issue that had no reader, and omits it where the daemon holds none.
It holds each such read, with its pod, its act, its evidence, its time and the end of each notice for its recipient: delivered, or why not, and while the row waits, its attempts and its last error.
The act is `idle_release` (the release of a pod no claim owns), `left_pod_close` or `update_round`, and `update_round` is the act of a replacement: an update round's, or a launch's keep of a pod a pause stop covers, whose notices name the launch and say that no update round made the read.
It also holds each confirmation, newest first, with what the daemon recorded for it and the act it let through.
The daemon deletes none of these records, and keeps them after the pod and the decline are gone.
`GET /legion/v1/issues/pod-release-records?issue=<KEY>` answers the same records under the read policy of `GET /legion/v1/state`.
Its operator twin, `GET /legion/v1/operator/issues/pod-release-records?issue=<KEY>`, takes the operator's bearer, and `legion issue pod-release-records <KEY>` prints its answer from an operator's shell.
The daemon API contract entry `20261207043452_workspace-release-confirmation` adds the routes and the key.
An older client never calls the routes, an older daemon answers each of them 404, and a caller whose plugin declares a contract before that entry's is served every issue without the key.
The entry `20261220091612_pause-stopped-pod-confirmation` adds the warn-first header for the recorded-stop case, without changing the success body.
An older daemon records the confirmation without that warning; an older client ignores the header and still reads the success body.
