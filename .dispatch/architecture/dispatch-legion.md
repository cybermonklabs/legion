---
title: Legion daemon state
parent: dispatch-server
depends_on: {contracts: build, envoy-listener: build, dispatch-issues: build, dispatch-graph: build, dispatch-lib: build, dispatch-platform: build, clock: build, daemon: runtime, daemon-api: runtime, daemon-state: runtime, daemon-supervision: runtime, daemon-workflow: runtime, pi-legion: runtime, daemon-identity: runtime}
paths: [packages/envoy/internal/dispatch/legion, packages/envoy/internal/dispatch/legionfacts, packages/envoy/internal/dispatch/model/legion_model.go, packages/envoy/internal/dispatch/api/apicode/legion_codes.go, packages/envoy/internal/dispatch/api/apicode/legion_conditions.go, packages/envoy/steprecord, packages/envoy/dispatchwire/legion, packages/envoy/dispatchwire/events/legion.go]
---
