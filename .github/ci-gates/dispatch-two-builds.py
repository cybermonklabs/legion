# The flags the release comparison (a dispatch that names two-builds-previous and no job) writes,
# in this order, beside its mode signal two_builds_alone: the scope step's ci-scope.sh writes them
# and rule 29 of check-ci-filters.sh reads which jobs start on them, each through
# ci_filter_sources.load_gate_files, so this is their one declaration.
RELEASE_COMPARISON_FLAGS = ("dispatch_two_builds", "dispatch_two_builds_go")

# This job's exact memberships in shared Go-test exceptions, keyed by package/functions.
GO_TEST_STEPS = {
    ('github.com/sjawhar/envoy/cmd/dispatch', None): frozenset({
        ('.github/workflows/ci-job-dispatch-two-builds.yaml', 'Two-build tests of the Dispatch server'),
        ('.github/workflows/ci-job-dispatch-two-builds.yaml', 'Two-build tests of the Dispatch server against its own build'),
    }),
}
# The two-build job's Go step runs only what the twobuild tag adds:
# envoy-go's unit step runs ./cmd/dispatch's untagged tests, so a run of them here would be a
# second one. The step is a gate of its own (dispatch_two_builds_go), so the TAG_RUNS entry of
# that gate's file holds envoy_go to this step's reads and not to the browser half's.
TWO_BUILDS_JOB = "dispatch-two-builds"
TWO_BUILDS_STEP = "Two-build tests of the Dispatch server"
TWO_BUILDS_SCRIPT = f"""\
pattern=$(../../{TAGGED_TESTS} twobuild ./cmd/dispatch)
{gotestsum_prefix('dispatch-two-builds')} -tags twobuild -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch"""
# The same suite in the same file's dispatch-two-builds-same job, with this tree's own build as
# the previous build, on the runs that job's `if:` admits (its comment says why). Its gates and its
# TAG_RUNS entry are the Go step's.
TWO_BUILDS_SAME_JOB = "dispatch-two-builds-same"
TWO_BUILDS_SAME_STEP = "Two-build tests of the Dispatch server against its own build"
TWO_BUILDS_CONNECTIONS_STEP = "Read the connections the two-build stack's Postgres must allow"
BUNDLES = [
    ("dispatch_two_builds_go", "packages/envoy-client/bin/dispatch.ts",
     "ci-job-dispatch-two-builds.yaml's dispatch-two-builds job: Two-build tests of the Dispatch server "
     "(`packages/envoy/cmd/dispatch/twobuild_cli_test.go#currentCLI` runs "
     "`bun ../../../envoy-client/bin/dispatch.ts`, this tree's dispatch command)"),
]

LISTED = [
    # The Go step reaches contracts through the one dispatch command its twobuild_cli_test.go runs.
    ("dispatch_two_builds_go", "packages/contracts/src", ("dispatch_two_builds_go",),
     "the step's cmd/dispatch/twobuild_cli_test.go runs `bun packages/envoy-client/bin/dispatch.ts`, which loads "
     "the contracts modules that entry's bundle loads and no other"),
    # The browser half builds the SPA and runs the Playwright helpers. Its build:dispatch compiles
    # the same entries as dispatch_browser, so the block is the union of that program and the bundle.
    ("dispatch_two_builds", "packages/contracts/src", ("dispatch_ui", "dispatch_two_builds_go"),
     "the job's browser half runs the SPA built from packages/dispatch and the Playwright config and e2e helpers "
     "of packages/dispatch/e2e, which load the contracts modules dispatch_ui's programs compile, and its Go step "
     "runs the dispatch command whose bundle dispatch_two_builds_go's row builds; no step loads any other"),
]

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
    pinned_step(TWO_BUILDS_JOB, "Build the Dispatch server", ENVOY, "go build -o ./dispatch-e2e ./cmd/dispatch", [
        (ENVOY, ["./cmd/dispatch"], "go build -o ./dispatch-e2e ./cmd/dispatch", {"mode": "build"}),
    ]),
    # The browser half's stack connection limit, read before its two browser steps, which
    # start the harness's own Postgres rather than using the service.
    pinned_step(TWO_BUILDS_JOB, TWO_BUILDS_CONNECTIONS_STEP, ENVOY, BROWSER_CONNECTIONS_SCRIPT, [
        (ENVOY, ["./internal/dispatch/store/cmd/connections"],
         "go run ./internal/dispatch/store/cmd/connections, which prints testlimits.ServerConnections",
         {"mode": "build"}),
    ]),
], reads=reads(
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
