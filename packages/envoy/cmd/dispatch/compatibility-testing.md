# Testing Dispatch across builds

From the repository root, run the comparison against the pinned previous release:

```sh
bazel test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
```

To compare against a different release, set `TWO_BUILDS_PREVIOUS` to its full commit ID.
Without that override, Bazel reads `PREVIOUS_RELEASE_COMMIT` from `packages/envoy/scripts/dispatch-build-pins.txt`.

Use `//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test` to run both sides from this tree.
CI runs the small `//packages/envoy/cmd/dispatch:dispatch_previous_schema_test` on a pull request.
It starts the previous release on this tree's schema, creates a project, a priority and an issue with a comment and an ask through that release, and reads its main pages.
A failure names the route, and prints that release's log.
If that release does not start, the failure names no route: read the release's log in it.
CI's browser targets `//packages/dispatch:e2e_cross_build_previous*` migrate the database to this tree's schema while the previous release serves, but never open its priorities, search or broadcasts.
See [Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) for the release roles.

## Content row-security cutover

Two targets of `//packages/envoy/cmd/dispatch` compare actual candidate and exact main merge-base builds, each in one state of the database:

- `dispatch_content_cutover_test`: every stored row has its keys, with every project public and then beside private projects.
  Beside private projects, the test states these differences from the main build and accepts no other:
  - The lists of projects, of default assignees and of events leave out the projects that the caller does not see.
  - An agent of no project stays in the lists, can be sent a file and can accept a message, but its title and its place are left out unless only the caller used it.
  - A file sent to an agent that Dispatch has never seen gets an address that ends with the start of the file's id.
  - The answer to a write of role holders leaves out a holder of a hidden project.
  - A definition is made without the words that its reader used in other projects.
  - A comment on an issue that is hidden from the caller or missing is refused before its body is read or its key is claimed.

  For all but the last, the candidate must give the main build's answer from while every project was public, changed only as named here.

  Before the two builds are compared, the main build's server runs once on the seeded rows, so that neither compared server does its background work between two requests.
  The times, ids and event ids that a run makes itself are compared by name, and every stored value as it is.

- `dispatch_content_cutover_release_day_test`: the rows are at the main build's own schema, which the candidate migrates, so they have no keys and the key fill waits for an operator.
  Every project is public.

Each of them also reads every route that answers `as_of` at a past moment, and fails where such a list is empty.
An issue, a document and their questions are younger than that moment, and one more issue and document are younger than their own questions.

Both are explicit manual targets, not the pinned-release `dispatch_basebuild_test`.
Before a test starts, their build action compiles both executables with the declared Go SDK and offline module proxy, and unpacks the bundle's Git objects.
Each test checks out the candidate from those objects.
The runtime proof retains the mounted-route, restore, socket and source-identity assertions.
The public wrapper declares both executables' runtime inputs; the fixture executable does not inherit the ordinary API test suite's data.
Handler-drift and role-only negative controls remain separate required runs; the command below does not replace them.

Run from a committed candidate checkout whose commit is reachable by the remote runner.
Do not use `--pr-base`: the tested source must remain the exact `--ref` commit, not a runner-created merge.
The remote `--sh` route can stage the inputs and pass Bazel's flags; the runner's `--bazel` route can do neither.
The command uses the repository's pinned tool fetcher because a `--sh` Job does not install Bazel itself.

```bash
head=$(git rev-parse --verify "HEAD^{commit}")
"${LEGION_REMOTE_TEST:?}" --ref "$head" \
  --class build-nosandbox --cpus 8 --mem 16Gi --work-disk 32Gi \
  --artifacts /work/runner-temp/content-cutover-evidence \
  --sh '
set -euo pipefail
evidence=$RUNNER_TEMP/content-cutover-evidence
mkdir -p "$evidence/bin"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$evidence/bin/bazel"
chmod u+x "$evidence/bin/bazel"
bazel=$evidence/bin/bazel

head=$(git rev-parse --verify "HEAD^{commit}")
fetch=(--quiet --no-tags --refetch --no-filter)
if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
  fetch+=(--unshallow)
fi
git fetch "${fetch[@]}" origin "$head" \
  "+refs/heads/main:refs/remotes/origin/main"
main=$(git rev-parse --verify "refs/remotes/origin/main^{commit}")
base=$(git merge-base "$main" "$head")
[[ $head != "$base" ]]
inputs=$(mktemp -d "$RUNNER_TEMP/content-cutover-inputs.XXXXXX")
printf "%s\n" "$head" > "$inputs/HEAD_SHA"
printf "%s\n" "$main" > "$inputs/MAIN_SHA"
printf "%s\n" "$base" > "$inputs/BASELINE_SHA"
git bundle create "$inputs/history.bundle" HEAD refs/remotes/origin/main
cat > "$inputs/BUILD.bazel" <<EOF
filegroup(
    name = "inputs",
    srcs = ["BASELINE_SHA", "HEAD_SHA", "MAIN_SHA", "history.bundle"],
    visibility = ["//visibility:public"],
)
EOF
touch "$inputs/REPO.bazel"
chmod a-w "$inputs/history.bundle" "$inputs/HEAD_SHA" "$inputs/MAIN_SHA" "$inputs/BASELINE_SHA"
cp "$inputs/HEAD_SHA" "$inputs/MAIN_SHA" "$inputs/BASELINE_SHA" "$evidence/"
sha256sum "$inputs/history.bundle" > "$evidence/history.sha256"

snapshots=$(mktemp -d "$RUNNER_TEMP/content-cutover-base.XXXXXX")
snapshots=$snapshots/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
status=0
"$bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m \
  test --config=ci --nocache_test_results --test_timeout=360 \
  --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 \
  --inject_repository=content_cutover_inputs="$inputs" \
  --//packages/envoy/cmd/dispatch:content_cutover_inputs=@content_cutover_inputs//:inputs \
  --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_KIND=merged-range \
  --repo_env=LEGION_BASE_SNAPSHOTS="$snapshots" \
  --build_metadata=COMMIT_SHA="$head" \
  --build_event_json_file="$evidence/bep.json" \
  --nobuild_event_json_file_path_conversion \
  //packages/envoy/cmd/dispatch:dispatch_content_cutover_test \
  //packages/envoy/cmd/dispatch:dispatch_content_cutover_release_day_test || status=$?
testlogs=$("$bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m info bazel-testlogs)
for target in dispatch_content_cutover_test dispatch_content_cutover_release_day_test; do
  if [[ -d $testlogs/packages/envoy/cmd/dispatch/$target ]]; then
    cp -a "$testlogs/packages/envoy/cmd/dispatch/$target" "$evidence/$target"
  fi
done
"$bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$status"
'
```

