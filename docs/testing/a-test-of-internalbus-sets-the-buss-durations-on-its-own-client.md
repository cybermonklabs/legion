# A test of `internal/bus` sets the bus's durations on its own client

A test of `packages/envoy/internal/bus` waits out no duration of the bus's own code that it depends on.
The exceptions below identify supporting real-clock waits and the per-try real-clock bound of `resentWriteWait`.

Each other timer of the bus's own code that a test depends on runs on a clock that the test gives its client, or in `testwait.Bubble` over work with no real I/O.
The test uses `clock.Clock`, which `clocktest` fakes.
A test that needs a timer to expire moves that clock after the code has armed the timer.
The clock options are `WithClock`, `WithDialClock`, `WithStartClock`, `WithKeepClock`, `WithPullClock`, `WithStreamSubjectsRefreshClock`, `WithWindowClock` and `WithPublishAcknowledgementClock`.
`WithClock` also runs the `ConnLockWait` grace for a connection-state read whose context ends (`readWithin`).
The grace stays 100 ms and is independent of an already-ended context.
A connection-only call captures its owning client's clock before the read starts, or the real clock if no client owns it.
A test that needs unanswered reads to end supplies its own stationary fake through `WithClock`.
It witnesses every required grace timer at the fake's current time plus `ConnLockWait` before moving that fake.
A stored-publish row that drives its acknowledgement deadline before its read grace uses separate fakes for those clocks.
A test that releases a held read and needs its answer keeps the clock held until the read answers.

A copied-bucket test keeps the operator's raw connection instead of substituting a bus client to control time.
For a nil-owned handle, each `OpenKeyValue` or `ReadStreamState` operation takes its own `withWaitClock` context.
This fallback reaches only the request bounds in `wrapKeyValue` and `KeyValue.ReadStreamState`.
A nonnil owner always keeps its clock, including its default real clock.
The bound stays `ownBucketReadTimeout()`: ten seconds by default, or the owner's configured value, even when the parent has a later deadline.
`clock.WithShownTimeout` preserves SDK-visible deadlines and parent cancellation and releases the timeout when the request returns.
No opening context or clock is retained on the handle, so a later raw state read needs its own clock-carrying context.
Exported `WrapKeyValue` supplies `context.Background()` and keeps its existing clock selection.
The handle-open proof uses raw `OpenKeyValue`, lets its legacy lookup answer, then holds its modern one-send request so a retry or outer guard cannot hide the request bound.

`WithClock` also runs `firstStreamSubjectsRead`, the initial two-second subjects read of a client that owns no stream, and the later judgement request made by `startRereadLocked`.
Both use `readDeployedSubjectsOnClock`; constructor reads include the foreground constructor and the background hook (`readDeployedSubjectsUntilRead`), whose context still cancels the read.
The judgement's request timeout is `subjectsRereadWait()`, armed only after the worker's `conn.Status()` connection-lock wait returns.
Its join-age timestamp stays before goroutine launch and that lock wait; the request timeout and start, end and gap timestamps use the same captured client clock.
The shared judgement read keeps its allocated sequence and is independent of its callers' cancellation.
`clock.WithShownTimeout` gives a custom clock's context an SDK-visible deadline through `requestsUnder`, preventing nats.go's real `MaxWait` fallback without a conflicting per-call `MaxWait`.
The child is canceled when the read returns.
An omitted or explicit `clock.Real()` keeps the native path without an extra context or timer.
`WithRequestWait` changes the judgement's request timeout and publish join-age threshold, not the independent initial two-second bound.
Periodic and direct reads keep their existing clocks and bounds.

`cmd/listener`'s `TestAPublishWhoseReadOfTheSubjectsGoesUnansweredIsNotRefused` gives its bus client a clock separate from the route's clock.
It keeps `WithRequestWait(0)`, so the judgement request still waits two seconds on that client clock.
After the relay receives the unanswered read, the row witnesses that request deadline and advances only the client clock through it.
The route's budget stays live, and the client clock stays still while the accepted publish waits for its flush.
The row still requires exactly one subjects read, a successful HTTP response and the stored message.

`WithClock` also runs the fresh session-consumer create's remaining reservation budget.
`newFreshSessions` takes that client clock once for both `consumernames.Config.Now` and `CreateTimeout`, using `clock.WithShownTimeout` for a non-real clock.
Names still owns the ten-second `CreateBound` and persisted `CreateWithin`: it subtracts elapsed reservation time before constructing the child, and an exhausted reservation sends nothing.
The child observes parent cancellation and reports a deadline without a separate real-clock fallback timer.
Names cancels the child on return and uses the original parent for adoption and retry.
The same `Now` also drives reservation, retirement and settlement arithmetic; the lifetime and skew policy stay unchanged.
An unset or explicit `clock.Real()` keeps `time.Now` and native `context.WithTimeout`, with no extra wrapper, timer, goroutine or per-create factory closure.

