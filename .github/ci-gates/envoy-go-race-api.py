# The API package and each leg's group come through xargs, so the reading carries neither.
AUDITED_COMMANDS = {
    "packages/envoy/scripts/database-skips.sh": {
        "xargs": {
            "--var DISPATCH_TEST_DATABASE_URL --var BROKER_TEST_DATABASE_URL --race --timeout 70m":
                "go test -json -count=1 -race -timeout 70m",
        },
    },
}

# The lane's independent race expectation, not derived from the legs below.
RACE_LANE = {
    "envoy-go-race-api": RaceJob("envoy-go-race-api", "Race-test the Dispatch API", "70m",
                               (RacePackage("internal/dispatch/api"),)),
}

# The leg placements and outside runners owned by this job. go_legs.module_entry
# joins these with the other owners and the module-wide policy in go-legs.yaml.
LEG_ENTRIES = {
    'packages/envoy': {
        # envoy-go-race-api (.github/workflows/ci-job-envoy-go-race-api.yaml, job
        # envoy-go-race-api-legs): one package, internal/dispatch/api, in three legs, a group of its
        # tests each (.github/go-legs/packages/envoy/internal/dispatch/api.yaml). The whole package took
        # 999-1,043 s alone at main 3ebc542c, its 2,900 tests 8 at a time (run 45782644966), and the
        # groups are dealt from that run to model 357 s each.
        # why: .github/ci-notes/ci-job-envoy-go-race-api.md#why-the-apis-tests-run-in-three-legs
        'envoy-go-race-api': {
            1: [
                {
                    'internal/dispatch/api': 1,
                },  # 935 tests, 357 s modelled
            ],
            2: [
                {
                    'internal/dispatch/api': 2,
                },  # 937 tests, 357 s modelled
            ],
            3: [
                {
                    'internal/dispatch/api': 3,
                },  # 1,028 tests, 357 s modelled
            ],
        },
    },
}
# envoy-go-race-api's step runs its package through database-skips.sh, which counts the skips of
# that same run, so the package's contract tests, which skip without BROKER_TEST_DATABASE_URL, and
# the rest, which skip without DISPATCH_TEST_DATABASE_URL, cannot skip unseen in a step that runs
# without -v. Its text is built from the lane's declaration: the race job's packages, and its
# -timeout as the counter's --timeout.
RACE_API = RACE_JOBS["envoy-go-race-api"]
# The API's legs: each runs a group of internal/dispatch/api's tests, so the packages and the
# group's -run come from go_legs.py and the counter takes them through xargs. -run reaches the
# counter's EXPECTED_SKIPS rule too, which then holds only the tests the group runs.
RACE_API_LEGS_JOB = "envoy-go-race-api-legs"
RACE_API_SCRIPT = legs_script(ENVOY, RACE_API.job,
                              "scripts/database-skips.sh --var DISPATCH_TEST_DATABASE_URL "
                              f"--var BROKER_TEST_DATABASE_URL --race --timeout {RACE_API.timeout}")
# Every step here is in the legs job of the file envoy-go-race-api calls, whose id is not ci.yaml's, so each
# citation names that file, and the gate names ci.yaml as the file that holds the job of that id
# (`workflow=CI`): ci-ok reads the legs through that caller's result.
ENVOY_GO_RACE_API_FILE = job_file("envoy-go-race-api")
# The envoy_go_race_api filter's gate: what job envoy-go-race-api reads.
# The step runs in three legs (RACE_API_LEGS_JOB), each over the group of the package's tests
# .github/go-legs/packages/envoy/internal/dispatch/api.yaml gives it; the legs together run the
# package once, so what this Run claims is the package.
# why: .github/ci-notes/ci-job-envoy-go-race-api.md#why-the-apis-tests-run-in-three-legs
GATE = gate("envoy_go_race_api", "envoy-go-race-api", workflow=CI, runs=[ceiling_run(RACE_API_LEGS_JOB, ENVOY_GO_RACE_API_FILE)], exact=[
    pinned_step(RACE_API_LEGS_JOB, RACE_API.step, ENVOY, RACE_API_SCRIPT, [
        (ENVOY, race_pkgs(RACE_API),
         f"{DATABASE_SKIPS_SCRIPT}'s go test -json -race -timeout {RACE_API.timeout} of the package", {"race": True}),
    ], workflow=ENVOY_GO_RACE_API_FILE),
], reads=reads(
    (DATABASE_SKIPS_SCRIPT, f"{at(RACE_API_LEGS_JOB, RACE_API.step, ENVOY_GO_RACE_API_FILE)} runs the package through it"),
    (GO_LEGS_SCRIPT, f"{at(RACE_API_LEGS_JOB, RACE_API.step, ENVOY_GO_RACE_API_FILE)} runs it for the leg's group and package"),
    (GO_LEGS, f"{GO_LEGS_SCRIPT} reads the module's shared policy from it"),
    (f"{GO_LEGS_GROUPS}/**", f"{GO_LEGS_SCRIPT} reads the groups of a split package's tests from it"),
) + CI_SELF + job_self("envoy-go-race-api") + ceiling_reads(RACE_API_LEGS_JOB, ENVOY_GO_RACE_API_FILE) + service_settings_reads(RACE_API_LEGS_JOB, ENVOY_GO_RACE_API_FILE)
  + setup_go(RACE_API_LEGS_JOB, f"{ENVOY}/go.mod", ENVOY_GO_RACE_API_FILE)
  + go_test_events(RACE_API_LEGS_JOB, ENVOY_GO_RACE_API_FILE))
