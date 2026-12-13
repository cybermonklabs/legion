# @legion/design

The design package of this repository's React, Vite and Tailwind apps.
It holds the palette, the light and dark colour roles, the token stylesheet, the Inter font and its licence, the shared controls of twelve families and their support code, the design checks each app runs, and the layout instruments.
Dispatch's web app (`packages/dispatch`) imports it.
`consumer/` is an independent app whose application source imports only the public entries, so that its build, checks and browser run prove the package works without Dispatch.
Its tests intentionally share the package's preloads.
`AGENTS.md` has the design rules every app follows.

The package is source only.
Each entry of the `exports` of `package.json` names its `.ts`, `.tsx` or `.css` source, so an app's Vite build bundles it, a Bun test imports it and Playwright's Node run transforms it.
Each public module has an entry of its own, and no entry is a pattern: import a module by its full entry, such as `@legion/design/components/DataTable`.
The package imports no product code, and `biome.json` refuses such an import under `packages/design/**`.
Its peer dependencies are `react`, `react-dom`, `react-router-dom`, `@tanstack/react-table` and `@tanstack/react-virtual`.

## Public entries

The twelve control families, each entry under `@legion/design/components/` except the dialog hook:

| Family | Entries |
| --- | --- |
| Tables | `TableShell`, `DataTable`, `ColumnsMenu`, `table-layout`, `table-keys`, `table-storage`, `table-meta` (the one `ColumnMeta` augmentation of TanStack Table), `useScrollEnds` |
| Pager | `Pager` |
| Tabs | `Tabs` |
| Search | `SearchBox` |
| Filters | `ColumnFilter`, `MultiSelect`, `DisplayMenu`, `ControlRow`, `PanelTrigger`, `MoreMenu`, `ViewPanel`, `filter-chips`, `Popover`, `panel-geometry`, `bar-look` |
| Segmented controls | `SegmentedControl` |
| Chips | `Chip`, `CappedGroup` |
| Badges | `Badge` (`AttentionBadge`), `Pill` (`Pill`, `LabelPill`, `StatusPill`) |
| Buttons | `StepButton`, `RefusableButton`, `CopyButton`, `SplitButton`, `BarAction` (`BarAction`, `PanelAction`), `copy-button-classes` |
| Selection bars | `SelectionBar` |
| Empty states | `EmptyState` |
| Dialogs | `Dialog`, `ConfirmDialog`, `dialog-stack`, and the shared hooks `@legion/design/hooks/useCloseOnNavigation` and `@legion/design/hooks/useMediaQuery` |

`SplitButton` is a shared package control.
`PeoplePicker` stays in Dispatch.
`PanelTrigger` also exports its parts, `PanelRoot`, `PanelRootTrigger` and `PanelPopup`, for a trigger that stands inside another composition: a person's name that opens a panel (`PersonValue.disclosure`) is the `PanelRootTrigger` of the `PanelRoot` around its card header.
`SelectTrigger` fills its field by default; `sizing="content"` keeps an inline picker's width with its displayed value.

`Tree` exports the data-driven `Tree`, the ordinary-children `TreeRoot` and `TreeItem`, and `TREE_ITEM`, the typed semantic props for a rich `Row` that is itself a tree item.
Data-driven tree labels are strings; rich content uses ordinary children, never a label renderer.
Both forms use `treeNavigationAction` for ArrowUp/Down, Home/End, ArrowRight open/enter and ArrowLeft close/parent.
It takes visible rows' levels, expansion and traversal eligibility and returns a focus or expansion action.
Product keymap adapters keep their named extra keys, focus hand-offs and controlled single Tab stop, but delegate standard movement to this function.
`Row` forwards native div refs, data attributes, ARIA and events to its existing frame, preserving its own class recipe and `data-selected` state.
With no typed heading, rich children remain direct children of that frame, so a marker for their content belongs on the frame itself.
`sizing="content"` preserves intrinsic width for content-only rows; rows with responsive `RowGrid` places keep the default inline-size container.
`RowGrid`, `RowFoldControl`, `RowMarkPart`, `RowWords`, `RowState`, `RowMetadata`, `RowActions` and `RowBody` expose those same places for rich outline content through ordinary children.
The retained `selected` state paints the fill, enclosing hairline and leading rule independently of actual keyboard focus.

