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
Route-local capability census tables and held pins live in `//go:build ignore` Go files under `packages/envoy/internal/dispatch/api` (`capability_census*.go`) so editing route pins does not invalidate the compiled analyzer or lower packages.
Each package with runtime-named delete exceptions (`refs`, `legionbench`) keeps its `unreadDeletes` table beside those functions in its own ignored `capability_census_unread_deletes.go` file.
Limits read by every lower-package pass (`Undeleted`, `RequestScoped`, `RequestStrips`, `Packages`, `RouteFacts`) stay compiled into `capabilitycensus`, and the API library pass exports the seven tables `cmd/dispatch` needs as an analysis fact.
