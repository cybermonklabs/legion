# A test in a package whose tests run beside each other

Every new top-level test calls `t.Parallel()` as its first statement or states why it cannot run beside the others.
For a serial test, put `//nolint:paralleltest // <reason>` immediately above its `func` line, below any doc comment.
Go forbids `t.Setenv` or `t.Chdir` in a parallel test or one with a parallel ancestor.
When `paralleltest` recognizes such a call, keep the plain `// Not parallel: <reason>` comment inside the body without a directive.
If it still reports the test because the call is inside a loop or branch, put the reason in a directive above `func` instead.

The reason names the call or the bound that makes the test serial (`logtest.SetDefault`, `t.Setenv`, `` `took >= time.Second` ``, `podStopBound`'s one second), never a line of a file (`logtest.go:36`, `logtest.go#L36`, `:85`, `line 85`), which the next edit above that line makes false.
An address includes its host (`127.0.0.1:8080`).
A test that says it is not parallel and then calls `t.Parallel()` in its own code breaks the rule too, wherever the call is:
a guard around it, `if` or any other, is no exemption.
A subtest of a serial test may still run in parallel.
A test that runs itself again alone (`internal/alonetest`) is serial in both runs: the run that starts the other only waits, so one marker holds for both.
go test starts no parallel test until every serial one has run, so a test with neither the call nor the comment runs alone for no reason, as 46 of `internal/daemon`'s did by 2026-11-25.

`.golangci.yml` enables the standard `paralleltest` linter for top-level tests, with `ignore-missing-subtests: true` so subtests need no parallel call.
It also enables `nolintlint` with `require-explanation: true`, so each suppression states its reason.
The existing `staticcheck` directives are excepted through `allow-no-explanation`.
The directive belongs above the declaration because `paralleltest` reports a missing parallel call there.
The convention applies in every build; lint reads the files selected by its build tags.

The `cmd/dispatch` memory-build tests follow the same convention.
One top-level test runs alone:
`TestBlockPathsOfTheHeaviestTablesStayWithinTheMemoryBound` reads the test process's `TotalAlloc`, which other tests would add to.
A memory row opens every template another test can build before it reserves slots (`dispatchSlots.reserve`), so it waits for no other test to build a template while holding slots.
It reserves the most processes its schedule runs at once before its first start that runs beside another of its own.
A two-build test opens its two-build database (`newTwoBuilds`, `laneDatabaseAfter`, `soloDatabase`) before it reserves slots, for the same reason: the first test that asks for the solo migration template (`soloMigrationTemplate`) makes it with a Dispatch process, so it needs a slot, and four tests that reserve two slots each and then wait for that template hold all eight slots of a shard, which then waits until its deadline.
`openBuiltByProcesses`, which opens each database that Dispatch processes build, fails a test that asks for one while it holds slots.
A test that makes two such databases makes them one after the other before it reserves, since a test with no reservation starts one process at a time.
