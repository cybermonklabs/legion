# The report's API identities, semantic roles, counted order (None means not counted), and
# CPU-artifact membership. Explicit ranks keep reports independent of owner discovery.
DATABASE_SKIPS_TEST_STEP = "Test the database skip counter"
DATABASE_SKIPS_TEST = "packages/envoy/scripts/database-skips.test.sh"
CPU_REPORT = {
    "jobs": (
        ("envoy-go / envoy-go (leg 1)", "leg-1", 1, True),
        ("envoy-go / envoy-go (leg 2)", "leg-2", 2, True),
        ("envoy-go / envoy-go (leg 3)", "leg-3", 3, True),
        ("envoy-go / envoy-go (leg 4)", "leg-4", 4, True),
        ("envoy-go / envoy-go (leg 5)", "leg-5", 5, True),
        ("envoy-go / envoy-go (alone)", "alone", 6, True),
        ("envoy-go / envoy-go (race-impossible)", "race-impossible", 7, True),
        ("envoy-go / envoy-go (skip counter)", "skip-counter", 8, True),
        ("envoy-go / envoy-go (natslive)", "natslive", 9, True),
    ),
    "bindings": {
        "IDLE_ROUNDTRIPS_STEP_PREFIX": "Time round trips to the idle service",
        "SKIP_COUNTER_STEP": DATABASE_SKIPS_TEST_STEP,
        "PG_STAT_INVOCATION": "race-impossible-internal-dispatch-api-pg-stat",
        "PG_STAT_PACKAGE": "internal/dispatch/api",
        "SKIP_HARNESS": DATABASE_SKIPS_TEST,
        "CALLOUT_PROOF": "scripts/callout-check.sh",
    },
    "direct_harness_steps": (
        (1, DATABASE_SKIPS_TEST, DATABASE_SKIPS_TEST_STEP),
    ),
}

# This job's exact memberships in shared Go-test exceptions, keyed by package/functions.
GO_TEST_STEPS = {
    ('github.com/sjawhar/envoy/internal/dispatch/docs', ('TestRenderReuseARandomisedEditStorm', 'TestRenderReuseAReplicaReplaysTheRoomsFormattingExactly')): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', 'Test what the race build cannot run at all or at full size'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/natscallout', ('TestACalloutStormAfterAServerRestartAdmitsEveryConnection',)): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', "Test the xid window rows, the API's issue-list bound and the auth service's storm, alone"),
        ('.github/workflows/ci-job-envoy-go.yaml', 'Unit test envoy Go package'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/natscallout', None): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', 'Unit test envoy Go package'),
    }),
    ('github.com/sjawhar/envoy/internal/testnats', None): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', 'Unit test envoy Go package'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/proxyrules', ('FuzzAirlock',)): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', 'Unit test envoy Go package'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/proxyrules', ('TestModelAgreesOnHostShapes',)): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', 'Unit test envoy Go package'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/proxyrules', ('TestTheModelRefusesAHostlessEntry',)): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', 'Unit test envoy Go package'),
    }),
    ('github.com/sjawhar/envoy/internal/dispatch/pmdoc', None): frozenset({
        ('.github/workflows/ci-job-envoy-go.yaml', 'Unit test envoy Go package'),
    }),
}
# The tests envoy-go's "Count the store-form rows on each backend" names, in the order its run:
# passes them to backend-count.sh; BACKEND_COUNT_TESTS below, which the unit step's skip of
# them is built from, holds the same names by package.
AUDIT_BACKEND_COUNT_TESTS = (
    "TestEverySecretFormNamesTheSourceItUses",
    "TestNoSecretFormAsksTheBrokerForACredential",
    "TestUseCommandOutsideASessionReachesTheMachineSource",
    "TestTheChainSkipsAbsenceAndStopsOnABrokenSource",
    "TestSettingsNameTheGoogleExchangeAudienceOnEitherStore",
)

# envoy-go's unit step's -skip, as UNIT_TEST_SCRIPT below writes it: the web display
# fixture's two tests, BACKEND_COUNT_TESTS and the rows whose bound is on time, which
# envoy-go-alone runs (UNIT_ALONE_TESTS below). Which packages each leg runs is
# go_legs.py's, which the legs step's lister runs.
AUDIT_UNIT_SKIP = ("'^(TestABatchCutOffInFlightKeepsItsOrder|"
             "TestAClaimLeftByAnotherProcessIsTakenWhenItLapses|"
             "TestADeletedBucketFailsAWriteWithinTheBudget|"
             "TestAHolderWhoseRecordFindsTheHoldAnothersStopsItsRenewal|"
             "TestAProcessReportsASilentNATSCutWithinSeconds|"
             "TestARollingUpdatesSuccessorHandsEachMentionTheOldProcessLeftOnce|"
             "TestAStalledListingFailsWithinTheReadTimeout|"
             "TestAStandbyDoesNotTryTheHoldForEveryEventTheHolderWrites|"
             "TestAStandbyTakesAFreeHoldWithNoNotification|"
             "TestAStoppedOutboxHandsThePublisherToTheOtherAtOnce|"
             "TestAWriteIsEmbeddedOnItsNotification|"
             "TestAnEventNATSNeverAcknowledgesIsBackedOffAndRecorded|"
             "TestAnOutboxThatLosesNATSReleasesThePublisher|"
             "TestAnOutboxWhoseNATSGoesSilentGivesThePublisherToTheOther|"
             "TestClosingThePoolGivesUpOnALateConnectionOnceTheDatabaseStopsAnswering|"
             "TestEnrollThroughTheHelperPastTheBoundSaysTheOutcomeIsUnknown|"
             "TestEverySecretFormNamesTheSourceItUses|TestExecLearnsOfAGrantAfterAFullHold|"
             "TestExecLearnsOfTheGrantWithinASecond|TestGcloudLoginListAtItsDeadlineKillsGcloudsChild|"
             "TestGcloudLoginListThatNeverAnswersEndsAtTheCallDeadline|"
             "TestGcloudSettingsReadAtItsDeadlineKillsGcloudsChild|TestGcloudSettingsReadIsBestEffort|"
             "TestGcloudThatExitsLeavingAChildTakesTheChildWithIt|"
             "TestGcloudTokenRefreshAtItsDeadlineKillsGcloudsChild|"
             "TestGcloudTokenRefreshThatNeverAnswersEndsAtTheStoreDeadline|"
             "TestHealthzAnswersWhilePostgresAndTheBucketBothStopAnswering|"
             "TestHealthzAnswersWhilePostgresStopsAnswering|TestHoldExpiryMatchesTheDatabaseClock|"
             "TestHoldReportsLossBeforeTheDatabaseExpiryWhenRenewalsFail|TestIdentity|"
             "TestNoSecretFormAsksTheBrokerForACredential|"
             "TestOneFillHoldsTheLeaseAndAnotherTakesOverWithinSixtySeconds|"
             "TestOnlyOneOutboxPublishesAtATime|TestReserveTokensSharesItsBudgetAcrossConnections|"
             "TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument|"
             "TestSIGTERMWithOpenStreamsExitsPromptlyAndSettlesTheOwedDocument|"
             "TestSIGTERMWithTheDatabaseUnansweringExitsWithinTheShutdownBudget|"
             "TestSamplerHeapReadDelaysNoSample|TestScanPassReturnsWhenThePendingRowsFallDue|"
             "TestSettingsNameTheGoogleExchangeAudienceOnEitherStore|"
             "TestSyncDeadlineIsRecordedOnTheRow|TestTheChainSkipsAbsenceAndStopsOnABrokenSource|"
             "TestTheIdentityStepsRunOnceTheQueueFirstEmbeds|"
             "TestTheListenerReplacesAHalfOpenConnection|"
             "TestTheLostLineIsWrittenBeforeTheReleaseAndDatesTheStop|"
             "TestTheMetadataServerIsPresentWhenItYieldsAToken|TestTheOutboxDoesNotScanWhileIdle|"
             "TestTheWebFixtureFindsItsFilesFromAnyDirectory|"
             "TestUseCommandOutsideASessionReachesTheMachineSource|TestWebDisplayFixture|"
             "TestWithNoSourceTheRefusalNamesEverySource)$'")

