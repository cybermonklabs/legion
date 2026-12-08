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
    # The earlier builds' step compiles the Go step's test binary beside them, and the compile's
    # -c and -o are outside the simple form, so the step is pinned whole too. Its one go command
    # compiles what the Go step's go test compiles.
    pinned_step(TWO_BUILDS_JOB, TWO_BUILDS_BUILDS_STEP, ".", TWO_BUILDS_BUILDS_SCRIPT, [
        (ENVOY, ["./cmd/dispatch"],
         "go test -tags twobuild -c of ./cmd/dispatch in packages/envoy (env -C), the Go step's test binary",
         {"tags": "twobuild"}),
    ]),
    # The browser half's stack connection limit, read before its two browser steps, which
    # start the harness's own Postgres rather than using the service.
    pinned_step(TWO_BUILDS_JOB, TWO_BUILDS_CONNECTIONS_STEP, ENVOY, BROWSER_CONNECTIONS_SCRIPT, [
        (ENVOY, ["./internal/dispatch/store/cmd/connections"],
         "go run ./internal/dispatch/store/cmd/connections, which prints testlimits.FullSizeServerConnections",
         {"mode": "build"}),
    ]),
], reads=reads(
    ("packages/dispatch/**", at(TWO_BUILDS_JOB, TWO_BUILDS_BUILDS_STEP) + " starts the build of the SPA the rows read "
     "and installs Chromium with the Playwright packages/dispatch pins, "
     + at(TWO_BUILDS_JOB, "Wait for the dashboard build") + " waits for the SPA, and "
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
