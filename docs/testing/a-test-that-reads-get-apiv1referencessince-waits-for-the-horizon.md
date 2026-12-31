# A test that reads `GET /api/v1/references?since=` waits for the horizon

A since read answers only the edges at or below the event log's safe horizon (`getReferences` in `packages/envoy/internal/dispatch/api/graph/references.go`, and `SinceHorizon` in `packages/envoy/internal/dispatch/api/core/references.go`), and waits at most `ReferencesSinceWait`, one second on the server's clock (`s.clock()`), for a horizon above the events committed before the read.
Past that wait it answers at the horizon it has and leaves the rest to a later read: the route defers, it never loses an edge.
Only an event write of Dispatch's own database holds the horizon back (`packages/envoy/internal/dispatch/events/horizon.go`, "Costs"):
a transaction in another database on the server, or one of Dispatch's database that writes no event, holds nothing.
In a test of `packages/envoy/internal/dispatch/api` the holders are the test's own event writes and those of the server under test, which a loaded machine can keep open past that second.

So a test whose server runs on a `clocktest` fake (`TestServerOptions.Clock`) that it does not move while the read runs reads once:
the read is never cut at `referencesSinceWait`, so it waits until the horizon passes every event committed before it, what it lists is every edge it owes, and a wrong answer fails the test at once (`WholeSinceRead`, `packages/envoy/internal/dispatch/api/apitest/references.go`).
A test that needs a read cut at that wait, such as one that proves the route defers a mention above an open event, moves the fake to the wait's end once the read has armed it (`cutSinceRead`, `packages/envoy/internal/dispatch/api/tests/graph/references_test.go`).
A test whose server runs on the real clock reads again until the answer is whole (`AwaitHorizonRead`, beside `WholeSinceRead`), under the shared wait alone (`testwait.Until`), with no bound of its own:
it ends at a whole answer or at the shared wait's give-up, and that failure names the database's oldest event writer (`horizonReadReading`, `oldestEventWriter`).
It does not judge which of its reads the horizon held back, because only the wall clock could tell that, and no verdict reads the wall clock.
`WholeSinceRead` and `AwaitHorizonRead` take the read as a function, so each call site keeps its own reader.
The event log route answers through the same horizon (`sinceHorizon`), and `ReadEventLogBehindHorizon` (`packages/envoy/internal/dispatch/api/apitest/events_log.go`) reads its page again with `AwaitHorizonRead`.

A test on the real clock that takes one read as final fails under an event write held past that second.
`TestAnAnsweredAsksPartEdgesAreListedSince` runs on a held fake and reads once (`WholeSinceRead`).

Prove such a test with the horizon held:
hold an event write of the test's own database open with `HoldEventWrite` (`packages/envoy/internal/dispatch/api/apitest/event_horizon_helpers.go`), and call the `release` it returns on a timer longer than `referencesSinceWait`.
`HoldEventWrite` ends the hold only on that release, at the test's first failure or at its end, never on a clock of its own.
A transaction in another database, such as a `psql` loop that runs `select pg_current_xact_id(), pg_sleep(2)`, holds nothing, so it proves nothing.
The re-read (`AwaitHorizonRead`) waits out a hold past `referencesSinceWait` that the timer releases;
a hold the release does not end holds the re-read until the shared wait's give-up, whose failure names the holder.