For a row whose controls and facts interleave in its native reading order, use `RowGrid composition="fragments"` inside the existing `Row` frame.
Its direct children are `RowFragment` (`id`, `place`, ordinary `children`) and `RowActionFragment` (`id`, typed `action`, optional `dataAttributes` for its real wrapper).
Fragment ids are unique within that grid and remain stable across updates.
There is at most one fragment each for `fold`, `mark`, `words`, `attribution` and `context`, two for `status`, and three for `actions`.
Conditional children may be absent; another component, DOM wrapper or React fragment cannot stand between the grid and these children.
The owner rejects an unsupported child, a duplicate id or an excess fragment.
`RowActionFragment` accepts `CardHeaderAction`, not children or a renderer, and uses the existing header action renderer.
A compound `RowFragment place="actions"` holds adjacent foundation controls, such as `Button`, `CopyButton`, `SelectTrigger` or `MenuTrigger`, in their native order; the application keeps their state, controllers and dialog bodies.
`census:ui` refuses any other child there, naming its file and line: a raw element, an application component (even one that draws a `Button`), a status, person or time form, text, a renderer, an extra prop or an opaque registry.
The public foundation `Tooltip` may decorate one native-forwarding foundation action control there; the census checks both imports and the actual child, even when its content is empty or disabled.
It permits no intervening fragment or wrapper, additional child, spread prop or renderer slot.
Keep the original Tooltip around the original control inside the action fragment.
`keepTrigger` preserves that trigger while content comes and goes; a tooltip-free surface still receives the original child.
The named `MultiSelect` export from `@legion/design/components/MultiSelect` is a direct searchable action control, but cannot be a Tooltip child because it keeps its native trigger private.
`CopyButton` and `StepButton` likewise compose their own controls rather than forwarding a Tooltip trigger.

The DOM and native Tab order follow the supplied children.
The shared stylesheet allocates separate action columns and status rows in their one logical region.
Below a 900 px frame, identity, status, attribution, actions and context occupy successive lines.
The caller supplies no fragment position, width or ordering style.
Environment facts such as a machine, literal directory and roles belong in `context`, which remains visible when a separately retained conversation body is closed.
Both modes preserve their supplied native order and use the shared row's reserved tracks.
The ordinary actions place retains its measured wrapped height while controls leave during a write, and remeasures when its row's inline size changes.

Each fragment is a real, direct grid child with `data-row-part`, `data-row-fragment` and its owner-allocated `data-row-fragment-index`.
A geometry reader checks the common grid owner, unique identities, allocated subtracks, containment and non-overlap before aggregating boxes by place.
It also checks each field or control against its own fragment and excludes other places from the aggregate region.
An enclosing union or a marker alone does not establish ownership.

The consumer's `rows` fixture drives both row modes at each browser width in both schemes, including 1024 and 390 px.
Its compound-control rows also drive the public searchable selector and approval control through stale/current tooltip content, a review dialog and close-return focus.
The same native controls retain their identity across those content changes, and tooltip-free rows draw their complete approval facts as ordinary context.
With the consumer build available, `bun packages/design/consumer/driver.ts --check browser` runs that proof.
Run the same command with `DESIGN_ROW_FRAGMENT_FAULT=copy-outside`, `copy-overlap`, `field-owner` or `field-overlap`, one value per run.
Each fault must make that command fail.
These faults move a copy fragment, overlap copy fragments, reassign an activity fact to actions, or move a field beyond its owner, while leaving the fragment markers in place.

`Kind` accepts `markOnly` for a decorative glyph inside an already named host.
The host keeps the accessible kind label; the foundation supplies the same neutral SVG without duplicating its visible word.

`DialogPopup` accepts `keepMounted` to preserve hidden dialog children (such as a phone thread composer) across close/reopen.
`PopoverPopup` accepts `kind="tooltip"` for delegated hover previews and automatically elevates both positioner and popup to `z-popup-modal` whenever its anchor sits inside an open dialog.
`Button` preserves a caller's explicit `aria-busy` attribute whenever `pending` is false.
Typed button actions keep native `disabled` separate from focusable `pending` and `held`, and expose `expanded` for their controlled disclosure.
Completed actions do not release their measured room to neighboring fields until the container width changes.
The independent consumer's `headers` family checks that transition alongside the row fixtures, without hidden copies of the completed controls.
`CardHeader` and `Row` accept a typed `kind: "copy"` action backed by `CopyButton`, including its inline confirmation and external `failureIn` host.
Its optional `text` is a visible string before the copy icon; `label` remains the accessible-name override.
Without `text`, the copy action keeps its existing icon-only appearance.
`Attribution` accepts either typed `person`/`time` values or ordinary inline `children` without forcing flex layout.
`@legion/design/dom` also exports `createCheckbox` and `createModalDialog` for non-React DOM hosts.

