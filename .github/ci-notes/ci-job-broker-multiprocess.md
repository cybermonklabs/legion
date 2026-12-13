# Notes for the broker-multiprocess job's steps

Derivations of `.github/workflows/ci-job-broker-multiprocess.yaml`.

## The lock and schema runtime proofs

The lock/schema compatibility rows use one `BASELINE_SHA`, selected by
`.github/scripts/edited-migrations-base.sh`, with `migration-base` passed from `ci.yaml`.
A dispatch on main must name that input: the `changes` job's scope step refuses one without it,
and the selection itself fails with exit 2.
`releases_multiprocess_test.go` reads the selected commit through `internal/testbaseline.Commit`,
exports it with `git archive`, and builds its broker once per test process with `GOWORK=off`.
Head uses the supplied broker; only cross-release lock cases build the two storetest bootstraps.
Its binaries and source live until `cmdtest.Main` ends, not until the first caller's test ends.
The class table drives real HTTP/boot flows in both releases; storetest-template runs
each release's actual bootstrap in a test executable on `postgres` under a fresh login, and
onepassword-budget runs each release's own `onepassword.NewBudget` spend over its real store in a test executable.
The maintenance rows run two actual `migrate` commands and keep a real concurrent build
active for more than 300 seconds while the previous serving broker boots and serves authenticated
requests within its unchanged startup bound. That broker is the one production runs during the
roll, extracted from the pinned image by `audit-check.sh build`, not the merge-base build.
It starts once the builder's progress row shows the scan phase, and a monitor samples the
build's locks every 20 ms from the builder's start until the concurrent statement ends, at its
version record or by an error, a deadlock or the end of the builder's backend.
The serving-boot and failed-build controls run real-PostgreSQL store tests and short real
boots and builds, not the long race.
These are CI-only runtime proofs, not results of the short local database tests.
The merge-base identity proves lock/schema compatibility; it does not replace the audit
harness's separately pinned previous-serving image.

Before the tagged run, this job checks the shared parser and calls `audit-check.sh build`
once for the head broker, client, driver and each literal maintenance and advisory-registry control.
The normal tagged discovery still chooses the tests.
`maintenance`, `locks` and `schema` use the same event/property/control runner and retain
each mutant's own source and binary identity through `AUDIT_SOURCE_ROOT`.
The result-writer target observes uncertain-unlock backend disposal before the command's
deferred `Store.Close`; the relay suppresses rows without closing its transport.
The same result writer holds two-command runner A after its acknowledged unlock, so the row reads
A's builder backend still alive without the runner class before its connection closes.
An always-run upload keeps safe evidence, and explicit named terminal-event checks refuse
a missing or skipped runtime entry point: `.github/scripts/require-go-test-pass.sh` reads only the events of the results the leg executed in this run.
The job's bound and its catalog entry's `deadline_minutes` are 60 minutes, and the entry's `--test_timeout` is 2700 seconds (45 minutes).
The entry's `--test_env` flags hand the tagged tests `BASELINE_SHA` and the `AUDIT_*` inputs that the earlier steps wrote.
The head judges every property of its mode; each control runs only its declared must-fail and must-pass properties.
Controls unrelated to the old-boot properties do not repeat the more-than-300-second concurrent-build scenario.
The head broker, client, control brokers, copied maintenance brokers, archived baseline broker,
storetest bootstraps and copied-source test targets use `-trimpath`.
With matching Go toolchain, flags and environment, those builds reuse unchanged packages across source paths.
The audit driver keeps ordinary `go test -c -tags multiprocess` flags, without `-trimpath`.
The build step sets `CGO_ENABLED=0`; the tagged test step keeps the runner's default.
Those environments can differ, so cache reuse between the two steps is not guaranteed.
