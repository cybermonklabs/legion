# Design package

`@legion/design` holds the design that Dispatch and any other React, Vite and Tailwind app of this repository import: the theme, the Inter font, the shared controls and their support code, and the checks each app runs over its own source and build.
`README.md` has the public entries, the CSS imports, the host configuration and the check commands.
`consumer/` is an independent app whose application source imports only the public entries, and its driver proves them in a browser.
Its tests intentionally share the package's preloads.
An app's own guide holds its product rules: Dispatch's are `packages/dispatch/AGENTS.md` and `packages/dispatch/web/src/AGENTS.md`.
`docs/testing.md` at the repository root has the rules a unit test follows.

## Code (paths under `src/`)

- The package imports no product code: no `@legion/contracts`, `@legion/proof-editor`, `@legion/dispatch-e2e`, `@legion/cipher-client` or `@legion/envoy-client`, no relative path into `dispatch`, `envoy`, `cipher`, `cipher-client` or `envoy-client`, and no editor stack.
  The override for `packages/design/**` in `biome.json` refuses each of these imports.
  An app gives the package its own values through `configureDesign` (`config.ts`), the keymap's `KeymapScopes` and the surface looks (`components/surface.tsx`).

- The tests are in `tests/`, beside a source-only `src/`.
  A test helper that an app's tests import too is in `testing/`.

- Keys: `useKeymap` (`shell/keymap.ts`).

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- A page draws its search, sort and filter controls with the shared components of `components/`.
  `checks/one-definition.ts` refuses a page's own search box, `<table>`, panel, hand-written control mark and value import of the table library, but not a `<select>`.
  It also refuses a page's own list filter: an `<input>` with `role="combobox"` or `aria-autocomplete`, or a text-taking `<input>` with `aria-controls`.
  It also refuses a page's own chip, a `<button>` whose opening tag holds `rounded-full` and `aria-pressed`: a page draws `components/Chip.tsx`.
  The chip mark leaves alone only an element that the app names in its `DesignApp` (`exemptions.chip`), with its file, the exact text that singles it out, and the reason.
  It also refuses, with no exception, a page's own menu of radio or check items and its own radio group, the role `menuitemradio`, `menuitemcheckbox` or `radiogroup` wherever the page names it: a page draws `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`.
  It reads an `<input>`'s or a `<button>`'s opening tag as text up to its first `<` or `>` outside a quoted string or a template literal, other than the `>` of an arrow (`=>`), so an attribute written after such a `<` or `>` inside a JSX expression is not seen.
  Each app runs the check over its own pages.

- `components/focus-place.ts`: a component's own hand-off of a control a press takes out of it (`useFocusPlace`), armed by the reader's press at the component's root (`armOnPress`).
  `components/row-marker.ts` says what it treats as a row.

- A delayed focus landing starts with the reader's act, not with a mount or stored data.
  `components/reader-acts.ts` owns delayed landings and one-shot grants, `hooks/useFocusHandOff.ts` owns element-removal hand-offs and leaving watches, and `shell/roving.ts` owns the shared focus-leaving watch.
  A later unrelated act or focus move expires permission, so a live update that then drops focus onto the body cannot revive it.
  `components/narrow-bar.ts` distinguishes the reader's narrowing from another tab's or a live update's box resize.
  `shell/native-anchoring.ts` shares each box's anchoring hold between the controls and an app's own place keepers.

- `components/held-press.ts`: the hold on a control that cannot be pressed now: one whose press started a write or a read that is still out, a step with no page to go to (`StepButton.tsx`, `Pager.tsx`), or a control with nothing to do, such as Dispatch's Rename with no new name (`packages/dispatch/web/src/features/delivery/SessionGroupsEditor.tsx`) and Move with no epic staged (`packages/dispatch/web/src/features/project/issues-table-page.tsx`).
  A hold through a write's answer (`useHeldThroughAnswer`) keeps the armed hand-off of the press that started the write live (`holdHandOff`).
  A control held with nothing to do, before its press or once what answers its press has ended, keeps no press live (`components/focus-place.ts`).

- One primary per screen, with the chrome after it.
  Type is 22px, 15px, `text-sm` or `text-xs`.
  This rule is the package's type scale: the package declares no `--text-*` token, and an app keeps Tailwind's own text scale.
  Spacing is in 4px steps.
  Colour means state.

- A control carries no help text: no sentence under a box, in a placeholder or in a tooltip that explains how the app works.
  A control has no visible text at all where its icon or its place says what it does.
  It keeps its accessible name (`aria-label`).
  How to use the app is explained on a help page, not on the controls.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`testing/act-rule.ts` says why): a row's own spy or replacement turns the act rule off.

## Layout

1. A component that shows several elements in a row names its groups, in a fixed order, in its doc comment.
   Each element is in one group.

2. When a row is too narrow, a whole group moves to the next line.
   The entries of a group may wrap inside it.
   Text that does not fit truncates inside its own element, with the whole text as its title, or wraps inside it.
   It never pushes the next element out.

3. A list of chips that comes from data shows at most 10 entries while it is closed, then "+N", which shows the rest in place.
   `src/components/CappedGroup.tsx` does this and marks the list `data-layout-group`.

4. Nothing scrolls sideways, and nothing is cut off sideways without an ellipsis.
   A code block, a picture, a data table, a box marked `data-layout-scroll="board"` and an issue map's own box, marked `data-layout-scroll="map"`, may scroll inside their own box.

5. A header or a row holds an element only when a reader acts on it there, when it says something is wrong now, or when it says where the item sits in a tree or an order, such as its parent or its priority.
   Every other property goes into the component's Details, as a label and a value.
   The exception is a property the page already shows at every width outside a closed disclosure: it is removed rather than drawn twice.
   A property that seems to serve no reader is removed only on its page's owner's decision, recorded in Dispatch.
   A narrow row drops no property: its group moves to the next line, as point 2 says.

6. Nothing appears, hides or moves because of a state the reader cannot see or set.
   The reader sets the width and opens each disclosure.

The layout instrument checks points 3 and 4, and the cut text of point 2, at 360, 900, 1280, 1440 and 1920 px (`LAYOUT_WIDTHS`).
`src/layout/measure.ts` measures a page (`measureLayout`), and `src/layout/check.ts` loads the pinned faces of `layout-fonts/` and judges each reading (`judgeReading`).
Each app runs the instrument over its own pages in a real browser.
A reviewer checks the other points.
