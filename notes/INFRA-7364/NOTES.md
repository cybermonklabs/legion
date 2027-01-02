# Notes of INFRA-7364, implementer-8

This branch is not meant to merge. It keeps what a new pod needs.

## Not done yet

- `packages/daemon/cmd/legion/tree_waits.go:203` can also send `&versions=latest`, as the other callers of that route do since #19402.
- `plugins/pi-dispatch` has no changelog entry for #19402.
- The lower bound `after` of `migrateAbove`, `applyAbove` and `applyAboveWith` has no caller that needs it.

## How a Go case's time is counted

The case clock leaves out the wait for a parallel slot only while no subtest of the case runs.
A subtest that calls `t.Run` for a group of parallel subtests waits in that call, so it runs, and the wait of the group counts.
Put the parallel subtests directly below the test, and compare their results in a cleanup.

## Which shard runs a store test

`bash store-shard.sh <clone> <test> <commit>` prints it. Checked against shard 15 of a larger run at `d370d998`.
Exact run: `gh workflow run test-target.yaml --ref main -f tested_sha=<commit> -f labels=<targets> -f evidence=go-cases -f request_id=<name>`.

In `docs`, leave out the files built only for `corpus`, `!race` or `!testhooks` too, and count 56 shards.

## Branches

- `legion/INFRA-7364.role-rights-test`: #22585, the rights test of the roles and the split of the load test.
- #22442 is merged. Its branch was `legion/INFRA-7364.load-tests`.
- Scratch, for measurements or broken on purpose, none meant to merge: `legion/INFRA-7364.load-tests-timing`, `legion/INFRA-7364.load-tests-broken-fold`, `legion/INFRA-7364.load-tests-broken-lock`, `legion/INFRA-7364.role-rights-broken`, `legion/INFRA-7364.load-tests-split`, `legion/INFRA-7364.load-tests-broken-split`.

## Times to compare later larger runs with

- Load test, seven runs without #22442: 40.0 to 65.9 s, middle 44.1 s. One run with it: 43.8 s.
- Live-read test, the same runs: 33.5 to 55.7 s, middle 43.0 s. One run with #22442: 46.8 s.
