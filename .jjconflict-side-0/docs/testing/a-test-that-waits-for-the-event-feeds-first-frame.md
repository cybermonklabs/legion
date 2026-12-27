# A test that waits for the event feed's first frame

[The rule above](a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md#a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon) bounds a *re-read*: the route answers at the horizon it has, so the test asks again.
A test waiting for the event feed's `events_start` has nothing to ask again.
That frame does not come at once, and the replay follows it: `feedEvents` writes it only once `events.Horizon.Await` has returned (`packages/envoy/internal/dispatch/api/live_events.go`, `event_stream_relay.go`).
`Await` returns once an observation it took is proven, and `Horizon.record` (`packages/envoy/internal/dispatch/events/horizon.go`) proves an observation once every event writer older than its observer has ended, or at once when the newest id the observation saw is at or below the horizon already proven.
So an event write of Dispatch's database holds the frame back only when it took its transaction id before that observation took its own, and the observation saw an id above the horizon already proven.
A write that took its transaction id after the observation's, or one open while every id the observation saw is already proven, delays nothing.
A write that holds the frame back can hold it until the write ends, so the frame can be as late as the longest such write: a test's own fixture, or the server's own writes on a loaded machine.
The frame can also come while such a write is still open: once every write older than an earlier observation that saw the same newest id has ended, that observation can be proven, and the frame's observation is proven with it, so one held write is not a reliable barrier for the first frame.
No fixed deadline bounds how late the frame can be, and a deadline raised to fit the worst run anyone has seen is the same flake on the day a write is held for a minute.

So no wait on the horizon has a clock of its own.
`horizontest` (`packages/envoy/internal/dispatch/horizontest`) is an ordinary package so that `internal/dispatch/api` and `cmd/dispatch`, the two packages whose tests use its horizon wait, can share it.
The event feed's frames are read on a goroutine that sets no read deadline, because a gorilla connection is corrupt after a read timeout.
`internal/dispatch/routes` instead waits for `events_start` and the replay with `testwait.Receive` over `horizontest.ReadFirstFrame`, and for a persisted horizon with `testwait.Until` over `events.Horizon`'s `Safe` and `Persisted` methods.
These waits use only the test binary's deadline, with no separate horizon timeout.
In `api`, `horizontest` also covers the other waits behind the horizon: a live event, the relay's publishing and a subscription reaching it, the delivery hub's event feed and the deltas it drives, a persisted horizon, and a pass of the suggestion outcome sweep on a log that holds events, which reads only up to the horizon and awaits it on its first pass (`suggestion_outcomes_test.go`; the sweep's own settle is waited out first, on the database's clock, so the wait is on the horizon alone).
A sweep over an empty log has nothing above its horizon to wait for, so `sweep_runners_test.go` waits for its fact with `testwait` (no horizon wait, and no bound but the test binary's deadline), and the two-process sweep row in `cmd/dispatch` keeps its own bound (measured under a 45 s and a 75 s hold: both pass at once).

`cmd/dispatch`'s `waitEventsStart` (`live_events_wait_test.go`, which `openLiveEvents` calls) waits on what the Dispatch process says about itself (`horizontest.Wait`).
`events.StallWarning` is the message `Horizon.warnStall` logs, every `warnEvery`, while a pending observation is held back, naming the holder's kind, pid, database and query; the wait reads it out of the process's output (`horizontest.Lines`), and while the warning keeps arriving the wait goes on.
Count the warnings, never whether one was seen: a check that latches on the first warning waits for ever.
`cmd/dispatch`'s `multiprocess` row that waits on another process's event, on its own process's relay, polls the same way over that process's output (`pollBehindHorizon`).
Such a wait still ends in a named failure, rather than holding the run until the package's timeout; the bound is a signal rather than a clock.
It fails when no warning at all has arrived within a base bound, when no new warning has arrived within an extension window, when a warning names the test's own database for a holder that has held the horizon back at least `horizontest.OwnHoldBound` — a client of Dispatch's own database holding its readers back that long is the defect, not a stall to wait out — and a drain margin before the run's own deadline, so the failure prints rather than being cut off by the package timeout.
Silence alone does not fail it: the warnings come from a goroutine of the horizon's that a loaded machine can put off while an event write still holds the horizon, so at the base bound or the end of an extension window the wait reads the database's oldest event writer itself, with the query the diagnosis runs (`events.StallHolderSQL`), through a connection of its own (`horizontest.Dialed`), and fails only when no event write holds the horizon; a holder it finds counts as a warning.

The tests in `internal/dispatch/api` run their servers in the test's own process and wait with `horizontest.WaitInProcess`, `PollInProcess` and `AwaitPersisted`, which read no warning.
Such a server's horizon logs to `slog.Default`, which every test of the process shares, and a test that changes the default logger cannot run beside the others (the rule above, "[A test in `internal/dispatch/api` runs beside the others](a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md#a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others)").
Nor does silence end such a wait: when the machine is merely slow to run the server, nothing holds the horizon — a relay the CPU has not run yet has no observation pending on an event write, so the horizon logs nothing and the database shows no event writer — and beside seven other tests that silence outlasted the base bound (dispatch://INFRA-3904): `TestEventStreamRelaySubscribeRacingTheLastCancelReceivesTheNextEvent`'s next event did not arrive in 3.251 s, the horizon having stopped warning 3 s before, and the replaced-log row of `live_events_horizon_test.go` failed at the base bound on a box at load 650-860.
So the wait reads the database's oldest event writer itself, through the server's own pool, from the base bound on, again an extension window after each holder it found, and no more often than every `horizontest.Poll`.
It ends only when what it waits for arrives, when a holder it read is a client of the test's own database that has held the horizon back at least `horizontest.OwnHoldBound`, or at the drain, where it fails naming what it waited for and the newest holder it read.
Under `go test -timeout 0` there is no drain, and such a wait has no end, as `testwait.Until`'s has none.

Each failure names the newest warning or holder, so the holder is in the output;
the own-database failure also names that client's `application_name` and pid, because a transaction in that database can be anyone's
— an operator's `psql`, another test's fixture — and not only Dispatch's own.
The base bound and the extension window are each three times a measurement taken under load or read from the server's own constants;
`events/horizon.go`'s `horizonDiagnosisTimeout` is in the window between two warnings, because `warnStall` logs after its `pg_stat_activity` diagnosis.
The other two numbers are neither: `horizontest.Poll` (250 ms) is the rate at which a wait samples the warnings, and the most often a wait in the test's own process reads the holder, below a tenth of the extension window so it costs that window nothing, and `horizontest.Drain` (30 s) is what the wait leaves of the run's own deadline so that its failure prints instead of being cut off by the package timeout, which would name no test.
`horizontest.OwnHoldBound` (5 s) is three times a measurement of its own:
sampling `pg_stat_activity` every 100 ms over 10 runs of `cmd/dispatch`'s `events_start` test under the load below, in this repository's pod on 2026-11-10, `nproc` 2, PostgreSQL 18.6, 202 samples caught a transaction holding a transaction id in a `dispatch_test_*` database, across 27 backends, all of them carrying no `application_name` — which is what Dispatch's own pools look like and what the test's own fixtures look like too, so the samples do not say whose the transactions were — and the worst age was 1.449 s.
The bound is read off the warning itself, so the wait needs no clock of its own:
the shorter of the warning's `pending_for`, the age of the oldest pending observation, and the age of the holder it names, its `xact_start` against the warning's own time.
`pending_for` alone is not the holder's:
an earlier holder released since can have carried the oldest observation past the bound while the holder now named began a moment ago.
A hold shorter than the bound extends the wait.
A holder the wait read itself holds for its own age, on the database's clock.
Short thresholds are why the Horizon runs one diagnosis at a time:
at a `warnEvery` below that diagnosis bound, several scans at once would queue for the two connections of the horizon's own pool, ahead of the observation the waiting reader needs.

The horizon tests in `live_events_horizon_test.go` that run on the live-socket rig (every one but the persisted-horizon row, whose socket dials a second process) run their sockets' read deadlines on a held fake (`liveSocketClock: clocktest.Held()`), so a late pong on a loaded machine never ends a socket.
What the pong deadline guarded for those rows, a read loop that keeps reading while the horizon is held, the stays-alive row (`TestAnEventsSubscriptionStaysAliveWhileTheHorizonIsHeld`) checks with the page's marker (`sendMarker`): an unsubscribe that names no sub, which the socket's read loop refuses itself, at once (`liveSocketFrame`'s `INVALID_FRAME` for `""`), before any wait on the horizon.
The heartbeats the row waits for first come from each socket's writer, which would go on writing if a subscription's start held the read loop on the horizon, so they show the socket open, not its read loop reading.
So once both sockets' heartbeats have come, and before the horizon is released, the row sends the marker on each socket and reads its refusal past the heartbeats (`socketClient.refusal`): a read loop held on the horizon would answer no marker until the hold ended, and the wait for its refusal would fail by name at the drain.

The whole-log rows, `TestTheRelaysFirstStartDoesNotReadTheWholeEventLog`, `TestTheRelaysFirstStartDoesNotReadTheWholeEventLogWhileAWriterFromBeforeBootIsOpen` and `TestTheRelaysFirstStartReadsAboveThePersistedHorizonWhileAnEventInsertFromBeforeBootIsOpen`, count the rows of events read through `countEventsRead`.
Every statement the count sends after its connect runs on one `testwait.Context(t)`: at its start its read of `search_term_totals`, its reads of the transactions that hold an id (`heldTransactionIDs`) and its statistics flush and read (`eventsTuplesRead`), and in the counter it returns `eventsTuplesRead` again, so a count statement that stops answering fails its row by name at the drain, before the binary's deadline, rather than holding the row to the package timeout.
The count's connect runs on that context too, so a connect that stops answering ends at the drain as well; the store's configuration it copies also carries a connect timeout, measured from when the store's URL was made (`testdb.WithConnectDeadline`), and a stalled connect ends at whichever of the two comes first.

The [2 s pulse above](a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md#a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon) does not prove such a test: a hold shorter than the wait's own bound delays no `events_start` past it.
These waits were proved while a transaction in any database on the server held the horizon back, under a rolling hold in another database, a new 25 s transaction every second, held so that it was still open when the socket subscribed and not merely when `go test` started:
the test builds its own binary inside its own clock (`cmdtest.Build`, from `startDispatchProcessWith`), which is a second on a warm build cache and minutes on a loaded machine, so a one-shot hold started before the command can be spent before the socket exists.
Measured in this repository's own pod on 2026-11-10, `nproc` 2, under 8 busy loops at four times `nproc`:
under that rolling hold the old 10 s deadline failed all five runs it was measured over, and the wait on the signal passed 50 of 50.
Such a hold in another database delays nothing now.
What a wait rides out is an event write of the server's own database shorter than `horizontest.OwnHoldBound`; one that stands longer fails the wait by design.
