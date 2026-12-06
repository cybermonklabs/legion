# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
`docs/testing.md` at the repository root has the rules a unit test follows, and its sections "A Dispatch browser row" and "What a spec costs the browser lane".

- Run one unit test file with `bun run test:web <file>` from `packages/dispatch`: a bare `bun test <file>` loads no DOM.

- Order two server timestamps with `compareTimestamps`, never as text or by `Date.parse`.
  Go writes them with no trailing fractional zeros and with microseconds, so the text does not sort and `Date.parse` drops digits.

- Below 1280 px every link outside prose and every button is an inline-flex box, where `truncate` draws no ellipsis: put the text in `TruncatedText`.

## Code (paths under `web/src/`)

- API types come from `@legion/contracts`.

- Every content write goes through the store in `features/writes/`.

- Query keys are literal arrays, reused for the same data.

- Keys: `useKeymap` (`features/shell/keymap.ts`).

- A page draws its search, sort and filter controls with the shared components of `components/`.
  `components/one-definition.test.ts` refuses a page's own search box, `<table>`, panel, hand-written control mark and value import of the table library, but not a `<select>`.
  It also refuses a page's own list filter: an `<input>` with `role="combobox"` or `aria-autocomplete`, or a text-taking `<input>` with `aria-controls`.
  It also refuses a page's own chip, a `<button>` whose opening tag holds `rounded-full` and `aria-pressed`: a page draws `components/Chip.tsx`.
  The chip mark's one exception is the contents panel's Focus branch switch in `features/issue-page/IssueContents.tsx`, a switch with a knob and not a chip, excepted as that one element (`CHIP_EXCEPTIONS`).
  It also refuses, with no exception, a page's own menu of radio or check items and its own radio group, the role `menuitemradio`, `menuitemcheckbox` or `radiogroup` wherever the page names it: a page draws `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`.
  It reads an `<input>`'s or a `<button>`'s opening tag as text up to its first `<` or `>` outside a quoted string or a template literal, other than the `>` of an arrow (`=>`), so an attribute written after such a `<` or `>` inside a JSX expression is not seen.
  In the seven features it names in `ADDRESS_FEATURES`, it also refuses every read or write of the address that goes round `lib/page-address.ts`.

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

- The editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*`) comes through `@legion/proof-editor` and its entries, `./testing` for a test; this package declares none of it.
  `bun run lint` refuses any other import of it under `web/src` but `features/doc/editor.ts` (`biome.json` and `web/scripts/check-editor-imports.ts`).

- In a unit test, silence `console.error` only with `quietConsoleError()`.
  A row's own spy that swallows calls, or a replacement, drops React's act messages before the act rule reads them, and the row passes.

Where this file and the code disagree, the code is right: follow the code and correct this file.
