# The legs are balanced from measured times: a leg takes as long as its longest package, or as
# its packages' sum over the runner's four cores when that is longer, and go test starts its
# packages in the order they are given, so each leg lists its longest first. The daemon's times
# beside its packages are the medians of the four green merge groups after the Postgres service ran
# with crash
# safety off (#5515, 2026-11-25 14:32Z-16:27Z: runs 45634905903, 45640650357, 45646796488 and
# 45651378097, daemon-go jobs 139278625735, 139299288707, 139321421329, 139337574002 and
# daemon-go-race jobs 139278625746, 139299288812, 139321421627, 139337574008); a package with none
# ran under a second or has no test. internal/ghroute had run in no merge group when it was listed,
# so its time is one pull-request run's, 45683245721 (daemon-go job 139449902589).
# internal/testenvoy had run in no merge group when it was listed, so its time is one pull-request
# run's, 46655994905 (daemon-go job 142675319216), which printed
# `ok github.com/sjawhar/legion/daemon/internal/testenvoy 7.603s`.
# Rebalance from the times the legs' own runs print, `ok <package> <seconds>s`.
# why: .github/ci-notes/ci-job-daemon-go.md#why-the-daemons-tests-run-in-legs

# The leg placements and outside runners owned by this job. go_legs.module_entry
# joins these with the other owners and the module-wide policy in go-legs.yaml.
LEG_ENTRIES = {
    'packages/daemon': {
        # daemon-go (.github/workflows/ci-job-daemon-go.yaml, job daemon-go-legs): plain, every package
        # but the race step's and the text checks, in three legs. The step's packages compete for two
        # things on a runner: its four cores and its one Postgres service. cmd/legion keeps about 2.4
        # cores busy once its tests run beside each other (#5514); internal/store, internal/workspace,
        # internal/admit, internal/api and internal/workflow mostly wait on Postgres. Leg 1 is cmd/legion
        # with three packages that need neither: alone there it took 194.5 s, against 421.1 s beside
        # internal/store (runs 45737777272 and 45731654069). Leg 2 is internal/store, whose Postgres work
        # took 407.4 s beside the other Postgres packages and a median 274 s beside three, with the small
        # packages and the steps that run no leg's packages (the race-impossible tests, the forced-order
        # tests and the Stage 1 proof), and the step that runs internal/ompsessions' left-setting test by
        # name, which ci_job_reads.py holds to this leg. Leg 3 is the rest, with the stamped shape gate,
        # which runs internal/api's two shape tests in the leg that runs that package; internal/workspace the
        # longest, about 874 s of package time over four cores. Its times are not the four groups' above:
        # they are the medians of the last ten green merge groups that ran these legs (2026-11-25
        # 20:27Z-22:55Z: runs 45695186634, 45696132960, 45700055287, 45700222985, 45708557702,
        # 45711933885, 45712646870, 45713803817, 45715584525 and 45717072988), internal/runtime/sandbox's
        # of the seven since its tests run in parallel (#5507).
        'daemon-go': {
            1: [
                'cmd/legion',  # 432 s
                'internal/leakguard',  # 54 s
                'internal/record',  # 25 s
                'internal/repocache',  # 20 s
            ],
            2: [
                'internal/store',  # 274 s
                'internal/cipher',  # 9 s
                'internal/procgroup',  # 9 s
                'internal/natsauth',  # 9 s
                'internal/claudebridge',  # 8 s
                'internal/pause',  # 8 s
                'internal/appauth',  # 8 s
                'internal/podsafety',  # 7 s
                'internal/ompsessions',  # 3 s
                'internal/fixtureenv',  # 2 s
                'internal/blockers',  # 2 s
                'internal/rolefile',  # 2 s
                'internal/testpg/testdb',  # 2 s
                'internal/ghroute',  # 2 s
                'internal/testpg',  # 1 s
                'internal/projection',  # 1 s
                'internal/config',
                'internal/ghroute/ghroutetest',
                'internal/ghconfig',
                'internal/dispatch',
                'internal/issuelock',
                'internal/prompts',
                'internal/termsafe',
                'internal/bootprobe',
                'internal/testtmp',
                'internal/redact',
                'internal/fleetalert',
                'internal/timewords',
                'internal/runtime',
                'internal/registry',
                'internal/store/storetext',
                'internal/testwait',
                'internal/notify',
                'internal/runtime/shellprefix',
                'internal/ghbranch',
                'internal/controller',
                'internal/runtime/workerbin',
                'internal/execfile',
                'internal/githubrest',
                'internal/testfifo',
                'internal/testbin',
                'internal/backoff',
                'internal/clock/clocktest',
                'internal/experiment',
                'internal/ompdirs',
                'internal/omplaunch',
                'internal/store/migrations',
                'internal/plan',
                'internal/runtime/fake',
                'internal/credential',
                'internal/lookpath',
                'internal/ghrepo',
                'internal/claim',
                'internal/claudelaunch',
                'internal/envlisting',
                'internal/phase',
                'internal/testport',
                'internal/reviewround',
                'internal/promptrefs',
                'internal/volumestat',
                'internal/programbound',
                'internal/testkernel',
                'internal/wait',
                'internal/wakepace',
                'internal/testgolden',
                'internal/apifixture',
                'internal/capabilities/capabilitiestest',
                'internal/clock',
                'internal/fixturegit',
                'internal/githubtest',
                'internal/leakguard/leakguardtest',
                'internal/pods',
                'internal/runtime/sandbox/rolegitconfig',
                'internal/stateevent',
                'internal/supervise/supervisetest',
                'internal/testbinary',
                'internal/testbuild',
                'internal/testdoc',
                'internal/testlog',
                'internal/testnkeys',
                'internal/testtypes',
                'internal/tlsalert',
                'internal/treelifecycle',
                'internal/signals',
                'internal/yamlerr',
                'internal/repocache/fakegcs',
                'internal/repocache/fakegcs/cmd/fakegcs',
                'internal/subreaper',
                'internal/startwalk',
                'internal/notify/publishcapture',
                'internal/notify/publishfixture',
            ],
            3: [
                'internal/workspace',  # 176 s
                'internal/runtime/sandbox',  # 156 s
                'internal/workflow',  # 156 s
                'internal/admit',  # 129 s
                'internal/api',  # 84 s
                'internal/runtime/tmux',  # 38 s
                'internal/classify',  # 38 s
                'internal/testnats',  # 28 s
                'internal/supervise',  # 13 s
                'internal/shim',  # 12 s
                'internal/memoryguard',  # 12 s
                'internal/modeltoken',  # 11 s
                'internal/stream',  # 11 s
                'internal/capabilities',  # 10 s
                'internal/testenvoy',  # 8 s
            ],
        },
        # daemon-go-race (job daemon-go-race-legs): under the race detector, the five packages
        # DAEMON_RACE_PACKAGES below says why. internal/daemon runs in three
        # legs, a group of its tests each (.github/go-legs/packages/daemon/internal/daemon.yaml), since
        # one leg of it alone was the job's time; the four others are leg 4, whose time is
        # internal/launcher's.
        'daemon-go-race': {
            1: [
                {
                    'internal/daemon': 1,
                },  # 537 s whole; 293, 260 and 218 s a group in run 45678673783
            ],
            2: [
                {
                    'internal/daemon': 2,
                },
            ],
            3: [
                {
                    'internal/daemon': 3,
                },
            ],
            4: [
                'internal/launcher',  # 306 s
                'internal/intake',  # 235 s
                'internal/sessionproxy',  # 8 s
                'internal/shimwire',  # 2 s
            ],
        },
        # The leg that runs a package no place names: daemon-go's last.
        'unlisted': 'daemon-go',
    },
}
# The daemon steps: one on the linked version and one on 2.15.3, which the clustered hub runs; the
# daemon refuses 2.10.29 (natsversion.Refusal).
DAEMON_FORCED_ORDER_PKGS = {"": ["./internal/testnats/"], "2.15.3": ["./internal/testnats/"]}
# The packages daemon-go's race step runs, and which its plain step therefore leaves out, each
# for state its product code shares across goroutines. internal/daemon: the outbox's lane registry,
# lease renewal and held clock, which share state with the intake's commit hooks and the API.
# internal/sessionproxy, and internal/launcher, which wires it: the accept loop, copy pairs, pair
# tracking and bounded drain. internal/intake: the consumers' goroutines (Run's, one per durable
# consumer, and Lag's, one per consumer read) and the lock they take (Consumers.mu). Its consumers
# share one handle on the notification stream, and nats.go's Info writes a handle's cached info
# under no lock while Lag's read of the oldest waiting message (GetMsg) reads it, so each read of
# the stream's info, DispatchTarget's and createConsumer's, goes through a handle of its own. That
# race is what this list now guards: under the detector,
# TestEachReadOfTheStreamsInfoBesideALagReadGoesThroughAHandleOfItsOwn fails when either read is
# put back on the shared handle, and a run without the detector passes it.
# internal/shimwire: the shim's two pumps, the goroutines internal/shim reads the daemon's stream
# and the wrapped process's stdout on, share the dedupe's delivery record under Dedupe.mu, and a
# Writer writes each frame whole while the frame holds the writer's slot (Writer.slot). Under the
# detector, TestTheDedupeIsSafeForTheShimsTwoPumps fails when the dedupe's lock is taken out, and a
# run without the detector passes it.
# One list: every daemon-go step text below is built from it, and check-ci-filters.sh fails when a
# step in ci-job-daemon-go.yaml differs from the text built here, so the steps cannot name different
# sets. internal/record is not among them: its product code starts no goroutine and uses no sync,
# so the detector has nothing of the package to find there. Its own tests do start goroutines, and
# the cover the detector gave those is what this trade gives up. The plain steps leave out one more
# package than the race steps run, the text checks, which are the text-check job's.
DAEMON_RACE_PACKAGES = ["internal/daemon", "internal/sessionproxy", "internal/launcher", "internal/intake",
                        "internal/shimwire"]
