# What a test's deadline does when it passes

Bazel runs each test's `tools/test/test-setup.sh` under a runner: the first process of `linux-sandbox`'s namespace, or `process-wrapper` under `processwrapper-sandbox` and `local`.
Bazel arms the timer for the test's timeout (`TEST_TIMEOUT`) just after that runner starts, and sends `test-setup.sh`'s process group TERM when it fires.
`bazel/sh/test-path.sh`, which runs every test (`--run_under` in `.bazelrc`), reads the runner's start from `/proc` and exports that start plus `TEST_TIMEOUT` less 1 s, in epoch milliseconds, as `LEGION_ACTION_DEADLINE_MS`, so it comes about 1 s before Bazel's TERM: it reads the start and `/proc/uptime` to the 10 ms, so the stamp can land a few milliseconds late, which the time Bazel takes to arm its timer after the runner starts usually covers.
It takes the start from field 22 of the runner's `/proc/<pid>/stat`, in the kernel's clock ticks of 100 a second (`USER_HZ`, which `getconf CLK_TCK` prints), and reads the clock before `/proc/uptime`, so a pause between the two reads makes the stamp early, never late.
When the parent of `test-setup.sh` is neither runner, it counts from `test-setup.sh`'s own start, and prints a warning once it exports that stamp.
It exports nothing when it cannot read a start (no `/proc`, bash older than 5, or no `test-setup.sh` above it), or when that start lies more than `TEST_TIMEOUT` back.
Where `LEGION_ACTION_DEADLINE_MS` is already set, as in a `test-path.sh` that a test runs itself, it keeps that value and prints nothing.
A stamp is decimal digits with no sign and no leading zero, and an empty one is none: `deadline.sh` and every Go test binary that rules_go builds refuse any other value, so the test fails before it runs, naming the value.

So where `test-path.sh` counts from the runner, a Go test binary that rules_go builds, with a TestMain or without one, cuts `-test.timeout` to what is left until the stamp each time the flag is set (item 3 below).
Go starts go test's alarm, which prints every goroutine's stack, in `m.Run` from the flag's last value, so a cut alarm fires at the stamp plus any pause between that last set and `m.Run`.
A Go test binary that rules_go does not build, such as those that `//packages/envoy/scripts:forced_order_v2_10_29_test` builds with `go test -c`, gets no cut: its alarm counts its own `-test.timeout` from `m.Run`.
Without a stamp, the alarm counts `TEST_TIMEOUT` from `m.Run`, after the runner started, so Bazel's TERM can come first unless a `deadline`'s budget ends sooner.

A target with a `deadline` also runs under `bazel/sh/deadline.sh`, which bounds its whole run, setup and cleanup included.
A test's bounds come in this order, so a Go test binary that rules_go builds and that hangs inside `m.Run` prints every goroutine's stack before anything kills it, as long as the pause between the flag's last set and `m.Run` (item 3), and any stall after the alarm is due before the binary has printed the stacks, together take less than its alarm's lead:

1. A wait of `testwait` (both modules' `internal/testwait`) gives up 30 s before go test's alarm, naming what it waited for.
   Where the binary has less than 2 minutes, a quarter of its `-test.timeout` takes the place of those 30 s (`testwait.Margin`).
   Envoy's `Eventually` gives up after a minute, or a second before the alarm where that comes first.
   To run a target that ran out of time again with `go test`, give `-timeout` what its binary had, not the target's `deadline`: four times the figure in `gave up waiting for ... before the test binary's deadline`, where that figure is under 30 s and the binary had no `-testwait.margin`, and the wait is not Envoy's `Eventually`, whose figure is always that 1 s.
   With more time the waits give up later than they did in the failed run, so the run can pass where that one failed.
   In the daemon module, a binary's `-testwait.margin`, when above 0, takes the place of those 30 s; a quarter of its `-test.timeout` still takes the place of either where that quarter is less.
   The runtime suite (`internal/runtime/runtimetest`) runs each lifecycle in a child process of its test binary, with a `-test.timeout` 5 to 6 s short of its parent's deadline (`controlMargin`, 5 s, then cut to whole seconds) where that deadline is at least 6 s away, 1 s where it is nearer, and 0 where the parent has no deadline; the parent kills a child still running 2.5 s before its own deadline, after the child's alarm has had time to print its goroutines, and fails in the rest.
   It gives the child `-testwait.margin=2s` (`childMargin`), which is twice the longest time a measured child took from the end of its cut wait to its exit, rounded up to a whole second.
   In Bazel's shape, one suite test in each shard of a 60 s small target, over 4 build Jobs, 231 children printed the end of a cut wait and exited at most 0.959 s after it (a tmux Oh My Pi spawn); at least 2 more were cut without printing it, and their run times put their exits within 0.431 s of the cut.
   Such a child gets a 46 s to 48 s `-test.timeout`, so its waits get 44 s to 46 s, and that room must be at least 1.5 times the longest child body measured in that shape.
   The longest measured took 26.31 s (the tmux Claude Code lifecycle in build Job run `20261228T193307Z-63aeeae3a142-71c2`), so the room needs 39.47 s; that child ran 26.44 s of its 45 s and left 18.56 s.
   A local run of several control tests in one process on a loaded host can take longer, and can fail on time there: in two such runs at `a2a08290`, child bodies reached 40.52 s, and one child's cleanup started 11.377 s after its context ended.
   A child out of time fails at any check that needs time to pass, and can reach an assertion only on a state it reads as true after its time ended.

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
   Where `LEGION_DEADLINE_END` is set (by `deadline.sh`, or by `bazel/bun/runner.sh` in a Bun target with no `deadline`), the alarm also comes by about that end: in a binary with a TestMain, at that end plus any pause between `testwait.Run`'s set and `m.Run`, or sooner where `-test.timeout` was already shorter, since `testwait.Run` keeps the shorter value; in one without, about 1 s before that end, later by the time from `wrapper.sh`'s count to `m.Run`.
   Go's work at the timeout can delay the panic further or block it.
   `bazel/go/wrapper.sh`, which runs every public Go test's binary, sets `TEST_TIMEOUT` again where `LEGION_DEADLINE_END` is set and no case adapter is (`--native` or `LEGION_GO_CASE_ADAPTER`): the whole seconds left until `LEGION_DEADLINE_END` less one (at least 1 s), which rules_go makes the binary's `-test.timeout`, and which a `-test.timeout` flag on the command line overrides; otherwise it leaves `TEST_TIMEOUT` as it finds it.
   Go starts the alarm inside `m.Run`, so a TestMain that spends part of the budget first (a database template, a server, a build) would delay it past the TERM: every TestMain runs its tests through `testwait.Run(m)` (Envoy's and the daemon's `internal/testwait`, or `packages/envoy/testwait` in the tools module), directly, through `func() int { return testwait.Run(m) }` where a helper takes the function, or through a helper that takes `m` (`storetest.Main`, `cmdtest.Main`, the daemon's `testnats.Main`).
   `testwait.Run` cuts `-test.timeout` to the whole milliseconds left until `LEGION_DEADLINE_END` where that is shorter, and sets the flag again either way, so in a binary that rules_go builds the test main's cut counts what is left until `LEGION_ACTION_DEADLINE_MS` from there, just before `m.Run`.
   `deadline.sh` also exports the budget as `LEGION_DEADLINE_BUDGET`, which nothing shortens: it is the target's deadline less 5 s, whatever the run has spent.
   Envoy's `testwait.Bubble` gives a `testing/synctest` bubble that much of its own clock (Bazel's `TEST_TIMEOUT` where the target has no deadline), so what a binary spent before the bubble decides none of its waits.

4. `deadline.sh` sends the run's process group TERM at the deadline, and `test-setup.sh` passes Bazel's TERM to the test's process group.
   A rules_go test binary ignores it, and rules_itest's service runner kills its test binary on it, so the TERM itself gives no stacks.
   With `--check`, the wrapper preserves the inner's exit status and both output streams after TERM, and does not run the checker for a failed inner.
   When TERM ends a run past its deadline, `deadline.sh` returns 124 regardless of the inner's exit status.

5. KILL ends the run 30 s after `deadline.sh`'s TERM.

Go's alarm runs only inside `m.Run`: it starts there and stops when `m.Run` returns.
So a hang in a TestMain's own work before `testwait.Run` (its setup) or after `m.Run` returns (its teardown) gets no alarm.
For that work, the shared `testwait` package, which every TestMain links through `testwait.Run`, arms in each test binary that `deadline.sh` runs, as the binary starts, a watchdog due 2 s past `LEGION_DEADLINE_END`: it prints a line that starts `testwait: the test binary still runs`, then every goroutine's stack, and leaves the binary running on to the TERM.
Where `LEGION_DEADLINE_FROM` is `wrapper` or `own`, it is due at least 3 s before the TERM; with another start (below) it can be due after the TERM.
A binary that starts after that time arms it as it starts, and Go can run the timer late, so the stacks can come later than the watchdog is due, or not at all if the binary ends first.
A `testwait` wait in that work (`InMain`, and the connects `storetest` bounds by `testwait.MainGiveUpAt`) gives up by the same margin (item 1) before the `-timeout` deadline counted from the process's start, naming what it waited for.

The end that `deadline.sh` exports, which items 1 to 3 and the watchdog count to, is counted from the test's start.
`deadline.sh` exports its end, in epoch seconds, as `LEGION_DEADLINE_END`: its budget (the deadline less 5 s) counted from the test's start, no later than the end of Bazel's own `TEST_TIMEOUT` from that start less 5 s (1 s after that start where either is 5 s or less), and no later than `LEGION_ACTION_DEADLINE_MS` rounded down to the second.
It exports what is left until that end as `TEST_TIMEOUT`, at least 1 s; an end that has passed stays past, so a spent budget stays spent.
The test's start is that of Bazel's process-wrapper or linux-sandbox above the script, found by walking up `/proc/<pid>/stat` through processes whose environment (`/proc/<pid>/environ`) has the same `TEST_TIMEOUT` and the same `TEST_TMPDIR` (or the relative path `test-setup.sh` made it from), the wrapper included (a `linux-sandbox` whose environment the test may not read is taken as it is), so time spent before the script ran, in Bazel's launcher or a wrapper, counts.
A parent with another `TEST_TIMEOUT`, as rules_itest gives its child, ends the walk, and the start is then that of the oldest process below it.
The end is at least 5 s before the TERM only where the walk reached the wrapper and the limit (Bazel's `TEST_TIMEOUT`, or `deadline.sh`'s deadline) is over 5 s; there the stamp, about 1 s before the TERM, never comes first.
In each other case it can come later, so the script names in `LEGION_DEADLINE_FROM` the start it used, and a Bun wait of `@legion/test-fixtures/deadline` that ends at `LEGION_DEADLINE_END` names it in its failure: `wrapper` (at least 5 s before the TERM), `short` (1 s after the start, where the limit is 5 s or less, so it can be less than 5 s before the TERM), `parent` (from the oldest process below a parent that set its own `TEST_TIMEOUT`; rules_itest's svcinit counts that from its own start, so time before svcinit ran is not counted, and the end can come after the TERM), `oldest` (the walk ended before the wrapper, at a process it could not read or one of another test, and the oldest process it reached is the start), `now` (no start could be read), `action` (`LEGION_ACTION_DEADLINE_MS` came first, as where the walk stopped before the wrapper: about 1 s before the TERM that `test-path.sh` counted it from), or `own` (outside Bazel, with no `TEST_TIMEOUT`: at least 5 s before the TERM `deadline.sh` sends).

For a Bun target with no `deadline`, `bazel/bun/runner.sh` exports `LEGION_DEADLINE_END` itself: the end of Bazel's `TEST_TIMEOUT` counted from the test's start, less 5 s, found as `deadline.sh` finds it, so what ran before the runner counts; under rules_itest, which passes its child the `TEST_TIMEOUT` its services left, from the child's start.
Where `TEST_TIMEOUT` is 5 s or less, the end is 1 s after that start; rules_itest passes `TEST_TIMEOUT` less its services' startup rounded up to whole seconds, which is 0 after 59.2 s of a 60 s budget and below 0 after 60 s; the runner takes a value of 0 or below as no time left: the end is 1 s after the start, and the budget 0.
It names the start it used in `LEGION_DEADLINE_FROM` as `deadline.sh` does; with `oldest`, `now` or `parent`, the end can come after the TERM.
It exports `LEGION_DEADLINE_BUDGET` as `TEST_TIMEOUT` (0 where that is below 0), so a Go process under it reads, through `testwait.OuterBudget`, the budget it read from `TEST_TIMEOUT` with no end named; `OuterBudget` refuses a value of 0 or below, as it refused such a `TEST_TIMEOUT` before.

Envoy's private bus and listener request-option helpers fail the test when its give-up has already passed, before a nonpositive wait reaches nats.go.
Build those options on the test's own goroutine before starting background work.
