# The composed workflow step

The composed step (`internal/core/daemon`) holds the obligation table and routes workflow stops through delivery.
`StepTable` handles each obligation's identity, points and permitted end.
`StepWorkflow` routes a workflow core's effects to the table; `StepWorkflowDelivery` binds a stop's notice to its obligation.
The wrapper refuses external table carries and delivery events outside the stop-notice route.
Sessions and general delivery routing are not part of this composition.

## Files

- `Table.lean`: the copy of `table.go`, field for field and rule for rule: `Limits`, `Entry`, `Highest`, `Table`, `TableEvent`, `TableEffect`, `stepTable`.
- `TableWire.lean`: the byte encoding of those types (`Codec.Wire`, with each law proved) and their round-trip marks (`Codec.Mark`).
- `TableLink.lean`: the exports `cores_daemon_table_load`, `cores_daemon_table_step` and `cores_daemon_table_roundtrip`, which `internal/core/daemon/leancopy` links.
- `TableRules.lean`: the kinds a core opens, R7's work outcomes of each, the leaf's and the workflow core's withdrawals, written from the rules, and the proofs that the copy's `validOutcome` and `withdrawing` agree with them.
- `TableSpec.lean`: the statements, each over a step function of the table's shape, so the copy's proof and a planted fault's refutation state the same thing.
- `TableProofs.lean`: the proofs for `stepTable`, for every `Limits`, each checked to rest only on `propext`, `Classical.choice` and `Quot.sound`.
- `TableWitnesses.lean`: reachable sequences under the default limits, evaluated by `decide`.
- `Workflow.lean` and `WorkflowDelivery.lean`: the workflow and stop-notice routes.
- `WorkflowDeliveryLink.lean`: the byte codec and exports for the stop-notice route comparison.
- `WorkflowDeliveryInvariant.lean`: the stop-only invariant `BindInv` (delivery notice ids and binding ids distinct, every delivery notice bound by its stop's binding, every binding shaped as a stop's, a notice obligation open exactly when a binding names it, binding obligations distinct); `BindingsHeld` (every binding's notice held by delivery under the binding's id, telling, for its issue); the delivery-copy frames that keep each notice's id, issue, telling and recipient and carry nothing; and `shown_step_carry`, a `notice_shown` that either keeps every notice and carries nothing, or removes only the shown notice and carries it.
- `WorkflowDeliveryProofs.lean` and `Faults/WorkflowDeliveryNotice.lean`: the carry contract, its two directions, witnesses and route faults.
- `WorkflowDeliveryReach.lean`, `WorkflowDeliveryStopRoute.lean` and `WorkflowDeliveryStop.lean`: `BindInv` and `BindingsHeld` across every route event, the statement `StopOnly`, and `stop_only : StopOnly stepWorkflowDelivery`. `Faults/WorkflowDeliveryBinding.lean` refutes `StopOnly` for two route mutants, and `Cores/Acceptance/Daemon/ComposedNoReady.lean` for a third, `noReady`.
- `Faults/`: one module per planted fault, each with a theorem `¬ <statement>` proved by a concrete sequence.

The Go side:

- `internal/core/daemon/lean_test.go`: `TestStepAgreesWithLean` compares the bytes of the whole next table and every effect after each event, over 16 fixed seeds of 400 events from three starts: the empty table and two counter-edge tables.
  A Go list that is empty and not nil counts as a difference, since the bytes cannot tell it from nil.
  It names the first event at which the two differ; its subtests are the Go planted faults, and each must first differ from the copy at the first event where it answers otherwise than `StepTable`.
  `FuzzStepAgreesWithLean` is the same comparison over seeds a fuzzer draws, for the deep run.
  `TestTableCodecRoundTrip` sends each type's values to the copy and back.
- `internal/core/daemon/generate_test.go`: the generator, and `TestFixedSeedsReachEveryInput`, which fails when the fixed sequences stop reaching an input of the table, the zero skip of the outage item count, or one of its effects.
- `internal/core/daemon/workflow_delivery_lean_test.go`: compares the complete routed state and effects after each generated event; its fault drops an external-carry refusal.
- `internal/core/daemon/leancopy/*lean_test.go`: `TestLean_<theorem>` for each theorem, witness and fault refutation.

