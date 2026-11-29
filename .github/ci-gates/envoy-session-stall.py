# The envoy_session_stall filter's gate: what job envoy-session-stall reads.
GATE = gate("envoy_session_stall", STALL, runs=[
    script_run("packages/envoy-client/test/envoy-stack.ts",
               'const spawned = Bun.spawn(["go", "build", "-o", `${build.bin}${path.sep}`, ...build.packages], {',
               f"buildGoBinaries, which both rigs of that directory call; this one's packages are the Envoy "
               f"stack's, built for {at(STALL, STALL_CLIENT)}, {at(STALL, 'Stall test of pi-envoy')}, "
               f"{at(STALL, 'Stall test of claude-envoy')} and {at_stall_hosts(STALL_HOSTS_STEP)}",
               ENVOY, ["./internal/testnats/cmd/natsd", "./cmd/listener"], mode="build"),
    script_run("packages/envoy-client/test/dispatch-stack.ts",
               'packages: ["./cmd/dispatch"],',
               f"the packages that rig hands buildGoBinaries, run by "
               f"{at(STALL, 'Design-gate advice of the real CLI against a real Dispatch')} and "
               f"{at(STALL, CI_RESULTS_STEP)}",
               ENVOY, ["./cmd/dispatch"], mode="build"),
    script_run("packages/envoy-client/test/ci-results-stack.ts",
               'packages: ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dev-proxy-stands"],',
               f"the secrets brokers, cluster token issuer and the airlock's authority and fronts that rig hands "
               f"buildGoBinaries, run by {at(STALL, CI_RESULTS_STEP)} and "
               f"{at(STALL, CI_RESULTS_REFUSAL_STEP)}",
               ENVOY, ["./cmd/cipherd", "./cmd/dev-oidc-issuer", "./cmd/dev-proxy-stands"], mode="build"),
    script_run("packages/envoy-client/test/ci-results-stack.ts",
               'const spawned = Bun.spawn(["go", "build", "-o", binary, "./cmd/cipher"], {',
               f"buildAgentSecrets, the results-grant producer that rig builds as agent-secrets, run by "
               f"{at(STALL, CI_RESULTS_STEP)} and {at(STALL, CI_RESULTS_REFUSAL_STEP)}",
               ENVOY, ["./cmd/cipher"], mode="build"),
    script_run("packages/envoy-client/src/__tests__/nats-credential.test.ts",
               'packages: ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"],',
               f"the packages that test hands buildGoBinaries, run by "
               f"{at(STALL, 'Broker credential tests on a hub behind the auth service')}",
               ENVOY, ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"], mode="build"),
    step_run(STALL, "Build once the Go commands the suites below build",
             "go build ./cmd/dispatch ./internal/testnats/cmd/calloutd ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands ./cmd/cipher",
             ENVOY, ["./cmd/dispatch", "./internal/testnats/cmd/calloutd", "./cmd/cipherd", "./cmd/dev-oidc-issuer",
                     "./cmd/dev-proxy-stands", "./cmd/cipher"], mode="build"),
    ceiling_run(STALL),
], reads=reads(
    ("packages/envoy-client/**", f"{at(STALL, STALL_CLIENT)}: src/__tests__/nats-stall.test.ts and test/*.ts, which the other two import"),
    ("packages/pi-envoy/**", at(STALL, "Stall test of pi-envoy")),
    (TEST_FIXTURES_SRC, "packages/pi-envoy/extensions/envoy.test.ts imports @legion/test-fixtures/environment"),
    ("packages/claude-envoy/**", f"{at(STALL, 'Stall test of claude-envoy')} (tests/envoy-channel-stall.test.ts runs bin/envoy-channel.ts)"),
    ("packages/pi-shared/src/**", "packages/pi-envoy and packages/claude-envoy import @legion/pi-shared/*"),
    ("packages/contracts/**", at(STALL, "Build contracts for the stall suites")),
    (BROKER_CLIENT_SRC, f"{at(STALL, 'Stall test of claude-envoy')} runs packages/claude-envoy/bin/envoy-channel.ts, whose bun build loads six of @legion/cipher-client's seven modules through packages/envoy-client/src/broker-credential.ts's imports of brokerTokenClient, chooseSignIn and isFinalRefusal"),
    # The pool every suite step queues its suite through, and whose wait is the job's verdict on
    # them, so a change to the pool must start this job.
    (".github/scripts/harness-pool.sh",
     f"{at(STALL, HARNESS_POOL_WAIT_STEP)}, and each suite step above it queues its suite through it"),
    (".github/scripts/harness_line_times.py",
     f"{at(STALL, HARNESS_POOL_WAIT_STEP)}: .github/scripts/harness-pool.sh starts it beside each suite it runs, on that suite's log"),
    (".github/actions/harness-times-upload/**", at(STALL, "Upload the harness case times")),
    # The hosts job (STALL_HOSTS), the second job of the same called file: it runs the third rig
    # of packages/envoy-client/test/session-stall.ts, which starts the two real hosts themselves.
    # packages/envoy-client/**, packages/pi-envoy/** and packages/claude-envoy/** are its reads
    # too: the rig loads packages/pi-envoy/extensions/envoy.ts into Oh My Pi and builds the
    # claude-envoy plugin for Claude Code with packages/claude-envoy/scripts/build.ts, which
    # reaches these four files outside those trees.
    (".claude-code-pin", "`.github/actions/install-claude-code/action.yml#pin=$(<.claude-code-pin)`, the release the rig runs"),
    (".github/actions/install-claude-code/**", at_stall_hosts("./.github/actions/install-claude-code")),
    ("scripts/third-party-notices.ts", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#thirdPartyNotices` imports it"),
    ("scripts/pi-plugin-prepack.sh", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#buildLegionPlugin` runs it with --stage-skills @sjawhar/pi-legion"),
    ("packages/pi-legion/agents/**", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#buildLegionPlugin` reads each agent of it"),
    ("skills/**", f"{at_stall_hosts(STALL_HOSTS_STEP)}: `packages/claude-envoy/scripts/build.ts#buildLegionPlugin` stages pi-legion's partition of it"),
) + ceiling_reads(STALL) + service_settings_reads(STALL) + setup_go(STALL, f"{ENVOY}/go.mod") + bun_job(STALL)
  + bun_test_run(STALL, "Stall test of envoy-client's NATS connection options")
  + install_omp(STALL_HOSTS, STALL_FILE))
GATE = with_reads(GATE, [
    Read('packages/envoy/**', "filter envoy_session_stall held packages/envoy/** by hand before the filters were computed: it selected 1962 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/pi-shared/**', "filter envoy_session_stall held packages/pi-shared/** by hand before the filters were computed: it selected 13 file(s) no other read of this gate declares"),
])
