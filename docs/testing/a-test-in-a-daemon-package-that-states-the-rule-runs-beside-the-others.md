# A test in a daemon package that states the rule runs beside the others

Fourteen packages of `packages/daemon` hold to [the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other) in every build, the live drivers behind `//go:build e2e` of `internal/daemon` included:
`internal/daemon`, `internal/workflow`, `internal/store`, `internal/runtime/sandbox`, `internal/workspace`, `cmd/legion`, `internal/ghroute`, `internal/admit`, `internal/api`, `internal/leakguard`, `internal/launcher`, `internal/ompsessions`, `internal/testbuild` and `internal/testtypes`.
The `TestMain` of the first eight sets how many run at once (`daemonTestParallelism`, `workflowTestParallelism`, `storeTestParallelism` and `admitTestParallelism` 4, `sandboxTestParallelism`, `workspaceTestParallelism`, `cmdTestParallelism` and `ghrouteTestParallelism` 8);
`internal/api`, `internal/leakguard`, `internal/launcher`, `internal/ompsessions` (which has no `TestMain`), `internal/testbuild` and `internal/testtypes` keep go test's default `-parallel`, `GOMAXPROCS`: 4 on CI's runner.
Each test of `internal/daemon` already has a database of its own (a clone of the package's template, `testDSN` and `isolatedOutboxPool`), its own ports and state directory, and a NATS server of the package's pool (`internal/testnats`);
each test of `internal/workflow` drives its engine over a clone of its own (`migratedPool`) or renders text from values of its own, and each of `internal/admit` drives admission over a clone of its own (`migratedPool`) or judges values of its own, its one NATS test holding a server of `internal/testnats`' pool alone;
each of `internal/store` opens a database of its own, each of `internal/runtime/sandbox` drives a rig of its own (`newRig`), and each of `internal/api` serves its routes over a clone of its own (`testStore`, which `newHarness` takes).
In `internal/api`'s `recovery_refusals_test.go`, `claims_owed_test.go`, `look_id_hidden_test.go` and `freshsession_test.go`, a subtest that takes a clone of its own calls `t.Parallel()` before it takes it, so those cases run beside each other too;
a subtest that shares its test's harness runs in its test's order.
Each test of `internal/leakguard` builds a guard of its own over stand-ins and directories of its own, a `RoleState` of its own wherever its guard keeps a private or internal answer, and sets a bound it shortens on that guard alone (the unexported `heldReadBound`, `ghReadBound`, `curlReserve` and `lsRemoteBound` of `Options`, and `processTempDir` in place of the process's `TMPDIR`), never on the package variable the tests beside it read;
the cases of `parent_read_test.go` and `visibility_transport_test.go` that build their own probe or rig run beside each other too.
Its `beforeTheFirstWrite` holds `syscall.ForkLock` for writing only until the directory its own write makes is there, so a test that calls it runs beside the others, whose forks wait that long.
Each test of `internal/ompsessions` that needs a database opens one of its own (`testdb.PlainDatabase`, `testdb.DSNFile`), and `TestTheClientHoldsUnderEveryLeftSetting` starts two PostgreSQL 16 servers of its own at once, one for its direct run and one behind PgBouncer for its pooled run, and runs each run's cases four at a time (`leftSlots`), each on a slot it holds while it runs (`leftSlot`):
two databases of the slot's own and, through PgBouncer, two pool entries of one server connection each, which a case that left something there renews with `RECONNECT` before it gives the slot back.

Each test of `internal/launcher` sets what it changes of the launcher on its own launchers, never on the process:
`withLauncher` records a change of `Config` under the test's name and `launcherFor` applies it, with the changes of every test above it, to each launcher, manager or guard the test's helpers build.
The changes are unexported fields of `Config` whose zero value is the pod's own behaviour:
whether the launcher is the container's first process (`containerInit`), the memory watch it builds (`newMemoryGuard`, `newGuest`), the trimmer's loop (`podTrimmer`), the role layout and role-init (`roleHome`, `roleHomeMounts`, `roleFixedRoot`, `roleInitLaunch`, and `RoleCover.systemRoot` for the image's own paths), the deleter and the contained workspace read (`trimDeleteLaunch`, `workspaceReadLaunch`), the git lock sweep's working directory, numbers, removal, `/proc` and the launch of its pack of `refs/jj` (`gitLock`, in place of `t.Chdir` and of a write of `packLaunch`), the session peer check's `/proc`, Yama file and executable (`peerProc`, `ptraceScopeFile`, `launcherExecutable`), the resume lookup's bounds and the Claude Code keeper's save hook (`resumeLookup`, `keeperSaved`), the leak-check pin (`leakCheckTag`, in place of `t.Setenv`), the credential poll (`credentialPoll`), the pause between daemon connections (`reconnectDelay`, 10 ms in every test's launcher, `testReconnectDelay`, and a second only in the one case that reads it), and the test database's script, DSN, bounds, disk reading and run environment (`testPG`).
A removal's windows are fields of its own `treeRemoval`.
A child that re-enters the test binary is started with `reentryEnv`, which adds `atexit_sleep_ms=0` to its `GORACE` and keeps every other option, so a race build's child ends when its work does rather than a second later, and still fails on a race.
Each `TestPGDisk` rig serves the real `legion-testpg` on a socket directory of its own and no TCP port, the DSN `postgres://legion_test@/<database>?host=<sockets>&port=<n>`, which the script serves with `listen_addresses=''` and admits on the socket alone (its `parse_dsn`);
it refuses a `host=` other than the cluster's own socket directory, and any other parameter of such a query, so neither the machine's server on port 5433 nor another test's cluster is ever the one a rig reaches.
go test starts no parallel test until every serial one has run, so a serial test runs alone while the runner's other cores wait.

A test that cannot run beside the others says why in a `// Not parallel:` comment on its first line:
it calls `t.Setenv` or `t.Chdir`; it sets the process's umask (`syscall.Umask`, in `internal/leakguard`);
it writes a process-wide registry (`record.StatusRowKinds`, which `record.NewOutboxRow` and `record.DecodeOutboxPayload` validate against, or `internal/api`'s contract registry through `installContractRegistry`) or the default logger (`slog.SetDefault`);
it writes fixtures under the source tree (`TestEntryFixtures` under `-update`);
it changes the process's signal disposition;
it is a helper process that exits the test binary (`TestIdleRigRoleProcess`);
or it holds a wall-clock bound that the parallel tests' load could make it miss, which the comment names (`podStopBound`'s one second in `TestAPodStartsItsRolesOneLoadAtATime`, the rig's two-second boot timeout in `TestSuspendOfAPodWhoseLauncherNeverConnectedReturnsAtOnce`, or the owed route's one second in `TestClaimOwedTimingOnAChainOf1024Issues`).
A new test with neither the call nor the comment runs alone for no reason.

The first eight packages run `TestEveryTestCallsParallelOrSaysWhyNot`: it runs the one check of "[A test in a package whose tests run beside each other](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other)" above.
They hold that test in the file that declares `TestMain` (`main_test.go`, and `workspace_test.go` in `internal/workspace`).
That check is `packages/envoy/testparallel`, whose own tests plant a package with a test of each shape.

`internal/api`, `internal/leakguard`, `internal/launcher`, `internal/ompsessions`, `internal/testbuild` and `internal/testtypes` follow the same parallel-or-reason instruction by review, without a rule test.
Review checks every top-level test under every build tag for a leading `t.Parallel()` call or a `// Not parallel:` reason.
