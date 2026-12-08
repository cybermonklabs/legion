CONTRACT_RELEASES_STEP = "Read migration contract releases"
CONTRACT_RELEASES_SCRIPT = r"""
base=$(../../.github/scripts/edited-migrations-base.sh)
files="$RUNNER_TEMP/dispatch-lint-added-files"
pr=$(../../.github/scripts/dispatch-lint-admission.sh added "$files")
admission=()
if [[ -n "$pr" ]]; then
  admission=(--admit-pr "$pr" --admit-files "$files")
fi
go build -o "$RUNNER_TEMP/edited-migrations" ./internal/pgmigrate/cmd/edited-migrations
"$RUNNER_TEMP/edited-migrations" --base "$base" --contract-tags --postgres "$DISPATCH_TEST_DATABASE_URL" "${admission[@]}" > "$RUNNER_TEMP/dispatch-contract-tags"
echo "base=$base" >> "$GITHUB_OUTPUT"
""".strip()

CONTRACT_STEP = "Two-build tests against each migration contract release"
CONTRACT_SCRIPT = r"""
if [[ ! -s "$RUNNER_TEMP/dispatch-contract-tags" ]]; then
  echo "No added Dispatch contract migration."
  exit 0
fi
mapfile -t requested < "$RUNNER_TEMP/dispatch-contract-tags"
pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch)
mkdir -p "$RUNNER_TEMP/go-test-events"
declare -A passed=()
for tag in "${requested[@]}"; do
  ref="refs/tags/$tag"
  if ! remote=$(git ls-remote --exit-code --refs --tags origin "$ref"); then
    echo "::error::Contract release $tag is not available from origin."
    continue
  fi
  if ! object=$(git rev-parse --verify "$ref") || [[ "$remote" != "$object"$'\t'"$ref" ]]; then
    echo "::error::Contract release $tag differs between origin and the checkout."
    continue
  fi
  if ! commit=$(git rev-parse --verify "$object^{commit}") || ! git merge-base --is-ancestor "$commit" "$CONTRACT_BASE"; then
    echo "::error::Contract release $tag is not an ancestor of $CONTRACT_BASE."
    continue
  fi
  if [[ "$commit" == "$PREVIOUS_COMMIT" ]]; then
    export DISPATCH_PREVIOUS_BUILD="$RUNNER_TEMP/dispatch-previous"
    echo "Reusing the previous build for contract release $tag at $commit."
  else
    export DISPATCH_PREVIOUS_BUILD="$RUNNER_TEMP/dispatch-contract-$tag"
  fi
  if [[ "$commit" != "$PREVIOUS_COMMIT" ]] && ! scripts/build-dispatch-build.sh --commit "$commit" --out "$DISPATCH_PREVIOUS_BUILD"; then
    echo "::error::Could not build contract release $tag."
    continue
  fi
  echo "ran=true" >> "$GITHUB_OUTPUT"
  echo "Running the two-build suite against contract release $tag."
  if gotestsum --jsonfile "$RUNNER_TEMP/go-test-events/dispatch-contract-$tag.jsonl" --format standard-quiet --raw-command -- go test -json -tags twobuild -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch; then
    echo "Two-build suite passed against contract release $tag."
    passed[$tag]=true
  else
    echo "::error::Two-build suite failed against contract release $tag."
  fi
done
status=0
for tag in "${requested[@]}"; do
  if [[ -z "${passed[$tag]:-}" ]]; then
    echo "::error::Contract release $tag has no successful two-build leg."
    status=1
  fi
done
exit "$status"
""".strip()

