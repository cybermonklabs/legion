---
title: Design package
parent: legion
paths: [packages/design]
---
The workspace package `@legion/design`: the shared palette, the light and dark colour roles, the token stylesheet, the Inter font and its licence, the shared controls and their support code, the design checks and the layout instruments.
It imports no product code, and Dispatch's web app (`dispatch-web`) imports it through its public entries.
Each entry of the package's `exports` names a source file, so a Vite build bundles it, a Bun test imports it and Playwright's Node run transforms it.

An app installs its own values with `configureDesign` (`src/config.ts`) before the first render: the two bounds of a press (`actionBounds`) and the search box's maximum length (`searchMaxLength`).
The optional settings are the hover card's predicates (`hoverCard`), the selected-words bar's shortcuts (`selectionKeys`) and the document-fold adapter (`folds`).
`designConfig` throws `DesignNotConfigured` before that call, so a control that reads a value then fails rather than using a default.
An app adds its page scopes to the keymap by extending the interface `KeymapScopes` (`src/shell/keymap.ts`), and one registry (`appKeymap`) holds the bindings of the app and of the package's own controls.
An app gives a surface its own looks through `SurfaceProvider` (`src/components/surface.tsx`): under it, Chip, CopyButton, MultiSelect, Pill, RefusableButton, SearchBox and SplitButton draw with the host's class strings and draw no pointer tooltip.

`css/theme.css` imports `variants.css`, `foot.css`, `tokens.css`, `base.css` and `controls.css`, in that order.
`tokens.css` registers the package's sources with Tailwind (`@source "../src"`), so every app that imports it generates the classes of the package's controls.
`base.css` declares the `"Dispatch Inter"` face and activates it nowhere: an app names the face in a rule for its own scope, as Dispatch's issue page does.

The checks (`src/checks/`) read an app through its `DesignApp` (`src/checks/design-app.ts`): its source roots, stylesheet, asset roots, class modules, built directory, exemptions, minimum counts and approved local definitions.
Dispatch's is `packages/dispatch/web/scripts/design-app.ts`.
The copy search (`src/checks/copy-search.ts`) refuses an app's copy of a shared swatch, token table, font file or control, a re-export of a package entry, and a structural copy of package source under another name.

`consumer/` (`@legion/design-consumer`) is an independent React, Vite and Tailwind app whose application source imports only the public entries and draws every shared control family over synthetic data.
Its tests intentionally share the package's preloads.
CI's `dispatch-ui` job builds it and runs its portable checks, its built-class and font checks and its copy search.
Its driver (`consumer/run-driver.sh`) runs the two builds, the browser proof and the planted faults in a builds Job.
