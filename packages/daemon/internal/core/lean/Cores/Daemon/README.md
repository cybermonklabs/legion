# The composed step's obligation table

The composed step (`internal/core/daemon`) holds the one table of obligations that every pure core opens, closes and withdraws through the effects `Open`, `Close` and `Moot` of `internal/core`.
Its generic part is the table: `StepTable` in `internal/core/daemon/table.go`.
This directory holds its exact Lean copy, the copy's theorems, their witnesses and their planted faults.
The routing of the delivery core's events into the composed step, `StepDelivery`, and of the sessions core's, `StepSessions`, with their copies, are described under "The delivery core's place" and "The sessions core's place" below; each other core's routing comes with that core's own files.

## Files

- `Table.lean`: the copy of `table.go`, field for field and rule for rule: `Limits`, `Entry`, `Highest`, `Table`, `TableEvent`, `TableEffect`, `stepTable`.
- `TableWire.lean`: the byte encoding of those types (`Codec.Wire`, with each law proved) and their round-trip marks (`Codec.Mark`).
- `TableLink.lean`: the exports `cores_daemon_table_load`, `cores_daemon_table_step` and `cores_daemon_table_roundtrip`, which `internal/core/daemon/leancopy` links.
- `TableSpec.lean`: the statements, each over a step function of the table's shape, so the copy's proof and a planted fault's refutation state the same thing.
- `TableProofs.lean`: the proofs for `stepTable`, for every `Limits`, each checked to rest only on `propext`, `Classical.choice` and `Quot.sound`.
- `TableWitnesses.lean`: reachable sequences under the default limits, evaluated by `decide`.
- `Faults/`: one module per planted fault, each with a theorem `¬ <statement>` proved by a concrete sequence.

The Go side:

- `internal/core/daemon/lean_test.go`: `TestStepAgreesWithLean` compares the bytes of the whole next table and every effect after each event, over 16 fixed seeds of 400 events from three starts: the empty table and two counter-edge tables.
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
A Close is accepted only if its outcome is valid for its kind: start and deliver accept `started`; step accepts `delivered` and `advanced`; wait accepts `woken`, `task`, `news` and `new_wait`; save accepts `saved`. Notice and unknown kinds have no valid Close. Any invalid Close is answered `refuse_close`.
A notice ends when its matching `notice_carried` event arrives, even before escalation, or by a withdrawing Moot. A carry of another kind still requires an owner or controller notice to have been sent.
A valid Close, or a Moot by a withdrawing event, of an identity with no entry is late, and changes nothing, at or below its Highest; above it the table never opened the episode, and refuses it with `refuse_end`.
A Moot whose By is not one of the shared leaf's withdrawals (`core.Withdrawal`: `TaskStopped`, `EntrySuperseded`, `TaskWithdrawn`, `NoLongerWanted`, `Backlog`, `ProjectPause`, `RunEnd`, `NothingToTell`) changes nothing and is refused with `refuse_moot`, so its core hears that the table did not take it.
So the state holds the open obligations and one row per kind and subject, and an episode that ended is never opened again.

## The theorems

