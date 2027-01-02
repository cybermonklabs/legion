# Design architecture

`@legion/design` is the private Bun workspace package for the look and controls of the Dispatch web app.
[Dispatch](../dispatch/ARCHITECTURE.md) and its [document editor](../proof-editor/ARCHITECTURE.md) are the only workspace packages that import it.
The editor takes the DOM forms alone.
Dispatch imports the theme into its Tailwind stylesheet, bundles the controls it renders with Vite, and runs the design checks in its tests.
This package has no `AGENTS.md`.

## Parts

- `@legion/design/theme.css` defines the light and dark colour roles as Tailwind v4 theme variables, the Inter font and its fallbacks, the stacking layers of popups, modals and notices, and shared line height and spacing.
  A consumer imports it into its Tailwind stylesheet, and its `@source` directives tell that build to emit the utilities of the controls, the DOM forms, the forms and the compositions, with their unit tests left out, so a consumer needs none of its own; the consumer page adds one for its own pages.

- `@legion/design/ui` provides React controls such as buttons, fields, menus, dialogs, popovers and tooltips.
  Many of the controls, including dialogs and popovers, wrap Base UI and share focus and layering behaviour.
  `EarlyDialogPopup` draws the frame of a dialog without Base UI, for an app that opens a dialog before the script that holds `DialogPopup` has come.
  The two take their look from `src/ui/dialog-look.ts`.
  `EarlyPopoverPopup` is the same for a popover: it draws the frame of `PopoverPopup`, and the app places it and handles its focus and its keys.
  A pending or refused `Button` stays focusable and suppresses activation.
  A `Radio`, `Checkbox` or `Switch` is held by `aria-disabled` or `readOnly`, and a `Radio` also by a `readOnly` group: it stays focusable, keeps its choice, calls no `onClick` and submits no form.
  A `ChoiceMark` is the browser's own radio or checkbox in the look of `Radio` and `Checkbox`, for a choice whose label its caller draws, such as one with formatted words and a text below.
  It holds nothing itself: a caller that holds the choice sets `aria-disabled` and keeps `checked` as it is.
  The three take their edge, face, corners and chosen colours from `src/ui/choice-look.ts`, which also makes the browser print a chosen mark, and a switch that is on, in its colours.
  An empty mark stays without that rule, so that the dark theme does not print it as a filled one.

- `@legion/design/dom` builds a button, a menu list and its items, a popup's frame, a field and a file input with plain DOM, for a consumer without React such as the proof editor inside a ProseMirror view.
  They take their classes from the modules the React controls use (`src/ui/button-look.ts`, `src/ui/field-look.ts` and `src/ui/list-row.ts`) and import neither React nor a component file, and a unit test compares their markup with the React controls'.
  They draw the look alone, in the theme's colours: they have no pending, refused or error state and carry no `PaletteScope` name.
  A button stops a repeated Enter itself, as the React `Button` does, so Enter held down presses it once.
  The caller keeps the focus, every other key, the position and the layer.

- `@legion/design/forms` renders typed values of an issue, including its kind, a person, its priority and urgency, its status, a timestamp, and a link to an issue or pull request.
  The person, priority and time displays use the shared tooltip from `@legion/design/ui`.
  Inside `TooltipsOff` a `Person` has no tooltip and its plain name takes no Tab stop; a `Time` whose value has no `full` date has neither anywhere.
  `Kind`, `Person` with `mark="sign"` and `Time` with the words of `shortDay` are the labels of an issue page's row: a 12 px sign with its word in the kind's colour, the author behind a sign that says who wrote, and the day.
  A `Person` and a `Time` take the size and the colour of the line they stand in.
  `Sign` draws the outlined signs of the kinds and the authors, each from its one path in `src/ui/kind-signs.ts`.
  Dispatch draws the kinds of its Inbox, its cards, its search, its reference picker, its Artifacts tab and the files in an issue's details with it.
  A `Chip` that is a choice on a page takes the name of a sign as `sign` and draws it before its words, as the box at the foot of an issue does.
  A sign without a class takes the size and the colour of its text.
  `PersonAvatar` draws the badge with the initials of a person or an agent, a photo or the agent's mark.
  The letters are a name's leading icon alone, or the first letters of its first two words, and stay out of a selection.
  The badge draws only the letters that fit: a second one that would be cut wraps below the badge and is not seen.

- `@legion/design/compositions` builds `CardHeader`, `Row` and the empty state from the controls and forms.
  Callers map their records to the display values and supply links and action callbacks, so routing, data loading and writes stay in the application.
  The consumer page renders them all.
  `CardHeader` draws the head of every card of the Dispatch Inbox, from data alone: a place without a value is not drawn.
  The theme names each width at which a part of that head gives way as a `--container-card-head-*` size, read against its `cardhead` container.
  A list or a menu of the head is a button with its handlers. The application draws what the button opens, hung from the button's ref.
  `place="pane"` keeps the first line of the head in view while the pane scrolls, and `place="reading"` is the head under a phone's reading strip.
  The note of a refused write lies over the card, so that nothing in the card moves when it comes or goes.

