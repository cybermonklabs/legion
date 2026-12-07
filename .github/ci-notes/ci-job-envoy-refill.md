# Notes for the envoy-refill targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from envoy-refill.
A value's own arithmetic stays beside the value.

## What the refill live proof shows

packages/envoy/scripts/e2e-refill.sh, the refill live proof (INFRA-261): on a real listener
and a NATS server of its own, the listener keeps its copy of a bucket while it reads the
bucket again, and refuses its two list routes, with no active-sessions sample, while it cannot
stand behind that copy. The job runs every scenario of the script: reread, interrupt (stop
and restart), recreate-live (both shapes) and refuse.