DAEMON_RACE_STEP = "Test the concurrent packages under the race detector"
DAEMON_PLAIN_STEP = "Test the Go daemon"

# daemon-go's tests run in legs. `.github/ci-gates/daemon-go.py#LEG_ENTRIES` lists the packages each
# leg runs, and each leg's go test step pipes them from .github/scripts/go_legs.py, which first
# holds the placements to `go list ./...`: every package of the module in exactly one leg, or in `elsewhere`, the text
# checks. The legs of a kind are one matrix job of ci-job-daemon-go.yaml, daemon-go-legs for the
# plain step and daemon-go-race-legs for the race step, every leg with that step's one text, so
# the mode (-race, -skip, -timeout) is the step's and no leg's own. DAEMON_PLAIN_JOB and
# DAEMON_RACE_JOB name the two kinds' keys in LEG_ENTRIES; ci-ok reads every leg through
# ci.yaml's daemon-go.
# why: .github/ci-notes/ci-job-daemon-go.md#why-the-daemons-tests-run-in-legs
DAEMON_PLAIN_JOB = "daemon-go"
DAEMON_RACE_JOB = "daemon-go-race"
DAEMON_PLAIN_LEGS_JOB = "daemon-go-legs"
DAEMON_RACE_LEGS_JOB = "daemon-go-race-legs"
DAEMON_LEGS = go_legs.module_entry(DAEMON, Path(GO_LEGS))
# The packages the daemon's plain legs run, a package no place names among them (leg_run_packages),
# read from the module's own `go list ./...` rather than from the file, so a gate's Run over them
# covers a new package's test files before anyone lists it.
DAEMON_PLAIN_PACKAGES = leg_run_packages(DAEMON_LEGS, DAEMON_PLAIN_JOB, go_legs.go_packages(DAEMON))
DAEMON_RACE_LEG_PACKAGES = go_legs.job_packages(DAEMON_LEGS[DAEMON_RACE_JOB])
# ---------------------------------------------------------------- the session client under left settings
# internal/ompsessions' test of the session client under each setting another client can leave on
# a server connection, `packages/daemon/internal/ompsessions/left_test.go#TestTheClientHoldsUnderEveryLeftSetting`:
# it starts a PostgreSQL 16 server and a PgBouncer in front of it with docker, from two images
# the daemon-go plain legs pull first: the pull step every plain leg runs pulls the PgBouncer one
# (`packages/daemon/internal/ompsessions/searchpath_test.go#PoolImage`), and a pull step of its own
# in the one leg that runs this test pulls the PostgreSQL 16 one
# (`packages/daemon/internal/ompsessions/searchpath_test.go#Postgres16Image`). It reads no
# LEGION_TEST_* variable. The verbose step prints the summary line, which counts each server's
# cases and the client's logged statements. The plain legs' standard-quiet format keeps passing
# output in the events file but not in the job log. Using the verbose format there would print
# every test of every package it runs. The plain step skips this test by name, so it runs once per run of
# the router. The step runs in the plain leg that runs its package (SESSION_CLIENT_LEFT_LEG), so
# its build is the test build that leg's plain step compiled, and it reads nothing that step does
# not read.
# Both step texts are built from this one list, and check-ci-filters.sh pins each step's whole
# script, so the -skip and the -run cannot come to name different tests.
SESSION_CLIENT_LEFT_TESTS = ["TestTheClientHoldsUnderEveryLeftSetting"]
SESSION_CLIENT_LEFT_PACKAGE = "internal/ompsessions"
SESSION_CLIENT_LEFT_SOURCE = f"{DAEMON}/{SESSION_CLIENT_LEFT_PACKAGE}"
# The leg the step's `if:` names, `matrix.leg == 2`, as the PostgreSQL 16 pull step's does: a move
# of the step changes all three.
SESSION_CLIENT_LEFT_LEG = "2"
SESSION_CLIENT_LEFT_STEP = "Test the session client under left settings"
SESSION_CLIENT_LEFT_PATTERN = names_pattern(SESSION_CLIENT_LEFT_TESTS)
# The 10-minute -timeout is Go's own default written out, so the job's timeout-minutes counts it.
SESSION_CLIENT_LEFT_SCRIPT = (f"{gotestsum_prefix('session-client-left-settings', verbose=True)} "
                              f"-count=1 -v -timeout 10m -run {SESSION_CLIENT_LEFT_PATTERN} ./{SESSION_CLIENT_LEFT_PACKAGE}/")
