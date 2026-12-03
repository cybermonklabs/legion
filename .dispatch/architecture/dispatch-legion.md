---
title: Legion daemon state
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-issues, dispatch-graph, dispatch-lib, dispatch-platform]
paths: [packages/envoy/internal/dispatch/legion, packages/envoy/internal/dispatch/legionfacts, packages/envoy/steprecord, packages/envoy/dispatchwire/legion, packages/envoy/dispatchwire/events/legion.go]
---
The Legion module records daemon state and facts for Dispatch's board and metrics, and holds the `legionfacts` package and the `steprecord` facade shared with the daemon.
Its layer in the module order is `L3`.

The Legion board and delivery metrics read Dispatch's tables rather than a daemon.
A project's daemon is one `legion_settings` row (`store.go`), which `GET`, `PUT` and `DELETE /api/v2/projects/{key}/legion/daemon` and the deprecated `/api/v1/projects/{key}/legion/daemon` read and write (`api/settings_legion.go`).
These routes and `GET /api/v2/projects/{key}/legion/board` keep their v1 shapes (`OfINFRA979`, `api/routes_versions.go`).
The daemon publishes each change as a state event on `notifications.legion.<token>.state`: one message for each committed transaction, or consecutive messages split between events when the events exceed 900 KB (`stateMessageBound`, `packages/daemon/internal/daemon/outbox.go`), in the daemon's own sequence (`legionStateMessage`, `packages/contracts`).
Each message names the store its sequence is counted in (`stateId`, served at `daemon.stateId`), and each message of a split transaction but the last carries `more: true`; `state_message.go` decodes the messages.
`cmd/dispatch` starts the intake (`Intake`, `intake.go`) when it has NATS, and one process at a time applies messages from the held durable `legion-state-events` (`bus.DispatchLegionStateDurable`, `delivery.NewHeldDurable`).
Each project's runner handles its messages one at a time, so a message arriving during a whole read waits and is judged against the cursor the read leaves.
A project keeps at most 16 messages waiting (`stateMaxWaiting`); a message beyond that limit runs beside the runner and makes no read (`crowded.go`, `judgeCrowded`).
`apply.go` keeps each message with `more` in `legion_event_parts` and applies nothing until the transaction arrives whole.
It writes the changed values to `legion_observations`, one `legion_reads` row of kind `events` at the daemon's commit time, and the cursor in `legion_event_cursors` (run, newest applied boot's schema version and last applied sequence), in one transaction.
The intake applies only messages from the cursor's store, and only a good whole read gives the cursor a store.
It reads the daemon's `GET /legion/v1/state?view=observed` whole (`Intake.readWhole`, `whole_read.go`, `client.go`) only for the reasons `ReadReason` names, never on a recurring timer, without a credential and with `RequestTimeout` of 60 s and `ResponseLimit` of 64 MiB.
The view returns only the members `state.go` decodes, and a daemon of an earlier build ignores the query and returns its whole state, which the decode reads the same way.
`cursor.readFor` decides every whole read; `cursor.go` holds the cursor it decides on, the cursor a read leaves (`cursor.afterRead`), and the cursor a change of settings resets it to (`resetCursor`, `cursor.reset`).
The Dispatch README ("The Legion state intake") describes the stores the intake drops, the message that holds an owed read, its bounds and the intake's logs.
The intake takes no starting point while an earlier Dispatch build that still reads each daemon whole once a minute is in the fleet (`processes.EarlierLegionIntake`, a `server_processes` row at `legion_state_intake` 0 whose last heartbeat was within 10 minutes).
A whole read runs on the project's own runner and never interleaves with a message that the project applies.
The read records its result and reason in `legion_reads` (kind `read`) and writes every changed value and a `null` for each field a good read no longer carries to `legion_observations`, at the read's time or 1 µs after the project's newest row when that is later.
`state.go` defines the observed fields; the decoder ignores new fields from a later daemon.
A trigger keeps the newest row of each field in `legion_current` in the same transaction, so writes and `ReadCurrent` read it rather than the history.
`ReadCurrent` answers the board's cards and the set of issues the daemon reported in one statement.
Both event and whole-read writes notify `dispatch_legion_state` (`StateChannel`) at commit, which an open `/ws/live` `legion` view hears.
After a batch, at most once an hour per process, the intake prunes reads older than a week, keeping each project's newest.
A read that is unanswered, carries another project's state, or exceeds the cap (`readBounded`, `client.go`) keeps the last good observations.
It records observations but leaves a read owed where the settings have no `dispatch_url` (checked first, so a daemon that runs no workflow is recorded with that reason), the state has no `daemon.stateSeq` or `daemon.stateId`, or its `stateSeq` is 0.
The board's header names the failed read while it remains owed, including after further batches apply.
`tree.go` places an issue in a tree (`TreeRoot`, `IsLegionIssue`) and `session_title.go` reads the Legion session's title for the board and `legion/metrics`.
The board reads phase work only for the issues its walk visits (`PhaseWorkOf`) and metrics reads it for every project (`PhaseWorkKeys`).
`legion/metrics` computes the four Legion delivery metrics from the records (`Read`, `Compute`); no route serves them.
The current code uses the platform's pool, tables and process registry, the delivery module's held durable and reads, the listener's bus client, the generated state subject from `contracts`, the actor type from `dispatch-model`, and the App client from `dispatch-github` for merge times.

