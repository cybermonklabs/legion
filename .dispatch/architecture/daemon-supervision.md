---
title: Process supervision and runtimes
parent: daemon
depends_on: [daemon-identity, contracts]
paths: [packages/daemon/internal/runtime, packages/daemon/internal/supervise, packages/daemon/internal/apihealth, packages/daemon/internal/daemonwait, packages/daemon/internal/wakepace, packages/daemon/internal/stream, packages/daemon/internal/shim, packages/daemon/internal/shimwire]
---

`apihealth` keeps boot-local shared-outage evidence and retained interval history.
`supervise/contactlease.go` authenticates contact again under the current machine lock and accounts for overlap in registration and contact-lease windows.
The machine takes the detector lock, never the reverse.
Generated contract durations supply the bounds; daemon assembly owns the advertised-route network probe.
`Machine.ContactWindows` exposes actual credited windows for evidence readers without changing their armed timers or durable claims.
