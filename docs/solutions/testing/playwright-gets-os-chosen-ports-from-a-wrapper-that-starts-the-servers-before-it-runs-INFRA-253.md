---
title: "Playwright gets OS-chosen ports from a wrapper that starts the servers before it runs"
category: testing
tags:
  - playwright
  - ports
  - test-harness
  - argv-parsing
date: 2026-10-27
status: active
module: packages/dispatch
related_issues:
  - "INFRA-253"
  - "sjawhar/legion#2229"
---

# Playwright gets OS-chosen ports from a wrapper that starts the servers before it runs

**Update (2026-11-10, dispatch://INFRA-1410): there is no wrapper.** `e2e/run.ts` and
`e2e/preflight.ts` are deleted, and Playwright starts the servers itself: `e2e/global-setup.ts`
is the config's `globalSetup`, it starts one stack per Playwright worker through
`e2e/harness-pool.ts` and checks each of them, and `e2e/global-teardown.ts` stops them. The whole
command is `bunx playwright test --config e2e/playwright.config.ts` from `packages/dispatch`; a
lane is called a stack, `DISPATCH_E2E_WORKERS` and `DISPATCH_E2E_LANES` are gone, a run asks for
more workers with Playwright's own `--workers <n>`, and a worker reads its own stack out of the
`DISPATCH_E2E_STACKS` manifest (`stackValue`, `e2e/harness-ports.ts`). What follows is the record
as it was written.

Extends docs/solutions/testing/dispatch-playwright-harness-from-a-legion-pane-the-harness-owns-its-envoy-own-your-ports-database-and-paths.md.

## Rule

- Playwright evaluates its config in the runner, again in every worker, and in its loader
  process, and `webServer` needs each port when the config evaluates. It cannot learn a port a
  server chose. Start the servers in a wrapper (`packages/dispatch/e2e/run.ts`), read each one's
  reported port, export them, then spawn Playwright; the config starts no server.
- That re-evaluation in every worker is also how a worker finds its stack. A run of more than one
  Playwright worker runs one stack per worker (`e2e/harness-pool.ts`) — a whole harness and a
  Postgres of its own, since `e2e/reset.ts` empties its stack's database before every row — and
  `globalSetup` writes every stack's variables into one manifest, `DISPATCH_E2E_STACKS`, leaving
  the plain names as the caller had them. Playwright gives each worker process its own
  `TEST_PARALLEL_INDEX` and a restarted worker keeps it, so the one lookup that reads that index
  (`stackValue`, `packages/dispatch/e2e/harness-ports.ts`) hands each re-evaluation its own
  stack's ports and database. A run of more than one stack refuses, before anything starts,
  every variable a caller can only mean for one — `DATABASE_URL`, `PLAYWRIGHT_BASE_URL`,
  `DISPATCH_E2E_PROCESSES=2`, `DISPATCH_E2E_REUSE_SERVERS`, any harness port
  (`refuseStackConflicts`). A run of one worker is one stack.
- A module that a harness starter imports before the ports exist reads them in a function called
  at use time, not in a module-level constant, or it keeps the zeros it saw.
- A bare run with the ports unset refuses at config evaluation, naming the wrapper. A fallback that
  starts servers itself brings the port race back.
- An argv test for `--list` is loose: Playwright reads `--list` after `--grep` or `--grep-invert` as
  that option's value, which is a real run. Exempt a listing only from a refusal that guards
  nothing; keep every refusal that protects data (here, the one against running on servers whose
  database `reset.ts` empties) whenever a targeted port is set.

## Evidence

- `packages/dispatch/e2e/run.ts`, `harness-start.ts`, `harness-ports.ts` (`harnessPorts()` became
  a function), `playwright.config.ts`; `harness-postgres.ts` and `psql.ts` for the lanes.
- Review thread PRRT_kwDORFy7ds6wQfCf: with a port set and no `DISPATCH_E2E_REUSE_SERVERS`,
  `--grep-invert --list` passed the reuse refusal and ran specs; fixed in cee45e9b89b6. With the
  fix, a bare `--list` still lists and `FAKE_ENVOY_PORT=<n> … --grep-invert --list` is refused.
