# Testing Dispatch across builds

From the repository root, run the comparison against the pinned previous release:

```sh
bazel test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
```

To compare against a different release, set `TWO_BUILDS_PREVIOUS` to its full commit ID.
Without that override, Bazel reads `PREVIOUS_RELEASE_COMMIT` from `packages/envoy/scripts/dispatch-build-pins.txt`.

Use `//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test` to run both sides from this tree.
See [Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) for the release roles.

## The compatible base

Each test of `twobuild_compatible_*_test.go` has a Bazel target of its own, or a few that share its cases.
`compatible_base_tests.bzl` names them, with the earlier builds that each one reads.
A target fails when an input is missing, when a case that it names does not run, and when any subtest skips.
To run one, for example the build floors:

```sh
bazel test --config=ci //packages/envoy/cmd/dispatch:dispatch_compatible_build_floor_test
```

`packages/envoy/scripts/dispatch-build-pins.txt` pins the two earlier commits, `COMPATIBLE_BASE_PREDECESSOR_COMMIT` and `OLDER_HOST_COMMIT`.
Change a pin on its line there and nowhere else.
Each must be a commit of `main`, but the predecessor may also be a commit of the pull request that its `release` tag in `MODULE.bazel` names.
`//packages/envoy/cmd/dispatch:dispatch_compatible_base_targets_test` fails when a test in those files has no target.

`TestDispatchProbesTheListenerFloorAcrossTheCalloutsRelease` also needs the predecessor's secrets broker, in `DISPATCH_PREVIOUS_BROKER_BUILD`.
Its target builds it.
For a native run, build `./cmd/cipherd` of that commit as `envoy-broker` in a directory whose `COMMIT` holds the full commit ID.

## A comment's sends and copies

`TestFormCopies*` in `twobuild_compatible_post_*_test.go` run this tree's Dispatch and listener on a database that release 1's own migrations have changed, and count what a session is shown.
Each case runs on two hosts:

- `recorder` registers a session with the host rule `comment-once` and checks each frame that the listener hands it against the stored one.
- `older` is the session code of `claude-envoy` and `codex-envoy` at `OLDER_HOST_COMMIT`. It must be a commit of `main` from before the plugins know the comment rules. The cases check what its agent is shown.

Build the older host once, from a checkout that has that commit:

```sh
packages/envoy/scripts/build-comment-host.sh --commit <OLDER_HOST_COMMIT> --out "$TMPDIR/older-host"
ENVOY_OLDER_HOST_BUILD="$TMPDIR/older-host" go test -tags twobuild -run '^TestFormCopiesOfASendAndItsRetry$/^FC01$' ./cmd/dispatch
```

Without `ENVOY_OLDER_HOST_BUILD` each `older` row skips, and a native run still passes.
`TestFormCopiesBesideTheBuildBeforeTheBase` also needs `DISPATCH_COMPATIBLE_BASE_PREDECESSOR_BUILD`, a build of `build-dispatch-build.sh`.
A row's name begins with its case number, so `-run` takes one case.

## The keys and addresses of a post's attempts

`TestPostKeys*` in `twobuild_compatible_post_keys*_test.go` run two processes of this tree's Dispatch on one database.
Both start before release 1's migrations and serve through them with no restart.
A row runs once for each process that can write its posts, and the other process then reads and retries them.
The cases check the key and the `delivery` part of each send, the numbers of each attempt and what a session is shown.
A row's name begins with its case: `KF` for a key form, `BK` for a Retry, an attempt's address or a read at a past time.

```sh
go test -tags twobuild -run '^TestPostKeysOfComments$/^KF-C$' ./cmd/dispatch
```

`TestPostKeysBesideTheBuildBeforeTheBase` also needs `DISPATCH_COMPATIBLE_BASE_PREDECESSOR_BUILD`, and skips without it.

## A frame that a listener withholds

