---
title: Envoy webhook intake
parent: envoy
depends_on: [envoy, clock, contracts, dispatch-checks, dispatch-redeliver, envoy-listener]
paths:
  - .dispatch/architecture/envoy-intake.md
  - packages/envoy/cmd/intake-hooks
  - packages/envoy/cmd/intake-processor
  - packages/envoy/cmd/intake-receiver
  - packages/envoy/docker/intake-processor.Dockerfile
  - packages/envoy/docker/intake-receiver.Dockerfile
  - packages/envoy/internal/bodybudget
  - packages/envoy/internal/serviceboot
  - packages/envoy/internal/intake
  - packages/envoy/internal/intake/admin
  - packages/envoy/internal/intake/admission
  - packages/envoy/internal/intake/cilane
  - packages/envoy/internal/intake/github
  - packages/envoy/internal/intake/handover
  - packages/envoy/internal/intake/held
  - packages/envoy/internal/intake/hooks
  - packages/envoy/internal/intake/lease
  - packages/envoy/internal/intake/pending
  - packages/envoy/internal/intake/processor
  - packages/envoy/internal/intake/proctest
  - packages/envoy/internal/intake/reads
  - packages/envoy/internal/intake/reconcile
  - packages/envoy/internal/intake/selective
  - packages/envoy/internal/intake/sweep
  - packages/envoy/modelreplay/intakeprocessor
  - tests/models/intake-processor
---

The public receiver verifies raw GitHub and Slack requests and stores a receipt before it answers.
`delivery` owns the validated receipt identity, route-aware token grammar and receipt codec; `bodies` owns whole-body puts and two-purge deletes.
Supplied sender IDs retain their hex tokens; Slack objects without a supplied ID keep an empty ID and use a fixed-width body-digest token.
Signed Slack non-objects and malformed JSON are refused with 400 before storage.
`stores` declares the intake stores and provisioned durables and checks them without topology writes.
`intaketest` runs receiver-only tests; `importtest` guards the executable's dependency boundary.

The receiver imports Envoy's NATS dial and credential packages, shared `listenerwire.Health`, signature verification, metrics and redaction.
Its test support uses Envoy's command, NATS, port, log and wait fixtures.
The clock component supplies wall and test clocks; the bus uses the contracts component's envelope types.
The broker's pure `oauthwire` contract is linked through NATS credential acquisition, but no broker implementation, CI store, Dispatch package or GitHub client is linked into the receiver.

The receiver image contains only `envoy-intake-receiver` and its runtime and license files.
It exposes webhook ingress and a separate metrics/health port, with no administrative API.

The private processor consumes the stored receipts, publishes compact CI observations, and reconciles held and pending work.
Its handover and coverage paths coordinate with Dispatch's CI loops and redelivery sweep.