# Independent readings of the scripts' commands, not generated from UNIT_TEST_SCRIPT.
AUDITED_COMMANDS = {
    "packages/envoy/scripts/database-skips.sh": {
        "xargs": {
            f"--timeout 20m --skip {AUDIT_UNIT_SKIP} --count-table":
                f"go test -json -count=1 -skip {AUDIT_UNIT_SKIP} -timeout 20m",
        },
    },
    "packages/envoy/scripts/backend-count.sh": {
        "commands": {
            "./cmd/cipher/ ./internal/cipher/api/ -- " + " ".join(AUDIT_BACKEND_COUNT_TESTS):
                f"go test -json -count=1 -timeout 5m -run '^({'|'.join(AUDIT_BACKEND_COUNT_TESTS)})$' "
                "./cmd/cipher/ ./internal/cipher/api/",
        },
    },
}

# The leg placements and outside runners owned by this job. go_legs.module_entry
# joins these with the other owners and the module-wide policy in go-legs.yaml.
LEG_ENTRIES = {
    'packages/envoy': {
        # envoy-go (.github/workflows/ci-job-envoy-go.yaml, job envoy-go-legs): plain, through
        # packages/envoy/scripts/database-skips.sh, which counts the skips of the broker's packages among
        # a leg's packages; every package of the module but the race lane's, the text checks, the
        # integration suite and envoy-go-build's. The legs are by area, so a change to one area's code
        # runs that area's legs (legs 1-2 the broker, 3-4 Dispatch, 5 the rest); each leg lists its
        # longest package first. The times beside the packages are each package's `Elapsed` in throwaway
        # run 45676312472 (2026-11-25, main at 7102278681e2), which ran these legs, each on an
        # ubuntu-24.04-arm runner of its own with this job's setup (unit legs 1-5: jobs 139424681543,
        # 139424681329, 139424680750, 139424681174, 139424681322; race legs 3-5: 139424681558,
        # 139424681328, 139424681325, and cmd/listener alone, which legs 1-2 split, 139424681394).
        # Rebalance from the times the legs' own runs print,
        # `pass <package> <seconds>s` in the unit legs and `ok <package> <seconds>s` in the race legs.
        # why: .github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs
        'envoy-go': {
            # The broker's command, whose time sets the leg's, beside the writer hold's client and the NATS
            # auth service's plain run.
            1: [
                'cmd/cipherd',  # 527 s
                'internal/cipher/natscallout',  # 186 s
                'internal/holdrecord',  # 161 s
            ],
            # The rest of the broker: agent-secrets (cmd/cipher), the broker's packages and its clients.
            2: [
                'cmd/cipher',  # 437 s
                'internal/cipher/requests',  # 298 s
                'internal/cipher/api',  # 176 s
                'internal/cipher/helper',  # 114 s
                'internal/cipher/oauth',  # 102 s
                'internal/cipher/enroll',  # 77 s
                'internal/cipher/store',  # 62 s
                'internal/cipherclient',  # 49 s
                'internal/cipherclient/repeatprobe',
                'internal/cipher/secretstore/gcp',  # 35 s (locally, with a database)
                'internal/cipher/approval',  # 33 s
                'internal/cipher/judge',  # 30 s
                'internal/cipher/proxy',  # 18 s
                'internal/cipher/hold',  # 15 s (run 45862794170, job 140058256929)
                'internal/cipher/machine',  # 12 s
                'internal/cipher/oauthstore',  # 12 s
                'internal/ciphertoken',  # 8 s
                'internal/cipher/identity/boot',  # 8 s (run 46579131681, job 142426699987)
                'cmd/cipher-helper',  # 5 s
                'internal/cipher/secretstore/backends',  # 3 s (locally)
                'internal/cipher/secrets',  # 3 s
                'internal/cipher/e2e',  # 2 s
                'internal/cipher/projectrepos',  # 2 s
                'internal/cipher/ciphertest',  # 2 s
                'internal/cipher/policy',  # 2 s
                'internal/cipher/proxyrules/proxyrulestest',  # 1 s
                'internal/cipher/natshold',  # 1 s
                'internal/cipher/secretstore/memory',  # 1 s (locally)
                'internal/cipher/secretstore/secretstoretest',  # 1 s (locally)
                'internal/cipher/secretstore/aws',  # 1 s (locally)
                'internal/cipher/identity/google',
                'internal/cipher/identity/kubernetes',
                'internal/cipher/identity/github',
                'internal/cipher/identity',
                'internal/cipher/secretstore',
                'internal/cipher/secretstore/aws/awstest',
                'internal/cipher/secretstore/gcp/gcptest',
                'internal/cipher/awssdk',
                'internal/cipher/settingsfields',
                'internal/procgroup',
                'internal/shellword',
                'cmd/cipher-devrelay',
                'cmd/cipher-refgen',
                'internal/cipher/leasetime',
                'internal/cipher/groups',
                'internal/cipher/reread',
                'internal/cipher/store/storetest',
                'internal/cipher/config',
                'internal/cipher/answer',
                'internal/cipher/projectaccess',
                'internal/cipher/record',
                'internal/cipher/logmask',
                'internal/cipher/rulehost',
                'internal/cipher/proof',
                'internal/cipher/wake',
                'internal/cipher/exchange',
                'internal/cipher/proxyrules',
                'cipheraddr',
                'internal/cipher/githubname',
                'internal/cipher/oauthwire',
                'internal/cipher/netaddr',
                'cipherclient',
                'internal/cipher/ciphertest/requestseed',
                'internal/cipher/ciphertest/podclient',
                'internal/cipher/dispatchread',
                'internal/cipher/enroll/enrolltest',
                'internal/cipher/groups/groupstest',
                'internal/cipher/identity/identitytest',
                'internal/cipher/placeholder',
                'internal/cipher/policy/policytest',
                'internal/cipher/projectaccess/projectaccesstest',
                'internal/cipher/wire',
                'internal/ciphertoken/ciphertokentest',
                'internal/holdrecord/holdrecordtest',
                'internal/cipher/api/unreadablekeysettest',
            ],
            # Dispatch's commands and the lighter half of its packages.
            3: [
                'internal/dispatch/legion',  # 617 s (run 46059758378, its read-rule seeds beside each other)
                'cmd/dispatch',  # 316 s
                'internal/dispatch/specform',  # 84 s (a dev box's run, not CI's)
                'cmd/dispatch-seed',  # 83 s
                'internal/dispatch/duty',  # 31 s
                'internal/dispatch/architecture',  # 31 s
                'internal/dispatch/githubapp',  # 27 s
                'internal/dispatch/processes',  # 23 s
                'internal/dispatch/workflowstore',  # 21 s
                'internal/dispatch/events',  # 17 s
                'internal/dispatch/access',  # 9 s
                'internal/dispatch/pmdoc/schemanodes',  # 8 s
                'internal/dispatch/deliveryaudit',  # 6 s
                'internal/dispatch/cmd/seed-issue-shape',  # 6 s (run 46413618134)
                'internal/dispatch/dashboard',  # 5 s
                'internal/dispatch/legion/metrics',  # 5 s
                'internal/dispatch/startup',  # 5 s
                'internal/dispatch/embed',  # 5 s
                'internal/dispatch/prioritystore',  # 5 s
                'internal/dispatch/githubapp/ratelimit',  # 5 s
                'internal/dispatch/asks',  # 5 s
                'internal/dispatch/texttrees',  # 5 s
                'internal/dispatch/sessionanswers',  # 4 s
                'internal/dispatch/outbox/copyrule',  # 2 s
                'internal/dispatch/itemblocks',
                'internal/dispatch/auth',
                'internal/dispatch/specgraph/specgraphtest',
                'dispatchblocks',
                'internal/dispatch/legion/legiontest',
                'internal/dispatch/legionfacts/independent',
                'internal/dispatch/evals/independent',
                'internal/dispatch/evals/independent/cmd',
                'internal/dispatch/specform/ste',
                'internal/dispatch/specreport',
                'internal/dispatch/specresults',
            ],
            # Dispatch's heavier packages.
            4: [
                'internal/dispatch/outbox',  # 320 s
                'internal/dispatch/pmdoc',  # 242 s
                'internal/dispatch/refs',  # 186 s
                'internal/dispatch/cireconcile',  # 171 s
                'internal/dispatch/embedqueue',  # 99 s
                'internal/dispatch/textversions',  # 95 s
                'internal/dispatch/files',  # 40 s
                'internal/dispatch/graphstore',  # 37 s
                'internal/dispatch/routes',  # 25 s
                'internal/dispatch/routefile',
                'internal/dispatch/graphcensus',  # 24 s
                'internal/dispatch/redeliver',  # 22 s
                'internal/dispatch/identity',  # 14 s
                'internal/dispatch/prclose',  # 12 s (local Postgres run)
                'internal/dispatch/texttreefill',  # 9 s
                'internal/dispatch/githubapi',  # 1 s
                'internal/dispatch/agentstream',
                'internal/dispatch/agentstream/agentstreamtest',
                'internal/dispatch/bytelru',
                'internal/dispatch/envoy',
                'internal/dispatch/rank',
                'internal/dispatch/text',
                'dispatchbody',
                'internal/dispatch/config',
                'internal/dispatch/githubreads',
                'internal/dispatch/cipher',
                'internal/dispatch/testlimits',
                'internal/dispatch/model',
                'internal/dispatch/accesslog',
                'internal/dispatch/accesslog/accesslogtest',
                'internal/dispatch/searchorigin',
                'internal/dispatch/horizontest',
                'internal/dispatch/pmdoc/heavybodies',
                'internal/dispatch/benchtime',
                'internal/dispatch/githubapp/githubapptest',
                'internal/dispatch/retry',
                'internal/dispatch/api/apitest',
                'internal/dispatch/api/apicode',
                'internal/dispatch/docs/docspeer',
                'internal/dispatch/docs/docstest',
                'internal/dispatch/docs/docstest/newerversion',
                'internal/dispatch/embed/embedtest',
                'internal/dispatch/files/filestest',
                'internal/dispatch/graphcensus/censustest',
                'internal/dispatch/graphstore/graphstoretest',
                'internal/dispatch/pmdoc/pmdoctest',
                'internal/dispatch/pmdoc/pmdoctest/crafted',
                'internal/dispatch/pmdoc/schemanodes/schemanodestest',
                'internal/dispatch/refs/refstest',
                'internal/dispatch/textversions/textversionstest',
            ],
            # Everything else: the NATS rig, the migrations both stores apply, the Postgres helpers, the
            # load test and the small packages.
            5: [
                'internal/testnats',  # 142 s
                'internal/pgmigrate',  # 84 s
                'internal/dispatch/legionfacts',  # 50 s (run 47345337242)
                'loadtest',  # 41 s
                'internal/cistore',  # 25 s
                'internal/dispatch/mergewindow/conflicts',  # 21 s (run 46279011553)
                'internal/dispatch/mergewindow',  # 18 s (run 46279011553)
                'clitest',  # 16 s
                'internal/pglisten',  # 14 s
                'internal/dispatch/asof',  # 10 s (run 46107251772)
                'cmd/merge-window',
                'internal/dispatch/mergewindow/mergewindowtest',
                'cmd/dev-oidc-issuer',  # 5 s
                'internal/roles',  # 5 s
                'internal/legionagents',  # 4 s
                'internal/legionclaim',
                'internal/bus/kvrecords',  # 4 s
                'internal/googleidentity',  # 3 s
                'internal/webhook',  # 3 s
                'cmd/natsprobe',  # 2 s
                'cmd/dev-proxy-stands',  # 2 s
                'internal/mcpbridge',  # 1 s
                'internal/testwait',  # 1 s
                'agentloop',  # 1 s
                'natsversion',  # 1 s
                'internal/oidc/oidctest',
                'internal/contracts',
                'internal/testtmp',
                'going',
                'internal/cmdtest',
                'internal/testpg/testdb',
                'internal/kvchunk',
                'internal/cputest',
                'cmd/natstail',
                'loadtest/browsertype',
                'internal/dedupe',
                'internal/testcleanup',
                'internal/stacktest',
                'internal/redact',
                'natsgrant',
                'awsbody',
                'internal/oauthrefusal',
                'internal/pgmigrate/pgmigratetest',
                'internal/ratelimit',
                'internal/bus/signedrecord',
                'internal/config',
                'internal/serverwait',
                'internal/testnats/cmd/natsd',
                'internal/weborigin',
                'loadtest/listenerclient',
                'internal/envconf',
                'internal/tlsalert',
                'listenfd',
                'internal/explaintest',
                'internal/ghrename',
                'internal/logging',
                'internal/verify',
                'roleholder',
                'internal/metrics',
                'internal/testport',
                'natsversion/cmd/natsfloor',
                'steprecord',
                'internal/ctxlock',
                'internal/fileowner',
                'internal/fold',
                'internal/goroutinetest',
                'internal/principal',
                'internal/routing',
                'migrationid',
                'ciphertest',
                'cmd/mcp',
                'going/goingtest',
                'internal/buildversion',
                'internal/bus/bustest',
                'internal/docnumbers',
                'internal/dpopproof',
                'internal/fixtureenv',
                'internal/githubappjwt',
                'internal/githubtest',
                'internal/id',
                'internal/kvchunk/kvchunktest',
                'internal/logtest',
                'internal/ordertest',
                'internal/pgmigrate/cmd/edited-migrations',
                'internal/redirects',
                'internal/smoke/systemroots',
                'internal/testbaseline',
                'internal/testnats/cmd/calloutd',
                'internal/testnats/cmd/refillrig',
                'internal/testnats/hooktest',
                'internal/testpg',
                'internal/testpg/roundtrips',
                'internal/tests3',
                'internal/testsocks5',
                'internal/tlsalert/tlsalerttest',
                'sessiontiming',
                'subjectforms',
                'testnatsimages',
                'testnatsinprocess',
                'testnatscallout',
                'internal/alonetest',
                'internal/clock',
                'internal/clock/clocktest',
                'internal/shapetest',
                'testparallel',
                'testpool',
                'testexec',
                'programfile',
                'lockwaittest',
                'fileerr',
                'githubrate',
                'httpoutage',
                'natsconn',
                'natsurl',
                'pgdsn',
                'internal/dispatch/answerswindow',
                'internal/dpopproof/dpopprooftest',
                'internal/dispatch/legionfacts/independent/cmd',
                'internal/dispatch/legion/legionbench',
                'internal/dispatch/legion/legionbench/cmd',
                'modelreplay',
                'modelreplay/fixturelock',
            ],
        },
        # Packages of the module no leg runs, each with the job that does.
        'elsewhere': {
            'internal/integration': 'envoy-go-natslive',
            'cmd/dispatch-route-adopt': 'envoy-go-skips',
        },
        # The leg that runs a package no place names: envoy-go's last, the rest of the module.
        'unlisted': 'envoy-go',
    },
}
NATS_MATRIX_STEP = "Test the container-backed NATS matrix (natslive)"
NATS_MATRIX_SCRIPT = f"""\
rig=$(../../{TAGGED_TESTS} natslive ./internal/testnats)
{gotestsum_prefix('natslive-testnats')} -count=1 -tags natslive -run "$rig" ./internal/testnats/
cap=$(../../{TAGGED_TESTS} natslive ./internal/bus)
{gotestsum_prefix('natslive-bus', verbose=True)} -count=1 -timeout 5m -tags natslive -run "$cap" -v ./internal/bus/
callout=$(../../{TAGGED_TESTS} natslive ./internal/cipher/natscallout)
{gotestsum_prefix('natslive-natscallout', verbose=True)} -count=1 -timeout 5m -tags natslive -run "$callout" -v ./internal/cipher/natscallout/
grant=$(../../{TAGGED_TESTS} natslive ./natsgrant)
{gotestsum_prefix('natslive-natsgrant', verbose=True)} -count=1 -timeout 5m -tags natslive -run "$grant" -v ./natsgrant/
edge=$(../../{TAGGED_TESTS} natslive ./cmd/listener)
{gotestsum_prefix('natslive-listener', verbose=True)} -count=1 -timeout 10m -tags natslive -run "$edge" -v ./cmd/listener/"""
# The route adopter, cmd/dispatch-route-adopt, runs its rows under git and under jj, so
# envoy-go-skips installs jj (./.github/actions/install-jj) and tests the package in a step of its
# own with -v, which names each row in the log: a leg's go test -json report names no test that
# passed, so a jj row that skipped would read as green there. The rows that need jj fail rather
# than skip on GitHub Actions without it. As with `.github/ci-gates/envoy-go-build.py#NOTE_AND_SPEC_PACKAGES`
# and `.github/ci-gates/envoy-go-build.py#LISTENERWIRE_PACKAGES`, that step's package list and the
# package's `elsewhere` line in `.github/ci-gates/envoy-go.py#LEG_ENTRIES` (hold_envoy_legs) are built from this
# one list. The tool is deleted once the branches open when routes moved into files have adopted,
# and this list and its step with it.
ADOPTER_PACKAGES = ["cmd/dispatch-route-adopt"]
ADOPTER_STEP = "Test the route adopter under git and jj"
ADOPTER_PKGS = [f"./{p}/" for p in ADOPTER_PACKAGES]
ADOPTER_TEXT = "go test -count=1 -v -timeout 4m " + " ".join(ADOPTER_PKGS)
# The -timeout of envoy-go's unit step, which bounds each package's test binary.
UNIT_TEST_TIMEOUT = "20m"