The other entries:

| Entries | What they hold |
| --- | --- |
| `@legion/design/components/` `DisclosureToggle`, `TruncatedText`, `control-names`, `focus-place`, `held-press`, `narrow-bar`, `reader-acts`, `panel-nesting`, `row-marker`, `surface` | The support code of the controls: the disclosure toggle, truncated text, the control marks (`CONTROL`), the focus hand-off of a press, the hold on a control that cannot be pressed now, reader-owned bar narrowing, delayed focus permissions, nested panels, what counts as a row, and the tooltip switch. |
| `@legion/design/shell/` `keymap`, `KeymapProvider`, `ChordIndicator`, `roving`, `ViewportAnchor`, `native-anchoring`, `readers-place`, `readers-scroll`, `hear-presses` | The keyboard registry and its provider, the chord indicator, roving focus and focus-leaving watches, the anchor that keeps the reader's row in place across a commit, shared native-scroll-anchoring holds, and the reader's place and scroll. |
| `@legion/design/hooks/` `inputMethodKey`, `observe-strip`, `useCopyFeedback`, `useFocusHandOff`, `useFootInset` | The hooks the controls use, including the focus hand-off of a removed element and its reader-leaving watch. |
| `@legion/design/lib/clipboard` | `copyText`, the clipboard write, and `COPY_FALLBACK_ATTRIBUTE`, the marker of its temporary fallback field. |
| `@legion/design/config` | `configureDesign`, `designConfig` and `DesignNotConfigured` (section "Host configuration"). |
| `@legion/design/theme/` `tokens`, `palette`, `classes`, `shell-classes`, `color-tokens`, `contrast` | The sheet values, their swatches, the class recipes, the contrast registry (`CONTRAST_CHECKS`, `pair`, `registerText`), `THEME_COLORS` and the colour conversions. |
| `@legion/design/fonts/subset-script` | `subsetScriptValue` and `subsetRanges`, which read `fonts/inter/subset.sh`. |
| `@legion/design/css/` `variants.css`, `foot.css`, `tokens.css`, `base.css`, `controls.css`, `theme.css` | The shared stylesheet (section "CSS"). |
| `@legion/design/checks/` `design-app`, `no-raw-colors`, `theme-tokens`, `contrast`, `text-on-background`, `styles-pin`, `one-definition`, `classes-in-build-css`, `font-hash`, `copy-search` | The design checks (section "Checks"). |
| `@legion/design/checks/` `css-source`, `css-colors`, `raw-color-pattern`, `built-css-tokens`, `strip-comments`, `class-strings`, `stylesheet-sources` | The readers the checks use: CSS blocks and colours, the raw-colour pattern, a build's linked stylesheets and tokens, comments, class strings, and the files an entry stylesheet imports. |
| `@legion/design/checks/class-branches`, `@legion/design/checks/clone-options` | The shared `inputClasses` branch labels and values, and the jscpd scan settings shared with the clone gate. |
| `@legion/design/layout/measure`, `@legion/design/layout/check` | The layout instruments: `measureLayout` and `LAYOUT_WIDTHS`, and the pinned faces, `judgeReading` and `measureSettledPage` for Playwright. |
| `@legion/design/testing/` `act-rule`, `armed-press`, `chips-line`, `control-size`, `deploy-table`, `document-order`, `fake-clock`, `foot-float`, `frames`, `held-count`, `input-method-keys`, `laid-out-rows`, `list-picks`, `readers-place-harness`, `same-elements`, `scroll-box`, `table-shell`, `user` | The act rule of a test preload (`installActRule`, `quietConsoleError`) and the test helpers that the package's tests and an app's tests share. |
| `@legion/design/testing/theme-colour-readers` | The generic colour-utility, token-declaration and export readers; each suite supplies its own theme, tint and page tables. |
| `@legion/design/testing/focus-line`, `@legion/design/testing/act-summary` | The armed focus-line fixture and its focus/scroll helpers, and the child-run summary and failed-row readers. |

`checks/class-strings` also exports `variantsOf` and `alphaSlash`, which read variant and alpha separators outside bracketed or parenthesized values.
The colour readers and text/background check share that grammar.

## CSS

A new app imports Tailwind and then the whole shared stylesheet:

```css
@import "tailwindcss";
@import "@legion/design/css/theme.css";
```

`css/theme.css` imports the five shared files in this order:

1. `variants.css`: the `narrow-or-short`, `short`, `refused` and `touch-floor` variants.

2. `foot.css`: `@property --foot-clearance` and the spacer of a scroller marked `data-foot-clearance="after"`.

