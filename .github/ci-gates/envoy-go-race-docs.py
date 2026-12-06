# The document service's race step runs under .github/scripts/race_memory.py, which fails it with
# a log when the race binary's memory passes RACE_MEM_LIMIT_KB (the step's comment in
# ci-job-envoy-go-race-docs.yaml says why), and under the cleanup detector, so its line is shell
# assignments and a script, not a go command the simple form reduces.
# This job's exact memberships in shared Go-test exceptions, keyed by package/functions.
GO_TEST_STEPS = {
    ('github.com/sjawhar/envoy/internal/dispatch/docs', ('TestRenderReuseARandomisedEditStorm', 'TestRenderReuseAReplicaReplaysTheRoomsFormattingExactly')): frozenset({
        ('.github/workflows/ci-job-envoy-go-race-docs.yaml', 'Race-test the document service'),
    }),
}
# The lane's independent race expectation, not derived from the legs below.
RACE_LANE = {
    "envoy-go-race-docs": RaceJob("envoy-go-race-docs", "Race-test the document service", "60m",
                                (RacePackage("internal/dispatch/docs"),)),
}

# The leg placements and outside runners owned by this job. go_legs.module_entry
# joins these with the other owners and the module-wide policy in go-legs.yaml.
LEG_ENTRIES = {
    'packages/envoy': {
        # envoy-go-race-docs (job envoy-go-race-docs-legs): one package, internal/dispatch/docs, in
        # three legs, a group of its tests each; 1,430 s alone, and its longest test 491.6 s.
        # why: .github/ci-notes/ci-job-envoy-go-race-docs.md#why-the-document-services-tests-run-in-three-legs
        'envoy-go-race-docs': {
            1: [
                {
                    'internal/dispatch/docs': 1,
                },  # 444 s modelled
            ],
            2: [
                {
                    'internal/dispatch/docs': 2,
                },  # 444 s modelled
            ],
            3: [
                {
                    'internal/dispatch/docs': 3,
                },  # 444 s modelled
            ],
        },
    },
}
# Go's cleanup detector: at each collection the runtime reports a cleanup or a finalizer whose
# closure or argument reaches the object it is attached to. internal/dispatch/docs is the only
# package of the repository that registers a cleanup (runtime.AddCleanup in roomcursor.go and
# tree.go), so every run of its tests runs under it: envoy-go-race-docs' race run below, and the
# plain run of what the race build cannot run (race_impossible_script), and no job runs the
# package a third time for the detector alone.
CLEANUP_DETECTOR = "GODEBUG=checkfinalizers=1"
# GODEBUG is a GO* name outside ENV_ALLOWED wherever it is set, so the step is pinned whole.
RACE_DOCS_STEP = "Race-test the document service"
# The document service's legs: as the API's, with the memory sampler and the cleanup detector the
# one job carried. xargs runs a program and not a shell, so `env` is what carries the two
# variables to the sampler.
RACE_DOCS_LEGS_JOB = "envoy-go-race-docs-legs"
RACE_DOCS_SCRIPT = legs_script(ENVOY, "envoy-go-race-docs",
                               f"env {CLEANUP_DETECTOR} RACE_MEM_LIMIT_KB=8388608 "
                               "../../.github/scripts/race_memory.py "
                               "go test -json -race -count=1 -timeout 60m")
# Every step here is in the legs job of the file envoy-go-race-docs calls, whose id is not ci.yaml's, so each
# citation names that file, and the gate names ci.yaml as the file that holds the job of that id
# (`workflow=CI`): ci-ok reads the legs through that caller's result.
ENVOY_GO_RACE_DOCS_FILE = job_file("envoy-go-race-docs")
# The envoy_go_race_docs filter's gate: what job envoy-go-race-docs reads.
# The step runs in three legs (RACE_DOCS_LEGS_JOB), each over the group of the package's tests
# .github/go-legs/packages/envoy/internal/dispatch/docs.yaml gives it; the legs together run the
# package once, so what this Run claims is the package.
# why: .github/ci-notes/ci-job-envoy-go-race-docs.md#why-the-document-services-tests-run-in-three-legs
GATE = gate("envoy_go_race_docs", "envoy-go-race-docs", workflow=CI, runs=[ceiling_run(RACE_DOCS_LEGS_JOB, ENVOY_GO_RACE_DOCS_FILE)], exact=[
    pinned_step(RACE_DOCS_LEGS_JOB, RACE_DOCS_STEP, ENVOY, RACE_DOCS_SCRIPT, [
        (ENVOY, ["./internal/dispatch/docs/"], "go test -race -count=1 -timeout 60m ./internal/dispatch/docs/", {"race": True}),
    ], workflow=ENVOY_GO_RACE_DOCS_FILE),
], reads=reads(
    (".github/scripts/race_memory.py", f"{at(RACE_DOCS_LEGS_JOB, RACE_DOCS_STEP, ENVOY_GO_RACE_DOCS_FILE)} runs the package under it"),
    (GO_LEGS_SCRIPT, f"{at(RACE_DOCS_LEGS_JOB, RACE_DOCS_STEP, ENVOY_GO_RACE_DOCS_FILE)} runs it for the leg's group and package"),
    (GO_LEGS, f"{GO_LEGS_SCRIPT} reads the module's shared policy from it"),
    (f"{GO_LEGS_GROUPS}/**", f"{GO_LEGS_SCRIPT} reads the groups of a split package's tests from it"),
) + CI_SELF + job_self("envoy-go-race-docs") + ceiling_reads(RACE_DOCS_LEGS_JOB, ENVOY_GO_RACE_DOCS_FILE) + service_settings_reads(RACE_DOCS_LEGS_JOB, ENVOY_GO_RACE_DOCS_FILE)
  + setup_go(RACE_DOCS_LEGS_JOB, f"{ENVOY}/go.mod", ENVOY_GO_RACE_DOCS_FILE)
  + go_test_events(RACE_DOCS_LEGS_JOB, ENVOY_GO_RACE_DOCS_FILE))
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/dispatch/pmdoc/schema/**', "filter envoy_go_race_docs held packages/envoy/internal/dispatch/pmdoc/schema/** by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares"),
    Read('packages/envoy/internal/dispatch/pmdoc/testdata/**', "filter envoy_go_race_docs held packages/envoy/internal/dispatch/pmdoc/testdata/** by hand before the filters were computed: it selected 259 file(s) no other read of this gate declares"),
])
