# Testing Dispatch across builds

From the repository root, run the comparison against the pinned previous release:

```sh
bazel test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
```

To compare against a different release, pass `--repo_env=TWO_BUILDS_PREVIOUS=<full-commit-id>` to Bazel; the commit must be on `main` and no older than the rollback floor, `legion-envoy-v56.2.3`.
Without that override, and with `TWO_BUILDS_PREVIOUS` unset in the shell, Bazel reads `PREVIOUS_RELEASE_COMMIT` from `packages/envoy/scripts/dispatch-build-pins.txt`.
Bazel does not check the rollback floor: it refuses a commit as too old only below `FLOOR_COMMIT` in that file.
This test covers no guide that sends an operator to a release below the floor, as for a late upgrade or an old backup.
For such a guide, compare what the two releases do at their start, such as raising event ids after a restore, and then follow the guide with the real old build.

Use `//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test` to run both sides from this tree.
Except for the next-release and planted-migration builds, this tree's servers in both targets build under the tag set of their inner test, so that each package they share compiles once.
CI runs only `small` tests, so it runs neither comparison.
On a pull request whose change reaches `//packages/envoy/cmd/dispatch:dispatch_previous_schema_test`, it runs that test, which starts the previous release on this tree's schema.
If that release does not start, the failure names no route: read the release's log in it.
CI's browser targets `//packages/dispatch:e2e_cross_build_previous*` migrate the database to this tree's schema while the previous release serves, but never open its priorities, search or broadcasts.
See [Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) for what two builds serving together must accept.

A passing two-build run covers the attempts and messages it observes, not every future poll of a process left running.
For resident-memory and multi-process evidence, run the separate tagged suites:

```sh
bazel test //packages/envoy/cmd/dispatch:dispatch_memory_test
bazel test //packages/envoy/cmd/dispatch:dispatch_multiprocess_test
```

`dispatch_memory_test` skips the tests that have targets of their own in [`BUILD.bazel`](BUILD.bazel).

## Search upkeep

The tests in `twobuild_upkeep_test.go`, `twobuild_upkeep_switch_test.go` and `twobuild_upkeep_removal_test.go` have the build tag `upkeepbuild` and a target each, so neither comparison above runs them.
The expansion and contraction cases need the schema that one particular commit leaves, so `MODULE.bazel` fixes their builds.
The removal cases instead use `ROLLBACK_FLOOR_COMMIT` from `packages/envoy/scripts/dispatch-build-pins.txt`, whose build must already hold the removal fence.
`TWO_BUILDS_PREVIOUS` changes none of these inputs.
The cold-start tests use only this tree's server and seed command.
The targets are `small`, so CI can run them on a pull request whose change reaches them.
From the repository root, run them all:

```sh
bazel test $(bazel query 'filter(":dispatch_upkeep_", tests(//packages/envoy/cmd/dispatch:all))')
```

