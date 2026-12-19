# A Dispatch browser row

A row of the Dispatch browser suite (`packages/dispatch/e2e`) follows these rules, in which each `e2e/` path is under `packages/dispatch`:

- A row binds `page`, `browser` or `context`, and a file it writes goes under `testInfo.outputPath()`.
  A claim that needs no browser goes in `e2e/__tests__/` or a Go test (`e2e/no-browser-rows.ts`).
  A claim about what the server answers a stubbed row's request goes in that request's inventory entry, which the value test of the stubbed layer holds to the real server in CI (`bun run e2e:stub:values`, `packages/dispatch/e2e/stub/README.md`).

- A row takes under 2 s, or carries `// SLOW(>=2s): <why>` directly above it;
  `bun e2e/tools/check-slow-rows.ts <report.json>` checks a run's report for both.

- A helper whose next step depends on what the page shows reads it with `settledState`
  (`e2e/settled.ts`), never with a one-instant read such as `isVisible()` or `count()`.

- An assertion fails with the change reverted, and what decides its scope, such as the seeding
  or a selector, is asserted too and seen failing once: a selector that cannot fail is no guard.

- A row of `e2e/__tests__/` starts a subprocess it waits for through `runBounded`, and takes its
  timeout from `rowLimit(...)` (`e2e/__tests__/bounded-subprocess.ts`).

- A markdown shape is a file in `packages/envoy/internal/dispatch/pmdoc/testdata/corpus/` and
  `bun run gen` in `pmdoc/gen` (`pmdoc/doc.go`), never a string in a spec.

- A real-stack row takes `@pr`, the pull-request lane's tag, only with a `// @pr: <why>` line
  beside it.

- A row whose next act sends the request a `page.route` answers adds that route before the load
  of the page, not between the load and that act.
  A route first added to a page already loaded can miss a request the page sends straight after
  it, which then reaches Dispatch.

- In an Inbox test, move focus and the pointer off a row before you expect it to leave the list:
  the Inbox keeps the row under the reader's hand drawn (`ViewportAnchor`, `heldRow`), and
  `.check()` and `.click()` leave the pointer on it.

- In the windowed Agents list, role queries skip a hidden row where CSS locators, `getByText` and
  counts do not (`shownAgentRows` and `agentRow` in `e2e/agents.ts`), and `toBeHidden()` passes
  when nothing matches, so put `toHaveCount(1)` beside it where the row must be mounted.
