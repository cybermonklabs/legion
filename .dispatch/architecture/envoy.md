---
title: Envoy
parent: legion
depends_on:
  broker-client: build
  claude-envoy-bridge: runtime
  clock: build
  contracts: build
  daemon: build
  daemon-api: runtime
  design: runtime
  dispatch-app: runtime
  dispatch-broadcast: build
  dispatch-delivery: build
  dispatch-github: build
  dispatch-graph: build
  dispatch-lib: runtime
  dispatch-loadtest: runtime
  dispatch-platform: build
  dispatch-pmdoc: runtime
  dispatch-telemetry: build
  dispatch-web: build
  envoy-ci-evidence: build
  envoy-client: build
  envoy-eventline: build
  envoy-infra: runtime
  envoy-intake: build
  envoy-listener: build
  envoy-read-service: build
  envoy-role-service: build
  pgmigrate: build
  pi-envoy: runtime
  pi-legion: runtime
  proof-editor: runtime
  release-engineering: runtime
  test-fixtures: build
  weborigin: build
paths: [packages/envoy]
---

The secrets broker gives a Tailscale access token for a secret of the type `tailscale-federation`.

- The stored value is `{"client_id": "<client id>"}`, the client id of a Tailscale federated
  identity. It holds no credential.
- `BROKER_TAILSCALE_TOKEN_FILE` names the projected Kubernetes token of the broker's pod. For each
  release the broker reads that file and trades the token at Tailscale once, with no second attempt.
- `BROKER_TAILSCALE_FEDERATION_SECRET` binds the one stored secret of the type to the one client id
  it may name. The broker compares both before it reads the file, so another secret with the same
  client id mints nothing. The two settings are set together. While both are unset, the broker
  refuses each such release.
- The release is the bare access token. A profile whose source is such a secret, with no `proxy`,
  hands it over under the profile's own name.
- A values answer carries two times: `expires_at` is the end of the grant, and `value_expires_at`
  names when each minted value stops working.

A release of Envoy with this type changes no secret and no profile of a deployment, so no production
requester gets another value until the deployment adds such a secret and a profile of it.
