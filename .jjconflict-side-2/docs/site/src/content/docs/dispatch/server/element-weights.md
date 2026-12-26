---
title: Element weights
---
## Element weights

`pmdoc.MaxDocumentElements` caps the weighted count of Markdown elements in one write or one stored document.
Dispatch counts nodes in the parsed Markdown tree and excludes front matter.
The v1 API refuses a write above the cap with `413 CAP_EXCEEDED`; v2 returns `413 REQUEST_TOO_LARGE`.

In [`packages/envoy/internal/dispatch/pmdoc/elements.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/pmdoc/elements.go), `elementWeight` and `impliedBlocks` calculate weights, `nodeWeight` counts escapes, and `weighed` supplies the weights listed in the refusal.
[`TestEveryNodeOfTheSchemaWeighsWhatItMakes`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/pmdoc/elements_test.go) checks that the cheapest Markdown for each Proof node pays for the elements and text it produces.
