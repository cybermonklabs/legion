# What a Bun test's waits end by under Bazel

Bazel's TERM at the end of a test's timeout ends the run as a `TIMEOUT` that names no wait and no row.
So each Bun test under Bazel has a budget that ends before the TERM, and what still runs at its end fails there, named.

`bazel/sh/test-path.sh`, the first process of every test (`.bazelrc`'s `--run_under`), exports the end of the test's Bazel timeout as `LEGION_TEST_END`, in epoch seconds, where that variable is unset or empty.
It takes Bazel's own `TEST_TIMEOUT` there because two later programs lower it: `deadline.sh` to its own budget, and rules_itest's svcinit by the seconds a service test's servers took to start.
`bazel/bun/runner.sh` exports the end of the budget once, as `LEGION_BUN_BUDGET_END_MS` in epoch milliseconds: `LEGION_TEST_END` less a margin of 5 s, or `deadline.sh`'s `LEGION_DEADLINE_END` where that is earlier, which already has that script's lead out of it.
So `bun test`, a script's `bun test`, each `--parallel` worker and each Bun program a test starts with its environment read one moment.
With neither variable set there is no budget.

- Each wait of `@legion/test-fixtures/wait`, and `turnsUntil`, ends at the earlier of the budget's end and its row's guard less the guard's margin, and its failure names which of the two it was ([A Bun test waits for its fact, and its command sets its one guard](a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md)).
  In a Bun program that is not `bun test`, a wait ends at the earlier of the budget's end and `LEGION_PROOF_DEADLINE_MS`, which that program still needs.
  A guard that a row sets after `jest.useFakeTimers()` arms its alarm from the fake clock's reading, so that alarm can come after the row's guard; the end of the budget, armed on the real clock, still ends the wait.

- The removal of a temporary directory (`@legion/test-fixtures/temporary-directories`), which runs in a hook of no limit, is killed at the budget's end, and its hook fails naming the directories.
  A removal that would start after that end does not run, and its hook says so.

- Under the row-deadline preload a row still running 1 s after the budget's end fails by its name, whatever it awaits; that second gives a wait that races the end the time to fail first, in its own words.
  A row that starts after that end fails at once, by its name.
  Where an earlier row or hook left fake timers on, the preload knows that end only from an alarm that the event loop delivers, so after a synchronous call that ran past the end, rows still start until the event loop has run.

- The preload names no concurrent row (`test.concurrent`) that is still running then: its failure belongs to no row, Bun prints it as an unhandled error between tests, and each concurrent row runs on to its own timeout.

- A row blocked in a synchronous call (a `spawnSync` with no timeout, `Atomics.wait`, a loop that never yields) holds Bun's event loop, so nothing in the process can end it, and it still reaches Bazel's TERM.
