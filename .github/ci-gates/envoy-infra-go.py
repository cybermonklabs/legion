# The envoy-infra module's live tests against nats-server and Postgres, the writer hold's rows over
# Postgres and its forced-order tests, the merge-queue half of the old envoy-infra-go job;
# envoy_infra_build (envoy-infra-build.py) is the half a pull request runs. The hold step runs
# INFRA_RACE_UNIT_SCRIPT's hold mode over INFRA_HOLD_PACKAGES under -race, which envoy-infra-build's
# unit step leaves out (INFRA_PLAIN_PATTERN), and fails on any skipped test. The forced-order steps
# run writerhold's TestForcedOrderHold tests and streams' TestForcedOrderCensusBarrier through
# forced-order.sh, once on the nats-server the module links and once on v2.10.29, each under -tags
# odatrace and -race.
INFRA_FORCED_ORDER_STEPS = [envoy_forced_order_step(server, "Writer hold forced-order tests") for server in ("", "2.10.29")]
GATE = gate("envoy_infra_go", "envoy-infra-go", runs=[
    forced_order_run("envoy-infra-go", step, INFRA, ["./writerhold/", "./streams/"]) for step in INFRA_FORCED_ORDER_STEPS
], exact=[
    # One go test per package, each running only what the natslive tag adds to it: the
    # untagged tests of the three are envoy-infra-build's unit step's (TAG_RUNS).
    pinned_step("envoy-infra-go", INFRA_NATSLIVE_STEP, INFRA, INFRA_NATSLIVE_SCRIPT, [
        (INFRA, [pkg], f"go test -tags natslive {pkg}", {"tags": "natslive"})
        for pkg in INFRA_NATSLIVE_PACKAGES
    ]),
    # The writer hold's packages, whose rows open the job's Postgres, every test of them once.
    pinned_step("envoy-infra-go", INFRA_HOLD_STEP, INFRA, INFRA_HOLD_SCRIPT, [
        (INFRA, INFRA_HOLD_PACKAGES, f"{INFRA_RACE_UNIT_SCRIPT}'s go test -count=1 -race over its HOLD",
         {"race": True}),
    ]),
], reads=reads(
    (".github/actions/pull-test-images/**", at("envoy-infra-go", "Pull the NATS and Postgres test container images")),
    (f"{ENVOY}/internal/testnats/nats.go", f"{at('envoy-infra-go', 'Pull the NATS and Postgres test container images')}: consts Image, HubImage"),
    (f"{ENVOY}/internal/testpg/testpg.go", f"{at('envoy-infra-go', 'Pull the NATS and Postgres test container images')}: const Image"),
    (TAGGED_TESTS, f"{at('envoy-infra-go', INFRA_NATSLIVE_STEP)} takes each call's -run from it"),
) + setup_go("envoy-infra-go", f"{INFRA}/go.mod") + install_gotestsum("envoy-infra-go") + go_test_events("envoy-infra-go")
  + service_settings_reads("envoy-infra-go")
  + [read for step in INFRA_FORCED_ORDER_STEPS for read in forced_order_reads("envoy-infra-go", step)])
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/dispatch/delivery/**', "filter envoy_infra_go held packages/envoy/internal/dispatch/delivery/** by hand before the filters were computed: it selected 2 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter envoy_infra_go held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 278 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/contracts/**', "filter envoy_infra_go held packages/envoy/internal/contracts/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/infra/**', "filter envoy_infra_go holds packages/envoy/infra/** by hand: its gofmt step moved to envoy-infra-build, and the filter kept the module; it selects 19 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
# The natslive step is the merge-queue half of envoy-infra's old job, and the unit step that runs
# the three packages' untagged tests went with the half a pull request runs (ci_job_reads.py's
# docstring says what TAG_RUNS holds).
TAG_RUNS = [
    TagRun("envoy_infra_go", "envoy-infra-go", INFRA_NATSLIVE_STEP, "envoy_infra_build", "envoy-infra-build",
           f"envoy-infra-build's \"{INFRA_PLAIN_STEP}\" runs {', '.join(INFRA_NATSLIVE_PACKAGES)} untagged",
           job_file("envoy-infra-go")),
]
