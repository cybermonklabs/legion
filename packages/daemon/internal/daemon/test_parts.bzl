"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap", "go_tagged_inner", "go_test_part")
load("//bazel/tools:defs.bzl", "with_tools_test")

def _merged_directories_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = 'set -eu; out=$1; shift; mkdir -p "$out"; for dir in "$@"; do cp -RL -- "$dir/." "$out/"; done',
        arguments = [output.path] + [directory.path for directory in ctx.files.directories],
        inputs = ctx.files.directories,
        outputs = [output],
        mnemonic = "MergedDirectories",
        progress_message = "Merging the directories of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_merged_directories = rule(
    implementation = _merged_directories_impl,
    attrs = {"directories": attr.label_list(mandatory = True)},
    doc = "One directory holding the files of each of directories, so a test that reads one directory " +
          "takes outputs that separate actions write, and no action does another's work again.",
)

_PLUGIN_PACK = [
    "TestTheAgentModelCheckOnTheRealOhMyPi",
    "TestTheImageProbeResolvesTheAgentsTheDaemonsPromptsName",
    "TestThePromptReferenceProbeOnTheRealOhMyPi",
    "TestTheRealPluginsOnTheRealOhMyPi",
]

_NATS_GRANT_SERVERS = [
    "TestDaemonPermissionsOnRealServers",
    "TestEachFreshGenerationsConnectionIsWatchedForItsReconnect",
    "TestEveryConnectionOfAFreshDaemonDialsAsItsOwn",
]

_KEPT_PROPERTY = [
    "TestKeptDecisionsReachTheCurrentArchitectOnce",
]

_STEP_MODELS_CHAIN = [
    "TestLateCompletionsThroughTheRealClaudeLegionToolLive",
    "TestStepModelsLive",
    "TestTheProofsOmpHomeWaitsForABrowserChildWithoutHome",
]

_PROJECT_MOVE = [
    "TestAProjectMovesToAnotherClusterAndBack",
]

