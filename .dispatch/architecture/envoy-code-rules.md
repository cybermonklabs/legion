---
title: Envoy code rules
parent: envoy
depends_on: {dispatch-api: build, dispatch-docs: build, dispatch-pmdoc: build, dispatch-refs: build, dispatch-graph: build, dispatch-store: build, dispatch-platform: build, dispatch-delivery: build, envoy-listener: build, envoy: build, pgmigrate: build, clock: build}
paths: [packages/envoy/internal/lint, packages/envoy/cmd/code-rules]
---

Dependency pins compose collection effects and storage transfers from each module package's own summary; an external collection call needs an explicit versioned contract, checked configuration and callback effects.
Initialization proofs keep the declared and pre-store values beside every supported initialization store, with one phase-independent union for all pin consumers.
Conditional callback evidence belongs to its consumer's immutable proof view; missing storage, result or callback provenance refuses a pin.
Receiver-store facts share exact source metadata and path prefixes in their private encoding; decoding preserves ordered evidence and its JSON proof identity.
A package's fact carries every module package beneath it, because the fact drivers drop the facts of imported packages.
Each package record in it is encoded on its own, and records with equal bytes share one decoded copy in a process, so no consumer may change a decoded fact.
Both private codecs require complete counted gob values, including explicit structure terminators, before they publish decoded evidence.
Cold package imports validate and then decode the same compressed bytes in separate streaming passes, without retaining an uncompressed copy for validation.
