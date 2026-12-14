# The composed step's obligation table

The composed step (`internal/core/daemon`) holds the one table of obligations that every pure core opens, closes and withdraws through the effects `Open`, `Close` and `Moot` of `internal/core`.
Its generic part is the table: `StepTable` in `internal/core/daemon/table.go`.
This directory holds its exact Lean copy, the copy's theorems, their witnesses and their planted faults.
The routing of each core's events into the composed step is in that core's own files; the workflow core's is in "The workflow core's place" below.

## Files

- `Table.lean`: the copy of `table.go`, field for field and rule for rule: `Limits`, `Entry`, `Highest`, `Table`, `TableEvent`, `TableEffect`, `stepTable`.
- `TableWire.lean`: the byte encoding of those types (`Codec.Wire`, with each law proved) and their round-trip marks (`Codec.Mark`).
- `TableLink.lean`: the exports `cores_daemon_table_load`, `cores_daemon_table_step` and `cores_daemon_table_roundtrip`, which `internal/core/daemon/leancopy` links.
- `TableSpec.lean`: the statements, each over a step function of the table's shape, so the copy's proof and a planted fault's refutation state the same thing.
- `TableProofs.lean`: the proofs for `stepTable`, for every `Limits`, each checked to rest only on `propext`, `Classical.choice` and `Quot.sound`.
- `TableWitnesses.lean`: reachable sequences under the default limits, evaluated by `decide`.
- `Faults/`: one module per planted fault, each with a theorem `¬ <statement>` proved by a concrete sequence.

The Go side:

- `internal/core/daemon/lean_test.go`: `TestStepAgreesWithLean` compares the bytes of the whole next table and of every effect after each event, over 16 fixed seeds of 400 events with their own limits, from two starts: the empty table, and one whose outage item count and effect identities are at the edge of `int64`.
  A Go list that is empty and not nil counts as a difference, since the bytes cannot tell it from nil.
  It names the first event at which the two differ; its subtests are the Go planted faults, and each must first differ from the copy at the first event where it answers otherwise than `StepTable`.
  `FuzzStepAgreesWithLean` is the same comparison over seeds a fuzzer draws, for the deep run.
  `TestTableCodecRoundTrip` sends each type's values to the copy and back.
- `internal/core/daemon/generate_test.go`: the generator, and `TestFixedSeedsReachEveryInput`, which fails when the fixed sequences stop reaching an input of the table, the zero skip of the outage item count, or one of its effects.
- `internal/core/daemon/leancopy/lean_test.go`: `TestLean_<theorem>` for each theorem, witness and fault refutation.

## The episode rule

The table keeps each open obligation as an entry, and for each kind and subject the highest episode it opened (`Highest`).
An Open makes an entry only when its episode is above that Highest, and raises the Highest to it; an Open at or below it is a replay and changes nothing.
An entry leaves the table at once when it ends.
A Close, or a Moot by a withdrawing event, of an identity with no entry is late, and changes nothing, at or below its Highest; above it the table never opened the episode, and refuses it with `refuse_end`.
A Moot whose By is not one of the shared leaf's withdrawals (`core.Withdrawal`: `TaskStopped`, `EntrySuperseded`, `TaskWithdrawn`, `NoLongerWanted`, `Backlog`, `ProjectPause`, `RunEnd`, `NothingToTell`) changes nothing and is refused with `refuse_moot`, so its core hears that the table did not take it.
So the state holds the open obligations and one row per kind and subject, and an episode that ended is never opened again.

## The theorems

