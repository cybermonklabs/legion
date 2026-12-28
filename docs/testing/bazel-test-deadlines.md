# What a test's deadline does when it passes

Bazel runs each test's `tools/test/test-setup.sh` under a runner: the first process of `linux-sandbox`'s namespace, or `process-wrapper` under `processwrapper-sandbox` and `local`.
Bazel arms the timer for the test's timeout (`TEST_TIMEOUT`) just after that runner starts, and sends `test-setup.sh`'s process group TERM when it fires.
`bazel/sh/action-deadline.sh` prints that runner's start, read from `/proc`, plus the test's timeout less 1 s, in epoch milliseconds, so the stamp comes about 1 s before Bazel's TERM: it reads the start and `/proc/uptime` to the 10 ms, so the stamp can land a few milliseconds late, which the time Bazel takes to arm its timer after the runner starts usually covers.
`bazel/go/wrapper.sh`, which runs every public Go test, and `bazel/sh/deadline.sh`, which runs every test with a `deadline`, export it as `LEGION_ACTION_DEADLINE_MS`; a shell or browser test with no `deadline` gets none and reads none.
The script takes the start from field 22 of the runner's `/proc/<pid>/stat`, in the kernel's clock ticks of 100 a second (`USER_HZ`, which `getconf CLK_TCK` prints), and reads the clock before `/proc/uptime`, so a pause between the two reads makes the stamp early, never late.
It takes the timeout from the `TEST_TIMEOUT` that `test-setup.sh` started with, since rules_itest's service runner takes the time its services took to start off that variable, and `deadline.sh` sets it to a budget.
When the parent of `test-setup.sh` is neither runner, it counts from `test-setup.sh`'s own start, and prints a warning beside that stamp.
It prints nothing when it cannot read a start (no `/proc`, bash older than 5, or no `test-setup.sh` above it), or when that start lies more than the timeout back, and the test then runs with no stamp.
Where `LEGION_ACTION_DEADLINE_MS` is already set, `wrapper.sh` and `deadline.sh` keep that value, so a Go test with a `deadline` has the one `deadline.sh` exports.
Both fail before the test runs, naming the file, where the target's runfiles lack `action-deadline.sh`; the Go macros and those that take a `deadline` declare it.
`deadline.sh` run outside Bazel takes no stamp, and neither does a `wrapper.sh` that a test runs on runfiles of its own (`LEGION_GO_CASE_RUNFILES`).
A stamp is decimal digits with no sign and no leading zero, and an empty one is none: `deadline.sh` and every Go test binary that rules_go builds refuse any other value, so the test fails before it runs, naming the value.

So where the stamp counts from the runner, a Go test binary that rules_go builds, with a TestMain or without one, cuts `-test.timeout` to what is left until the stamp each time the flag is set (item 3 below).
Go starts go test's alarm, which prints every goroutine's stack, in `m.Run` from the flag's last value, so a cut alarm fires at the stamp plus any pause between that last set and `m.Run`.
A Go test binary that rules_go does not build, such as those that `//packages/envoy/scripts:forced_order_v2_10_29_test` builds with `go test -c`, gets no cut: its alarm counts its own `-test.timeout` from `m.Run`.
Without a stamp, the alarm counts `TEST_TIMEOUT` from `m.Run`, after the runner started, so Bazel's TERM can come first unless a `deadline`'s budget ends sooner.

A target with a `deadline` also runs under `bazel/sh/deadline.sh`, which bounds its whole run, setup and cleanup included.
A test's bounds come in this order, so a Go test binary that rules_go builds and that hangs inside `m.Run` prints every goroutine's stack before anything kills it, as long as the pause between the flag's last set and `m.Run` (item 3), and any stall after the alarm is due before the binary has printed the stacks, together take less than its alarm's lead:

1. A wait of `testwait` (both modules' `internal/testwait`) gives up 30 s before go test's alarm, naming what it waited for.
   Where the binary has less than 2 minutes, a quarter of its `-test.timeout` takes the place of those 30 s, in Envoy's waits (`testwait.Margin`) and in the daemon module's `Receive` and `Returns`.
   Envoy's `Eventually` gives up after a minute, or a second before the alarm where that comes first.
   To run a target that ran out of time again with `go test`, give `-timeout` what its binary had, not the target's `deadline`: four times the figure in Envoy's `gave up waiting for ... before the test binary's deadline`, where that figure is under 30 s and the wait is no `Eventually`, whose figure is always that 1 s.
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

3. Go test's alarm (`-test.timeout`) panics the binary with every goroutine's stack.
   In a Go test binary that rules_go builds, under a stamp, its test main (`patches/rules_go-case-cap.patch`) cuts `-test.timeout` to the whole milliseconds left until the stamp (at least 1 ms), and cuts each value set to it later (`TEST_TIMEOUT`, the command line, a TestMain) the same way as it is set.
   Go starts the alarm in `m.Run` from the flag's last value, so a cut alarm fires at the stamp plus any pause between that last set and `m.Run`, or 1 ms into `m.Run` where the stamp had passed at that set.
   Under `deadline.sh` it also comes by about the end of its budget, which falls 5 s before `deadline.sh`'s TERM, or sooner where `LEGION_ACTION_DEADLINE_MS` comes first, since the TERM stays at the deadline: in a binary with a TestMain, at that end plus any pause between `testwait.Run`'s set and `m.Run`, or sooner where `-test.timeout` was already shorter, since `testwait.Run` keeps the shorter value; in one without, about 1 s before that end, later by the time from `wrapper.sh`'s count to `m.Run`.
   `deadline.sh` exports that budget as `TEST_TIMEOUT` (at least 1 s), and its end, in epoch seconds, as `LEGION_DEADLINE_END`; where `LEGION_ACTION_DEADLINE_MS` comes first, the budget ends there, rounded down to the second, but the 1 s floor holds, so a stamp that falls in or before the second `deadline.sh` starts in gives an end past it.
   `bazel/go/wrapper.sh`, which runs every public Go test's binary, sets `TEST_TIMEOUT` again under `deadline.sh`, to the whole seconds left until `LEGION_DEADLINE_END` less one (at least 1 s), which rules_go makes the binary's `-test.timeout`; without `deadline.sh` it leaves `TEST_TIMEOUT` as it finds it.
   Go starts the alarm inside `m.Run`, so a TestMain that spends part of the budget first (a database template, a server, a build) would delay it past the TERM: every TestMain runs its tests through `testwait.Run(m)` (Envoy's and the daemon's `internal/testwait`, or `packages/envoy/testwait` in the tools module), directly, through `func() int { return testwait.Run(m) }` where a helper takes the function, or through a helper that takes `m` (`storetest.Main`, `testnats.Main`, `cmdtest.Main`).
   `testwait.Run` cuts `-test.timeout` to the whole milliseconds left until `LEGION_DEADLINE_END` where that is shorter, and sets the flag again either way, so in a binary that rules_go builds the test main's cut counts what is left until `LEGION_ACTION_DEADLINE_MS` from there, just before `m.Run`.
   `deadline.sh` also exports the budget as `LEGION_DEADLINE_BUDGET`, which nothing shortens: it is the target's deadline less 5 s, whatever the run has spent.
   Envoy's `testwait.Bubble` gives a `testing/synctest` bubble that much of its own clock (Bazel's `TEST_TIMEOUT` where the target has no deadline), so what a binary spent before the bubble decides none of its waits.
   Bazel's `testmainrun` analyzer rejects other uses of `(*testing.M).Run` in each package it compiles, including race builds.

4. `deadline.sh` sends the run's process group TERM at the deadline, and `test-setup.sh` passes Bazel's TERM to the test's process group.
   A rules_go test binary ignores it, and rules_itest's service runner kills its test binary on it, so the TERM itself gives no stacks.

5. KILL ends the run 30 s after `deadline.sh`'s TERM.

Go's alarm runs only inside `m.Run`: it starts there and stops when `m.Run` returns.
So a hang in a TestMain's own work before `testwait.Run` (its setup) or after `m.Run` returns (its teardown) gets no alarm.
For that work, the shared `testwait` package, which every TestMain links through `testwait.Run`, arms in each test binary that `deadline.sh` runs a watchdog that prints every goroutine's stack 2 s past `LEGION_DEADLINE_END`, after a line that starts `testwait: the test binary still runs`, and leaves the binary running on to the TERM; where the budget ends 5 s before `deadline.sh`'s TERM, that is 3 s before it.
A `testwait` wait in that work (`InMain`, and the connects `storetest` bounds by `testwait.MainGiveUpAt`) gives up by the same margin (item 1) before the `-timeout` deadline counted from the process's start, naming what it waited for.

Envoy's private bus and listener request-option helpers fail the test when its give-up has already passed, before a nonpositive wait reaches nats.go.
Build those options on the test's own goroutine before starting background work.
