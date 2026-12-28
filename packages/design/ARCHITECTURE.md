# Design package architecture

`@legion/design` is a private Bun workspace package that provides the theme, React components and design checks used by the Dispatch web app.
It exports TypeScript and CSS source for consumers to build.

## Interfaces

- `@legion/design/theme.css` defines semantic colors for light and dark schemes, popup and modal layers, and shared line height and spacing.
  Its Tailwind source directives tell a consumer's build to scan the package's components for the utilities they use.

- `@legion/design/ui` provides controls such as `Button` and wraps Base UI for interactions such as dialogs and popovers, with shared focus and layering behavior.
  A pending or refused `Button` stays focusable and suppresses activation.

- `@legion/design/forms` renders typed display values such as a person, priority or timestamp.
  Its person, priority and time displays use the shared tooltip control from `@legion/design/ui`.

- `@legion/design/compositions` builds layouts such as `Row` and `CardHeader` from the display values and controls.
  Callers map their records to those values and supply links and action callbacks, keeping routing, data loading and writes in the application.

- `@legion/design/checks` gives build and test code checks for source rules, generated classes, theme tokens and contrast.
  It uses TypeScript to read source, Tailwind's scanner and compiler to resolve utilities, and PostCSS to parse stylesheets.
  The built stylesheet token reader and contrast helpers also have separate entry points at `@legion/design/checks/built-css-tokens` and `@legion/design/checks/contrast`.

## Build and use

The package's dependencies come from outside the workspace, with React and React DOM declared as peers.
[Dispatch](../dispatch/ARCHITECTURE.md) imports the theme into its Tailwind stylesheet and bundles the components it uses with Vite.
From `packages/design`, `bun run consumer` starts the Vite development server for a standalone app that uses the public exports to exercise controls, layouts and themes.
Bazel builds that app for the Chromium and WebKit Playwright suites.
Its `//packages/design:dist` target builds instrumented copies of the app for the Bun checks of emitted styles and assets.

[Design package component note](../../.dispatch/architecture/design.md)