## The episode rule

The table keeps each open obligation as an entry, and for each kind and subject the highest episode it opened (`Highest`).
An Open makes an entry only when its episode is above that Highest, and raises the Highest to it; an Open at or below it is a replay and changes nothing.
An entry leaves the table at once when it ends.
A Close is accepted only if its outcome is valid for its kind: start and deliver accept `started`; step accepts `delivered` and `advanced`; wait accepts `woken`, `task`, `news` and `new_wait`; save accepts `saved`. Notice and unknown kinds have no valid Close. Any invalid Close is answered `refuse_close`.
A notice ends when its matching `notice_carried` event arrives, even before escalation, or by a withdrawing Moot. A carry of another kind still requires an owner or controller notice to have been sent.
A valid Close, or a Moot by a withdrawing event, of an identity with no entry is late, and changes nothing, at or below its Highest; above it the table never opened the episode, and refuses it with `refuse_end`.
A Moot whose By is not one of the shared leaf's withdrawals (`core.Withdrawal`: `TaskStopped`, `EntrySuperseded`, `TaskWithdrawn`, `NoLongerWanted`, `Backlog`, `ProjectPause`, `RunEnd`, `NothingToTell`) changes nothing and is refused with `refuse_moot`, so its core hears that the table did not take it.
So the state holds the open obligations and one row per kind and subject, and an episode that ended is never opened again.

## The kinds

The statements read the kinds, outcomes and withdrawals of `TableRules.lean`, written from R7 and each opening core's `doc.go`; `validOutcome_iff_r7` and `withdrawing_iff_leaf` prove that the copy agrees on every kind a core opens.

| Kind | Opened by | R7 row | Work outcomes |
| --- | --- | --- | --- |
| `step` | workflow (`doc.go:299-301`), `DeliverBound` | a task is owed to a worker whose session runs | `delivered`, or `advanced`: a report of the owed run itself, which exists only because the task reached its worker |
| `start` | workflow (`doc.go:301-303`), `StartBound` | none: a busy agent's held start. The task is held, not yet owed, so no R7 row is open; the workflow core keeps this obligation beyond R7's floor, and the `step` row opens when the task is owed | `started` |
| `notice` | workflow (`doc.go:303-305`), delivery (`doc.go:58-60`), `NoticeBound` | a notice is owed | none: only a carried turn or a withdrawal ends it |
| `wait` | sessions (`doc.go:99-100`), its `Until` | a worker declares a wait | `woken`, `task`, `news`, `new_wait` |
| `deliver` | delivery (`doc.go:56-58`) | a task is owed to a worker whose session runs | `started`: a turn of the task started for the prompt it was sent (`tasks.go:358-363`) |

No core opens a `save` obligation, though the copy accepts `saved` for it (`save_has_no_opener`); the statements state no outcome for it.
The table accepts the leaf's withdrawals for every kind (`core.go:98-119`); at the composed step each core's own list applies, for the workflow core `doc.go:311-312` (`WorkflowWithdrawal`).

## The theorems

