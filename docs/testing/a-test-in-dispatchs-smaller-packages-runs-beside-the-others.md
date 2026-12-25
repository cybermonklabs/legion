# A test in Dispatch's smaller packages runs beside the others

These packages of `packages/envoy` hold to [the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other):

- `internal/dispatch/architecture`, `internal/dispatch/architecture/notes`,
  `internal/dispatch/duty`, `internal/dispatch/events`, `internal/dispatch/files`,
  `internal/dispatch/mergebot/mergebotstore`,
  `internal/dispatch/processes`, `internal/dispatch/redeliver`,
  `internal/dispatch/routes`, `internal/dispatch/sessionanswers`, `internal/dispatch/startup`,
  `internal/dispatch/store/dpopreplay`, `internal/dispatch/store/peoplestore`,
  `internal/dispatch/store/projectowners`,
  `internal/dispatch/textversions`;

- `internal/contracts`, `internal/integration`, `internal/pglisten`,
  `internal/textcheck`;

- `natsversion`, `natsversion/cmd/natsfloor`.

Those whose tests open a database (architecture, duty, events, files, mergebotstore, processes, redeliver, routes, sessionanswers, startup, dpopreplay, peoplestore, projectowners, textversions and pglisten) run 4 at once:
each `TestMain` calls `storetest.SetDefaultParallel` before `storetest.Main`, `storetest.MainEager`, `storetest.MainEagerBuilt`, `storetest.Run`, `storetest.RunEager` or `storetest.RunEagerBuilt`, and `storetest.DefaultParallel` says why it is 4.
Each test has a database of its own (`storetest.Open`), a NATS account of its own (`testnats`, in redeliver), or nothing it shares.
In textversions, the startup and idle tests run beside the others.
They use `synctest` to advance time while the server has not started or the fill has no work.
Only tests that ask for a filled template build one.
Each of these `storetest` harnesses has found or made the template the tests clone (`storetest.Open`) in `TestMain`, before any test runs, so no test waits in that build.

`internal/dispatch/refs` follows the same rule and runs 4 at once through the same `storetest.SetDefaultParallel`.
Eighteen of its tests stay serial, each with its comment:
the grammar re-index's xid window (`Measure` needs the process to itself), the statement timings, the excerpt statement plans, three resolver tests that replace the default logger, `TestAKindComparesTheAuthorOrTheCredentialItsEntryStates` (`visibility_comparison_test.go`), which adds two kinds to the process's node registry, three lock-wait tests (`lock_waits_test.go`), and eight tests of the backlink count.
The lock-wait tests and `TestTheFillsAloneCountWaitsAtItsGateUnderTheCountsBound` (`backlink_statement_bound_test.go`) use a 200 ms role default that parallel work could exhaust.
Three count tests change process-wide holds: `TestHeldIssuesAreNotCountedUntilReleased` (`backlink_fill_test.go`), `TestAWriteTheFillHoldsIsCountedOnceItsRoundEnds` (`backlink_worker_test.go`), and `TestReleasingTheIssueHoldWakesTheFillAndTheMarkLoop` (`backlink_wakes_test.go`).
The other four hold loops or marks to wall-clock spans: `TestANewDefinitionWakesTheMarkLoopAndTheFill` (`backlink_worker_test.go`), and `TestTheMarkLoopProbeWakesItForAnOverdueMarkAlone`, `TestTheFillIsWokenByACountsCommitAndAfterItsEndByRegistrationAlone`, and `TestAFillIsWokenByAChangeOfMembershipAfterAClaimItSkippedEndsWithNoNotice` (`backlink_wakes_test.go`).
Postgres does not share a `synctest` clock.
The mark-delay tests substitute that clock only for the owed-issues read's current-time value, so real counts and the loop's timers run without a wall-clock race.

`internal/dispatch/cireconcile` also runs 4 at once through `storetest.SetDefaultParallel`.
Each harness has its own database, GitHub stand-in and NATS account on the package's shared server.
A test that needs to advance a pass deadline gives the reconciler a `clocktest.Fake` through its unexported `passClock` (`clock.Clock`) field.
The harness's wrapper checks the configured `PassTimeout`; the fake preserves `context.DeadlineExceeded`.
The listener's summary loop runs on the harness's `ciClock` at `cmd/listener`'s 5 s debounce and 1 s tick, and a test that waits for what the loop writes moves that clock (`driveLoop`, `drivenUntil`).
Settlement tests wait for a scheduling decision from a completed pass that matches each durable record of the pull request's subject, which the witness lists through `subjectRecords` over `bus.KeyValue.HeldEntries` (nats.go's `Keys` can leave out a key written again while it lists), then check NATS.
Filing alone precedes verify-mode publication and is not an absence witness.
Every test of the package runs in parallel beside the others.

