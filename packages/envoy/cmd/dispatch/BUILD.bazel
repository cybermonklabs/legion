load("//bazel:controls.bzl", "go_control_test")  # keep
load("//bazel/bun:defs.bzl", "bun_build")  # keep
load("//bazel/go:by_hand.bzl", "go_test_by_hand")  # keep
load("//bazel/go:defs.bzl", "anchored", "go_binary", "go_case_cap", "go_library", "go_tagged_inner", "go_tagged_test", "go_test", "go_test_part")
load("//bazel/go:test_pipeline.bzl", "part_of")  # keep
load("//bazel/go:workspace_sources.bzl", "workspace_sources")  # keep
load("//bazel/sh:defs.bzl", "harness_test")  # keep
load("//bazel/tools:defs.bzl", "with_tools_test")  # keep
load("//packages/envoy/scripts:defs.bzl", "dispatch_build_inner", "dispatch_build_test", "dispatch_tree_build")  # keep
load(":request_role_tests.bzl", "request_role_tests")  # keep
load(":server_variants.bzl", "dispatch_checkout_builds", "dispatch_next_release_build", "dispatch_next_release_edits", "dispatch_planted_migration_builds")  # keep
load(":test_parts.bzl", "dispatch_test_parts")  # keep
load(":test_servers.bzl", "LINE_SERVERS", "PRODUCTION_SERVER", "SERVER_TAG", "STAMPED", "dispatch_test_servers")  # keep

workspace_sources(name = "tree")

workspace_sources(
    name = "go_tree",
    kind = "go",
)

# gazelle:build_tags basebuild
# gazelle:build_tags bazel
# gazelle:build_tags e2e
# gazelle:build_tags eventwakes
# gazelle:build_tags failover
# gazelle:build_tags issuerls_previous
# gazelle:build_tags memory
# gazelle:build_tags multiprocess
# gazelle:build_tags odatrace
# gazelle:build_tags recipientorder
# gazelle:build_tags repackcheck
# gazelle:build_tags testhooks
# gazelle:build_tags twobuild
# gazelle:build_tags twobuild_release_one
# gazelle:build_tags upkeepbuild
# gazelle:build_tags versionmeasure

# keep
_MEASUREMENTS = ["TestAKeywordFillTableReadEndsBeforeTheClientsDeadlineOnTheClock"]

# keep
_EVENT_STORE_PARTS = [
    (
        "event_store_boot_test",
        "TestDispatchAppliesTheEventStoreAtBoot",
        "clickhouse_migrated",
        {"tags": [
            "cpu:4",
            "exclusive-if-local",
            "resources:memory:1500",
        ]},
    ),
    (
        "event_store_delivery_test",
        "TestDispatchSendsTheEventStoreLateCIAndEachEventOnce",
        "clickhouse_migrated",
        {"tags": [
            "cpu:4",
            "exclusive-if-local",
            "resources:memory:1500",
        ]},
    ),
    (
        "event_store_late_repository_test",
        "TestLegionReaderReadsNoRowOfARepositoryAPrivateProjectNamesAfterBoot",
        "clickhouse_migrated",
        {"tags": ["resources:memory:1500"]},
    ),
    (
        "event_store_reader_filter_test",
        "TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository",
        "clickhouse_migrated",
        {"tags": ["resources:memory:1500"]},
    ),
    (
        "event_store_silent_replica_test",
        "TestARepositoryNamedWhileAReplicaIsSilentIsHiddenFromPublicReaders",
        "clickhouse_replicas_first_migrated",
        {"tags": [
            "cpu:4",
            "exclusive-if-local",
            "resources:memory:3000",
        ]},
    ),
]

# keep
_EVENT_LINES_PARTS = {
    "dispatch_event_lines_behind_test": "TestDispatchWritesOneLineForTheRouteHeldBehindItsHoldersMention",
    "dispatch_event_lines_held_back_test": "TestDispatchWritesOneLineForEachRouteHeldBackByItsHolderOrItsConnection",
    "dispatch_event_lines_test": "TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute",
    "dispatch_event_lines_twin_test": "TestDispatchWritesOneLineForTheRouteReadAgainAfterItsForwardWhileItsTwinWaits",
    "dispatch_event_lines_unacknowledged_test": "TestDispatchWritesOneLineForTheRouteSentAgainAfterAnUnacknowledgedForward",
}

# keep
_PLAIN_BINARY = {
    "binaries": [
        {
            "flags": [
                "-tags",
                SERVER_TAG,
            ],
            "path": "$(rlocationpath :dispatch_test_plain)",
        },
        {
            "flags": [],
            "path": "$(rlocationpath :dispatch)",
        },
    ],
    "command": "envoy-dispatch",
}

# keep
_STAMPED_BINARIES = {
    binary: {
        "binaries": [{
            "flags": [
                "-tags",
                SERVER_TAG,
                "-ldflags",
                "-X main.buildCommit=" + stamp[1],
            ],
            "path": "$(rlocationpath :%s)" % binary,
        }],
        "command": stamp[0],
    }
    for binary, stamp in STAMPED.items()
}

# keep
_TEST_BINARIES = [
    _PLAIN_BINARY,
    {
        "binaries": [{
            "flags": [],
            "path": "$(rlocationpath //packages/envoy/cmd/github-native-cost)",
        }],
        "command": "github-native-cost",
    },
] + _STAMPED_BINARIES.values() + [
    {
        "binaries": [{
            "flags": [
                "-tags",
                SERVER_TAG,
                "-ldflags",
                " ".join(["-X %s=%s" % setting for setting in settings.items()]),
            ],
            "path": "$(rlocationpath :%s)" % binary,
        }],
        "command": command,
    }
    for binary, (command, settings) in LINE_SERVERS.items()
] + [{
    "binaries": [{
        "flags": [
            "-ldflags",
            " ".join(["-X %s=%s" % setting for setting in PRODUCTION_SERVER[2].items()]),
        ],
        "path": "$(rlocationpath :%s)" % PRODUCTION_SERVER[0],
    }],
    "command": PRODUCTION_SERVER[1],
}]

go_library(
    name = "dispatch_lib",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),  # keep
    importpath = "github.com/sjawhar/envoy/cmd/dispatch",
    visibility = ["//visibility:private"],
    deps = [
        "//packages/envoy/acprelay",
        "//packages/envoy/agentloop",
        "//packages/envoy/agentloop/protocols",
        "//packages/envoy/checknames",
        "//packages/envoy/cievidence",
        "//packages/envoy/cipheraddr",
        "//packages/envoy/cipherclient",
        "//packages/envoy/cipheroauth",
        "//packages/envoy/ciphertoken",
        "//packages/envoy/clock",
        "//packages/envoy/commitid",
        "//packages/envoy/dispatchsettings",
        "//packages/envoy/envoybus",
        "//packages/envoy/eventline",
        "//packages/envoy/eventstoreaccess",
        "//packages/envoy/fileerr",
        "//packages/envoy/githubrate",
        "//packages/envoy/githubrateevents",
        "//packages/envoy/going",
        "//packages/envoy/internal/buildversion",
        "//packages/envoy/internal/bus",
        "//packages/envoy/internal/cistore",
        "//packages/envoy/internal/contracts",
        "//packages/envoy/internal/dispatch/access",
        "//packages/envoy/internal/dispatch/access/lossnotes",
        "//packages/envoy/internal/dispatch/accesslog",
        "//packages/envoy/internal/dispatch/acpview",
        "//packages/envoy/internal/dispatch/agentstream",
        "//packages/envoy/internal/dispatch/api",
        "//packages/envoy/internal/dispatch/api/access",
        "//packages/envoy/internal/dispatch/api/apicode",
        "//packages/envoy/internal/dispatch/api/asks",
        "//packages/envoy/internal/dispatch/api/conversations",
        "//packages/envoy/internal/dispatch/api/core",
        "//packages/envoy/internal/dispatch/api/core/checkkit",
        "//packages/envoy/internal/dispatch/api/core/requestkit",
        "//packages/envoy/internal/dispatch/api/delivery",
        "//packages/envoy/internal/dispatch/api/documents",
        "//packages/envoy/internal/dispatch/api/github",
        "//packages/envoy/internal/dispatch/api/going",
        "//packages/envoy/internal/dispatch/api/graph/graphkit",
        "//packages/envoy/internal/dispatch/api/indexretirement",
        "//packages/envoy/internal/dispatch/api/issues",
        "//packages/envoy/internal/dispatch/api/platform",
        "//packages/envoy/internal/dispatch/api/search",
        "//packages/envoy/internal/dispatch/api/search/searchkit",
        "//packages/envoy/internal/dispatch/api/usecases",
        "//packages/envoy/internal/dispatch/app",
        "//packages/envoy/internal/dispatch/app/humadoc",
        "//packages/envoy/internal/dispatch/architecture",
        "//packages/envoy/internal/dispatch/asof",
        "//packages/envoy/internal/dispatch/auth",
        "//packages/envoy/internal/dispatch/brokertokens",
        "//packages/envoy/internal/dispatch/changeplan",
        "//packages/envoy/internal/dispatch/cievents",
        "//packages/envoy/internal/dispatch/cipher",
        "//packages/envoy/internal/dispatch/cireconcile",
        "//packages/envoy/internal/dispatch/config",
        "//packages/envoy/internal/dispatch/dashboard",
        "//packages/envoy/internal/dispatch/delivery",
        "//packages/envoy/internal/dispatch/delivery/githubfacts",
        "//packages/envoy/internal/dispatch/deliveryaudit",
        "//packages/envoy/internal/dispatch/docs",
        "//packages/envoy/internal/dispatch/docs/roombus",
        "//packages/envoy/internal/dispatch/doctext",
        "//packages/envoy/internal/dispatch/doctext/compare",
        "//packages/envoy/internal/dispatch/doctext/compare/stored",
        "//packages/envoy/internal/dispatch/doctext/editorcode",
        "//packages/envoy/internal/dispatch/duty",
        "//packages/envoy/internal/dispatch/editorengine",
        "//packages/envoy/internal/dispatch/embed",
        "//packages/envoy/internal/dispatch/embedqueue",
        "//packages/envoy/internal/dispatch/envoy",
        "//packages/envoy/internal/dispatch/events",
        "//packages/envoy/internal/dispatch/files",
        "//packages/envoy/internal/dispatch/github",
        "//packages/envoy/internal/dispatch/githubapi",
        "//packages/envoy/internal/dispatch/githubapp",
        "//packages/envoy/internal/dispatch/githubapp/ratelimit",
        "//packages/envoy/internal/dispatch/githubreads",
        "//packages/envoy/internal/dispatch/goingrun",
        "//packages/envoy/internal/dispatch/graphcensus",
        "//packages/envoy/internal/dispatch/graphstore",
        "//packages/envoy/internal/dispatch/hnswfreeze",
        "//packages/envoy/internal/dispatch/httpanswer",
        "//packages/envoy/internal/dispatch/identity",
        "//packages/envoy/internal/dispatch/inbox/inboxsql",
        "//packages/envoy/internal/dispatch/issuerecords",
        "//packages/envoy/internal/dispatch/lanerepair",
        "//packages/envoy/internal/dispatch/legion",
        "//packages/envoy/internal/dispatch/legion/statetoken",
        "//packages/envoy/internal/dispatch/memorybudget",
        "//packages/envoy/internal/dispatch/mergebot",
        "//packages/envoy/internal/dispatch/mergebot/mergebotbuild",
        "//packages/envoy/internal/dispatch/mergebot/mergebotgithub",
        "//packages/envoy/internal/dispatch/mergebot/mergebotstore",
        "//packages/envoy/internal/dispatch/mergewindow",
        "//packages/envoy/internal/dispatch/mergewindow/cancel",
        "//packages/envoy/internal/dispatch/mergewindow/conflicts",
        "//packages/envoy/internal/dispatch/model",
        "//packages/envoy/internal/dispatch/modelpace",
        "//packages/envoy/internal/dispatch/openapifiles",
        "//packages/envoy/internal/dispatch/outbox",
        "//packages/envoy/internal/dispatch/platform/routing",
        "//packages/envoy/internal/dispatch/platform/serverlog",
        "//packages/envoy/internal/dispatch/pmdoc",
        "//packages/envoy/internal/dispatch/pmdoc/schemanodes",
        "//packages/envoy/internal/dispatch/podview",
        "//packages/envoy/internal/dispatch/prclose",
        "//packages/envoy/internal/dispatch/privateprojects",
        "//packages/envoy/internal/dispatch/processes",
        "//packages/envoy/internal/dispatch/processor",
        "//packages/envoy/internal/dispatch/push",
        "//packages/envoy/internal/dispatch/push/pushstore",
        "//packages/envoy/internal/dispatch/push/webpush",
        "//packages/envoy/internal/dispatch/readiness",
        "//packages/envoy/internal/dispatch/redeliver",
        "//packages/envoy/internal/dispatch/refs",
        "//packages/envoy/internal/dispatch/rerank",
        "//packages/envoy/internal/dispatch/retry",
        "//packages/envoy/internal/dispatch/reviewer",
        "//packages/envoy/internal/dispatch/roles",
        "//packages/envoy/internal/dispatch/rolesend",
        "//packages/envoy/internal/dispatch/routes",
        "//packages/envoy/internal/dispatch/safedeletehooks",
        "//packages/envoy/internal/dispatch/startup",
        "//packages/envoy/internal/dispatch/store",
        "//packages/envoy/internal/dispatch/store/advisorystore",
        "//packages/envoy/internal/dispatch/store/dpopreplay",
        "//packages/envoy/internal/dispatch/store/peoplestore",
        "//packages/envoy/internal/dispatch/store/projectowners",
        "//packages/envoy/internal/dispatch/subjectnames",
        "//packages/envoy/internal/dispatch/telemetry",
        "//packages/envoy/internal/dispatch/text",
        "//packages/envoy/internal/dispatch/texttreefill",
        "//packages/envoy/internal/dispatch/textversions",
        "//packages/envoy/internal/dispatch/upkeep",
        "//packages/envoy/internal/dispatch/versions",
        "//packages/envoy/internal/dispatch/workflowstore",
        "//packages/envoy/internal/logging",
        "//packages/envoy/internal/mergestate",
        "//packages/envoy/internal/metrics",
        "//packages/envoy/internal/oidc",
        "//packages/envoy/internal/pglisten",
        "//packages/envoy/internal/pgmigrate",
        "//packages/envoy/internal/principal",
        "//packages/envoy/internal/redact",
        "//packages/envoy/internal/weborigin",
        "//packages/envoy/listenerwire",
        "//packages/envoy/listenfd",
        "//packages/envoy/natsconn",
        "//packages/envoy/natscred",
        "//packages/envoy/natsgrant",
        "//packages/envoy/natsurl",
        "//packages/envoy/oplimit",
        "//packages/envoy/pace",
        "//packages/envoy/pgdsn",
        "//packages/envoy/poolguard",
        "//packages/envoy/roleresolution",
        "@com_github_google_go_github_v93//github",
        "@com_github_google_uuid//:uuid",
        "@com_github_jackc_pgerrcode//:pgerrcode",
        "@com_github_jackc_pgx_v5//:pgx",
        "@com_github_jackc_pgx_v5//pgconn",
        "@com_github_jackc_pgx_v5//pgxpool",
        "@com_github_nats_io_nats_go//:nats_go",
        "@com_github_pmezard_go_difflib//difflib",
        "@org_golang_x_oauth2//google",
        "@org_golang_x_sys//unix",
    ],
)

