# A Dispatch browser row

A row of the Dispatch browser suite (`packages/dispatch/e2e`) follows these rules, in which each `e2e/` path is under `packages/dispatch`:

- A row binds `page`, `browser` or `context`, and a file it writes goes under `testInfo.outputPath()`.
  A claim that needs no browser goes in a unit test of the web app or a Go test.

- A row takes under 2 s, or carries `// SLOW(>=2s): <why>` directly above it;
  `bun e2e/tools/check-slow-rows.ts <report.json>` checks a run's report for both.

- A helper whose next step depends on what the page shows reads it with `settledState`
  (`e2e/settled.ts`), never with a one-instant read such as `isVisible()` or `count()`.

- An assertion fails with the change reverted, and what decides its scope, such as the seeding
  or a selector, is asserted too and seen failing once: a selector that cannot fail is no guard.

- A markdown shape is a file in `packages/envoy/internal/dispatch/pmdoc/testdata/corpus/` and
  `bun run gen` in `pmdoc/gen` (`pmdoc/doc.go`), never a string in a spec.

- A row whose next act sends the request a `page.route` answers adds that route before the load
  of the page, not between the load and that act.
  A route first added to a page already loaded can miss a request the page sends straight after
  it, which then reaches Dispatch.
  Where a row must add it after the load, `untilRoutesSeeRequests(page)` (`e2e/held-press.ts`)
  waits until the page's own requests reach its routes, and `holdRequests` waits that way itself.

- A row that waits until the page reads a query again lets the page's clock run.
  It uses `page.clock.install()`, with `{ time }` for a given date, and not `page.clock.setFixedTime()`, and it moves the clock in each try of the wait, as `spendPageTimeUntil` (`e2e/agents.ts`) does.
  The page reads a query again at the earliest one second after its last read, by its own `Date.now()` (`MIN_REFETCH_INTERVAL_MS`), and under a fixed time that second never passes.

- Dispatch answers a send once it has saved the message, and its relay sends the message to the session.
  A message on an issue waits up to a second for that before it is answered; a comment and a direct message from the browser do not wait.
  A row that expects a sent message polls `getSentMessages` (`e2e/agents.ts`) with `expect.poll`.
  A row that saves a message and expects that none is sent first waits until the delivery is settled, because an empty list also passes before the relay has tried.

- In an Inbox test, move focus and the pointer off a row before you expect it to leave the list:
  the Inbox keeps the row under the reader's hand drawn (`ViewportAnchor`, `heldRow`), and
  `.check()` and `.click()` leave the pointer on it.

- In the windowed Agents list, role queries skip a hidden row where CSS locators, `getByText` and
  counts do not (`shownAgentRows` and `agentRow` in `e2e/agents.ts`), and `toBeHidden()` passes
  when nothing matches, so put `toHaveCount(1)` beside it where the row must be mounted.
