---
title: Dispatch agents
parent: dispatch-server
depends_on: {dispatch-posts: build, dispatch-asks: build, dispatch-identity: build, dispatch-lib: build, dispatch-platform: build, dispatch-projects: build, contracts: build, envoy-listener: build, claude-envoy-bridge: runtime, pi-shared: runtime, pi-envoy: runtime}
paths:
  - packages/envoy/internal/dispatch/sessionanswers
  - packages/envoy/internal/dispatch/agentstream
  - packages/envoy/internal/dispatch/podview
  - packages/envoy/internal/dispatch/model/agents_model.go
  - packages/envoy/internal/dispatch/api/apicode/agents_codes.go
  - packages/envoy/internal/dispatch/api/apicode/agents_conditions.go
  - packages/envoy/dispatchwire/agents
  - packages/envoy/dispatchwire/events/agents.go
---