# The plain legs' step skips both lists' tests, the supervise table's pins and the session client's
# left-setting test, as one anchored pattern of their names, sorted as each list's own pattern is.
DAEMON_PLAIN_SKIP = names_pattern(SUPERVISE_TABLE_TESTS + SESSION_CLIENT_LEFT_TESTS)
DAEMON_PLAIN_SCRIPT = legs_script(DAEMON, DAEMON_PLAIN_JOB,
                                  f"{gotestsum_prefix('daemon-unit')} -count=1 -timeout 15m -skip {DAEMON_PLAIN_SKIP}")
DAEMON_RACE_SCRIPT = legs_script(DAEMON, DAEMON_RACE_JOB,
                                 f"{gotestsum_prefix('daemon-race')} -count=1 -race -timeout 30m -skip {PLUGIN_PACK_PATTERN}")
# daemon-go's plain run of what its race step's packages hold that the race build cannot run: the
# race step runs those packages and the plain step leaves them out, so without this step such a
# test runs in no step of daemon-go. The first is internal/launcher's call-graph walk, under
# `//go:build !race`, which loads the launcher's whole program from source and builds its call
# graph twice. Built from the race step's own package list and the source, as the envoy step,
# `.github/ci-gates/envoy-go.py#RACE_IMPOSSIBLE_SCRIPT`, is, so a test added under
# `//go:build !race` or behind raceEnabled in one of those packages
# changes this text and ci-job-daemon-go.yaml stops matching it.
DAEMON_RACE_IMPOSSIBLE_STEP = "Test what the race build cannot run"
DAEMON_RACE_IMPOSSIBLE_PACKAGES = race_impossible_tests(DAEMON, daemon_race_packages())
DAEMON_RACE_IMPOSSIBLE_SCRIPT = race_impossible_script(DAEMON_RACE_IMPOSSIBLE_PACKAGES)
# daemon-go's second run of internal/api's shape gate, stamped with HEAD's contract entries in
# main's merge order (scripts/daemon-contract-order.sh), in two steps. The first,
# DAEMON_CONTRACT_ORDER_STEP, fetches the history that script reads and writes the stamp as its
# output; the gate, DAEMON_STAMPED_GATE_STEP, is one go test of the gate's two tests linked with
# that output. The gate is one line because go-test-step-expansion.py's step reader refuses a
# step whose $(…) call is not of go-tagged-tests.sh. -ldflags and -run are no form
# check-ci-filters.sh reduces, so the gate step's whole script is pinned.
DAEMON_CONTRACT_ORDER_STEP = "Stamp HEAD's contract entries in main's merge order"
DAEMON_STAMPED_GATE_STEP = "Test the shape gate in main's merge order"
DAEMON_STAMPED_GATE_SCRIPT = (
    f"{gotestsum_prefix('shape-gate-merge-order')} -count=1 -timeout 1m ./internal/api/ "
    "\"-ldflags=-X=github.com/sjawhar/legion/daemon/internal/api.contractOrder=${{ steps.contract-order.outputs.stamp }}\" "
    "-run '^(TestEveryAnswerAtEveryContractIsTheShapeItsRecordDescribes|TestTheRecordSetIsOneRecordPerAnswerPerContract)$'")
