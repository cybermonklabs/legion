# The leg placements and outside runners owned by this job. go_legs.module_entry
# joins these with the other owners and the module-wide policy in go-legs.yaml.
LEG_ENTRIES = {
    'packages/daemon': {
        # Packages of the module no leg runs, each with the job that does.
        'elsewhere': {
            'internal/textcheck': 'text-checks',
        },
    },
    'packages/envoy': {
        # Packages of the module no leg runs, each with the job that does.
        'elsewhere': {
            'internal/textcheck': 'text-checks',
        },
    },
}
# ---------------------------------------------------------------- the supervise table's pure pins
# The tests of internal/supervise/table_test.go whose subject is the table itself rather than a
# claim in motion: TestTheTableHasARowOrANamedIgnoreForEveryEventInEveryState, which holds every
# event of the sealed set to a row or a named ignore in every state, and TestNoTwoEventTypesShareAKind.
# Each reads source and nothing else - sealed() reads the sealed set through
# `packages/daemon/internal/supervise/table_test.go#sealedSource`, which parses every non-test .go file of the
# directory, and the type-check of those files reads the source of every package they import too,
# since `packages/daemon/internal/supervise/table_test.go#readSealedSet` builds the checker with
# importer.ForCompiler(..., "source", ...), so the whole import closure is
# read from source: of this repository internal/claim, phase, runtime, wait, treelifecycle and
# backoff and what those import, which packages/daemon/**/*.go carries, and outside it the
# standard library and the module cache - and neither starts a database, a container, tmux or jj,
# so they are text-check work: they run in the text-checks job, where they wait behind no fixture,
# and the daemon-go plain step, which runs their package, skips them by name, so each runs once
# per run of the router (dispatch://INFRA-1413, R3).
# The file's other tests drive a machine and stay in the plain step. Nothing of the file
# moves package - every one of them reads unexported identifiers of internal/supervise - which is
# why these are run by name rather than moved into a package of text checks.
# Both step texts are built from this one list, and check-ci-filters.sh pins each step's whole
# script, so the -skip and the -run cannot come to name different tests.
SUPERVISE_TABLE_TESTS = ["TestTheTableHasARowOrANamedIgnoreForEveryEventInEveryState",
                         "TestNoTwoEventTypesShareAKind"]
