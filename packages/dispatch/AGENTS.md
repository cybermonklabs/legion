# Dispatch web app

- Run one unit test file with `bun run test:web <file>` from `packages/dispatch`: a bare `bun test <file>` loads no DOM.

- `README.md`, "What a spec costs the browser lane", says what each end-to-end spec costs the browser lane and how to measure a new one.

- Order two server timestamps with `compareTimestamps`, never as text or by `Date.parse`.
  Go writes them with no trailing fractional zeros and with microseconds, so the text does not sort and `Date.parse` drops digits.

- A query key is a literal array, and a read of data that some reader already caches uses that reader's key.
  An event refreshes a cached read only through `eventRefreshTargets`, which matches keys by prefix, so a read under a key of its own goes stale.

- Below 1280 px every link outside prose and every button is an inline-flex box, where `truncate` draws no ellipsis: put the text in `TruncatedText`.

## Code (paths under `web/src/`)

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

- Every screen has one primary, the thing it exists for; chrome (identity, provenance, rare actions) goes after it, never above it.
  Colour means state, never decoration.

- A control carries no help text: no sentence under a box, in a placeholder or in a tooltip that explains how the app works.
  A control has no visible text at all where its icon or its place says what it does; it keeps its accessible name (`aria-label`).
  How to use the app is explained on a help page, not on the controls.

- Show an agent only through `AgentName`, or `useAgentText()` for a string.
  Biome refuses a named import of the contracts naming functions but not a namespace import (`import * as`), so never reach them through one.

- In a unit test, silence `console.error` only with `quietConsoleError()`.
  A row's own spy that swallows calls, or a replacement, drops React's act messages before the act rule reads them, and the row passes.

Where this file and the code disagree, the code is right: follow the code and correct this file.