`TestAPublishJudgesItsTransportOnAFreshReadOfTheSubjects` gives its client a stationary `movedAtTheGiveUp(t, clocktest.New(time.Now()))` through `WithClock` before construction.
It still requires the constructor's snapshot before publishing.
`TestASubjectsReadThatStartsAfterTheKeptOneReplacesIt` and `TestAnEnsureKeepsItsSubjectsOverAReadAnsweredBeforeItsUpdate` each supply their own stationary clock in the same way.
Their initial reads use `readDeployedSubjectsOnClock`, without another readiness wait or clock movement.
`freshSubjectsClient` applies `answered` defaults before caller options, with no default client clock.
`TestAPublishsTransportDoesNotWaitOnAnUnansweredSubjectsRead` keeps its omitted request wait, real client clock and `firstStreamSubjectsRead` bound.
`freshSubjectsClientVia` opens its raw admin connection with `rawJetStream(t, uri, nats.FlusherTimeout(UntilGiveUp(t)))` and prepends `WithWriteDeadline(UntilGiveUp(t))` before caller options on its bus client.
`rawJetStream` keeps `testnats.Connect` unchanged when called with no options, and waits for JetStream to answer an account read when raw options are passed.
`streamInfoReads` gives its watcher `nats.FlusherTimeout(UntilGiveUp(t))` beside `nats.Timeout(UntilGiveUp(t))`.

`TestASubjectsReadBegunUnderTheConnectionLockLandsForThePublishThatJoinsIt` supplies its own stationary client clock before construction through `freshSubjectsClientVia`, without `answered` or a request-wait override.
`ConnectLettingRetries` guards custom-clock construction without moving that clock; this row also gives its client `WithConnectTimeout(UntilGiveUp(t))` and `WithWriteDeadline(UntilGiveUp(t))` before construction.
Before moving join age through the unchanged two-second threshold, the row follows the initiating judgement's goroutine descendants until one waits for nats.go's connection lock.
This witnesses either the worker's `Status` wait or the downstream request's lock wait, so it does not require the ordering it tests.
The joining caller uses `clock.WithShownTimeout` on the same fake for its existing `publishBound`, and the fake stays held while the lock is released and the joined read answers.
The correctly ordered request gets its full request budget after the lock wait.