| Theorem | What it states | Planted faults that refute it |
| --- | --- | --- |
| `obligation_created` | A valid Open of an episode above its Highest makes one entry, created at the event's runner time, with the work point (its `until`, else the creation time plus its bound's work limit), the deadline (the work point plus P = s + 2n + 5r), the controller point (the deadline minus s/2 + n + 3r) and the outage point (the deadline minus r), raises its Highest to that episode, and asks the runner for a point event at each of the three points. An Open at or below its Highest changes nothing. An Open above it with no `until` and a bound no core names makes none and is answered `refuse_open`. No other event makes an entry. From the empty table, a run holds each identity at most once, and makes an entry of each identity at most once, also after the entry left. | `RepeatOpen`, `AcceptInvalidOpen`, `DropPointRequests` |
| `obligation_kept` | An entry keeps its identity, owner, creation time, points and deadline unless a permitted end names it: a Close with a valid outcome for its kind, a withdrawing Moot, a carried notice of a notice obligation, or a carried notice of an escalated non-notice. A permitted end removes the entry. No event lowers a Highest. A Moot by no withdrawing event changes no entry and is answered `refuse_moot`; a Close with an invalid outcome is answered `refuse_close`. A valid Close or withdrawing Moot of an identity with no entry changes nothing at or below its Highest and is answered `refuse_end` above it. From the empty table, each entry's episode is at or below its Highest. A restart removes none. | `DropOnRestart`, `MoveDeadline`, `MootAnyBy`, `PruneUnended`, `AcceptCloseNeverOpened`, `KeepEnded`, `IgnoreBadMoot`, `AcceptInvalidOutcome` |
| `notice_discharge` | A held notice leaves only when carried or withdrawn by a valid Moot. | `NoticeDischarge`: a Close or publish result discharges a notice |
| `notice_carried_ends` | A carried notice ends its held notice obligation, even before escalation. | |
| `outage_item_holds` | From the empty table, every entry in an outage item is in the item open now; an entry at its outage point is then in the open item; an item ends only when no entry of it is left. | `EndItemEarly` |
| `deadline_met` | When the runner applies an entry's outage point event within its allowance r of the point the step asked for, that event's runner time is by the deadline the entry was made with, and from it on the entry has left the table by a permitted end or is in an outage item. Its one assumption is that allowance. It bounds runner time, the table's only time: that the runner commits that step and its `outage_join` is accepted within r is the runner's contract, which `TestRunnerKeepsObligations` is to show. | `LateOutagePoint` |
| `owner_told_at_check` | The owner notice goes only at an owner check of an entry, after its work point event, and when no valid Close or withdrawing Moot of it was applied before. The composed step gives the opening core the work point, then gives the table its Close or Moot before the owner check. | `TellAtWorkPoint`, `TellBeforeWorkPoint` |
| `effects_emitted` | The step that acts on an entry emits the effect of its act: at or after the work point, an entry whose work point had not come answers `work_point`, for the core that opened it; an owner check of an entry whose work point came and whose owner was not told answers `owner_notice` to its owner; at or after the controller point, an entry whose controller was not told answers `controller_notice`; at or after the outage point, an entry in no outage item answers `outage_join` with the item it joins, never 0. An entry whose notice a turn carried has left the table, so each act is of an open entry; the requests for the three points are `obligation_created`'s. | `DropWorkPoint`, `DropOwnerNotice`, `DropControllerNotice`, `DropOutageJoin` |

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
- The runner's contract: `TestRunnerKeepsObligations` waits for the runner in `internal/corerun`.
- Times wrap as `int64` on both sides, and the comparison draws limits and times that wrap; `deadline_met` is stated over the points the table computed, so it holds when they wrap.

## The delivery core's place

`StepDelivery` (`internal/core/daemon/delivery.go`) is the composed step of the delivery core (`internal/core/delivery`) and the table.
Its state is both cores' states and the `Tellings`: the notices the composed step made to tell an obligation's owner or the controller, each with the obligation it tells of.
It routes each event, at a fixed depth, so its Lean copy is structurally recursive:

- A `delivery` event goes to `delivery.Step`. Each effect of the core is routed at the core's time (`State.Now` after the step), in order:
  `open`, `close` and `moot` go to the table as its Open, Close and Moot, and the table's effects pass out;
  `notice_carried` of a Telling's notice removes the first such Telling and goes to the table as the carried notice of its obligation; of any other notice it ends nothing here, since a notice obligation of the delivery core ends by its own Close;
  every other effect passes out as a `delivery` effect.
  A `restart` then goes to the table too.
- A `point` event goes to the table; one whose payload is no point changes nothing.
  `work_point` of a `deliver` or `notice` obligation goes to the delivery core as its `work_point` event; of any other kind it passes out.
  Then the table hears the owner check of that obligation, whose `owner_notice` is told.
  `owner_notice` and `controller_notice` are told: the Telling `tell:<who>:<kind>:<subject>:<episode>` is added unless held, and the delivery core is given its `notice_ready`, to the owner, or to `""`, which the delivery core routes to the project's controller.
  Every other effect of the table passes out as a `table` effect.

Each core mints its own effect identities, effects pass out in the order the cores make them, and the step answers nil for no effects and for no Tellings.