`issue.go` holds the one per-issue rule of what the Legion intake recorded, which the board (`api/legion_board.go`) and one issue's read (`GET /api/v2/issues/{key}`'s `legion` member, which `include=legion` asks for, and the deprecated `GET /api/v1/issues/{key}/legion`, both `api/legion_issue.go`) share, so a card and the issue's answer agree on the phase, the roles in a turn and the slot.
`IssueState` takes an issue's newest observations one by one (`Observe`): its phase and when Dispatch stored it, its slot, what it waits on as the daemon's own bytes, and the claim of each role with its state.
`Working` answers the roles in a turn, which a card shows, and `Roles` every claim, the roles `legionclaim.Roles` names first and then any other by name.
`AdmissionOf` decodes the stored `admission` block, which the board and `ReadIssue` both read through it, and `Admission`'s `Place`, `Blockers` and `BlockersOf` answer where the daemon's waiting line puts an issue and which issues hold it.
`ReadIssue` reads one issue's state in one statement over `legion_current`: the issue's rows and the project's `admission` row, with `ReadCurrent`'s `null` rule, and no row of any other issue.
It also answers whether Dispatch saw the issue's phase start (`PhaseStartSeen`): whether `legion_observations` holds an older `phase` row of the issue whose value is not the newest one's, read through the index `legion_observations_point`.
`GetSettings` takes a `RowQueryer`, so the issue's read takes the setting, `ReadIssue` and the rest in one transaction, and its `configured` and its state answer one moment.
The announcement on `dispatch_legion_state` moves an open `/ws/live` `legion_issue` view of each of the project's issues too, beside the project's `legion` view.

The rules a Legion card carries beside the facts the daemon reports live here too, so the board route and the per-issue facts (`internal/dispatch/legionfacts`, which stores one `issue_facts` row per issue Legion worked) read one statement of each: the column table (`board_rules.go`), the slot-use rule (`SlotUse`), the waiting rule (`CardWaiting`) and the daemon's waiting line (`waiting_line.go`, `WaitingLine`). The facts consumer runs under its own lease, `legion-facts`, and its writes record their changes in the change log's outbox (`delivery_changes_pending`), which `delivery.DrainPending` moves into `delivery_changes`. It reads `legion_observations` by id, and the intake writes two projects' observations at once, so every insert this build makes into that table takes the observations' lock (`ObservationsLockKey`, `store.go`) before it draws its ids and holds it to its commit: among this build's writers the ids are commit order, and a reader never passes a row that commits later below it. The previous release's intake takes no such lock, so during a roll one of its inserts can commit below an id the facts consumer's cursor has passed; once no live process serves another stamped build, the running build reads each project whole once, which gives that issue its observation.