Staging runs before the Bazel action and outside the checkout's source closure.
`--inject_repository` makes the staged directory a Bazel repository for that one command, and the flag `content_cutover_inputs` names its files.
Without the flag, both targets fail and name the missing files.
Keep the inputs out of `MODULE.bazel`, since CI selects every target when that file changes.
`--test_timeout` bounds the whole run of each target, its checkout and its fixture included; without it, Bazel stops a target after 60 seconds.
The case cap still holds each Go test to 60 seconds.
So the first Go test of a target seeds the mounted routes' rows, and each comparison is a test of its own on a copy of them.
The refetch materializes the remote runner's blobless history so the bundle needs no promisor remote inside the offline action.
`HEAD_SHA` records the checked-out `--ref`, `MAIN_SHA` records the fetched main tip, and `BASELINE_SHA` records their actual merge-base.
The action rejects abbreviated or identical candidate/baseline identities, an incorrect merge-base, and any declared source that differs from the recorded candidate.
Refresh staging after either tested source or main changes; do not stamp two copies of one source as different builds.
The Job owns the temporary inputs and base snapshots; its artifact directory retains the identities, bundle digest, build events and test outputs.
Both revisions must resolve entirely from the declared offline proxy; a missing historical dependency is a build failure, not permission to fetch at runtime.

The API fixture's route helpers remain untagged because the ordinary content census calls them; only the fixture service and its private support require `basebuild`.
`//packages/envoy/internal/dispatch/api:api_request_role_timing_inner` is a standalone measurement executable built with `requestroletiming`.
Timing-only files use that tag; `TestRequestRoleTimingInputs` remains in the ordinary test sources.
The measurement caller supplies the verified ranking, seed provenance, isolated corpus and full `DISPATCH_BENCH_*` inputs; building the executable alone is not measurement evidence.
Content-policy mode runs the canonical `Store.FillKeys` driver before readiness checks and either measured arm.
Its fill log and setup duration are retained separately from handler samples; a failed or incomplete fill refuses measurement.
From `packages/envoy`, the native measurement command selects the timing tag explicitly:

```bash
GOMAXPROCS=2 go test -tags requestroletiming -p=1 -count=1 -v \
  -run "^TestRequestRoleTop20ReadLatency$" ./internal/dispatch/api
```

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

`//packages/envoy/cmd/dispatch:dispatch_basebuild_test` runs `TestNoReadReachesTheDecisionsDocument`.
Bazel builds the pinned `BASE_COMMIT` and the runner links it at `$TMPDIR/base-dispatch`.
The test applies one migration baseline (`baseReleaseSchema`) to an empty database, since the release is older than every baseline and would otherwise apply its migrations one file at a time.
It writes data through that release, applies the migrations that the baseline does not name over that data, then cold-boots this tree's stamped candidate.
It runs the held-step checks against this tree's HTTP routes without starting two more candidate processes.
Other `basebuild` proofs run only through explicitly named targets or native commands.

`TestTwoBuildsPassMessagesBothWays` observes complete `delivery-events` binding decisions in each restarted process's own output rather than treating a quiet interval as an attempt.
For the restarted current build, it checks ownership after the first decision and again after the same intake hold's recorded expiry advances by a whole hold length (`intakeHoldTTL` in the [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)) and a fresh decision follows.
When both binaries come from this tree, the test uses the short-hold setting in both processes.
It still waits a full configured lease lifetime.
The pinned previous-release comparison uses the production hold length.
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
