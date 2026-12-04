---
title: Event outbox that publishes events to NATS
parent: dispatch-server
depends_on: {contracts: build, dispatch-docs: runtime, dispatch-duty: build, dispatch-events: build, dispatch-model: build, dispatch-store: build, dispatch-text: build}
paths: [packages/envoy/internal/dispatch/outbox]
---
`outbox` publishes to NATS each event that Dispatch appends. An event goes to its owner's topic and to the sessions that its routes reach, such as its issue's route, its authors and its followers. One process publishes at a time, while it holds the publisher hold that it renews, and the other processes stand by. The events of one owner go to each destination in order, and a failed send is made again after a back-off that doubles. Each destination that an event reached is added to its `published_destinations`, which `GET /api/v1/agents/{session_id}/answers` reads, so that column is a contract.