SUPERVISE_TABLE_PACKAGE = "internal/supervise"
SUPERVISE_TABLE_SOURCE = f"{DAEMON}/{SUPERVISE_TABLE_PACKAGE}"
SUPERVISE_TABLE_STEP = "Test the supervise table's two pure pins (no database)"
SUPERVISE_TABLE_PATTERN = names_pattern(SUPERVISE_TABLE_TESTS)
SUPERVISE_TABLE_SCRIPT = f"{gotestsum_prefix('supervise-table')} -count=1 -run {SUPERVISE_TABLE_PATTERN} ./{SUPERVISE_TABLE_PACKAGE}/"
# The static checks of internal/dispatch/api, keyed by their path in this repository: the
# source guards and one_expression_guard_test.go, which reads the module's text for the same
# reason. Each reads the module's own source and carries `//go:build !race` for it, so the walk
# below would put all of their tests in the plain step; they are left out of it instead,
# because the text-check job runs them by name and a test run twice is a test whose second run
# tells nobody anything. The exemption is held to the files it is about in three ways, so a
# further such test cannot quietly rejoin the plain step: a file named here that does not
# carry the tag is refused, a file whose tests are not exactly the names here is refused
# (race_impossible_tests_of), and a name here the lane's walk never reads is refused
# (race_impossible_tests). internal/bus's and internal/dispatch/docs' race-skipped tests are in
# none of this: they stay in the plain step.
TEXT_CHECK_TESTS = {
    f"{ENVOY}/internal/dispatch/api/copy_lock_order_test.go": {
        "TestCopyLockComesBeforeEveryPendingRowAndEvent",
        "TestCopyLockOrderGuardFollowsTheLockTakers"},
    f"{ENVOY}/internal/dispatch/api/decision_block_route_guard_test.go": {
        "TestEveryRouteThatTakesABodyRefusesADecisionBlock",
        "TestTheDecisionBlockGuardSeesWhatItGuards",
        "TestTheGuardReadsABodyStringOffARequestType"},
    f"{ENVOY}/internal/dispatch/api/event_insert_guard_test.go": {
        "TestOnlyTheBrokerInsertsEvents"},
    f"{ENVOY}/internal/dispatch/api/issue_route_writer_guard_test.go": {
        "TestNoServerPackageImportsTheFixtureWriters",
        "TestOnlyTheIssuePatchWritesTheRoute",
        "TestOnlyTheJudgedWritersWriteAnIssuesStatusLabelsOrParent",
        "TestTheJudgedWriterGuardSeesAPlantedWriter",
        "TestTheRouteWriterGuardSeesAPlantedWriter"},
    f"{ENVOY}/internal/dispatch/api/keyed_write_guard_test.go": {
        "TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks",
        "TestTheKeyedWriteGuardSeesWhatItGuards"},
    f"{ENVOY}/internal/dispatch/api/lock_level_test.go": {
        "TestNoForUpdateOnOwnerTables"},
    f"{ENVOY}/internal/dispatch/api/one_expression_guard_test.go": {
        "TestOneExpressionDecidesWhoWaitsInOneSpelling"},
    f"{ENVOY}/internal/dispatch/api/review_order_guard_test.go": {
        "TestEveryReviewReadOrdersByReviewOrder",
        "TestTheReviewOrderGuardReadsBothOrders"},
    f"{ENVOY}/internal/dispatch/api/review_write_guard_test.go": {
        "TestOnlyQueueReviewWritesReviews",
        "TestTheReviewWriterPatternsReadEveryNameOfTheTable",
        "TestTheReviewWriterScanFindsAnIdentifierNamingTheTable"},
    f"{ENVOY}/internal/dispatch/api/routes_v2_raw_query_test.go": {
        "TestNoV2HandlerReadsTheRawQuery"},
    f"{ENVOY}/internal/dispatch/api/spec_form_guard_test.go": {
        "TestOnlyTheFormGateOpensOrAnswersAPersonsApproval"},
    f"{ENVOY}/internal/dispatch/api/spec_writer_route_guard_test.go": {
        "TestEveryRouteThatWritesADocumentChecksItsWriter",
        "TestTheSpecWriterExemptionsStillHold",
        "TestTheSpecWriterGuardSeesAPlantedWriter"},
}
# The text-check job: the three modules' text checks, and the tests of the Dispatch API's
# static checks - its source guards and one_expression_guard_test.go. They read the
# module's source and no database, so they belong here rather than in the Postgres-backed
# suites, and they are the one thing here the job cannot name by package: their package holds
# the API's own Postgres-backed tests too, so the step selects them by name. The -run list is
# built from TEXT_CHECK_TESTS, the same declaration that leaves exactly those out of
# envoy-go's plain step, so neither step can lose one of them or run one twice. Each call passes
# -count=1: these packages read files outside their own modules, which Go's test cache keys on
# neither, so a cached pass would say nothing about the text as it now stands.
TEXT_CHECK_JOB = "text-checks"
TEXT_CHECK_PKG = f"./{TEXT_CHECK_PACKAGE}/"
TEXT_CHECK_TEXT = f"go test -count=1 {TEXT_CHECK_PKG}"
# The modules whose text checks the job runs, in the order its steps run them: each step's
# name carries the module path, so the path is written once and the name is built from it.
TEXT_CHECK_MODULES = (ENVOY, INFRA, DAEMON)
TEXT_CHECK_STEPS = {module: f"Check the text {module} pins" for module in TEXT_CHECK_MODULES}
# The tools module (tools/, its own workspace tools/go.work, outside the root go.work): this job
# runs its unit tests in one step (.github/ci-gates/text-checks.py), and the lint job builds the
# quality report's command from it in another (.github/ci-gates/lint.go_notices.py).
TOOLS_TEST_STEP = "Test the tools module"
# The step before it that gives tools/moves/registry's TestRegistryMoves its origin/main.
TOOLS_MAIN_STEP = "Point origin/main at the commit this run's tree lands onto"
GUARD_PACKAGE = "./internal/dispatch/api"
GUARD_STEP = "Test the Dispatch API's source guards (no database)"
GUARD_SCRIPT = (f"{gotestsum_prefix('dispatch-api-source-guards')} -count=1 -run "
                f"'^({'|'.join(sorted(name for names in TEXT_CHECK_TESTS.values() for name in names))})$' "
                f"{GUARD_PACKAGE}")