# The tests envoy-go's step "Count the store-form rows on each backend" runs through
# packages/envoy/scripts/backend-count.sh, by package, counting each one's passes on each store
# (the verification's check c8). It runs them in envoy-go-skips, with the job's env, no -tags and
# no -race, the build the unit legs run cmd/cipher and internal/cipher/api in, so a second run in
# a leg asked nothing the count does not: the legs skip them by name, and the count is their one
# run (O15 of dispatch://INFRA-1408, which go-test-step-expansion.py's duplicate verdict reads;
# AUDIT_BACKEND_COUNT_TESTS above is its independent command pin).
BACKEND_COUNT_AGENT_SECRETS = "cmd/cipher"
BACKEND_COUNT_BROKER_API = f"{DATABASE_SKIPS_TREE}/api"
BACKEND_COUNT_TESTS = {
    BACKEND_COUNT_AGENT_SECRETS: ["TestEverySecretFormNamesTheSourceItUses", "TestNoSecretFormAsksTheBrokerForACredential",
                                  "TestUseCommandOutsideASessionReachesTheMachineSource",
                                  "TestTheChainSkipsAbsenceAndStopsOnABrokenSource"],
    BACKEND_COUNT_BROKER_API: ["TestSettingsNameTheGoogleExchangeAudienceOnEitherStore"],
}
# The counter's own test, which envoy-go-skips runs beside the unit legs: its controls run the
# counter on the packages below, each narrowed to its planted and expected tests.
DATABASE_SKIPS_TEST_PKGS = ["./internal/cipher/api/", "./cmd/cipherd/", "./internal/holdrecord/", "./internal/dispatch/api/",
                            "./internal/fold/"]