_WALLCLOCK_PARTS = [
    [
        "TestTheRecordRouteAnswersAtTheObservedProjectSize",
    ],
    [
        "TestTheCheckStatesCatchUpAtTheLargestProjectsScale",
    ],
    [
        "TestOnlyTheSignOffAndTheMergeWaitForDispatch",
    ],
    [
        "TestRunClosesTheWorkflowsNATSConnectionWhenItsStopBudgetRunsOut",
    ],
    [
        "TestABootServesARecordedDefaultBranchThroughARateLimitAndReadsItAgainAfterTheReset",
    ],
    [
        "TestProjectReleaseWritesAgainAnAskItCouldNotWrite",
    ],
    [
        "TestTheGatewayClassFollowsEachPriorityChangeBooted",
    ],
    [
        "TestADueWorkPointTellsTheOwnerInARunningDaemon",
    ],
    [
        "TestProjectReleaseTakesEachPodOfTheProject",
    ],
    [
        "TestBootBudgetAHeldCatchUpReadThatDoesNotAnswerFailsTheBootAtTheRestoresBound",
    ],
    [
        "TestRunGatesThePluginUnderThePaneEnvironmentBeforeItBoots",
    ],
    [
        "TestABootWhoseOrphanSweepSpendsItsBudgetStillRestoresItsHeldCatchUps",
    ],
    [
        "TestTheOrphanSweepPassesOverTheRepositoryCachesBesideTheClaims",
    ],
    [
        "TestRunStampsItsBootWithoutWaitingOutALaunchThatIgnoresTheStop",
    ],
    [
        "TestTheStateRouteEndsItsTransactionAtItsDeadline",
    ],
    [
        "TestRunStopsInsideAPodGraceWhileItRelaunchesAnUnfinishedLaunch",
    ],
    [
        "TestTheFirstPublishKeepLetsGoWithinItsBound",
    ],
    [
        "TestTheClaimIndexBuildsWhileTheDaemonServes",
    ],
    [
        "TestABootWaitsAsLongAsGitHubAsksAtMostTheMaximum",
    ],
    [
        "TestAnOperatorsStopInTheBackoffBetweenTriesHoldsWhenTheOutboxRunsAgain",
    ],
    [
        "TestAFrameAShimWritesDuringTheDrainWaitsInItsBacklogForTheNextDaemon",
    ],
    [
        "TestProjectReleaseAsksARoleWhoseSessionTakesItsTopicLate",
    ],
    [
        "TestTheGatewayClassLaneRunsBeforeTheCatchUpEnds",
    ],
    [
        "TestEveryComeBackDeliversOwedWorkWithinTwoMinutes",
    ],
    [
        "TestTheAdmissionBlockALingerDeadlineChangesIsPublishedAtTheDeadline",
    ],
    [
        "TestABootThroughASpentRateLimitComesUp",
    ],
    [
        "TestAPodStartsItsRolesOneLoadAtATime",
    ],
    [
        "TestTheStateRouteAnswersWhenThePoolHasOneConnection",
        "TestTheReadOfAStepsAgentWaitsOnNoCreateThatWaitsOnTheFactLock",
        "TestABudgetThatPassesWhileTheProbeRunsStopsItsWholeGroup",
        "TestAGatewayClassRowRetriesAtItsOwnPaceUntilItLandsOrTheSandboxIsGone",
        "TestAGatewayClassRowRunAgainAfterItsFinishFailedWritesTheCurrentRecord",
        "TestCleanSessionStopRunsOffTheMachinesDecision",
        "TestHelloResolverRejectsAnUnknownTokenAtOnceDuringTheBootWait",
        "TestRunsLastWaitForTheGatewayClassLaneIsBounded",
        "TestStartFailureRetryDoesNotBlockANewerLaunch",
        "TestTheReleaseAsksAndWaitsForEachAgentOfOneRole",
    ],
    [
        "TestReconcileOnThePilotsShapeAdmitsOnlyTheLabeledTodoRootQuickly",
        "TestAHelloTheBootHoldsWhenTheStopComesClosesUnrefused",
        "TestAPaneHoldingAClonesFlockHoldsNoThreadOfTheDaemon",
        "TestAStartOfAnIssueInItsOwnTreeWaitsOnNoSiblingsLaunch",
        "TestAProvisionOfAnotherRepositoryIsNotBlockedByProvisionsWaitingOnOneStoreLock",
    ],
    [
        "TestTheBootsReplayOfAppliedTerminalFactsWaitsBehindNoLiveFact",
        "TestTheBootReportAnswersWhenThePoolHasOneConnection",
        "TestAStopDoesNotWaitOutTheRPCTimeoutWhileTheShimIsAskedForItsToken",
    ],
    [
        "TestTheRepairDeadlineEndsADecisionsWaitOnADatabaseThatHasStoppedAnswering",
        "TestNoDecisionWaitsOnTheClaimWhoseWriteTheDatabaseHasNotTaken",
    ],
    [
        "TestABootEndsWhenItsRateLimitWaitsReachTheirBound",
        "TestAContextReadStopKeepsBatchAnswersAndLeavesLaterQueriesOwed",
        "TestPublishingTheHeardSetAgainHoldsNoTransactionAcrossItsStreamCall",
    ],
    [
        "TestARoleChangeDuringASendIsPublishedWhenTheSendEnds",
        "TestABootStoppedWhileItWaitsOutARateLimitEndsAtOnce",
        "TestPodUpdateTheControllerAsksForWaitsForASweepsWalkWhileItsRequestLivesAndAtMostItsBound",
    ],
    [
        "TestBootBudgetAStopWhileTheHeldCatchUpReadWaitsEndsTheBootAtOnce",
        "TestRunStopsAtOnceWhileItWaitsToOpenItsStore",
        "TestAConflictNoticesEndDoesNotWaitOnACreateWaitingForItsFactLock",
        "TestHelloResolverReleasesAKnownTokenWhenTheBootGivesUpRatherThanBecomingReady",
    ],
    [
        "TestABootWaitsOneMinuteThenTwoForRefusalsOfOneCallThatNameNoTime",
        "TestARefusedHandOverWaitsOnTheFactLockAndAnOrdinaryStatusRowDoesNot",
        "TestBootBudgetAStopDuringAClaimStepEndsTheBootAtOnce",
        "TestAnAdmissionsReadOfANameGitHubNeverAnswersIsBounded",
        "TestCleanSessionStopEndsAtItsOwnBudgetWhenTheListenerNeverAnswers",
        "TestACreateThatWaitsOnTheStoreHoldsNoOtherClaim",
    ],
    [
        "TestACommitOnABlockedLifecycleLanesIssueReturnsAtOnceAndItsBoardRowRuns",
        "TestRunExitsAtOnceWhenPostgresRefusesThePassword",
        "TestANoticeIsRoutedWhileItsArchitectLaunches",
    ],
    [
        "TestTheOperatorListingAnswersWhileRelaunchesWaitOnTheCluster",
        "TestTheReadOfAStepsAgentWritesNoHoldUnderTheFactLock",
        "TestAProjectReleaseStartTheStoreDoesNotAnswerGivesUpAtItsOwnDeadline",
        "TestTheCheckOfAHandOverWaitsOnTheFactLockOnlyToDropACancelledFence",
    ],
    [
        "TestTheOutboxsFirstSweepFiresTheDuePointsOfItsProjectsObligations",
        "TestABootServesHealthzWhileTheStrandedReportStoreReadWaits",
        "TestABootWithARecordedDefaultBranchComesUpAtOnceThroughARateLimit",
        "TestAnOperatorsTreeCloseInFlightAtTheStopStopsTheTreesClaimsOverTheirConnections",
        "TestAWakeAloneEndsNoFollowWhileAPullRequestIsOwed",
        "TestTheLoadProbeStopsWithTheDaemon",
        "TestACreateWritingItsPromptHoldsNoOtherClaim",
    ],
    [
        "TestAnOperatorsStopOfAClaimAnOutboxStartLaunchesHoldsWhenTheOutboxRunsAgain",
        "TestTheLoadProbePassesOnTheFirstAttemptEvenWhenALingeringChildHoldsTheOutputPipe",
        "TestALaunchsWordIsTakenAtOnceAndQueuedUntilItLands",
    ],
]