# The Go daemon's own suite, in a file of its own (.github/workflows/ci-job-daemon-go.yaml):
# the plain step over every package of the module but the five concurrent ones and the text
# checks, and the Stage 1 proof, which builds ./cmd/legion and boots it, in the legs of its job
# daemon-go-legs, and the race step over those five in the legs of its job daemon-go-race-legs,
# every leg at the same time (`.github/ci-gates/daemon-go.py#LEG_ENTRIES` lists each leg's packages). ci-ok reads the legs
# through the result of ci.yaml's daemon-go, which calls the file, so one gate holds all of it, and
# names ci.yaml as the file that holds the job of that id (`workflow=CI`). The filter is
# daemon_go_tests, the list that already stood for exactly this closure while it was aliased
# into the test filter and gated nothing of its own. The tests
# the race step does not run are the plugin-pack job's (PLUGIN_PACK_TESTS), whose gate is
# plugin-pack.py: with them goes the Bun install, which no other test of this module needs, and with
# that the lockfile and the workspace manifests, and with them skills/ and the prepack script
# that stages each plugin's partition of it, which no other test of this module reads.
# The plain step leaves three tests out as well. Two are internal/supervise's table pins
# (SUPERVISE_TABLE_TESTS), which the text-check job runs by name: they read that package's
# source and the source of everything it imports, which their type-checker reads from source
# too (`packages/daemon/internal/supervise/table_test.go#importer.ForCompiler`) and which of this repository
# is packages/daemon's own packages, so no read leaves this job with them. The third is
# internal/ompsessions' left-setting test (SESSION_CLIENT_LEFT_TESTS), which a step of its own in
# plain leg 2 runs by name with -v, so that its summary line reaches the log: the step runs the
# package the plain step runs there, and starts its servers from PgBouncer, which the plain legs'
# pull step pulls, and PostgreSQL 16, which a pull step of leg 2 alone pulls, so no read leaves
# this gate with it.
# Every step here is in a job of the file daemon-go calls whose id is not ci.yaml's, so each
# citation names that file (DAEMON_FILE).
DAEMON_FILE = job_file("daemon-go")
# The pull every plain leg runs of the images their tests start, PostgreSQL 16 apart, which leg 2
# pulls in a step of its own; the reads below cite both.
DAEMON_PULL_STEP = "Pull the NATS and PgBouncer test container images"
# The forced-order steps of plain leg 2.
DAEMON_FORCED_ORDER_RUNS, DAEMON_FORCED_ORDER_READS = forced_order_steps(
    DAEMON_PLAIN_LEGS_JOB, DAEMON_FORCED_ORDER_PKGS, DAEMON, of="of the daemon ", workflow=DAEMON_FILE)