go_binary(
    name = "dispatch",
    embed = [":dispatch_lib"],
    visibility = ["//visibility:public"],
)

# keep
go_binary(
    name = "dispatch_editor",
    embed = [":dispatch_lib"],
    gotags = [
        "editorengine",
        "netgo",
        "osusergo",
    ],
    pure = "off",
)

# keep
go_binary(
    name = "dispatch_audited",
    embed = [":dispatch_lib"],
    pure = "on",
    race = "off",
    visibility = ["//packages/envoy/internal/storeaudit:__pkg__"],
)

# keep
alias(
    name = "dispatch_audited_testhooks",
    actual = ":dispatch_test_plain",
    visibility = ["//packages/envoy/internal/storeaudit:__pkg__"],
)

# keep
dispatch_test_servers()

# keep
dispatch_checkout_builds(
    name = "checkout_builds",
    testonly = True,
    gotags = [SERVER_TAG],
    server = ":dispatch_test_plain",
    stamp = STAMPED["dispatch_test_c1"][1],
    stamped = ":dispatch_test_c1",
)

_DISPATCH_TEST_DATA = glob(["testdata/**"]) + [":" + name for name in LINE_SERVERS] + [
    ":" + PRODUCTION_SERVER[0],
    ":dispatch",
    ":dispatch_test_c1",
    ":dispatch_test_c2",
    ":dispatch_test_decisions_b",
    ":dispatch_test_merge_group_cancel",
    ":dispatch_test_nats_down",
    ":dispatch_test_worker_alone",
    ":dispatch_test_plain",
    "//packages/envoy/cmd/github-native-cost",
    "//packages/envoy/dispatchlog:testdata/json.stderr",
    "//packages/envoy/dispatchlog:testdata/text.stderr",
    "//packages/envoy/githubreceipts:all_files",
    "//packages/envoy/going:decision_models.json",
    "//packages/envoy/internal/dispatch/embedqueue:testdata/main_coverage_query.sql",
    "//packages/envoy/internal/dispatch/embedqueue:testdata/head_coverage_query.sql",
    "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",
    "//packages/envoy/internal/dispatch/pmdoc:schema/blocks.json",
    "//packages/envoy/internal/dispatch/store:files_migrations_any",
    "//packages/envoy/internal/dispatch/store:testdata/dropped_schema.sql",
    "//packages/envoy/internal/dispatch/telemetry:testdata",
    "//packages/envoy/internal/dispatch/text:testdata/dispatch-href-references.json",
    "//packages/envoy/internal/dispatch/text:testdata/dispatch-text-references.json",
    "//bazel/tools:duckdb",
]

# keep
_MERGE_BOT_RUNTIME = dict(
    size = "medium",
    timeout = "moderate",
    of = "dispatch_openapi_document_test",
    data = [
        "testdata/merge-bot-runtime/jobs.json",
        ":checkout_builds",
        "//packages/envoy/cmd/merge-window",
        "//plugins/pi-dispatch:dispatch_cli_bundle",
    ],
    deadline = 120,
    env = {
        "ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY]),
        "DISPATCH_MERGE_BOT_RUNTIME_BUILDS": "$(rlocationpath :checkout_builds)",
        "DISPATCH_TEST_CLI": "$(rlocationpath //plugins/pi-dispatch:dispatch_cli_bundle)",
        "DISPATCH_MERGE_BOT_RUNTIME_WORKER": "$(rlocationpath //packages/envoy/cmd/merge-window)",
    },
    shared = True,
    tags = [
        "cpu:4",
        "resources:memory:2900",
    ],
    tools = [
        "bun",
        "git",
    ],
)

# keep
_MERGE_BOT_SMALL_RUNTIME = _MERGE_BOT_RUNTIME | dict(
    size = "small",
    timeout = "short",
    deadline = 60,
)

# keep
_BOOT_READS_TESTS = {
    "boot_reads_backfill_test": "TestTheServersLoopsReadNoCIBesideTheBackfill",
    "boot_reads_production_test": "TestTheServerAtBootRepairsOnlyWhatItsRecordProvesMissing",
}

# keep
_RESULTS_READS_PARTS = {
    "dispatch_merge_bot_results_event_test": "event",
    "dispatch_merge_bot_results_records_test": "records",
    "dispatch_merge_bot_results_warm_record_test": "warm-record",
}

# keep
_GROUP_CI_PARTS = {
    "dispatch_merge_bot_group_ci_green_test": "ci-green-without-agent-result",
    "dispatch_merge_bot_group_ci_ok_green_test": "ci-ok-green-without-agent-result",
    "dispatch_merge_bot_group_ci_ok_red_test": "ci-ok-red-with-agent-pass",
    "dispatch_merge_bot_group_ci_red_test": "ci-red-with-agent-pass",
}

# keep
# Each case of TestMergeBotStagingRuntime starts its own Dispatch server, and the cases run at once.
# These subtests run in small targets of their own, so that each target runs fewer servers at once.
# The land subtest stays in dispatch_merge_bot_runtime_test: its skip-merge control waits a whole
# minute for a landing, and a small target's 60 s deadline stops each wait at about 45 s.
# Only push-ci checks a staging with //packages/envoy/cmd/merge-bot-check. Red has two targets below.
_MERGE_BOT_RUNTIME_PARTS = {
    "group": dict(name = "dispatch_merge_bot_runtime_group_test"),
    "inactive": dict(name = "dispatch_merge_bot_runtime_inactive_test"),
    "push-ci": dict(
        name = "dispatch_merge_bot_runtime_push_ci_test",
        data = _MERGE_BOT_SMALL_RUNTIME["data"] + [
            "//packages/envoy/cmd/merge-bot-check",
            "//packages/envoy/cmd/merge-bot-check:testdata/staging/synthetic-pass.json",
        ],
        env = _MERGE_BOT_SMALL_RUNTIME["env"] | {
            "DISPATCH_MERGE_BOT_RUNTIME_CHECKER": "$(rlocationpath //packages/envoy/cmd/merge-bot-check)",
        },
    ),
    "refs": dict(name = "dispatch_merge_bot_runtime_refs_test"),
    "staging": dict(name = "dispatch_merge_bot_runtime_staging_test"),
    "tell": dict(name = "dispatch_merge_bot_runtime_tell_test"),
}

# keep
# The red subtest starts seven servers at once, one for each case.
# dispatch_merge_bot_runtime_red_metadata_test runs these three cases, and
# dispatch_merge_bot_runtime_red_test runs the others.
_RED_METADATA_CASES = [
    "incomplete",
    "missing",
    "stale",
]

# keep
_LIVE_TESTS = {
    "deploys_test": ["TestDeploysByGeneration"],
    "github_counts_test": [
        "TestGitHubCountsServerCountsResultsAndProxyCallsApart",
        "TestGitHubCountsServerListsTheCoveredRepositoriesToAService",
        "TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson",
        "TestGitHubQuotaOnRunningDispatch",
    ],
    "results_ci_test": [
        "TestTheResultsCommandReadsCIFromTheEventFedRecord",
        "TestTheResultsRoutesReadAMissingCheckRunAndStatusNotKnownUntilTheyArrive",
    ],
    "results_rules_ambiguous_event_test": ["TestResultsRulesReadTwoRunsOfOneNameAsAmbiguousInEventMode"],
    "results_rules_ambiguous_test": ["TestResultsRulesReadTwoRunsOfOneNameAsAmbiguous"],
    "results_rules_attempts_event_test": ["TestResultsRulesRecordEachWorkflowRunAttemptInEventMode"],
    "results_rules_attempts_test": ["TestResultsRulesRecordEachWorkflowRunAttempt"],
    "results_rules_branch_back_test": [
        "TestResultsRulesResolveThroughTheMapOfTheCommitTheBranchMovesBackTo",
        "TestResultsRulesResolveThroughTheMapOfTheCommitTheBranchMovesBackToInEventMode",
    ],
    "results_rules_captured_heads_event_test": ["TestResultsRulesReadTheCapturedHeadsInEventMode"],
    "results_rules_captured_heads_test": ["TestResultsRulesReadTheCapturedHeads"],
    "results_rules_ci_app_event_test": ["TestResultsRulesCountOnlyTheCIAppsRunInEventMode"],
    "results_rules_ci_app_test": ["TestResultsRulesCountOnlyTheCIAppsRun"],
    "results_rules_control_test": [
        "TestResultsRulesRefuseAPassWithNoNegativeControl",
        "TestResultsRulesRefuseAPassWithNoNegativeControlInEventMode",
    ],
    "results_rules_cost_event_test": ["TestResultsRulesCostNoRequestAndOneStatementInEventMode"],
    "results_rules_cost_test": ["TestResultsRulesCostNoRequestAndOneStatement"],
    "results_rules_import_event_test": ["TestResultsRulesImportTheMapInEventMode"],
    "results_rules_import_test": ["TestResultsRulesImportTheMap"],
    "results_rules_renamed_job_event_test": ["TestResultsRulesResolveARenamedJobThroughTheMapInEventMode"],
    "results_rules_renamed_job_test": ["TestResultsRulesResolveARenamedJobThroughTheMap"],
    "results_rules_repository_test": [
        "TestResultsRulesNameEachChecksRepository",
        "TestResultsRulesNameEachChecksRepositoryInEventMode",
    ],
    "results_rules_unrecorded_suite_test": ["TestResultsRulesReadTheRowsWhoseRecordLacksASuite"],
    "results_rules_whole_read_test": [
        "TestResultsRulesReadWholeAHeadWhoseRecordLacksASuite",
        "TestResultsRulesRepairAMarkedAliasOfARunningHead",
    ],
    "served_addresses_test": ["TestServedAddressesLive"],
    "trusted_proxy_test": ["TestTrustedProxyLive"],
}

# keep
_LIVE_ENV = {
    "DISPATCH_TEST_CLI": "$(rlocationpath //plugins/pi-dispatch:dispatch_cli_bundle)",
}

# keep
_LIVE_DATA = [
    ":dispatch",
    ":dispatch_test_plain",
    "//packages/envoy/cmd/dev-oidc-issuer",
    "//packages/envoy/cmd/listener",
    "//packages/envoy/internal/dispatch/api:recorded_ci",
    "//plugins/pi-dispatch:dispatch_cli_bundle",
]

