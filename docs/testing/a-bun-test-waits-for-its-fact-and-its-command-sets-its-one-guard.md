# A Bun test waits for its fact, and its command sets its one guard

- Under real timers, wait for a fact through `@legion/test-fixtures/wait` (`until`, `settled`), and give the wait no duration.
  Each wait ends at its row's deadline: the newest mark of the row-deadline preload plus the command's `--timeout`, less a margin, so that the wait's own failure prints before Bun's timeout ends the row (`packages/test-fixtures/src/wait.ts`).
  Under Bazel, the wait ends instead at the end of the target's budget (`LEGION_DEADLINE_END`, which `bazel/sh/deadline.sh` exports for a target with a `deadline` and `bazel/bun/runner.sh` for any other Bun target, about 5 s before Bazel's TERM, as `docs/testing/bazel-test-deadlines.md` describes) where that comes first, so a row that starts late, or a file with a guard of its own, still names its fact before the TERM, unless the wall clock steps between the export of the end and the moment the wait reads it against (`packages/test-fixtures/ARCHITECTURE.md`), or a probe blocks the process past it: the wait runs its probe before it arms its timer, so a probe that blocks (such as `Bun.spawnSync`) holds the failure until it returns.
  A probe that throws ends the wait at once, so a probe that reads a report which makes its fact impossible throws.
  `until` and `settled` refuse to start under `jest.useFakeTimers()`, because those timers hold `performance.now()` and every timer still until the test advances them (`packages/test-fixtures/src/wait.ts`).
  In a Dispatch `web/src` test, a Testing Library `waitFor` or `findBy*` query that sets no `timeout` of its own is this path too, because `packages/dispatch/web/src/__tests__/setup.ts` takes its budget from `timeLeft()`; a Testing Library wait under fake timers is not.
  Outside `bun test`, a Bun driver takes its deadline from `LEGION_PROOF_DEADLINE_MS`, epoch milliseconds its script sets, and with neither a wait refuses to start.
  A shell process a row starts can take that same deadline as `Date.now() + Math.floor(timeLeft())`.
  Its fact loops compare epoch milliseconds with `LEGION_PROOF_DEADLINE_MS`, so the shared wait's margin leaves time for their diagnostic before the case guard ends the process.
  A row that stops the shell itself, at a bound of its own, gives the loops a deadline a little before that bound (`controller-p0-run.test.ts`).

- A row that reads which deadline the code arms with `AbortSignal.timeout` can hold it through `@legion/test-fixtures/held-deadlines`: `holdDeadlines(ms)` holds every deadline of that length the code arms.
  `end` times out the deadlines held so far, and one armed later is held until the next `end`; `restore` puts the real `AbortSignal.timeout` back and times out none.
  A hold proves which deadline ends the wait: one the code armed at another length is never held, and a row that waits for the held one to be armed fails at its deadline, naming the wait.
  It does not prove that the code did not end before that deadline, because holding one deadline stops no other real timer.
  A row that must show "not before" runs the code on the fake clock, moves it to `ms - 1` and reads the code there, then moves the last 1 ms (`atDeadline` in `packages/envoy-client/src/__tests__/nats-credential-deadlines.test.ts`).

- Outside `packages/dispatch/e2e` and `packages/dispatch/web/src`, the sleep rule's Bazel tests (the test `sleep_rule` of each package that holds such a file, which `packages/test-fixtures/sleep-rule/sleep_rule.bzl` declares, and `//packages/test-fixtures/sleep-rule:policy`) report each real-clock sleep in a `*.test.ts`, `*.test.tsx` or `*.e2e.ts` file, with its file and line:
  `Bun.sleep`, `Bun.sleepSync`, `realTime` of `@legion/test-fixtures/fake-clock`, `waitForTimeout`, and a promise that only waits for `setTimeout`.
  The rule reads the test file alone, so a sleep inside a helper of another module, such as `span` and `quiet` of `@legion/test-fixtures/wait`, is not reported where a test calls it.
  The comments of `packages/test-fixtures/sleep-rule/no-test-sleep.grit` describe each form.
  A form added to the rule needs its word in `REPORTED_WORDS` of `check-package.ts` beside it, which gives the rule only the files that hold such a word.

  Move a timer of the code under test to Bun's fake clock.
  Wait for a fact with `until` or `settled`, or with `turnsUntil` under fake timers.
  A file that keeps a reported sleep needs an entry in `packages/test-fixtures/sleep-rule/bun-sleep-allowlist.json` and a reason of at least eight words.
  Only an outside process, an outside server or elapsed time that the test measures justifies an exception.
  New test files replace reported sleeps, and a removed entry cannot come back once the base list omits it.

