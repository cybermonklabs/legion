# A test in a daemon package that states the rule runs beside the others

Ten packages of `packages/daemon` hold to [the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other) in every build, the live drivers behind `//go:build e2e` of `internal/daemon` included:
`internal/daemon`, `internal/workflow`, `internal/store`, `internal/runtime/sandbox`, `internal/workspace`, `cmd/legion`, `internal/ghroute`, `internal/admit`, `internal/intake` and `internal/engine`.
Each `TestMain` sets how many run at once (`daemonTestParallelism`, `workflowTestParallelism`, `storeTestParallelism`, `admitTestParallelism` and `engineTestParallelism` 4, `sandboxTestParallelism`, `workspaceTestParallelism`, `cmdTestParallelism`, `ghrouteTestParallelism` and `intakeTestParallelism` 8).
Each test of `internal/daemon` already has a database of its own (a clone of the package's template, `testDSN` and `isolatedOutboxPool`), its own ports and state directory, and a NATS server of the package's pool (`internal/testnats`);
each test of `internal/workflow` drives its engine over a clone of its own (`migratedPool`) or renders text from values of its own, and each of `internal/admit` drives admission over a clone of its own (`migratedPool`) or judges values of its own, its one NATS test holding a server of `internal/testnats`' pool alone;
each of `internal/store` opens a database of its own, each of `internal/runtime/sandbox` drives a rig of its own (`newRig`), and each of `internal/engine` runs an engine of its own, over a clone of its own where it needs a database.
go test starts no parallel test until every serial one has run, so a serial test runs alone while the runner's other cores wait.

A test that cannot run beside the others says why:
it calls `t.Setenv` or `t.Chdir`;
it writes a package variable (`readinessRetry`, through `fastReadiness`, or `record.StatusRowKinds`);
it changes the process's signal disposition;
it is a helper process that exits the test binary (`TestIdleRigRoleProcess`);
or it holds a wall-clock bound that the parallel tests' load could make it miss, which the comment names (`podStopBound`'s one second in `TestAPodStartsItsRolesOneLoadAtATime`, or the rig's two-second boot timeout in `TestSuspendOfAPodWhoseLauncherNeverConnectedReturnsAtOnce`).
When `paralleltest` recognizes a `t.Setenv` or `t.Chdir` call, it exempts the test; keep its plain `// Not parallel:` reason inside the body without a directive.
For any other serial test, put `//nolint:paralleltest // <reason>` immediately above its `func` line, below any doc comment.
A new test with neither the parallel call nor a reason runs alone for no reason.

`.golangci.yml` enables `paralleltest` with `ignore-missing-subtests: true` and `nolintlint` with `require-explanation: true`.
These standard linters check top-level parallel calls and require a reason on each suppression, as "[A test in a package whose tests run beside each other](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other)" describes.
