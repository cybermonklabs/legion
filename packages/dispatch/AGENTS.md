# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the end-to-end suite and the rules its rows follow, what each spec costs the browser lane and how to measure a new one, the stubbed layer, the review of each route, and the local instance;
`docs/testing.md` at the repository root has the rules a unit test follows.
This package's `docs/accessibility.md` is the screen-reader, focus-order and offline contract of the shell, the Inbox, the ask card and the Spec tab.

## Code (paths under `web/src/`)

- API types come from `@legion/contracts`; `api/hand-written-shapes.md` lists the hand-written ones.

- Requests go through `api/client.ts`; every content write, through the store in `features/writes/`.

- Order server timestamps with `compareTimestamps` (`lib/timestamps.ts`), never as text or `Date.parse`.

- Query keys are literal arrays, reused for the same data; only `eventRefreshTargets` (`api/event-refresh.ts`) maps events to refreshes.

- Keys: `useKeymap` (`features/shell/keymap.ts`); list a new scope in `ShortcutHelp.tsx`'s `SCOPE_ORDER` and `SCOPE_LABELS`, or `?` drops it.

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- Search, sort and filter controls: a page draws these.
  `components/one-definition.test.ts` refuses a page's own search box, `<table>`, panel, hand-written control mark and value import of the table library, but not a `<select>`.
  It also refuses a page's own list filter: an `<input>` with `role="combobox"` or `aria-autocomplete`, or a text-taking `<input>` with `aria-controls`.
  It also refuses a page's own chip, a `<button>` whose opening tag holds `rounded-full` and `aria-pressed`: a page draws `components/Chip.tsx`.
  The chip mark's one exception is the contents panel's Focus branch switch in `features/issue-page/IssueContents.tsx`, a switch with a knob and not a chip, excepted as that one element (`CHIP_EXCEPTIONS`).
  It also refuses, with no exception, a page's own menu of radio or check items and its own radio group, the role `menuitemradio`, `menuitemcheckbox` or `radiogroup` wherever the page names it: a page draws `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`.
  It reads an `<input>`'s or a `<button>`'s opening tag as text up to its first `<` or `>` outside a quoted string or a template literal, other than the `>` of an arrow (`=>`), so an attribute written after such a `<` or `>` inside a JSX expression is not seen.
  In the seven features it names in `ADDRESS_FEATURES`, it also refuses every read or write of the address that goes round `lib/page-address.ts`.

  - `components/ControlRow.tsx`: the one row a page's controls sit in.

  - `components/SearchBox.tsx`: the search box of a list narrowed by typed words.

  - `components/PanelTrigger.tsx`: the button that opens a menu, a filter panel or a column filter.

  - `components/DisplayMenu.tsx`: the display choices at the row's end.

  - `components/ColumnFilter.tsx`: the filter on a table column's header.

  - `components/ColumnsMenu.tsx`: which of a table's columns are shown.

  - `components/SelectionBar.tsx`: the bar shown while rows are marked.

  - `components/TableShell.tsx`: a table with no search, sort or filter; `DataTable` is the one with them.

  - `components/DataTable.tsx`: the table core, over TanStack Table.

  - `components/Pager.tsx`: a table's pager.

  - `components/Chip.tsx`: the interactive chip the controls draw: a toggle, a removable value, or the control row's `+N more`, which opens a panel.
    Inside `NoTooltips` it draws the new issue page's colours.
    Its shape is its host's: `Chip`'s own by default, or, by `pageShape`, the page's pill or the composer's kind chip.

- `lib/page-address.ts`: the module that reads and writes a page's narrowing in the address, for the seven features in `ADDRESS_FEATURES`; `features/architecture/` still reads the router itself.

- `components/focus-place.ts`: a component's own hand-off of a control a press takes out of it (`useFocusPlace`), armed by the reader's press at the component's root (`armOnPress`); `components/row-marker.ts` says what it treats as a row.

- `components/held-press.ts`: the hold on a control that cannot be pressed now: one whose press started a write or a read that is still out, a step with no page to go to (`StepButton.tsx`, `Pager.tsx`), or a control with nothing to do, such as Rename with no new name (`features/delivery/SessionGroupsEditor.tsx`) and Move with no epic staged (`features/project/issues-table-page.tsx`).
  A hold through a write's answer (`useHeldThroughAnswer`) keeps the armed hand-off of the press that started the write live (`holdHandOff`); a control held with nothing to do, before its press or once what answers its press has ended, keeps no press live (`components/focus-place.ts`).

- One primary per screen, chrome after it; type 22px, 15px, `text-sm`, `text-xs`; spacing in 4px steps; colour means state.

- A control carries no help text: no sentence under a box, in a placeholder or in a tooltip that explains how the app works.
  A control has no visible text at all where its icon or its place says what it does; it keeps its accessible name (`aria-label`).
  How to use the app is explained on a help page, not on the controls.

- Show an agent only through `features/refs/AgentName.tsx`, or `useAgentText()` for a string; lint misses a namespace import (`import * as`), so review for it.

- Editor: never write a class into editor DOM (ProseMirror reads it as an edit); use `ProofEditorHandle` decorations.
  Fix editor gaps in `packages/proof-editor`.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- Each route of `app.tsx` is in `packages/dispatch/e2e/review-routes.ts`, reviewed or excluded with a reason.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.

- A live region of the shell, the Inbox, the ask card or the Spec tab carries a `data-sr` id that is a line of `packages/dispatch/docs/accessibility.md`, and its words live in its surface's words module (`*-words.ts`), which the component and the rows import.
  `packages/dispatch/e2e/__tests__/accessibility-contract.test.ts` checks both, and each line's id stands in the title of a Playwright row that checks it.
