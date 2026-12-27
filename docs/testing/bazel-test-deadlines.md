# What a test's deadline does when it passes

A target with a `deadline` runs under `bazel/sh/deadline.sh`, which bounds its whole run, setup and cleanup included.
Its bounds come in this order, so a Go test that hangs inside `m.Run` prints every goroutine's stack before anything kills it:

1. A wait of `testwait` (both modules' `internal/testwait`) gives up before go test's alarm, naming what it waited for.
   In `packages/envoy` it gives up 30 s before the alarm, or a quarter of the `-test.timeout` where that is shorter, so a 60-second test's binary keeps three quarters of its time for its waits.
   In `packages/daemon` it gives up 30 s before the alarm, and its `Receive` and `Returns` a quarter of the `-test.timeout` before it where that is less.

2. Go test's alarm (`-test.timeout`) panics the binary with every goroutine's stack no later than the end of `deadline.sh`'s budget, 5 s before its TERM.
   `deadline.sh` exports that budget as `TEST_TIMEOUT` (at least 1 s), and its end, in epoch seconds, as `LEGION_DEADLINE_END`.
   `bazel/go/wrapper.sh`, which runs every public Go test's binary, sets `TEST_TIMEOUT` again, to the whole seconds left until `LEGION_DEADLINE_END` less one (at least 1 s), which rules_go makes the binary's `-test.timeout`.
   Go starts the alarm inside `m.Run`, so a TestMain that spends part of the budget first (a database template, a server, a build) would delay it past the TERM: every TestMain runs its tests through `testwait.Run(m)` (Envoy's and the daemon's `internal/testwait`, or `packages/envoy/testwait` in the tools module), directly, through `func() int { return testwait.Run(m) }` where a helper takes the function, or through a helper that takes `m` (`storetest.Main`, `testnats.Main`, `cmdtest.Main`).
   `testwait.Run` shortens `-test.timeout` to what is left until `LEGION_DEADLINE_END`.
   `deadline.sh` also exports the budget as `LEGION_DEADLINE_BUDGET`, which nothing shortens: it is the target's deadline less 5 s, whatever the run has spent.
   Envoy's `testwait.Bubble` gives a `testing/synctest` bubble that much of its own clock (Bazel's `TEST_TIMEOUT` where the target has no deadline), so what a binary spent before the bubble decides none of its waits.
   Bazel's `testmainrun` analyzer rejects other uses of `(*testing.M).Run` in each package it compiles, including race builds.

3. `deadline.sh` sends the run's process group TERM at the deadline.
   A rules_go test binary ignores it, and rules_itest's service runner kills its test binary on it, so the TERM itself gives no stacks.

4. KILL ends the run 30 s after the TERM.

Go's alarm runs only inside `m.Run`: it starts there and stops when `m.Run` returns.
So a hang in a TestMain's own work before `testwait.Run` (its setup) or after `m.Run` returns (its teardown) gets no alarm.
For that work, the shared `testwait` package, which every TestMain links through `testwait.Run`, arms in each test binary that `deadline.sh` runs a watchdog that prints every goroutine's stack 2 s past `LEGION_DEADLINE_END`, 3 s before the TERM, after a line that starts `testwait: the test binary still runs`, and leaves the binary running on to the TERM.
A `testwait` wait in that work (`InMain`, and the connects `storetest` bounds by `testwait.MainGiveUpAt`) gives up Envoy's margin (item 1) before the `-timeout` deadline counted from the process's start, naming what it waited for.

Envoy's private bus and listener request-option helpers fail the test when its give-up has already passed, before a nonpositive wait reaches nats.go.
Build those options on the test's own goroutine before starting background work.
