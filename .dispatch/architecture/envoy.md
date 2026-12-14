---
title: Envoy
parent: legion
depends_on: [contracts, broker-client, claude-envoy-bridge, clock, daemon, daemon-api, dispatch-app, dispatch-delivery, dispatch-lib, dispatch-platform, dispatch-pmdoc, dispatch-store, dispatch-web, envoy-client, envoy-listener, pgmigrate, pi-envoy, pi-legion, pi-shared, release-engineering, weborigin]
paths: [packages/envoy]
---

`internal/mergestate` holds the shared merge-state records, claimed reads and per-session conflict notification identities.
The listener records owed reads and publishes confirmed conflicts; Dispatch reads GitHub and writes the answers.
The dedicated `envoy_merge_state` bucket has no expiry, so CI-record retention cannot erase sent identities.
`natsgrant` and `infra/` grant the bucket's key-value calls with the other listener buckets, and the purge of its stream to listener grants alone.
`scripts/e2e-merge-state.sh` runs the listener, the Dispatch reader and a GitHub stand-in together and reads the event a subscribed session receives.

