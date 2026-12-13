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
  An app gives the package its own values through `configureDesign` (`config.ts`), the keymap's `KeymapScopes` and the tooltip switch (`components/surface.tsx`).

- The tests are in `tests/`, beside a source-only `src/`.
  A test helper that an app's tests import too is in `testing/`.

- Keys: `useKeymap` (`shell/keymap.ts`).

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- A page draws its search, sort and filter controls with the shared components of `components/`.
  `checks/one-definition.ts` refuses a page's own `<table>` and value import of the table library, and holds each app's page-address and query rules and shared `CONTROL` ownership.
  `checks/ui-rules.ts` and `checks/ui-census.ts` hold the single list of rules for controls, covered layout and style values, free-element props and card headers, with no file allowlist and no count baseline.
  Each app runs both checks over its own pages.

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
  Type uses four sheet styles: `type-title` (20/28 px, weight 600), `type-body` (14/20 px, weights 400 and 500), `type-prose` (14/22 px, weight 400) and `type-meta` (12/16 px, weights 400 and 600).
  The shared `--type-*-*` tokens supply the same styles to React controls and DOM controls.
  Spacing uses the sheet's six nonzero steps: 4, 8, 12, 16, 24 and 32 px (`1, 2, 3, 4, 6, 8`); zero remains zero.
  Corners use three named radii: `rounded-control` (6 px), `rounded-card` (8 px) and `rounded-full`.
  Layers use four named z-index tokens: `z-popup` (400), `z-modal` (500), `z-popup-modal` (600) and `z-notice` (700).
  Colour means state, through sixteen sheet roles, each with one job: `bg` (the page), `surface` (a card, a pane, the sidebar), `surface-hover` (a hovered or pressed surface), `border` (a rule or a card's edge, only where it separates), `border-strong` (a control's boundary, visible in both schemes), `text` (the main text), `text-muted` (secondary text), `accent` (interactive emphasis: links, focus, selected item and unread mark), `primary` (interactive emphasis on the primary action), `on-primary` (text on the primary action), `attention` (only what waits on the reader), `attention-tint` (the one fill behind what waits on the reader), `danger` (only what is wrong now: failed, blocked, P0, Blocking), `success` (done, approved, passed), `progress` (work in progress, review and running) and `merged` (a merged pull request).

- Every surface renders shared values through the seven forms (`Button`, `Field`, `Status`, `Priority`, `Person`, `Kind`, `Link`), plus `Time` and `Attribution`.
  Card headers use `CardHeader` with its seven named places in fixed order (`issue`, `urgency`, `kind`, `who`, `time`, `status`, `actions`), reserving the `status` place so state transitions do not shift sibling controls.
  At a header-container width of at least 32 rem, the two lines are `issue urgency kind` and `who time status actions`; below it the four lines are `issue kind`, `urgency`, `who time` and `status actions`.
  Item rows use `Row` (and `RowGrid` for outline rows) rather than hand-written header or byline layouts.
  Source-ordered `RowGrid composition="fragments"` keeps at most three disjoint action fragments.
  An actions fragment accepts only direct foundation controls, optionally decorated by the public foundation `Tooltip` around one native-forwarding control.
  The census validates entry-specific import provenance and trigger capability; raw elements, app wrappers, facts, renderers and opaque registries remain invalid there.
  `census:ui` (`bun web/scripts/census-ui.ts --lint`, enforced in `bun run lint` and CI's `lint` job) enforces the rule table in `src/checks/ui-rules.ts` and `src/checks/ui-census.ts` across Dispatch and `packages/proof-editor/src`, refusing hand-written controls, covered raw/off-scale values, free-element props and unmigrated card headers with no allowlist and no count baseline.

- To add a shared component: build it in `packages/design/src/components/` (or `src/dom/` with zero React imports for editor/DOM hosts) on Base UI and sheet tokens, export it from `packages/design/package.json` and `src/index.ts`, add unit tests under `packages/design/tests/`, exercise it in `packages/design/consumer/`, update `src/checks/ui-rules.ts` if it replaces a control or form, and verify with `bun run census:ui` and `bun run copy-search`.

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
