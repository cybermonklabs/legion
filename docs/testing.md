# Testing

Rules for this repository's tests that the code under test does not show.

Add a testing rule in a new file under [`docs/testing/`](testing/), rather than in this index.

Each heading below is a section this file held before its rules moved to files of their own.
The heading stays so that a link to its anchor still lands here, and the line under it opens the rule.

## The fixtures a test takes rather than copies

Moved to [`docs/testing/the-fixtures-a-test-takes-rather-than-copies.md`](testing/the-fixtures-a-test-takes-rather-than-copies.md#the-fixtures-a-test-takes-rather-than-copies).

## A test database's teardown waits for its binary

Moved to [`docs/testing/a-test-databases-teardown-waits-for-its-binary.md`](testing/a-test-databases-teardown-waits-for-its-binary.md#a-test-databases-teardown-waits-for-its-binary).

## Bun tests

Moved to [`docs/testing/bun-tests.md`](testing/bun-tests.md#bun-tests).

## Which bun tests a CI job ran

Moved to [`docs/testing/which-bun-tests-a-ci-job-ran.md`](testing/which-bun-tests-a-ci-job-ran.md#which-bun-tests-a-ci-job-ran).

## A Bun test waits for its fact, and its command sets its one guard

Moved to [`docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md`](testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md#a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard).

## A test that looks for a process it started

Moved to [`docs/testing/a-test-that-looks-for-a-process-it-started.md`](testing/a-test-that-looks-for-a-process-it-started.md#a-test-that-looks-for-a-process-it-started).

## A Go test that starts a copy of its own test binary

Moved to [`docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md`](testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md#a-go-test-that-starts-a-copy-of-its-own-test-binary).

## The act rule of a Dispatch unit test

Moved to [`docs/testing/the-act-rule-of-a-dispatch-unit-test.md`](testing/the-act-rule-of-a-dispatch-unit-test.md#the-act-rule-of-a-dispatch-unit-test).

## A Dispatch unit test runs in random order

Moved to [`docs/testing/a-dispatch-unit-test-runs-in-random-order.md`](testing/a-dispatch-unit-test-runs-in-random-order.md#a-dispatch-unit-test-runs-in-random-order).

## A Dispatch browser row

Moved to [`docs/testing/a-dispatch-browser-row.md`](testing/a-dispatch-browser-row.md#a-dispatch-browser-row).

## Unix sockets in Go tests

Moved to [`docs/testing/unix-sockets-in-go-tests.md`](testing/unix-sockets-in-go-tests.md#unix-sockets-in-go-tests).

## A test in a package whose tests run beside each other

Moved to [`docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md`](testing/a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other).

## A test in `internal/dispatch/api`, `internal/dispatch/docs` or the daemon's `internal/intake` runs beside the others

Moved to [`docs/testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md`](testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md#a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others).

## A test in a daemon package that states the rule runs beside the others

Moved to [`docs/testing/a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others.md`](testing/a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others.md#a-test-in-a-daemon-package-that-states-the-rule-runs-beside-the-others).

## A test in the broker's `requests`, `api` or `cmd/cipherd` package runs beside the others

Moved to [`docs/testing/a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others.md`](testing/a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others.md#a-test-in-the-brokers-requests-api-or-cmdcipherd-package-runs-beside-the-others).

## A test in `packages/daemon/internal/workspace` keeps its runner's state local

Moved to [`docs/testing/a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local.md`](testing/a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local.md#a-test-in-packagesdaemoninternalworkspace-keeps-its-runners-state-local).

## A daemon test writes a file it then executes with `internal/execfile`

Moved to [`docs/testing/a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile.md`](testing/a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile.md#a-daemon-test-writes-a-file-it-then-executes-with-internalexecfile).

## A test in `packages/daemon/internal/runtime/sandbox` runs beside the others

Moved to [`docs/testing/a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others.md`](testing/a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others.md#a-test-in-packagesdaemoninternalruntimesandbox-runs-beside-the-others).

## A test in Dispatch's smaller packages runs beside the others

Moved to [`docs/testing/a-test-in-dispatchs-smaller-packages-runs-beside-the-others.md`](testing/a-test-in-dispatchs-smaller-packages-runs-beside-the-others.md#a-test-in-dispatchs-smaller-packages-runs-beside-the-others).

## A test in `packages/envoy/internal/store` runs beside the others

Every top-level test of `packages/envoy/internal/store` calls `t.Parallel()` as its first
statement, or says on its first line, in a `// Not parallel:` comment, why it cannot: it changes
something the whole test process shares (the environment, the default logger, a package variable,
the GC, goroutine counts), or it holds a wall-clock span that the parallel tests' load could make it
miss, which the comment names.
A subtest with a server, an account and a registry of its own calls `t.Parallel()` too.
Subtests that share one fixture run in order, and a `// Sequential:` comment
above each `t.Run` names the fixture they share.
Nothing checks the marker in this package.

Each test owns what it uses.
The package's tests share one NATS server per test binary
(`testnats.Main` in `TestMain`), and each test that asks takes an account of its own on it, so
`TestMain` declares `testnats.Accounts(1024)`: the package runs more test and subtest names than
the server's 256 first accounts, and a reload for more accounts holds every client of the server
while the parallel tests run.
A test that needs a server of its own starts one
(`kvchunktest.SmallPayloadNATS`, `startRoleScanServer`), and no test names a fixed port.

A test that reads log lines reads a logger of its own: it passes `WithLogger` to `Open`, sets
`Registry.log` on a registry it builds without `Open`, or gives a watcher it builds
`kvwatch.WithLogger` (`ownLogs`, `ownJSONLogs`).
It never replaces the default logger.
An absence
check reads a logger that every source of the line it says is absent writes to.

A wait for a fact goes through `internal/testwait` (`Until`, `Receive`, `Context`), whose only
bound is the test binary's deadline less its margin, and the package's own waits (`waitFor`,
`waitForMatches`, `waitForHeld`) are built on it.
No test or helper sets a timeout of its own: a
request, a flush or a JetStream context the test waits on takes `testwait.Context(t)`,
`testnats.Context(t)` or `testnats.MaxWait(t)`, and a seeded connection takes
`testnats.AwaitConnectSeed` in place of `ConnectSeed`.
A request deadline that is the input of a
case, whose end the code under test answers, is made on the test's fake clock
(`clocktest.Fake.WithTimeout`), which the test moves past it.

A timer of this module's own code that a test depends on runs on a clock the test moves, and no
verdict reads the wall clock:

- Every `Open` of the package's tests goes through `openOnScanClock`, which hands the role claim
  scan (`scanRoleClaims`) a `clocktest.Fake` and moves it past each connection poll until `Open`
  returns, so no test waits out `roleClaimScanPoll`.
  The scan's own tests
  (`role_claim_scan_test.go`) and `TestOpenFailsWhenTheRoleRevisionScanStalls` (`kv_test.go`) are
  the exceptions: they hand it a fake through `withRoleScanSeams` and move it themselves, past the
  scan's deadline, its idle bound and its polls as each case needs, once the scan has armed each.

- The reapers (`StartReaper`, `StartRoleClaimReaper`) and the interest marker collector tick on the
  registry's timer clock (`WithTimerClock`, `Registry.timers` on a registry built without `Open`),
  and the collector's scan and the role claim listing's scan (`roleClaimsUntil`, which the
  deregistration's fallback, `ReleaseRefusedRoleClaims`' fallback and the role claim reaper's pass
  run) run their idle bounds on it.
  Each tick after a pass is armed only once that pass returned,
  so a test that sees the next tick armed on its fake knows the pass is done.

- A claim whose caller's context has no deadline runs its rollback or its topic merge in
  `claimCleanupWindow` on the same timer clock.
  A delete's history reconciliation (`reconcileDeleted`) runs its `bus.RequestTimeout` bound on
  that same timer clock.
  `openOnScanClock` and `coldRegistry` give the
  registry a timer clock that nothing moves, so those bounds never end under the parallel tests'
  load, and a case that starts one of the loops or ends a history read gives the registry a timer
  clock of its own, which it moves.

- A watcher a test builds fires its idle wait and its re-read through kvwatch's own seams
  (`kvwatch.WithAfterFunc`, `kvwatch.WithNow`), not a shortened `kvwatch.WithScanIdleTimeout`.
  The watcher's `WaitCaughtUp` barrier uses the same `WithAfterFunc` seam:
  a stalled interest chunk collection keeps the production `kvchunk.WriteBound` in
  `kvwatchtest.Waits` and fires it once the barrier has armed it, with the manifest still held.

- Each stamp a verdict or a staged window reads (an interest's `UpdatedAt`, a role claim's
  `ClaimedAt`) comes from the clock the registry reads (`WithClock`, `Registry.now`), a fake.

- A connection a test opens a registry, a bus handle or a watcher's Rewatch on is a bus client's
  (`bustest.HeldClient`, as kvwatch's tests' `bucket` is too): the deadlines the bus arms itself
  for a bucket call (`bus.RequestTimeout`) run on the clock of the client that owns the
  connection, and on the wall clock for one no client owns, which a raw `testnats.Connect`
  connection is.
  The fixture holds that clock until the shared give-up (`bustest.MovedAtTheGiveUp`)
  and has the client's requests and start wait until it (`bustest.Answered`).
  A watch's consumer create on the connection is held to that request wait on the client's clock,
  and the wait ends the create alone, not the watcher it built (`bus.KeyValue.WatchKeys`), so no
  create a test needs answered ends at nats.go's own five seconds on the wall clock.
  A client whose server the test stops and starts, or a cluster's, keeps the wall clock,
  and its bucket reads wait until the give-up too (`bustest.AnsweredOnTheWallClock`).
  A test that ends what runs on the connection closes the client (`bustest.Close`):
  the client dials another connection in place of one closed under it.
  A connection closed before its first use, or one that only nats.go's own calls use,
  needs no owner.

Production passes none of these seams, and keeps `clock.Real()` and every duration.

## Go's package deadline

Moved to [`docs/testing/gos-package-deadline.md`](testing/gos-package-deadline.md#gos-package-deadline).

## A cleanup's closure or argument holds nothing that reaches its object

Moved to [`docs/testing/a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object.md`](testing/a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object.md#a-cleanups-closure-or-argument-holds-nothing-that-reaches-its-object).

## The server `LEGION_TEST_PG_DSN` names

Moved to [`docs/testing/the-server-legion_test_pg_dsn-names.md`](testing/the-server-legion_test_pg_dsn-names.md#the-server-legion_test_pg_dsn-names).

## A database a Go test creates

Moved to [`docs/testing/a-database-a-go-test-creates.md`](testing/a-database-a-go-test-creates.md#a-database-a-go-test-creates).

## A test reads a lock wait from pg_locks

Moved to [`docs/testing/a-test-reads-a-lock-wait-from-pg_locks.md`](testing/a-test-reads-a-lock-wait-from-pg_locks.md#a-test-reads-a-lock-wait-from-pg_locks).

## A file a test runs

Moved to [`docs/testing/a-file-a-test-runs.md`](testing/a-file-a-test-runs.md#a-file-a-test-runs).

## A Go test that opens a NATS client

Moved to [`docs/testing/a-go-test-that-opens-a-nats-client.md`](testing/a-go-test-that-opens-a-nats-client.md#a-go-test-that-opens-a-nats-client).

## A test that deletes a KV watcher's consumer

Moved to [`docs/testing/a-test-that-deletes-a-kv-watchers-consumer.md`](testing/a-test-that-deletes-a-kv-watchers-consumer.md#a-test-that-deletes-a-kv-watchers-consumer).

## A test that reads `GET /api/v1/references?since=` waits for the horizon

Moved to [`docs/testing/a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md`](testing/a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon.md#a-test-that-reads-get-apiv1referencessince-waits-for-the-horizon).

## A test that waits for the event feed's first frame

Moved to [`docs/testing/a-test-that-waits-for-the-event-feeds-first-frame.md`](testing/a-test-that-waits-for-the-event-feeds-first-frame.md#a-test-that-waits-for-the-event-feeds-first-frame).

## A document test that waits for a room's appends

Moved to [`docs/testing/a-document-test-that-waits-for-a-rooms-appends.md`](testing/a-document-test-that-waits-for-a-rooms-appends.md#a-document-test-that-waits-for-a-rooms-appends).

## A test that reads a model request's messages

Moved to [`docs/testing/a-test-that-reads-a-model-requests-messages.md`](testing/a-test-that-reads-a-model-requests-messages.md#a-test-that-reads-a-model-requests-messages).

## A `legion gh` test that spends a session's REST budget

Moved to [`docs/testing/a-legion-gh-test-that-spends-a-sessions-rest-budget.md`](testing/a-legion-gh-test-that-spends-a-sessions-rest-budget.md#a-legion-gh-test-that-spends-a-sessions-rest-budget).

## A writer a test holds

Moved to [`docs/testing/a-writer-a-test-holds.md`](testing/a-writer-a-test-holds.md#a-writer-a-test-holds).

## A fake HTTP server whose client gives up on requests

Moved to [`docs/testing/a-fake-http-server-whose-client-gives-up-on-requests.md`](testing/a-fake-http-server-whose-client-gives-up-on-requests.md#a-fake-http-server-whose-client-gives-up-on-requests).

## A request on `http.DefaultTransport` beside other tests' servers

Moved to [`docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md`](testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md#a-request-on-httpdefaulttransport-beside-other-tests-servers).

## The sandbox rig's fake refuses a failed patch test as the API server does

Moved to [`docs/testing/the-sandbox-rigs-fake-refuses-a-failed-patch-test-as-the-api-server-does.md`](testing/the-sandbox-rigs-fake-refuses-a-failed-patch-test-as-the-api-server-does.md#the-sandbox-rigs-fake-refuses-a-failed-patch-test-as-the-api-server-does).

## A test that starts jj or git names a working directory

Moved to [`docs/testing/a-test-that-starts-jj-or-git-names-a-working-directory.md`](testing/a-test-that-starts-jj-or-git-names-a-working-directory.md#a-test-that-starts-jj-or-git-names-a-working-directory).

## A test that starts jj or git inherits no pod's environment

Moved to [`docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md`](testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md#a-test-that-starts-jj-or-git-inherits-no-pods-environment).

## Containers a test starts

Moved to [`docs/testing/containers-a-test-starts.md`](testing/containers-a-test-starts.md#containers-a-test-starts).

## A CI job that failed with no log at all

Moved to [`docs/testing/a-ci-job-that-failed-with-no-log-at-all.md`](testing/a-ci-job-that-failed-with-no-log-at-all.md#a-ci-job-that-failed-with-no-log-at-all).

## When each shell harness ran its cases

Moved to [`docs/testing/when-each-shell-harness-ran-its-cases.md`](testing/when-each-shell-harness-ran-its-cases.md#when-each-shell-harness-ran-its-cases).

## Which tests a CI job ran

Moved to [`docs/testing/which-tests-a-ci-job-ran.md`](testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran).

## The CPU time of each test binary

Moved to [`docs/testing/the-cpu-time-of-each-test-binary.md`](testing/the-cpu-time-of-each-test-binary.md#the-cpu-time-of-each-test-binary).

## What a spec costs the browser lane

Moved to [`docs/testing/what-a-spec-costs-the-browser-lane.md`](testing/what-a-spec-costs-the-browser-lane.md#what-a-spec-costs-the-browser-lane).

## A test asserts no count of work a broker may repeat

Moved to [`docs/testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md`](testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md#a-test-asserts-no-count-of-work-a-broker-may-repeat).
