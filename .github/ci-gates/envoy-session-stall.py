# The envoy_session_stall filter's gate: what job envoy-session-stall reads.
GATE = gate("envoy_session_stall", STALL, runs=[
    script_run("packages/envoy-client/test/envoy-stack.ts",
               'const spawned = Bun.spawn(["go", "build", "-o", `${build.bin}${path.sep}`, ...build.packages], {',
               f"buildGoBinaries, which both rigs of that directory call; this one's packages are the Envoy "
               f"stack's, built for {at(STALL, STALL_CLIENT)}, {at(STALL, 'Stall test of pi-envoy')} and "
               f"{at(STALL, 'Stall test of claude-envoy')}", ENVOY, ["./internal/testnats/cmd/natsd", "./cmd/listener"], mode="build"),
    script_run("packages/envoy-client/test/dispatch-stack.ts",
               'packages: ["./cmd/dispatch"],',
               f"the packages that rig hands buildGoBinaries, run by "
               f"{at(STALL, 'Design-gate advice of the real CLI against a real Dispatch')}, "
               f"{at(STALL, CI_RESULTS_STEP)}, {at(STALL, CI_REPORT_STEP)} and {at(STALL, COUNT_FILTERS_STEP)}",
               ENVOY, ["./cmd/dispatch"], mode="build"),
    script_run("packages/envoy-client/test/ci-results-stack.ts",
               'packages: ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dev-proxy-stands"],',
               f"the secrets brokers, cluster token issuer and the airlock's authority and fronts that rig hands "
               f"buildGoBinaries, run by {at(STALL, CI_RESULTS_STEP)}, "
               f"{at(STALL, CI_RESULTS_REFUSAL_STEP)} and {at(STALL, CI_REPORT_STEP)}",
               ENVOY, ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dev-proxy-stands"], mode="build"),
    script_run("packages/envoy-client/test/ci-results-stack.ts",
               'const spawned = Bun.spawn(["go", "build", "-o", binary, "./cmd/cipher"], {',
               f"buildAgentSecrets, the results-grant producer that rig builds as agent-secrets, run by "
               f"{at(STALL, CI_RESULTS_STEP)}, {at(STALL, CI_RESULTS_REFUSAL_STEP)} and {at(STALL, CI_REPORT_STEP)}",
               ENVOY, ["./cmd/cipher"], mode="build"),
    script_run("packages/envoy-client/src/__tests__/ci-report.live.test.ts",
               'packages: ["./cmd/ci-report", "./cmd/spec-check"],',
               f"the last step of the fixture CI job, and the graph logic's command that derives a check's "
               f"state from what it stored, which that test hands buildGoBinaries, run by "
               f"{at(STALL, CI_REPORT_STEP)}",
               ENVOY, ["./cmd/ci-report", "./cmd/spec-check"], mode="build"),
    script_run("packages/envoy-client/src/__tests__/ci-report-long-output.live.test.ts",
               'packages: ["./cmd/ci-report"],',
               f"ci-report, which that test hands buildGoBinaries to store a long output's text, run by "
               f"{at(STALL, CI_REPORT_STEP)}",
               ENVOY, ["./cmd/ci-report"], mode="build"),
    script_run("packages/envoy-client/src/__tests__/nats-credential.test.ts",
               'packages: ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"],',
               f"the packages that test hands buildGoBinaries, run by "
               f"{at(STALL, 'Broker credential tests on a hub behind the auth service')}",
               ENVOY, ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"], mode="build"),
    step_run(STALL, "Build once the Go commands the suites below build",
             "go build ./cmd/dispatch ./internal/testnats/cmd/calloutd ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands ./cmd/cipher ./cmd/ci-report ./cmd/spec-check",
             ENVOY, ["./cmd/dispatch", "./internal/testnats/cmd/calloutd", "./cmd/cipherd", "./cmd/dev-oidc-issuer",
                     "./cmd/dev-proxy-stands", "./cmd/cipher", "./cmd/ci-report", "./cmd/spec-check"], mode="build"),
    ceiling_run(STALL),
], exact=[
    pinned_step(STALL, "Build natsd and the listener the Envoy stacks start", ENVOY,
                'go build -o "$LEGION_ENVOY_STACK_BIN/" ./internal/testnats/cmd/natsd ./cmd/listener', [
                    (ENVOY, ["./internal/testnats/cmd/natsd", "./cmd/listener"],
                     "the natsd and listener binaries the Envoy stacks start", {"mode": "build"}),
                ]),
], reads=reads(
    ("packages/envoy-client/**", f"{at(STALL, STALL_CLIENT)}: src/__tests__/nats-stall.test.ts and test/*.ts, which the other two import"),
    ("packages/pi-envoy/**", at(STALL, "Stall test of pi-envoy")),
    (TEST_FIXTURES_SRC, "the stall steps preload @legion/test-fixtures/row-deadline, their files wait through @legion/test-fixtures/wait, and packages/pi-envoy/extensions/envoy.test.ts imports @legion/test-fixtures/environment"),
    ("packages/claude-envoy/**", f"{at(STALL, 'Stall test of claude-envoy')} (tests/envoy-channel-stall.test.ts runs bin/envoy-channel.ts)"),
    ("packages/pi-shared/src/**", "packages/pi-envoy and packages/claude-envoy import @legion/pi-shared/*"),
    ("packages/contracts/**", at(STALL, "Build contracts for the stall suites")),
    ("packages/envoy/scripts/count-filters/**",
     f"{at(STALL, COUNT_FILTERS_TYPECHECK)} and {at(STALL, COUNT_FILTERS_STEP)}"),
    ("packages/proof-editor/src/**",
     f"{at(STALL, COUNT_FILTERS_TYPECHECK)}: count-filters.ts imports "
     "packages/dispatch/web/src/features/inbox/list-row.ts, whose type import of "
     "features/refs/routes.ts imports @legion/proof-editor/display"),
    (BROKER_CLIENT_SRC, f"{at(STALL, 'Stall test of claude-envoy')} runs packages/claude-envoy/bin/envoy-channel.ts, whose bun build loads six of @legion/cipher-client's seven modules through packages/envoy-client/src/broker-credential.ts's imports of brokerTokenClient, chooseSignIn and isFinalRefusal"),
    # The pool every suite step queues its suite through, and whose wait is the job's verdict on
    # them, so a change to the pool must start this job.
    (".github/scripts/harness-pool.sh",
     f"{at(STALL, HARNESS_POOL_WAIT_STEP)}, and each suite step above it queues its suite through it"),
    (".github/scripts/harness_line_times.py",
     f"{at(STALL, HARNESS_POOL_WAIT_STEP)}: .github/scripts/harness-pool.sh starts it beside each suite it runs, on that suite's log"),
    (".github/actions/harness-times-upload/**", at(STALL, "Upload the harness case times")),
) + ceiling_reads(STALL) + service_settings_reads(STALL) + setup_go(STALL, f"{ENVOY}/go.mod") + bun_job(STALL)
  + bun_test_run(STALL, "Stall test of envoy-client's NATS connection options"))
GATE = with_reads(GATE, [
    Read('packages/envoy/**', "filter envoy_session_stall held packages/envoy/** by hand before the filters were computed: it selected 1962 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/pi-shared/**', "filter envoy_session_stall held packages/pi-shared/** by hand before the filters were computed: it selected 13 file(s) no other read of this gate declares"),
])
