# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`packages/design/AGENTS.md` has the design rules every app of `@legion/design` follows: keys, truncation, the shared controls and their one-definition check, the focus hand-off and the hold, type, spacing and colour, help text, `quietConsoleError()` and the layout rule.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
`docs/testing.md` at the repository root has the rules a unit test follows, and its sections "A Dispatch browser row" and "What a spec costs the browser lane".
`ARCHITECTURE.md` holds the app's dependencies, the modules every request, write and refresh goes through, and the one module that each kind of control, key, timestamp order and agent name goes through.

## Code (paths under `web/src/`)

- `components/one-definition.test.ts` runs the package's one-definition check over `features/` (`ARCHITECTURE.md`), with the exceptions of `packages/dispatch/web/scripts/design-app.ts`.
  The test also holds Dispatch's own address rule, which the package's check does not carry.
  In every feature, its `HAND_JOINED_QUERY` refuses a query parameter written by hand into an address, except the API requests that `API_QUERY_EXCEPTIONS` names.
  In the eight features that its `ADDRESS_FEATURES` names, its address marks (`ADDRESS_MARKS`) also refuse every read or write of the address that goes round `lib/page-address.ts`.

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- `bun run lint` checks both the editor-stack imports described in `ARCHITECTURE.md` (`biome.json` and `web/scripts/check-editor-imports.ts`, refusing them under `web/src` except in `features/doc/editor.ts`) and the UI census (`web/scripts/census-ui.ts --lint`, refusing hand-written controls, covered raw/off-scale values, free-element props and unmigrated headers across Dispatch and `packages/proof-editor/src`).

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.
