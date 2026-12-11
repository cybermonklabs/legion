# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`packages/design/AGENTS.md` has the design rules every app of `@legion/design` follows: keys, truncation, the shared controls and their one-definition check, the focus hand-off and the hold, type, spacing and colour, help text, `quietConsoleError()` and the layout rule.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
`docs/testing.md` at the repository root has the rules a unit test follows, and its sections "A Dispatch browser row" and "What a spec costs the browser lane".

## Code (paths under `web/src/`)

- API types come from `@legion/contracts`.

- Every content write goes through the store in `features/writes/`.

- Order server timestamps with `compareTimestamps` (`lib/timestamps.ts`), never as text or `Date.parse`.

- Query keys are literal arrays, reused for the same data.

- `components/one-definition.test.ts` runs the package's one-definition check over `features/`, with the exceptions of `packages/dispatch/web/scripts/design-app.ts`.
  The chip mark's one exception is the contents panel's Focus branch switch in `features/issue-page/IssueContents.tsx`, a switch with a knob and not a chip, excepted as that one element (`CHIP_EXCEPTIONS`).
  The test also holds Dispatch's own address rule, which the package's check does not carry.
  In every feature, its `HAND_JOINED_QUERY` refuses a query parameter written by hand into an address, except the API requests that `API_QUERY_EXCEPTIONS` names.
  In the eight features that its `ADDRESS_FEATURES` names, its address marks (`ADDRESS_MARKS`) also refuse every read or write of the address that goes round `lib/page-address.ts`.

- `lib/page-address.ts`: the module that reads and writes a page's narrowing in the address, for the eight features in `ADDRESS_FEATURES` (`components/one-definition.test.ts`).

- Show an agent only through `features/refs/AgentName.tsx`, or `useAgentText()` for a string; lint misses a namespace import (`import * as`), so review for it.

- Editor: never write a class into editor DOM (ProseMirror reads it as an edit); use `ProofEditorHandle` decorations.
  Fix editor gaps in `packages/proof-editor`.

- The editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*`) comes through `@legion/proof-editor` and its entries, `./testing` for a test; this package declares none of it.
  `bun run lint` refuses any other import of it under `web/src` but `features/doc/editor.ts` (`biome.json` and `web/scripts/check-editor-imports.ts`).

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.