3. `tokens.css`: the package's source registration, the sixteen sheet colour roles, legacy role aliases, sizes, spacing, corners, focus, popup shadows, and the `type-*` and `z-*` utilities.

4. `base.css`: the root's font stack, colours and colour scheme, the body margin, the transition of buttons and links, the `"Dispatch Inter"` face and its eight fallback faces.

5. `controls.css`: `--copy-box` and the sizes of the bar controls.

Tailwind replaces each `@import` where it stands, so the rules keep this order.
Dispatch imports the five files one at a time, each where its rules stood in Dispatch's stylesheet, and keeps its own rules between them (`packages/dispatch/web/src/styles.css`).
Dispatch declares its own tokens in a `@theme` block right after its import of `tokens.css`, and the copy search refuses an app's declaration of a package token.

## Sheet values

`theme/tokens` exports `SHEET_COLOR_ROLES`, `SHEET_COLORS`, `TEXT_STYLES`, `SPACE_SCALE`, `CORNER_RADII`, `SIZES`, `LAYERS`, `FOCUS_RING`, `POPUP_SHAPE` and `SHEET_CONTRAST_PAIRS`.
The colour table keeps each role's light and dark hex, its job and its named OKLCH pair.
The contrast registry checks all 25 sheet pairs in both schemes.
Legacy class exports remain available and resolve to these roles; the navigation rail keeps fixed dark sheet swatches in both schemes.
Shared colour tokens use `@theme static` so scripts and aliases can read them before a class names them.
Only the fourteen changing sheet roles declare dark overrides; legacy aliases inherit those changes through `var()`.
Dispatch's feature, chart, presence and fixed-dark icon-rail swatches stay in its own palette module.

Standalone DOM styles read the same four typography styles through public CSS variables:

| Style | Size variable | Line-height variable | Weight variable | Existing values |
| --- | --- | --- | --- | --- |
| `type-title` | `--type-title-size` | `--type-title-line-height` | `--type-title-weight` | 20px / 28px / 600 |
| `type-body` | `--type-body-size` | `--type-body-line-height` | `--type-body-weight` | 14px / 20px / 400 |
| `type-prose` | `--type-prose-size` | `--type-prose-line-height` | `--type-prose-weight` | 14px / 22px / 400 |
| `type-meta` | `--type-meta-size` | `--type-meta-line-height` | `--type-meta-weight` | 12px / 16px / 400 |

`tokens.css` defines each value once in its static theme, and each `type-*` utility reads those same variables.
Importing the shared stylesheet makes the variables available to both factory classes and handwritten DOM styles; an app declares no second typography table.

## Source registration

`css/tokens.css` starts with `@source "../src";`.
Tailwind reads an `@source` path from the directory of the sheet that holds it, so each app that imports `tokens.css`, directly or through `theme.css`, generates the classes of the package's source, wherever the app's own stylesheet is.
An app's automatic class detection reads its own Vite root, which does not hold the package, so without this line the package's controls draw classes that have no rule.
The registration names `src/` alone: the package's `tests/` are not read for classes.

## Font

`css/base.css` declares the face `"Dispatch Inter"`: `fonts/inter/InterVariable-subset.woff2`, weights 400 to 700, for the characters of its `unicode-range`.
It also declares the fallback families `"Inter fallback"` and `"Inter fallback DejaVu"`.
The root activates `"Dispatch Inter"` first in `--font-sans`, followed by those fallbacks, `ui-sans-serif`, `system-ui` and `sans-serif`.
Its `font-family: var(--font-sans)` applies to every page, including Dispatch and the independent consumer, without an app-specific activation rule.
Monospace text keeps its own font stack.

`fonts/inter/LICENSE.txt` is the font's licence, the SIL Open Font License 1.1.
`fonts/inter/package.json` is what `scripts/third-party-notices.ts` reads to list the typeface in a build's notices.
`fonts/inter/subset.sh` cuts the file from the Inter release and holds its SHA-256 (`SUBSET_SHA256`), which the font-hash check compares.

## Host configuration

An app calls `configureDesign` (`@legion/design/config`) once in each browser realm before its first render, and once in each test preload.
The package has no default configuration: before the call, `designConfig()` throws `DesignNotConfigured`, so a control that reads a value fails.

- `actionBounds`: `{ sendMs, requestMs }`, the app's write and read deadlines in milliseconds.
  The focus hand-off of a press (`components/focus-place.ts`) reads them at each press.
  A control held after the press keeps the press live for at most `sendMs` from the press.
  At `sendMs + requestMs` from the press, or from the last write its action began, the press stops counting what is still on.

