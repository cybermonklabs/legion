# A Bun test waits for its fact, and its command sets its one guard

- Under real timers, wait for a fact through `@legion/test-fixtures/wait` (`until`, `settled`), and give the wait no duration.
  Each wait ends at the earlier of two moments: its row's deadline, the newest mark of the row-deadline preload plus the command's `--timeout` less a margin, so that the wait's own failure prints before Bun's timeout ends the row; and the end of the target's budget (`LEGION_DEADLINE_END`, 5 s before the target's TERM), so that a wait still open at the end of the target prints too (`packages/test-fixtures/src/wait.ts`, `packages/test-fixtures/src/deadline.ts`).
  Every Bun target has that end without doing anything: `bazel/sh/deadline.sh` exports it for a target with a `deadline`, and for every other one `bazel/bun/runner.sh` exports it as its first step, from Bazel's `TEST_TIMEOUT`, so the runner's copy, its install and a `before` script count against it.
  Bazel's clock starts before the runner, so what runs ahead of it, `bazel/sh/test-path.sh` and `bazel/tools/with-tools.sh`, is not counted (rules_itest's svcinit takes its servers' start-up off `TEST_TIMEOUT` itself).
  So a Bun target takes a `deadline` only where its own setup before the runner takes long: `deadline.sh` starts ahead of that setup, and its end counts it.
  A probe that throws ends the wait at once, so a probe that reads a report which makes its fact impossible throws.
  `until` and `settled` refuse to start under `jest.useFakeTimers()`, because those timers hold `performance.now()` and every timer still until the test advances them (`packages/test-fixtures/src/wait.ts`).
  In a Dispatch `web/src` test, a Testing Library `waitFor` or `findBy*` query that sets no `timeout` of its own is this path too, because `packages/dispatch/web/src/__tests__/setup.ts` takes its budget from `timeLeft()`; a Testing Library wait under fake timers is not.
  Outside `bun test`, a Bun driver takes its deadline from `LEGION_PROOF_DEADLINE_MS`, epoch milliseconds its script sets, and with neither a wait refuses to start.
  A shell process a row starts can take that same deadline as `Date.now() + Math.floor(timeLeft())`.
  Its fact loops compare epoch milliseconds with `LEGION_PROOF_DEADLINE_MS`, so the shared wait's margin leaves time for their diagnostic before the case guard ends the process (`controller-p0-run.test.ts`).

- Every Bun run that Bazel starts also loads `bazel/bun/row-alarm.ts`, which the runner adds on the `--preload` line that adds `bazel/bun/case-caps.ts`, so no target has to name it.
  A row that starts after `LEGION_DEADLINE_END` fails with `this row started after the end of the target's budget (LEGION_DEADLINE_END), so it was not run`.
  If the process still runs 1 s after that end (or 1 s after the file loads, if that is later), the alarm fails the run before the TERM, with `still running 1 s after the target's end: <title>, <title>` while row bodies or hooks run, and with `no row's body was running 1 s after the target's end: a hook or the clean-up still runs` while none does; 1 s later, if the process still runs, it exits with status 1, in one process as in a `--parallel` worker, so a passing run whose clean-up goes on past that moment fails too.
  The exit cuts Bun's own ending short: the log keeps the rows Bun printed and the alarm's words, but the run's summary and its JUnit report may be missing, which `runner.sh` reads as the run's own failure, and a server that a hook started gets no clean-up from the test.
  `case-caps.ts` keeps an entry for each row body and each `beforeAll`, `afterAll`, `beforeEach` and `afterEach` while it runs, which it removes when it ends or calls its done callback, so the alarm names the rows by title and a hook as `afterAll in <file>`.
  A hook has the target's time, as a row does, since Bun gives it the command's `--timeout`; a file may give a hook a shorter limit of its own as its timeout argument.
  It also removes it when the row's own limit passes, where Bun fails the row and its body never settles, but only where it knows that limit: the row's own timeout, else the `--timeout` the runner passed (`LEGION_BUN_TIMEOUT_MS`), raised by any `setDefaultTimeout` a test file calls.
  Every process below the runner inherits that variable, so it trusts the figure only in the Bun the runner started, whose PID the runner exports as `LEGION_BUN_TIMEOUT_PID` (it starts Bun by `exec`), and in that Bun's `--parallel` workers, its children whose command line holds `--test-worker`; a `bun test` a row starts names a `--timeout` of its own.
  Anywhere else, where a preload of the package's `bunfig.toml` could have raised the limit unseen, or where no runner set it, the limit is unknown and the entry stays until the body ends: a row Bun failed at its limit then stays listed, since its body still pends, where a guessed limit could unlist a row that still hangs and make the alarm blame a hook.
  A sequential row fails by its own name; a concurrent row is named in the alarm's message only, since Bun cannot fail it there.
  A row Bun already failed at its own limit leaves the list where that limit is known, and stays in it, named again, where it is not.
  Under `--parallel` each worker process loads the preload and has an alarm of its own.
  A synchronous call that never returns holds the event loop, so no alarm runs and Bazel's TERM ends the target, as it did before.
  The row-deadline preload, `@legion/test-fixtures/row-deadline`, is another file: its marks give the shared wait each row's start, and a package loads it through its `bunfig.toml` or its command, as below.
  A `bun test` a person runs by hand loads neither the runner's preloads nor its end.

