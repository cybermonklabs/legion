# Notes for Dispatch memory and lock-order tests

These notes explain `.github/workflows/ci-job-dispatch-memory.yaml`.

## Two callers with separate units

`dispatch-memory` and `dispatch-lock-order` share one reusable workflow so the lock-order caller does not consume another entry under the 46-workflow limit that `.github/scripts/check-workflow-files.sh` enforces.
Each caller passes its own id as `job` and keeps its `needs: changes`, selection condition and merge-group re-run guard in `ci.yaml`.
The called jobs require the matching `inputs.job`, so neither caller runs or reports the other's work.

The memory caller has two units: `dispatch-memory` runs the Dispatch server's real-process memory tests on Postgres, and `cistore` runs the CI store's real-process memory test with its own NATS child process and no database.
Each requires its own unit in `bazel_units`; the two can run beside each other when both are selected.
The server memory job also keeps the caller-qualified pull-request guard `(inputs.job != 'dispatch-memory' || github.event_name != 'pull_request')`.
That guard matches the measured producer hold in `.github/ci/pull-request-held-back.json` without holding the CI store sibling or the lock-order caller.

A workflow edit requests its configured populations whole before the measured placement policy holds named slow producers and legs on pull requests.
An edit of `ci.yaml` requests every eligible configured population before that placement.
Merge groups request the full required eligible population; native fallbacks run whole.
Each caller's step target declares its own actions and scripts, so Bazel selects it from those inputs rather than a separate workflow-read filter.
Each job ends with `.github/actions/ci-ok-report` under its caller's id, using `ci-ok-changes` from `toJSON(needs.changes)`.
On a merge-group run that the job's own result decides, that action reports a failing `ci-ok` at once.

## The lock-order job records what the concurrent write tests take

`dispatch-lock-order` runs `//.github/scripts:dispatch_lock_order`, a Bazel `step_test` that calls `.github/scripts/dispatch-lock-order.sh`.
The script runs every top-level test of each file its `LOCK_ORDER_TESTS` names, by name and in one Go invocation per package, with `DISPATCH_LOCK_ORDER_RECORD` set.
The advisory-lock registry records the locks each take held (`packages/envoy/internal/dispatch/store/advisorystore/recorder.go`).
The script then runs every test of the registry package with `DISPATCH_LOCK_ORDER_PACKAGES` naming each test binary that must have written a record.
A missing package record fails rather than letting a concurrent-write suite pass without recording its locks.

The order tests reject an unlisted cycle, a cycle through a listed cycle's exempt edge, a listed cycle that no record shows, and an edge against the published `Order`.
The registry package's other tests cover its keys, rows, migrations and timers.
The envoy Go lanes also run this package, but their runs do not provide this job's write-test records: its order tests must read the records produced earlier in this same job.
The concurrent-write tests cover access, API, events, prioritystore and store; the job builds their five test binaries and the registry's own binary rather than running each whole package suite.
It needs no pull-request lane label.

`LOCK_ORDER_TESTS` is the one declaration of the concurrent-write files: a named file that is gone or holds no test fails the step, so no second list can drift.
The `dispatch-lock-order/dispatch-lock-order` configured unit declares both `//.github/scripts:dispatch_lock_order` and `//.github/ci/jobs:dispatch-lock-order_steps`, which holds the actions and scripts read by its workflow steps.
A failed run uploads `lock-order-records`, so a reader can inspect each recorded edge and the writes that produced it.
The job also uploads its Go test events on failure or success.

## Why the database jobs restore go-envoy-test

`dispatch-memory` and `dispatch-lock-order` restore go-envoy-test and save nothing.
The fill builds the test binary of every package of the envoy module, so it holds the modules and objects these jobs' host Go commands need.
The memory job runs Bazel-built test binaries, while the lock-order `step_test` runs host Go over its concurrent-write tests and the registry package.
Each restore precedes every step that can write its paths: Go's extracted module files are read-only, so a later restore cannot overwrite them.
`dispatch-memory-cistore` restores no Go family because its host Go only converts test output with test2json; Bazel builds its test binary.
The cache families and remote-cache policy are described in `.github/ci-notes/ci-caches.md#the-go-families-their-readers-and-their-runners` and `.github/ci-notes/ci-caches.md#the-remote-cache`.
