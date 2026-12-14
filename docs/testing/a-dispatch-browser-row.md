# A Dispatch browser row

A row of the Dispatch browser suite (`packages/dispatch/e2e`) follows these rules, in which each `e2e/` path is under `packages/dispatch`:

- A row binds `page`, `browser` or `context`, and a file it writes goes under `testInfo.outputPath()`.
  A claim that needs no browser goes in `e2e/__tests__/` or a Go test (`e2e/no-browser-rows.ts`).

- A row whose slowest passing run takes 2 s or more carries `// SLOW(>=2s): <why>` directly above its `test(` call or an enclosing `test.describe(` call, unless the slow-row allow-list names it.
  Blank lines and comment-only lines between the marker and the call are allowed.
  From `packages/dispatch`, run `bun e2e/tools/report-gate.ts <report.json>` to check a merged report of this tree.
  Use `--earlier-tree` for one report from before a row was renamed or removed; the gate lists those rows without judging them.
  The gate reads the committed slowest-run record for a single report; for a directory of reports, it takes the slowest passing result across the reports instead.
  Pass `--base <commit>` to also check that neither allow-list grew since that commit, where its list already existed.

- A helper whose next step depends on what the page shows reads it with `settledState`
  (`e2e/settled.ts`), never with a one-instant read such as `isVisible()` or `count()`.

- An assertion fails with the change reverted, and what decides its scope, such as the seeding
  or a selector, is asserted too and seen failing once: a selector that cannot fail is no guard.

- A row of `e2e/__tests__/` starts a subprocess it waits for through `runBounded` (`e2e/__tests__/bounded-subprocess.ts`).
  Rows and hooks that stay in `test:harness` inherit its 60 s guard and set no guard of their own.
  Their sequential waits total less than 55 s, with concurrent waits counted at their largest bound.
  Driver rows still use `rowLimit(...)`.

- `bun run test:harness` preloads the listings in `e2e/__tests__/harness-listings.ts` before each file's rows.
  Bun's parallel workers give the preload that file's path; it warms only the listings whose readers name the file.
  With no file in the package named in argv it warms the whole table; a file with no listing reader starts none.
  Each preload runs at most two listings at once, each under its own bound.
  A failed or over-bound listing rejects the preload with the listing's error and fails that file; other files still run.

- Successful `playwright test --list` JSON is shared in `node_modules/.cache/dispatch-listings`.
  The key covers the config path, arguments, extra reporters, child environment, Bun and Playwright versions, and the paths and contents of the suite, source and manifest inputs.
  A waiter whose key owner fails to publish the entry fails instead of retrying the listing.
  `DISPATCH_E2E_NO_LISTING_CACHE=1` skips warming and runs Playwright directly in the rows.

- A markdown shape is a file in `packages/envoy/internal/dispatch/pmdoc/testdata/corpus/` and
  `bun run gen` in `pmdoc/gen` (`pmdoc/doc.go`), never a string in a spec.

- A real-stack row takes `@pr`, the pull-request lane's tag, only with a `// @pr: <why>` line
  beside it.

- In an Inbox test, move focus and the pointer off a row before you expect it to leave the list:
  the Inbox keeps the row under the reader's hand drawn (`ViewportAnchor`, `heldRow`), and
  `.check()` and `.click()` leave the pointer on it.

- In the windowed Agents list, role queries skip a hidden row where CSS locators, `getByText` and
  counts do not (`shownAgentRows` and `agentRow` in `e2e/agents.ts`), and `toBeHidden()` passes
  when nothing matches, so put `toHaveCount(1)` beside it where the row must be mounted.