- Outside `packages/dispatch/e2e` and `packages/dispatch/web/src`, the sleep rule's Bazel tests (the test `sleep_rule` of each package that holds such a file, which `packages/test-fixtures/sleep-rule/sleep_rule.bzl` declares, and `//packages/test-fixtures/sleep-rule:policy`) report each real-clock sleep in a `*.test.ts`, `*.test.tsx` or `*.e2e.ts` file, with its file and line:
  `Bun.sleep`, `Bun.sleepSync`, `realTime` of `@legion/test-fixtures/fake-clock`, `waitForTimeout`, and a promise that only waits for `setTimeout`.
  The rule reads the test file alone, so a sleep inside a helper of another module, such as `span` and `quiet` of `@legion/test-fixtures/wait`, is not reported where a test calls it.
  The comments of `packages/test-fixtures/sleep-rule/no-test-sleep.grit` give each form, and the headers of `check-package.ts` and `check-policy.ts` beside it give each check and each exit status.

  Move a timer of the code under test to Bun's fake clock.
  Wait for a fact with `until` or `settled`, or with `turnsUntil` under fake timers.
  A file that keeps a reported sleep needs an entry in `packages/test-fixtures/sleep-rule/bun-sleep-allowlist.json` and a reason of at least eight words.
  Only an outside process, an outside server or elapsed time that the test measures justifies an exception.
  New test files replace reported sleeps, and a removed entry cannot come back once the base list omits it.

- Under `jest.useFakeTimers()`, wait for a fact in real time while fake time stays still.
  For one fact, use `turnsUntil(what, done, { state, each, turn })` (`@legion/test-fixtures/fake-clock`), which takes no duration.
  It turns the real event loop until its fact holds and ends at the row's deadline or the end of the target's budget, whichever comes first, read in real time, since the fake clock holds every clock of the row's realm (`performance.now()`, `Date.now()`, `process.hrtime`, `Bun.nanoseconds`, `Temporal.Now`): on an alarm armed at each mark of the row-deadline preload, or, with no mark, at the wait's own start, read from `Date.now()` of a realm of its own, which the fake clock does not hold (`packages/test-fixtures/src/deadline.ts`).
  For a fact that a promise carries, use `settledInRealTime(what, promise, state)` of the same module, which ends at the same deadline, read the same way.
  For a race of a fact's outcomes, race them against `realTimeDeadline` (`@legion/test-fixtures/deadline`), which both of them read, and which gives that deadline in real time.
  No path may take a duration of its own.
  A wait for a fact moves no fake time: keep an advance of the clock only where the test's scenario needs it.
  `turnsUntil` also serves under real timers, through its `turn` option, where a wait must read its fact after each turn rather than poll it on an interval: `settleReads` (`packages/dispatch/web/src/features/issue-page/shared-controls-fixture.tsx`, through `onRealTurns`) turns the event loop one turn at a time.
  A wait for a paint the page builds over zero-delay tasks steps those tasks instead (`stepPageTasks`, `packages/dispatch/web/src/__tests__/page-tasks.ts`), so the wait takes the paint's own time and not one timer turn of the machine for each task.

- On either clock path, for a fact a promise carries, observe its fulfilment and its rejection immediately, and track completion separately from its value.
  A falsy value or a rejection must not leave the wait pending.
  Keep the assertion on the result, or rethrow the original error.
  Under real timers, `settled` observes both outcomes and returns fulfilled values even when they are falsy.
  `settled` and `settledInRealTime` turn the event loop between the promise and the test's next statement, so the code under test can go on first.
  Where the test must act or read before it does, hold the stand-in there, or let the wait reject the stand-in's own promise (`FakeNats.settled`, `packages/claude-envoy/tests/channel-session-harness.ts`).

- A command whose rows wait through the shared wait or `turnsUntil` loads the row-deadline preload, `--preload @legion/test-fixtures/row-deadline`, as the `test` script of `packages/cipher-client` does.
  `packages/envoy-client`, `packages/pi-envoy` and `packages/pi-legion` load it through their `bunfig.toml`, so a bare `bun test` there loads it too.
  The preload marks the start of each row, the end of each row's body, the end of each row and the start of a run, so each wait of a row ends before the row's guard, and so does a wait in a `beforeAll` or in a row's first `afterEach`.
  Without it a wait counts from its own start, and its failure says so.
  A hook that no mark directly precedes counts from an earlier mark, so its waits end earlier than its own clock would allow, never later (`packages/test-fixtures/src/row-deadline.ts`).
  So a row's second `afterEach` counts from the mark before its first, and the time the first took is gone from it.

