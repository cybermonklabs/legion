# Notes for the envoy-e2e-local targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from envoy-e2e-local.
A value's own arithmetic stays beside the value.

## What the local end-to-end job runs

packages/envoy/scripts/e2e-local.sh: signed GitHub fixtures and a direct message through a real
listener and NATS, every frame rendered by both inbound renderers (renderInbound and Go's
Deliverer.Text) and checked against the acceptance contract.
