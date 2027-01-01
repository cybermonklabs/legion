# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for the shared modules, layout and page design, editor boundary, and build and release.

## Clean up as you change

This section covers all Dispatch code: this app and the Go server (`packages/envoy/cmd/dispatch`, `packages/envoy/internal/dispatch`).
Treat each change as a chance to fix an earlier mistake, and leave no old code behind.

- A change that replaces code deletes the old code, and the tests and docs that only the old code needed, in the same pull request.

- Before you add code for a job, search for code that already does that job; extend it, or move its callers to your replacement, instead of keeping both.

- In the files your change edits, merge duplicates, delete dead code and fix the earlier mistakes you find, in the same pull request.
  A property that a page shows is not dead code: [Layout](ARCHITECTURE.md#layout) says who decides its removal.

- Code that an older running build, an open browser tab or stored data still needs stays until nothing uses it; routes and schema follow the removal steps in [The Dispatch server](../envoy/ARCHITECTURE.md#the-dispatch-server).
  The task that replaced that code stays open until it deletes it.

## Code (paths under `web/src/`)

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