`twobuild_compatible_post_withheld_test.go` runs this tree's Dispatch with this tree's edge and shared listeners.
A session's listener withholds a frame of a project that the listener or the session's token does not name, and the case reads the listener's report, the stored attempt and the withheld counter.
Each case's name begins with its number:

```sh
go test -tags twobuild -run '^TestWithheldSendReadsNotDelivered$/^EW1$' ./cmd/dispatch
```

`TestWithheldFrameWhoseReportFindsNoRoute` also needs `DISPATCH_COMPATIBLE_BASE_PREDECESSOR_BUILD`.
No case uses the older host, so leave `ENVOY_OLDER_HOST_BUILD` unset: the shared rig starts that host wherever it is set.

## Forward repair

The forward-repair rows also accept image directories through optional `DISPATCH_SERVED_BUILD`, `DISPATCH_FAILED_BUILD`, `DISPATCH_REPAIR_BUILD` and `DISPATCH_BROKER_BUILD` (R/F/N/B).
Unset overrides keep R on `DISPATCH_PREVIOUS_BUILD` and build F/N/B from this checkout.
The source fallback stamps F with this checkout's actual commit and leaves N unstamped, so their `server_processes.commit` values differ even though both run this source.
R's build is resolved first: with neither `DISPATCH_SERVED_BUILD` nor `DISPATCH_PREVIOUS_BUILD` set, the transition skips before reading Git metadata.
Each Dispatch input with a `DIGEST` must report its `COMMIT` through `/healthz` once healthy.
To extract an immutable image without running it, use crane (with jq) or Docker:

```sh
bash scripts/extract-envoy-image.sh --image '<registry>/<image>@sha256:<64-hex-digest>' --out "$TMPDIR/dispatch-served"
```

Repeat for F/N/B with their image digests and output directories.
Roles with the same digest may share one extracted directory.
Then run:

```sh
DISPATCH_SERVED_BUILD="$TMPDIR/dispatch-served" DISPATCH_FAILED_BUILD="$TMPDIR/dispatch-failed" \
DISPATCH_REPAIR_BUILD="$TMPDIR/dispatch-repair" DISPATCH_BROKER_BUILD="$TMPDIR/dispatch-broker" \
DISPATCH_FORWARD_REPAIR_EVIDENCE="$TMPDIR/forward-repair.json" \
  go test -tags twobuild -count=1 -timeout 30m -run '^TestForwardRepair' ./cmd/dispatch
```

Setting `DISPATCH_FORWARD_REPAIR_EVIDENCE` requires a nonempty SHA256 `DIGEST` for every input before any process starts; source-build CI leaves it unset.
Before validating the checkout or builds, the transition removes an existing regular evidence output and checks that its parent directory is usable.
An empty path, an unusable parent or a nonregular output fails the test.
A successful transition atomically writes JSON with all four input commits and digests, the actual checkout commit, migrations, surviving data, auth refusals and cumulative publication counts.
Optional `DISPATCH_HARNESS_COMMIT` is only an expectation: it must equal this checkout's `git rev-parse HEAD`.

`//packages/envoy/cmd/dispatch:dispatch_basebuild_test` runs `TestNoReadReachesTheDecisionsDocument`. Bazel builds the pinned `BASE_COMMIT` and the runner links it at `$TMPDIR/base-dispatch`. The test writes data through that release, then cold-boots this tree's stamped candidate over the upgraded database. It runs the held-step checks against this tree's HTTP routes without starting two more candidate processes.
No other `basebuild` test runs in CI.