- A command sets one guard, its `--timeout`.
  A row or a hook sets no timeout of its own by default, neither a third argument to `test` or `beforeAll` nor a `setDefaultTimeout`: a native override alone does not declare the shared wait's guard.
  The exceptions are a row whose existing guard must be preserved, or whose work needs more than the command's guard by design, such as one that starts a cold role pane (5-6 s, more than Bun's 5000 ms default), which calls `@legion/test-fixtures/deadline`'s `useRowGuard(ms)` for the shared wait's deadline and passes the same value as `test`'s third argument, which Bun honours as the row's kill under `bun test`, `--parallel` and `bun run test` alike, so the two agree in every mode (the guard is forgotten at the next mark, so it belongs to that one row);
  a row whose subject begins only after a setup it does not test, such as a cold pane's start, which bounds the setup with `useRowGuard` and, once the setup is done, calls `restartRowGuard(ms)`, so the subject's waits end by that call plus `ms` whatever the setup took, and passes the sum of both guards as `test`'s third argument (the stuck-tool row of `packages/pi-legion/extensions/controller-start-omp.test.ts`);
  and if that row's own cleanup runs past the command's guard in raw awaits (no shared wait), its `afterEach` passes the same value as its own hook timeout, which Bun arms a clock of its own for;
  and a hook or a row whose work is one measured download or one measured process run with no shared wait in it.
  Such a row takes a guard of its own, at least twice its slowest reading on a machine that runs the suite (CI's, or a dev box's); the number lives in its `useRowGuard` and `test` call, and the commit or pull request that sets it gives the readings and their runs.
  `@legion/test-fixtures/row-clock`'s `onRowClock(limitMs, run)` gives a row's own guard to `useRowGuard` and to each process that `spawnWithin` or `spawnWithinAsync` starts in `run`'s async chain until `run` settles (`rowWithLimit` in `packages/pi-legion/scripts/skill-scenarios/test-limit.ts` calls it).
  A file whose rows need a much larger guard than the rest runs in a second `bun test` command of the same script, with its own `--timeout` and the same preload.
  Tests written before this rule still set guards of their own (`git grep -n setDefaultTimeout -- '*.ts'` lists the files);
  each moves to its command's guard as it is carried to the shared wait, unless the migration must preserve its existing guard.
  A preserved guard is declared with `useRowGuard` and kept unchanged in the native row or hook timeout.
  A hook with a native timeout of its own whose work waits through the shared wait, such as an `afterEach` whose stops wait for a server's processes to end, calls `useRowGuard` with that timeout as its first statement: the preload's mark at the end of the row's body forgets the row's guard, so without it the hook's waits end by the command's guard, after Bun's kill of the hook, and name nothing (`packages/claude-envoy/tests/codex-shared-fixture.ts`).

- The guard belongs on the command line, because Bun 1.4.4 gives no other way to raise it across a whole non-parallel run.
  It reads no `[test] timeout` from `bunfig.toml`, and a `setDefaultTimeout` from a preload holds only for the first file of a non-parallel (shared-process) `bun test`:
  a two-file run with `setDefaultTimeout(20000)` in a preload passed the first file's 8 s row and timed the second file's out at 5000 ms, and a `setDefaultTimeout` inside a `beforeEach` changes nothing, because a row's guard is fixed when the row is registered.
  Under `--parallel` each file is its own process and reloads the preload, so a preload's `setDefaultTimeout` does hold there.
  So `packages/test-fixtures` and `packages/pi-envoy`, which run non-parallel, keep `--timeout` in their `test` scripts; a plain `bun test` in them (no `--timeout`) run by hand gives each row Bun's 5000 ms default, not the script's guard, and run by Bazel the 60 s case cap held down to what is left of the target's budget (`bazel/bun/case-timeout.sh`), which the runner gives every command it starts whose own words name no `--timeout`.
  `packages/pi-legion`'s `test:main` runs `--parallel=4`, so it sets the guard through a preload (`test-timeout-preload.ts`):
  inside a `--test-worker` it calls `setDefaultTimeout` beside `@legion/test-fixtures/deadline`'s `declareGuard`, so Bun's kill and the shared wait's deadline are one length for every worker.
  It sets neither outside a worker, because a non-parallel `bun test` would raise the deadline for the first file alone, so a non-parallel `bun test`, and a `--parallel` run of a single file, which takes no worker, keep Bun's 5000 ms when a person runs them by hand, and take the runner's case cap, held down to what is left of the target's budget, under Bazel;
  only the `--parallel=4` `bun run test:main` gets the 300000 ms guard.
  The declared guard wins over the command line, so the worker `--timeout=5000` that `--parallel` injects does not lower it;
  a package that declares none takes the command line's `--timeout`, unchanged.
