# Design package architecture

`@legion/design` is the design that Dispatch's web app (`packages/dispatch`) and the independent consumer app (`consumer/`) import: the theme, the Inter font, the shared controls and the design checks each app runs over its own source and build.
`AGENTS.md` says how to work in it, and `README.md` gives each public entry and each command.

## Modules

- `src/theme/`: the palette's swatches (`palette.ts`), the light and dark colour roles (`THEME_COLORS`), the class recipes and the contrast registry (`classes.ts`, `shell-classes.ts`), the colour conversions (`contrast.ts`) and the reader of a token's value (`color-tokens.ts`).

- `css/`: the shared stylesheet.
  `theme.css` imports `variants.css`, `foot.css`, `tokens.css`, `base.css`, `controls.css` and `compositions.css` in that order; `tokens.css` declares the sixteen sheet colour roles, four type styles, spacing steps, corners, z-layers and their dark values, and registers `src/` as a Tailwind source.

- `fonts/inter/`: the Inter subset (`InterVariable-subset.woff2`), which `css/base.css` declares as the face `"Dispatch Inter"` and activates on `:root`, with its licence and `subset.sh`, which cuts it and holds its SHA-256.
  `src/fonts/subset-script.ts` reads that script.

- `src/components/`: the Base UI 1.9.0 controls, the seven forms plus `Time` and `Attribution`, `CardHeader` (seven fixed places) and `Row`/`RowGrid`, and their product-neutral support: `focus-place`, `held-press`, `overlay-layer`, `dialog-stack`, `panel-geometry`, `panel-nesting` and the tooltip switch (`surface.tsx`).
  `Row.tsx` also owns the bounded source-ordered row fragments: one grid allocates disjoint status/action subtracks while each fragment remains a real child in native reading order.
  Typed action fragments reuse `CardHeader.tsx`'s action renderer and `CopyButton`; a compound actions fragment holds only direct foundation controls.
  `checks/compound-actions.ts` enforces entry-specific import provenance and native-trigger capability in the UI census, including the single control beneath an optional public foundation `Tooltip`.
  `action-reservation.ts` shares width-reset geometry reservations: `CardHeader` retains its measured action inline/block size and `RowActions` retains its wrapped block size when a write removes controls.
  `src/dom/` provides zero-React DOM control factories (`createButton`, `createCheckbox`, `createField`, `createMenuList`, `createMenuItem`, `createDialogFrame`, `createModalDialog`) sharing the same recipes for editor and non-React hosts.
  `src/shell/` holds the keyboard registry, roving focus, the viewport anchor and the reader's place; `src/hooks/` holds `useMediaQuery`, `useCloseOnNavigation`, `useFootInset`, `useCopyFeedback`, `useFocusHandOff` and `inputMethodKey`; `src/lib/clipboard.ts` holds the clipboard write.

- `src/layout/`: the layout instrument; `measure.ts` measures a page, and `check.ts` loads the pinned faces of `layout-fonts/` and judges each reading.

- `src/config.ts`: the host configuration that the controls read (`configureDesign`, `designConfig`).

- `src/checks/`: the portable design checks and the readers they use, including the UI census (`ui-census.ts` and `ui-rules.ts`), `copy-search.ts`, `one-definition.ts`, `font-hash.ts` and `manifest-reader.ts`.
  Each check that reads an app's source, stylesheet or build takes the app's `DesignApp` (`checks/design-app.ts`); the font hash takes a font file or a built directory.

- `src/testing/`: the test helpers that the package's tests and an app's tests share, served as the entries under `@legion/design/testing/`, with the act rule of a test preload (`act-rule.ts`).
  The package's own tests and their preloads are in `tests/`, beside a source-only `src/`.

- `consumer/`: an independent Vite app whose application source (`consumer/src/`) imports only the public entries, with its own `DesignApp` (`design-app.ts`) and tests.
  Its driver (`driver.ts`, started by `run-driver.sh`) builds Dispatch and the consumer, refuses a product module in the consumer's build or in the package's import closure, runs each check, and drives every control family in Chromium; `--faults` plants each fault of `faults.ts` and requires its check to refuse it.
  The row fixture exercises both the default arrangement and interleaved fragments, native keyboard traversal, clipboard values, conditional actions, retained content and actual fragment/control geometry.
  Its compound-control rows also exercise searchable version selection, a transparent Tooltip's content lifetime, review-dialog return focus and the tooltip-free facts path.

