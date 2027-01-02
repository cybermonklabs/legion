# A test that waits for the event feed's first frame

[The rule above](a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md#a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon) bounds a *re-read*: the route answers at the horizon it has, so the test asks again.
A test waiting for the event feed's `events_start` has nothing to ask again.
That frame does not come at once, and the replay follows it: `feedEvents` writes it only once `events.Horizon.Await` has returned (`packages/envoy/internal/dispatch/api/access/live_events.go`, `packages/envoy/internal/dispatch/events/event_stream_relay.go`).
`Await` returns once an observation it took is proven, and `Horizon.record` (`packages/envoy/internal/dispatch/events/horizon.go`) proves an observation once every event writer older than its observer has ended, or at once when the newest id the observation saw is at or below the horizon already proven.
So an event write of Dispatch's database holds the frame back only when it took its transaction id before that observation took its own, and the observation saw an id above the horizon already proven.
A write that took its transaction id after the observation's, or one open while every id the observation saw is already proven, delays nothing.
A write that holds the frame back can hold it until the write ends, so the frame can be as late as the longest such write: a test's own fixture, or the server's own writes on a loaded machine.
The frame can also come while such a write is still open: once every write older than an earlier observation that saw the same newest id has ended, that observation can be proven, and the frame's observation is proven with it, so one held write is not a reliable barrier for the first frame.
No fixed deadline bounds how late the frame can be, and a deadline raised to fit the worst run anyone has seen is the same flake on the day a write is held for a minute.

So no wait on the horizon has a clock of its own.
`horizontest` (`packages/envoy/internal/dispatch/horizontest`) is an ordinary package so that the tests of `internal/dispatch/api` and of `cmd/dispatchd`, the two that use its horizon wait, can share it.
The event feed's frames are read on a goroutine that sets no read deadline, because a gorilla connection is corrupt after a read timeout.
`internal/dispatch/routes` instead waits for `events_start` and the replay with `testwait.Receive` over `horizontest.ReadFirstFrame`, and for a persisted horizon with `testwait.Until` over `events.Horizon`'s `Safe` and `Persisted` methods.
These waits use only the test binary's deadline, with no separate horizon timeout.
In the tests of `internal/dispatch/api`, `horizontest` also covers the other waits behind the horizon: a live event, the relay's publishing and a subscription reaching it, a persisted horizon, and a pass of the suggestion outcome sweep on a log that holds events, which reads only up to the horizon and awaits it on its first pass (`tests/artifacts/suggestion_outcomes_test.go`; the sweep's own settle is waited out first, on the database's clock, so the wait is on the horizon alone).
The wait for the delivery hub's event log uses it too (`HubRig.WaitForEventCursor`, through `horizontest.PollInProcess`), for its account of the horizon: the log's position follows the horizon, while the hub itself takes an event with no wait for an older write.
A sweep over an empty log has nothing above its horizon to wait for, so `tests/rest/sweep_runners_test.go` waits for its fact with `testwait` (no horizon wait, and no bound but the test binary's deadline), and the two-process sweep row in `cmd/dispatchd` keeps its own bound (measured under a 45 s and a 75 s hold: both pass at once).

`cmd/dispatchd`'s `waitEventsStart` (`live_events_wait_test.go`, which `openLiveEvents` calls) waits through `horizontest.Wait`,
and its `multiprocess` row that waits on another process's event, on its own process's relay, polls through the same watch (`pollBehindHorizon`, `horizontest.Watch.Poll`).
Both are the shared wait of `internal/testwait`, with no pace or bound of their own: a hold of any length, in any database, only delays them, and silence ends nothing.
Such a wait still ends in a named failure, rather than holding the run until the package's timeout: the shared wait gives up 30 s before the test binary's deadline, so its failure prints.
Its last reading is the watch's account of the horizon (`horizontest.Watch.String`), and the process's whole output follows it.
`events.StallWarning` is the message `Horizon.warnStall` logs, every `warnEvery`, while a pending observation is held back, naming the holder's kind, pid, database and query;
the account counts the warnings the process logged while the test waited (`horizontest.Lines`) and names the newest.
The warnings come from a goroutine of the horizon's that a loaded machine can put off, so the account then reads the database's oldest event writer itself, with the query the diagnosis runs (`events.StallHolderSQL`), through a connection of its own (`horizontest.Dialed`), and names the hold as it stands at the give-up, or says what that read failed with.

The tests of `internal/dispatch/api` run their servers in the test's own process and wait with `horizontest.WaitInProcess`, `PollInProcess` and `AwaitPersisted`, which read no warning.
Such a server's horizon logs to `slog.Default`, which every test of the process shares, and a test that changes the default logger cannot run beside the others (the rule above, "[A test in `internal/dispatch/api` runs beside the others](a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md#a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others)").
Silence would be no signal there either: when the machine is merely slow to run the server, nothing holds the horizon — a relay the CPU has not run yet has no observation pending on an event write, so the horizon logs nothing and the database shows no event writer — and beside seven other tests such silence outlasts any short bound on it.
So these waits are the same shared wait, and their account reads the database's oldest event writer through the server's own pool as it gives up.
The relay's own tests, in `internal/dispatch/events`, print the same account beside the deadlines armed on the relay's clock (`untilOn`).
`horizontest` imports `events`, so those tests, which read the relay's private fields, cannot import it: `horizon_watch_test.go`, a file of the package `events_test`, hands them its watch and its 250 ms.
Under `go test -timeout 0` there is no give-up, and such a wait has no end, as `testwait.Until`'s has none.

Each account names the holder, so it is in the output;
when the holder is a client of the test's own database, the account says so, with that client's `application_name` and pid and how long its transaction had stood, because a transaction in that database can be anyone's
— an operator's `psql`, another test's fixture — and not only Dispatch's own.
A Dispatch write transaction left open across the horizon's proof is a defect, and such a hold that never ends fails the test at the give-up with that account.
No wait ends on a hold of the test's own database before then:
a hold there can also be any ordinary event write — the test's own fixtures, the server's own requests — stretched as long as a loaded machine stretches it, so any age a wait ended at would be a bound of its own.
The age a warning gives its holder is read off the warning itself:
the shorter of the warning's `pending_for`, the age of the oldest pending observation, and the age of the holder it names, its `xact_start` against the warning's own time.
`pending_for` alone is not the holder's:
an earlier holder released since can have carried the oldest observation far past the age of the holder now named, which began a moment ago.
A holder the wait read itself is dated by its own age, on the database's clock.
Every horizon a test waits on warns at `horizontest.StallWarning` (250 ms), its stall threshold and its repeat, so the account names the holder as it stands rather than one named half a minute before.
Short thresholds are why the Horizon runs one diagnosis at a time:
at a `warnEvery` below the diagnosis bound (`events/horizon.go`'s `horizonDiagnosisTimeout`), several scans at once would queue for the two connections of the horizon's own pool, ahead of the observation the waiting reader needs.

The horizon tests in `packages/envoy/internal/dispatch/api/tests/conversations/live_events_horizon_test.go` that run on the live-socket rig (every one but the persisted-horizon row, whose socket dials a second process) run their sockets' read deadlines on a held fake (`LiveSocketClock: clocktest.Held()`), so a late pong on a loaded machine never ends a socket.
What the pong deadline guarded for those rows, a read loop that keeps reading while the horizon is held, the stays-alive row (`TestAnEventsSubscriptionStaysAliveWhileTheHorizonIsHeld`) checks with the page's marker (`sendMarker`): an unsubscribe that names no sub, which the socket's read loop refuses itself, at once (`liveSocketFrame`'s `INVALID_FRAME` for `""`), before any wait on the horizon.
The heartbeats the row waits for first come from each socket's writer, which would go on writing if a subscription's start held the read loop on the horizon, so they show the socket open, not its read loop reading.
So once both sockets' heartbeats have come, and before the horizon is released, the row sends the marker on each socket and reads its refusal past the heartbeats (`SocketClient.Refusal`): a read loop held on the horizon would answer no marker until the hold ended, and the wait for its refusal would fail by name at the shared give-up.

The whole-log rows, `TestTheRelaysFirstStartDoesNotReadTheWholeEventLog`, `TestTheRelaysFirstStartDoesNotReadTheWholeEventLogWhileAWriterFromBeforeBootIsOpen` and `TestTheRelaysFirstStartReadsAboveThePersistedHorizonWhileAnEventInsertFromBeforeBootIsOpen`, count the rows of events read through `countEventsRead`.
Every statement the count sends after its connect runs on one `testwait.Context(t)`: at its start its read of `search_term_totals`, its reads of the transactions that hold an id (`heldTransactionIDs`) and its statistics flush and read (`eventsTuplesRead`), and in the counter it returns `eventsTuplesRead` again, so a count statement that stops answering fails its row by name at the shared give-up, before the binary's deadline, rather than holding the row to the package timeout.
The count's connect runs on that context too, so a connect that stops answering ends at the give-up as well; the store's configuration it copies also carries a connect timeout, measured from when the store's URL was made (`testdb.WithConnectDeadline`), and a stalled connect ends at whichever of the two comes first.

The [2 s pulse above](a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md#a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon) does not prove such a test: the wait has no bound of its own, so a 2 s hold only delays `events_start` and cannot fail it.
These waits were proved while a transaction in any database on the server held the horizon back, under a rolling hold in another database, a new 25 s transaction every second, held so that it was still open when the socket subscribed and not merely when `go test` started:
the test builds its own binary inside its own clock (`cmdtest.Build`, from `startDispatchProcessWith`), which is a second on a warm build cache and minutes on a loaded machine, so a one-shot hold started before the command can be spent before the socket exists.
Measured in this repository's own pod on 2026-11-10, `nproc` 2, under 8 busy loops at four times `nproc`:
under that rolling hold the old 10 s deadline failed all five runs it was measured over, and the wait on the signal passed 50 of 50.
Such a hold in another database delays nothing now.
A wait rides out an event write of the server's own database of any length; one that never ends fails the test at the give-up, whose account names it.