Files:

- `Delivery.lean`: the copy of `delivery.go`: `DeliveryLimits`, `Telling`, `DeliveryState`, `DeliveryEvent`, `DeliveryEffect`, `stepDelivery`.
- `DeliveryWire.lean`: the byte encoding of those types, reusing `Cores/Delivery/Codec.lean`'s and `TableWire.lean`'s instances, each law proved, and their round-trip marks.
- `DeliveryLink.lean`: the exports `cores_daemon_delivery_load`, `cores_daemon_delivery_step` and `cores_daemon_delivery_roundtrip`.
- `Link.lean`: imports `TableLink`, `Cores.Delivery.Link` and `DeliveryLink`, so `lake build Cores.Daemon.Link:archive` holds every export the daemon package's test binary links (its tests import `internal/core/delivery/leancopy` for its generator and codec, whose cgo file names the delivery core's exports).
- `DeliveryWitnesses.lean`: `toldAndCarried_ends_the_entry`, a sequence of two agents under `delivery.Defaults()` and `defaultLimits`, evaluated by `decide +kernel` (at the default recursion depth the elaborator's `decide` stops, and the kernel's evaluation of `Delivery.step` grows past use with a third agent): a ready task opens a deliver obligation, the worker accepts the prompt and no turn starts, at the work point the delivery core sends the task again and the owner check then tells the owner through a telling notice, and the carried telling ends the entry.

The Go side:

- `internal/core/daemon/delivery_test.go`: `TestStepDeliveryRoutes`, the fixed cases of that sequence and of the controller notice and the restart; each case's control runs the same events under a wrong rule of the routing, and the check must fail there.
- `internal/core/daemon/delivery_faults_test.go`: a copy of the routing, built from both cores' exported steps, that takes one wrong rule; `TestFaultedCopyIsTheStepWithoutItsFault` pins the copy with no wrong rule to `StepDelivery` after every event of the fixed sequences, and requires each wrong rule to change one.
- `internal/core/daemon/delivery_generate_test.go`: the routed generator, which walks `internal/core/delivery/leancopy.Generate` and adds the point events the table asked for (on time, early, late and twice), answers to the routed state's pending render, prepare, prompt and publish effects and to its accepted notices, restarts, point events that are no point and events of no kind, under the default and short table limits, one start in three holding a declared wait of another core; and `TestRoutedSeedsReachEveryBranch`, which fails when the 12 fixed sequences stop reaching a branch of the routing.
- `internal/core/daemon/delivery_lean_test.go`: `TestDeliveryStepAgreesWithLean` compares the bytes of the whole next state and of every effect after each event of the fixed sequences, with the empty-not-nil check; `FuzzDeliveryStepAgreesWithLean`; `TestDeliveryCodecRoundTrip`.
- `internal/core/daemon/leancopy/delivery.go`, `delivery_stub.go`, `delivery_codec.go` and `delivery_lean_test.go`.

The Go planted faults, subtests of `TestDeliveryStepAgreesWithLean`, each first differing from the copy at the first event it changes: the routing drops a delivery Moot; the owner check runs before the work point of the delivery core; the NoticeCarried of a telling is not routed to the table.

What the comparison does not show:

- That either copy is right: it shows the Go and the Lean agree on the sequences drawn. `DeliveryC5.lean` proves that the delivery core gives the table only Opens it takes and Moots by its withdrawal words.
- The table's `refuse_open` and `refuse_end` after a routed event: the delivery core opens only the three named bounds, each episode above every one before it, and ends only episodes it opened, so no sequence reaches them.
- That the delivery core's withdrawals end the table's entries beyond the fixed sequences: `TestEveryDeliveryMootEndsItsEntry` counts, on those sequences, each delivery Moot that names an entry and requires it to end it.
- What happens to a Telling whose obligation ends first: the Telling stays, and its notice goes on, until a turn carries it; the table then hears a carried notice of no entry, which changes nothing.
- The deep run of the routed comparison: the entry names one fuzz target, `FuzzStepAgreesWithLean`, so `FuzzDeliveryStepAgreesWithLean` runs only its seed corpus in CI.
- The events of the delivery core's own generator that name an effect follow its own state, whose effect identities part from the routed state's at the first work point or telling, so after that most of them name no pending effect; the routed generator's own answers carry the routed state forward.

