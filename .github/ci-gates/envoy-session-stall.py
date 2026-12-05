# The envoy_session_stall filter's gate: what job envoy-session-stall reads. Its steps are in the
# legs of envoy-session-stall-legs (STALL_LEGS), two, and in the hosts job envoy-session-stall-hosts
# (STALL_HOSTS), of the file envoy-session-stall calls (STALL_FILE). ci-ok reads the legs and the
# hosts job through the result of ci.yaml's envoy-session-stall, and no job of the file carries
# that id, so the gate names ci.yaml as the file that holds it (`workflow=CI`) and each citation
# names the legs' job or the hosts job, and that file.
STALL_LEGS = "envoy-session-stall-legs"
GATE = gate("envoy_session_stall", STALL, workflow=CI, runs=[
    script_run("packages/envoy-client/test/envoy-stack.ts",
               'const spawned = Bun.spawn(["go", "build", "-o", `${build.bin}${path.sep}`, ...build.packages], {',
               f"buildGoBinaries, which both rigs of that directory call; this one's packages are the Envoy "
               f"stack's, built for {at(STALL_LEGS, STALL_CLIENT, STALL_FILE)}, {at(STALL_LEGS, 'Stall test of pi-envoy', STALL_FILE)}, "
               f"{at(STALL_LEGS, 'Stall test of claude-envoy', STALL_FILE)} and {at_stall_hosts(STALL_HOSTS_STEP)}",
               ENVOY, ["./internal/testnats/cmd/natsd", "./cmd/listener"], mode="build"),
    script_run("packages/envoy-client/test/dispatch-stack.ts",
               'packages: ["./cmd/dispatch"],',
               f"the packages that rig hands buildGoBinaries, run by "
               f"{at(STALL_LEGS, 'Design-gate advice of the real CLI against a real Dispatch', STALL_FILE)}, "
               f"{at(STALL_LEGS, CI_RESULTS_STEP, STALL_FILE)} and {at(STALL_LEGS, CI_REPORT_STEP, STALL_FILE)}",
               ENVOY, ["./cmd/dispatch"], mode="build"),
    script_run("packages/envoy-client/test/ci-results-stack.ts",
               'packages: ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dev-proxy-stands"],',
               f"the secrets brokers, cluster token issuer and the airlock's authority and fronts that rig hands "
               f"buildGoBinaries, run by {at(STALL_LEGS, CI_RESULTS_STEP, STALL_FILE)}, "
               f"{at(STALL_LEGS, CI_RESULTS_REFUSAL_STEP, STALL_FILE)} and {at(STALL_LEGS, CI_REPORT_STEP, STALL_FILE)}",
               ENVOY, ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dev-proxy-stands"], mode="build"),
    script_run("packages/envoy-client/test/ci-results-stack.ts",
               'const spawned = Bun.spawn(["go", "build", "-o", binary, "./cmd/cipher"], {',
               f"buildAgentSecrets, the results-grant producer that rig builds as agent-secrets, run by "
               f"{at(STALL_LEGS, CI_RESULTS_STEP, STALL_FILE)}, {at(STALL_LEGS, CI_RESULTS_REFUSAL_STEP, STALL_FILE)} and "
               f"{at(STALL_LEGS, CI_REPORT_STEP, STALL_FILE)}",
               ENVOY, ["./cmd/cipher"], mode="build"),
    script_run("packages/envoy-client/src/__tests__/ci-report.live.test.ts",
               'packages: ["./cmd/ci-report", "./cmd/spec-check"],',
               f"the last step of the fixture CI job, and the graph logic's command that derives a check's "
               f"state from what it stored, which that test hands buildGoBinaries, run by "
               f"{at(STALL_LEGS, CI_REPORT_STEP, STALL_FILE)}",
               ENVOY, ["./cmd/ci-report", "./cmd/spec-check"], mode="build"),
    script_run("packages/envoy-client/src/__tests__/ci-report-long-output.live.test.ts",
               'packages: ["./cmd/ci-report"],',
               f"ci-report, which that test hands buildGoBinaries to store a long output's text, run by "
               f"{at(STALL_LEGS, CI_REPORT_STEP, STALL_FILE)}",
               ENVOY, ["./cmd/ci-report"], mode="build"),
    script_run("packages/envoy-client/src/__tests__/nats-credential.test.ts",
               'packages: ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"],',
               f"the packages that test hands buildGoBinaries, run by "
               f"{at(STALL_LEGS, 'Broker credential tests on a hub behind the auth service', STALL_FILE)}",
               ENVOY, ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"], mode="build"),
    step_run(STALL_LEGS, "Build once the Go commands the suites below build",
             "go build ./cmd/dispatch ./internal/testnats/cmd/calloutd ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands ./cmd/cipher ./cmd/ci-report ./cmd/spec-check",
             ENVOY, ["./cmd/dispatch", "./internal/testnats/cmd/calloutd", "./cmd/cipherd", "./cmd/dev-oidc-issuer",
                     "./cmd/dev-proxy-stands", "./cmd/cipher", "./cmd/ci-report", "./cmd/spec-check"], workflow=STALL_FILE, mode="build"),
    ceiling_run(STALL_LEGS, STALL_FILE),
], exact=[
    pinned_step(STALL_LEGS, "Build natsd and the listener the Envoy stacks start", ENVOY,
                'go build -o "$LEGION_ENVOY_STACK_BIN/" ./internal/testnats/cmd/natsd ./cmd/listener', [
                    (ENVOY, ["./internal/testnats/cmd/natsd", "./cmd/listener"],
                     "the natsd and listener binaries the Envoy stacks start", {"mode": "build"}),
                ], STALL_FILE),
], reads=reads(
    ("packages/envoy-client/**", f"{at(STALL_LEGS, STALL_CLIENT, STALL_FILE)}: src/__tests__/nats-stall.test.ts and test/*.ts, which the other two import"),
    ("packages/pi-envoy/**", at(STALL_LEGS, "Stall test of pi-envoy", STALL_FILE)),
    (TEST_FIXTURES_SRC, "the stall steps preload @legion/test-fixtures/row-deadline, their files wait through @legion/test-fixtures/wait, and packages/pi-envoy/extensions/envoy.test.ts imports @legion/test-fixtures/environment"),
    ("packages/claude-envoy/**", f"{at(STALL_LEGS, 'Stall test of claude-envoy', STALL_FILE)} (tests/envoy-channel-stall.test.ts runs bin/envoy-channel.ts)"),
    ("packages/pi-shared/src/**", "packages/pi-envoy and packages/claude-envoy import @legion/pi-shared/*"),
    ("packages/contracts/**", at(STALL_LEGS, "Build contracts for the stall suites", STALL_FILE)),
    (BROKER_CLIENT_SRC, f"{at(STALL_LEGS, 'Stall test of claude-envoy', STALL_FILE)} runs packages/claude-envoy/bin/envoy-channel.ts, whose bun build loads six of @legion/cipher-client's seven modules through packages/envoy-client/src/broker-credential.ts's imports of brokerTokenClient, chooseSignIn and isFinalRefusal"),
    # The pool every suite step queues its suite through, and whose wait is the job's verdict on
    # them, so a change to the pool must start this job.
    (".github/scripts/harness-pool.sh",
     f"{at(STALL_LEGS, HARNESS_POOL_WAIT_STEP, STALL_FILE)}, and each suite step above it queues its suite through it"),
    (".github/scripts/harness_line_times.py",
     f"{at(STALL_LEGS, HARNESS_POOL_WAIT_STEP, STALL_FILE)}: .github/scripts/harness-pool.sh starts it beside each suite it runs, on that suite's log"),
    (".github/actions/harness-times-upload/**", at(STALL_LEGS, "Upload the harness case times", STALL_FILE)),
    # The hosts job (STALL_HOSTS), the other job of the same called file: it runs the third rig
    # of packages/envoy-client/test/session-stall.ts, which starts the two real hosts themselves.
    # packages/envoy-client/**, packages/pi-envoy/** and packages/claude-envoy/** are its reads
    # too: the rig loads packages/pi-envoy/extensions/envoy.ts into Oh My Pi and builds the
    # claude-envoy plugin for Claude Code with packages/claude-envoy/scripts/build.ts, which
    # reaches these four files outside those trees.
    ("scripts/third-party-notices.ts", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#thirdPartyNotices` imports it"),
    ("scripts/pi-plugin-prepack.sh", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#buildLegionPlugin` runs it with --stage-skills @sjawhar/pi-legion"),
    ("packages/pi-legion/agents/**", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#buildLegionPlugin` reads each agent of it"),
    ("skills/**", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#buildLegionPlugin` stages pi-legion's partition of it"),
) + CI_SELF + job_self(STALL) + ceiling_reads(STALL_LEGS, STALL_FILE) + service_settings_reads(STALL_LEGS, STALL_FILE)
  + setup_go(STALL_LEGS, f"{ENVOY}/go.mod", STALL_FILE) + bun_job(STALL_LEGS, STALL_FILE)
  + bun_test_run(STALL_LEGS, "Stall test of envoy-client's NATS connection options", STALL_FILE)
  + install_claude_code(STALL_HOSTS, "the rig runs", STALL_FILE)
  + install_omp(STALL_HOSTS, STALL_FILE))
GATE = with_reads(GATE, [
    Read('packages/envoy/**', "filter envoy_session_stall held packages/envoy/** by hand before the filters were computed: it selected 1962 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/pi-shared/**', "filter envoy_session_stall held packages/pi-shared/** by hand before the filters were computed: it selected 13 file(s) no other read of this gate declares"),
])
