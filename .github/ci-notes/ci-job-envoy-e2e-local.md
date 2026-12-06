# Notes for the envoy-e2e-local job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `envoy-e2e-local` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## envoy_e2e_local: And @legion/cipher-client with it: the tsc program of

And @legion/cipher-client with it: the tsc program of envoy-client holds all seven
of its modules, and at runtime, which is what this job's bun scripts do,
transport.ts's own closure holds two of them (delivery.ts's holds none), so the
pattern is needed through transport.ts (ci_job_reads.py's envoy_client_dep).

## envoy_e2e_local: The job reads no Markdown file: the listener, the renderer

The job reads no Markdown file: the listener, the renderer and the contracts
between them are its whole input, so a guide written under one of the directory
patterns of the envoy_e2e_local filter (`'packages/envoy-client/src/**'`, `'packages/cipher-client/**'` and the rest) would start it for nothing.

## What the local end-to-end job runs

packages/envoy/scripts/e2e-local.sh: signed GitHub fixtures and a direct message through a real
listener and NATS, every frame rendered by both inbound renderers (renderInbound and Go's
Deliverer.Text) and checked against the acceptance contract.

