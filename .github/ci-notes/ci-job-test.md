# Notes for the test and tooling-checks jobs' steps

The derivations and the history of `.github/workflows/ci-job-test.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## What the tooling-checks job runs

The tooling-checks job runs Oh My Pi's four attempt-order targets, `//packages/pi-envoy:bun_test_orders_pi_<index>`, on a run that changes their inputs.
Why they run here and not in the pi-envoy job, and their measured times, are in .github/ci-notes/ci-job-pi-shared.md#the-attempt-order-targets-in-the-pi-shared-and-tooling-checks-jobs.