| Theorem | What it states | Planted faults that refute it |
| --- | --- | --- |
| `obligation_created` | A valid Open of an episode above its Highest makes one entry, created at the event's runner time, with the work point (its `until`, else the creation time plus its bound's work limit), the deadline (the work point plus P = s + 2n + 5r), the controller point (the deadline minus s/2 + n + 3r) and the outage point (the deadline minus r), raises its Highest to that episode, and asks the runner for a point event at each of the three points. An Open at or below its Highest changes nothing. An Open above it with no `until` and a bound no core names makes none and is answered `refuse_open`. No other event makes an entry. From the empty table, a run holds each identity at most once, and makes an entry of each identity at most once, also after the entry left. | `RepeatOpen`, `AcceptInvalidOpen`, `DropPointRequests` |
| `obligation_kept` | An entry stays with its identity, owner, creation time, points and deadline unless the event is a permitted end that names it (a Close of it, a Moot of it by a withdrawing event, or a carried notice of it once a notice went), and a permitted end removes it from the table. No event lowers a Highest. A Moot by no withdrawing event changes no entry and no Highest and is answered `refuse_moot`. A Close, or a withdrawing Moot, of an identity with no entry changes nothing at or below its Highest and is answered `refuse_end` above it. From the empty table, each entry's episode is at or below its Highest. A restart is an event, so it removes none. | `DropOnRestart`, `MoveDeadline`, `MootAnyBy`, `PruneUnended`, `AcceptCloseNeverOpened`, `KeepEnded`, `IgnoreBadMoot` |
| `outage_item_holds` | From the empty table, every entry in an outage item is in the item open now; an entry at its outage point is then in the open item; an item ends only when no entry of it is left. | `EndItemEarly` |
| `deadline_met` | When the runner applies an entry's outage point event within its allowance r of the point the step asked for, that event's runner time is by the deadline the entry was made with, and from it on the entry has left the table by a permitted end or is in an outage item. Its one assumption is that allowance. It bounds runner time, the table's only time: that the runner commits that step and its `outage_join` is accepted within r is the runner's contract, which `TestRunnerKeepsObligations` is to show. | `LateOutagePoint` |
| `owner_told_at_check` | The owner notice goes only at an owner check of an entry, after a point event of its work point at or after that point, and when no Close and no withdrawing Moot of it was applied before. That the opening core's step comes between the work point and the owner check is the composed step's: it gives the table the core's Close or Moot, then the owner check. | `TellAtWorkPoint`, `TellBeforeWorkPoint` |
| `effects_emitted` | The step that acts on an entry emits the effect of its act: at or after the work point, an entry whose work point had not come answers `work_point`, for the core that opened it; an owner check of an entry whose work point came and whose owner was not told answers `owner_notice` to its owner; at or after the controller point, an entry whose controller was not told answers `controller_notice`; at or after the outage point, an entry in no outage item answers `outage_join` with the item it joins, never 0. An entry whose notice a turn carried has left the table, so each act is of an open entry; the requests for the three points are `obligation_created`'s. | `DropWorkPoint`, `DropOwnerNotice`, `DropControllerNotice`, `DropOutageJoin` |

`outageWrap_reached`: from a table whose outage item count is the last `Int64`, the next item is the least `Int64`, which is not 0. The count wraps, as Go's `int64` does: the comparison reaches the wrap from a third start (`LastOutage` = `MaxInt64`), `nextOutage_ne_zero` proves for every table that an item number is never 0, and saturating would number two items alike.

The witnesses: `everyPoint_reached` reaches the work point, the owner check, the controller point, the outage point and the end of the outage item; `wakeAtWorkPoint_tells_no_one` is a declared wait its core closes at its work point; `endings_reached` ends one entry by a withdrawing Moot and one by a carried notice, beside a replayed Open, a refused Moot by no withdrawing event, a refused Open, a restart, a refused Close of an episode never opened and a late Close; `pastAllowance_breaks_deadline` lets the outage point event come later than r after its point, and at the deadline the entry has no outcome and no outage item.

The Go planted faults: a restart drops an entry; a work point moves the deadline of its entry; a Moot by no withdrawing event ends its entry; a Moot by no withdrawing event is ignored in silence; an Open of no work limit makes an entry; a Close of an episode never opened is ignored; the work point tells the owner before the step of its core; the outage item count wraps to 0; the outage item count stops at the last int64; the step answers no effects as an empty list that is not nil.

## Timers, retries, queues, caches and restarts

- Timers: each entry's work point, controller point and outage point (`Entry.WorkPoint`, `ControllerPoint`, `OutagePoint`), fixed with its deadline (`Entry.Deadline`) when the entry is made. The step asks the runner for each point by an `ask_point` effect, and acts on it at a `point` event at or after it.
- Retries: none in the table. The runner retries a refused commit, repeats an effect whose result it does not know, and applies each stored event once. The inputs are also safe to repeat here: a repeated Open is at or below its Highest and makes nothing, each point acts once (`WorkDue`, `ControllerTold`, `Outage`), the owner is told once (`OwnerTold`), and a repeated Close, Moot or carried notice of an entry that left is late. A refused Open makes no entry and raises no Highest, so the same Open again is answered `refuse_open` again, under a new effect identity; so is a refused Close or Moot.
- Queues: none. `Table.Entries` keeps the order the entries opened in, `Table.Highest` the order each kind and subject was first opened, and the effects the order the step emits them in, with identities minted from `Table.LastEffect`.
- Caches: none.
- Restarts: a `restart` event changes nothing, since no field lives only in memory.