| Theorem | What it states | Planted faults that refute it |
| --- | --- | --- |
| `obligation_created` | A valid Open of an episode above its Highest makes one entry, created at the event's runner time, with the work point (its `until`, else the creation time plus its bound's work limit), the deadline (the work point plus P = s + 2n + 5r), the controller point (the deadline minus s/2 + n + 3r) and the outage point (the deadline minus r), raises its Highest to that episode, and asks the runner for a point event at each of the three points. An Open at or below its Highest changes nothing. An Open above it with no `until` and a bound no core names makes none and is answered `refuse_open`. No other event makes an entry. From the empty table, a run holds each identity at most once, and makes an entry of each identity at most once, also after the entry left. | `RepeatOpen`, `AcceptInvalidOpen`, `DropPointRequests` |
| `obligation_kept` | An entry keeps its fixed fields until a valid Close, a withdrawing Moot, or a matching carry ends it. A notice has no valid Close and its own carry needs no escalation; another kind's carry requires a sent notice. Invalid Close outcomes are answered `refuse_close`. No event lowers a Highest; a valid Close or withdrawing Moot of an identity with no entry is late at or below its Highest and is answered `refuse_end` above it. A restart removes nothing. | `DropOnRestart`, `MoveDeadline`, `MootAnyBy`, `PruneUnended`, `AcceptCloseNeverOpened`, `KeepEnded`, `IgnoreBadMoot`, `AcceptInvalidOutcome` |
| `notice_discharge` and `notice_carried_ends` | A held notice can leave only on its matching carry or a withdrawing Moot; its matching carry removes it even without escalation. | `NoticeDischarge` (Close and publish-result faults) |
| `outage_item_holds` | From the empty table, every entry in an outage item is in the item open now; an entry at its outage point is then in the open item; an item ends only when no entry of it is left. | `EndItemEarly` |
| `deadline_met` | When the runner applies an entry's outage point event within its allowance r of the point the step asked for, that event's runner time is by the deadline the entry was made with, and from it on the entry has left the table by a permitted end or is in an outage item. Its one assumption is that allowance. It bounds runner time, the table's only time: that the runner commits that step and its `outage_join` is accepted within r is the runner's contract, which `TestRunnerKeepsObligations` is to show. | `LateOutagePoint` |
| `owner_told_at_check` | The owner notice goes only at an owner check of an entry, after its work point event, and when no valid Close or withdrawing Moot of it was applied before. The composed step gives the opening core the work point, then gives the table its Close or Moot before the owner check. | `TellAtWorkPoint`, `TellBeforeWorkPoint` |
| `effects_emitted` | The step that acts on an entry emits the effect of its act: at or after the work point, an entry whose work point had not come answers `work_point`, for the core that opened it; an owner check of an entry whose work point came and whose owner was not told answers `owner_notice` to its owner; at or after the controller point, an entry whose controller was not told answers `controller_notice`; at or after the outage point, an entry in no outage item answers `outage_join` with the item it joins, never 0. An entry whose notice a turn carried has left the table, so each act is of an open entry; the requests for the three points are `obligation_created`'s. | `DropWorkPoint`, `DropOwnerNotice`, `DropControllerNotice`, `DropOutageJoin` |
| `stop_only` | `StopOnly stepWorkflowDelivery`. In every state the route reaches from the empty state (empty table, no delivery notices or bindings, no owed tasks) with fresh stops, `BindInv` and the table's `Inv` hold, and every binding's notice is held by delivery under the binding's id, telling, for its issue (`BindingsHeld`). Each step from such a state binds only stops of the workflow step's answer, and readies each one's notice in delivery in that same step: new there, under the stop's id, to its recipient, for its issue, telling. A binding the step keeps keeps its notice's id, recipient, issue and telling (`StepReadies`). So a stop's notice stays in delivery from the step that binds it until the step that removes its obligation and binding, which `notice_carry_required_of_inv` puts at the notice's own carry. Its hypothesis is `StopsFresh`, below. | `skipBinding` (a stop not bound), `acceptOutsideReady` (a delivery notice no stop made), `noReady` (a stop bound and its notice never readied) |
| `notice_carry_required_of_inv` and `notice_carry_sufficient` | Exact carry, from `BindInv`: a bound stop notice's obligation leaves the table only at the `notice_shown` of that notice's sent attempt, with delivery's `notice_carried` passed on; and that carry of a bound notice whose obligation is open removes the obligation in the same step (from distinct binding ids alone). | Four necessity faults and `dropTableCarry` (the carry not passed to the table) |

`outageWrap_reached`: from a table whose outage item count is the last `Int64`, the next item is the least `Int64`, which is not 0. The count wraps, as Go's `int64` does: the comparison reaches the wrap from a third start (`LastOutage` = `MaxInt64`), `nextOutage_ne_zero` proves for every table that an item number is never 0, and saturating would number two items alike.

