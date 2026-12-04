# Its "Build the binaries the two-build browser steps run" step runs `go run ./cmd/dispatch-stack build`,
# which is outside the simple form, so the step is pinned whole, as dispatch-browser.yaml's host
# lanes are. The Go step is a gate of its own below; this gate carries that step's reads too,
# since the job must be selected for the step to run in it.
GATE = gate("dispatch_two_builds", TWO_BUILDS_JOB, runs=[
    ceiling_run(TWO_BUILDS_JOB),
    ceiling_run(TWO_BUILDS_SAME_JOB, job_file(TWO_BUILDS_JOB)),
], exact=[
    two_builds_go_step(),
    two_builds_same_step(),
    pinned_step(TWO_BUILDS_JOB, "Build the binaries the two-build browser steps run", ENVOY, BROWSER_BINARIES_SCRIPT, [
        (ENVOY, ["./cmd/dispatch"],
         "CGO_ENABLED=0 go build -tags testhooks of the Dispatch server, dispatchd-test",
         {"mode": "build", "tags": "testhooks", "env": {"CGO_ENABLED": "0"}}),
        (ENVOY, LAUNCHER_PKGS,
         "CGO_ENABLED=0 go build of dispatch-stack (with the four Go fakes and in-process NATS), the real broker, its dev OIDC issuer and the seeding step",
         {"mode": "build", "env": {"CGO_ENABLED": "0"}}),
    ]),
], reads=reads(
    ("packages/dispatch/**", at(TWO_BUILDS_JOB, "Build the dashboard") + " builds the SPA the rows read and "
     + at(TWO_BUILDS_JOB, "Browser-test each build's page against the other build's server")
     + " runs them, in packages/dispatch"),
    ("packages/proof-editor/**", "`packages/dispatch/web/vite.config.ts#alias` (build:web), whose @legion/proof-editor entries resolve into it"),
    # packages/contracts/src is no read of this gate's either: the filter's listed block holds
    # the modules dispatch_ui's tsc programs compile and the dispatch command the Go step runs
    # loads, which the changes job lists, and ci_ts_programs.py's LISTED says why this job
    # loads that union and no other. Its `Build contracts for dispatch e2e` step runs
    # `build:dispatch`, whose entries compile nothing outside it, and reads the package's
    # manifest, which bun_job declares.
    (f"{ENVOY}/internal/dispatch/pmdoc/schema/blocks.json", "`packages/dispatch/e2e/engine-reading.ts#blockSchema`"),
    ("scripts/third-party-notices.ts", "`packages/dispatch/web/vite.config.ts#thirdPartyNotices` (build:web writes dist/THIRD_PARTY_NOTICES.txt)"),
) + two_builds_go_reads())
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/dispatch/**', "filter dispatch_two_builds held packages/envoy/internal/dispatch/** by hand before the filters were computed: it selected 687 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/contracts/**', "filter dispatch_two_builds held packages/envoy/internal/contracts/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy-client/**', "filter dispatch_two_builds held packages/envoy-client/** by hand before the filters were computed: it selected 107 file(s) no other read of this gate declares"),
])