# envoy's unit step and its race lane's envoy-go-race step run in legs. The packages/envoy entry
# that `.github/scripts/go_legs.py#module_entry` joins from each job's LEG_ENTRIES and
# .github/go-legs.yaml lists the packages each leg runs, and each leg's step pipes them from
# .github/scripts/go_legs.py, which first holds the placements to `go list ./...`: every package of the
# module in exactly one place, a leg of envoy-go, a leg of envoy-go-race or `elsewhere`, but those
# `twice` names, which run in a leg of each. The unit step's legs are envoy-go-legs, a matrix job of
# ci-job-envoy-go.yaml, and the job's other steps run beside them, each kind on a runner of its
# own: envoy-go-alone runs the rows whose bound is on time and the xid window rows, which need a
# runner nothing else loads; envoy-go-race-impossible the rest of the plain run the race build
# cannot make; envoy-go-skips the skip counter's test, the store-form count and the two vets; and
# envoy-go-natslive the container-backed matrix, the integration suite and the callout check. The
# race step's legs are envoy-go-race-legs, of ci-job-envoy-go-race.yaml. ci-ok reads the jobs of
# each file through ci.yaml's envoy-go and envoy-go-race, which call them.
# why: .github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs
ENVOY_PLAIN_JOB = "envoy-go"
ENVOY_GO_FILE = job_file(ENVOY_PLAIN_JOB)
ENVOY_LEGS_JOB = "envoy-go-legs"
ENVOY_ALONE_JOB = "envoy-go-alone"
ENVOY_RACE_IMPOSSIBLE_JOB = "envoy-go-race-impossible"
ENVOY_SKIPS_JOB = "envoy-go-skips"
ENVOY_NATSLIVE_JOB = "envoy-go-natslive"
UNIT_TEST_STEP = "Unit test envoy Go package"
# The packages the unit legs run: what they list, a package split by test across legs once
# (`- cmd/listener: 1`, though only race legs split one today), and each package `go list ./...`
# prints that no place names, which envoy-go's last leg runs (leg_run_packages), read from the
# module rather than from the file, so the gate's Run covers a new package's test files before
# anyone lists it.
ENVOY_GO_PACKAGES = go_legs.go_packages(ENVOY)
ENVOY_UNIT_PACKAGES = leg_run_packages(ENVOY_LEGS, ENVOY_PLAIN_JOB, ENVOY_GO_PACKAGES)
# The tests whose assertion is a bound on how long something takes, measured from the test's own
# clock, under twice its slowest reading (the rule of dispatch://INFRA-1075, which #2733 applied to
# every package of the unit step over its paired runs): beside a leg's other packages they measure
# the load, so envoy-go-alone runs them on a runner nothing else loads, one package at a time and
# one test at a time (-parallel 1), and the unit legs skip each by its name. Two of #2733's forty
# are not on main (duty's TestHoldTakesOverOnTheFirstTryAfterTheLapse and pmdoc's
# TestParseResolvesUnmatchedReferencesWithoutComparingEveryDefinition). A test moves in by the same
# rule: one name in its package's list. hold_unit_alone_tests() holds each name to a test its
# package declares, and to no other package of the unit legs, since a -skip is read in every
# package a leg runs.
UNIT_ALONE_TESTS = {
    "cmd/cipher": [
        "TestEnrollThroughTheHelperPastTheBoundSaysTheOutcomeIsUnknown",
        "TestExecLearnsOfAGrantAfterAFullHold",
        "TestExecLearnsOfTheGrantWithinASecond",
        "TestIdentity",
    ],
    "cmd/dispatch": [
        "TestAProcessReportsASilentNATSCutWithinSeconds",
        "TestARollingUpdatesSuccessorHandsEachMentionTheOldProcessLeftOnce",
        "TestClosingThePoolGivesUpOnALateConnectionOnceTheDatabaseStopsAnswering",
        "TestHealthzAnswersWhilePostgresAndTheBucketBothStopAnswering",
        "TestHealthzAnswersWhilePostgresStopsAnswering",
        "TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument",
        "TestSIGTERMWithOpenStreamsExitsPromptlyAndSettlesTheOwedDocument",
        "TestSIGTERMWithTheDatabaseUnansweringExitsWithinTheShutdownBudget",
    ],
    "internal/cipher/secretstore/gcp": [
        "TestGcloudLoginListAtItsDeadlineKillsGcloudsChild",
        "TestGcloudLoginListThatNeverAnswersEndsAtTheCallDeadline",
        "TestGcloudSettingsReadAtItsDeadlineKillsGcloudsChild",
        "TestGcloudSettingsReadIsBestEffort",
        "TestGcloudThatExitsLeavingAChildTakesTheChildWithIt",
        "TestGcloudTokenRefreshAtItsDeadlineKillsGcloudsChild",
        "TestGcloudTokenRefreshThatNeverAnswersEndsAtTheStoreDeadline",
        "TestTheMetadataServerIsPresentWhenItYieldsAToken",
        "TestWithNoSourceTheRefusalNamesEverySource",
    ],
    "internal/cistore": [
        "TestADeletedBucketFailsAWriteWithinTheBudget",
    ],
    "internal/dispatch/architecture": [
        "TestSyncDeadlineIsRecordedOnTheRow",
    ],
    "internal/dispatch/duty": [
        "TestHoldExpiryMatchesTheDatabaseClock",
        "TestHoldReportsLossBeforeTheDatabaseExpiryWhenRenewalsFail",
    ],
    "internal/dispatch/embedqueue": [
        "TestAClaimLeftByAnotherProcessIsTakenWhenItLapses",
        "TestAWriteIsEmbeddedOnItsNotification",
        "TestReserveTokensSharesItsBudgetAcrossConnections",
        "TestScanPassReturnsWhenThePendingRowsFallDue",
        "TestTheIdentityStepsRunOnceTheQueueFirstEmbeds",
    ],
    "internal/dispatch/outbox": [
        "TestABatchCutOffInFlightKeepsItsOrder",
        "TestAHolderWhoseRecordFindsTheHoldAnothersStopsItsRenewal",
        "TestAStandbyDoesNotTryTheHoldForEveryEventTheHolderWrites",
        "TestAStoppedOutboxHandsThePublisherToTheOtherAtOnce",
        "TestAnEventNATSNeverAcknowledgesIsBackedOffAndRecorded",
        "TestAnOutboxThatLosesNATSReleasesThePublisher",
        "TestAnOutboxWhoseNATSGoesSilentGivesThePublisherToTheOther",
        "TestOnlyOneOutboxPublishesAtATime",
        "TestTheLostLineIsWrittenBeforeTheReleaseAndDatesTheStop",
        "TestTheOutboxDoesNotScanWhileIdle",
    ],
    "internal/dispatch/textversions": [
        "TestAStandbyTakesAFreeHoldWithNoNotification",
        "TestOneFillHoldsTheLeaseAndAnotherTakesOverWithinSixtySeconds",
    ],
    "internal/legionagents": [
        "TestAStalledListingFailsWithinTheReadTimeout",
    ],
    "internal/pglisten": [
        "TestTheListenerReplacesAHalfOpenConnection",
    ],
    "loadtest": [
        "TestSamplerHeapReadDelaysNoSample",
    ],
}
UNIT_ALONE_STEP = "Test the rows whose bound is on time, alone"
UNIT_ALONE_SCRIPT = "\n".join(
    f"{gotestsum_prefix('alone-' + package.replace('/', '-'))} "
    f"-count=1 -parallel 1 -timeout 10m -run {names_pattern(names)} ./{package}/"
    for package, names in sorted(UNIT_ALONE_TESTS.items()))
