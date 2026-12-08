PENDING_CAP_PARSERS = "Test the pending cap harness parsers"
# envoy's script tests, the merge-queue half of the old envoy-go-checks job
# (.github/ci-notes/ci.md#envoy-go-checks-envoys-script-tests-in-the-merge-queue-only): each
# step runs a bash harness of packages/envoy over fakes, and none starts a go command.
GATE = gate("envoy_go_checks", "envoy-go-checks", reads=reads(
    (f"{ENVOY}/**", "every step runs a harness under packages/envoy (scripts/, loadtest/ and deploy/scripts/), "
                    "which runs, sources and reads the scripts, fixtures and compose files beside it"),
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
    # The pending cap parser test's reads outside packages/envoy: the evidence readers and the
    # relay predicate it runs with Bun, and the predicate's committed request-line captures.
    ("scripts/e2e/lib/pending-cap-evidence.ts",
     f"{at('envoy-go-checks', PENDING_CAP_PARSERS)}: pending-cap-check.test.sh runs its inventory, plans, window, pin, "
     "approval and image readers through `packages/envoy/scripts/pending-cap-check.sh#PARSER=`"),
    ("scripts/e2e/pending-relay-predicate.sh",
     f"{at('envoy-go-checks', PENDING_CAP_PARSERS)}: the production and proof-control modes the test runs execute it "
     "through `packages/envoy/scripts/pending-cap-check.sh#PREDICATE=`"),
    ("scripts/e2e/lib/pending-relay-predicate.ts",
     f"{at('envoy-go-checks', PENDING_CAP_PARSERS)}: `scripts/e2e/pending-relay-predicate.sh#exec bun` runs it"),
    ("scripts/e2e/lib/testdata/pending-relay-predicate/**",
     f"{at('envoy-go-checks', PENDING_CAP_PARSERS)}: the test's captured production cases copy these request lines, "
     "and `packages/envoy/scripts/pending-cap-check.sh#proof_control_mode` runs the predicate over each of them"),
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
  + bun_test_run("envoy-go-checks", SCAN_TESTS_STEP))