- `searchMaxLength`: the default `maxLength` of `SearchBox`, a number, or `null` for none.

- `hoverCard`, optional: `{ contains(target), openedIn(row) }`, which say whether an event target is inside the app's hover card and whether the card was opened from a row.
  While the pointer is on the card a row opened, `ViewportAnchor` keeps that row as the row under the pointer.
  Without `hoverCard`, no hover card holds a row.

- `selectionKeys`, optional: `() => readonly KeyBinding[]`, the shortcuts of the app's selected-words bar.
  The innermost open dialog registers these bindings in its own scope for words selected inside it.
  Without `selectionKeys`, a dialog registers no selection bindings.

- `folds`, optional: `{ anchor(element), hiddenAttribute }`, the app's document-fold adapter.
  `anchor` returns the element whose box represents an element hidden by a fold, and `hiddenAttribute` names the attribute on each hidden block.
  The reader's place stays outside folded blocks.
  Without `folds`, nothing is folded.

- `useNamedScrollers`, optional: `(box, enabled) => void`, a React hook, the app's naming of a box that scrolls.
  `TableShell` calls it on its own box, enabled while the box holds no control, so a box that keeps the browser's own Tab stop carries a name while its content runs past it.
  Without `useNamedScrollers`, that box stays unnamed.

Dispatch keeps its configuration in one object, `DISPATCH_DESIGN_CONFIG` (`packages/dispatch/web/src/design-config.ts`): its own constants, its reference preview's predicates, its selected-words keys, its folds and its naming of a box that scrolls.

```ts
export const DISPATCH_DESIGN_CONFIG: DesignConfig = {
  actionBounds: { sendMs: SEND_DEADLINE_MS, requestMs: REQUEST_DEADLINE_MS },
  searchMaxLength: SEARCH_QUERY_MAX,
  hoverCard: { contains: refPreviewCardContains, openedIn: refPreviewOpenedIn },
  selectionKeys: selectionBarKeys,
  folds: { anchor: foldAnchor, hiddenAttribute: OUTLINE_HIDDEN_ATTR },
  useNamedScrollers: useNamedTableBox,
};
```

Its app (`web/src/main.tsx`) and its unit tests' preload (`web/src/__tests__/setup.ts`) each call `configureDesign(DISPATCH_DESIGN_CONFIG)`.

## Keymap scopes

`useKeymap` and `useKeymapScope` (`@legion/design/shell/keymap`) take a `KeymapScope`, a key of the interface `KeymapScopes`.
The package declares the scopes `global` and `dialog`.
While a `dialog` scope is on the stack, it is the only scope the registry reads.
An app adds its own scopes with a module declaration, in a file that each of its TypeScript programs includes:

```ts
import "@legion/design/shell/keymap";

declare module "@legion/design/shell/keymap" {
  interface KeymapScopes {
    inbox: true;
  }
}
```

Dispatch declares its page scopes in `packages/dispatch/web/src/features/shell/keymap-scopes.ts`.
A scope that no declaration names does not compile.

The app and the package's own controls share one registry, `appKeymap`, which `KeymapProvider` binds to `window`.
A unit test builds a registry of its own with `createKeymap`.

## Tooltip switch

`TooltipsProvider` (`@legion/design/components/surface`) accepts `children` and `enabled?: boolean`, which defaults to `true`.
`useTooltips()` reads that switch and defaults to `true` outside a provider.
`enabled={false}` suppresses pointer tooltips without changing the controls' sheet palette.
Controls that expose full values without tooltips retain their wrapping, accessible names and focus behavior.
Dispatch's `features/issue-page/NoTooltips.tsx` combines this switch with its independent word and author-mark table.

On a tooltip-free surface, `Time` keeps its short visible text and supplies the full value through `aria-description` unless the caller supplies a description or description link.
An explicit empty description remains empty, and `aria-describedby` retains precedence.
This metadata is not a visible full-date route; the host must expose that value through its keyboard-reachable content.

## Focus and scroll

The focus and scroll support shares one instance across an app and the controls.
An app imports `focus-place`, `reader-acts`, `narrow-bar`, `roving` and `native-anchoring` through their public entries, rather than keeping local copies.
`watchFocusLeaving` cancels a pending hand-off once the reader moves elsewhere, even if a later removal drops that focus onto the body.
`AnchoringHold` restores a box's inline anchoring rule only when its last holder releases it.
`Dialog` restores its saved opener by default; `restoreFocusTo` can return an element to override it or `false` to veto restoration, including through a replacement dialog.
Nested dialogs retain their own opener when an owned portalled list autofocuses.

