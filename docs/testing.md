# Testing

Testing rules that the code under test does not show live in [`docs/testing/`](testing/), and each new rule adds only its own page there.

See [Running tests with Bazel](testing/running-tests-with-bazel.md) for the test command and how to handle failures.

## Independent Legion facts baseline

Regenerate `packages/envoy/internal/dispatch/legionfacts/testdata/main-6fe28d84-pass.json` from commit `6fe28d84`'s production code, never from the implementation being compared with it.
Set `TMPDIR` to scratch outside any checkout and `LEGION_TEST_PG_DSN` to an isolated test database, never the shared sessions database or production.
From the repository root, prepare a copy with the compatible test and fixture support:

```sh
d=$(mktemp -d "$TMPDIR/main-6fe28d84.XXXXXX") && git archive 6fe28d84 | tar -x -C "$d"
git show fa1a7917:packages/envoy/internal/dispatch/legion/legiontest/legiontest.go >"$d/packages/envoy/internal/dispatch/legion/legiontest/legiontest.go"
git show 4a18e3d0:packages/envoy/internal/dispatch/legionfacts/main_pass_oracle_test.go >"$d/packages/envoy/internal/dispatch/legionfacts/main_pass_oracle_test.go"
mkdir -p "$d/packages/envoy/internal/dispatch/legion/metrics/testdata/main-6fe28d84"
cp packages/envoy/internal/dispatch/legion/metrics/testdata/main-6fe28d84/*.sql "$d/packages/envoy/internal/dispatch/legion/metrics/testdata/main-6fe28d84/"
(cd "$d/packages/envoy" && DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" LEGIONFACTS_RECORD_MAIN_PASS=1 GOWORK=off \
  go test -count=1 -run '^(TestAPassWritesMainsFactsAndFilings|TestAPassKeepsMainsOtherStatements)$' ./internal/dispatch/legionfacts/)
```

Set `LEGIONFACTS_RECORD_MAIN_PASS` only in that baseline tree.
The pinned test avoids timeout helpers absent from `6fe28d84` without changing that commit's production files.
The recording is `packages/envoy/internal/dispatch/legionfacts/testdata/main-6fe28d84-pass.json` under `$d`.
Replace only its entries for `legionProjectsQuery`, `processes.Live` and `reposStatement` with their current normalized SQL, keeping occurrence counts and sorted order.
Those three unrelated reads are normalized to the current schema; none of the eight `rewrittenReads` may be substituted.
Record twice and compare the resulting bytes before copying the fixture back to the checkout being tested.