_WALLCLOCK = [test for part in _WALLCLOCK_PARTS for test in part]

PART_TESTS = _PLUGIN_PACK + _KEPT_PROPERTY + _NATS_GRANT_SERVERS + _PROJECT_MOVE + _WALLCLOCK

def daemon_test_parts(daemon_test_env):
    """Declares the parts, after daemon_test, whose env daemon_test_env is."""
    for index, tests in enumerate(_WALLCLOCK_PARTS):
        go_test_part(
            name = "daemon_wallclock_test" if index == 0 else "daemon_wallclock_%d_test" % (index + 1),
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = [
                "-test.run",
                anchored(tests),
            ],
            deadline = 60,
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:16",
                "exclusive-if-local",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    go_test_part(
        name = "daemon_kept_property_test",
        case_caps = "//bazel/casecap/fragments:packages/daemon/internal/daemon/daemon_kept_property_test.tsv",
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_KEPT_PROPERTY),
        ],
        deadline = 120,
        env_inherit = ["LEGION_KEPT_PROPERTY_RUNS"],
        services = [
            "nats_jetstream",
            "postgres",
        ],
        shared = True,
        tags = [
            "cpu:16",
            "exclusive-if-local",
            "x86_64",
        ],
        tools = ["jj"],
    )

    go_test_part(
        name = "daemon_project_move_test",
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_PROJECT_MOVE),
        ],
        deadline = 120,
        shared = True,
        tags = [
            "cpu:4",
            "resources:memory:1756",
            "x86_64",
        ],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_nats_grant_servers_test",
        size = "medium",
        timeout = "moderate",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_NATS_GRANT_SERVERS),
        ],
        data = ["//packages/envoy/internal/testnats/cmd/natsimage"],
        deadline = 60,
        env = daemon_test_env | {
            "LEGION_TEST_NATS_IMAGE_HELPER": "$(rlocationpath //packages/envoy/internal/testnats/cmd/natsimage)",
        },
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
        tools = [
            "git",
            "jj",
            "nats_servers",
        ],
    )

    plugin_sources = [
        "//:bun.lock",
        "//:package.json",
        "//packages/cipher-client:tree",
        "//packages/contracts:files_all",
        "//packages/envoy-client:tree",
        "//packages/pi-envoy:tree",
        "//packages/pi-legion:tree",
        "//packages/pi-shared:tree",
        "//patches:tree",
        "//scripts:bundled-dependencies.ts",
        "//scripts:daemon-contract.sh",
        "//scripts/e2e/lib:pack-plugin.sh",
        "//scripts:pi-plugin-prepack.sh",
        "//scripts:third-party-notices.ts",
        "//skills:tree",
    ]

    go_test_part(
        name = "daemon_plugin_pack_test",
        case_caps = "//bazel/casecap/fragments:packages/daemon/internal/daemon/daemon_plugin_pack_test.tsv",
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_PLUGIN_PACK),
        ],
        data = native.glob(["testdata/**"]) + [":daemon_plugin_releases"],
        deadline = 120,
        env = {"LEGION_TEST_PLUGIN_RELEASES": "$(rlocationpath :daemon_plugin_releases)"},
        env_inherit = [],
        services = [],
        tags = ["x86_64"],
        tools = [
            "jj",
            "jq",
            "omp",
            "tar",
        ],
    )

    go_tagged_inner(
        name = "daemon_step_models_chain_test_inner",
        of = "daemon_plugin_pack_test",
        data = [],
        tag = "e2e",
    )

    bun_output(
        name = "daemon_plugin_releases",
        srcs = plugin_sources,
        command = [
            "bash",
            "-ec",
            """
for package in pi-envoy pi-legion; do
    tarball=$(bash scripts/e2e/lib/pack-plugin.sh "$package" "$1/$package")
    mv "$tarball" "$1/$package.tgz"
    rmdir "$1/$package"
done
""",
            "pack-plugin-releases",
        ],
        tools = ["//bazel/tools:jq"],
    )

    bun_output(
        name = "daemon_claude_envoy_build",
        srcs = plugin_sources + [
            "//:bazel_pins",
            "//packages/claude-envoy:tree",
        ],
        command = [
            "bash",
            "-ec",
            'bun packages/claude-envoy/scripts/build.ts --out "$1/claude-envoy"',
            "build-claude-envoy",
        ],
    )

    _merged_directories(
        name = "daemon_step_models_chain_plugins",
        directories = [
            ":daemon_claude_envoy_build",
            ":daemon_plugin_releases",
        ],
    )

    caps = go_case_cap(
        "daemon_step_models_chain_test",
        {},
        ["//bazel/go:wrapper.sh"],
        "//bazel/casecap/fragments:packages/daemon/internal/daemon/daemon_step_models_chain_test.tsv",
    )
    with_tools_test(
        name = "daemon_step_models_chain_test",
        size = "medium",
        args = [
            "$(rootpath :daemon_step_models_chain_test_inner)",
            "-test.run",
            anchored(_STEP_MODELS_CHAIN),
            "-test.v",
        ],
        data = caps.data + native.glob(["testdata/**"]) + plugin_sources + [
            ":daemon_step_models_chain_test_inner",
            ":daemon_step_models_chain_plugins",
            ":test_files",
            "//:go_work",
            "//packages/daemon/cmd/legion",
            "//packages/daemon/cmd/legiond",
            "//packages/envoy/cmd/dispatch:dispatch_test_plain",
            "//scripts:e2e/step-models-check.sh",
            "//scripts/e2e/lib:dispatch-read.sh",
            "//scripts/e2e/lib:step-models-check.ts",
        ],
        deadline = 120,
        env = {
            "GO_TEST_RUN_FROM_BAZEL": "1",
            "LEGION_TEST_BUILD_BAZEL": "1",
            "LEGION_TEST_BUILD_DISPATCH": "$(rlocationpath //packages/envoy/cmd/dispatch:dispatch_test_plain)",
            "LEGION_TEST_BUILD_LEGION": "$(rlocationpath //packages/daemon/cmd/legion)",
            "LEGION_TEST_BUILD_LEGIOND": "$(rlocationpath //packages/daemon/cmd/legiond)",
            "LEGION_TEST_CHAIN_PLUGINS": "$(rlocationpath :daemon_step_models_chain_plugins)",
        } | caps.env,
        services = [
            "nats_jetstream",
            "postgres",
        ],
        tags = ["go-case-cap", "x86_64"],
        test = "step-models-chain-run.sh",
        tools = [
            "bun",
            "claude",
            "jj",
            "jq",
            "omp",
            "tmux",
        ],
    )