- `@legion/design/checks` exports functions that read source and built CSS so consumers can test their own code against the design rules.
  The checks flag text whose contrast against its background is too low, and classes or theme tokens missing from the build.
  They use TypeScript to read source, Tailwind's scanner and compiler to resolve utilities, and PostCSS to parse stylesheets.
  The built stylesheet token reader and contrast helpers also have separate entry points at `@legion/design/checks/built-css-tokens` and `@legion/design/checks/contrast`.

- The consumer page is a standalone Vite app that exercises the public exports by rendering each control and composition in both schemes for the browser tests.

## Invariants

- The Biome design plugins in `scripts/biome-design/` refuse a native `<button>`, `<dialog>`, `<input>`, `<select>` or `<textarea>` outside the exceptions they name and point to this package's controls.
  They also refuse spacing, corners, layers, type sizes or colours outside the design's scale and roles.
  CI runs them only over the files a change adds or edits in Dispatch's web sources and the proof editor's sources, with test files and fixtures left out, so a file that no change has touched since can still break them.

- A colour names a theme role so that each scheme can set its own values for those roles.
  The Biome plugins and the raw-colour check flag palette colours and literal values where roles belong.
  Dispatch tests the `.ts` and `.tsx` files of its web sources, excluding test files and its `theme/` directory, which holds its class lists and its palette.
  This package applies the same check to the consumer page's sources and leaves its library `src/` outside the check.

- A popup that closes gives the focus back to its trigger through `usePopupFinalFocus` in `src/ui/layers.ts`, unless the focus has already moved to the page or to a popup that was open before this one, such as a text box that a press beside the popup focused.
  A popup opened after this one counts as part of it, and so does a list inside it, also when the popup stays mounted while closed.
  A modal dialog opened after this one does not: while it is open it keeps the focus, as Search does when its key opens it over an open menu.
  A focus that is on the control that had it when the popup opened, such as a text box under a `keepSelection` menu, goes where the caller's `restoreFocusTo` names, and stays where it is when the caller names no target.
  A `Menu` is not modal by default, so a press beside it reaches the page, while a `Select` or a `Dialog` is modal and takes that press.

- The row of an open `Menu` that has the focus is the row drawn grey.
  Base UI counts the rows only when one of them takes the focus, so after its rows change, `MenuPopup` sends `focusin` again from the row that has it.

- A popup takes its stacking layer from `src/ui/layers.ts`.
  A popup opened inside a modal goes above the modal, and any other popup goes below it.
  A part of the page that can leave while its popup is open gives `PopupContainer` an element of its own, and its popups outside a modal are drawn there and leave with it.
  A notice takes `NOTICE_LAYER`: it goes below a list that is open on the page, but above an open `Dialog` of this package and every part in it, a list in it included.
  An app whose notice stands over the foot of an open dialog writes the height that the dialog must leave free there as `--dialog-foot` on the root element, as Dispatch does in `packages/dispatch/web/src/hooks/useFootInset.ts`.
  The frames of the placements `center`, `top`, `under-bar` and `top-card` end above that height, and those of `left`, `right`, `bottom` and `full` do not read it.

- A popover draws nothing until the button that its `anchor` names is drawn, so it takes no focus from a page that lacks the button.
  It looks again for two frames and then says that it closes, with `anchorGone` in the details of that change.
  A ref or a function that gives `null` says that the button is missing.
  A place on the page, such as a rectangle, names a button only through its `contextElement`; without one, the popover opens at the place as it is.
  A menu with `staysInWindow` does the same, but its change says no `anchorGone`, and a submenu does not look for its button.
  The rule is `useAnchorWatch` in `src/ui/popup-rules.ts`.

- While a modal is open, the innermost open modal owns the focus, Escape and the page's keys.
  The list of open modals and the Tab ring are in `src/ui/modals.ts`.
  While that list holds a modal, the page does not scroll, and the room of its scrollbar stays, so the modal's dark layer covers the whole window.
  Tab goes from the modal's last control to the parts that stand above it and back, and stops only where the browser itself would stop.
  Escape closes the part that holds the focus, after a preview of something inside that part.
  The modal hands a letter to the page, so a page that listens for letters asks `innermostModal()` before it answers one.
  A part that stands above the modal (`--layer-notice`, `--layer-popup-in-modal`) belongs to it.
  When the modal opens, Base UI hides each other part of the page from a screen reader, except an `aria-live` element.
  So a part that has to stay readable, such as Dispatch's update notice, stands in an `aria-live` element that is there before the modal opens.
  A modal drawn without Base UI does the same with `holdPageModal` (`src/ui/page-modal.ts`): `EarlyDialogPopup`, and a modal that is an element of the page and not a popup.
  It marks each part that it hides with `data-behind-modal`.
  Such a part is still drawn and a program can still press it, so a page that asks whether a control is there passes over an `aria-hidden` with this mark.
  Neither Base UI nor `holdPageModal` changes anything inside an editor, since an editor draws its content again when an attribute there changes.
  They hide the editor as a whole, with the `aria-live` elements in it.