## Interfaces

- The public entries are the keys of `exports` in `package.json`: one for each public module, none a pattern, each naming its `.ts`, `.tsx` or `.css` source, since the package has no build step.
  An app imports nothing of the package outside them; Dispatch's `copy-search` and `check:font-hash` scripts run a check's own file under `src/checks/`.

- Host configuration: an app calls `configureDesign` (`@legion/design/config`) once in each browser realm before its first render, and once in each test preload, with its deadlines, its search length and its optional adapters.
  The package has no default: before the call, `designConfig()` throws `DesignNotConfigured`.

- Keymap scopes: the package declares the scopes `global` and `dialog` in the interface `KeymapScopes` (`@legion/design/shell/keymap`), and an app adds its own with a module declaration.
  The app and the controls share one registry, `appKeymap`.

- Tooltip switch: `TooltipsProvider` (`@legion/design/components/surface`) sets whether controls below it may show pointer tooltips through `useTooltips()`, independently of their sheet palette.

- Virtual-option tooltip composition: `VirtualOptionTooltips` (`components/Tooltip.tsx`) shares one Base UI keyboard popup between actual live `Tooltip` callers inside an option reached only through `aria-activedescendant`.
  It validates the focused input/editor and the actual current option rather than borrowing an ancestor's focus.
  The active option owns the composed description link; the input/editor's descriptions remain unchanged.
  Registered caller content supplies the popup facts, with stable caller and mounted-trigger provenance.
  Individual pointer targets keep their own facts, while opening one excludes the shared keyboard popup and sibling pointer popups.
  The boundary adds no DOM wrapper or keyboard engine and does not change ordinary tooltip arbitration or tooltip-free surfaces.

- Source-ordered rows: `RowGrid composition="fragments"` adds no separate layout owner or keyboard engine; its track allocation remains in `css/compositions.css`.

- CSS and font: an app imports `@legion/design/css/theme.css` after Tailwind, or the six files one at a time, as Dispatch does.
  `css/base.css` activates `"Dispatch Inter"` on `:root` for every consuming app.

## Dependency rules

- The package imports no product code: no `@legion/contracts`, `@legion/proof-editor`, `@legion/dispatch-e2e`, `@legion/cipher-client` or `@legion/envoy-client`, no relative path into Dispatch, Envoy or Cipher code, and no editor stack.
  The override for `packages/design/**` in `biome.json` refuses each such import, and the consumer driver checks the package's import closure.

- `react`, `react-dom`, `react-router-dom`, `@tanstack/react-table` and `@tanstack/react-virtual` are peer dependencies, which the app supplies.
  The driver requires one root each for `react`, `react-dom` and `react/jsx-runtime` in each build.

- No check names an app: each app supplies the checks' inputs in a `DesignApp` module of its own, with absolute paths resolved from that module.
  It gives its source, test and asset roots, its stylesheet, its class modules, whose `*_TINTS` exports are its tints, and their function branches, its build directory, its exemptions, its local definitions and its minimums.
  Dispatch's is `packages/dispatch/web/scripts/design-app.ts`, and the consumer's is `consumer/design-app.ts`.

- An app's product-specific palette, recipes and tints stay in that app: Dispatch keeps its own swatches, class modules and `@theme` tokens (`packages/dispatch/web/src/theme/`, `packages/dispatch/web/src/styles.css`), which its `DesignApp` names.

- An app imports a shared definition and never copies it: `checks/copy-search` refuses a copy of a shared swatch, a token table, the font's bytes or an exported definition of the package, and a re-export of a package entry, and `checks/one-definition` refuses a page's own copy of a shared control.

## Component notes

- `.dispatch/architecture/design.md` at the repository root: the design package.

- `.dispatch/architecture/dispatch-web.md`: the web app, which depends on it.
