# Design package architecture

`@legion/design` is a private workspace package: the design language of Dispatch's web app and the rules that hold the app's source to it.
It holds the layers of the approved design sheet (dispatch://INFRA-8370/artifact/design-sheet-md@v4) that belong to no one page: the tokens, and the design checks.
Its controls, forms and compositions join it in later pull requests; page templates and the compositions only Dispatch draws stay in `packages/dispatch`.

## Parts

- `src/theme.css`: the tokens, as Tailwind v4 theme variables and plain custom properties.
  An app imports it from its own stylesheet (`@import "@legion/design/theme.css"`), after Tailwind.

- `checks/`: the design rules, exported as `@legion/design/checks`.
  `designViolations(files, theme, stylesheet)` scans each script's class candidates with Tailwind's Oxide scanner, compiles them once against the app's stylesheet as the build does, and hands every compiled declaration, every stylesheet declaration and every script node to the rules.
  Each rule is one file of `checks/rules/`, found by reading the directory, so a change that adds a rule touches no other file.
  `themeTokens(theme, ...own)` reads the names a value may name from the theme and the app's stylesheets.

## Inputs a consumer gives

- Its source files, each a path and a text: the package reads no file system of its own for them.
- The path of its stylesheet, which imports Tailwind and this theme; the classes compile against it, and its imports resolve from its directory.
- The text of the theme and of its own stylesheets, for the tokens.

Dispatch gives them through its structure census, `packages/dispatch/web/scripts/census/groups/design.ts` (`bun run census:ui`).

## Invariants

- The package imports no product code: no module of `packages/dispatch`, `packages/proof-editor` or any other app.
  A consumer hands it its sources and its stylesheet.

- A rule reads the build's own answer for a class: Tailwind's compile of it against the consumer's stylesheet, so a class the build would emit is judged as the build emits it.

- A token's definition, a custom property set in `@theme` or on `:root`, is the layer that defines a value, and no rule refuses it there.

## Build and deploy

It is not built or released; Dispatch's build imports its theme and its census imports its checks from the workspace.
Its own suite is `bun run test`, and `bun run typecheck` checks it.

## Where to start

- `checks/design-rules.ts`: the engine.
- `checks/rules/`: one file per rule.

## Component notes

`.dispatch/architecture/design.md` at the repository root.
