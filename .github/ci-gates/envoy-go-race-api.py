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
    (GO_LEGS, f"{GO_LEGS_SCRIPT} reads each leg's packages from it"),
    (f"{GO_LEGS_GROUPS}/**", f"{GO_LEGS_SCRIPT} reads the groups of a split package's tests from it"),
    (f"{DAEMON}/docker/worker.Dockerfile", f"{at(RACE_API_LEGS_JOB, RACE_API_CLIENT_STEP, ENVOY_GO_RACE_API_FILE)} reads its "
                                           f"ARG PGDG_KEY_SHA256, the SHA-256 it holds apt.postgresql.org's signing key to, "
                                           f"before apt reads one index that key signs"),
) + CI_SELF + job_self("envoy-go-race-api") + ceiling_reads(RACE_API_LEGS_JOB, ENVOY_GO_RACE_API_FILE) + service_settings_reads(RACE_API_LEGS_JOB, ENVOY_GO_RACE_API_FILE)
  + setup_go(RACE_API_LEGS_JOB, f"{ENVOY}/go.mod", ENVOY_GO_RACE_API_FILE)
  + go_test_events(RACE_API_LEGS_JOB, ENVOY_GO_RACE_API_FILE))