GATE = gate("daemon_go_tests", "daemon-go", workflow=CI, runs=[
    script_run("scripts/e2e/stage1-skeleton.sh", 'go build -o "$work/legion" ./cmd/legion',
               at(DAEMON_PLAIN_LEGS_JOB, "Stage 1 live proof", DAEMON_FILE), DAEMON, ["./cmd/legion"], mode="build"),
    *DAEMON_FORCED_ORDER_RUNS,
    # The race legs size their Postgres for the Dispatch processes internal/daemon's
    # scratch-Dispatch tests start.
    ceiling_run(DAEMON_RACE_LEGS_JOB, DAEMON_FILE),
], exact=[
    # check-ci-filters.sh reduces only a one-line go test, so each legs step's whole script is
    # pinned, as the envoy-go unit step's is: its packages come from .github/scripts/go_legs.py
    # through xargs, and it carries a -skip besides, neither of which is a form that check
    # reduces. Each Run names every package the legs of its kind run: the race Run the packages
    # LEG_ENTRIES lists in them, and the plain Run those it lists in the plain legs and each
    # package `go list ./...` prints that no place names, which the last plain leg, the job
    # `unlisted` names, runs (DAEMON_PLAIN_PACKAGES, from leg_run_packages), so a change to only
    # such a package's test files starts this job. Each leg runs the step over its own share, so
    # the legs together compile and run those packages, each once. What a leg compiles is every
    # test file of every package it runs, the
    # skipped tests' included: -skip leaves a test out of the run, never out of the build, so the
    # closure here is the step's whole closure and only those tests' own reads (the plugin-pack
    # gate, plugin-pack.py beside this file) leave this gate. The plain Run names the packages
    # the legs run rather than the superset ./...: the race Run claims the five packages the
    # plain legs leave out, which are this gate's own, while the text checks are the text-check
    # job's, and a Run saying ./... would keep what only their tests read - docs/kubernetes.md -
    # on this job's filter. Only they read it: the way back checks in internal/daemon, which a
    # race leg runs, read upgrade_way_back_extract.txt and
    # upgrade_architect_entry_way_back_extract.txt beside them instead, and internal/textcheck's
    # way_back_doc_test.go holds those copies to the guide.
    pinned_step(DAEMON_PLAIN_LEGS_JOB, DAEMON_PLAIN_STEP, DAEMON, DAEMON_PLAIN_SCRIPT, [
        (DAEMON, [f"./{p}/" for p in DAEMON_PLAIN_PACKAGES],
         "go test over each plain leg's packages of daemon-go.py's LEG_ENTRIES, the supervise table's two pure pins and the "
         f"session client's left-setting test skipped by name",
         {}),
    ], workflow=DAEMON_FILE),
    pinned_step(DAEMON_RACE_LEGS_JOB, DAEMON_RACE_STEP, DAEMON, DAEMON_RACE_SCRIPT, [
        (DAEMON, [f"./{p}/" for p in DAEMON_RACE_LEG_PACKAGES],
         "go test -race over each race leg's packages of daemon-go.py's LEG_ENTRIES, the plugin-pack tests skipped by name",
         {"race": True}),
    ], workflow=DAEMON_FILE),
    pinned_step(DAEMON_PLAIN_LEGS_JOB, DAEMON_RACE_IMPOSSIBLE_STEP, DAEMON, DAEMON_RACE_IMPOSSIBLE_SCRIPT, [
        (DAEMON, [f"./{under}"], f"go test -run of what the race build cannot run in ./{under}", {})
        for under in DAEMON_RACE_IMPOSSIBLE_PACKAGES
    ], workflow=DAEMON_FILE),
    # The shape gate's second run, stamped with HEAD's merge order: the step's whole script is
    # pinned (daemon-go.py's DAEMON_STAMPED_GATE_SCRIPT says why). What it compiles is
    # internal/api's test build, which plain leg 3's step compiles too; the stamp changes the link
    # alone.
    pinned_step(DAEMON_PLAIN_LEGS_JOB, DAEMON_STAMPED_GATE_STEP, DAEMON, DAEMON_STAMPED_GATE_SCRIPT, [
        (DAEMON, ["./internal/api/"], "go test of internal/api's two shape tests, linked with HEAD's stamp", {}),
    ], workflow=DAEMON_FILE),
    # The session client's left-setting test by name, with -v (SESSION_CLIENT_LEFT_TESTS), which
    # the plain step skips: pinned whole, since a -run is outside the simple form. Its Run is the
    # plain go test of the package, since the step compiles every test file of
    # internal/ompsessions whichever test the -run then selects.
    pinned_step(DAEMON_PLAIN_LEGS_JOB, SESSION_CLIENT_LEFT_STEP, DAEMON, SESSION_CLIENT_LEFT_SCRIPT, [
        (DAEMON, [f"./{SESSION_CLIENT_LEFT_PACKAGE}/"],
         f"go test -run of the session client's left-setting test in {SESSION_CLIENT_LEFT_PACKAGE}", {}),
    ], workflow=DAEMON_FILE),
], reads=reads(
    (GO_LEGS_SCRIPT, at(DAEMON_PLAIN_LEGS_JOB, DAEMON_PLAIN_STEP, DAEMON_FILE)),
    (GO_LEGS, f"{GO_LEGS_SCRIPT} reads the module's shared policy from it"),
    (f"{GO_LEGS_GROUPS}/**", f"{GO_LEGS_SCRIPT} reads the groups of a split package's tests from "
                             f"{GO_LEGS_GROUPS}/<module>/<package>.yaml, one per leg that runs a share of it "
                             f"({at(DAEMON_RACE_LEGS_JOB, DAEMON_RACE_STEP, DAEMON_FILE)}, internal/daemon)"),
    ("scripts/daemon-contract-order.sh", at(DAEMON_PLAIN_LEGS_JOB, DAEMON_CONTRACT_ORDER_STEP, DAEMON_FILE)),
    ("scripts/e2e/stage1-skeleton.sh", at(DAEMON_PLAIN_LEGS_JOB, "Stage 1 live proof", DAEMON_FILE)),
    ("scripts/e2e/lib/rig.sh", "`scripts/e2e/stage1-skeleton.sh#$root/scripts/e2e/lib/rig.sh` sources it"),
    ("scripts/e2e/lib/loopback-dsn.sh", "scripts/e2e/lib/rig.sh sources it (its `. \"$root/scripts/e2e/lib/loopback-dsn.sh\"` line)"),
    ("scripts/e2e/lib/port-file.sh", "scripts/e2e/lib/rig.sh sources it (its `. \"$root/scripts/e2e/lib/port-file.sh\"` line)"),
    ("scripts/e2e/lib/held-port.py", "scripts/e2e/lib/rig.sh's keep_port and _held_exec (start_held, start_kept) run it to hold a port for the daemon"),
    ("scripts/e2e/lib/process-tree.sh", "scripts/e2e/lib/rig.sh sources it (its `. \"$root/scripts/e2e/lib/process-tree.sh\"` line, the last)"),
    ("scripts/e2e/lib/built-from.sh", "`scripts/e2e/stage1-skeleton.sh#$root/scripts/e2e/lib/built-from.sh` runs it over the checkout"),
    ("packages/pi-legion/package.json", "`scripts/e2e/stage1-skeleton.sh#{name, version, legion}` copies its name, version "
                                        "and legion block, with this tree's contract written in it, into the pi-legion plugin the proof's home holds"),
    ("packages/pi-envoy/package.json", "`scripts/e2e/stage1-skeleton.sh#jq '{name, version}'` copies its name and version "
                                       "into the pi-envoy plugin the proof's home holds"),
    (".github/actions/install-uv/**", at(DAEMON_PLAIN_LEGS_JOB, "./.github/actions/install-uv", DAEMON_FILE)),
    (".github/actions/install-tmux/**",
     f"{at(DAEMON_PLAIN_LEGS_JOB, 'Install tmux', DAEMON_FILE)} and "
     f"{at(DAEMON_RACE_LEGS_JOB, 'Install tmux', DAEMON_FILE)}"),
    (".github/ci-tools.yaml", "`.github/actions/install-uv/action.yml#ci_tools_fetch uv` installs the uv row's binary"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-uv/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` sources it, and ci_tools_fetch "
                                    "reads the uv row's two sources"),
    (".github/actions/pull-test-images/**", at(DAEMON_PLAIN_LEGS_JOB, DAEMON_PULL_STEP, DAEMON_FILE)),
    (f"{DAEMON}/internal/testnats/nats.go", f"{at(DAEMON_PLAIN_LEGS_JOB, DAEMON_PULL_STEP, DAEMON_FILE)} "
                                            f"const Image, "
                                            f"{at(DAEMON_RACE_LEGS_JOB, 'Pull the NATS test container images', DAEMON_FILE)} "
                                            f"consts Image, SkippingImage"),
    (f"{ENVOY}/internal/testnats/nats.go", f"{at(DAEMON_RACE_LEGS_JOB, 'Pull the NATS test container images', DAEMON_FILE)} "
                                           f"consts HubImage, Image"),
    (f"{DAEMON}/internal/ompsessions/searchpath_test.go", f"{at(DAEMON_PLAIN_LEGS_JOB, DAEMON_PULL_STEP, DAEMON_FILE)} "
                                                          f"const PoolImage, "
                                                          f"{at(DAEMON_PLAIN_LEGS_JOB, 'Pull the PostgreSQL 16 test container image', DAEMON_FILE)} "
                                                          f"const Postgres16Image"),
) + CI_SELF + job_self("daemon-go") + DAEMON_FORCED_ORDER_READS
  + ceiling_reads(DAEMON_RACE_LEGS_JOB, DAEMON_FILE)
  + service_settings_reads(DAEMON_PLAIN_LEGS_JOB, DAEMON_FILE) + service_settings_reads(DAEMON_RACE_LEGS_JOB, DAEMON_FILE)
  + install_jj(DAEMON_PLAIN_LEGS_JOB, DAEMON_FILE) + install_omp(DAEMON_PLAIN_LEGS_JOB, DAEMON_FILE)
  + setup_go(DAEMON_PLAIN_LEGS_JOB, f"{DAEMON}/go.mod", DAEMON_FILE)
  + install_gotestsum(DAEMON_PLAIN_LEGS_JOB, DAEMON_FILE) + go_test_events(DAEMON_PLAIN_LEGS_JOB, DAEMON_FILE)
  + install_gotestsum(DAEMON_RACE_LEGS_JOB, DAEMON_FILE) + go_test_events(DAEMON_RACE_LEGS_JOB, DAEMON_FILE))
GATE = with_reads(GATE, [
    Read('packages/daemon/**', "filter daemon_go_tests held packages/daemon/** by hand before the filters were computed: it selected 171 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/cipher/policy/**', "filter daemon_go_tests held packages/envoy/internal/cipher/policy/** by hand before the filters were computed: it selected 2 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/cipherclient/**', "filter daemon_go_tests held packages/envoy/internal/cipherclient/** by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter daemon_go_tests held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 278 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/text/**', "filter daemon_go_tests held packages/envoy/internal/dispatch/text/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/delivery/**', "filter daemon_go_tests held packages/envoy/internal/dispatch/delivery/** by hand before the filters were computed: it selected 2 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/contracts/**', "filter daemon_go_tests held packages/envoy/internal/contracts/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
