# Independent Legion facts baselines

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

## Independent Legion facts base baseline

Regenerate `packages/envoy/internal/dispatch/legionfacts/testdata/fa1a7917-pass.json` from commit `fa1a7917626a5fdea86a48cc8f87701ec4958b0d`'s production code, never from the implementation being compared with it.
Set `TMPDIR` to scratch outside any checkout and `LEGION_TEST_PG_DSN` to an isolated test database, never the shared sessions database or production.
From the repository root, prepare a copy with the pinned comparison test:

```sh
d=$(mktemp -d "$TMPDIR/base-fa1a7917.XXXXXX") && git archive fa1a7917626a5fdea86a48cc8f87701ec4958b0d | tar -x -C "$d"
git show 4a18e3d02b705f934f2d62f1c15aa15b791ba19c:packages/envoy/internal/dispatch/legionfacts/base_pass_oracle_test.go >"$d/packages/envoy/internal/dispatch/legionfacts/base_pass_oracle_test.go"
(cd "$d/packages/envoy" && DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" LEGIONFACTS_RECORD_BASE_PASS=1 GOWORK=off \
  go test -count=1 -run '^TestAPassWritesTheBasesFactsAndFilings$' -v ./internal/dispatch/legionfacts/)
```

Only that test file is added to the baseline; its existing test helpers provide the fixture, consumer, table reads, comparison and JSON encoding.
Set `LEGIONFACTS_RECORD_BASE_PASS` only in that baseline tree.
The recording is `packages/envoy/internal/dispatch/legionfacts/testdata/fa1a7917-pass.json` under `$d`.
Record twice and compare the resulting bytes before copying the fixture back to the checkout being tested.
Do not remove, round or normalize a column: every stored timestamp comes from the fixed history or the consumer's clock.