UNIT_SKIP_TESTS = (WEB_FIXTURE_TESTS + [t for ts in BACKEND_COUNT_TESTS.values() for t in ts]
                   + [t for ts in UNIT_ALONE_TESTS.values() for t in ts])
# Each leg's packages in one go test through the skip counter, which counts the skips of the
# table's packages among them (`.github/scripts/ci_job_reads.py#DATABASE_SKIPS_PKGS` says why one go test, and why a leg).
UNIT_TEST_SCRIPT = legs_script(
    ENVOY, ENVOY_PLAIN_JOB,
    f"{Path(DATABASE_SKIPS_SCRIPT).relative_to(ENVOY).as_posix()} --timeout {UNIT_TEST_TIMEOUT} "
    f"--skip {names_pattern(UNIT_SKIP_TESTS)} --count-table")
# The priorities read's tests over its corpus of production's counts (internal/dispatch/api,
# INFRA-5791), keyed by path as TEXT_CHECK_TESTS is. Each carries `//go:build !race`, so the walk
# below puts them in the plain run the race build cannot make. They assert no time: the bound's test
# holds the answers of the reads it times, their shape under each plan (the statements, the round
# trips and the event probes) and each form's buffers on the generic plan against the plan for its
# values, and prints their times, which c-both-forms' step, outside CI, holds to the bound, and the
# other three hold answers, walks and buffer ratios. So they stay in that run's rows that hold no
# bound on the wall clock, in envoy-go-race-impossible (RACE_IMPOSSIBLE_STEP). The bound's test
# reads each statement's database time from pg_stat_statements and stops where the server does not
# preload it, and the four are checks whose server is a Postgres of the image CI pins started with
# shared_preload_libraries=pg_stat_statements and max_connections=200 (INFRA-5791's verification). A
# server loads that module only at its start, and every Postgres service starts on the one command
# line postgres-service-settings.sh --command prints (check-workflow-files.sh's rule 7), which
# preloads nothing, so the job's service cannot be that server. So that step runs these tests in a
# go test of their own on PG_STAT_STATEMENTS_URL, a Postgres of the service's own image that
# PG_STAT_STATEMENTS_STEP starts so, and any other row of their package it holds on the service.
# They are held to the files they are about as TEXT_CHECK_TESTS' are: a file
# named here that does not carry the tag, or whose tests are not exactly the names here, is refused
# (race_impossible_tests_of), and so is a row whose file the lane's walk never reads
# (race_impossible_tests).
PG_STAT_STATEMENTS_TESTS = {
    f"{ENVOY}/internal/dispatch/api/priority_read_bound_test.go": {
        "TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan"},
    f"{ENVOY}/internal/dispatch/api/priority_read_merge_base_test.go": {
        "TestThePrioritiesReadAnswersAsTheMergeBaseAnswers"},
    f"{ENVOY}/internal/dispatch/api/priority_read_plan_stable_test.go": {
        "TestThePrioritiesReadKeepsItsPlansWithAProjectNamed", "TestThePrioritiesReadWalksIssuesOnceOnTheCorpus"},
}
PG_STAT_STATEMENTS_STEP = "Start a Postgres that preloads pg_stat_statements"
PG_STAT_STATEMENTS_URL = "postgres://postgres:ci@localhost:5433/postgres?sslmode=disable"
# The step as the lane and packages/envoy's own source make it, so a test added under
# `//go:build !race` or behind raceEnabled changes this text and ci.yaml stops matching it. The
# rows that need a runner nothing else loads run in envoy-go-alone
# (RACE_IMPOSSIBLE_ALONE_*): every xid window test, which judges the statement-free gaps of a
# window against a bound; the xid rig's own tests (internal/dispatch/store/storetest), which read
# the thread clocks those gaps come from; the API's 200 ms bound on the issue list
# (TestAPriorityListAnswersWithinItsBoundOnEveryPlan); and the auth service's restart storm, whose
# five hundred connections must all be admitted within the callout's deadline. The rest hold no
# bound on the wall clock, so envoy-go-race-impossible starts their go tests at once through the
# harness pool. They include the bus's allocation count, the priorities read's tests
# (PG_STAT_STATEMENTS_TESTS), the API's two counts of the work of the walks of the list of terms
# (spec_form_terms_work_test.go) and its 1 MB bound on the read route's
# judgment (spec_form_bound_plain_test.go), and the documents package's memory bounds, render
# storms, upload past the decode cap and settlement past ygo's default queue. The priorities
# tests use the Postgres that PG_STAT_STATEMENTS_STEP starts.
# The 1 MB bound compares two judgments by the ratios of its own thread's CPU time and its own
# process's heap allocation. The heap ratio reads only this process's allocations. The CPU ratio,
# which load on the cores can move, read 1.1 times the work against the bound of 3 while the step's
# four go tests ran at once (envoy-go-race-impossible job 145210735110), so the test needs no runner
# of its own.
RACE_IMPOSSIBLE_STEP = "Test what the race build cannot run at all or at full size"
RACE_IMPOSSIBLE_ALONE_STEP = "Test the xid window rows, the API's issue-list bound and the auth service's storm, alone"
RACE_IMPOSSIBLE_ALONE_PREFIX = "TestXidWindow"
RACE_IMPOSSIBLE_ALONE_PACKAGES = ("internal/dispatch/store/storetest",)
RACE_IMPOSSIBLE_ALONE_TESTS = {
    "internal/dispatch/api": {"TestAPriorityListAnswersWithinItsBoundOnEveryPlan"},
    "internal/cipher/natscallout": {"TestACalloutStormAfterAServerRestartAdmitsEveryConnection"},
}
RACE_IMPOSSIBLE_ALL = race_impossible_tests(ENVOY)
RACE_IMPOSSIBLE_ALONE_RUN = {under: {n for n in names if race_impossible_alone(under, n)}
                             for under, names in RACE_IMPOSSIBLE_ALL.items()
                             if any(race_impossible_alone(under, n) for n in names)}