`Tooltip` uses `z-popup` outside a dialog and `z-popup-modal` inside one.
Its portal keeps the modal context, so the popup stays above the backdrop without a host override.
`Tooltip.keyboardOwner` binds an existing focused element or ref without adding a Tab stop.
`keyboardOwnerActive` makes an explicit focus owner's binding conditional; active-descendant options use `VirtualOptionTooltips` below.
A hover popup describes its trigger; a keyboard popup describes the element that holds focus.
A caller whose tooltip is live only while a button is disabled can use a named, focusable span around the hard-disabled button, preserving disabled activation and the host's other keys.

`VirtualOptionTooltips` from `@legion/design/components/Tooltip` groups actual `Tooltip` children within one option reached only through `aria-activedescendant`.
It accepts ordinary `children`, `keyboardOwner` (the existing input/editor element or ref), `option` (the actual option element or ref) and `active`.
It adds no DOM wrapper, focus stop or key handler.
The focused owner must be an input, textarea or editable element; its current `aria-activedescendant` must name that connected, non-tabbable `role="option"` element.
An option taking DOM focus does not use this shared keyboard route.

The boundary opens one Base UI keyboard popup, anchored to and describing only that active option.
The input/editor's description attributes remain untouched.
Every live child tooltip contributes its complete current `content`; nested callers and equal words remain separate contributions.
Give each caller a stable `contributorId` to bind its facts to an independent inventory.
A missing caller identity does not omit its facts: its mounted source identity is used instead, so an inventory expecting a named contributor can reject it.
Each caller keeps its own hover target and content.
A pointer opening closes the shared keyboard popup and other pointer popups for that same input/editor.
Changing the active option or returning keyboard focus restores the shared keyboard route.

The actual trigger and its popup contribution share `data-tooltip-contributor` and `data-tooltip-source`.
The first holds the supplied caller identity; the second identifies that mounted trigger instance.
The shared popup has `data-tooltip-mode="keyboard"` and `data-tooltip-option` equal to the actual option ID.
Its contributor elements contain the actual registered content, not an app-supplied summary.
An individual hover popup has `data-tooltip-mode="pointer"` and that caller's contributor/source attributes.
On a tooltip-free surface, the boundary renders no popup and `Tooltip` returns its original trigger without these attributes.
The app still owns its full-information keyboard route.

`tests/components/Tooltip.test.tsx` covers virtual-option contributions, pointer exclusion, owner changes and description cleanup.
Run `bun run test tests/components/Tooltip.test.tsx` and `bun run typecheck` from `packages/design` in the authorized test environment.
The app's browser proof must also switch actual active options, retain input/editor focus and descriptions, match every contributor's full words and current trigger provenance, and reject all five tooltip fault controls.
Removing one contributor must fail its inventory check even when the shared popup still opens.

`MultiSelect` with `focusOnOpen={false}` leaves focus ownership with its caller.
Its optional `searchInputRef` exposes the mounted native input, including when the portal mounts after the opening commit.
A caller can wait for that input and its loaded options together before applying its existing focus hand-off.
A close restores genuinely lost focus without replacing a connected caller landing.
Returning focus to the caller does not dismiss the list; Tab at its edge, Escape, the trigger and outside pointer presses retain their close paths.

## DesignApp

The checks that inspect an app's source, stylesheet or emitted classes take a `DesignApp` (`@legion/design/checks/design-app`).
An app declares it in a module of its own that exports it as `designApp`, with absolute paths resolved from that module (`import.meta.dir`), so no package code names an app path.
Dispatch's is `packages/dispatch/web/scripts/design-app.ts`, and the consumer's is `consumer/design-app.ts`.

- `sourceRoots`: the trees the source checks read.
  The raw-colour, theme-token and text-on-background checks also read the package's `src/`.

- `testRoots`, optional: trees of assertions, where the copy search allows a swatch value and still finds every other kind of copy.

- `stylesheet`: the app's entry stylesheet.
  The checks follow each of its imports of a relative path or a `@legion/design/` entry (`stylesheetSources`).

- `assetRoots`: the app's own asset trees, which the copy search reads.
  A root that does not exist is read as empty.

- `classModules`: the app's own class modules, read beside the package's `theme/classes.ts` and `theme/shell-classes.ts`.

- `builtDir`: the app's production output, whose `index.html` the built-class and font-hash checks read.

