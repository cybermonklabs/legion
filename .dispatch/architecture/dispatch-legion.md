---
title: Legion daemon state
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-graph, dispatch-lib, dispatch-platform]
paths: [packages/envoy/internal/dispatch/legion, packages/envoy/internal/dispatch/legionfacts, packages/envoy/steprecord]
---

`issue.go` holds the one per-issue rule of what the Legion intake recorded, which the board (`api/legion_board.go`) and one issue's read (`GET /api/v2/issues/{key}`'s `legion` member, which `include=legion` asks for, and the deprecated `GET /api/v1/issues/{key}/legion`, both `api/legion_issue.go`) share, so a card and the issue's answer agree on the phase, the roles in a turn and the slot.
`IssueState` takes an issue's newest observations one by one (`Observe`): its phase and when Dispatch stored it, its slot, what it waits on as the daemon's own bytes, and the claim of each role with its state.
`Working` answers the roles in a turn, which a card shows, and `Roles` every claim, the roles `legionclaim.Roles` names first and then any other by name.
`AdmissionOf` decodes the stored `admission` block, which the board and `ReadIssue` both read through it, and `Admission`'s `Place`, `Blockers` and `BlockersOf` answer where the daemon's waiting line puts an issue and which issues hold it.
`ReadIssue` reads one issue's state in one statement over `legion_current`: the issue's rows and the project's `admission` row, with `ReadCurrent`'s `null` rule, and no row of any other issue.
It also answers whether Dispatch saw the issue's phase start (`PhaseStartSeen`): whether `legion_observations` holds an older `phase` row of the issue whose value is not the newest one's, read through the index `legion_observations_point`.
`GetSettings` takes a `RowQueryer`, so the issue's read takes the setting, `ReadIssue` and the rest in one transaction, and its `configured` and its state answer one moment.
The announcement on `dispatch_legion_state` moves an open `/ws/live` `legion_issue` view of each of the project's issues too, beside the project's `legion` view.

The rules a Legion card carries beside the facts the daemon reports live here too, so the board route and the per-issue facts (`internal/dispatch/legionfacts`, which stores one `issue_facts` row per issue Legion worked) read one statement of each: the column table (`board_rules.go`), the slot-use rule (`SlotUse`), the waiting rule (`CardWaiting`) and the daemon's waiting line (`waiting_line.go`, `WaitingLine`). The facts consumer runs under its own lease, `legion-facts`, and its writes record their changes in the change log's outbox (`delivery_changes_pending`), which `delivery.DrainPending` moves into `delivery_changes`. It reads `legion_observations` by id, and the intake writes two projects' observations at once, so every insert this build makes into that table takes the observations' lock (`ObservationsLockKey`, `store.go`) before it draws its ids and holds it to its commit: among this build's writers the ids are commit order, and a reader never passes a row that commits later below it. The previous release's intake takes no such lock, so during a roll one of its inserts can commit below an id the facts consumer's cursor has passed; once no live process serves another stamped build, the running build reads each project whole once, which gives that issue its observation.

`Admission.Rank` keeps the daemon's delivery rank in both a whole read and an admission state event through `admissionValue`. An older daemon that omits `rank` leaves it absent. `GET /api/v2/legion/admission-blocks` reads each configured project and its current admission block through `ListAdmissionBlocks`, with the observation's timestamp. The read does not contact the daemons and refuses project-scoped credentials.
