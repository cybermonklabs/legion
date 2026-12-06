# Notes for the envoy-refill job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `envoy-refill` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## What the refill live proof shows

packages/envoy/scripts/e2e-refill.sh, the refill live proof (INFRA-261): on a real listener
and a NATS server of its own, the listener keeps its copy of a bucket while it reads the
bucket again, and refuses its two list routes, with no active-sessions sample, while it cannot
stand behind that copy. The job runs every scenario of the script: reread, interrupt (stop
and restart), recreate-live (both shapes) and refuse.

