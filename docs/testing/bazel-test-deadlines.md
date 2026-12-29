# What a test's deadline does when it passes

A target with a `deadline` runs under `bazel/sh/deadline.sh`, which bounds its whole run, setup and cleanup included.
Its bounds come in this order, so a Go test that hangs inside `m.Run` prints its goroutines' stacks before anything kills it:

1. A wait of `testwait` (both modules' `internal/testwait`) gives up 30 s before go test's alarm, naming what it waited for.
   Where the binary has less than 2 minutes, a quarter of its `-test.timeout` takes the place of those 30 s (`testwait.Margin`).
   Envoy's `Eventually` gives up after a minute, or a second before the alarm where that comes first.
   To run a target that ran out of time again with `go test`, give `-timeout` what its binary had, not the target's `deadline`: four times the figure in `gave up waiting for ... before the test binary's deadline`, where that figure is under 30 s and the wait is not Envoy's `Eventually`, whose figure is always that 1 s.
   With more time the waits give up later than they did in the failed run, so the run can pass where that one failed.

2. A test NATS server of Envoy's `internal/testnats` that a test's cleanup stops waits on its shutdown until 1 s before go test's alarm, the room `testwait.Eventually` keeps for its report (`testwait.BeforeDeadline`), and fails the test naming each server still running then.
   Within that same end, a stop also waits for each save of a consumer's state that nats-server's shutdown left running, because such a save still writes in the directory that the cleanup removes.
   nats-server 2.15.4 leaves the save of a consumer that it still had running only when it has waited 100 ms for it, so the stop looks for one only after a shutdown of 100 ms or longer; 2.10.29 can leave one at once, so there every stop looks.
   The look finds a save by the name of nats-server's function in a goroutine's stack, and a wait for a function that a version no longer has finds nothing and returns at once, so a server's start fails the test on a version that `knownServers` (`consumer_saves.go`) lacks.
   A lame duck and a failed start wait in the same way: a lame duck gives up with the waits of item 1, and a failed start at the end of a cleanup's stop.
   Before each member's stop, a cluster's registered cleanup reads every running member's local JetStream inventory and waits for each hosted copy of a replicated stream to report current when that stream has a leader among the members still running.
   It reads all accounts with `Jsz`'s account limit disabled, requests stream configurations to distinguish replicated streams from single-replica streams, and checks currentness through `JetStreamIsStreamCurrent`, which includes stream snapshot catch-up.
   Read errors, incomplete inventories and changed server handles remain unknown, not current.
   A member that restarted is read through its current server handle, and the selected member's handle must still match when its stop begins.
   The members then stop one at a time, preferring those leading the fewest streams, with a new dependency read after each completed stop.
   This keeps an observed live leader and its catching-up hosts running together: nats-server tears down a stopping server's internal messaging before waiting for JetStream shutdown, so stopping either one can interrupt catch-up.
   Cleanup does not wait for an absent leader, a new election, missing configured replicas, meta health or consumer health; a single-replica stream adds no live catch-up dependency.
   The inventory, leadership and currentness reads are not atomic, so catch-up can begin after a successful read and this check cannot eliminate every snapshot-related shutdown wait.
   Observation, polling and shutdown share the same absolute end, with no extra duration cap or stability delay; without a test binary deadline, all remain unbounded.
   If that end arrives, cleanup starts the remaining stops and reports begun and not-yet-begun stops with completed-member timings; only when it reports a late server does it also name the last unresolved member, account, stream and observed live leader, or the unknown or unfinished read.
   Only one observation can remain unfinished, and cleanup neither replaces a blocked reader nor joins it after the end.

3. Go test's alarm (`-test.timeout`) normally panics the binary with goroutine stacks.
   Where `deadline.sh` exports an end, two steps aim the alarm at it: `bazel/go/wrapper.sh` sets its starting value (below), and `testwait.Run`, in a binary whose TestMain calls it, caps it at what is left when it reads the clock (the cap has a 1 ms floor, and a shorter positive `-test.timeout` stays).
   Go starts the timer inside `m.Run` (not in a fuzz worker), after its own setup, so the alarm can come after that end, and Go's work at the timeout can delay the panic further or block it.
   That end is at least 5 s before the TERM where it is counted from Bazel's start and the limit is over 5 s (`LEGION_DEADLINE_FROM` `wrapper`, below).
   `deadline.sh` exports that budget as `TEST_TIMEOUT` (at least 1 s), and its end, in epoch seconds, as `LEGION_DEADLINE_END`: the budget counted from the test's start, and no later than the end of Bazel's own `TEST_TIMEOUT` from that start less 5 s (1 s after that start where either is 5 s or less).
   The test's start is that of Bazel's process-wrapper or linux-sandbox above the script, found by walking up `/proc/<pid>/stat` through processes whose environment (`/proc/<pid>/environ`) has the same `TEST_TIMEOUT` and the same `TEST_TMPDIR` (or the relative path `test-setup.sh` made it from), the wrapper included (a `linux-sandbox` whose environment the test may not read is taken as it is), so time spent before the script ran, in Bazel's launcher or a wrapper, counts.
   A parent with another `TEST_TIMEOUT`, as rules_itest gives its child, ends the walk, and the start is then that of the oldest process below it.
   The end is at least 5 s before the TERM only where the walk reached the wrapper and the limit (Bazel's `TEST_TIMEOUT`, or `deadline.sh`'s deadline) is over 5 s.
   In each other case it can come later, so the script names in `LEGION_DEADLINE_FROM` the start it used, and a Bun wait of `@legion/test-fixtures/deadline` that ends at `LEGION_DEADLINE_END` names it in its failure: `wrapper` (at least 5 s before the TERM), `short` (1 s after the start, where the limit is 5 s or less, so it can be less than 5 s before the TERM), `parent` (from the oldest process below a parent that set its own `TEST_TIMEOUT`; rules_itest's svcinit counts that from its own start, so time before svcinit ran is not counted, and the end can come after the TERM), `oldest` (the walk ended before the wrapper, at a process it could not read or one of another test, and the oldest process it reached is the start), `now` (no start could be read), or `own` (outside Bazel, with no `TEST_TIMEOUT`: at least 5 s before the TERM `deadline.sh` sends).
   `bazel/go/wrapper.sh`, which runs every public Go test's binary, sets `TEST_TIMEOUT` again where no case adapter is set (`--native` or `LEGION_GO_CASE_ADAPTER`): `LEGION_DEADLINE_END` less the epoch second it reads, less one (at least 1 s).
   rules_go's test main starts the binary's `-test.timeout` from it, and a `-test.timeout` flag on the command line overrides it.
   Go starts the alarm inside `m.Run`, so a TestMain that spends part of the budget first (a database template, a server, a build) would delay it past the TERM: every TestMain runs its tests through `testwait.Run(m)` (Envoy's and the daemon's `internal/testwait`, or `packages/envoy/testwait` in the tools module), directly, through `func() int { return testwait.Run(m) }` where a helper takes the function, or through a helper that takes `m` (`storetest.Main`, `cmdtest.Main`, the daemon's `testnats.Main`).
   `testwait.Run` shortens `-test.timeout` to what is left until `LEGION_DEADLINE_END`.
   `deadline.sh` also exports the budget as `LEGION_DEADLINE_BUDGET`, which nothing shortens: it is the target's deadline less 5 s, whatever the run has spent.
   Envoy's `testwait.Bubble` gives a `testing/synctest` bubble that much of its own clock (Bazel's `TEST_TIMEOUT` where the target has no deadline), so what a binary spent before the bubble decides none of its waits.

4. `deadline.sh` sends the run's process group TERM at the deadline.
   A rules_go test binary ignores it, and rules_itest's service runner kills its test binary on it, so the TERM itself gives no stacks.

5. KILL ends the run 30 s after the TERM.

Go's alarm runs only inside `m.Run`: it starts there and stops when `m.Run` returns.
So a hang in a TestMain's own work before `testwait.Run` (its setup) or after `m.Run` returns (its teardown) gets no alarm.
For that work, the shared `testwait` package, which every TestMain links through `testwait.Run`, arms in each test binary that `deadline.sh` runs, as the binary starts, a watchdog due 2 s past `LEGION_DEADLINE_END`: it prints a line that starts `testwait: the test binary still runs`, then every goroutine's stack, and leaves the binary running.
Where `LEGION_DEADLINE_FROM` is `wrapper` or `own`, it is due at least 3 s before the TERM; with another start (item 3) it can be due after the TERM.
A binary that starts after that time arms it as it starts, and Go can run the timer late, so the stacks can come later than the watchdog is due, or not at all if the binary ends first.
A `testwait` wait in that work (`InMain`, and the connects `storetest` bounds by `testwait.MainGiveUpAt`) gives up by the same margin (item 1) before the `-timeout` deadline counted from the process's start, naming what it waited for.

For a Bun target with no `deadline`, `bazel/bun/runner.sh` exports `LEGION_DEADLINE_END` itself: the end of Bazel's `TEST_TIMEOUT` counted from the test's start, less 5 s, found as `deadline.sh` finds it, so what ran before the runner counts; under rules_itest, which passes its child the `TEST_TIMEOUT` its services left, from the child's start.
Where `TEST_TIMEOUT` is 5 s or less, the end is 1 s after that start; rules_itest passes `TEST_TIMEOUT` less its services' startup rounded up to whole seconds, which is 0 after 59.2 s of a 60 s budget and below 0 after 60 s; the runner takes a value of 0 or below as no time left: the end is 1 s after the start, and the budget 0.
It names the start it used in `LEGION_DEADLINE_FROM` as `deadline.sh` does; with `oldest`, `now` or `parent`, the end can come after the TERM.
It exports `LEGION_DEADLINE_BUDGET` as `TEST_TIMEOUT` (0 where that is below 0), so a Go process under it reads, through `testwait.OuterBudget`, the budget it read from `TEST_TIMEOUT` with no end named; `OuterBudget` refuses a value of 0 or below, as it refused such a `TEST_TIMEOUT` before.

Envoy's private bus and listener request-option helpers fail the test when its give-up has already passed, before a nonpositive wait reaches nats.go.
Build those options on the test's own goroutine before starting background work.
