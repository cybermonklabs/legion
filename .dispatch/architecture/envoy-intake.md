---
title: Envoy webhook intake
parent: envoy
depends_on: [envoy, clock, contracts, dispatch-checks, dispatch-redeliver, envoy-listener, envoy-ci-evidence]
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
