# The envoy_go filter's gate: what job envoy-go reads. Its steps are in the jobs of the file it
# calls (ENVOY_GO_FILE): the unit step in the legs of envoy-go-legs, each over the packages
# .github/go-legs.yaml lists for it, and the job's other steps beside them in envoy-go-alone,
# envoy-go-race-impossible, envoy-go-skips and envoy-go-natslive; the job envoy-go itself only
# restates their result. So each citation names one of those jobs.
POSTGRES_JOBS = (ENVOY_LEGS_JOB, ENVOY_ALONE_JOB, ENVOY_RACE_IMPOSSIBLE_JOB, ENVOY_SKIPS_JOB, ENVOY_NATSLIVE_JOB)
LOOPBACK_SCRIPT = ".github/scripts/postgres-service-loopback.sh"
LOOPBACK_STEP = "Reach the service through the kernel at 127.0.0.1:5432"
PG_STAT_STATEMENTS_START = at(ENVOY_RACE_IMPOSSIBLE_JOB, PG_STAT_STATEMENTS_STEP, ENVOY_GO_FILE)
DEDICATED_POSTGRES_START = at(ENVOY_LEGS_JOB, DEDICATED_POSTGRES_STEP, ENVOY_GO_FILE)
LOOPBACK_STEPS = ", ".join([
    *(at(job, LOOPBACK_STEP, ENVOY_GO_FILE) for job in POSTGRES_JOBS),
    PG_STAT_STATEMENTS_START,
    DEDICATED_POSTGRES_START,
])
ROUNDTRIPS_SCRIPT = ".github/scripts/postgres-roundtrips.sh"
ROUNDTRIPS_START = "Time round trips to the idle service and start the round-trip probe"
ROUNDTRIPS_REPORT = "Report the round trips"
ROUNDTRIPS_STARTS = ", ".join(at(job, ROUNDTRIPS_START, ENVOY_GO_FILE) for job in POSTGRES_JOBS)
ROUNDTRIPS_REPORTS = ", ".join(at(job, ROUNDTRIPS_REPORT, ENVOY_GO_FILE) for job in POSTGRES_JOBS)

