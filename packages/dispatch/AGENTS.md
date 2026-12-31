# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
The repository's `docs/testing/` directory holds the unit test rules; `docs/testing/a-dispatch-browser-row.md` and `docs/testing/what-a-spec-costs-the-browser-lane.md` cover browser tests.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for the shared modules, layout and page design, editor boundary, and build and release.

## Code (paths under `web/src/`)

- Put help text that explains how the app works on a help page and keep it out of text below controls, placeholders and tooltips.
  Keep accessible names, and omit visible text when the icon or placement makes the purpose clear.
  See [Page design](ARCHITECTURE.md#page-design).

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