## The sessions core's place

`StepSessions` (`internal/core/daemon/sessions.go`) is the composed step of the sessions core (`internal/core/sessions`), the delivery core's place (`StepDelivery`, with the delivery core, the table and the `Tellings`) and the table.
It gives each event to the core that owns it, and each request of one core to the other in the same step:

- A `sessions` event goes to `sessions.Step`, a `delivery` event to `StepDelivery`, the delivery core's place, and a `point` event to the table.
- The sessions core's `open`, `close` and `moot` (a declared wait's obligation) go to the table at once, at the core's time (`State.Now` after its step). Its `up`, `down`, `facts`, `tell` (as `notice_ready`) and `wake` (as `task_ready`) are requests to the delivery core at that time. The delivery core's `need`, `no_need`, `replace`, `fail`, `progress`, `work` and `wait_ended` are requests to the sessions core at the delivery core's time. Every other effect passes out.
- `work_point` of a `deliver` or `notice` obligation is a request to the delivery core, of a `wait` obligation to the sessions core; `owner_notice` and `controller_notice` are requests to tell, a Telling of the delivery core's place as in `StepDelivery`. `work_point` of any other kind passes out, and the runner gives that obligation's owner check (`NewSessionsOwnerCheck`) once its core acted on it; the step ignores an owner check event of a kind its own cores open.

The requests wait in one queue and are applied in the order they were made, so each core hears the other's requests in the order the other made them, and each core's effects leave in the order it made them.
Once the queue is empty, the table hears the owner check of each work point of the event, in order, and the requests each makes are applied the same way: the core that opened an obligation acts on its work point, and on all that follows from it, before its owner is told.
So a wait the sessions core wakes at its work point tells no one, and one whose agent is not wanted stays open and tells its owner.

A step applies at most `SessionsLimits.Requests` requests for each agent the sessions core holds, each session the delivery core holds, and once more (`DefaultSessionsRequests`, 16), so an event that touches every agent, such as a pause, needs no more per agent in a large project than in a small one; on the fixed sequences the most one step applies is 1.44 for each unit.
An event that needs more is refused whole: the step answers the state before it and the one effect of core `step`, `Overflow`, so no request is ever left out of a commit.
The Lean copy's `drain` recurses on the requests the step may still apply, and the owner checks are a list walked once, so it is structurally recursive.

Files:

- `Sessions.lean`: the copy of `sessions.go`: `SessionsLimits`, `SessionsState`, `SessionsEvent`, `SessionsEffect`, `deliveryRequest`, `sessionsRequest`, the routing (`Request`, `Composing`, `drain`, `checksThen`) and `stepSessions`.
- `SessionsWire.lean`: the byte encoding of those types, reusing `Cores/Sessions/Codec.lean`'s and `DeliveryWire.lean`'s instances, each law proved, and their round-trip marks.
- `SessionsLink.lean`: the exports `cores_daemon_sessions_load`, `cores_daemon_sessions_step` and `cores_daemon_sessions_roundtrip`; `Link.lean` imports it and `Cores.Sessions.Link`, so the daemon package's test binary links one archive.

The Go side:

- `internal/core/daemon/sessions_test.go`: `TestStepSessionsRoutes`, a fixed case for the wait's wake at its work point (the wait ends, the wake's deliver obligation opens in the same step, no one is told), for the `up`, `facts`, `down`, `tell`, `need`, `no_need`, `work` and `wait_ended` routes, and for a step refused whole; each case's control runs the same events under a wrong rule of the routing, and the check must fail there.
- `internal/core/daemon/sessions_faults_test.go`: a copy of the routing, built from the cores' exported steps, that takes one wrong rule, names each branch it takes and answers the trace of its acts (each request made and applied, each owner check). `TestComposedCopyIsTheStepWithoutItsFault` pins the copy with no wrong rule to `StepSessions` and requires each wrong rule to change an answer of the fixed sequences. `TestComposedRoutingKeepsItsRules` checks four rules after every event of the fixed sequences: requests are applied in the order they were made; a step applies every request it makes once and within its budget, or is refused whole; an owner is told only after the core that opened its obligation applied its work point and no request waits, and another core's obligation only at the runner's owner check; each core's effects leave in the order it made them. The routing's rule before its queue breaks each rule in the same run, and so does an owner check run before the wait's work point is queued.
- `internal/core/daemon/sessions_generate_test.go`: the composed generator, which draws the sessions core's events with `internal/core/sessions/leancopy`'s generator and a drive that brings agents to ready, declares their waits, ends waits (most often one whose obligation joined an outage item) and moves their issues to backlog and back, the delivery core's events of producers, the stream and executors over the same agents, the answers to the effects the delivery core waits on (an agent's state after a restart among them), the point events the table asked for (on time, early, late and twice) and the runner's owner check of another core's obligation, restarts of either core, point events that are no point and events of no kind; under the default and short table limits, a request limit of 0, 1 or the default for each unit, and one start in three holding another core's obligation. A scripted run (seed 0) opens and ends an outage item: a worker's wait reaches its outage point while the worker is not wanted, then the worker is wanted again and its due wait is woken. `TestComposedSeedsReachEveryBranch` fails when the 13 fixed sequences stop reaching a branch of the routing, each named where its own rule acts, or when a step under the default limit is refused.
- `internal/core/daemon/sessions_lean_test.go`: `TestSessionsStepAgreesWithLean` compares the bytes of the whole next state and of every effect after each event of the fixed sequences, and fails on a list anywhere in the state or in an effect that is empty and not nil; `FuzzSessionsStepAgreesWithLean`; `TestSessionsCodecRoundTrip`.
- `internal/core/daemon/leancopy/sessions.go`, `sessions_stub.go` and `sessions_codec.go`.

The Go planted faults, subtests of `TestSessionsStepAgreesWithLean`, each first differing from the copy at the first event it changes: the step applies the newest waiting request first; a step past its requests commits what it applied and passes the rest out; another core's obligation is owner-checked at its work point; a request is applied when it is made, before the effects made after it; the routing drops the sessions core's wake; it drops the delivery core's work; it drops the sessions core's Open; it gives the delivery core a wake as a `notice_ready`; a request passes out though the step may apply it; a declared wait's work point goes to the delivery core; the owner check of a declared wait's work point runs before the sessions core acts; it runs before the work point is queued; the step answers a list of the state empty and not nil; it answers a list inside an effect empty and not nil.
A request or an obligation given twice, or a Moot given as a Close, leaves the same answer, since each consumer ignores a repeat and the table ends a held entry by either; no comparison of answers sees it.

The theorems, each for every limits, resting only on `propext`, `Classical.choice` and `Quot.sound`, each with its `TestLean_` test:

| Theorem | Module | What it states | Planted fault that refutes it |
| --- | --- | --- | --- |
| `sessions_opens_valid` | `SessionsC5.lean` | From every state the sessions core reaches, each Open it emits is one the table takes: a declared wait's obligation always has its end (`until` ≠ 0). It rests on `c5_waits` and the invariant that the clock is not below 0 and no stored wait ends at 0. | `Faults/SessionsWaitNoUntil.lean`: a wait opened with no end |
| `sessions_moots_withdraw` | `SessionsC5.lean` | From every state the sessions core reaches, each Moot names a withdrawal the table reads (`backlog`, `project_pause`, `run_end`). | `Faults/SessionsMootByBlocked.lean`: a pause that withdraws by the block word `paused` |
| `Wake.wake_first` | `SessionsWake.lean` | In one step of the sessions core, unless its event is a `wait_ended` of cause woken, each Close of a wait's episode as `woken` has the `wake` of that wait earlier among the effects, naming the task `wait:<subject>:<episode>`. | `Faults/SessionsWokenWithoutWake.lean`: a step that closes a wait woken and drops its wake |
| `Wake.task_cause`, `Wake.place_task_cause` | `SessionsWake.lean` | Every `wait_ended` the delivery core, or its place, emits has cause `task`, so no request of the delivery core closes a wait as woken. | (`wake_passes`') |
| `Wake.ready_opens` | `SessionsWake.lean` | A wake's `task_ready` (entry 0, not news-only, not a resend) for an agent the delivery core is ready for (it knows the agent unblocked and holds no task of that id, no obligation of its subject, and no news-only task of the agent carrying a record) emits the Open of the task's deliver obligation. | `Faults/DeliveryReadyNoOpen.lean`: a delivery step that takes such a `task_ready` and opens nothing |
| `stepSessionsTraced_eq` | `SessionsTrace.lean` | The traced routing, which logs each request made and applied, each call of either core with its state before, each event the routing gives the table and each owner check, answers the state and effects of `stepSessions`. | |
| `routed_requests` | `SessionsRequests.lean` | Every step is refused whole (state unchanged, the one `Overflow` effect), or applies every request once, in the order made, each call of a core making exactly the requests its effects name, in order. | `Faults/SessionsDropWake.lean` (`refutes_routed`), `SessionsNewestFirst.lean`, `SessionsWakeAsNotice.lean`, `SessionsDoubleWork.lean`, `SessionsPartialCommit.lean` |
| `wake_passes` | `SessionsWakePasses.lean` | In a step that is not refused, unless its event is a `wait_ended` of cause woken, each wait the sessions core closes as woken is followed by its wake's `task_ready` applied to the delivery core, naming `wait:<subject>:<episode>`; where the delivery core is ready for that task, that call opens its deliver obligation, valid for the table, and the routing gives the Open to the table. `SessionsWakeWitness.wakePasses_reached` meets every premise on a reachable run. | `Faults/SessionsDropWake.lean` |
| `sessions_reach_of_routed` | `SessionsRoutes.lean` | Every sessions state of a composed state `stepSessions` reaches from the empty one is a state the sessions core reaches by its own step, so the sessions core's theorems over reached states hold of every call the routing makes of it. | |
| `routed_sessions_obligations` | `SessionsRoutes.lean` | The step's log replays to its state and effects (or to its refusal); the Opens, Closes and Moots the routing gives the table are exactly, in order, those of the sessions core's calls in the log, each at its call's next time; and from a reached state each Open names a work limit and each Moot a withdrawal. | `Faults/SessionsDropOpen.lean`, `SessionsDoubleClose.lean`, `SessionsMootAsClose.lean`, `SessionsHiddenTableStep.lean` (the table takes an Open the log does not show) |
| `routed_work_points` | `SessionsRoutes.lean` | The log replays; in a step that is not refused, each declared wait's work point is applied to the sessions core exactly once and its owner check comes exactly once after it, with no request waiting; a `deliver` or `notice` obligation's likewise to the delivery place; another kind's passes out with no owner check, which comes only at the runner's owner check event, exactly once. | `Faults/WaitPointToDelivery.lean`, `OwnerCheckBeforeDrain.lean`, `ForeignCheckAtPoint.lean`, `DoubleWaitPoint.lean` |

The sessions copy follows LEGION's rules of `infra-3570/agents-cores` `5927ea9f`: a wait's work point wakes its agent only when the agent is wanted and not blocked (a stopped task's wait stays due and is woken once the stop ends); each wake names the task `wait:<agent>/<wait id>:<n>`, `n` the episode it closes (with none open, `LastEpisode + 1`), so two wakes of one wait are two owed delivery tasks; a wait declared while a backlog or a pause holds its agent opens nothing and is kept withdrawn; a move from backlog to the workflow opens a withdrawn wait again as its next episode unless a pause still holds it; any move to closed ends every wait of the issue's agents, an open one mooted by `run_end`; and a `wait_ended` from outside whose cause is none of `task`, `news`, `fresh` and `run_end` is refused with a `refused` effect, so only a wake closes a wait as woken.
The composed fixed case of the wake checks the task by the episode it closes.

What the comparison does not show:

- The deep run of the composed comparison: the entry names one fuzz target, `FuzzStepAgreesWithLean`, so `FuzzSessionsStepAgreesWithLean` runs only its seed corpus in CI.
- That the runner gives another core's obligation its owner check once that core acted: `TestRunnerKeepsObligations` waits for the runner in `internal/corerun`.