# keep
_LIVE_BINARIES = [_PLAIN_BINARY] + [
    {
        "binaries": [{
            "flags": [],
            "path": "$(rlocationpath %s)" % binary,
        }],
        "command": command,
    }
    for command, binary in [
        ("dev-oidc-issuer", "//packages/envoy/cmd/dev-oidc-issuer"),
        ("envoy-listener", "//packages/envoy/cmd/listener"),
    ]
]

# keep
_DISPATCH_TEST_PARTS = [
    dict(
        cases = ["TestAFixedAnswerCarriesEachHeaderOfAnOrdinaryRefusal"],
        rule = dict(
            name = "dispatch_fixed_answer_headers_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestDispatchBootsWhileItsEventStoreRefuses"],
        rule = dict(
            name = "event_store_refused_boot_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        args = ["-test.parallel=1"],
        cases = [
            "TestAProcessReportsASilentNATSCutWithinSeconds",
            "TestARollingUpdatesSuccessorHandsEachMentionTheOldProcessLeftOnce",
            "TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
            "TestHNSWFreezeDiscoversATableCreatedAfterItsFirstPass",
            "TestHNSWFreezeReportsTheOldSnapshotCutoffAndUnchangedXID",
            "TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses",
            "TestHNSWFreezeSkipsIndexesAndNonHNSWHeaps",
            "TestHNSWFreezeSkipsIndexesAndNonHNSWHeapsWhenACheckpointRunsBeforeThePass",
            "TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument",
            "TestSIGTERMWithBlockedWholeAnswerDrainsBeforeStopGrace",
            "TestSIGTERMWithOpenStreamsExitsPromptlyAndSettlesTheOwedDocument",
            "TestTheFirstFreezePassNamesEveryHNSWTableAndItsAge",
        ],
        rule = dict(
            name = "dispatch_alone_test",
            size = "medium",
            timeout = "moderate",
            of = "dispatch_test",
            case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_alone_test.tsv",
            deadline = 120,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        args = ["-test.parallel=1"],
        cases = [
            "TestASearchIndexStepLetsAnAutomaticVacuumFinish",
            "TestHNSWFreezeLeavesWraparoundAutovacuumAndRetriesLater",
            "TestHNSWFreezeLetsPostgresCancelOrdinaryAutovacuum",
        ],
        rule = dict(
            name = "dispatch_autovacuum_test",
            size = "medium",
            timeout = "moderate",
            of = "dispatch_test",
            deadline = 120,
            services = ["postgres_autovacuum"],
            shared = True,
        ),
    ),
    dict(
        args = ["-test.parallel=1"],
        cases = [
            "TestDispatchShutdownEndsByTheExitDeadlineWhileALeasedPassWaitsOnTheStalledPublisher",
            "TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget",
        ],
        rule = dict(
            name = "dispatch_process_bounds_test",
            size = "medium",
            timeout = "moderate",
            of = "dispatch_test",
            deadline = 120,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestSIGTERMWhileAWriteWaitsOnALockCommitsItAndAnswersBeforeExit"],
        rule = dict(
            name = "dispatch_waiting_write_stop_test",
            size = "medium",
            timeout = "moderate",
            of = "dispatch_test",
            deadline = 120,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = [
            "TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer",
            "TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServerPart2",
            "TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServerPart3",
            "TestTheV2IssueFiltersAnswerOnABuiltServer",
        ],
        rule = dict(
            name = "dispatch_issue_list_test",
            size = "medium",
            timeout = "moderate",
            of = "dispatch_test",
            deadline = 120,
            services = ["postgres_dispatch"],
            shared = True,
            tags = [
                "cpu:4",
                "resources:memory:3600",
            ],
        ),
    ),
    dict(
        args = ["-test.parallel=2"],
        cases = [
            "TestAServerWhoseBusHandshakeHangsServesAfterTheBound",
            "TestMigrateExitsNonZeroWhenARequiredPassFails",
        ],
        rule = dict(
            name = "dispatch_migrate_bounds_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestAProcessStartedWhileNATSIsDownServesAndConnectsLater"],
        rule = dict(
            name = "dispatch_nats_down_start_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestTheBackfillStep"],
        rule = dict(
            name = "dispatch_backfill_step_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestMigrateBreaksAFileOffOnceASaveHasWaitedThreeSeconds"],
        rule = dict(
            name = "dispatch_migrate_held_saves_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        args = ["-test.parallel=1"],
        cases = ["TestMigrateWaitNamesEveryMissingPrerequisite"],
        rule = dict(
            name = "dispatch_migrate_prerequisites_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres"],
            shared = True,
        ),
    ),
    dict(
        cases = [
            "TestOpenAPIDocumentLive",
            "TestOpenAPIDocumentRendersOnTheFirstRequest",
        ],
        rule = dict(
            name = "dispatch_openapi_document_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            data = [
                ":dispatch",
                ":dispatch_test_plain",
                "//packages/contracts:files_schemas_dispatch_openapiany_all",
            ],
            deadline = 60,
            env = {"ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY])},
            gotags = ["bazel"],
            shared_inner = True,
        ),
    ),
    dict(
        cases = [
            "TestTheProductionBinaryHoldsNoHookPath",
            "TestTheProductionBuildRefusesTheTestReranker",
            "TestTheProductionBuildTakesEveryVariableOfTheLoadTestsCopy",
            "TestTheProductionMigrateNamesEveryTestSettingBeforeItOpensTheDatabase",
            "TestTheProductionServerAnswersARepeatUnderAKeyWithTheFirstAnswer",
            "TestTheProductionServerAnswersTheNewIssueSettingsOfItsDeployment",
            "TestTheProductionServerRefusesToStartWithATestSetting",
            "TestTheProductionServerServesNoHook",
            "TestTheProductionSettingsTableHoldsNoTestSetting",
            "TestTheProductionWorkerRetiresTheWholeOlderSearchUpkeep",
        ],
        rule = dict(
            name = "dispatch_production_build_test",
            size = "small",
            timeout = "short",
            of = "dispatch_openapi_document_test",
            data = [
                ":dispatch",
                ":dispatch_test_plain",
                "//packages/envoy/loadtest:cluster/manifests/dispatch.yaml",
            ],
            deadline = 60,
            env = {"ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY])},
            services = ["postgres"],
            shared = True,
        ),
    ),
    dict(
        cases = [
            "TestAnOlderBuildServesOverANewerStoreSchema",
            "TestLegionObservationsProcess",
        ],
        rule = dict(
            name = "dispatch_checkout_builds_test",
            size = "small",
            timeout = "short",
            of = "dispatch_openapi_document_test",
            data = [
                ":checkout_builds",
                ":dispatch",
                ":dispatch_test_plain",
                "//packages/contracts:files_schemas_dispatch_openapiany_all",
                "//packages/envoy/internal/dispatch/pmdoc:schema/blocks.json",
            ],
            deadline = 60,
            env = {
                "DISPATCH_CHECKOUT_BUILDS": "$(rlocationpath :checkout_builds)",
                "ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY]),
            },
            shared = True,
            tags = [
                "cpu:2",
                "resources:memory:4300",
            ],
        ),
    ),
    dict(
        args = [
            "-test.skip",
            anchored(["TestMergeBotStagingRuntime"]) + "/" + anchored(_MERGE_BOT_RUNTIME_PARTS.keys() + ["red"]),
        ],
        cases = ["TestMergeBotStagingRuntime"],
        rule = _MERGE_BOT_RUNTIME | dict(
            name = "dispatch_merge_bot_runtime_test",
            case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_merge_bot_runtime_test.tsv",
        ),
    ),
    dict(
        cases = ["TestMergeBotOneJobLandReadOfAFailedTestOrNoArtifact"],
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = "dispatch_merge_bot_one_job_test"),
    ),
    dict(
        cases = ["TestMergeBotOneJobLandReadOfAFailedBuild"],
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = "dispatch_merge_bot_one_job_build_test"),
    ),
    dict(
        cases = ["TestMergeBotResultsApplyEachCheckToItsBranchRuntime"],
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = "dispatch_merge_bot_results_test"),
    ),
    dict(
        args = [
            "-test.skip",
            "|".join([
                anchored([case]) + "/" + anchored(parts.values())
                for case, parts in [
                    ("TestMergeBotResultsReadsRuntime", _RESULTS_READS_PARTS),
                    ("TestMergeGroupCIAndDispatchResultsAreIndependent", _GROUP_CI_PARTS),
                ]
            ]),
        ],
        cases = [
            "TestMergeGroupCIAndDispatchResultsAreIndependent",
            "TestMergeBotResultsReadsRuntime",
        ],
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = "dispatch_merge_bot_results_group_ci_test"),
    ),
] + [
    dict(
        cases = ["TestMergeBotResultsReadsRuntime"],
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = name),
        subtests = [subtest],
    )
    for name, subtest in _RESULTS_READS_PARTS.items()
] + [
    dict(
        cases = ["TestMergeGroupCIAndDispatchResultsAreIndependent"],
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = name),
        subtests = [subtest],
    )
    for name, subtest in _GROUP_CI_PARTS.items()
] + [
    dict(
        cases = ["TestMergeBotStagingRuntime"],
        rule = _MERGE_BOT_SMALL_RUNTIME | rule,
        subtests = [subtest],
    )
    for subtest, rule in _MERGE_BOT_RUNTIME_PARTS.items()
] + [
    dict(
        args = [
            "-test.skip",
            anchored(["TestMergeBotStagingRuntime"]) + "/" + anchored(["red"]) + "/" + anchored(_RED_METADATA_CASES),
        ],
        cases = ["TestMergeBotStagingRuntime"],
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = "dispatch_merge_bot_runtime_red_test"),
        subtests = ["red"],
    ),
    dict(
        cases = ["TestMergeBotStagingRuntime"],
        leaves = _RED_METADATA_CASES,
        rule = _MERGE_BOT_SMALL_RUNTIME | dict(name = "dispatch_merge_bot_runtime_red_metadata_test"),
        subtests = ["red"],
    ),
] + [
    dict(
        cases = ["TestMergeBotStagingRuntimeRecoveryOnTheNextPoll"],
        rule = _MERGE_BOT_RUNTIME | dict(name = "dispatch_merge_bot_recovery_test"),
    ),
    dict(
        cases = ["TestEachRuntimeControlFindsEachAnchorOnce"],
        rule = dict(
            name = "dispatch_merge_bot_runtime_anchors_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            data = ["//packages/envoy:go_tree"],
            deadline = 60,
            services = [],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestDispatchNamesAMissingStreamAgainEachMinute"],
        rule = dict(
            name = "dispatch_missing_stream_line_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = [],
            shared = True,
        ),
    ),
    dict(
        cases = [
            "TestALaterConnectionOfTheStartGoesToTheServerThatTheFirstIsOn",
            "TestASilentNATSHoldsNoLaterConnectionOfTheStart",
        ],
        rule = dict(
            name = "dispatch_silent_nats_start_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = [],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestAStepOnProcessWithoutADashboardKeepsTheDatabaseDiagnosticUntilItsRegistrationConnectionRecovers"],
        rule = dict(
            name = "dispatch_step_without_dashboard_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestTheStatusesOnlyBackfillClearsAGapPerContext"],
        rule = dict(
            name = "dispatch_statuses_backfill_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestTheServerStartHandsEveryConnectionTheSeedItReadOnce"],
        rule = dict(
            name = "dispatch_nats_credential_start_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = [
            "TestAFullLogPipeHoldsNoReadThatEnrollsTheBrokerSession",
            "TestAFullLogPipeHoldsNoRequestAndHidesNoAbandonedAccessLine",
            "TestAStopBeforeTheRoutesOpenKeepsItsLinesPastAFullLogQueue",
        ],
        rule = dict(
            name = "dispatch_blocked_log_pipe_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestAFullLogPipeHoldsNoFailedWrite"],
        rule = dict(
            name = "dispatch_full_log_pipe_write_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestTheArchitectureStartMarkAndItsReadEndWhileStandardErrorIsHeld"],
        rule = dict(
            name = "dispatch_scheduled_lease_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestASignalledStopExitsByItsBudgetWithStandardErrorHeld"],
        rule = dict(
            name = "dispatch_signalled_stop_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestAStopAServeFailureBeganEndsItsWriteByTheFailureWithStandardErrorHeld"],
        rule = dict(
            name = "dispatch_failed_serve_stop_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestAProcessWithTheArmsOffPrewarmsTheMeaningGraphs"],
        rule = dict(
            name = "dispatch_meaning_prewarm_start_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
    dict(
        cases = ["TestSettingsReachTheirReaders"],
        rule = dict(
            name = "dispatch_settings_readers_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    ),
] + [
    dict(
        cases = [case],
        rule = dict(
            name = name,
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
            shared = True,
        ),
    )
    for name, case in _EVENT_LINES_PARTS.items()
] + [
    dict(
        cases = _LIVE_TESTS["deploys_test"],
        rule = dict(
            name = "deploys_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            data = _LIVE_DATA,
            deadline = 60,
            env = _LIVE_ENV | {"ENVOY_TEST_BINARIES": json.encode(_LIVE_BINARIES)},
            shared_inner = True,
            tags = [
                "cpu:2",
                "resources:memory:2400",
            ],
            tools = ["bun"],
        ),
    ),
] + [
    dict(
        cases = cases,
        rule = dict(
            name = name,
            of = "deploys_test",
            shared = True,
            tools = ["bun"],
        ),
    )
    for name, cases in _LIVE_TESTS.items()
    if name != "deploys_test"
] + [
    dict(
        cases = [case],
        rule = dict(
            name = name,
            of = "deploys_test",
            check = "//packages/envoy/scripts:require_each_go_test_pass",
            data = [
                "testdata/production-github-loops.env",
                "//packages/envoy/scripts:files_fixtures_github_recorded_any",
            ],
            shared = True,
            tools = [
                "bun",
                "jq",
            ],
        ),
    )
    for name, case in _BOOT_READS_TESTS.items()
] + [
    dict(
        cases = ["TestEachPrioritiesReadIsTimedUnderItsFormAndItsLineNamesTheBuild"],
        rule = dict(
            name = "priorities_requests_test",
            of = "deploys_test",
            data = _LIVE_DATA + [":dispatch_test_c1"],
            env = _LIVE_ENV | {"ENVOY_TEST_BINARIES": json.encode(_LIVE_BINARIES + [_STAMPED_BINARIES["dispatch_test_c1"]])},
            tools = ["bun"],
        ),
    ),
] + [
    dict(
        cases = cases,
        rule = dict(
            name = name,
            size = "small",
            timeout = "short",
            of = "dispatch_openapi_document_test",
            data = [
                ":dispatch",
                ":dispatch_test_plain",
                postgres,
                tree,
            ],
            deadline = 60,
            env = {
                "DISPATCH_TEST_LAZY_TEMPLATES": "1",
                "ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY]),
                variable: "$(rlocationpath %s)" % postgres,
            },
            services = ["postgres"],
            shared = True,
            tags = tags,
        ),
    )
    for name, variable, postgres, tree, tags, cases in [
        (
            "dispatch_builtin_boot_test",
            "DISPATCH_TEST_POSTGRES17",
            "//bazel/postgres:bin_postgres17",
            "//bazel/postgres:postgres17",
            [
                "cpu:4",
                "resources:memory:3000",
            ],
            [
                "TestABootLeavesAnOlderVectorThatAnotherRoleOwns",
                "TestDispatchBootsAndSearchesWithoutPgTextsearch",
            ],
        ),
        (
            "dispatch_ranker_states_test",
            "DISPATCH_TEST_POSTGRES",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:postgres",
            [
                "cpu:4",
                "resources:memory:3000",
            ],
            [
                "TestABootRefusesADatabaseWhoseServerNoLongerLoadsPgTextsearch",
                "TestAFreshDatabaseOnAnUnloadedServerTakesTheBuiltinPathAndSaysSo",
                "TestARefusedCreationOfPgTextsearchTakesTheBuiltinPathAndSaysWhy",
            ],
        ),
        (
            "dispatch_ranker_move_test",
            "DISPATCH_TEST_POSTGRES",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:postgres",
            [
                "cpu:4",
                "resources:memory:4000",
            ],
            ["TestADatabaseMigratedWithoutPgTextsearchTakesBM25OnceItsServerLoadsIt"],
        ),
        (
            "dispatch_bm25_indexes_test",
            "DISPATCH_TEST_POSTGRES",
            "//bazel/postgres:bin_postgres",
            "//bazel/postgres:postgres",
            [
                "cpu:3",
                "resources:memory:2500",
            ],
            ["TestABootOnADatabaseWithBM25IndexesRanksWithBM25AtOnce"],
        ),
    ]
]

# keep
go_test(
    name = "abort_bound_test",
    size = "small",
    timeout = "short",
    srcs = ["abort_bound_test.go"],
    deps = ["//packages/envoy/internal/dispatch/store"],
)

go_test(
    name = "dispatch_test",
    size = "medium",  # keep
    timeout = "moderate",  # keep
    srcs = glob(
        ["*_test.go"],
        exclude = ["abort_bound_test.go"],
    ),  # keep
    args = [
        "-test.skip",
        anchored([case for _, case, _, _ in _EVENT_STORE_PARTS] + [case for part in _DISPATCH_TEST_PARTS if "subtests" not in part for case in part["cases"]] + _MEASUREMENTS),
    ],  # keep
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_test.tsv",
    data = _DISPATCH_TEST_DATA + [":go_files"],  # keep
    deadline = 120,  # keep
    embed = [":dispatch_lib"],
    embedsrcs = ["ci-backfill-job.jq"],
    env = {
        "DUCKDB": "$(rlocationpath //bazel/tools:duckdb)",
        "ENVOY_TEST_BINARIES": json.encode(_TEST_BINARIES),
    },  # keep
    services = ["postgres_dispatch"],  # keep
    shards = 24,  # keep
    tags = ["cpu:2"],  # keep
    tools = [
        "git",
        "jq",
    ],  # keep
    visibility = [
        "//packages/envoy:__pkg__",
        "//packages/envoy/scripts:__pkg__",
    ],  # keep
    deps = [
        "//packages/envoy/acprelay",
        "//packages/envoy/agentloop",
        "//packages/envoy/checknames",
        "//packages/envoy/cievidence",
        "//packages/envoy/cipherfake",
        "//packages/envoy/cipherfake/accountsession",
        "//packages/envoy/cipheroauth",
        "//packages/envoy/ciphertoken",
        "//packages/envoy/ciphertoken/ciphertokentest",
        "//packages/envoy/cipherwire",
        "//packages/envoy/cirecord",
        "//packages/envoy/cirecord/cirecordtest",
        "//packages/envoy/clock",
        "//packages/envoy/clock/clocktest",
        "//packages/envoy/consumernames",
        "//packages/envoy/contractshape",
        "//packages/envoy/dispatchlog",
        "//packages/envoy/dispatchlog/dispatchlogtest",
        "//packages/envoy/dispatchsettings/settingstest",
        "//packages/envoy/dispatchwire",
        "//packages/envoy/envoybus",
        "//packages/envoy/envoybus/envoybustest",
        "//packages/envoy/eventline/eventlinetest",
        "//packages/envoy/eventstoreaccess",
        "//packages/envoy/githubrate",
        "//packages/envoy/githubrateevents",
        "//packages/envoy/githubreceipts",
        "//packages/envoy/going",
        "//packages/envoy/going/agentwire",
        "//packages/envoy/hosttool",
        "//packages/envoy/internal/bus",
        "//packages/envoy/internal/cistore",
        "//packages/envoy/internal/cmdtest",
        "//packages/envoy/internal/contracts",
        "//packages/envoy/internal/dispatch/access",
        "//packages/envoy/internal/dispatch/accesslog",
        "//packages/envoy/internal/dispatch/accesslog/accesslogtest",
        "//packages/envoy/internal/dispatch/acpview",
        "//packages/envoy/internal/dispatch/agentstream",
        "//packages/envoy/internal/dispatch/agentstream/agentstreamtest",
        "//packages/envoy/internal/dispatch/agreements",
        "//packages/envoy/internal/dispatch/api",
        "//packages/envoy/internal/dispatch/api/apicode",  # keep
        "//packages/envoy/internal/dispatch/api/apitest",
        "//packages/envoy/internal/dispatch/api/callerheadertest",
        "//packages/envoy/internal/dispatch/api/continuation",
        "//packages/envoy/internal/dispatch/api/conversations",
        "//packages/envoy/internal/dispatch/api/core",
        "//packages/envoy/internal/dispatch/api/core/checkkit",
        "//packages/envoy/internal/dispatch/api/core/requestkit",
        "//packages/envoy/internal/dispatch/api/delivery",
        "//packages/envoy/internal/dispatch/api/documents",
        "//packages/envoy/internal/dispatch/api/graph/graphkit",
        "//packages/envoy/internal/dispatch/api/issues",
        "//packages/envoy/internal/dispatch/api/issues/issuekit",
        "//packages/envoy/internal/dispatch/api/legion",
        "//packages/envoy/internal/dispatch/api/platform",
        "//packages/envoy/internal/dispatch/api/search",
        "//packages/envoy/internal/dispatch/api/search/searchkit",
        "//packages/envoy/internal/dispatch/api/usecases",
        "//packages/envoy/internal/dispatch/apirefusal",
        "//packages/envoy/internal/dispatch/app",
        "//packages/envoy/internal/dispatch/architecture",
        "//packages/envoy/internal/dispatch/asks",
        "//packages/envoy/internal/dispatch/asks/rows",
        "//packages/envoy/internal/dispatch/asof",
        "//packages/envoy/internal/dispatch/auth",
        "//packages/envoy/internal/dispatch/benchtime",
        "//packages/envoy/internal/dispatch/brokertokens",
        "//packages/envoy/internal/dispatch/cichecks",
        "//packages/envoy/internal/dispatch/cievents",
        "//packages/envoy/internal/dispatch/cievents/cieventstest",
        "//packages/envoy/internal/dispatch/cipher",
        "//packages/envoy/internal/dispatch/cireconcile",
        "//packages/envoy/internal/dispatch/config",
        "//packages/envoy/internal/dispatch/dashboard",
        "//packages/envoy/internal/dispatch/delivery",
        "//packages/envoy/internal/dispatch/displaymodel",
        "//packages/envoy/internal/dispatch/docs",
        "//packages/envoy/internal/dispatch/docs/docspeer",
        "//packages/envoy/internal/dispatch/docs/docstest",
        "//packages/envoy/internal/dispatch/docs/docstest/schemapage",
        "//packages/envoy/internal/dispatch/docs/roombus",
        "//packages/envoy/internal/dispatch/doctext",
        "//packages/envoy/internal/dispatch/doctext/doctexttest",
        "//packages/envoy/internal/dispatch/duty",
        "//packages/envoy/internal/dispatch/editorengine",
        "//packages/envoy/internal/dispatch/embed",
        "//packages/envoy/internal/dispatch/embedqueue",
        "//packages/envoy/internal/dispatch/envoy",
        "//packages/envoy/internal/dispatch/events",
        "//packages/envoy/internal/dispatch/files",
        "//packages/envoy/internal/dispatch/files/filestest",
        "//packages/envoy/internal/dispatch/github/githubtest",
        "//packages/envoy/internal/dispatch/githubapi",
        "//packages/envoy/internal/dispatch/githubapp",
        "//packages/envoy/internal/dispatch/githubapp/ratelimit",
        "//packages/envoy/internal/dispatch/githubreads",
        "//packages/envoy/internal/dispatch/githubreads/githubreadstest",
        "//packages/envoy/internal/dispatch/graphcensus",
        "//packages/envoy/internal/dispatch/graphstore",
        "//packages/envoy/internal/dispatch/graphstore/graphseedtest",
        "//packages/envoy/internal/dispatch/graphstore/graphstoretest",
        "//packages/envoy/internal/dispatch/hnswfreeze",
        "//packages/envoy/internal/dispatch/hnswfreeze/freezetest",
        "//packages/envoy/internal/dispatch/horizontest",
        "//packages/envoy/internal/dispatch/httpanswer",
        "//packages/envoy/internal/dispatch/identity",
        "//packages/envoy/internal/dispatch/itemblocks",
        "//packages/envoy/internal/dispatch/lanerepair",
        "//packages/envoy/internal/dispatch/legion/legiontest",
        "//packages/envoy/internal/dispatch/memorybudget",
        "//packages/envoy/internal/dispatch/mergebot",
        "//packages/envoy/internal/dispatch/mergebot/mergebotgithub",
        "//packages/envoy/internal/dispatch/mergebot/mergebotstore",
        "//packages/envoy/internal/dispatch/mergebot/runner",
        "//packages/envoy/internal/dispatch/mergewindow",
        "//packages/envoy/internal/dispatch/mergewindow/cancel",
        "//packages/envoy/internal/dispatch/mergewindow/conflicts",
        "//packages/envoy/internal/dispatch/mergewindow/mergewindowtest",
        "//packages/envoy/internal/dispatch/model",
        "//packages/envoy/internal/dispatch/modelpace",
        "//packages/envoy/internal/dispatch/modeltest",
        "//packages/envoy/internal/dispatch/openapifiles/openapifilestest",
        "//packages/envoy/internal/dispatch/outbox",
        "//packages/envoy/internal/dispatch/platform/routing",
        "//packages/envoy/internal/dispatch/pmdoc",
        "//packages/envoy/internal/dispatch/pmdoc/heavybodies",
        "//packages/envoy/internal/dispatch/pmdoc/pmdoctest",
        "//packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted",
        "//packages/envoy/internal/dispatch/pmdoc/schemanodes",
        "//packages/envoy/internal/dispatch/podview",
        "//packages/envoy/internal/dispatch/prclose",
        "//packages/envoy/internal/dispatch/prioritystore",
        "//packages/envoy/internal/dispatch/processes",
        "//packages/envoy/internal/dispatch/processor",
        "//packages/envoy/internal/dispatch/push",
        "//packages/envoy/internal/dispatch/push/webpush/webpushtest",
        "//packages/envoy/internal/dispatch/readiness",
        "//packages/envoy/internal/dispatch/redeliver",
        "//packages/envoy/internal/dispatch/refs",
        "//packages/envoy/internal/dispatch/retry",
        "//packages/envoy/internal/dispatch/reviewer",
        "//packages/envoy/internal/dispatch/roles",
        "//packages/envoy/internal/dispatch/roles/rolestest",
        "//packages/envoy/internal/dispatch/rolesend",
        "//packages/envoy/internal/dispatch/routes",
        "//packages/envoy/internal/dispatch/safedeletehooks",
        "//packages/envoy/internal/dispatch/startup",
        "//packages/envoy/internal/dispatch/store",
        "//packages/envoy/internal/dispatch/store/advisorystore",
        "//packages/envoy/internal/dispatch/store/dpopreplay",
        "//packages/envoy/internal/dispatch/store/kepttriggers",
        "//packages/envoy/internal/dispatch/store/peoplestore",
        "//packages/envoy/internal/dispatch/store/sqlstate/sqlstatetest",
        "//packages/envoy/internal/dispatch/store/storetest",
        "//packages/envoy/internal/dispatch/store/storetest/aborttest",
        "//packages/envoy/internal/dispatch/store/storetest/facts",
        "//packages/envoy/internal/dispatch/store/storetest/hubtest",
        "//packages/envoy/internal/dispatch/store/storetest/issuelistseed",
        "//packages/envoy/internal/dispatch/subjectnames",
        "//packages/envoy/internal/dispatch/subjectnames/subjectnamestest",
        "//packages/envoy/internal/dispatch/telemetry",
        "//packages/envoy/internal/dispatch/telemetry/telemetrytest",
        "//packages/envoy/internal/dispatch/testlimits",
        "//packages/envoy/internal/dispatch/text",
        "//packages/envoy/internal/dispatch/text/logform",
        "//packages/envoy/internal/dispatch/texttreefill",
        "//packages/envoy/internal/dispatch/texttrees",
        "//packages/envoy/internal/dispatch/textversions",
        "//packages/envoy/internal/dispatch/textversions/textversionstest",
        "//packages/envoy/internal/dispatch/upkeep",
        "//packages/envoy/internal/dispatch/versions",
        "//packages/envoy/internal/dispatch/workflowstore",
        "//packages/envoy/internal/explaintest",
        "//packages/envoy/internal/githubappjwt",
        "//packages/envoy/internal/githubtest",
        "//packages/envoy/internal/googleidentity",
        "//packages/envoy/internal/goroutinetest",
        "//packages/envoy/internal/legionclaim",
        "//packages/envoy/internal/logging",
        "//packages/envoy/internal/logtest",
        "//packages/envoy/internal/mergestate",
        "//packages/envoy/internal/metrics",
        "//packages/envoy/internal/nettimeout",
        "//packages/envoy/internal/oidc",
        "//packages/envoy/internal/oidc/oidctest",
        "//packages/envoy/internal/pglisten",
        "//packages/envoy/internal/pgmigrate",
        "//packages/envoy/internal/procgroup",
        "//packages/envoy/internal/redact",
        "//packages/envoy/internal/testbaseline",
        "//packages/envoy/internal/testnats",
        "//packages/envoy/internal/testpg/testdb",
        "//packages/envoy/internal/testport",
        "//packages/envoy/internal/testsocks5",
        "//packages/envoy/internal/testtmp",
        "//packages/envoy/internal/testwait",
        "//packages/envoy/linequery",
        "//packages/envoy/listenerwire",
        "//packages/envoy/listenerwire/native",
        "//packages/envoy/lockwaittest",
        "//packages/envoy/natscred",
        "//packages/envoy/natsgrant",
        "//packages/envoy/natslayout",
        "//packages/envoy/natsurl",
        "//packages/envoy/oplimit",
        "//packages/envoy/poolguard",
        "//packages/envoy/roleholder",
        "//packages/envoy/roleresolution",
        "//packages/envoy/roleresolution/roleresolutiontest",
        "//packages/envoy/roundtrip",
        "//packages/envoy/sessiontiming",
        "//packages/envoy/testcheckout",
        "//packages/envoy/testexec",
        "//packages/envoy/testnatscallout",
        "//packages/envoy/testnatsstream",
        "//packages/envoy/testpool",
        "//packages/envoy/testwait/slotwait",
        "//packages/envoy/topology",
        "@com_github_google_go_github_v93//github",
        "@com_github_google_uuid//:uuid",
        "@com_github_gorilla_websocket//:websocket",
        "@com_github_jackc_pgerrcode//:pgerrcode",
        "@com_github_jackc_pgx_v5//:pgx",
        "@com_github_jackc_pgx_v5//pgconn",
        "@com_github_jackc_pgx_v5//pgproto3",
        "@com_github_jackc_pgx_v5//pgxpool",
        "@com_github_nats_io_nats_go//:nats_go",
        "@com_github_reearth_ygo//crdt",
        "@com_github_reearth_ygo//encoding",
        "@com_github_reearth_ygo//sync",
        "@com_github_santhosh_tekuri_jsonschema_v6//:jsonschema",
        "@com_github_stretchr_testify//require",
        "@in_gopkg_yaml_v3//:yaml_v3",
        "@org_golang_x_sys//unix",
    ],
)

# keep
go_test_by_hand(
    name = "dispatch_measurements",
    of = "dispatch_test",
    tests = _MEASUREMENTS,
)

# keep
go_tagged_inner(
    name = "issue_create_inner",
    of = "dispatch_test",
    data = [],
    tag = "e2e",
)

# keep
[
    bun_build(
        name = "issue_create_" + kind + "_bundle",
        srcs = [
            "issue-create.sh",
            "//packages/cipher-client:srcs",
            "//scripts:e2e/issue-create-" + kind + ".ts",
        ] + (["//packages/dispatch:package.json"] if kind == "clients" else []),
        command = [
            "bash",
            "packages/envoy/cmd/dispatch/issue-create.sh",
            "--bundle",
            kind,
            "bundle",
        ],
        directory = ".",
        out_dir = "bundle",
    )
    for kind in [
        "receiver",
        "clients",
    ]
]

# keep
_ISSUE_CREATE_DATA = [
    "issue-create.sh",
    ":dispatch_test_plain",
    ":issue_create_inner",
    "//:bazel_pins",
    "//packages/envoy/cmd/cipherd",
    "//packages/envoy/scripts:dispatch_previous_release",
    "//plugins/pi-dispatch:dispatch_cli_bundle",
    "//scripts/e2e/lib:go-tests-passed.sh",
    "//scripts/e2e/lib:print-log.sh",
]

# keep
_ISSUE_CREATE_ENV = {
    "ISSUE_CREATE_BASE_BIN": "$(rlocationpath //packages/envoy/scripts:dispatch_previous_release)/envoy-dispatch",
    "ISSUE_CREATE_BROKER_BIN": "$(rlocationpath //packages/envoy/cmd/cipherd)",
    "ISSUE_CREATE_CLI": "$(rlocationpath //plugins/pi-dispatch:dispatch_cli_bundle)/dispatch.js",
    "ISSUE_CREATE_DISPATCH_BIN": "$(rlocationpath :dispatch_test_plain)",
    "ISSUE_CREATE_DRIVER": "$(rlocationpath :issue_create_inner)",
}

_ISSUE_CREATE_RECEIVER_CAP = go_case_cap(
    "issue_create_receiver_test",
    {},
    ["//bazel/go:wrapper.sh"],
    "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/issue_create_receiver_test.tsv",
)

_ISSUE_CREATE_CLIENTS_CAP = go_case_cap(
    "issue_create_clients_test",
    {},
    ["//bazel/go:wrapper.sh"],
    "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/issue_create_clients_test.tsv",
)

# keep
with_tools_test(
    name = "issue_create_receiver_test",
    size = "medium",
    args = [
        "TestIssueCreateReceiverLive",
        "-test.paniconexit0",
    ],
    data = _ISSUE_CREATE_DATA + _ISSUE_CREATE_RECEIVER_CAP.data + [":issue_create_receiver_bundle"],
    deadline = 180,
    env = dict(
        _ISSUE_CREATE_ENV,
        ISSUE_CREATE_SCRIPT = "$(rlocationpath :issue_create_receiver_bundle)/issue-create-receiver.js",
    ) | _ISSUE_CREATE_RECEIVER_CAP.env,
    services = ["postgres"],
    tags = ["go-case-cap"] + part_of("dispatch_test"),
    test = ":issue-create.sh",
    tools = ["bun"],
)

# keep
with_tools_test(
    name = "issue_create_clients_test",
    size = "medium",
    args = [
        "TestIssueCreateClientsLive",
        "-test.paniconexit0",
    ],
    data = _ISSUE_CREATE_DATA + _ISSUE_CREATE_CLIENTS_CAP.data + [
        ":issue_create_clients_bundle",
        "//packages/dispatch:web_dist",
        "@issue_create_cli//:bin/dispatch",
        "@issue_create_cli//:dist/dispatch.js",
        "@issue_create_cli//:package.json",
    ],
    deadline = 180,
    env = dict(
        _ISSUE_CREATE_ENV,
        ISSUE_CREATE_OLD_CLI = "$(rlocationpath @issue_create_cli//:bin/dispatch)",
        ISSUE_CREATE_SCRIPT = "$(rlocationpath :issue_create_clients_bundle)/issue-create-clients.js",
        ISSUE_CREATE_WEB_DIST = "$(rlocationpath //packages/dispatch:web_dist)",
    ) | _ISSUE_CREATE_CLIENTS_CAP.env,
    services = ["postgres"],
    tags = [
        "go-case-cap",
        "x86_64",
    ] + part_of("dispatch_test"),
    test = ":issue-create.sh",
    tools = [
        "bun",
        "playwright_chromium",
    ],
)

# keep
_MEMORY_PARTS = {
    "dispatch_memory_history_test": ["TestAStoredHistoryCostsAColdReadOnlyTheDocumentItLeaves"],
    "dispatch_memory_write_limits_test": ["TestHeadingsBreaksListItemsAndTableRowsCannotGrowADocumentPastWhatOneUploadMayHold"],
}

# keep
_MEMORY_SMALL_PARTS = {
    "dispatch_memory_stored_headings_test": (
        "postgres_large",
        ["TestStoredHeadingsStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_list_items_test": (
        "postgres_large",
        ["TestStoredListItemsStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_empty_list_items_test": (
        "postgres_large",
        ["TestStoredEmptyListItemsStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_empty_quotes_test": (
        "postgres_large",
        ["TestStoredEmptyQuotesStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_empty_footnotes_test": (
        "postgres_large",
        ["TestStoredEmptyFootnoteDefinitionsStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_tables_test": (
        "postgres_large",
        ["TestStoredTablesStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_autolinks_test": (
        "postgres_large",
        ["TestStoredAutolinksStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_breaks_test": (
        "postgres_large",
        ["TestStoredHardBreaksStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_images_test": (
        "postgres_large",
        ["TestStoredImagesStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_html_spans_test": (
        "postgres_large",
        ["TestStoredHTMLSpansStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_delimiters_test": (
        "postgres_large",
        ["TestStoredDelimitersStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_footnote_references_test": (
        "postgres_large",
        ["TestStoredFootnoteReferencesStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_escaped_underscores_test": (
        "postgres_large",
        ["TestStoredEscapedUnderscoresStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_stored_escaped_tildes_brackets_test": (
        "postgres_large",
        ["TestStoredEscapedTildesAndBracketsStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_parentheses_tables_test": (
        "postgres_large",
        ["TestClosingParenthesesAndTwoColumnTablesWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_headings_test": (
        "postgres_large",
        ["TestHeadingsWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_breaks_spans_test": (
        "postgres_large",
        ["TestHardBreaksOfTwoSpacesAndHTMLSpansWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_images_test": (
        "postgres_large",
        ["TestImagesWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_empty_list_items_test": (
        "postgres_large",
        ["TestEmptyListItemsWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_empty_footnotes_test": (
        "postgres_large",
        ["TestEmptyFootnoteDefinitionsWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_list_items_test": (
        "postgres_large",
        ["TestListItemsWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_empty_quotes_test": (
        "postgres_large",
        ["TestEmptyQuotesWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_delimiters_test": (
        "postgres_dispatch",
        ["TestDelimiterRunsWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_four_column_tables_test": (
        "postgres_dispatch",
        ["TestFourColumnTablesWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_autolinks_test": (
        "postgres_dispatch",
        ["TestAutolinksWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_full_margin_memory_breaks_footnotes_test": (
        "postgres_dispatch",
        ["TestBackslashHardBreaksAndFootnoteReferencesWithAFullMarginStayWithinTheMemoryBound"],
    ),
    "dispatch_memory_decode_cap_test": (
        "postgres_dispatch",
        ["TestVersionsPastTheDecodeCapRebuildTheDocument"],
    ),
    "dispatch_memory_write_limits_text_test": (
        "postgres_dispatch",
        ["TestAWriteCannotGrowADocumentPastWhatOneUploadMayHold"],
    ),
    "dispatch_memory_write_limits_asks_test": (
        "postgres_dispatch",
        [
            "TestAskEditsAndAnswersCannotGrowADocumentPastWhatOneUploadMayHold",
            "TestReturnedAnswersCannotGrowADocumentPastWhatOneUploadMayHold",
        ],
    ),
}

# keep
go_tagged_test(
    name = "dispatch_memory_test",
    size = "medium",
    timeout = "moderate",
    of = "dispatch_test",
    args = [
        "-test.skip",
        anchored([case for cases in _MEMORY_PARTS.values() for case in cases] + [case for _, cases in _MEMORY_SMALL_PARTS.values() for case in cases]),
    ],
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_memory_test.tsv",
    deadline = 300,
    local_tag = True,
    shard_count = 4,
    shared_inner = True,
    tag = "memory",
    tags = [
        "cpu:16",
        "exclusive-if-local",
    ],
)

# keep
[
    go_test_part(
        name = name,
        of = "dispatch_memory_test",
        args = [
            "-test.run",
            anchored(cases),
        ],
        deadline = 120,
        shared = True,
    )
    for name, cases in _MEMORY_PARTS.items()
]

# keep
[
    go_test_part(
        name = name,
        size = "small",
        timeout = "short",
        of = "dispatch_memory_test",
        args = [
            "-test.run",
            anchored(cases),
        ],
        deadline = 60,
        services = [service],
        shared = True,
        tags = [
            "cpu:4",
            "resources:memory:4000",
        ],
    )
    for name, (service, cases) in _MEMORY_SMALL_PARTS.items()
]

# keep
go_tagged_test(
    name = "dispatch_multiprocess_test",
    size = "medium",
    timeout = "moderate",
    of = "dispatch_test",
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_multiprocess_test.tsv",
    deadline = 300,
    env = {
        "ENVOY_TEST_BINARIES": json.encode(_TEST_BINARIES),
    },
    local_tag = True,
    shard_count = 16,
    tag = "multiprocess",
)

# keep
go_tagged_test(
    name = "dispatch_proof_failover_test",
    size = "small",
    timeout = "short",
    of = "dispatch_test",
    check = "//packages/envoy/scripts:require_each_go_test_pass",
    data = [
        ":dispatch",
        ":dispatch_test_plain",
    ],
    deadline = 60,
    env = {"ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY])},
    local_test_tags = [
        "failover",
        "multiprocess",
    ],
    services = [],
    tag = "failover",
    tags = [
        "cpu:4",
        "no-test-services",
        "resources:memory:2500",
    ],
    tools = [
        "jq",
        "postgresql_server",
    ],
)

# keep
go_tagged_test(
    name = "dispatch_versions_repack_check_test",
    size = "small",
    timeout = "short",
    of = "dispatch_test",
    check = "//packages/envoy/scripts:require_each_go_test_pass",
    data = [
        ":dispatch",
        ":dispatch_test_plain",
    ],
    deadline = 60,
    env = {
        "DISPATCH_TEST_LAZY_TEMPLATES": "1",
        "ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY]),
    },
    local_tag = True,
    tag = "repackcheck",
    tags = [
        "cpu:4",
        "resources:memory:3000",
    ],
    tools = [
        "jq",
        "postgresql_server",
    ],
)

# keep
go_test_part(
    name = "dispatch_equal_versions_test",
    size = "small",
    timeout = "short",
    of = "dispatch_test",
    args = [
        "-test.run",
        anchored(["TestARunOf300EqualVersionsStoresOneBody"]),
    ],
    check = "//packages/envoy/scripts:require_each_go_test_pass",
    data = [
        ":dispatch",
        ":dispatch_test_plain",
    ],
    deadline = 60,
    env = {
        "DISPATCH_TEST_LAZY_TEMPLATES": "1",
        "ENVOY_TEST_BINARIES": json.encode([_PLAIN_BINARY]),
    },
    gotags = ["versionmeasure"],
    local_test_tags = ["versionmeasure"],
    services = ["postgres"],
    shared_inner = True,
    tags = [
        "cpu:4",
        "resources:memory:2500",
    ],
    tools = ["jq"],
)

[
    go_test_part(
        name = name,
        of = "dispatch_equal_versions_test",
        args = [
            "-test.run",
            anchored([case]),
        ],
        check = "//packages/envoy/scripts:require_each_go_test_pass",
        shared = True,
        tools = ["jq"],
    )
    for name, case in {
        "dispatch_save_after_edits_1_to_10_test": "TestASaveAfterEdits1To10OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_11_to_20_test": "TestASaveAfterEdits11To20OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_21_to_30_test": "TestASaveAfterEdits21To30OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_31_to_40_test": "TestASaveAfterEdits31To40OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_41_to_50_test": "TestASaveAfterEdits41To50OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_51_to_60_test": "TestASaveAfterEdits51To60OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_61_to_70_test": "TestASaveAfterEdits61To70OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_71_to_80_test": "TestASaveAfterEdits71To80OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_81_to_90_test": "TestASaveAfterEdits81To90OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_edits_91_to_100_test": "TestASaveAfterEdits91To100OfALargeDocumentStoresNoSecondBody",
        "dispatch_save_after_small_document_edits_test": "TestASaveAfter100EditsOfASmallDocumentStoresNoSecondBody",
    }.items()
]

# keep
_EVENT_WAKES_LOAD = ["TestAHundredEventsReachEachActingReaderWithinASecond"]

# keep
go_tagged_test(
    name = "dispatch_event_wakes_test",
    size = "small",
    timeout = "short",
    of = "dispatch_test",
    args = [
        "-test.skip",
        anchored(_EVENT_WAKES_LOAD),
    ],
    deadline = 60,
    env = {
        "DISPATCH_TEST_LAZY_TEMPLATES": "1",
        "ENVOY_TEST_BINARIES": json.encode(_TEST_BINARIES),
    },
    tag = "eventwakes",
)

# keep
go_test_part(
    name = "dispatch_event_wakes_load_test",
    of = "dispatch_event_wakes_test",
    args = [
        "-test.run",
        anchored(_EVENT_WAKES_LOAD),
    ],
    deadline = 60,
)

# keep
dispatch_test_parts(_DISPATCH_TEST_PARTS)

# keep
dispatch_test_parts([
    dict(
        cases = [case],
        rule = dict(
            name = name,
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            data = ["//plugins/pi-dispatch:dispatch_cli_bundle"],
            deadline = 60,
            env = {
                "DISPATCH_TEST_LAZY_TEMPLATES": "1",
                "DUCKDB": "$(rlocationpath //bazel/tools:duckdb)",
                "ENVOY_TEST_BINARIES": json.encode(_TEST_BINARIES),
                "SERVED_ADDRESSES_E2E_DISPATCH_CLI": "$(rlocationpath //plugins/pi-dispatch:dispatch_cli_bundle)",
            },
            services = [
                clickhouse,
                "nats_event_store",
                "postgres_dispatch",
            ],
            shared = True,
        ) | attrs,
    )
    for name, case, clickhouse, attrs in _EVENT_STORE_PARTS
])

test_suite(
    name = "event_store_containers_test",
    tests = [":" + name for name, _, _, _ in _EVENT_STORE_PARTS],
)

# keep
dispatch_build_inner(
    name = "dispatch_twobuild_inner",
    of = "dispatch_test",
    data = [
        "//packages/envoy/internal/dispatch/embedqueue:testdata/head_coverage_query.sql",
        "//packages/envoy/internal/dispatch/embedqueue:testdata/main_coverage_query.sql",
        "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",
        "//packages/envoy/internal/dispatch/pmdoc:schema/blocks.json",
        "//packages/envoy/internal/dispatch/store:files_migrations_any",
        "//packages/envoy/internal/dispatch/text:testdata/dispatch-href-references.json",
        "//packages/envoy/internal/dispatch/text:testdata/dispatch-text-references.json",
    ],
    gotags = [SERVER_TAG],
    local_test_tags = [
        "twobuild",
        "upkeepbuild",
    ],
)

# keep
dispatch_build_inner(
    name = "dispatch_recipient_order_inner",
    of = "dispatch_test",
    data = [
        "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",
        "//packages/envoy/internal/dispatch/pmdoc:schema/blocks.json",
        "//packages/envoy/internal/dispatch/store:files_migrations_any",
        "//packages/envoy/internal/dispatch/text:testdata/dispatch-href-references.json",
        "//packages/envoy/internal/dispatch/text:testdata/dispatch-text-references.json",
    ],
    gotags = [SERVER_TAG],
    local_test_tags = [
        "multiprocess",
        "recipientorder",
        "twobuild",
        "upkeepbuild",
    ],
)

# keep
dispatch_build_inner(
    name = "dispatch_basebuild_inner",
    of = "dispatch_test",
    data = [
        "//packages/envoy/internal/dispatch/api:go_files",
        "//packages/envoy/internal/dispatch/text:testdata/dispatch-href-references.json",
    ],
    gotags = [SERVER_TAG],
    local_test_tags = ["basebuild"],
)

# keep
go_test_part(
    name = "history_reader_qualification_test",
    size = "small",
    timeout = "short",
    of = "dispatch_test",
    args = [
        "-test.run",
        anchored(["TestTheHistoryReaderRunQualifiesOnlyWithAPassingHeadAndAFailingBase"]),
    ],
    data = [],
    deadline = 60,
    env = {},
    env_inherit = [],
    gotags = ["basebuild"],
    local_test_tags = ["basebuild"],
    services = [],
    tags = ["no-test-services"],
)

_CURRENT_COMMIT = "1111111111111111111111111111111111111111"

# keep
go_binary(
    name = "dispatch_test_current",
    basename = "dispatch",
    embed = [":dispatch_lib"],
    gotags = [SERVER_TAG],
    race = "off",
    x_defs = {"main.buildCommit": _CURRENT_COMMIT},
)

# keep
go_binary(
    name = "dispatch_twobuild_plain",
    basename = "dispatch",
    embed = [":dispatch_lib"],
    gotags = [SERVER_TAG],
    race = "off",
)

dispatch_tree_build(
    name = "dispatch_current_build",
    blocks = "//packages/envoy/internal/dispatch/pmdoc:schema/blocks.json",
    cli = "//plugins/pi-dispatch:dispatch_cli_bundle",
    corpus = ["//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md"],
    server = ":dispatch_test_current",
    stamp = _CURRENT_COMMIT,
    text = ["//packages/envoy/internal/dispatch/text:files_testdata_any"],
    web = "//packages/dispatch:web_dist",
)

_CURRENT_BINARIES = [
    {
        "binaries": [
            {
                "flags": [
                    "-tags",
                    SERVER_TAG,
                ],
                "path": "$(rlocationpath :dispatch_twobuild_plain)",
            },
            {
                "flags": [
                    "-tags",
                    SERVER_TAG,
                    "-ldflags",
                    "-X main.buildCommit=" + _CURRENT_COMMIT,
                ],
                "path": "$(rlocationpath :dispatch_test_current)",
            },
        ],
        "command": "envoy-dispatch",
    },
]

_CURRENT_ENV = {
    "DISPATCH_CURRENT_COMMIT": _CURRENT_COMMIT,
    "ENVOY_TEST_BINARIES": json.encode(_CURRENT_BINARIES),
}

_CURRENT_DATA = [
    ":dispatch_test_current",
    ":dispatch_twobuild_plain",
]

_CURRENT_DECLARE = {
    "DISPATCH_CURRENT_BROKER": "//packages/envoy/cmd/cipherd:cipherd_twobuild",
    "DISPATCH_CURRENT_CLI": ("//plugins/pi-dispatch:dispatch_cli_bundle", "dispatch.js"),
    "DISPATCH_NEXT_RELEASE_BUILDS": ":dispatch_next_release_builds",
    "DISPATCH_PLANTED_MIGRATION_BUILDS": ":dispatch_planted_migration_builds",
}

# keep
go_binary(
    name = "dispatch_test_editor_code",
    basename = "dispatch",
    embed = [":dispatch_lib"],
    gotags = [
        SERVER_TAG,
        "editorengine",
        "netgo",
        "osusergo",
    ],
    pure = "off",
    race = "off",
    x_defs = {"main.buildCommit": _CURRENT_COMMIT},
)

_EDITOR_CODE_ENV = {
    "DISPATCH_CURRENT_COMMIT": _CURRENT_COMMIT,
    "DISPATCH_TEST_LAZY_TEMPLATES": "1",
    "ENVOY_TEST_BINARIES": json.encode([{
        "binaries": [
            {
                "flags": [
                    "-tags",
                    SERVER_TAG,
                ] + stamp,
                "path": "$(rlocationpath :dispatch_test_editor_code)",
            }
            for stamp in [
                [],
                [
                    "-ldflags",
                    "-X main.buildCommit=" + _CURRENT_COMMIT,
                ],
            ]
        ],
        "command": "envoy-dispatch",
    }]),
}

# keep
go_test_part(
    name = "dispatch_editor_code_multiprocess_test",
    size = "small",
    timeout = "short",
    of = "dispatch_test",
    args = [
        "-test.run",
        anchored([
            "TestABrowserEditIsAnsweredOnlyOnceItIsStored",
            "TestADroppedBrowserEditIsNeverAnsweredAsStored",
            "TestNoAcknowledgedEditIsLostWhenTheRoomsProcessIsKilled",
            "TestNoAcknowledgedEditIsLostWhenTheRoomsProcessIsReleased",
            "TestNoAcknowledgedEditIsLostWhenTheSwitchIsTurned",
            "TestTheCommandComparesADatabaseWithTheEditorsOwnCode",
        ]),
    ],
    check = "//packages/envoy/scripts:require_each_go_test_pass",
    data = [":dispatch_test_editor_code"],
    deadline = 60,
    env = _EDITOR_CODE_ENV,
    local_test_tags = [
        "editorengine",
        "multiprocess",
    ],
    services = ["postgres"],
    tags = [
        "cpu:8",
        "resources:memory:9000",
    ],
    tools = ["jq"],
)

# keep
dispatch_build_inner(
    name = "dispatch_editor_code_twobuild_inner",
    of = "dispatch_test",
    data = [
        "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",
        "//packages/envoy/internal/dispatch/pmdoc:schema/blocks.json",
        "//packages/envoy/internal/dispatch/store:files_migrations_any",
        "//packages/envoy/internal/dispatch/text:testdata/dispatch-href-references.json",
        "//packages/envoy/internal/dispatch/text:testdata/dispatch-text-references.json",
    ],
    gotags = [SERVER_TAG],
    local_test_tags = [
        "editorengine",
        "multiprocess",
        "twobuild",
        "upkeepbuild",
    ],
)

# keep
dispatch_build_test(
    name = "dispatch_editor_code_twobuild_previous_test",
    size = "small",
    timeout = "short",
    builds = {"DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release"},
    data = [":dispatch_test_editor_code"],
    deadline = 60,
    env = _EDITOR_CODE_ENV,
    inner = ":dispatch_editor_code_twobuild_inner",
    services = ["postgres"],
    tags = [
        "cpu:5",
        "release-comparison",
        "resources:memory:9000",
        "x86_64",
    ],
    test = "TestTheReleaseBeforeAndTheSwitchServeOneDocument",
)

# keep
dispatch_build_test(
    name = "dispatch_previous_publisher_recipients_off_test",
    size = "small",
    timeout = "short",
    builds = {"DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release"},
    data = _CURRENT_DATA,
    deadline = 60,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
    ),
    inner = ":dispatch_recipient_order_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestThePreviousPublisherDeliversHeadEventsWithRecipientsAtCommitOff",
)

# keep
dispatch_build_test(
    name = "dispatch_previous_publisher_committed_route_test",
    size = "small",
    timeout = "short",
    builds = {"DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release"},
    data = _CURRENT_DATA,
    deadline = 60,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
    ),
    inner = ":dispatch_recipient_order_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestThePreviousPublisherKeepsAHeadCommittedRouteAfterItMoves",
)

# keep
dispatch_build_test(
    name = "dispatch_previous_publisher_committed_follower_test",
    size = "small",
    timeout = "short",
    builds = {"DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release"},
    data = _CURRENT_DATA,
    deadline = 60,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
    ),
    inner = ":dispatch_recipient_order_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestThePreviousPublisherKeepsAHeadCommittedFollowerAfterItLeaves",
)

# keep
dispatch_build_test(
    name = "dispatch_head_publisher_previous_order_test",
    size = "small",
    timeout = "short",
    builds = {"DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release"},
    data = _CURRENT_DATA,
    deadline = 60,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
    ),
    inner = ":dispatch_recipient_order_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestTheHeadPublisherOrdersPreviousEventsWithRecipientsAtCommitUnset",
)

# keep
dispatch_build_test(
    name = "dispatch_head_successor_previous_order_test",
    size = "small",
    timeout = "short",
    builds = {"DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release"},
    data = _CURRENT_DATA,
    deadline = 60,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
    ),
    inner = ":dispatch_recipient_order_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestAHeadSuccessorKeepsCommittedRecipientsAfterALostRecord",
)

# keep
dispatch_next_release_edits(
    name = "dispatch_next_release_edits",
    migrations = ["//packages/envoy/internal/dispatch/store:files_migrations_any"],
    sets = [
        "20261222230001_meaning_vectors_readable_copies.up.sql",
        "20261222230001_meaning_vectors_readable_copies.up.sql,20261224082125_session_move_legacy_receipt.up.sql",
    ],
)

# keep
dispatch_next_release_build(
    name = "dispatch_next_release_builds",
    edits = ":dispatch_next_release_edits",
    gotags = [SERVER_TAG],
    server = ":dispatch_test_current",
)

# keep
dispatch_planted_migration_builds(
    name = "dispatch_planted_migration_builds",
    gotags = [SERVER_TAG],
    plants = {
        "20991231235959_twobuild_blocked.up.sql": "alter table projects add column twobuild_pending int;",
        "20991231235959_twobuild_unreadable.up.sql": "alter table projects rename column name to lane_project_name;",
    },
    server = ":dispatch_twobuild_plain",
)

# keep
_TWOBUILD_PREVIOUS_DEDICATED = [
    ["TestEveryVersionThePreviousReleaseWroteReadsBackAfterRestore"],
    ["TestEveryVersionThePreviousReleaseWroteReadsBackTheSame"],
    ["TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration"],
    ["TestTwoBuildsAnswerAlikeAfterEachCommitOfTheRoll"],
    ["TestTwoBuildsPassMessagesBothWays"],
    [
        "TestAContinuationCrossesTheTwoBuildsAsThePreviousBuildDeclaresIt",
        "TestTwoBuildsWriteCommentsAfterTheNewerStopsAsTheOlderAlone",
    ],
    [
        "TestTwoBuildsAnswerQuestionsAfterTheNewerStopsAsTheOlderAlone",
        "TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe",
    ],
    ["TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated"],
    [
        "TestThePreviousReleasesCLIRequestsApprovalOverDecidedAsksOnceTheFleetIsOneBuild",
        "TestTwoBuildsKeepEachPostThroughTheMigrations",
    ],
    ["TestThePagesOfBothBuildsWriteBesideEachOtherAndAfterEitherHasGone"],
    [
        "TestTwoBuildsServeTheCommandBarAfterTheNewerStopsAsTheOlderAlone",
        "TestTwoBuildsRoomWritersExcludeEachOther",
    ],
]

# keep
_RELEASE_ONE_MOVED = [
    "TestABaseMessageRetryOfAMovedPostIsPublishedOnceUnderOneKey",
    "TestABaseReplyInAMovedThreadAfterARollbackIsSentOnce",
    "TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyAfterTheBaseStops",
    "TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyWhileTheBaseLives",
    "TestADirectPostDrainedByBothBuildsKeepsItsReferences",
    "TestAKeptRoleCopysEndIsSettledByReleaseOne",
    "TestAKilledHeadsSendsAreFinishedOnceAfterARollback",
    "TestReleaseOneSendsWhatABaseProcessOpenedAtOnce",
    "TestTheBaseFailsAndDoublesNoReleaseOnePostWhileItHoldsThePublisher",
    "TestTheCarriedHistoryReadsOnTheHeadAlone",
]

# keep
_TWOBUILD_SAME_DEDICATED = [
    ["TestThePagesOfBothBuildsWriteBesideEachOtherAndAfterEitherHasGone"],
    ["TestTwoBuildsRoomWritersExcludeEachOther"],
    ["TestAContinuationCrossesTheTwoBuildsAsThePreviousBuildDeclaresIt"],
    [
        "TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated",
        "TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe",
    ],
]

# keep
_TWOBUILD_DOCUMENTS = "TestTwoBuildsReadAndEditEachOthersDocuments"

# keep
dispatch_build_test(
    name = "dispatch_twobuild_previous_test",
    size = "medium",
    apart = {
        "dispatch_twobuild_previous_documents_test": {
            "case_caps": "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_twobuild_previous_documents_test.tsv",
            "reads": ["DISPATCH_PREVIOUS_BUILD"],
            "tags": [
                "cpu:16",
                "exclusive-if-local",
                "release-comparison",
                "x86_64",
            ],
            "test": _TWOBUILD_DOCUMENTS,
        },
    },
    builds = {
        "DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release",
        "DISPATCH_RELEASE_ONE_BASE_BUILD": "//packages/envoy/scripts:dispatch_release_one_base_release",
        "DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release",
    },
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_twobuild_previous_test.tsv",
    data = _CURRENT_DATA,
    deadline = 120,
    declare = _CURRENT_DECLARE,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_RELEASE_ONE_TEMPLATE_ROWS = ",".join(_RELEASE_ONE_MOVED),
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
        DISPATCH_TWOBUILD_DEDICATED_TESTS = ",".join(["+".join(group) for group in _TWOBUILD_PREVIOUS_DEDICATED]),
    ),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    shard_count = 23,
    tag = "twobuild",
    tags = [
        "cpu:5",
        "release-comparison",
        "x86_64",
    ],
    tools = [
        "bun",
        "postgresql",
    ],
)

_BASEBUILD_HEAD_STAMP = "1150115011501150115011501150115011501150"

_BASEBUILD_ENV = {
    "DISPATCH_TEST_LAZY_TEMPLATES": "1",
    "ENVOY_TEST_BINARIES": json.encode({
        "binaries": [{
            "flags": [
                "-tags",
                SERVER_TAG,
                "-ldflags",
                "-X main.buildCommit=" + _BASEBUILD_HEAD_STAMP,
            ],
            "path": "$(rlocationpath :dispatch_test_basebuild_head)",
        }],
        "command": "envoy-dispatch",
    }),
}

# keep
go_binary(
    name = "dispatch_test_basebuild_head",
    basename = "dispatch",
    embed = [":dispatch_lib"],
    gotags = [SERVER_TAG],
    race = "off",
    x_defs = {"main.buildCommit": _BASEBUILD_HEAD_STAMP},
)

# keep
go_test_part(
    name = "standalone_version_readers_test",
    size = "small",
    timeout = "short",
    of = "dispatch_test",
    args = [
        "-test.run",
        anchored(["TestStandaloneVersionReadersRefuseStoredFiles"]),
        "-test.parallel=5",
    ],
    check = "//packages/envoy/scripts:require_each_go_test_pass",
    data = [
        ":dispatch_test_basebuild_head",
        "//:docs/research/internet-of-cognition/coordination/count.py",
        "//packages/envoy-client:srcs",
        "//packages/envoy/loadtest",
        "//packages/envoy/loadtest:loadtest_without_attachment_check",
        "//packages/envoy/loadtest:replay_fetch.go",
        "//packages/envoy/loadtest:testdata/replay-fetch-without-attachment-check.patch",
        "//packages/envoy/scripts:lib/dispatch-export.sh",
        "//packages/envoy/scripts:near-copy-replay.sh",
        "//scripts/dispatch:display-read-census.ts",
    ],
    deadline = 60,
    env = {
        "DISPATCH_TEST_LAZY_TEMPLATES": "1",
        "ENVOY_TEST_BINARIES": json.encode([
            {
                "binaries": [{
                    "flags": [
                        "-tags",
                        SERVER_TAG,
                        "-ldflags",
                        "-X main.buildCommit=" + _BASEBUILD_HEAD_STAMP,
                    ],
                    "path": "$(rlocationpath :dispatch_test_basebuild_head)",
                }],
                "command": "envoy-dispatch",
            },
            {
                "binaries": [{
                    "flags": [],
                    "path": "$(rlocationpath //packages/envoy/loadtest)",
                }],
                "command": "standalone-loadgen",
            },
            {
                "binaries": [{
                    "flags": [],
                    "path": "$(rlocationpath //packages/envoy/loadtest:loadtest_without_attachment_check)",
                }],
                "command": "standalone-loadgen-without-attachment-check",
            },
        ]),
    },
    gotags = ["basebuild"],
    local_test_tags = ["basebuild"],
    services = ["postgres"],
    tags = [
        "cpu:4",
        "resources:memory:3000",
    ],
    tools = [
        "bun",
        "bun_checkout",
        "jq",
        "source_tree",
    ],
)

# keep
dispatch_build_test(
    name = "dispatch_one_answer_test",
    size = "small",
    base = "//packages/envoy/scripts:dispatch_previous_release",
    data = [":dispatch_test_basebuild_head"],
    deadline = 60,
    env = _BASEBUILD_ENV,
    inner = ":dispatch_basebuild_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "resources:memory:2700",
        "x86_64",
    ],
    test = "TestAnAnswerIsHeldOnceOnTheAskNode",
    tools = ["jq"],
)

# keep
dispatch_build_test(
    name = "dispatch_store_census_test",
    size = "small",
    base = "//packages/envoy/scripts:dispatch_previous_release",
    data = [
        ":dispatch",
        ":dispatch_test_plain",
    ],
    deadline = 60,
    env = {
        "DISPATCH_TEST_LAZY_TEMPLATES": "1",
        "ENVOY_TEST_BINARIES": json.encode(_PLAIN_BINARY),
    },
    inner = ":dispatch_basebuild_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "resources:memory:2700",
        "x86_64",
    ],
    test = "TestTheStoreCensusReadsZeroDifferences",
    tools = ["jq"],
)

# keep
dispatch_build_test(
    name = "dispatch_previous_schema_test",
    size = "small",
    builds = {"DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release"},
    deadline = 60,
    env = {"DISPATCH_TEST_LAZY_TEMPLATES": "1"},
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestThePreviousReleaseServesTheSchemaOfThisTree",
    tools = ["jq"],
)

# keep
dispatch_build_test(
    name = "dispatch_ruleset_wake_previous_test",
    size = "small",
    builds = {"DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release"},
    deadline = 60,
    env = {"DISPATCH_TEST_LAZY_TEMPLATES": "1"},
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestTheReleaseBeforeReadsTheRulesOverARulesetWakesFence",
    tools = ["jq"],
)

# keep
dispatch_build_test(
    name = "dispatch_twobuild_same_test",
    size = "medium",
    apart = {
        "dispatch_twobuild_same_documents_test": {
            "case_caps": "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_twobuild_same_documents_test.tsv",
            "reads": ["DISPATCH_PREVIOUS_BUILD"],
            "tags": [
                "cpu:16",
                "exclusive-if-local",
                "resources:memory:3700",
                "x86_64",
            ],
            "test": _TWOBUILD_DOCUMENTS,
        },
    },
    builds = {
        "DISPATCH_PREVIOUS_BUILD": ":dispatch_current_build",
        "DISPATCH_RELEASE_ONE_BASE_BUILD": "//packages/envoy/scripts:dispatch_release_one_base_release",
    },
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_twobuild_same_test.tsv",
    data = _CURRENT_DATA,
    deadline = 120,
    declare = _CURRENT_DECLARE,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_RELEASE_ONE_TEMPLATE_ROWS = ",".join(_RELEASE_ONE_MOVED),
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
        DISPATCH_TWOBUILD_DEDICATED_TESTS = ",".join(["+".join(group) for group in _TWOBUILD_SAME_DEDICATED]),
    ),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    shard_count = 19,
    tag = "twobuild",
    tags = [
        "cpu:2",
        "resources:memory:3700",
        "x86_64",
    ],
    tools = [
        "bun",
        "postgresql",
    ],
)

_UPKEEP_CURRENT_ENV = dict(
    _CURRENT_ENV,
    DISPATCH_TEST_LAZY_TEMPLATES = "1",
)

_UPKEEP_RESERVATIONS = [
    "cpu:2",
    "resources:memory:3700",
    "x86_64",
]

[
    dispatch_build_test(
        name = "dispatch_upkeep_%s_test" % name,
        size = "small",
        builds = {
            "DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release",
        },
        data = _CURRENT_DATA,
        deadline = 60,
        env = _UPKEEP_CURRENT_ENV,
        inner = ":dispatch_twobuild_inner",
        services = ["postgres"],
        tags = _UPKEEP_RESERVATIONS + ["release-comparison"],
        test = test,
        tools = ["jq"],
    )
    for name, test in [
        ("removal_comment_window", "TestTheUpkeepRemovalKeepsReturnedCommentWindowsBesideAndAfterARollback"),
        ("removal_document_window", "TestTheUpkeepRemovalKeepsReturnedDocumentWindowsBesideAndAfterARollback"),
        ("removal_issue", "TestTheUpkeepRemovalKeepsReturnedIssueTextBesideAndAfterARollback"),
        ("removal_own_model", "TestTheUpkeepRemovalStoresTheSameTextUnderThisBuildsModel"),
        ("removal_earlier_model", "TestTheUpkeepRemovalStoresTheSameTextUnderTheEarlierBuildsModel"),
    ]
]

[
    dispatch_build_test(
        name = "dispatch_upkeep_%s_test" % name,
        size = "small",
        builds = {"DISPATCH_PREVIOUS_BUILD": ":dispatch_current_build"},
        data = _CURRENT_DATA + ["//packages/envoy/cmd/dispatch-seed"],
        deadline = 60,
        env = dict(
            _UPKEEP_CURRENT_ENV,
            ENVOY_TEST_BINARIES = json.encode([{
                "binaries": [{
                    "flags": [],
                    "path": "$(rlocationpath //packages/envoy/cmd/dispatch-seed)",
                }],
                "command": "dispatch-seed",
            }] + _CURRENT_BINARIES),
        ),
        inner = ":dispatch_twobuild_inner",
        services = ["postgres_dispatch_cold_start"],
        tags = _UPKEEP_RESERVATIONS,
        test = test,
        tools = ["jq"],
    )
    for name, test in [
        ("cold_start_dropped_schema", "TestAColdStartOnTheDroppedSchemaEmbedsASeededQueueOnlyItem"),
        ("cold_start_kept_triggers", "TestAColdStartWithTheKeptTriggersKeepsEverySeededItem"),
    ]
]

# keep
go_tagged_inner(
    name = "dispatch_twobuild_release_one_inner",
    of = "dispatch_test",
    data = [
        "//packages/contracts:release_one_no_route_answers",
        "//packages/envoy/cmd/listener:testdata/release_one_direct_post_frames.json",
    ],
    tag = "twobuild_release_one",
)

# keep
RELEASE_ONE_TWOBUILD = [
    "TestTheBaseDoublesNoReleaseOnePostOnceReleaseOneHoldsThePublisherAndAfterARollback",
    "TestABaseWriteAfterTheMigrationShowsAtOnceOnReleaseOne",
    "TestABaseWriteAfterARollbackIsOnItsCommentAtOnce",
    "TestABaseDeliveryIsNotHeldBehindAReleaseOneIntentInBackOff",
    "TestTheBaseRelaysAReleaseOneReplyInAMovedIssueThreadOnce",
    "TestAReplyInAMovedThreadGoesToItsRecipientOnBothBuilds",
    "TestAnIntentPastItsBoundIsFailedAndNeverSent",
    "TestAnAnswerThatMeetsABaseProcessReachesReleaseOne",
    "TestABasePluginsAnswerToADirectPostIsRefusedOnTheBase",
    "TestTheBaseAnswersNoRouteAtEachNewPath",
    "TestTheHeadsDirectReplyAnswersAreTheFixture",
    "TestABaseRepeatOfAReleaseOneKeyedMessageWriteIsRetryable",
    "TestTheHeadsDirectPostFramesAreTheFixtures",
    "TestTheOwnerCheckRefusesACommentWithNoOwner",
    "TestABaseNodedDirectPostResolvesOnTheHeadBeforeAndAfterTheCensus",
    "TestTheBaseSearchAndReadsGiveNoTextOfADirectPost",
    "TestTheKeywordFillPassesADirectPostOnEitherBuild",
    "TestTheBaseAloneWindowsBothSidesAfterARollback",
    "TestAReleaseOneAttemptOfAPostDeletedOnTheBaseIsSettledFailedUnsent",
    "TestTheBaseReadsACopiedPostsBlocksAfterTheMigrateStep",
    "TestAMovedPostDeletedOnTheBaseGivesNoBlockText",
    "TestABaseActOnAPostReleaseOneChangedCarriesTheActAlone",
    "TestAReleaseOneDeleteReadsOnTheBaseAsItsOwn",
    "TestAReleaseOneDeleteReadsOnTheBaseAsItsOwnAfterARollback",
    "TestBothBuildsNumberTheAttemptsOfAMessageAlike",
    "TestEachWayTheBaseOpensAnAttemptWorksOnItsOwnPost",
    "TestEachWayTheBaseOpensAnAttemptWorksAfterARollback",
    "TestARollbackSendsNoRetryOfReleaseOneAgain",
    "TestABaseRetryTakesAWaitingRetryOfReleaseOneOver",
    "TestABaseRetryOfARetryReleaseOneNeverTried",
    "TestAFailedMentionOfReleaseOneLeavesTheSessionItsCopy",
    "TestAPersonsReplyOnTheBaseReachesItsThreadsAgentOnce",
    "TestAPersonsReplyAfterARollbackReachesItsThreadsAgentOnce",
    "TestAPersonsReplyGoesToTheSameAgentsOnTheBaseAndOnReleaseOne",
    "TestReleaseOneSendsAPersonsReplyOfTheBaseOnce",
    "TestADirectConversationOfAPrivateProjectReadsAsMissingByIDOnBothBuilds",
]

_RELEASE_ONE_TWOBUILD_PARTS = {
    test: "dispatch_twobuild_release_one_%s_test" % "".join([
        "_" + char.lower() if char in "ABCDEFGHIJKLMNOPQRSTUVWXYZ" else char
        for char in test[4:].elems()
    ])[1:]
    for test in RELEASE_ONE_TWOBUILD
}

[
    dispatch_build_test(
        name = name,
        size = "small",
        timeout = "short",
        builds = {"DISPATCH_RELEASE_ONE_BASE_BUILD": "//packages/envoy/scripts:dispatch_release_one_base_release"},
        data = _CURRENT_DATA,
        deadline = 60,
        declare = _CURRENT_DECLARE,
        env = dict(
            _CURRENT_ENV,
            DISPATCH_TEST_LAZY_TEMPLATES = "1",
        ),
        inner = ":dispatch_twobuild_release_one_inner",
        services = ["postgres"],
        tags = [
            "cpu:2",
            "x86_64",
        ],
        test = test,
    )
    for test, name in _RELEASE_ONE_TWOBUILD_PARTS.items()
]

test_suite(
    name = "dispatch_twobuild_release_one_test",
    tests = [":" + name for name in _RELEASE_ONE_TWOBUILD_PARTS.values()],
)

harness_test(
    name = "dispatch_twobuild_release_one_parts_test",
    size = "small",
    timeout = "short",
    src = "dispatch-twobuild-release-one-parts.test.sh",
    args = ["$(rootpath //tools/tagged-tests)"] + RELEASE_ONE_TWOBUILD,
    data = glob(["*_test.go"]) + ["//tools/tagged-tests"],
    deadline = 60,
)

# keep
exports_files(
    [
        "testdata/signin-domain-vectors.json",
    ],
    visibility = [
        "//packages/envoy/infra/gcp:__pkg__",
    ],
)

# keep
filegroup(
    name = "files_all_any_go_but_all_any_test_go_all_testdata_all",
    srcs = glob(
        ["**/*.go"],
        exclude = [
            "**/*_test.go",
            "**/testdata/**",
        ],
    ),
    visibility = [
        "//packages/envoy/internal/dispatch/api/tests/routes:__pkg__",
        "//packages/envoy/internal/textcheck:__pkg__",
    ],
)

# keep
filegroup(
    name = "files_settings_any_go_but_all_any_test_go",
    srcs = glob(
        ["settings_*.go"],
        exclude = [
            "**/*_test.go",
        ],
    ),
    visibility = [
        "//packages/envoy/infra/gcp:__pkg__",
    ],
)

# keep
filegroup(
    name = "reads_scripts_guides",
    srcs = ["README.md"],
    visibility = ["//scripts:__pkg__"],
)

# keep
filegroup(
    name = "reads_proof_editor",
    srcs = glob(["testdata/status-frames/*.trace"]),
    visibility = ["//packages/proof-editor:__pkg__"],
)

# keep
harness_test(
    name = "openapi_check",
    size = "small",
    timeout = "short",
    src = "//bazel/sh:harness.sh",
    args = [
        "$(rootpath :dispatch)",
        "openapi",
        "--check",
    ],
    data = [
        ":dispatch",
        "//packages/contracts:files_schemas_dispatch_openapiany_all",
    ],
    deadline = 60,
    tags = ["x86_64"],
)

# keep
harness_test(
    name = "openapi_hooks_check",
    size = "small",
    timeout = "short",
    src = "//bazel/sh:harness.sh",
    args = [
        "$(rootpath :dispatch_test_plain)",
        "openapi",
        "--check",
    ],
    data = [
        ":dispatch_test_plain",
        "//packages/contracts:files_schemas_dispatch_openapiany_all",
    ],
    deadline = 60,
    tags = ["x86_64"],
)

# keep
go_control_test(
    name = "control_issue_create_receiver_unknown_off",
    driver = "//scripts:e2e/issue-create-receiver.sh",
    library = ":dispatch_lib",
    patch = "//scripts:e2e/testdata/issue-create-receiver-unknown-off.patch",
)

# keep
exports_files(
    [
        "merge_state.go",
        "startup_github_loops.go",
    ],
    visibility = ["//tools/models/internal/runner:__pkg__"],
)

# keep
request_role_tests(
    data = _CURRENT_DATA,
    declare = _CURRENT_DECLARE,
    env = _CURRENT_ENV,
)
