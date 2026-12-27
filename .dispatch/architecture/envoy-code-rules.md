---
title: Envoy code rules
parent: envoy
depends_on: {dispatch-api: build, dispatch-docs: build, dispatch-pmdoc: build, dispatch-refs: build, dispatch-graph: build, dispatch-store: build, dispatch-platform: build, dispatch-delivery: build, envoy-listener: build, envoy: build, pgmigrate: build, clock: build}
paths: [packages/envoy/internal/lint, packages/envoy/cmd/code-rules]
---

A package's fact carries every module package beneath it, because the fact drivers drop the facts of imported packages.
Each closure entry carries one package's ordinary gob bytes, forwarded unchanged so an importer decodes each package path once rather than retaining a decoded closure for each direct import.
Recorded call arguments share structurally identical subtrees only within that call.
Consumers resolve references lazily and count each logical occurrence against the original traversal limits.
SQL dependency pins retain known statement sources; an opaque value is a named leaf whose read-only construction a `BuiltReads` reason must justify.
Collection storage, aliases, receivers and initializer effects are outside that proof.
Tables without leaf lists do not report opaque values.
The census's tables are Go files that no build compiles, each in the package whose functions it names, because a change to the compiled analyzer rebuilds every Go package.
A limit that every package's pass checks is compiled in, because a lower package sees neither package `api`'s files nor its facts.
