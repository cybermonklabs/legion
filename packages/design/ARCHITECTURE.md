# Design architecture

`@legion/design` is the private workspace package that holds the look and the controls of Dispatch's web app: its theme, its controls, the way an issue's fields are shown, the larger pieces built from them, and the checks that hold code to them.
Dispatch's web app is the one package that imports it: it imports the theme into its stylesheet, renders the controls, and runs the checks in its own tests.
This package has no `AGENTS.md`.

## Parts

- The theme: the colour roles of the light and dark schemes, as Tailwind v4 theme variables, and the stacking layers of popups, modals and notices.
  A user imports it into its own Tailwind stylesheet, and its `@source` lines make that build emit the classes of the controls; a user of the forms or the compositions adds `@source` lines for them, as the consumer page does.

- The controls: buttons, fields, menus, dialogs, popovers, tooltips and the other React controls, many of them on Base UI.

- The forms: how one value of an issue is shown, such as its kind, a person, its priority and urgency, its status, a time, and a link to an issue or a pull request.

- The compositions: the card header, the row and the empty state, built from the controls and the forms.
  No app but the consumer page renders the forms and the compositions today.

- The checks: functions that read source files and built CSS and return what breaks a rule, such as a palette colour where a theme role belongs, text on a background below its contrast, a class or colour token that a build lacks, and the design rules.
  They are exported so that a user's tests run them over the user's own code.

- The consumer page: a Vite page that renders each control and composition in both schemes, for the browser tests of this package.

## Invariants

- The Biome design plugins in `.github/biome/design/` refuse a native `<button>`, `<dialog>`, `<input>`, `<select>` or `<textarea>` outside the exceptions they name, and point to this package's controls; they also refuse a spacing, corner, layer, type size or colour outside the design's own scale and roles.
  CI runs them only over the files a change adds or edits in Dispatch's web sources and the proof editor's sources, with test files and fixtures left out, so a file that no change has touched since can still break them.

- A colour is meant to name a role of the theme rather than a palette colour or a literal value, so that a scheme changes in its roles.
  Besides the Biome plugins, two tests run this package's raw-colour check: Dispatch's over the `.ts` and `.tsx` files of its web sources, with test files and its `theme/` directory, where Dispatch keeps roles of its own, left out; and this package's over the consumer page's sources.
  No check reads this package's `src/` for a raw colour.

- A popup takes its stacking layer from `src/ui/layers.ts`: a popup opened inside a modal goes above the modal, and any other popup below it.

- A check of built CSS fails, rather than passes, when it cannot read what it checks.
  The design rules refuse a stylesheet that gives the classes no utility, and the checks of a build are proven against builds of the consumer page with a changed text role and a changed font, so a check that cannot see such a change fails its own test.

- It depends on no workspace package, and React and React DOM are peer dependencies, so the controls render with the user's own React.

- A module of this package only defines its exports when it loads: `sideEffects` in `package.json` lists the stylesheets alone, and a bundler drops every other module that a page does not use.
  A module that must act when it loads joins that list.

- The name of a `ToggleIconButton` says what a press does, such as "Pin issue" and "Unpin issue": the button announces no pressed state, so a fixed name would tell a screen reader nothing about it.

- The Envoy image builds Dispatch's web app from a copy of the theme and the controls alone (`packages/envoy/docker/Dockerfile`), so the web app's shipped code imports nothing else from this package.

## Build and run

It is not built or released: a user imports its TypeScript and CSS sources, and the user's bundler builds them.
`bun run typecheck` checks this package, and `bun run test` builds the instrumented consumer pages and runs the unit tests and the checks' tests.
`bun run consumer` serves the consumer page.
Under Bazel, `:bun_test` and `:typecheck` run those, and the `:consumer_browser_shard_*` targets run the Playwright tests of the built consumer page in Chromium and WebKit, in the `browser` class.

## Where to start

- `src/ui/index.ts`: the controls a user may import.

- `src/theme.css`: the colour roles and the layers.

- `checks/index.ts`: the checks a user's tests run.

## Component notes

`.dispatch/architecture/design.md` is this package's note.