- `functionBranches`: the explicit branches of each class function, each a label and the class string it returns, such as `inputClasses(true)` and `inputClasses(false)`.
  `checks/class-branches` exports `SHELL_CLASS_FUNCTION_BRANCHES` for the shared `inputClasses` branches.

- `headerCards`: each card-header or item-row caller, its named places and its reachable states.
  The browser proof executes those states; a declaration alone is not coverage.

- `tooltipCallers`, optional: caller identities and case identifiers, with the app's route and enabled, shell or suppressed context.
  The app owns the seeds and browser drivers; the package imports none of them.
  Source discovery remains independent of these declarations.

- `exemptions`: the checks' app-specific scan settings and exceptions.
  `rawColorDirectories` excludes directories from the raw-colour scan.
  `literalFiles` permits source colour literals in named files, and `tokenExcludeRoots` excludes trees from the theme-token scan.
  `textIdentifiers` excludes named recipes from text/background classification, and `pairs` excuses `textIdentifier|backgroundIdentifier` pairs.
  `chip` excuses exact source elements by file, matching text and reason.
  `controlRoots` selects the one-definition scan's roots.
  `swatchModules` adds the app's swatches to the stylesheet pin check.
  `structural` approves a structural match by its app file, its original package file and a reason.

- `minimums`: each check's guard count, so a check that read too little fails.
  `contrast` is the least number of registered pairs.
  Each other count must be exceeded: `rawColors`, `themeTokens`, `components` and `controls` count the app's files the check read, `backgrounds`, `texts` and `registeredPairs` count the text-on-background check's composites and pairs, and `classes` counts the class tokens of the built-class check.

- `local`: the approved product-local definitions, each a file, a symbol or a CSS selector, and a reason.
  The copy search permits those named local values or definitions even when they equal a shared one, but never an override of a package token.

## Checks

Most checks take a `DesignApp` and return findings.
`findCopies` also returns its file count, while `checkFontHash` takes a file or built directory and throws on a hash mismatch.
An app runs each in its own tests and commands.

| Check | Function | What it refuses |
| --- | --- | --- |
| `checks/no-raw-colors` | `checkRawColors` | A palette colour utility in source, and a class built from a dynamic part in a class module. |
| `checks/theme-tokens` | `checkThemeTokens` (async) | A `dark:` variant, a palette colour utility or a literal colour in source, except a literal in a swatch module (`literalFiles`), a literal colour of the stylesheet outside its token declarations, and a colour utility whose role no `@theme` block declares. |
| `checks/contrast` | `checkContrast` (async) | A registered pair below its ratio in the light or the dark scheme. |
| `checks/text-on-background` | `checkTextOnBackground` (async) | A text recipe drawn on a background recipe with no registered pair, and an element or a class string that gives one property two colours. |
| `checks/styles-pin` | `checkStylesPin` (async) | A stylesheet colour with no swatch annotation, and one that differs from its swatch. |
| `checks/one-definition` | `checkOneDefinition` | A page's own copy of a shared control (`AGENTS.md`). |
| `checks/classes-in-build-css` | `checkClassesInBuildCss` (async) | A class of a class module with no rule in the built stylesheet, and a `@theme` or dark-scheme token missing from the build. |
| `checks/font-hash` | `checkFontHash`, `checkFontSourceHash` | A font file, a built app's `"Dispatch Inter"` file, or a stylesheet's face whose SHA-256 is not `SUBSET_SHA256`. |
| `checks/copy-search` | `findCopies` (async) | A copy of a shared swatch, a token table or a token override, the font's bytes, an exported definition from `src/components`, `src/shell`, `src/hooks`, `src/theme`, `src/layout` or `src/config.ts`, a re-export of a package entry, and a structural copy of package source (jscpd, 50 tokens and 5 lines). |

`checkThemeTokens` reads the app's current `@theme` declarations on each call and gives them to Tailwind's own class reader, which tells which utilities take a colour.
The built-class check reads complete class selectors, including CSS escapes, rather than matching names inside other selectors, values or comments.
The copy search prints the number of files it read, and it fails when the app's source and asset roots contain no file, even if its entry stylesheet exists.

## Commands

Each command below is one that CI or the consumer driver runs as written.
A command runs from the directory the table names.

