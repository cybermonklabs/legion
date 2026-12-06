AUDITED_COMMANDS = {
    "packages/envoy/infra/scripts/natslive.sh": {
        "commands": {
            "./core ./seed ./gcp": "for pkg in ./core ./seed ./gcp; do\n"
                                   "  pattern=$(../../../.github/scripts/go-tagged-tests.sh natslive \"$pkg\")\n"
                                   "  go test -count=1 -timeout 25m -tags natslive -run \"$pattern\" \"$pkg\"\n"
                                   "done",
        },
    },
}

# One call per package, never one union -run over the three: a name an untagged test of one
# package shares with a natslive test of another would then run a second time unremarked. The
# step runs the three at once through scripts/natslive.sh, which takes them as its arguments, so
# the pin below holds the step's packages as it held them when the step ran them itself; the
# script's own text is pinned by its SHA-256 in audited_scripts.AUDITED_SCRIPTS, and both readers
# of what this step runs take that entry's reading
# (.github/ci-notes/ci-job-envoy-infra-go.md#the-envoy-infra-module-its-own-workspace-and-its-live-tests).
INFRA_NATSLIVE_STEP = "Live tests of envoy-infra against nats-server (natslive)"
INFRA_NATSLIVE_PACKAGES = ["./core", "./seed", "./gcp"]
INFRA_NATSLIVE_SCRIPT = f"scripts/natslive.sh {' '.join(INFRA_NATSLIVE_PACKAGES)}"
# The envoy-infra module's live tests against nats-server and Postgres, the merge-queue half
# of the old envoy-infra-go job; envoy_infra_build (envoy-infra-build.py) is the half a pull request runs.
GATE = gate("envoy_infra_go", "envoy-infra-go", exact=[
    # One go test per package, each running only what the natslive tag adds to it: the
    # untagged tests of the three are envoy-infra-build's unit step's (TAG_RUNS).
    pinned_step("envoy-infra-go", INFRA_NATSLIVE_STEP, INFRA, INFRA_NATSLIVE_SCRIPT, [
        (INFRA, [pkg], f"go test -tags natslive {pkg}", {"tags": "natslive"})
        for pkg in INFRA_NATSLIVE_PACKAGES
    ]),
], reads=reads(
    (".github/actions/pull-test-images/**", at("envoy-infra-go", "Pull the NATS and Postgres test container images")),
    (f"{ENVOY}/internal/testnats/nats.go", f"{at('envoy-infra-go', 'Pull the NATS and Postgres test container images')}: consts Image, HubImage"),
    (f"{ENVOY}/internal/testpg/testpg.go", f"{at('envoy-infra-go', 'Pull the NATS and Postgres test container images')}: const Image"),
    (TAGGED_TESTS, f"{at('envoy-infra-go', INFRA_NATSLIVE_STEP)} takes each call's -run from it"),
) + setup_go("envoy-infra-go", f"{INFRA}/go.mod") + install_gotestsum("envoy-infra-go") + go_test_events("envoy-infra-go"))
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
