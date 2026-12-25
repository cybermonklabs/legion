---
title: Dispatch agents
parent: dispatch-server
depends_on: [dispatch-posts, dispatch-asks, dispatch-identity, dispatch-lib, dispatch-platform, dispatch-projects, contracts, envoy-listener, claude-envoy-bridge, pi-shared, pi-envoy]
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
