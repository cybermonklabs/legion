---
title: Dispatch web
parent: legion
depends_on: [dispatch-server, contracts, design]
paths: [packages/dispatch]
---

Dispatch's web app renders every page through `@legion/design`'s single palette, Inter typeface, Base UI controls, seven forms, `CardHeader` and `Row`/`RowGrid` compositions.
`packages/dispatch/web/scripts/census-ui.ts` enforces zero hand-written controls, covered raw/off-scale values, free-element props and unmigrated headers across Dispatch and `packages/proof-editor/src`, and `packages/dispatch/scripts/build-checks.sh` enforces per-route byte budgets via `bun run check:bundle-budget`.
