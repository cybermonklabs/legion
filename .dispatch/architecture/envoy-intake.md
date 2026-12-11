---
title: Webhook intake receiver
parent: envoy
depends_on: [envoy, envoy-listener, clock, contracts]
paths: [.dispatch/architecture/envoy-intake.md, packages/envoy/cmd/intake-receiver, packages/envoy/internal/intake, packages/envoy/internal/bodybudget, packages/envoy/internal/serviceboot, packages/envoy/docker/intake-receiver.Dockerfile]
---

The public receiver verifies raw GitHub and Slack requests and stores a receipt before it answers.
`delivery` owns the receipt codec; `bodies` owns whole-body puts and two-purge deletes.
`stores` declares the two stores and two provisioned route durables and checks them without topology writes.
`intaketest` runs receiver-only tests; `importtest` guards the executable's dependency boundary.

The receiver imports Envoy's NATS dial and credential packages, shared `listenerwire.Health`, signature verification, metrics and redaction.
Its test support uses Envoy's command, NATS, port, log and wait fixtures.
The clock component supplies wall and test clocks; the bus uses the contracts component's envelope types.
The broker's pure `oauthwire` contract is linked through NATS credential acquisition, but no broker implementation, CI store, Dispatch package or GitHub client is linked.

The image contains only `envoy-intake-receiver` and its runtime and license files.
It exposes webhook ingress and a separate metrics/health port, with no administrative API.