- Under `jest.useFakeTimers()`, wait for a fact in real time while fake time stays still.
  For one fact, use `turnsUntil(what, done, { state, each, turn })` (`@legion/test-fixtures/fake-clock`), which takes no duration.
  It turns the real event loop until its fact holds and ends at the row's deadline, read in real time on an alarm armed at each mark of the row-deadline preload, since the fake clock holds every clock the row could read (`packages/test-fixtures/src/deadline.ts`).
  For a fact that a promise carries, use `settledInRealTime(what, promise, state)` of the same module.
  For a race of a fact's outcomes, race them against `realTimeDeadline` (`@legion/test-fixtures/deadline`), which reads the row's deadline in real time.
  No path may take a duration of its own.
  A wait for a fact moves no fake time: keep an advance of the clock only where the test's scenario needs it.
  In `packages/claude-envoy/tests/answering-session.ts`, a row starts on real timers, and from `fakeClock` a row moves fake time only by explicit `pass(ms)` steps, each of which waits until no store call or answer is in flight, so a measured bound (a stop deadline, a retry spacing) never jumps while record work is pending.
  While a store call or an answer is in flight, each wait of that harness under fake timers (`pass`, `passUntil`, `passThrough`, a session's `end` and the row's teardown) lets fake time follow real elapsed time, read from a clock of another realm (`node:vm`), so the retry timer a store call arms (the 5 ms lock retry) fires at real pace and record and file work takes the real time it takes, as in production.
  Bun keeps a timer armed before `jest.useFakeTimers()` on the real clock and drops every fake timer still pending at `jest.useRealTimers()`, so a row whose bound rests on a timer its session arms as it starts (the 250 ms poll of the Codex delivery in `codex-managed-accept.test.ts`) starts that session under fake timers, and `realClock` throws while a session's end is pending: the row awaits that end on the fake clock first.
  A promise that holds a row's scenario (a gate on a row, an ask or a command, a held or silent save) comes from the harness's `gate()` or `hold()`, and the row's teardown opens each one before it ends the row's sessions.
  Where the fake time a bound needs depends on file work that no tracker sees (Bun's `process.getActiveResourcesInfo()` lists none), the row moves the clock one second per turn until its fact, through `turnsUntil`'s `turn` option, so the command's guard and not a count of fake seconds ends the wait.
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
  The preload marks the start of each row, the end of each row's body, the end of each row and the start of a run, on Bun's fake clock too, so each wait of a row ends before the row's guard, and so does a wait in a `beforeAll` or in a row's first `afterEach`.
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
  Bazel ends a `small` target at its timeout (60 s unless set otherwise), and the rows of one file run one after another, so a late row's wait ends at the budget's end where that comes before its guard, and names its fact there.
  Where a target's rows start many processes, give each file few rows, so that the files share the target's CPUs under `--parallel`, and pass a guard that fits after a file's earlier rows as the target's own `--timeout` (`_CODEX_ROLE_TESTS` in `packages/claude-envoy/BUILD.bazel`).
  Code under test that syncs small files can wait seconds for a busy disk, so such rows keep their state under `memoryRoot()` of `@legion/test-fixtures/memory-root`.
  Tests written before this rule still set guards of their own (`git grep -n setDefaultTimeout -- '*.ts'` lists the files);
  each moves to its command's guard as it is carried to the shared wait, unless the migration must preserve its existing guard.
  A preserved guard is declared with `useRowGuard` and kept unchanged in the native row or hook timeout.
  A hook with a native timeout of its own whose work waits through the shared wait, such as an `afterEach` whose stops wait for a server's processes to end, calls `useRowGuard` with that timeout as its first statement: the preload's mark at the end of the row's body forgets the row's guard, so without it the hook's waits end by the command's guard, after Bun's kill of the hook, and name nothing (`packages/claude-envoy/tests/codex-shared-fixture.ts`).
  Such an `afterAll` calls `restartRowGuard` with that timeout instead, which counts the guard from the hook's start: a `beforeAll` that failed runs no row, so no mark directly precedes the `afterAll`, and a guard counted from the run's start ends each of its waits at once when the `beforeAll` took longer than the guard (`packages/claude-envoy/tests/codex-shared-real.test.ts`).

- The guard belongs on the command line, because Bun 1.4.4 gives no other way to raise it across a whole non-parallel run.
  It reads no `[test] timeout` from `bunfig.toml`, and a `setDefaultTimeout` from a preload holds only for the first file of a non-parallel (shared-process) `bun test`:
  a two-file run with `setDefaultTimeout(20000)` in a preload passed the first file's 8 s row and timed the second file's out at 5000 ms, and a `setDefaultTimeout` inside a `beforeEach` changes nothing, because a row's guard is fixed when the row is registered.
  Under `--parallel` each file is its own process and reloads the preload, so a preload's `setDefaultTimeout` does hold there.
  So `packages/test-fixtures` and `packages/pi-envoy`, which run non-parallel, keep `--timeout` in their `test` scripts, and a plain `bun test` in them (no `--timeout`) gives each row Bun's 5000 ms default, not the script's guard.
  `packages/pi-legion`'s `test:main` runs `--parallel=4`, so it sets the guard through a preload (`test-timeout-preload.ts`):
  inside a `--test-worker` it calls `setDefaultTimeout` beside `@legion/test-fixtures/deadline`'s `declareGuard`, so Bun's kill and the shared wait's deadline are one length for every worker.
  It sets neither outside a worker, because a non-parallel `bun test` would raise the deadline for the first file alone, so `bun test` (and a `--parallel` run of a single file, which takes no worker) keeps Bun's 5000 ms, as on main;
  only the `--parallel=4` `bun run test:main` gets the 300000 ms guard.
  The declared guard wins over the command line, so the worker `--timeout=5000` that `--parallel` injects does not lower it;
  a package that declares none takes the command line's `--timeout`, unchanged.