GATE = gate("envoy_go", "envoy-go", runs=[
    step_run(ENVOY_NATSLIVE_JOB, "Integration test envoy (a real NATS server, in the test process)",
             "go test ./internal/integration/ -timeout 300s -count=1", ENVOY, ["./internal/integration/"],
             workflow=ENVOY_GO_FILE),
    step_run(ENVOY_SKIPS_JOB, "Vet agentloop's live proof (no model call)", "go vet -tags modellive ./agentloop/", ENVOY,
             ["./agentloop/"], workflow=ENVOY_GO_FILE, tags="modellive", mode="vet"),
    step_run(ENVOY_SKIPS_JOB, "Vet agent-secrets' moto run (no moto)", "go vet -tags moto ./cmd/cipher/", ENVOY,
             ["./cmd/cipher/"], workflow=ENVOY_GO_FILE, tags="moto", mode="vet"),
    # One vet per identity provider left out of the build (cipher_no_<kind>), so a deployment that
    # ships without a provider still compiles: the registry's files are built behind those tags.
    *(step_run(ENVOY_SKIPS_JOB, f"Vet the build with no {kind} identity provider",
               f"go vet -tags cipher_no_{kind} ./cmd/cipherd/ ./cmd/cipher/ ./cmd/cipher-helper/ ./internal/cipher/... ./internal/cipherclient/...",
               ENVOY, ["./cmd/cipherd/", "./cmd/cipher/", "./cmd/cipher-helper/", "./internal/cipher/...", "./internal/cipherclient/..."],
               workflow=ENVOY_GO_FILE, tags=f"cipher_no_{kind}", mode="vet")
      for kind in ("kubernetes", "google", "github")),
    # ADOPTER_PACKAGES' tests, -v, after install-jj, in envoy-go-skips, built from the one list
    # that also puts the package with that job in the legs file (hold_envoy_legs).
    step_run(ENVOY_SKIPS_JOB, ADOPTER_STEP, ADOPTER_TEXT, ENVOY, ADOPTER_PKGS, workflow=ENVOY_GO_FILE),
    # Each job of the file with a Postgres service checks its ceiling in a step of its own.
    *[ceiling_run(job, ENVOY_GO_FILE) for job in POSTGRES_JOBS],
    script_run(ROUNDTRIPS_SCRIPT, 'go -C "$root/packages/envoy" build -o "$bin" ./internal/testpg/roundtrips',
               f"run by {ROUNDTRIPS_STARTS}; {ROUNDTRIPS_REPORTS} run the same script without building",
               ENVOY, ["./internal/testpg/roundtrips"], mode="build"),
], exact=[
    # One go test per package of the plain run the race lane cannot make (RACE_IMPOSSIBLE_*),
    # each selecting that package's own tests with -run: the rows that measure no time here, and
    # those that do alone, in envoy-go-alone. A package's PG_STAT_STATEMENTS_TESTS run on the Postgres
    # PG_STAT_STATEMENTS_STEP starts and routes. They are a go test of their own, as
    # race_impossible_script writes them, so a package all of whose rows run there has only that one.
    pinned_step(ENVOY_RACE_IMPOSSIBLE_JOB, RACE_IMPOSSIBLE_STEP, ENVOY, RACE_IMPOSSIBLE_SCRIPT, [
        (ENVOY, [f"./{under}"], f"go test -run of what the race build cannot run in ./{under}", {})
        for under, names in RACE_IMPOSSIBLE_PACKAGES.items() if names - pg_stat_statements_packages().get(under, set())
    ] + [
        (ENVOY, [f"./{under}"], f"go test -run of the tests of ./{under} that run on the Postgres "
                                f"{PG_STAT_STATEMENTS_START} starts and routes", {})
        for under in pg_stat_statements_packages()
    ], workflow=ENVOY_GO_FILE),
    pinned_step(ENVOY_ALONE_JOB, RACE_IMPOSSIBLE_ALONE_STEP, ENVOY, RACE_IMPOSSIBLE_ALONE_SCRIPT, [
        (ENVOY, [f"./{under}"], f"go test -run of what the race build cannot run in ./{under}, alone", {})
        for under in RACE_IMPOSSIBLE_ALONE_RUN
    ], workflow=ENVOY_GO_FILE),
    # The unit packages' rows whose bound is on time (UNIT_ALONE_TESTS), one go test -run per
    # package: the whole package compiles whichever tests the -run selects, so each Run is the
    # plain go test of its package.
    pinned_step(ENVOY_ALONE_JOB, UNIT_ALONE_STEP, ENVOY, UNIT_ALONE_SCRIPT, [
        (ENVOY, [f"./{package}/"], f"go test -parallel 1 -run of the rows of ./{package}/ whose bound is on time", {})
        for package in sorted(UNIT_ALONE_TESTS)
    ], workflow=ENVOY_GO_FILE),
    # The counter's test: its controls run database-skips.sh on DATABASE_SKIPS_TEST_PKGS, one
    # at a time, from packages/envoy (and the API package once more from a temporary checkout
    # of the same commit, which compiles the same files). Each run's -run moves no closure -
    # the whole package compiles whichever tests it selects - so each Run is the plain go test
    # of its package, which is why this job reads everything the API's tests read.
    pinned_step(ENVOY_SKIPS_JOB, DATABASE_SKIPS_TEST_STEP, ".", DATABASE_SKIPS_TEST, [
        (ENVOY, DATABASE_SKIPS_TEST_PKGS,
         "packages/envoy/scripts/database-skips.test.sh's runs of the counter on each package", {}),
    ], workflow=ENVOY_GO_FILE),
    # The lister gives the unit wrapper the shared packages, including any unlisted packages
    # leg 5 runs, and leg 3 also runs each dedicated package on its own server.
    # Both kinds use the skip counter with the same flags, so the broker's table is counted.
    # check-ci-filters.sh reduces only a one-line go test, so the step is pinned whole; its Runs
    # name ENVOY_SHARED_PACKAGES (including unlisted packages) and each of ENVOY_DEDICATED_PACKAGES,
    # not the superset ./...: the module but the race lane's packages other than those whose
    # skips the legs count and those ENVOY_RACE_AND_PLAIN names (the auth
    # service's natscallout and the test NATS servers run in a leg too),
    # internal/integration, which the integration step tests, the text checks, which the
    # text-check job runs, and the architecture-note and spec-file packages and
    # LISTENERWIRE_PACKAGES (listenerwire and internal/wirecheck), which envoy-go-build runs. A Run
    # saying more would credit this job with tests other jobs run, and the closure of ./... would
    # put their test files and the files only those tests read on this job's filter, so a change to
    # one of them would start a job that does not run the test it touches.
    # Its --skip takes WEB_FIXTURE_TESTS out of this step: without `--check`
    # TestWebDisplayFixture writes the committed web display fixture rather than checking it,
    # so a second run here asks nothing and can only pass, and
    # TestTheWebFixtureFindsItsFilesFromAnyDirectory stats that same file, a read this job
    # need not carry; the fixture step of envoy-go-build runs both, with the check that
    # makes the first a requirement. It also takes the backend count's tests of cmd/cipher
    # and internal/cipher/api out (BACKEND_COUNT_TESTS), which envoy-go-skips' backend count runs
    # in the same build and environment, and the rows whose bound is on time (UNIT_ALONE_TESTS),
    # which envoy-go-alone runs. The tests stay compiled into this step's binary, which is what a
    # skipped test is.
    pinned_step(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY, UNIT_TEST_SCRIPT, [
        (ENVOY, [f"./{p}/" for p in ENVOY_SHARED_PACKAGES],
         f"database-skips.sh --count-table's go test -json -timeout {UNIT_TEST_TIMEOUT} over each unit leg's "
         f"shared packages of {GO_LEGS}", {}),
        *((ENVOY, [f"./{p}/"], f"leg 3's separate database-skips.sh run of ./{p}/", {})
          for p in ENVOY_DEDICATED_PACKAGES),
    ], workflow=ENVOY_GO_FILE),
    pinned_step(ENVOY_LEGS_JOB, DEDICATED_POSTGRES_STEP, ".",
                DEDICATED_POSTGRES_SCRIPT + ' start "${{ job.services.postgres.id }}"', [],
                workflow=ENVOY_GO_FILE),
    pinned_step(ENVOY_LEGS_JOB, "leg-round-trip-probe", ".",
                DEDICATED_POSTGRES_SCRIPT + ' probe ${{ matrix.leg }} "${{ job.services.postgres.id }}"', [],
                workflow=ENVOY_GO_FILE),
    # Only what the natslive tag adds, one package at a time: the rig's own matrix, the one
    # test of internal/bus that needs a real server image, the auth service's check that the
    # deployed server lets an empty allow list through, which its guard refuses, and the edge
    # listener's grant and start under its rendered user. The rest of internal/testnats runs in a
    # unit leg and in envoy-go-race; the rest of internal/bus runs in envoy-go-race, and the rest of
    # internal/cipher/natscallout there and in a unit leg, since the unit legs leave the race
    # lane's packages out but those whose skips they count and those ENVOY_RACE_AND_PLAIN names,
    # and the envoy_go entry of TAG_RUNS, one entry per step, checks the testnats half alone.
    pinned_step(ENVOY_NATSLIVE_JOB, NATS_MATRIX_STEP, ENVOY, NATS_MATRIX_SCRIPT, [
        (ENVOY, ["./internal/testnats/"], "go test -tags natslive ./internal/testnats/", {"tags": "natslive"}),
        (ENVOY, ["./internal/bus/"], "go test -tags natslive ./internal/bus/", {"tags": "natslive"}),
        (ENVOY, ["./internal/cipher/natscallout/"], "go test -tags natslive ./internal/cipher/natscallout/", {"tags": "natslive"}),
        (ENVOY, ["./natsgrant/"], "go test -tags natslive ./natsgrant/", {"tags": "natslive"}),
        (ENVOY, ["./cmd/listener/"], "go test -tags natslive ./cmd/listener/", {"tags": "natslive"}),
    ], workflow=ENVOY_GO_FILE),
], reads=reads(
    (".github/actions/pull-test-images/**", at(ENVOY_LEGS_JOB, "Pull test container images", ENVOY_GO_FILE)),
    (TAGGED_TESTS, f"{at(ENVOY_NATSLIVE_JOB, NATS_MATRIX_STEP, ENVOY_GO_FILE)} takes its -run from it"),
    (ROUNDTRIPS_SCRIPT, f"run by {ROUNDTRIPS_STARTS} and {ROUNDTRIPS_REPORTS}"),
    (DEDICATED_POSTGRES_SCRIPT, f"run by {DEDICATED_POSTGRES_START} and {at(ENVOY_LEGS_JOB, ROUNDTRIPS_START, ENVOY_GO_FILE)}"),
    (LOOPBACK_SCRIPT, f"run by {LOOPBACK_STEPS}"),
    (".github/scripts/postgres-service-address.sh",
     f"{ROUNDTRIPS_SCRIPT} runs it in {ROUNDTRIPS_STARTS}; {LOOPBACK_SCRIPT} runs it in {LOOPBACK_STEPS}"),
    (DATABASE_SKIPS_SCRIPT, f"{at(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY_GO_FILE)} runs it, and "
                            f"{at(ENVOY_SKIPS_JOB, DATABASE_SKIPS_TEST_STEP, ENVOY_GO_FILE)} runs it and copies it"),
    (UNIT_LEG_WRAPPER, f"{at(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY_GO_FILE)} runs it"),
    (DATABASE_SKIPS_TEST, f"{at(ENVOY_SKIPS_JOB, DATABASE_SKIPS_TEST_STEP, ENVOY_GO_FILE)} runs it"),
    (GO_LEGS_SCRIPT, f"{at(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY_GO_FILE)} and {DEDICATED_POSTGRES_SCRIPT} run it"),
    (GO_LEGS, f"{GO_LEGS_SCRIPT} reads the shared and dedicated packages from it"),
    (".github/scripts/go-cpu-exec.py",
     f"{ENVOY_GO_FILE}'s env hands it to every go test of the file's jobs as GOFLAGS' -exec, so each test "
     f"binary of {at(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY_GO_FILE)} and of every other go test there runs through it"),
    (".github/actions/go-test-events-check/**", at(ENVOY_LEGS_JOB, "Check the job kept go test events", ENVOY_GO_FILE)),
) + go_cpu_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE)
  + ceiling_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE) + service_settings_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE)
  + ceiling_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE, step=DEDICATED_POSTGRES_STEP)
  + service_settings_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE, step=DEDICATED_POSTGRES_STEP)
  + install_jj(ENVOY_SKIPS_JOB, ENVOY_GO_FILE)
  + setup_go(ENVOY_LEGS_JOB, f"{ENVOY}/go.mod", ENVOY_GO_FILE) + bun_job(ENVOY_LEGS_JOB, ENVOY_GO_FILE)
  + go_test_events(ENVOY_LEGS_JOB, ENVOY_GO_FILE)
  + install_model_tools(ENVOY_LEGS_JOB, ENVOY_GO_FILE)
  + [read for job in (ENVOY_ALONE_JOB, ENVOY_RACE_IMPOSSIBLE_JOB, ENVOY_SKIPS_JOB, ENVOY_NATSLIVE_JOB)
     for read in install_gotestsum(job, ENVOY_GO_FILE) + go_test_events(job, ENVOY_GO_FILE)])
GATE = with_reads(GATE, [
    Read('packages/envoy/**', "filter envoy_go held packages/envoy/** by hand before the filters were computed: it selected 728 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
# envoy-go-natslive's tag step passes -run, and this job's own unit legs run the package's untagged
# tests, so the entry pairs envoy_go with itself (ci_job_reads.py's docstring says why such an entry
# is kept).
TAG_RUNS = [
    TagRun("envoy_go", ENVOY_NATSLIVE_JOB, NATS_MATRIX_STEP, "envoy_go", "envoy-go",
           f"envoy-go's own \"{UNIT_TEST_STEP}\" runs ./internal/testnats's untagged tests in a unit leg",
           ENVOY_GO_FILE),
]
