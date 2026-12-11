---
title: Dispatch server
parent: envoy
depends_on: [envoy-listener, contracts, dispatch-api, dispatch-architecture, dispatch-auth, dispatch-delivery, dispatch-docs, dispatch-duty, dispatch-embedqueue, dispatch-events, dispatch-legion, dispatch-model, dispatch-outbox, dispatch-pmdoc, dispatch-redeliver, dispatch-refs, dispatch-store, dispatch-text, dispatch-textversions]
---
Each start of `envoy-dispatch`, including a subcommand, sets the Go soft memory limit before it reads settings.
`prepareStartup` calls `setGoMemoryLimit` first (`cmd/dispatch/startup_preflight.go`).
By default, automemlimit reads the container's cgroup memory limit and sets the Go limit to 90% of it.
This makes the collector work harder near the limit instead of allowing garbage to accumulate until the container is killed.
`GOMEMLIMIT` overrides that calculation, `AUTOMEMLIMIT=off` disables it, and Dispatch neither reads nor sets `GOGC`.
The boot log reports the container and Go limits when set from the container, or why that calculation did not set a limit.

`DISPATCH_MEMORY_TRACE` names a file that receives memory samples every 50 ms (`memory_trace.go`).
Samples include Go runtime memory classes, process resident memory and the container's `memory.current`.
With the setting unset, the server samples nothing and writes no trace file.
`packages/envoy/cmd/dispatch/settings_local.go` describes the trace setting for the generated configuration reference.
`packages/envoy/cmd/dispatch/doc.go` documents startup, the sample fields and their interpretation.
