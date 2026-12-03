---
title: Dispatch agents
parent: dispatch-server
depends_on: [dispatch-posts, dispatch-asks, dispatch-identity, dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/sessionanswers
  - packages/envoy/internal/dispatch/agentstream
  - packages/envoy/dispatchwire/agents
  - packages/envoy/dispatchwire/events/agents.go
---
The agents module reads what people wrote to each agent session and streams live session updates.
Its layer in the module order is `L6`.