RACE_IMPOSSIBLE_PACKAGES = {under: {n for n in names if not race_impossible_alone(under, n)}
                            for under, names in RACE_IMPOSSIBLE_ALL.items()
                            if any(not race_impossible_alone(under, n) for n in names)}
RACE_IMPOSSIBLE_SCRIPT = race_impossible_script(
    RACE_IMPOSSIBLE_PACKAGES, pg_stat_statements_packages(),
    pool=f"{'/'.join(['..'] * len(Path(ENVOY).parts))}/.github/scripts/harness-pool.sh",
)
RACE_IMPOSSIBLE_ALONE_SCRIPT = race_impossible_script(RACE_IMPOSSIBLE_ALONE_RUN)
# The envoy_go filter's gate: what job envoy-go reads. Its steps are in the jobs of the file it
# calls (ENVOY_GO_FILE): the unit step in the legs of envoy-go-legs, each over the packages
# `.github/ci-gates/envoy-go.py#LEG_ENTRIES` lists for it, and the job's other steps beside them in envoy-go-alone,
# envoy-go-race-impossible, envoy-go-skips and envoy-go-natslive. ci-ok reads them through the
# result of ci.yaml's envoy-go, and no job of the file carries that id, so the gate names ci.yaml
# as the file that holds it (`workflow=CI`) and each citation names one of those jobs.
POSTGRES_JOBS = (ENVOY_LEGS_JOB, ENVOY_ALONE_JOB, ENVOY_RACE_IMPOSSIBLE_JOB, ENVOY_SKIPS_JOB, ENVOY_NATSLIVE_JOB)
ROUNDTRIPS_SCRIPT = ".github/scripts/postgres-roundtrips.sh"
ROUNDTRIPS_START = "Time round trips to the idle service and start the round-trip probe"
ROUNDTRIPS_REPORT = "Report the round trips"
ROUNDTRIPS_STARTS = ", ".join(at(job, ROUNDTRIPS_START, ENVOY_GO_FILE) for job in POSTGRES_JOBS)
ROUNDTRIPS_REPORTS = ", ".join(at(job, ROUNDTRIPS_REPORT, ENVOY_GO_FILE) for job in POSTGRES_JOBS)

