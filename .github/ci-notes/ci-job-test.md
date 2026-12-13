# Notes for the test and tooling-checks jobs' steps

The derivations and the history of `.github/workflows/ci-job-test.yaml` and of the checks its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## What the tooling-checks job runs

The tooling-checks job runs Oh My Pi's four attempt-order targets, `//packages/pi-envoy:bun_test_orders_pi_<index>`, on a run that changes their inputs; what they run is in .github/ci-notes/ci-job-pi-shared.md#the-attempt-order-targets-in-the-pi-shared-and-tooling-checks-jobs.
Beside the pi-envoy job's own tests they took that job to 761 s of its 15 minutes at 193bf73e, past 80% of its limit, and the pi-shared job, which runs the other order targets, keeps the rest of its room for its jj-attribution guard.
In CI run 48983710125 at 52a85448 the four took 170.1, 162.7, 159.8 and 166.9 s, 659.5 CPU-s, beside the job's builds, lints and typechecks, and the job took 253 s of its 30 minutes.