# The text-check job: one `go test` of each module's text checks, in that module's own
# directory, the Dispatch API's source guards by name, the supervise table's two pure
# pins by name, and the tools module's unit tests. Four workspaces meet here - the root go.work
# binds packages/daemon and packages/envoy, packages/envoy's own binds itself alone,
# packages/envoy/infra's own binds itself and packages/envoy, and tools/go.work binds tools alone -
# so each Run's workspace names the module files it reads. No Bun and no database: nothing here
# starts either, and the tools module's tests that need a real linter skip unless
# QUALITY_REQUIRE_TOOLS=1, which no step sets.

GATE = gate("text_checks", TEXT_CHECK_JOB, runs=[
    *[step_run(TEXT_CHECK_JOB, TEXT_CHECK_STEPS[module], TEXT_CHECK_TEXT, module, [TEXT_CHECK_PKG])
      for module in TEXT_CHECK_MODULES],
    step_run(TEXT_CHECK_JOB, TOOLS_TEST_STEP, "go test -count=1 ./...", "tools", ["./..."]),
], exact=[
    # The static tests by name: a -run is outside the simple form, so the step is
    # pinned whole. A -run moves no closure - the whole package compiles whichever tests the
    # run selects - so the Run is the plain go test of the package, which is why this gate
    # reads everything the API's tests read.
    pinned_step(TEXT_CHECK_JOB, GUARD_STEP, ENVOY, GUARD_SCRIPT, [
        (ENVOY, [GUARD_PACKAGE], f"go test -run of the API's source-check tests in {GUARD_PACKAGE}", {}),
    ]),
    # The supervise table's two pure pins by name (SUPERVISE_TABLE_TESTS), which the
    # daemon-go plain step skips: pinned whole for the same reason, and its Run is the plain
    # go test of the package, since the step compiles every test file of internal/supervise
    # whichever two the -run then selects.
    pinned_step(TEXT_CHECK_JOB, SUPERVISE_TABLE_STEP, DAEMON, SUPERVISE_TABLE_SCRIPT, [
        (DAEMON, [f"./{SUPERVISE_TABLE_PACKAGE}/"],
         f"go test -run of the table's two pure pins in {SUPERVISE_TABLE_PACKAGE}", {}),
    ]),
], reads=(setup_go(TEXT_CHECK_JOB, f"{ENVOY}/go.mod") + install_gotestsum(TEXT_CHECK_JOB)
          + go_test_events(TEXT_CHECK_JOB)
          + install_jj(TEXT_CHECK_JOB) + reads(
    (EDITED_MIGRATIONS_BASE, f"{at(TEXT_CHECK_JOB, TOOLS_MAIN_STEP)} runs it for the commit TestRegistryMoves reads as origin/main"),
    (".github/scripts/fetch-depth-if-shallow.sh",
     f"{at(TEXT_CHECK_JOB, TOOLS_MAIN_STEP)}: edited-migrations-base.sh fetches that commit through it"),
)))