- `PaletteScope` names the palette of the controls it wraps, for a page with colours of its own, and a user's stylesheet gives that name its colours.
  It goes around the page's own controls, not around the page, since a part that the page shares with other pages keeps the theme's colours.
  A control puts the name on its own element, not on a wrapper, since a popup can open outside the page's element.
  A shared part drawn inside a scope goes in `<PaletteScope name={null}>`, which ends the scope: the controls in it and its text have the theme's colours.
  Buttons, `ButtonLink`, fields, `InlineTextarea`, `Select`, `PickerTrigger`, the parts of a `Listbox`, check boxes, radio buttons, `ChoiceMark`, `DisclosureButton`, switches, chips, segmented controls, tabs, menus, popovers, dialogs and `Skeleton` carry the name; another control draws in the theme's colours until it carries it too.

- `useListbox` (`src/ui/use-listbox.ts`) holds the typed words, the marked row and the keys of a list that a person searches and walks by key.
  Dispatch's pickers of labels, people, status and priority use it, and its Filter and View menus.
  `useListboxRows` holds the mark and the keys alone, for a list whose rows are found elsewhere, as in Search; there a marked row that leaves is forgotten.
  The `keys` of both answers true when the caller has to stop there: the hook used the key, or the key belongs to an input method.
  `setActive(null)` marks no row, and `setActive(undefined)` marks the first.
  `useListbox` also builds the ids of the parts from the `id` of the list: a row takes `rowId(row)`, and the `Listbox` takes `optionsId`.
  The text box spreads `searchProps`, which holds its id, its words, its keys and the names of the list and of the marked row.
  The hook scrolls the panel until the marked row shows: when the list opens, after a move and after typed words.
  A caller with another way to bring a row into view gives it as `show`; `onMark` only tells the caller that a move or typed words marked a row.
  A closed button that opens such a list asks `listboxOpeningWords(event)`: an arrow opens the list, a typed letter opens it with that letter in the text box, and `undefined` leaves the key alone.
  `ListboxStatus` says aloud that no row matches; it stays drawn while it is empty and takes its words after it is drawn, since a screen reader hears only a change in a region that is already there.

- A button in a row of 12 px words takes `size="compact"`, which makes its words 12 px and keeps the height and the press area of every button; `secondary-compact` and `secondary-small` have heights of their own for the pages that draw them today.

- A check of built CSS fails when it cannot read what it checks.
  The design rules refuse a stylesheet that gives the classes no utility.
  Builds of the consumer page with a changed text role and a changed font prove that a check fails its own test if it misses such a change.

- The package depends only on packages outside the workspace and declares React and React DOM as peers, so the controls render with the consumer's React.

- A module of this package only defines its exports when it loads: `sideEffects` in `package.json` lists the stylesheets alone, and a bundler drops every other module that a page does not use.
  A module that must act when it loads joins that list.

- The name of a `ToggleIconButton` says what a press does, such as "Pin issue" and "Unpin issue": the button announces no pressed state, so a fixed name would tell a screen reader nothing about it.

- The Envoy image builds Dispatch's web app from a copy of this package's `src` alone (`packages/envoy/docker/Dockerfile`), so the web app's shipped code imports nothing of this package outside `src`, the checks included.

## Build and run

The package is not built or released separately.
Consumers import the TypeScript and CSS sources and build them with their own bundler.
From `packages/design`, `bun run typecheck` checks this package, and `bun run test` builds the instrumented consumer pages and runs the unit and check tests.
`bun run consumer` serves the consumer page in the Vite development server.
Under Bazel, `:typecheck` and `:bun_test` run the type check and Bun tests respectively, and `//packages/design:dist` builds the instrumented consumer pages for the Bun checks of emitted styles and assets.
The `:consumer_browser_shard_*` targets run Playwright tests of the built consumer page in Chromium and WebKit, in the `browser` class.

## Where to start

- `src/ui/index.ts` exports the controls consumers may import.

- `src/theme.css` defines the colour roles, the Inter font and its fallbacks, the focus rules, and the layers.

- `checks/index.ts` exports the checks that consumers run in their tests.

## Component notes

[Design package component note](../../.dispatch/architecture/design.md)
