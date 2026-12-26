# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
The repository's `docs/testing/` directory holds the unit test rules; `docs/testing/a-dispatch-browser-row.md` and `docs/testing/what-a-spec-costs-the-browser-lane.md` cover browser tests.
`ARCHITECTURE.md` holds the app's design: its parts, the one module each request, write, refresh, control, key, timestamp order and agent name goes through, what not to do with the editor, and how it is built and shipped.

## Code (paths under `web/src/`)

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- Read a collection of the server's records that can grow to thousands a page at a time, as the reader reaches the end of what is loaded, and mount one window of it with `components/RowWindow.tsx` (or `useRowWindow` under your own markup), or one page with `components/RowPage.tsx` inside a card, popover or dialog.
  Reading every page before the reader asks defeats the paged read; keeping earlier rows mounted (a "Show more" that keeps the rows above it), a scroll box and a placeholder per row defeat the window.
  Say which population your pages hold: `ONE_POPULATION` where the query key holds one set of rows, or a reader of the first page where one key can answer more, as the Board's cell read does when it falls back from the rows a person may take to every unclaimed row. A record of what a list asked for belongs to that population, not to the key.

- Use the shared controls and page address module named in `ARCHITECTURE.md`.

- One primary per screen, chrome after it; type 22px, 15px, `text-sm`, `text-xs`; spacing in 4px steps; colour means state.

- A control carries no help text: no sentence under a box, in a placeholder or in a tooltip that explains how the app works.
  A control has no visible text at all where its icon or its place says what it does; it keeps its accessible name (`aria-label`).
  How to use the app is explained on a help page, not on the controls.

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
