# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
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

- Keys: `useKeymap` (`features/shell/keymap.ts`).

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- A page draws its search, sort and filter controls with the shared components of `components/`.
  `components/one-definition.test.ts` refuses a page's own search box, `<table>`, panel, hand-written control mark and value import of the table library, but not a `<select>`.
  It also refuses a page's own list filter: an `<input>` with `role="combobox"` or `aria-autocomplete`, or a text-taking `<input>` with `aria-controls`.
  It also refuses a page's own chip, a `<button>` whose opening tag holds `rounded-full` and `aria-pressed`: a page draws `components/Chip.tsx`.
  The chip mark's one exception is the contents panel's Focus branch switch in `features/issue-page/IssueContents.tsx`, a switch with a knob and not a chip, excepted as that one element (`CHIP_EXCEPTIONS`).
  It also refuses, with no exception, a page's own menu of radio or check items and its own radio group, the role `menuitemradio`, `menuitemcheckbox` or `radiogroup` wherever the page names it: a page draws `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`.
  It reads an `<input>`'s or a `<button>`'s opening tag as text up to its first `<` or `>` outside a quoted string or a template literal, other than the `>` of an arrow (`=>`), so an attribute written after such a `<` or `>` inside a JSX expression is not seen.
  In the seven features it names in `ADDRESS_FEATURES`, it also refuses every read or write of the address that goes round `lib/page-address.ts`.

- A list part (the controls, the list frame, the Inbox row frame, the issue row and card, and the marks for status, priority, urgency, holder, labels and age) has its one definition in `components/list/`, which `components/list/parts.json` lists.
  `bun run census:structure --group list-parts` refuses a second one, a view that draws a part it does not take from there, and a drawing of a mark outside the set.
  In a file `parts.json` lists as a member of the status mark, it also refuses status words (`statusLabel`, `statusText`, `issueStatusWord`) that reach displayed content outside a status mark's own subtree, even where the file takes the mark through another member: a status mark draws them.
  Words are displayed as the text of an HTML element other than an `<option>`, as a component's children, or in a component's prop other than `key`, `aria-*`, `data-*`, or a function handed to it (a callback such as `optionLabel`, written in place, named or made with `useCallback`); an HTML attribute displays none, and nothing inside the children of a status mark counts, its wrappers and render callbacks included.
  The census follows the words through a local name, its writes and its aliases, a function the file declares or binds to a local name, `useMemo`, `useCallback`, a `useState` setter and `Object.assign`.
  Where words may reach a drawing through a call it does not read, such as a call handed a function of the file that returns them or a call handed a drawn object beside them, it refuses the drawing as an unread transfer and names the call.
  It does not follow a function of another file, so words such a function returns are out of its view unless they reach a drawing in the member's own code; nor does it see a setter handed to another component or a write to the DOM, and it is no complete analysis of JavaScript.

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

- The editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*`) comes through `@legion/proof-editor` and its entries, `./testing` for a test; this package declares none of it.
  `bun run lint` refuses any other import of it under `web/src` but `features/doc/editor.ts` (`biome.json` and `web/scripts/check-editor-imports.ts`).

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
