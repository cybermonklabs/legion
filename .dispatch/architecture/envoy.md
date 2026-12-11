---
title: Envoy
parent: legion
depends_on: [contracts, envoy-client, claude-envoy-bridge, daemon-api, dispatch-app, dispatch-web, pi-envoy, pi-legion]
paths: [packages/envoy]
---

## Test service helpers

`internal/testnats` starts embedded NATS servers, with stores under `TEST_TMPDIR` when set, and retains its image routes.
`testnatsinprocess` exposes these starts to the daemon, including `StartUnbound` for servers whose caller owns shutdown.
The daemon's `InProcessURL` and `InProcessJetStream` use a separate pool, with the existing reset and connection leak check.
Its existing job-URL and container entries remain unchanged.

Cipher's `storetest` resolves pinned PostgreSQL binaries from runfiles only when `BROKER_TEST_POSTGRES` is configured.
Without it, its own-server helper keeps the host lookup.
`internal/tests3` accepts a target-owned SeaweedFS endpoint or a pinned `TESTS3_WEED` in runfiles.
Without either opt-in, it keeps its container route.
The Postgres helpers still read their existing database URL variables.
`testservicetiming` appends process preparation and readiness records to `services-start.jsonl` when `TEST_UNDECLARED_OUTPUTS_DIR` is set.
