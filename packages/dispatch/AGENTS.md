# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for the shared modules, layout and page design, editor boundary, and build and release.

## Code (paths under `web/src/`)

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- A route is a row of `ROUTES` in `route-data.ts`.
  Its review for the axe scan and the visual review is a `*.review.ts` file beside the module that the route loads; `bun run contributions` renders `e2e/review.generated.ts` from them.

- Keys: a shortcut scope is a `*.scope.ts` file of its feature; a dialog or host of the shell, with the key that opens it, is a `*.mount.tsx` file (`ARCHITECTURE.md`).

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