# Its "Build the Dispatch server" step names an output (-o), which the simple form does not
# reduce, so the step is pinned whole, as dispatch-browser-multiprocess's is. The Go step is a
# gate of its own below; this gate carries that step's reads too, since the job must be
# selected for the step to run in it.
GATE = gate("dispatch_two_builds", TWO_BUILDS_JOB, runs=[
    script_run(RUN_SERVER, DISPATCH_SERVER_BUILD, "started by packages/dispatch/e2e/harness-listeners.ts's dispatchServer (harness-start.ts, which "
               "e2e/global-setup.ts runs) in "
               + at(TWO_BUILDS_JOB, "Browser-test each build's page against the other build's server")
               + " and "
               + at(TWO_BUILDS_JOB, "Browser-test each build's page against the first-rollout build's server"),
               ENVOY, ["./cmd/dispatch"], mode="build"),
    ceiling_run(TWO_BUILDS_JOB),
    ceiling_run(TWO_BUILDS_SAME_JOB, job_file(TWO_BUILDS_JOB)),
], exact=[
    two_builds_go_step(),
    two_builds_same_step(),
    pinned_step(TWO_BUILDS_JOB, CONTRACT_RELEASES_STEP, ENVOY, CONTRACT_RELEASES_SCRIPT, [
        (ENVOY, ["./internal/pgmigrate/cmd/edited-migrations"],
         "go build of edited-migrations, which checks new migrations and prints their contract tags", {"mode": "build"}),
    ]),
    pinned_step(TWO_BUILDS_JOB, CONTRACT_STEP, ENVOY, CONTRACT_SCRIPT, [
        (ENVOY, ["./cmd/dispatch"], "go test -tags twobuild ./cmd/dispatch against each release", {"tags": "twobuild"}),
    ]),
    pinned_step(TWO_BUILDS_JOB, "Build the Dispatch server", ENVOY, "go build -o ./dispatch-e2e ./cmd/dispatch", [
        (ENVOY, ["./cmd/dispatch"], "go build -o ./dispatch-e2e ./cmd/dispatch", {"mode": "build"}),
    ]),
    # The browser half's stack connection limit, read before its two browser steps, which
    # start the harness's own Postgres rather than using the service.
    pinned_step(TWO_BUILDS_JOB, TWO_BUILDS_CONNECTIONS_STEP, ENVOY, BROWSER_CONNECTIONS_SCRIPT, [
        (ENVOY, ["./internal/dispatch/store/cmd/connections"],
         "go run ./internal/dispatch/store/cmd/connections, which prints testlimits.FullSizeServerConnections",
         {"mode": "build"}),
    ]),
], reads=reads(
    (EDITED_MIGRATIONS_BASE, f"{at(TWO_BUILDS_JOB, CONTRACT_RELEASES_STEP)} runs it for the base it compares with"),
    (".github/scripts/fetch-depth-if-shallow.sh", f"{at(TWO_BUILDS_JOB, CONTRACT_RELEASES_STEP)} fetches the base through it"),
    (DISPATCH_LINT_ADMISSION, f"{at(TWO_BUILDS_JOB, CONTRACT_RELEASES_STEP)} reads admission for older pull requests"),
    (f"{ENVOY}/internal/pgmigrate/cmd/edited-migrations/**", f"{at(TWO_BUILDS_JOB, CONTRACT_RELEASES_STEP)} builds the checker"),
    ("packages/dispatch/**", at(TWO_BUILDS_JOB, "Build the dashboard") + " builds the SPA the rows read and "
     + at(TWO_BUILDS_JOB, "Browser-test each build's page against the other build's server")
     + " runs them, in packages/dispatch"),
    ("packages/proof-editor/**", "build:web bundles the sources `packages/proof-editor/package.json#exports` names, and the upstream modules the tarball beside it installs"),
    # packages/contracts/src is no read of this gate's either: the filter's listed block holds
    # the modules dispatch_ui's tsc programs compile and the dispatch command the Go step runs
    # loads, which the changes job lists, and ci_ts_programs.py's LISTED says why this job
    # loads that union and no other. Its `Build contracts for dispatch e2e` step runs
    # `build:dispatch`, whose entries compile nothing outside it, and reads the package's
    # manifest, which bun_job declares.
    (f"{ENVOY}/internal/dispatch/pmdoc/schema/blocks.json", "`packages/dispatch/e2e/engine-reading.ts#blockSchema`"),
    ("scripts/e2e/lib/held-port.py", "`packages/dispatch/e2e/run-server.sh#held_port` holds the server's port through it"),
    ("scripts/third-party-notices.ts", "`packages/dispatch/web/vite.config.ts#thirdPartyNotices` (build:web writes dist/THIRD_PARTY_NOTICES.txt)"),
) + two_builds_go_reads())
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/dispatch/**', "filter dispatch_two_builds held packages/envoy/internal/dispatch/** by hand before the filters were computed: it selected 687 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/contracts/**', "filter dispatch_two_builds held packages/envoy/internal/contracts/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy-client/**', "filter dispatch_two_builds held packages/envoy-client/** by hand before the filters were computed: it selected 107 file(s) no other read of this gate declares"),
])