Under Bazel, `cmd/dispatch` splits its default untagged tests among `dispatch_test` and `dispatch_test_shard_*`.
Each shard owns its PostgreSQL server and runs up to eight tests at once unless the command sets `-test.parallel`.
The wall-clock and transaction-ID checks run in `dispatch_alone_test`, `dispatch_autovacuum_test`, `dispatch_process_bounds_test`, and `dispatch_migrate_bounds_test`.
A test there that starts Dispatch processes holds one process slot for each (`dispatchSlots`, at most `testlimits.MaxProcessesAtOnce`), and a parallel test that runs several at once reserves them before its first start (`dispatchSlots.reserve`).
`TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget` (`connection_budget_test.go`) stays serial and reserves all `testlimits.MaxProcessesAtOnce` slots before its shared `cmdtest.Build`, so no start sets `requireRunsAlone`'s environment marker and every start's memo lookup sees the environment of that build.

`TestAnOlderBuildServesOverANewerStoreSchema` builds an overlaid Dispatch binary under `go test`.
Under Bazel, `dispatch_checkout_builds_test` gives it the overlaid binary one cached action built (`packages/envoy/cmd/dispatch/checkout_builds.bzl`, named by `DISPATCH_CHECKOUT_BUILDS`), and gives `TestLegionObservationsProcess` the binary that action stamped and the commit it stamped it with, so neither test runs a go command there.
`TestAProcessStartedWhileNATSIsDownServesAndConnectsLater` and `TestNativeReceiptServerEmissionAndReaderSmoke` share a linker-stamped Dispatch binary; the receipt smoke also builds the real `github-native-cost` reader.
`TestMergeGroupCancelInTwoDispatchProcesses` builds a linker-stamped Dispatch binary of its own.
`TestMain` decides which builds and fixtures to start early by matching the whole `-test.run` and `-test.skip` regexps against the top-level test names (`early_builds_test.go`).
This check does not apply Go's subtest matching rules.
Listing tests, setting `-test.count=0`, or running without `DISPATCH_TEST_DATABASE_URL` starts no early build or App-key generation.
The selected builds run one after the other under `nice -n 19`, alongside the serial tests: the newer-schema overlay first, where `DISPATCH_CHECKOUT_BUILDS` names no declared one, then the stamped build of the NATS-down and native-receipt tests, then the merge-group-cancel stamped build, then the reader.
The reader's build starts only when the receipt smoke is selected, so a run without that smoke builds and waits for no reader.
The early reader build is `nativeReceiptReaderCommand` with the environment `TestMain` read before any test: the same `cmdtest` build that the smoke asks for after it has shut Dispatch down, once the serial tests have restored that environment.
`cmdtest.StartBuild` logs each early build's start and end.
Each test takes its binary from `cmdtest`'s memo, waits there for a build still in flight, or builds it itself where it asks first.

`TestMain` also starts cached generation of the two GitHub Apps' signing keys (`groupCancelKeyPair`) when `TestMergeGroupCancelInTwoDispatchProcesses`, `TestMergeGroupCancelDisabledMakesNoCalls` or `TestMergeGroupCancelOffWithoutThePrimaryAppKey` is selected.
Each test reads the same memo's keys and generation error, but keeps its own GitHub stand-in, clients and mutable state.
`storetest.MainEager` makes `issueSessionsBootTemplate`, the filled template of `TestDispatchBootFillsIssueSessionsBeforeItStartsAReader`, before the tests run.

A test stays serial when it, or a helper it calls, changes something the whole test process shares:
the environment (`t.Setenv`, and the S3 helpers `filestest.ServeS3` and `tests3.Start` through it), the default logger or the log package's output (`logtest.SetDefault`), or a package variable (`fixJitter`'s `duty.JitterN`, `redeliver.FixJitter`, processes' `HeartbeatInterval`, `PruneInterval` and `LiveWindow` through `setInterval` and `quickRegistry`, contracts' `githubEventKinds`).
It also stays serial when it holds a wall-clock bound, a quiet window or a step a sleep orders, which the parallel tests' load could make it miss on a correct product or pass with the defect present; the comment names the span.
A seam that takes the deciding clock out lets the test run beside the others.
A wait for an event takes `testwait` (`Receive`, `Until`, `Context`), bounded only by the test binary's deadline, and a product bound the test does not mean to race takes `testwait.PastTheRun`.