The witnesses: `everyPoint_reached` reaches the work point, the owner check, the controller point, the outage point and the end of the outage item; `wakeAtWorkPoint_tells_no_one` is a declared wait its core closes at its work point; `endings_reached` ends one entry by a withdrawing Moot and one by a carried notice, beside a replayed Open, a refused Moot by no withdrawing event, a refused Open, a restart, a refused Close of an episode never opened and a late Close; `pastAllowance_breaks_deadline` lets the outage point event come later than r after its point, and at the deadline the entry has no outcome and no outage item.

The Go planted faults: a restart drops an entry; a work point moves the deadline of its entry; a Moot by no withdrawing event ends its entry; a Moot by no withdrawing event is ignored in silence; an Open of no work limit makes an entry; a Close of an episode never opened is ignored; the work point tells the owner before the step of its core; the outage item count wraps to 0; the outage item count stops at the last int64; the step answers no effects as an empty list that is not nil.

## Timers, retries, queues, caches and restarts

- Timers: each entry's work point, controller point and outage point (`Entry.WorkPoint`, `ControllerPoint`, `OutagePoint`), fixed with its deadline (`Entry.Deadline`) when the entry is made. The step asks the runner for each point by an `ask_point` effect, and acts on it at a `point` event at or after it.
- Retries: none in the table. The runner retries refused commits, repeats effects whose result it does not know, and applies each stored event once. A repeated accepted Open, point, owner check, valid Close, withdrawing Moot or carry does not repeat its act. A refused Open, invalid Close or invalid Moot is refused again with a new effect identity.
- Queues: none. `Table.Entries` keeps the order the entries opened in, `Table.Highest` the order each kind and subject was first opened, and the effects the order the step emits them in, with identities minted from `Table.LastEffect`.
- Caches: none.
- Restarts: a `restart` event changes nothing, since no field lives only in memory.

## What this copy does not cover

- The kinds of obligation whose cores are not in the composed step yet: their routing, their bounds and their part of `obligation_created` come with each core's own files.
  The leaf names three bounds (`start`, `deliver`, `notice`); a kind with a limit of its own, such as a declared wait, gives its end as `Until`.
- Who the owner and the controller are, and whether the owner is eligible: the delivery core decides; the table names the owner the core gave and asks for the controller.
- The outage item's record (its recipient and the last start error of each entry): the item's executor writes it from `outage_join` and `outage_end`.
- The runner's R8 contract: `internal/corerun` must commit the workflow table, delivery state and stop-notice bindings as one state in one transaction. It starts with an empty table, no delivery notices or bindings, and no owed workflow tasks. The copy does not prove the runner's transaction; `TestRunnerKeepsObligations` waits for the runner.
- Stop-notice freshness, `stop_only`'s input hypothesis `StopsFresh`: each issue's workflow allocator (`State.LastEffect`) never yields an effect identity it already gave, so the stops of one step have distinct notice obligations and binding ids (`workflow-stop:<len>:<issue>:<stop id>`, which omits the task), and none was used before. The runner's R8 contract backs it: the allocator is per core and issue (`corerun/workflowcore/load.go:35-36`, `load.go:73`); a new row starts at 0 (`corerun/apply.go:242`), and its only update is `apply.go:335`, under the row's `FOR UPDATE` lock (`apply.go:247`); `mintedInOrder` (`apply.go:358-375`) refuses an apply whose effects take identities at or below the stored one; effects, the spent key and the new allocator commit in one transaction. The migration's way back, with every daemon stopped, drops the obligation table with the allocator rows. LEGION's runner test that a reload never lowers the allocator (`TestAReloadsMintedIsNeverBelowTheHighestCommittedId`, `corerun/workflowcore/minted_test.go:15`), with a planted fault, checks it.
- Times wrap as `int64` on both sides, and the comparison draws limits and times that wrap; `deadline_met` is stated over the points the table computed, so it holds when they wrap.
