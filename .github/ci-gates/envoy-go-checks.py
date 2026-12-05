# envoy's script tests, the merge-queue half of the old envoy-go-checks job
# (.github/ci-notes/ci.md#envoy-go-checks-envoys-script-tests-in-the-merge-queue-only): each
# harness step runs a bash harness of packages/envoy over fakes and starts no go command. The
# parity fuzz step is the exception: a Bun script of packages/proof-editor whose run builds
# pmdoc's test binary with go.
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
    # backend-count.test.sh runs scripts/backend-count.sh, whose go test (the test's stub go) runs
    # under go-test.sh and gotestsum, and which reads that run's jsonfile with go-test.jq.
    (".github/scripts/go-test.sh", f"{at('envoy-go-checks', 'Count test for backend-count.sh (a stub go; no Go test runs)')}: "
                                   "packages/envoy/scripts/backend-count.sh runs its go test under it"),
    (".github/scripts/go-test.jq", "`packages/envoy/scripts/backend-count.sh#last_attempt_results` and "
                                   "`.github/scripts/go-test.sh#no_test_failures` read the jsonfile with it"),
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
) + go_cpu_reads("envoy-go-checks") + setup_go("envoy-go-checks", f"{ENVOY}/go.mod") + install_gotestsum("envoy-go-checks") + bun_job("envoy-go-checks")
  + bun_test_run("envoy-go-checks", SCAN_TESTS_STEP)
  # backend-count.test.sh's runs of its stub go through go-test.sh keep their test2json events,
  # so the job uploads them. The parity fuzz keeps its run's apart, which the job's inline step
  # "Upload the untraced test events" uploads.
  + go_test_events("envoy-go-checks"))