`WithClock` also runs the 250 ms gap between judgements' rereads of the deployed stream's subjects (`streamSubjectsRereadGap`).
The reread's start and end timestamps and both transport-age checks use that same clock.
A test witnesses each gap timer before moving its fake.
A completed reread at a zero-valued fake time still starts the gap.
The periodic subjects refresh keeps its independent `WithStreamSubjectsRefreshClock`.
`WithReconnectErrClock` is not a clock with timers: it takes a function that reads the present, `time.Now` by default.
The throttle of the warning that a failed reconnect attempt logs, and the stall that `HookStall` reports, read that function, so a test gives it the `Now` of a moment it holds (`reconnectErrClock` in the bus's tests) and advances that moment, with no timer to fire.

`TestASupersededRunKeepsNoErrorAndLogsNoWarning` holds a client-local `steppedClock.Now` stationary through `WithReconnectErrClock`, keeping its superseded runs before `RepairGrace`.
`time.Now()` seeds that clock so `hooksDueSince` is nonzero, not unset.
`TestSupersededRunsPastTheRepairGraceRaiseTheStallError` moves its own reporting clock to cover grace expiry.

No clock option reaches `pause(bucketAppliedInterval)` in `start_wait.go`, a 25 ms timer of the bus's own code on the wall clock: the pause between two sends of a request the server left unanswered and between two reads of a stream or bucket a start waits for, such as a raised stream's copies.
A test that drops a send or a read on purpose, such as the dropped-raise row of `TestABucketStartOnAClusterOfThreeMembers` or `TestAStartThatFindsItsBucketSendsTheStreamReadAgain`, waits that pause out, and no verdict reads how long it took.

`resentWriteWait` bounds each send on both the context's clock and the real clock.
The wait is the shorter of a configured positive `WithResentWriteWait` and `RequestTimeout`.
Without a positive setting, the wait is `RequestTimeout`.
Each send ends when the wait passes on either clock, whichever comes first.
This bound ends one try, not the start step or test row.

The real-clock bound can trigger a resend while the client clock stays held.
A fake-clock row can still end the try first by moving its fake after the code arms the timer.
No verdict depends on elapsed duration.
A row that drops a write and needs the real-clock bound to send it again keeps that bound, its shorter `WithResentWriteWait` included, whatever its clock.
Such a row requires at least one resend and no exact number of tries, and it must not set `WithoutRealClockBound`.
Every other row whose verdict the real-clock bound could change sets `WithoutRealClockBound` on the context it passes, whether it moves its clock or not.
Such a row counts tries, reads a deadline, moves its fake only after another fact, or drops no write and compares its requests exactly.
`WithoutRealClockBound` turns the real-clock bound off on a clock other than the real one, so only the row's own move, an answer or the give-up ends a try.
Without it, a stall of the wall clock between a send and the row's move lets the real-clock bound end the try, and the row then counts a send or reads a deadline that correct code does not make.
A test outside `internal/bus` whose row opens a bucket through the bus follows the same rule with `bus.WithoutRealClockBound`, as `TestAKnownBucketCreateSentAgainWaitsTheOpenWait` in `internal/session` does.

No clock reaches a timer that nats.go runs itself.
The test sets such a timer short on its own client, or gives it the test's own give-up, only where no verdict reads how long the timer took.
Examples of shortened timers are `WithReconnectWait` for the 1 s `ReconnectWait`, `WithRequestWait` for the 10 s request wait, and `WithSilentCutPingInterval` for the pings of `WithSilentCutDetection`.
A test that needs nats.go to redial soon gives `WithReconnectWait` the package's short wait by default, `shortReconnectWait` (`bus.ShortReconnectWait` in package `bus_test`), and waits for the reconnect it needs.
Some rows give their own client 5 ms or 10 ms instead (`keeper_test.go`, `stream_cap_reconnect_test.go`, `stream_flap_request_test.go`, `stream_generation_test.go`).
Each of those values is set on that one client, and no verdict of those rows reads how long a reconnect took.

Synchronous stored publishes pass `nats.RetryAttempts(0)` after the caller's options on every send.
The SDK's default `PublishMsg` retry loop therefore does not run on that path.
The bus owns resends through `sentAgainWhileNoStream`, including the stream and assignment reads and `pause(noStreamPause(...))`.
The SDK retry defaults do not describe those waits or supply an exception for them.

`TestAPublishBeforeTheFirstConnectionFailsWithinItsOwnDeadline` keeps its later client's fake and acknowledgement fake stationary while the first connection's stream reconciliation may still run.
Its real `pause(noStreamPause(...))`, `STREAM.INFO` and conditional `STREAM.NAMES` classification limits, and their real elapsed measurements and adaptive limits are unasserted supporting operations.
The pause is foreground work whose completion a later publish may need, not a detached tail.
An answer or abandonment of either classification read can change whether that publish retries internally or returns its no-stream answer.
`nearEnd` reads the shared caller deadline and its existing 100 ms margin, not the held fake acknowledgement deadline.
The first publish still must fail while the server is down with `context.DeadlineExceeded` and a retained deadline-exceeded acknowledgement context.
The later shared wait requires a successful publish, but asserts no pause duration, retry count, read expiry, intermediate error, `Resent` or margin boundary.
Real delays can consume that guard; these operations are not fake-owned, unreachable, observed-expired or proven expiry-independent.
This distinction covers only this root and these operations, not direct retry tests or other callers.

The no-stream retry spans of `writtenOn` and `writtenWithin`, their retry-send bounds and `pause(noStreamPause(...))` stay on the time package's clock.
They do not follow the owning client's `WithClock`.
`TestABoundWriteNoStreamTakesStopsAtTheResendLimitUnderALongCaller` creates its real bucket outside `testwait.Bubble`.
Its setup client takes its own `answered` options, stationary `WithClock` and positive `WithWriteDeadline(UntilGiveUp(t))`.
Inside each bubble, its copied handle has no owner, and every send and stream read is scripted.
`limitedRead` uses `Bounded` with a nil connection, and the stream callback returns no error, so no connection wait or `STREAM.NAMES` lookup performs I/O.
All assertion timestamps come from inside the bubble.
The row keeps its first-send and retry deadline identities, original no-deadline caller, no-stream error, live caller, read check and one-or-two-send policy.

The first send of `writtenWithin` keeps its caller's deadline less `noStreamMargin` on the real clock.
On a non-real owning client clock, that same bound also ends when its remaining duration passes on the client's clock.
The context still reports the original real deadline, even when the client clock uses another epoch.
A real client adds no context, timer or goroutine, and a caller without a deadline still reaches the first send unchanged.
The retry span and error classification do not change.

`TestABoundWriteAnsweredAfterTheResendLimitButInsideItsCallersDeadlineIsStored` retains real NATS and proxy I/O and the production-default `noStreamWait`.
Its bucket client takes `answered`, a stationary `movedAtTheGiveUp` fake through `WithClock`, and `WithWriteDeadline(UntilGiveUp(t))`.
Its independent raw observer takes `nats.FlusherTimeout(UntilGiveUp(t))` before construction and `testnats.MaxWait(t)` on its legacy context.
The caller keeps its long real deadline, and the observer must see the stored value while the proxy holds its acknowledgement.
Before moving the client clock through `RequestTimeout + time.Second`, the row witnesses a distinct first-send bound after that move and no later than the caller's bound.
The arm witness accounts separately for an optional connection-life check at `lifeCheckEvery`.
That check only reads the live connection, and its next period falls beyond the move.
After the move, the caller must still be live, the first-send bound must remain armed, and the write must still await its held acknowledgement.
Only then does the row release the proxy and require the successful acknowledgement and final stored value.

The connect timeout (`Options.Timeout`) defaults to `connectTimeout` (5 s) on a bus connection, or nats.go's `DefaultTimeout` (2 s) on a raw connection.
It runs on the real clock and can end a dial or handshake on correct code.
A row whose verdict it could change counts only facts the timeout cannot change, not an exact number of dials or requests.
Those facts include connections that sent the server a request, open tunnels, and the first dial closed with the last relayed.
A row that counts admitted connections gives its connection the test's own give-up.
The handshake can time out after the server admits CONNECT but before the client reads PONG.
A row that reads exactly one reconnect, or holds a handshake, gives its connection the test's own give-up with `testnats.OwnConnectTimeout` for an existing connection, `WithConnectTimeout` for a bus client's first and fresh recovery or replacement connections, or `nats.Timeout(UntilGiveUp(t))` when creating a raw connection.
`WithConnectTimeout` also sets the direct and SOCKS5 dial bounds and applies to `Dial`; a shorter caller deadline still wins.
Set `WithConnectTimeout` before constructing the client or calling `Dial` to own the initial direct or SOCKS5 dial and handshake.
`testnats.OwnConnectTimeout` changes only later handshake attempts on an existing connection.

These clients receive `WithConnectTimeout(UntilGiveUp(t))` in their constructor options, before the initial dial and native handshake:

- `TestAConsumerCallLostWithItsConnectionFailsAtTheReconnect`: its stream owner and session-consumers client.

- `TestAPublishsTransportDoesNotWaitOnAnUnansweredSubjectsRead`: its direct `freshSubjectsClientVia` client.

- `TestAnAdHocPublishNATSDeniesReturnsTheDenial`: its authenticated client.

- `TestAPublishWhoseContextEndsInItsLockWaitPublishesNothing`: its `heldHandshakeClient` client.

The stopped-dial row, `TestARecoveryStoppedMidDialInstallsNothingAndLogsNoError`, sets `WithConnectTimeout` to its give-up and always awaits the abandoned connection's close callbacks before reading its error log.

`heldHandshakeClient` prepends `WithWriteDeadline(UntilGiveUp(t))` before caller options on its own client.
That client needs its setup, live confirmation and reconnect-work writes answered, rather than ended by nats.go's default one-minute socket write bound.
`WithClock` does not reach that real-clock bound.
`UntilGiveUp(t)` samples the shared wait's remaining duration once, and nats.go applies that duration afresh before each write.
In a bounded run, this keeps the native deadline from ending a write before the shared give-up.
`UntilGiveUp(t)` supplies its positive 24-hour fallback under `-timeout 0`.

Caller options remain later, so an explicit `WithWriteDeadline` still wins, including zero, which keeps the native default minute.
All caller-supplied clocks remain unchanged.
This ownership changes neither `answered` nor production defaults.
Tests of the native write bound and omitted or zero option values use their own constructors.

nats.go's `timeoutWriter` uses `time.Now()` and the socket's `SetWriteDeadline`, not the bus's `WithClock`.

The deterministic frozen-write test retains its `/attempt-1` case identifier for test-inventory readers, without retrying.
The parallel parent runs that child once, with the complete fixture, captured test values, worker state, cleanup and real-I/O assertions owned by the child.
The child does not call `Parallel`.
Its setup flush uses `clock.WithShownDeadline` over the captured shared-wait context because nats.go requires a reported deadline.
That view arms nothing and preserves cancellation; the relay and native sockets still use the original context, with no setup deadline under `-timeout 0`.

The direct ad-hoc and connection-name class sets the same positive `WithWriteDeadline(UntilGiveUp(t))` before construction on these six handles:

- `TestAnAdHocTopicIsPublishedOverCoreNATSAndReachesItsSubscriber`: its stream-owning client.

- `TestAnAdHocPublishNATSDeniesReturnsTheDenial`: its authenticated non-owning client.

- `TestTheConnectionNameTheServerSeesEndsWithTheBuild`: its named `Connect`, unnamed `Connect` and raw `Dial` handles.

- `TestARequiredModeListenersNameEndsWithTheSuffixAndNamesItsBuild`: its companion named client.

The same shared-give-up sampling and positive `-timeout 0` fallback apply to each handle.
These options cover native writes from construction through cleanup, including the denial row's initial subjects read and both publishes.
The successful ad-hoc row's raw subscriber remains a separate fixture, not one of these six handles.
The raw `Dial` receives the option directly.
`answered` still sets no native write deadline.

The pure naming control, `TestAConnectionOfABuildThatHoldsNoCommitNamesNoBuild`, opens no socket and stays unchanged.
Production defaults and omitted or nonpositive `WithWriteDeadline` behavior stay unchanged.
Native-bound and default-option tests keep their existing constructors and assertions.
This class is not a census of every default writer in the module.

`WithDrainTimeout` sets nats.go's connection-drain timeout on the client's first and fresh replacement connections, and on `Dial`'s connection.
Omitted, zero and negative values keep nats.go's 30-second default.
No deployment sets this option, and no caller outside a test may pass it.
A row sets `WithDrainTimeout(UntilGiveUp(t))` when it constructs its client.
That samples the shared wait's remaining duration once, so the shared wait gives up before the library drain deadline.
Under `-timeout 0`, the same helper supplies its positive 24-hour fallback rather than restoring the library default.
The bus's independent outer `Drain` deadline remains on its client's clock.
These are the only rows that set the option:

- `TestADrainEndsTheKVWatchersBeforeTheConnection/consumer_present`

- `TestADrainEndsTheKVWatchersBeforeTheConnection/consumer_already_gone`

- `TestADrainsDeadlineRunsOnItsClientsClock/the_connection's_drain`

- `TestDrainKeepsAConnectionThatReconnectedBeforeIt`

- `TestDrainEndsWhenTheConnectionClosesWhileNATSDrainsIt`

- `TestDrainLetsTheDeliveriesOfABindEndingAfterTheStopFinish/after_Drain_has_taken_its_last`

- `TestADrainHookWaitingOnAReadOfItsStreamHoldsBackNoOtherHook`

The connection-drain row of `TestADrainsDeadlineRunsOnItsClientsClock` still ends at the outer deadline on its fake clock.

No option sets the flush of a subscription's drain: nats.go's `checkDrained` flushes with its own fixed 10 s (`nc.Flush()`, nats.go v1.55.0 `nats.go:5516` and `:6162-6164`).
The rows whose verdict needs that flush to end, `TestAReleaseAfterNatsDrainDroppedTheInboxReportsTheLostDelivery` and `TestAReleaseOnALinkThatStopsAnsweringEndsAtTheDrainsOwnBound`, wait it out through `testwait`, and no verdict reads how long it took.

These two watcher-drain rows keep the fixed final connection-drain flush:

- `TestADrainEndsTheKVWatchersBeforeTheConnection/consumer_present`

- `TestADrainEndsTheKVWatchersBeforeTheConnection/consumer_already_gone`

In nats.go v1.55.0, `drainConnection` calls `nc.FlushTimeout(5 * time.Second)` after draining its subscriptions.
No option reaches that fixed five-second flush.

These four rows keep the fixed watcher-delete wait:

- `TestADrainEndsTheKVWatchersBeforeTheConnection/consumer_present`

- `TestADrainEndsTheKVWatchersBeforeTheConnection/consumer_already_gone`

- `TestADrainHookLosingTheConnectionWarns/the_link_drops_with_the_delete_in_flight`

- `TestAStuckDeliveryStillEndsTheKVWatchers`

In nats.go v1.55.0, `legacyJetStream()` builds the push context without `MaxWait`.
`watcher.Stop` calls `Unsubscribe`, then `deleteConsumer`, then `DeleteConsumer` without options.
`getJSContextOpts` therefore uses the five-second `defaultRequestWait`.
The bus's `WithRequestWait` does not reach that context.
These exceptions cover only the specified waits in the named rows.
They change no log, consumer-state, fake-clock or error assertion, and no verdict reads elapsed time.
A real-clock read may seed a row's fake clock, but the row still judges its drain on that fake.
Errors of these five-second operations remain visible to the original assertions and are not suppressed or retried.
On a nats.go upgrade, re-read these paths.
These exceptions add no check.

`TestADrainHookWaitingOnAReadOfItsStreamHoldsBackNoOtherHook` separately keeps three fixed nats.go v1.55.0 waits.
Its watcher deletes follow `watcher.Stop` through `deleteConsumer` to legacy `DeleteConsumer`, whose request waits five seconds because `legacyJetStream` supplies no `MaxWait`.
Its response-mux subscription drains through `checkDrained`, `nc.Flush()` and `FlushTimeout(10 * time.Second)`.
Its final connection flush is `drainConnection`'s `FlushTimeout(5 * time.Second)` before Close.
The response-mux flush discards its error, so expiry of that ten-second wait need not fail the row.
The watcher-delete and final-flush errors remain visible to the no-WARN/ERROR oracle; a nil `Drain` return alone is insufficient.
The client's fake stays stationary, including at the shared give-up, and owns the outer Drain deadline.
The original consumer-disappearance, concurrent-hook, read-release and hook-before-native-drain assertions, end counts and both worker joins stay in place.
No verdict reads elapsed time, and none of these errors is suppressed or retried to obtain a pass.
This permission covers only these three waits in this row, not the conditional pending-message poll, SDK liveness/reset, inactive deletion or other setup and retry paths.
Configurable native limits and watcher and keeper clocks keep their separate ownership and source records.
Re-read the scenario and SDK paths when the dependency changes.

The same concurrent-hook row keeps two unasserted native protocol mechanisms at their defaults.
In nats.go v1.55.0, `scheduleHeartbeatCheck` and `activityCheck` use the ordered consumer's five-second heartbeat and ten-second activity check.
`tryResetOrderedConsumer` and `resetOrderedConsumer` can recreate consumers and start unjoined deletes; their legacy create/delete requests keep the private five-second default selected through `getJSContextOpts`.
Some reset timeout and availability errors return silently, so the clean-log assertion is not observation of every outcome.
The embedded nats-server v2.15.1 fixture uses `updateInactiveThreshold` and `updateDeliveryInterest` to arm `deleteNotActive` after delivery interest is lost, followed by local deletion.
Its unset ephemeral threshold is five seconds plus 100–999 ms of jitter.
These state/error paths can affect the consumer and no-WARN/ERROR assertions; they are neither test-clock-owned nor proven unreachable or expiry-independent.
Every original input, assertion and join remains, and the client fake stays stationary even at give-up.
A failure is investigated at its cause, not retried until green, skipped, quarantined, filtered or hidden by a downgraded warning.
No heartbeat, activity interval or server threshold is changed to steady the row.
A warning caused solely by prior server deletion needs product-handling analysis, not an assumed benign-error exception.
The separate conditional 100 ms `checkDrained` pending-message sleep stays unchanged as unasserted native fact polling, not an expiring bound or a joined worker.
Re-read these two mechanisms on either dependency's upgrade; they introduce no new check or permission for another timer or test.

`rowWait` supplies SDK-facing fact waits with the lifetime of `testwait.Context`.
Its `clock.WithShownDeadline` view satisfies SDK deadline reads without adding another timer under `-timeout 0`.
Capturing that context on the owning test goroutine keeps cleanup registration out of workers and escaping callbacks.
The caller-deadline propagation test uses a representable, nonarming deadline input under `-timeout 0`, because adding an hour to the SDK view's maximum horizon can overflow.
That input is not a separate hang guard.

The bare clients in `newKeeperPassRow` and `TestAnEnsureHookAcrossAReconnectDecidesNothingOnTheEmptyVersion` have stationary client clocks and explicit test-owned step/start guards, including under `-timeout 0`.
The keeper's stepped `reconnectErrClock` remains separate: advancing a grant backoff must not expire its step guard.

A client whose requests, start, bucket reads, core subscriptions and stored writes the test needs answered takes its waits through `answered` (`bus.Answered`).
With a test give-up, `answered` samples the time left once for its request wait, start guard, bucket-read bound and core subscription-confirmation wait.
Each later call reuses that duration, so it can run past the original give-up.
It also supplies an acknowledgement fake whose moment stands still, wrapped by `movedAtTheGiveUp` (`bus.MovedAtTheGiveUp`).
It also supplies a pull fake of its own whose moment stands still, wrapped by `movedAtTheGiveUp`, on which a session consumer pull times its stall.
At the give-up, `movedAtTheGiveUp` marks the test failed.
It then moves each fake through the deadlines armed on it at that moment, up to the last one.
This ends stored acknowledgement waits that are pending on the acknowledgement fake.
It also ends a pull's stall wait that is pending on the pull fake.
With no deadline armed, it moves nothing.
Under `-timeout 0`, `answered` sets none of these options, so the client keeps the bus's waits, guard and acknowledgement clock, and the real pull clock.

`answered` leaves `WithWindowClock` unset.
A fresh window's first pin arms `windowTime().WithTimeout` before checking the connection, even when the connection is ready.
With a nil window deadline, `pinToSend` gives `pinFirst` the five-second `publishAcknowledgementTimeout`.
Neither `WithClock`, the acknowledgement clock nor an explicit `RequestOptions.Timeout` configures that window clock.
For an incidental first pin, a row supplies an independent stationary window fake through its client's constructor options: `WithWindowClock(movedAtTheGiveUp(t, clocktest.New(time.Now())))`.
The row constructs that window-only fake on the test goroutine before starting an abandonable worker.
It keeps acknowledgement, read-grace and client clocks separate, with their existing movements unchanged.
Seeding the window fake with `time.Now()` keeps literal past window deadlines in the past.

This local option covers incidental pins in async-send, spent-flush, held-handshake Request, permission-window, clustered retry and window-Request tests without changing a helper default.
Both the denied and granted clients in a permission-window row get separate window fakes.
`TestARequestAnswersUnavailableOnceItsWindowsLifeEndsBeforeTheClientHearsOfTheLoss` and `TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage` follow the same rule.
Window fakes supplied this way stand still until the shared give-up because these rows need no first-pin expiry.
They keep their acknowledgement options and explicit or nil window deadlines.
The life-loss row also keeps its day-long Request timeout.
A configured window clock also runs confirmation-flush timeouts through `flushWithin`, so a healthy flush still needs the server's answer rather than a clock move.
The denied-window Request and full-stream Request still use their real Request deadlines for confirmation flush.
Their separate window fakes hold the first pin, not that cutoff; an elapsed flush marks unconfirmed while the server's denial or refusal can still answer.
Rows that assert a window or flush deadline keep their existing arm witnesses and clock movements.
`TestASpentFlushWindowKeepsItsText` constructs its client through `ConnectLettingRetries` with `answered`, a stationary `WithClock`, `WithWriteDeadline(UntilGiveUp(t))`, and a separate stationary `WithWindowClock`.
`TestAFlushKeepsItsTimeoutDistinctFromItsCallersEnd` passes its own stationary `WithClock` and `WithWriteDeadline(UntilGiveUp(t))` beside its driven `WithWindowClock` fake.
`TestEveryDeniedRequestOfOneWindowNamesItsOwnSubject` keeps its real-clock caller exception: it supplies no window clock, and that exception covers no other permission row.

`windowWithAnotherStream` configures only the clients of `TestAWindowSendAnotherStreamWouldStoreIsNotAcknowledged` and `TestAWindowRequestAnotherStreamWouldStoreAnswersAnError`.
Each gets a stationary `WithClock` fake for its initial subjects read and a separate stationary `WithWindowClock` fake for its first pin, both wrapped by `MovedAtTheGiveUp`.
In a bounded run, `Answered` supplies another stationary fake for the publish acknowledgement or Request timeout.
`ConnectLettingRetries` bounds the constructor without moving any clock.
The bus client takes `WithWriteDeadline(UntilGiveUp(t))`, and the raw admin takes `nats.FlusherTimeout(UntilGiveUp(t))` before connecting and `testnats.MaxWait(t)` on its JetStream context.
Both forms still require the expected-stream mismatch naming `ENVOY_NOTIFICATIONS` and an answered read showing zero messages in the other stream.

`TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt` gives its owning client `answered` options, a stationary `movedAtTheGiveUp` fake through `WithClock`, and `WithWriteDeadline(UntilGiveUp(t))` before construction through `ConnectLettingRetries`.
The client clock holds both the outer Publish bound and the ended-context max-payload read's `ConnLockWait` grace; in a bounded run, `answered` holds the stored-publish bound on its separate acknowledgement fake.
Neither clock moves to obtain a refusal.
Its unconnected-client control uses `testport.Refused(t)`, which holds a port that never listens, so the client still never connects.
`TestTooLargeToPublishRefusesNothingWithoutAnAnsweredLimitRead` keeps its own grace fake, arm witness and exact move, and its held-lock and free-lock assertions.

`TestAResumeRecordWhoseConnectionClosedUnderItIsSentAgainAndStoredOnce` gives its stream owner and session-consumers client options through separate calls to `answered`.
In a bounded run, the owner's stationary acknowledgement fake covers the later control write, and the session-consumers client's own fake covers the retried resume write and later resume record.
The row advances neither acknowledgement clock.

`TestOnlyAConsumerRequestTheServerAnsweredIsRecorded` and `TestDeleteAnsweredReportsOnlyRepliesToItsOwnOperation` use `sessionConsumersForReplies` for their fixed branches and `freshSessionConsumersForReplies` only for their already-fresh branches.
Both adapters use `sessionConsumersOnStreamWith`, the single construction body behind the live zero-option `sessionConsumersOnStream` convenience.
Owner and consumers receive separate `answered` calls and separate option profiles, and consumers still pass the qualified `ConnectSessionConsumers` server-version check and retain `ackWait = pastTheDeadline(t)`.
Each eligible handle gets its own stationary client clock, window clock and acknowledgement clock before construction.
The client clock owns setup guards, stream-state reads and fresh-create reservations; the acknowledgement clock owns resume-floor writes.
`consumerReplyOptions` sets the independent window and acknowledgement clocks and `WithWriteDeadline(UntilGiveUp(t))`.
The window clock selects `FlushWithContext` in `flushWithin` for these ordinary confirmed requests too, so a caller or create-child cancellation can end a withheld-PONG wait when the connection lock is available.
This does not change production's default `FlushTimeout` path or make every SDK connection-lock wait cancellable.
The separate read-lock grace and worker-lifetime rules still apply.

The fresh adapter adds fresh mode only to consumers and configures the raw bucket connection with `nats.FlusherTimeout(UntilGiveUp(t))` before connecting.
It creates the bucket with `testnats.Context(t)`.
All operation contexts in these two roots also use that shared shown context, with the concurrent branch retaining its explicit derived cancellation and both goroutine joins.
The shown deadline prevents selection-store, consumer-request and modern SDK no-deadline fallbacks, including under `-timeout 0`.
Explicit acknowledgement and window options also remain set under `-timeout 0`, when `answered` supplies none.
The native write spans retain `UntilGiveUp`'s positive one-day fallback there.

The denied branches use internal-package `grantedClientWith`, the same authenticated construction body behind the live zero-option `grantedClient` convenience.
The supplied client clock remains separate from `consumerReplyOptions`' window and acknowledgement clocks.
Grant subjects, seed-only environment and cleanup remain the original helper's; client options are a separate argument from `allow ...string`.
Omitted options on either shared fixture add no client clock, window clock or native write setting, and keep the existing `answered` behavior.
The excluded fresh fixture and external-package granted fixture do not change.

`TestListedSessionConsumersReadPastAPageWhoseConsumersAreAllMissing` uses `consumerReplyOptions` and its own stationary client clock before constructing the qualified consumer handle.
Its stand-in server's raw connection has a give-up-owned native write span, and both subscription setup and the paged read use the shared shown context.
These contexts keep the SDK's deadline requirement satisfied under `-timeout 0`; no page, offset, missing/offline or duplicate-record assertion changes.

`storedOn` and `newestMsgID` verify the resume records through independent raw connections, each with `conn.JetStream(testnats.MaxWait(t))`.
`testnats.MaxWait(t)` sets each context's native request wait to the test's shared give-up span, with its existing fallback under `-timeout 0`; the bus clients' `answered` options do not configure these raw connections.

Setup starts follow the same rule as the call under test.
`setUpJetStream` returns a connection owned by a client built with `answered`, with no credential but what the URL carries.
`EnsureKeyValue` and `SetKeyValueMaxAge` find that client through `clientOwning` and use its guard, not a guard carried by their context.
The setup client's read limits stay on the real clock, and its guard uses the test's give-up span.
`clockedJetStream` instead gives its client the fake the row owns and moves.
A test that builds a `Client` struct itself copies the start guard as well as the request wait from `parseConnectOptions(answered(t))`.
For a direct `ensureStreamWithConfig` call, `answeredStart` puts the give-up span on its context with `withStartGuard`, keeping the context's clock and deadline.
A direct `keepStream` pass takes a context ending at the test's give-up (`testwait.Context`); `keepStream` itself arms no start guard.
A context shared by a direct start and keeper pass carries both that deadline and `answeredStart`'s guard.
Under `-timeout 0`, `answeredStart` leaves the bus's own guard in place.
A row that tests a bound itself keeps that bound, and a row that owns a fake keeps its clock.

The first four `TestKeyValueWithin*` roots give their `withinBucket` clients `answered` options, a stationary `movedAtTheGiveUp(t, clocktest.New(time.Now()))` through `WithClock`, and `WithWriteDeadline(UntilGiveUp(t))`.
`liveBucket` gives the same options, plus `WithStreamMessageReads`, to its own client for its four marker-read and cancellation callers.
`TestABoundCreateOnAClientWithStreamMessageReadsSendsNoDirectGet` gives its bucket client those options too.
`TestDeleteAtReturnsItsFailedLeaderReadAndDoesNotDelete` passes its own stationary client clock and positive native write deadline through `leaderReadBucket`, after that helper's `answered` defaults.
These setup clocks are independent of caller-deadline clocks and stand still until the shared give-up.
The options are made on the owning test goroutine before `ConnectLettingRetries` constructs the client.

`withinBucket` forwards caller options unchanged and applies only a positive configured request wait to its raw legacy context with `nats.MaxWait`.
It adds no `answered` defaults, client clock or native write deadline.
Omission therefore keeps the raw legacy five-second wait, real client clock, native one-minute write bound and default retry limit; the retry-limit root supplies its own setup profile instead.
`leaderReadBucket` still applies `answered` and `testnats.MaxWait(t)` by default; its caller options come last, and omission keeps its real client clock and native write bound.

The watchers of `TestKeyValueWithinWithStreamMessageReadsSendsNoDirectGet` and `TestABoundCreateOnAClientWithStreamMessageReadsSendsNoDirectGet` each get their own `answered` options, independent stationary `WithClock` and positive `WithWriteDeadline(UntilGiveUp(t))` before construction.
Both confirm their subscriptions with `FlushWithContext(testnats.Context(t))`, which shows the shared deadline even under `-timeout 0`.
The bound-create watcher's independent raw legacy verification context takes `testnats.MaxWait(t)` too; its bus clock does not configure that context.

Required modern KV answers in these rows use `clock.WithShownDeadline(testwait.Context(t))`, with the release deferred on the owning test goroutine.
This includes successful and refused writes, the failed-leader-read delete, and final reads through `WatchHandle`; `answered` and `WithClock` alone do not suppress modern JetStream's separate five-second fallback for a context without a deadline.
The cancel-after-marker caller derives from that shared shown context, while its verification read uses the still-live parent.
The already-cancelled no-write caller and hour-long cancel caller keep their original contexts.

`TestABoundCreatesMarkerReadTakesTheCallersContext` constructs its own `withinBucket` client with the same options and captures that client's fake.
Its caller deadline uses `UntilGiveUp(t)` without an added margin, and a result at or after the read's reported real deadline cannot pass.
After witnessing the held marker read and an armed client-clock deadline, the row moves only that client clock.
Before that real deadline, the read must report `context.DeadlineExceeded`, the caller must remain live and the Create must retain its `nats.ErrKeyExists` and CAS-conflict result.
The parallel row also keeps the single-read, nonnil-context and reported-deadline assertions; failure cleanup releases the held read and joins the Create worker.

`lostStreamRead` constructs its stream owner with a separate stationary `movedAtTheGiveUp(t, clocktest.New(time.Now()))` through `WithClock`.
The owner's setup start and read bounds run on that clock.
`ConnectLettingRetries` bounds that custom-clock constructor by the shared wait without moving the clock.
The consumers' existing fake still runs that client's lost read, overlap and subjects refresh.
The rows move only the consumers' clock through the overlap, not the owner's setup clock.

`TestALostRequestFailsAtTheReconnectWhileEveryConnectionLineIsHeld` keeps its logger held from construction.
Its setup uses a client-owned `WithClock` fake wrapped by `movedAtTheGiveUp` and a `WithoutRealClockBound` context.
It gives the client's `WithWriteDeadline` and `WithConnectTimeout` the shared give-up too.
In a bounded run, those timers cannot end setup before the shared wait gives up.
The connection loss and reconnect timing assertions still use the real clock.

`waitForAckPending` and `waitForAckFloor` each create their own `clock.WithShownDeadline(testwait.Context(t))` before polling.
Each helper defers the returned release function and uses that context for every `SessionConsumers.Info` call.
In fresh mode, the reported deadline prevents `consumernames.KVStore.bound` from adding its five-second default.
The wrapper preserves the shared wait's cancellation and reports a deadline under `-timeout 0` without arming a timer.

`WithCoreSendAnswerWait` sets only one client's subscription-confirmation flush wait in `sendCore`, in place of `coreSendAnswerWait`'s two seconds.
Zero or less keeps two seconds.
It changes no other flush, request or publish-window bound.
No deployment sets this option.
Production keeps two seconds.

The core-publish window follows the client's clock (`WithClock`).
With a fake client clock, the window also ends its confirmation flush on that clock.
This lets a test that needs a publish answered hold both bounds while it checks another property.

A test on the real clock sets `WithCorePublishWait(UntilGiveUp(t))` when it needs a core publish answered.
This sets the publish budget to the time left when the option is made, instead of `publishBound`'s 5 s.
A later publish reuses that duration, not the original absolute give-up.
No deployment sets this option.

An option that sets a duration of the bus's own code, such as `WithKeepInterval` or `WithStreamSubjectsRefresh`, is not a way to shorten a wait: the test moves the timer's clock.

Each of these goes through the options of one client, never through a variable of the package.
So no duration keeps a test from running beside the others, and each test calls `t.Parallel()` first or says why not, as "[A test in a package whose tests run beside each other](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other)" asks and `TestEveryTestCallsParallelOrSaysWhyNot` checks.
A `natslive` file of the package follows the same rule.
