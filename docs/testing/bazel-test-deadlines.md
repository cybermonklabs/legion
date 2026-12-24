# What a test's deadline does when it passes

Bazel runs each test's `tools/test/test-setup.sh` under a runner: the first process of `linux-sandbox`'s namespace, or `process-wrapper` under `processwrapper-sandbox` and `local`.
Bazel arms the timer for the test's timeout (`TEST_TIMEOUT`) just after that runner starts, and sends `test-setup.sh`'s process group TERM when it fires.
`bazel/sh/test-path.sh`, which runs every test (`--run_under` in `.bazelrc`), reads the runner's start from `/proc` and exports that start plus `TEST_TIMEOUT` less 1 s, in epoch milliseconds, as `LEGION_ACTION_DEADLINE_MS`, so it comes at least 1 s before Bazel's TERM.
When the parent of `test-setup.sh` is neither runner, it counts from `test-setup.sh`'s own start and prints a warning.
It exports nothing when it cannot read a start (no `/proc`, bash older than 5, or no `test-setup.sh` above it), or when that start lies more than `TEST_TIMEOUT` back.

A target with a `deadline` also runs under `bazel/sh/deadline.sh`, which bounds its whole run, setup and cleanup included.
A test's bounds come in this order, so a Go test that hangs inside `m.Run` prints every goroutine's stack before anything kills it:

1. A wait of `testwait` (both modules' `internal/testwait`) gives up before go test's alarm, naming what it waited for: 30 s before it in the daemon module, and `testwait.Margin()` before it in Envoy's, 30 s or a quarter of `-test.timeout` where that is less.

2. Go test's alarm (`-test.timeout`) panics the binary with every goroutine's stack no later than `LEGION_ACTION_DEADLINE_MS`, or, under `deadline.sh`, the end of its budget, 5 s before its TERM, where that comes first.
   `deadline.sh` exports that budget as `TEST_TIMEOUT` (at least 1 s), and its end, in epoch seconds, as `LEGION_DEADLINE_END`; where `LEGION_ACTION_DEADLINE_MS` comes first, the budget ends there, rounded down to the second.
   `bazel/go/wrapper.sh`, which runs every public Go test's binary, sets `TEST_TIMEOUT` again, to the whole seconds left until the earlier of `LEGION_DEADLINE_END` and `LEGION_ACTION_DEADLINE_MS` less one (at least 1 s), which rules_go makes the binary's `-test.timeout`.
   Go starts the alarm inside `m.Run`, so a TestMain that spends part of the budget first (a database template, a server, a build) would delay it past the TERM: every TestMain runs its tests through `testwait.Run(m)` (Envoy's and the daemon's `internal/testwait`, or `packages/envoy/testwait` in the tools module), directly, through `func() int { return testwait.Run(m) }` where a helper takes the function, or through a helper that takes `m` (`storetest.Main`, `testnats.Main`, `cmdtest.Main`).
   `testwait.Run` shortens `-test.timeout` to what is left until the earlier of `LEGION_DEADLINE_END` and `LEGION_ACTION_DEADLINE_MS`, to the millisecond.
   Bazel's `testmainrun` analyzer rejects other uses of `(*testing.M).Run` in each package it compiles, including race builds.

3. `deadline.sh` sends the run's process group TERM at the deadline, and `test-setup.sh` passes Bazel's TERM to the test's process group.
   A rules_go test binary ignores it, and rules_itest's service runner kills its test binary on it, so the TERM itself gives no stacks.

4. KILL ends the run 30 s after `deadline.sh`'s TERM.

Go's alarm runs only inside `m.Run`: it starts there and stops when `m.Run` returns.
So a hang in a TestMain's own work before `testwait.Run` (its setup) or after `m.Run` returns (its teardown) gets no alarm.
For that work, the shared `testwait` package, which every TestMain links through `testwait.Run`, arms in each test binary that `deadline.sh` runs a watchdog that prints every goroutine's stack 2 s past `LEGION_DEADLINE_END`, after a line that starts `testwait: the test binary still runs`, and leaves the binary running on to the TERM; where the budget ends 5 s before `deadline.sh`'s TERM, that is 3 s before it.
A `testwait` wait in that work (`InMain`, and the connects `storetest` bounds by `testwait.MainGiveUpAt`) gives up that margin before the `-timeout` deadline counted from the process's start, naming what it waited for.