| Directory | Command | CI step | Needs |
| --- | --- | --- | --- |
| `packages/design` | `bun run test tests` | `dispatch-ui / dispatch-ui-share`, `//packages/design:bun_test` | No build: the tests run under happy-dom, in random order, with test root `./tests`. |
| `packages/design` | `bun run typecheck` | `dispatch-ui / dispatch-ui-harness-share`, `//packages/design:typecheck` | No build. |
| `packages/design/consumer` | `bun run build:checks` | `dispatch-ui / dispatch-ui-share`, `//packages/design:consumer_build` | Builds once, then runs `bun run check:classes` and `bun run check:font-hash` in the same sandbox. |
| `packages/design/consumer` | `bun run test` | `dispatch-ui / dispatch-ui-share`, `//packages/design:bun_test_consumer` | No build: it runs `families.test.tsx`, one row for each control family, and `design-checks.test.ts`, each check of the consumer's source and stylesheet. |
| `packages/design/consumer` | `bun run copy-search` | `dispatch-ui / dispatch-ui-share`, `//packages/design:consumer_copy_search` | No build. |
| `packages/design/consumer` | `bun run typecheck` | `dispatch-ui / dispatch-ui-harness-share`, `//packages/design:consumer_typecheck` | No build. |
| `packages/dispatch` | `bun run check:font-hash` | `dispatch-ui / dispatch-ui-share`, `//packages/dispatch:build` through `scripts/build-checks.sh` | Dispatch's build (`bun run build:web`). |
| `packages/dispatch` | `bun run check:classes` | `dispatch-ui / dispatch-ui-share`, `//packages/dispatch:build` through `scripts/build-checks.sh` | Dispatch's build. |
| `packages/dispatch` | `bun run copy-search` | `dispatch-ui / dispatch-ui-share`, `//packages/dispatch:copy_search` | No build. |
| `packages/dispatch` | `bun run check:programs` | `dispatch-ui / dispatch-ui-harness-share`, `//packages/dispatch:check_programs` | No build. |

No command in the table needs a browser.
`bun run check:programs` holds each tracked TypeScript file of the package to exactly one program: the package's own (`tsconfig.json`) or the consumer's (`consumer/tsconfig.json`).
No command lints the package alone: the lint job's Biome check of the whole tree covers it.
Dispatch's clone gate (`bun run check:clones` in `packages/dispatch`) also reads `packages/design/src`.

Dispatch's `copy-search` script runs `src/checks/copy-search.ts` with `--app web/scripts/design-app.ts`, and its `check:font-hash` script runs `src/checks/font-hash.ts` with `--built web/dist`.
A check's command loads the `designApp` export of the module that its `--app` option names (`designAppFromArgs`).
The consumer's scripts run the same checks through `consumer/driver.ts`.

### The consumer driver

The driver runs only in an authorized builds Job: it builds two apps and starts Chromium through Playwright.
It runs from any directory, since each script changes to its own.
Browser tooling loads only for browser-dependent checks.

```bash
packages/design/consumer/run-driver.sh
packages/design/consumer/run-driver.sh --faults
packages/design/consumer/dispatch-faults.sh
```

`run-driver.sh` does these steps in order, and prints one `PASS step` line for each:

1. A frozen install (`bun install --frozen-lockfile`).

2. Dispatch's build (`bun run build:web` in `packages/dispatch`) and the consumer's (`bun run build`).

3. The module graph of each build, read from its source maps: one root each for `react`, `react-dom` and `react/jsx-runtime`, and in the consumer's build no product module and the palette's module, `src/theme/palette.ts`.
   The controls reach only the class recipes, whose swatches the build drops, so the consumer's palette section imports `@legion/design/theme/palette` and lists the names of its swatches.

4. The package's import closure, read from the file list TypeScript gives for the package's program and the consumer's, and from every import of the package's source, tests and consumer: no product module.
   The consumer's build graph and the package's import closure also reject `packages/cipher-client` and `packages/envoy-client`, including relative imports.

5. Each portable check over the consumer, and the font hash of its build.

6. The copy search over Dispatch (`bun run copy-search` in `packages/dispatch`) and over the consumer.

7. A static server for the consumer's build, and Chromium in the light and the dark scheme at 360, 900, 1280, 1440 and 1920 px.
   In each scheme and at each width, the page loads the font, drives every control family, and runs the layout instrument.

With `--faults`, it then plants each fault of `consumer/faults.ts` in a scratch copy of the checkout under `TMPDIR`, and requires the check that the fault names to refuse it with that check's diagnostic.
Its last line names each step and each refused fault.

`dispatch-faults.sh` plants each Dispatch fault in a fresh clone of the checkout: a changed visual baseline, five copies in Dispatch's source, a raw colour in a shared control, a `fireEvent` import in a package test, and a removed package export and an incompatible prop at a Dispatch caller.
For each fault it requires a nonzero exit and a diagnostic that names the planted file or symbol.
It also needs `TMPDIR` for its scratch clones.
