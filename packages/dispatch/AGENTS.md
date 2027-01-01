# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for the shared modules, layout and page design, editor boundary, and build and release.

## One version of each thing

This section covers all Dispatch code: this app and the Go server (`packages/envoy/cmd/dispatch`, `packages/envoy/internal/dispatch`).

Before you write a component, hook, helper, handler or test, look for the one that does this already: for this app in `web/src/components/`, `web/src/hooks/`, `web/src/lib/` and `packages/design`, and everywhere by a search for the words it shows or the request it sends.
Use it, or extend it for your case.
This holds for whole pages too: a redesign changes the page that exists and puts no second one beside it.

Where the code you touch has two versions of one thing, leave one in the same pull request.
Move the callers to the version that stays, make its tests cover what the other did, then delete the other with the tests and docs that described only it.
Delete code there that nothing uses.
A property that a page shows is not dead code: [Layout](ARCHITECTURE.md#layout) says who decides its removal.
The pull request says which version stays and what it deleted.

Code that an older running build, an open browser tab or stored data still needs stays until nothing uses it.
Routes and schema follow the removal steps in [The Dispatch server](../envoy/ARCHITECTURE.md#the-dispatch-server).
The task that replaced that code stays open until it deletes it.

## Code (paths under `web/src/`)

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