`TestTwoBuildsPassMessagesBothWays` observes complete `delivery-events` binding decisions in each restarted process's own output rather than treating a quiet interval as an attempt.
For the restarted current build, it checks ownership after the first decision and again after the same intake hold's recorded expiry advances by a whole hold length (`intakeHoldTTL` in the [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)) and a fresh decision follows.
When both binaries come from this tree, the test uses the short-hold setting in both processes. It still waits a full configured lease lifetime. The pinned previous-release comparison uses the production hold length.
A forbidden bind or changed consumer binding ends the wait for the original ownership assertion to reject.
After each hand-over, the test drains the durable through its consumer and stream acknowledgement floors.
It requires no eligible partial pull-request rows before publication, after the first drain, and before counting the final handlings.
The fake lists no App installations and labels its deploy pull requests `task`.
The intake reads their first commits but excludes them from the delivery timeline, so reconcile has no partial row to fetch.
The handling snapshot follows the restarted previous build's terminal decision and the second drain.
These boundaries cover the observed attempts and published messages, not every future poll of a process left running.
A previous build before holds (before `legion-envoy-v30.21.0`) polls the delivery durables' settings while it stands by, logging each pass under the durable's consumer lease; the test compares the bus settings after two such polls of each durable.
A previous build that holds the intake's hold polls nothing, and the test compares the settings after each restart only.

### Restoring legacy approvals

