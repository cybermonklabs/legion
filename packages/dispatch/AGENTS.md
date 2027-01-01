# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatchd/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`UI.md` has the loop for changing a page against the shared fake, and how to check it against the real service.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for the shared modules, layout and page design, editor boundary, and build and release.

## Clean up as you go

This codebase is messy and has a lot of duplication.
Treat every feature as an opportunity to fix a mistake, and be ruthless about cleanup.
When you spot duplicate components, consolidate them.
When an existing component almost fits, generalize it for re-use instead of making a duplicate.
When you add something new, delete the old thing that it replaces.
Do not just do your task and leave a mess behind.

## Code (paths under `web/src/`)

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
