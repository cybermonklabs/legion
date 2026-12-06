# This job's exact memberships in shared Go-test exceptions, keyed by package/functions.
GO_TEST_STEPS = {
    ('github.com/sjawhar/envoy/infra/host', None): frozenset({
        ('.github/workflows/ci-job-envoy-infra-go.yaml', 'Unit test envoy-infra'),
    }),
}
AUDITED_COMMANDS = {
    "packages/envoy/infra/scripts/race-unit.sh": {
        "commands": {
            "run": "go list ./... | grep -Ev '/internal/textcheck$' | xargs go test -count=1 -race",
        },
    },
}

INFRA_DARWIN_VET = "Vet envoy-infra for darwin, its live-test tags included"
# envoy-infra's plain run, which leaves the text checks out the way the other two lanes leave
# theirs out: `go test ./...` cannot name "every package but one", so the step's script lists the
# module's packages and drops that one before go test sees them. It runs under the race detector:
# no test file of the module carries a race build constraint, so the race build runs every test
# the plain one would. The step runs INFRA_RACE_UNIT_SCRIPT in its run mode, and
# ci-caches.yaml's envoy-infra fill runs it in its compile mode (ci_workflow_rules.py's
# check_race_fill_scripts), so the two take one package list and one -race from one file.
INFRA_PLAIN_STEP = "Unit test envoy-infra"
INFRA_PLAIN_PATTERN = f"/{TEXT_CHECK_PACKAGE}$"
INFRA_RACE_UNIT_SCRIPT = f"{INFRA}/scripts/race-unit.sh"
INFRA_PLAIN_SCRIPT = "scripts/race-unit.sh run"
# The envoy-infra module's format check, its vets as linux and as darwin compile it, and its
# unit tests under the race detector: the half of the old envoy-infra-go job a pull request
# runs (ci-job-envoy-infra-go.yaml's envoy-infra-build job).
GATE = gate("envoy_infra_build", "envoy-infra-build", runs=[
    step_run("envoy-infra-build", "Vet envoy-infra, its live-test tags included", "go vet -tags pulumilive,natslive ./...", INFRA, ["./..."],
             tags="pulumilive,natslive", mode="vet"),
], exact=[
    # The module but the text checks, which the text-check job runs: the step runs
    # INFRA_RACE_UNIT_SCRIPT, which lists the packages, drops that one and runs go test -race
    # over the rest, and is pinned whole as the other two lanes' plain steps are; the script's
    # pattern is held to INFRA_PLAIN_PATTERN above. The vet step above still compiles the text
    # checks, and must: vetting them keeps them compiling, and a vet run reads none of the
    # files a test of theirs reads.
    pinned_step("envoy-infra-build", INFRA_PLAIN_STEP, INFRA, INFRA_PLAIN_SCRIPT, [
        (INFRA, packages_kept(INFRA, INFRA_PLAIN_PATTERN),
         f"{INFRA_RACE_UNIT_SCRIPT}'s go test -count=1 -race over the packages its EXCLUDE keeps",
         {"race": True}),
    ]),
    darwin_vet("envoy-infra-build", INFRA_DARWIN_VET, INFRA),
], reads=reads(
    (f"{INFRA}/**", f"{at('envoy-infra-build', 'Check Go formatting')}: gofmt -l . in packages/envoy/infra reads every .go file under it"),
) + setup_go("envoy-infra-build", f"{INFRA}/go.mod") + darwin_vet_reads("envoy-infra-build", INFRA_DARWIN_VET, INFRA)
  + install_gotestsum("envoy-infra-build") + go_test_events("envoy-infra-build"))