`TestTheRestoreCarriesOrSupersedesTheApprovalOfBothDocuments` runs under `basebuild`.
Its fixed comparison baseline is `db3dc1a40c24cf7cae401d611683e515de2ca8ad`.
Its required legacy fixture producer is the distinct commit `e0bf5265e3e2287d5370c810804873390272ed94`.
There is no producer fallback.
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
  go test -tags basebuild -timeout 30m ./cmd/dispatch -run "^${name}$" -count=1 -v 2>&1 | tee "$log" &&
    grep -q "^--- PASS: ${name} " "$log" &&
    ! grep -q -- '--- SKIP' "$log"
)
```

Build failures stop the subshell without closing the interactive parent shell.
The subshell removes only its own temporary source directory, including both archives, on success or failure.
It retains the binaries, log and evidence.
All three pass conditions must hold:

- `go test` exits 0, with `pipefail` preserving failures through `tee`, including a failed teardown.

- The log contains the exact test's own `--- PASS:` line.

- The log contains no `--- SKIP` line.

The test creates every legacy fixture independently through the producer's real HTTP routes on a fresh `storetest.Empty` database.
It checks the producer's health and build announcement against `RESTORE_PRODUCER_SHA`.
It waits for SIGTERM, process exit and zero live registrations before any head migration or restore.
Missing inputs, incorrect identities and unreadable binary stamps fail with `could not run:` and never skip.

Unlike ordinary named-build comparisons, this restore test permits recorded source changes and `HEAD_SHA=BASELINE_SHA` for baseline-red.
It requires the actual checkout's HEAD to equal `HEAD_SHA` and refuses `ENVOY_TEST_GO_OVERLAY`.
It records the exact patch from `git -c core.quotePath=true diff --binary --full-index --no-ext-diff --no-textconv "$HEAD_SHA" --`.
It keeps even an empty patch, with its SHA-256, and records each untracked source path and content digest.
Source snapshots before and after the build and run must agree, including after a failure.
Other named-build comparisons still require distinct commits and strict clean source.

The tested head retains `headBuildStamp` (`1150115011501150115011501150115011501150`), separate from its source commit.
The restore commands and head server use that same recorded binary.
The existing per-test evidence directory retains `manifest.json`, source patches and raw health answers on every outcome.
The manifest includes raw producer announcement evidence and the actual binary stamps read from Go build information.
Baseline and producer entries include their committed source-archive digests.
The `tested_head` entry instead identifies the actual source commit, recorded changes and tested binary.
Without `EVIDENCE_DIR`, the verbose Go log retains the manifest and tracked patch bytes.
Without a persistent patch file, `source_patch_file` is explicitly empty.
The log prints the full tracked patch before building, and prints it again only when the bytes change.

### Standalone version readers

`TestStandaloneVersionReadersRefuseStoredFiles` is a native, per-change Go test under `basebuild`.
It needs a clean committed checkout, the root Bun dependencies, Go, Bun, Python 3, Bash, Git, curl and jq.
Set `DISPATCH_TEST_DATABASE_URL`, or `LEGION_TEST_PG_DSN` as its fallback, to a disposable test Postgres server with the migration prerequisites in [Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md).
A missing database or runtime fails the test; it never skips.

```sh
cd packages/envoy
go test -tags basebuild -timeout 45m ./cmd/dispatch -run '^TestStandaloneVersionReadersRefuseStoredFiles$' -count=1 -v
```

The test builds this checkout's Dispatch with `cmdtest.BuildStamped`, using its actual commit, and builds `./loadtest` with `cmdtest.BuildCommand`.
It starts the real server with `startDispatchProcessWith` on a run-owned `storetest.Open` database.
The four projects are `SFJ` (`json-file`), `SFZ` (`json-empty`), `SFB` (`bytes`) and `SFE` (`empty-markdown`).
One recorded SQL setup gives the first three specs their historical byte-backed version 1 rows.
The real upload route writes `data.json`, and the create and edit routes write the genuinely empty Markdown version 1 and all four Markdown version 2s.
Before a reader runs, the test checks each version's content headers and exact stored bytes or Markdown.
Database-clock boundaries and version events visible on the global and per-issue feeds define the replay and count windows; no fixed sleep defines them.

Each of the five arms, `head`, `census`, `replay`, `export` and `count`, runs these same 23 named cases:

| Reader | Original case names | Cases that lose their refusal in that reader's control |
| --- | --- | --- |
| `census` | `json-file`, `json-empty`, `bytes`, `empty-markdown`, `version-2`, `guard` | `json-file`, `json-empty`, `bytes`, `guard` (4) |
| `replay` | `json-file`, `json-empty`, `bytes`, `empty-markdown`, `version-2` | `json-file`, `json-empty`, `bytes` (3) |
| `export` | `json-file`, `json-empty`, `bytes`, `data-json`, `empty-markdown`, `version-2`, `near-copy`, `near-copy-empty` | `json-file`, `json-empty`, `bytes`, `data-json`, `near-copy` (5) |
| `count` | `json-file`, `json-empty`, `bytes`, `empty-markdown` | `json-file`, `json-empty`, `bytes` (3) |

`version-2` checks all four projects, rather than a representative one.
The readers are the production document census with `--fetch-only` and `--check-no-stored-text`, compiled `loadgen replay-fetch`, the export library's `markdown` and `near-copy-replay.sh`, and a copy of coordination `count.py` beside its `window.json`.
This document census is unrelated to the removed pre-deploy migration census or the [graph-store census](../../../../docs/site/src/content/docs/dispatch/server/store-census.md).
Every reader gets a private HOME and temporary directory, this server's URL and a run-generated bearer file, with none of the caller's Dispatch configuration or other credentials.

Each control removes only its reader's original attachment branch in an isolated source copy.
The replay control builds that copy through a Go overlay; no control edits the checkout or the server's sources.
A control must both fail the original assertion and show its reader-specific wrong output: accepted JSON text or empty text, a contaminated census guard, a leaked near-copy version, or the reader's own decoder failure.
The count PDF fault is `UnicodeDecodeError` inside `json.load(r)`, not a required `JSONDecodeError`.
An unexpected pass, an import or build failure, a missing case and an unrelated nonzero exit each fail the test.
Every other original case must still pass in each control arm.

The existing `EVIDENCE_DIR` convention keeps a directory of the test's own with per-case mappings, source and binary digests, isolated fault sources, raw HTTP answers, process arguments, statuses, output and reader-created files.
Without it, the verbose Go log keeps those evidence bytes as base64.
The generated bearer and credential headers are removed from retained evidence; private HOME, temporary directories and the bearer file are never retained.
Reader commands wait for their exact children, and the Dispatch harness kills and waits for its exact server child before storetest closes and drops the database, including after a failure.
