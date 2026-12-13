---
title: Design package
parent: legion
paths: [packages/design]
---

`@legion/design` owns the single design language and Base UI component foundation shared by Dispatch, its document editor (`packages/proof-editor` via zero-React `@legion/design/dom` factories) and its independent consumer (`packages/design/consumer/`).
It defines the sixteen sheet colour roles, four typography styles (`type-title`, `type-body`, `type-prose`, `type-meta`), spacing scale (`0, 1, 2, 3, 4, 6, 8`), three corner radii (`rounded-control`, `rounded-card`, `rounded-full`), four z-layers (`z-popup`, `z-modal`, `z-popup-modal`, `z-notice`), the Inter typeface, the seven forms plus `Time` and `Attribution`, `CardHeader` (seven fixed places) and `Row`/`RowGrid`, and the `ui-census` / `copy-search` checks.
Its source-ordered row fragments share one layout owner, and the portable UI census enforces direct foundation action controls, including the single control beneath a public foundation Tooltip.
Action-space reservations keep completed controls from reallocating their room to neighboring header fields, and reset at a new container width.