To run them without Bazel, build the commit that `upkeepReleaseBeforeCommit` in `twobuild_upkeep_test.go` names into `$TMPDIR/upkeep-release-before`, the one that `upkeepExpandedCommit` names into `$TMPDIR/upkeep-expanded`, and the rollback floor into `$TMPDIR/upkeep-rollback-floor`.
Use [`build-dispatch-build.sh --commit`](../../scripts/README.md#build-dispatch-buildsh) from a checkout whose history holds the commit.
Then, from the repository root, with `DISPATCH_TEST_DATABASE_URL` set to a test Postgres server, run:

```sh
tests=$(go run ./tools/tagged-tests --tag upkeepbuild packages/envoy/cmd/dispatch) &&
DISPATCH_UPKEEP_RELEASE_BEFORE_BUILD="$TMPDIR/upkeep-release-before" \
DISPATCH_UPKEEP_EXPANDED_BUILD="$TMPDIR/upkeep-expanded" \
DISPATCH_ROLLBACK_FLOOR_BUILD="$TMPDIR/upkeep-rollback-floor" \
  go test -tags testhooks,twobuild,upkeepbuild -count=1 -parallel=1 -timeout 30m -v -run "$tests" ./packages/envoy/cmd/dispatch
```

Give all three tags: the tests use helpers under `twobuild`, and without `upkeepbuild` the command passes with none of these tests run.
A test that needs an earlier build fails, and does not skip, when its variable is unset or names a build of another commit.

## Forward repair

The forward-repair rows also accept image directories through optional `DISPATCH_SERVED_BUILD`, `DISPATCH_FAILED_BUILD`, `DISPATCH_REPAIR_BUILD` and `DISPATCH_BROKER_BUILD` (R/F/N/B); `TestForwardRepairDeniesDispatchPublishWithListenerGrant` reads the last alone.
Unset, R uses `DISPATCH_PREVIOUS_BUILD`, and F, N and B are built from this checkout; with neither of R's two set, the transition test skips.
A run that sets `DISPATCH_FORWARD_REPAIR_EVIDENCE` needs all four.
From `packages/envoy`, extract each immutable image without running it, with crane (and jq) or Docker:

```sh
bash scripts/extract-envoy-image.sh --image '<registry>/<image>@sha256:<64-hex-digest>' --out "$TMPDIR/dispatch-served"
```

Repeat for F/N/B with their image digests and output directories.
Roles with the same digest may share one extracted directory.
Then, from `packages/envoy`, with `DISPATCH_TEST_DATABASE_URL` set to a test Postgres server, run:

```sh
DISPATCH_SERVED_BUILD="$TMPDIR/dispatch-served" DISPATCH_FAILED_BUILD="$TMPDIR/dispatch-failed" \
DISPATCH_REPAIR_BUILD="$TMPDIR/dispatch-repair" DISPATCH_BROKER_BUILD="$TMPDIR/dispatch-broker" \
DISPATCH_FORWARD_REPAIR_EVIDENCE="$TMPDIR/forward-repair.json" \
  go test -tags twobuild,testhooks -count=1 -timeout 30m -run '^TestForwardRepair' ./cmd/dispatch
```

### Restoring legacy approvals

`TestTheRestoreCarriesOrSupersedesTheApprovalOfBothDocuments` runs under `basebuild`.
Build each historical binary from its own public source archive and stamp it with its full commit.
Use Bash from `packages/envoy`, with `TMPDIR` outside the checkout:

```bash
(
  set -e
  set -o pipefail
  export BASELINE_SHA=db3dc1a40c24cf7cae401d611683e515de2ca8ad
  export RESTORE_PRODUCER_SHA=e0bf5265e3e2287d5370c810804873390272ed94
  HEAD_SHA=$(git rev-parse HEAD)
  export HEAD_SHA
  export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?run-owned test Postgres server}"
  export EVIDENCE_DIR="${TMPDIR:?}/restore-evidence"
  source=$(mktemp -d "$TMPDIR/restore-source.XXXXXX")
  trap 'rm -rf -- "$source"' EXIT
  for role in baseline restore-producer; do
    if [ "$role" = baseline ]; then
      sha=$BASELINE_SHA; binary=base-dispatch
    else
      sha=$RESTORE_PRODUCER_SHA; binary=restore-producer-dispatch
    fi
    mkdir "$source/$role"
    git -C ../.. archive --format=tar "$sha" > "$source/$role.tar"
    tar -xf "$source/$role.tar" -C "$source/$role"
    (cd "$source/$role/packages/envoy" && GOWORK="$source/$role/go.work" GOTOOLCHAIN=auto \
      go build -tags testhooks -ldflags "-X main.buildCommit=$sha" -o "$TMPDIR/$binary" ./cmd/dispatch)
  done
  name=TestTheRestoreCarriesOrSupersedesTheApprovalOfBothDocuments
  mkdir -p "$EVIDENCE_DIR"
  log="$EVIDENCE_DIR/native.log"
  go test -tags basebuild,testhooks -timeout 30m ./cmd/dispatch -run "^${name}$" -count=1 -v 2>&1 | tee "$log" &&
    grep -q "^--- PASS: ${name} " "$log" &&
    ! grep -q -- '--- SKIP' "$log"
)
```

Build failures stop the subshell without closing the interactive parent shell.
The subshell removes only its own temporary source directory, including both archives, on success or failure.
It retains the binaries, log and evidence.
All three pass conditions must hold:

- `go test` exits 0, with `pipefail` preserving failures through `tee`.

- The log contains the exact test's own `--- PASS:` line.

- The log contains no `--- SKIP` line.

### Standalone version readers

Run `TestStandaloneVersionReadersRefuseStoredFiles` with the `basebuild` tag:
It needs a clean committed checkout, the root Bun dependencies, Go, Bun, Python 3, Bash, Git, curl and jq.
Set `DISPATCH_TEST_DATABASE_URL`, or `LEGION_TEST_PG_DSN` as its fallback, to a disposable test Postgres server with the server settings that [Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md) names.

```sh
cd packages/envoy
go test -tags basebuild,testhooks -timeout 45m ./cmd/dispatch -run '^TestStandaloneVersionReadersRefuseStoredFiles$' -count=1 -v
```
