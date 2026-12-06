FORCED_ORDER_TEST = "packages/envoy/scripts/forced-order.test.sh"
ENVOY_FORCED_ORDER_TEST_STEP = "Test forced-order.sh's refusals"
# Kept reads the last race leg's proof; spread/factors and the CPU inventory do not count it.
CPU_REPORT = {
    "jobs": (("envoy-go-race / envoy-go-race (leg 6)", "race-leg-six", None, False),),
    "bindings": {"FORCED_HARNESS": FORCED_ORDER_TEST},
    "direct_harness_steps": (
        (2, FORCED_ORDER_TEST, ENVOY_FORCED_ORDER_TEST_STEP),
    ),
}

# This job's exact memberships in shared Go-test exceptions, keyed by package/functions.
GO_TEST_STEPS = {
    ('github.com/sjawhar/envoy/internal/cipher/natscallout', ('TestACalloutStormAfterAServerRestartAdmitsEveryConnection',)): frozenset({
        ('.github/workflows/ci-job-envoy-go-race.yaml', 'Race-test delivery, the store, the bus, the listener, the registry store, the session cache, kvwatch, the NATS credentials, the NATS auth service, the sign-in code flow and the test NATS servers'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/natscallout', None): frozenset({
        ('.github/workflows/ci-job-envoy-go-race.yaml', 'Race-test delivery, the store, the bus, the listener, the registry store, the session cache, kvwatch, the NATS credentials, the NATS auth service, the sign-in code flow and the test NATS servers'),
    }),
    ('github.com/sjawhar/envoy/internal/testnats', None): frozenset({
        ('.github/workflows/ci-job-envoy-go-race.yaml', 'Race-test delivery, the store, the bus, the listener, the registry store, the session cache, kvwatch, the NATS credentials, the NATS auth service, the sign-in code flow and the test NATS servers'),
    }),
}
# The lane's independent race expectation, not derived from the legs below.
RACE_LANE = {
    "envoy-go-race": RaceJob(
        "envoy-go-race",
        "Race-test delivery, the store, the bus, the listener, the registry store, the session cache, kvwatch, the "
        "NATS credentials, the NATS auth service, the sign-in code flow and the test NATS servers",
        "30m", (RacePackage("internal/dispatch/delivery", tree=True), RacePackage("internal/dispatch/store", tree=True),
                RacePackage("internal/bus"), RacePackage("cmd/listener"), RacePackage("internal/store"),
                RacePackage("internal/session"), RacePackage("internal/kvwatch", tree=True),
                RacePackage("natscred"), RacePackage("internal/cipher/natscallout"), RacePackage("internal/oidc"),
                RacePackage("internal/testnats"))),
}

# The leg placements and outside runners owned by this job. go_legs.module_entry
# joins these with the other owners and the module-wide policy in go-legs.yaml.
LEG_ENTRIES = {
    'packages/envoy': {
        # envoy-go-race (.github/workflows/ci-job-envoy-go-race.yaml, job envoy-go-race-legs): under the
        # race detector, the independent packages of RACE_LANE above.
        'envoy-go-race': {
            # The listener, in two legs, a group of its tests each
            # (.github/go-legs/packages/envoy/cmd/listener.yaml, modelled 442 s a group): alone in one leg
            # it took 902 s, the lane's time.
            1: [
                {
                    'cmd/listener': 1,
                },
            ],
            2: [
                {
                    'cmd/listener': 2,
                },
            ],
            # The bus, the registry store, the session cache, kvwatch, the NATS credentials and the test
            # NATS servers. internal/testnats took 16 s alone under the detector on 8 CPUs (a build Job).
            3: [
                'internal/bus',  # 458 s
                'internal/store',  # 308 s
                'internal/session',  # 168 s
                'internal/kvwatch',  # 98 s
                'natscred',  # 32 s
                'internal/testnats',
                'internal/kvwatch/kvwatchtest',
            ],
            # Dispatch's delivery, with the packages under it and under the Dispatch store, beside the NATS
            # auth service and the sign-in code flow; the times beside them are their Elapsed in throwaway
            # run 46045787166, which ran these packages in two legs of their own. Delivery's time is its
            # serial tests' (435 s of its 488 s, its process using 0.09 of a core over them), so the
            # packages beside it share four cores that are mostly idle.
            4: [
                'internal/dispatch/delivery',  # 488 s
                'internal/cipher/natscallout',  # 219 s
                'internal/dispatch/store/storetest',  # 110 s
                'internal/oidc',  # 44 s
                'internal/dispatch/delivery/measures',  # 6 s
                'internal/dispatch/delivery/citebody',  # 1 s
                'internal/dispatch/delivery/deliveryseed',
                'internal/dispatch/delivery/deliverytest',
                'internal/dispatch/store/cmd/connections',
                'internal/dispatch/store/searchtest',
                'internal/dispatch/store/storetest/lockstep',
            ],
            # The Dispatch store, in two legs, a group of its tests each
            # (.github/go-legs/packages/envoy/internal/dispatch/store.yaml, modelled 295 s a group): whole,
            # beside delivery, it took 583-654 s in the 12 green merge groups of 2026-11-27 10:48Z-16:49Z,
            # the lane's time, and its serial tests took 362 s of its 630 s in run 46045787549. The last
            # leg also runs the forced-order steps, which run no leg's packages.
            5: [
                {
                    'internal/dispatch/store': 1,
                },
            ],
            6: [
                {
                    'internal/dispatch/store': 2,
                },
            ],
        },
    },
}
# The envoy steps, one per key, each with the packages it runs: one on the nats-server the
# workspace links ("", no -server, so a go.mod that moves to a version with no hooks fails the
# step), one on 2.15.3, which the clustered hub runs, and one on 2.10.29. cmd/listener's
# forced-order row holds dedupe.reset, which v2.15.1 and v2.15.3 hook and v2.10.29 has not
# (internal/testnats/hooks.go's missing: its purge takes the lock its update holds, so the order
# cannot happen there), where it would skip, and a package whose every forced-order test skipped
# fails forced-order.sh. So that package runs on the linked server and on 2.15.3, not on 2.10.29.
ENVOY_FORCED_ORDER_PKGS = {
    "": ["./internal/testnats/hooktest/", "./cmd/listener/"],
    "2.15.3": ["./internal/testnats/hooktest/", "./cmd/listener/"],
    "2.10.29": ["./internal/testnats/hooktest/"],
}
# The harness runs nine cases before envoy-go-race's forced-order steps: five refusals, a summary
# case, and three interleaved streams. The summary case runs go test -race in a temporary module
# against hooked nats-server v2.15.1 and checks that the log has no gotestsum summary.
# The three stream cases use a stand-in go for test -list and test -json, so none compiles tests.
ENVOY_FORCED_ORDER_TEST_PKGS = ["./internal/testnats/hooktest/skiponly/"]
ENVOY_RACE_JOB = "envoy-go-race"
ENVOY_RACE_FILE = job_file(ENVOY_RACE_JOB)
ENVOY_RACE_LEGS_JOB = "envoy-go-race-legs"
ENVOY_RACE_LEG_PACKAGES = go_legs.job_packages(ENVOY_LEGS[ENVOY_RACE_JOB])
ENVOY_RACE_STEP = RACE_JOBS[ENVOY_RACE_JOB].step
ENVOY_RACE_SCRIPT = legs_script(
    ENVOY, ENVOY_RACE_JOB,
    f"{gotestsum_prefix('envoy-race')} -count=1 -race -timeout {RACE_JOBS[ENVOY_RACE_JOB].timeout}")
# The lane's three jobs: each step's text and packages come from ENVOY_RACE_LANE, which the
# envoy-go unit legs and its plain companion are built from or held to too. No step is a plain
# go test line any more, and each gate pins its whole line: envoy-go-race's runs in the legs of
# envoy-go-race-legs, each over the packages `.github/ci-gates/envoy-go-race.py#LEG_ENTRIES` lists for it (ENVOY_RACE_SCRIPT,
# whose packages hold_envoy_legs holds to the lane's), the forced-order steps in the last leg;
# envoy-go-race-api's runs its package through database-skips.sh (RACE_API_SCRIPT), which counts
# that run's skips, and envoy-go-race-docs' runs the package under .github/scripts/race_memory.py
# (dispatch://INFRA-1085), so its gate pins that whole line while the lane table still names
# the package, which is what keeps it out of the unit legs. ci-ok reads envoy-go-race's legs
# through the result of ci.yaml's envoy-go-race, and no job of the file carries that id, so the
# gate names ci.yaml as the file that holds it (`workflow=CI`) and each citation names
# envoy-go-race-legs (ENVOY_RACE_FILE).
# The forced-order steps of the last leg.
ENVOY_FORCED_ORDER_RUNS, ENVOY_FORCED_ORDER_READS = forced_order_steps(
    ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_PKGS, ENVOY, workflow=ENVOY_RACE_FILE)
GATE = gate("envoy_go_race", "envoy-go-race", workflow=CI,
     runs=[ceiling_run(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE)]
     + [forced_order_run(ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_TEST_STEP, ENVOY, ENVOY_FORCED_ORDER_TEST_PKGS,
                         ENVOY_RACE_FILE)]
     + ENVOY_FORCED_ORDER_RUNS,
     exact=[
         # check-ci-filters.sh reduces only a one-line go test, so the legs' race step is pinned
         # whole: its packages come from .github/scripts/go_legs.py through xargs. The Run names
         # every package of every race leg, as LEG_ENTRIES lists them: each leg runs the step over
         # its own share, so the legs together compile and run those packages, each once.
         pinned_step(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_STEP, ENVOY, ENVOY_RACE_SCRIPT, [
             (ENVOY, [f"./{p}/" for p in ENVOY_RACE_LEG_PACKAGES],
              "go test -race over each race leg's packages of envoy-go-race.py's LEG_ENTRIES", {"race": True}),
         ], workflow=ENVOY_RACE_FILE),
     ],
     reads=CI_SELF + job_self("envoy-go-race") + ceiling_reads(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE) + service_settings_reads(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE)
     + reads((FORCED_ORDER_TEST, f"{at(ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_TEST_STEP, ENVOY_RACE_FILE)} runs it"),
             (GO_LEGS_SCRIPT, at(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_STEP, ENVOY_RACE_FILE)),
             (GO_LEGS, f"{GO_LEGS_SCRIPT} reads the module's shared policy from it"),
             (f"{GO_LEGS_GROUPS}/**", f"{GO_LEGS_SCRIPT} reads the groups of a split package's tests from "
                                      f"{GO_LEGS_GROUPS}/<module>/<package>.yaml, one per leg that runs a share of it "
                                      f"({at(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_STEP, ENVOY_RACE_FILE)}, cmd/listener)"))
     + forced_order_reads(ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_TEST_STEP, ENVOY_RACE_FILE)
     + ENVOY_FORCED_ORDER_READS
     + setup_go(ENVOY_RACE_LEGS_JOB, f"{ENVOY}/go.mod", ENVOY_RACE_FILE)
     + install_gotestsum(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE) + go_test_events(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE))
GATE = with_reads(GATE, [
    Read('packages/envoy/**', "envoy_go_race held packages/envoy/** by hand before the filters were computed. "
         "Leave out .md files: the job's tests read only the Markdown their //ci:reads lines name, "
         "including the Dispatch store's search corpus.", but=('**/*_test.go', '**/*.md')),
])