GATE = gate("envoy_go", "envoy-go", workflow=CI, runs=[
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
    # each selecting that package's own tests with -run: the rows that hold no bound on the wall
    # clock here, and those that a load on the runner can fail alone, in envoy-go-alone. A package's
    # tests that run on the Postgres that PG_STAT_STATEMENTS_STEP starts (PG_STAT_STATEMENTS_TESTS)
    # are a go test of their own, as race_impossible_script writes them, so a package all of whose
    # rows run there has only that one.
    # The race-impossible step starts its go tests through the harness pool and ends with its wait.
    pinned_step(ENVOY_RACE_IMPOSSIBLE_JOB, RACE_IMPOSSIBLE_STEP, ENVOY, RACE_IMPOSSIBLE_SCRIPT, [
        (ENVOY, [f"./{under}"], f"go test -run of what the race build cannot run in ./{under}", {})
        for under, names in RACE_IMPOSSIBLE_PACKAGES.items() if names - pg_stat_statements_packages().get(under, set())
    ] + [
        (ENVOY, [f"./{under}"], f"go test -run of the tests of ./{under} that run on the Postgres "
                                f"{at(ENVOY_RACE_IMPOSSIBLE_JOB, PG_STAT_STATEMENTS_STEP, ENVOY_GO_FILE)} starts", {})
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
    # check-ci-filters.sh reduces only a one-line go test, so the legs' unit step is pinned whole:
    # its packages come from .github/scripts/go_legs.py through xargs into database-skips.sh
    # --count-table, which runs them in one go test -json and counts the skips of the broker's
    # tree, its command and the writer hold's client among them (DATABASE_SKIPS_PKGS less
    # DEFAULT_EXCEPT; hold_envoy_legs holds each of those to a leg here). The Run names every
    # package the unit legs run (ENVOY_UNIT_PACKAGES, from leg_run_packages): those LEG_ENTRIES
    # lists in them, and each package `go list ./...` prints that no place names, which leg 5, the
    # job `unlisted` names, runs - so a change to only such a package's test files starts this
    # job. Each leg runs the step over its own share, so the legs together compile and run those
    # packages, each once.
    # It names those and not the superset ./...: the module but the race lane's packages other
    # than those whose skips the legs count and those ENVOY_RACE_AND_PLAIN names (the auth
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
        (ENVOY, [f"./{p}/" for p in ENVOY_UNIT_PACKAGES],
         f"database-skips.sh --count-table's go test -json -timeout {UNIT_TEST_TIMEOUT} over each unit leg's "
         "packages of envoy-go.py's LEG_ENTRIES", {}),
    ], workflow=ENVOY_GO_FILE),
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
    (".github/scripts/postgres-service-address.sh", f"{ROUNDTRIPS_SCRIPT} runs it in {ROUNDTRIPS_STARTS}"),
    (DATABASE_SKIPS_SCRIPT, f"{at(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY_GO_FILE)} runs it, and "
                            f"{at(ENVOY_SKIPS_JOB, DATABASE_SKIPS_TEST_STEP, ENVOY_GO_FILE)} runs it and copies it"),
    (DATABASE_SKIPS_TEST, f"{at(ENVOY_SKIPS_JOB, DATABASE_SKIPS_TEST_STEP, ENVOY_GO_FILE)} runs it"),
    (GO_LEGS_SCRIPT, at(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY_GO_FILE)),
    (GO_LEGS, f"{GO_LEGS_SCRIPT} reads the module's shared policy from it"),
    (".github/scripts/harness-pool.sh",
     f"{at(ENVOY_RACE_IMPOSSIBLE_JOB, RACE_IMPOSSIBLE_STEP, ENVOY_GO_FILE)} starts its go tests through it and waits for them"),
    (".github/scripts/harness_line_times.py",
     f"{at(ENVOY_RACE_IMPOSSIBLE_JOB, RACE_IMPOSSIBLE_STEP, ENVOY_GO_FILE)}: "
     ".github/scripts/harness-pool.sh starts it beside each go test command, on that command's log"),
    (".github/scripts/go-cpu-exec.py",
     f"{ENVOY_GO_FILE}'s env hands it to every go test of the file's jobs as GOFLAGS' -exec, so each test "
     f"binary of {at(ENVOY_LEGS_JOB, UNIT_TEST_STEP, ENVOY_GO_FILE)} and of every other go test there runs through it"),
    (".github/actions/go-test-events-check/**", at(ENVOY_LEGS_JOB, "Check the job kept go test events", ENVOY_GO_FILE)),
) + CI_SELF + job_self("envoy-go") + go_cpu_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE)
  + ceiling_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE) + service_settings_reads(ENVOY_LEGS_JOB, ENVOY_GO_FILE)
  + install_jj(ENVOY_SKIPS_JOB, ENVOY_GO_FILE)
  + setup_go(ENVOY_LEGS_JOB, f"{ENVOY}/go.mod", ENVOY_GO_FILE)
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
