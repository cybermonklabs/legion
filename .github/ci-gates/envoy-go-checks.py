# Envoy's script tests, the merge-queue half of the old envoy-go-checks job
# (.github/ci-notes/ci.md#envoy-go-checks-envoys-script-tests-in-the-merge-queue-only),
# and the Dispatch acceptance tests. Neither suite starts a go command.
ACCEPTANCE_TYPECHECK = at(
    "envoy-go-checks",
    "Typecheck the kept acceptance drivers and their tests (bunx tsc --noEmit -p packages/dispatch/e2e/acceptance)",
)
ACCEPTANCE_STEPS = (
    "Test outside-agent-public.sh, outside-agent-lib.sh and lib.sh "
    "(packages/dispatch/e2e/acceptance/outside-agent-public.test.ts)",
    "Test outside-agent-codex.sh, outside-agent-codex-model.ts, outside-agent-codex-provenance.ts and outside-agent-probe.ts "
    "(packages/dispatch/e2e/acceptance/outside-agent-codex.test.ts)",
    "Test outside-agent-tailnet.sh, outside-agent-grants.sh, outside-agent-peer.sh, outside-agent-pins.sh, "
    "outside-agent-sweep.sh, outside-agent-public.sh, outside-agent-codex.sh, outside-agent-lib.sh and lib.sh "
    "(packages/dispatch/e2e/acceptance/outside-agent-acceptance.test.ts)",
    "Test outside-edge-refusals.sh (packages/dispatch/e2e/acceptance/outside-edge-refusals.test.ts)",
    "Test outside-edge-refusals.sh (packages/dispatch/e2e/acceptance/outside-edge-refusals-signal.test.ts)",
    "Test outside-edge-refusals.sh (packages/dispatch/e2e/acceptance/outside-edge-refusals-input.test.ts)",
    "Test priorities-production.sh and lib.sh (packages/dispatch/e2e/acceptance/priorities-production.test.ts)",
    "Test priority-list-production.sh and lib.sh (packages/dispatch/e2e/acceptance/priority-list-production.test.ts)",
    "Test lib.sh (packages/dispatch/e2e/acceptance/lib.test.ts)",
    "Test outside-agent-probe.ts (packages/dispatch/e2e/acceptance/outside-agent-probe.test.ts)",
)

GATE = gate("envoy_go_checks", "envoy-go-checks", reads=reads(
    (f"{ENVOY}/**", "the harnesses under packages/envoy (scripts/, loadtest/ and deploy/scripts/) "
                    "run, source and read the scripts, fixtures and compose files beside them"),
    ("packages/dispatch/e2e/acceptance/**",
     f"{ACCEPTANCE_TYPECHECK} compiles the directory's TypeScript; the following steps run its tests and drivers: "
     + "; ".join(at("envoy-go-checks", step) for step in ACCEPTANCE_STEPS)),
    (TEST_FIXTURES_SRC, f"{ACCEPTANCE_TYPECHECK} compiles the shared @legion/test-fixtures/* imports of the acceptance tests, "
                        "including bounds.ts's bounded-run and host-fixtures.ts's host-tools and refused-port "
                        "under packages/dispatch/e2e/acceptance"),
    (CONTRACTS_SRC, "`packages/dispatch/e2e/acceptance/outside-agent-probe.ts#EnvelopeSchema` imports @legion/contracts"),
    (f"{ENVOY}/loadtest/run-step.test.sh", at("envoy-go-checks", LOADTEST_RUN_STEP)),
    (f"{ENVOY}/loadtest/run-step.sh", "packages/envoy/loadtest/run-step.test.sh runs it"),
    (f"{ENVOY}/loadtest/run-series.sh", "packages/envoy/loadtest/run-step.test.sh runs it"),
    (f"{ENVOY}/loadtest/common.test.sh", at("envoy-go-checks", LOADTEST_LOCK)),
    (f"{ENVOY}/loadtest/common.sh", "packages/envoy/loadtest/common.test.sh sources it; run-step.sh and run-series.sh source it"),
    # The chart archive render-nats.sh renders, vendored so that the step downloads no chart.
    (f"{ENVOY}/loadtest/cluster/nats-*.tgz",
     f"{at('envoy-go-checks', LOADTEST_CLUSTER)}: cluster.test.sh runs render-nats.sh, which checks "
     "the vendored archive's sha256 and renders it"),
    # The cluster suite's guard and its one wait, from the e2e library.
    ("scripts/e2e/lib/proof-wait.sh",
     f"{at('envoy-go-checks', LOADTEST_CLUSTER)}: cluster.test.sh sources it and sets its guard with "
     "`packages/envoy/loadtest/cluster/cluster.test.sh#proof_guard_from_env`"),
    # The helm the cluster suite's render runs, installed by its own step from the helm row.
    (".github/actions/install-helm/**", at("envoy-go-checks", "./.github/actions/install-helm")),
    (".github/ci-tools.yaml", "`.github/actions/install-helm/action.yml#ci_tools_fetch` installs the tarball of the helm row"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-helm/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` sources it, and ci_tools_fetch "
                                    "reads that row's two sources"),
    # The scan tests of approve-check's session spawn `bun scripts/approve/scan.ts`, which loads
    # node's builtins, scripts/approve/dispatch-env.ts beside it (read by the {ENVOY}/** row above)
    # and cipher-client's DPoP key, and nothing else from outside packages/envoy.
    ("packages/cipher-client/src/dpop.ts",
     f"{at('envoy-go-checks', SCAN_TESTS_STEP)}: packages/envoy/scripts/approve/scan.ts imports "
     "../../../cipher-client/src/dpop.ts (newDpopKey), which imports node:crypto and jose's JWK type alone"),
    # Every script harness step queues its harness through the pool, and the wait step is the
    # verdict on them, so a change to the pool must start this job.
    (".github/scripts/harness-pool.sh",
     f"{at('envoy-go-checks', HARNESS_POOL_WAIT_STEP)}, and each harness step above it queues its harness through it"),
    (".github/scripts/harness_line_times.py",
     f"{at('envoy-go-checks', HARNESS_POOL_WAIT_STEP)}: .github/scripts/harness-pool.sh starts it beside each harness it runs, on that harness's log"),
    (".github/actions/harness-times-upload/**", at("envoy-go-checks", "Upload the harness case times")),
    # The runner's load, sampled from before the first harness until the upload keeps it.
    (".github/scripts/runner-load.sh", at("envoy-go-checks", "Sample the runner's load while the harnesses run")),
) + go_cpu_reads("envoy-go-checks") + setup_go("envoy-go-checks", f"{ENVOY}/go.mod") + bun_job("envoy-go-checks")
  + envoy_client_dep("`packages/dispatch/e2e/acceptance/outside-agent-probe.ts#brokerTokenFor` imports "
                     "@legion/envoy-client/broker-credential")
  + dispatch_api_types(ACCEPTANCE_TYPECHECK)
  + bun_test_run("envoy-go-checks", SCAN_TESTS_STEP)
  + [read for step in ACCEPTANCE_STEPS for read in bun_test_step("envoy-go-checks", step)])