## The workflow core's place

`internal/core/daemon/workflow.go` routes events between the workflow core (`internal/core/workflow`) and the table: `StepWorkflow` over `WorkflowState` (the table, and the state of each issue the runner loaded, sorted by `Issue`), `WorkflowEvent` and `WorkflowEffect`, each naming its `Part`.

- An event of the workflow core goes to `workflow.Step` of its issue; an issue the state does not hold changes nothing. Each `Open`, `Close` and `Moot` the core answers becomes the table's input in the same step, at the event's runner time and in the core's order; every other effect of the core is an effect of the step.
- The runner gives the table only point events, carried notices and restarts: only a core's effect opens, closes or withdraws an obligation, and only the route checks an owner.
- At the work point of an obligation the workflow core opened (kind `step` or `notice`, its subject the issue's key and `/`), the core of that issue gets `workflow.NewWorkPoint` first and its answer goes to the table; then the table gets the owner check. Every work point gets its owner check.
- Each effect keeps the identity its part minted, so an effect of the step is named by its part, its issue and that identity.

Its Lean files:

- `Workflow.lean`: the copy of `workflow.go`, over `Workflow.step` and `stepTable`.
- `WorkflowLink.lean`: the encoding of the routed step's types, and the exports `cores_daemon_workflow_load`, `cores_daemon_workflow_step`, `cores_daemon_workflow_step_fault_no_owner_check` and `cores_daemon_workflow_roundtrip`, which `internal/core/daemon/leancopy` links. It imports the table's link and the workflow core's link, so `Cores.Daemon.WorkflowLink:archive` is the one archive the daemon package's test binary links.
- `WorkflowProofs.lean`: the workflow core's instance of the table's theorems, their coverage witnesses, and `workflow_keeps_inv`.
- `Faults/WorkflowCompare.lean`: the planted comparison fault; `Faults/WorkflowStartBound.lean`, `Faults/WorkflowDropsOpen.lean`, `Faults/WorkflowMootPassed.lean`, `Faults/WorkflowNoOwnerCheck.lean` and `Faults/WorkflowSkipsOutage.lean`: the refutations. `WorkflowDropsOpen` and `WorkflowSkipsOutage` are the acceptance's `RouteDropsOpen` and `RouteSkipsOutage` (B5 and B6 of `infra-6532/accept-workflow`).

| Theorem | What it states | Planted faults that refute it |
| --- | --- | --- |
| `workflow_obligation_created` | The routed step never answers `refuse_open`; every Open the core answers reaches the table, whose Highest of its kind and subject is then at or above its episode; from a table with `Inv`, every entry a step makes was opened at that step's runner time, owed by the issue's owner, with its work point that time plus the deliver limit for a `step` and the notice limit for a `notice`; and, from a table with `Inv`, an Open the core answers above the Highest of its kind and subject, the only Open of them in its answer, makes that entry, unless a Close or Moot of the same answer ends it. | `WorkflowStartBound` (a step obligation under the start bound), `WorkflowDropsOpen` (one issue's new obligation dropped) |
| `workflow_obligation_kept` | From a table with `Inv`, an entry that a Close or Moot of the core names is gone after the step: it has no entry, and its episode is at or below its Highest, so no later Open makes it again. Any other entry stays with its fixed fields, unless the step is a carried notice of it. | `WorkflowMootPassed` |
| `workflow_owner_told_at_check` | At a point event of an entry's work point, at or after it, the owner is told in the same step, after the core's step; no other event tells an owner. | `WorkflowNoOwnerCheck`, over the comparison fault of `Faults/WorkflowCompare.lean` |
| `workflow_outage_item_holds` | The table's `outage_item_holds` for the routed step: from a table whose entries in an outage item are in the item open now, a routed step keeps that so; and at a point event of an entry's outage point, at or after it, the entry is after the step in the open outage item, with its fixed fields. | `WorkflowSkipsOutage` (outage point events ignored) |
| `workflow_notice_kept` | For an open `notice`, a routed step preserves its fixed fields unless it receives a matching `notice_carried` or the core emits a valid withdrawal of that identity. This workflow core emits neither Close nor Moot for a `notice`. | `WorkflowNoticePublish` (a notification output incorrectly closes open notices) |
| `workflow_notice_carried` | A matching `notice_carried` ends a held `notice` even when neither the owner nor the controller has received an escalation notice. | The coverage witness contrasts this event with a carried notice for another identity. |

`workflow_keeps_inv`: a routed step keeps `Inv`, so it holds for every table the routed step reaches from the empty one.
The coverage witnesses, over issue states of their own in `WorkflowProofs.lean`, reach each statement's case: a planner's pass and an auditor's fail that stops its task make their obligations, each the only Open of its kind and subject in its answer and above the empty table's Highest; a tester's fail withdraws the implementer's task it supersedes, and a delivery closes it; a work point tells the owner; the implementer's obligation joins the open outage item at its outage point.
The composed step has no `deadline_met` of its own: `workflow_outage_item_holds` states that the route gives the runner's outage point event to the table in the same step and the entry joins the open item, and the table's `deadline_met` bounds that event's time by the entry's deadline.
The routed step has no delivery core, publish-result event or listener-confirmation event. `notice_carried` is the table input intended for delivery's carried notice, but delivery's translation to this event is **unknown** here; the theorem is not an end-to-end proof of that translation. The `WorkflowNoticePublish` fault acts on a real workflow notice output (publication intent), not on an invented publish-result input.
The theorems rest on the workflow core's part of C5 (`Cores/Workflow/C5.lean`): each Open names its bound, each Moot one of the shared leaf's withdrawals (`Core.TaskStopped`, `Core.EntrySuperseded`), which the table's `withdrawing` holds, and a work point changes nothing.

With LEGION's workflow core, which answers a work point with nothing, the order of the core's step and the owner check cannot be observed, by the comparison or by a theorem over this core: a route that gives the owner check first answers the same.
The route keeps the order that a core which ends a wait at its work point needs.

The Go side:

- `internal/core/daemon/workflow_test.go`: `TestStepWorkflow`, each route on a hand-written state.
- `internal/core/daemon/workflow_lean_test.go`: `TestWorkflowStepAgreesWithLean` compares the bytes of the whole composed state and of every effect after each event, over two fixed cases (the planted faults' run, and a fail that stops its task and withdraws an earlier step's task) and 48 fixed seeds (`LEANCOPY_SEED`, `LEANCOPY_DURATION` and `LEANCOPY_FAILURES` as every core's comparison reads them), naming the first event and field that differ, and fails when the fixed cases and seeds stop reaching a route of `wfRules`. Each seed draws limits, up to three issues whose tasks stand where they climbed, some runs with the phase they were started in, some implementations held on a completion at another commit than the pull request's, with their owed tasks' obligations in the table, and events against the state Go leaves: reports of the steps' workers, pull request events (most at the held completion's commit, which move the task on), deliveries, point events at and around each point, carried notices, restarts of the table and of a core, and events the route refuses or holds no part for. The rule "pull request event whose open makes its entry" needs a pull request event whose core answer opens an obligation that the table then holds. `TestWorkflowStepAgreesWithLean_PlantedFault`: the Lean route with no owner check fails at the work point (event 1, `State.Table.Entries[0].OwnerTold`); a Go step whose delivery's close does not reach the table fails at the delivery (event 2, `State.Table.Entries[0]`); a Go step that answers an empty list for nil passes. `FuzzWorkflowStepAgreesWithLean` runs the table's comparison and then the routed step's for each seed. `TestWorkflowCodecRoundTrip` sends each type's values to the copy and back.
- `internal/core/daemon/leancopy/workflow_lean_test.go`: `TestLean_<theorem>` for each theorem, witness and refutation.

## What this copy does not cover

- The kinds of obligation whose cores are not in the composed step yet: their routing, their bounds and their part of `obligation_created` come with each core's own files.
  The leaf names three bounds (`start`, `deliver`, `notice`); a kind with a limit of its own, such as a declared wait, gives its end as `Until`.
- Who the owner and the controller are, and whether the owner is eligible: the delivery core decides; the table names the owner the core gave and asks for the controller.
- The outage item's record (its recipient and the last start error of each entry): the item's executor writes it from `outage_join` and `outage_end`.
- The runner's contract: `TestRunnerKeepsObligations` waits for the runner in `internal/corerun`.
- A theorem of its own for the controller notice: the comparison and `TestStepTable` cover it.
- Times wrap as `int64` on both sides, and the comparison draws limits and times that wrap; `deadline_met` is stated over the points the table computed, so it holds when they wrap.
