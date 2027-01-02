"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap", "go_test_part")
load("//bazel/go:required_cases.bzl", "required_cases_check")
load("//bazel/go:test_pipeline.bzl", "part_of")
load("//bazel/tools:defs.bzl", "with_tools_test")
load("//scripts/e2e/lib:plugin_pack.bzl", "PLUGIN_SOURCES", "plugin_pack")
load(":merged_directories.bzl", _merged_directories = "merged_directories_rule")

TASK_LIFECYCLE_TESTS = [
    "TestABacklogMoveCutsTheTurnOfEachWorkerItStops",
    "TestAParentStartsNoWorkerForATaskBoundToItsChild",
    "TestAPlanThatCancelsARunningTaskEndsItsTurnAndLeavesTheOtherTaskWorking",
    "TestTheRequiredPassClosesTheBoundChildOnce",
]

_PLUGIN_PACK = [
    "TestTheAgentModelCheckOnTheRealOhMyPi",
    "TestTheGateTakesNoOverlayFromTheHomesEnvFile",
    "TestTheImageProbeResolvesTheAgentsTheDaemonsPromptsName",
    "TestThePromptReferenceProbeOnTheRealOhMyPi",
    "TestTheRealPluginsOnTheRealOhMyPi",
]

_NATS_GRANT_SERVERS = [
    "TestDaemonPermissionsOnRealServers",
]

_KEPT_PROPERTY = [
    "TestKeptDecisionsReachTheCurrentArchitectOnce",
]

_STEP_MODELS_CHAIN = [
    "TestLateCompletionsThroughTheRealClaudeLegionToolLive",
    "TestScriptedStandinIdentifiesOnlyIssuedSystemContexts",
    "TestScriptedStandinRetainsEachIssuedSubagentContext",
    "TestStepModelsLive",
    "TestTheLocalRuntimeGivesAStandInNoStopGrace",
    "TestTheLocalRuntimeGivesAnAgentItsStopGrace",
    "TestTheProofsOmpHomeWaitsForABrowserChildWithoutHome",
]

_PROJECT_MOVE = [
    "TestAProjectMovesToAnotherClusterAndBack",
]

_PROJECT_RELEASE_RESTART = [
    "TestAProjectReleaseAndRestartOnTheSameConfiguration",
]

_REAL_TASK_PROCESS = [
    "TestABootAdoptsTheRealProcessACrashedLaunchStartedAndRecordsNoneForOneItDidNotStart",
]

_WORKER_STREAM_TLS = [
    "TestTheDaemonServesTheWorkerStreamOnItsTLSAPIPort",
]

# INFRA-9380's msgid closure proof, one part per test: each test starts a broker, a JetStream
# server and two listener processes for each of its four cases, and the three tests
# together outlast one small test's 60 s on a slow node. The test_suite daemon_msgid_closure_test
# runs the three.
_MSGID_CLOSURE = {
    "daemon_msgid_closure_control_test": "TestMsgIDClosureControlFirstCallerWins",
    "daemon_msgid_closure_refusal_test": "TestMsgIDClosureRefusedCallersLeaveNoFrame",
    "daemon_msgid_closure_restart_test": "TestMsgIDClosureRestartAcksOriginalSequence",
}

_STATE_EVENT_WIRE = [
    "TestAnAdmissionStateEventNamesNoIssue",
]

_TASK_LAUNCH_ROLES = [
    "TestAPodPlacementTheRuntimeCannotGiveIsRefusedToTheArchitect",
    "TestATaskWhoseRoleCannotLaunchTellsTheArchitectWhileOtherTasksStart",
]

_HELD_CHILD_START = [
    "TestAHeldChildStartsOnceAcrossARepeatedTodoAndARestart",
]

_STOPPED_HELPER_BOUND = [
    "TestAStoppedHelperHoldsTheStoreLockOnlyToItsBound",
]

_NEXT_CHANGE_DOORS = [
    "TestEachDoorOfARequestOnMergedWorkStartsOneNextChange",
]

_HIDDEN_STOP_ORDERS = [
    "TestAStopNoticeWithoutASourceEndsWhereTheNamedOneDoes",
]

_HELD_SHUTDOWN = [
    "TestAPersonsBacklogMoveDeliveredAgainWhileItsReleaseIsHeldEndsTheAgentOnce",
    "TestAStopRowForAClaimTheDaemonNeitherRunsNorStoresFinishesWithoutALauncherCall",
    "TestAStopTaskRetriedWhileItsWorkersShutdownIsHeldShutsTheWorkerDownOnce",
]

_TREE_STOP = [
    "TestAWaitWakeHeldBeforeAStopTakesNoWorkAcrossARestartAndTheResume",
]

_SESSION_PARK_STOP = [
    "TestAReceivedStopCutsEachTurnItReachesFromItsCommitNotFromTheOutboxSweep",
    "TestAStopTheDaemonMissedCutsEachTurnAtItsFirstSuccessfulRead",
    "TestBacklogStopARetitleKeepsTheStopItsParkMade",
]

_ACCEPTANCE_BRIEF = [
    "TestTheAcceptanceBriefNamesBothCurrentPassReports",
]

_RETURNED_IMPLEMENTER = [
    "TestFailedTesterReportStartsTheReturnedImplementerOnItsConfirmedPull",
]

_RETRO_WAIT = [
    "TestAParallelRetrosWaitStandsBesideTheMergeAndItsDeadlineReachesItsOpenRun",
]

_TASK_AGENTS = [
    "TestALostKeyedSessionStartsTheNextTaskFreshAndTellsTheArchitectOnce",
    "TestDefaultTestAndReviewRunTogetherOnTwoAgentsAtOneRevision",
    "TestTwoChecksOfOneKeyTakeTurnsAndAChangeOfRoleStartsASessionOfItsOwn",
]

_ADMISSION_GRANT = [
    "TestAGrantWhoseAnswerWasLostHoldsTheLastSlotAcrossARestart",
    "TestProductionOutsideTaskUsesExecutingAdmission",
]

_POD_UPDATE_ORDERS = [
    "TestPodUpdateEndsTheRoundForEachPodAndMemberOrder",
]

_DELIVERED_END_TIMEOUT = [
    "TestDeliveredEndRecoveryCountsAnotherIssueWhenTheFirstTimesOut",
]

_MARK_LAUNCH = [
    "TestAMarkTheLaunchCouldNotWriteStaysDue",
]

# Each of these tests runs a daemon, a Dispatch server and workers for one task after another (the custom
# roles tests, one such rig for each of at most three cases, side by side), and two together do not fit one
# small test's 60 s on a busy runner. In a shard of daemon_test, such a test can start after most of the
# shard's time is gone. So each has a part of its own.
_ATTESTATION = {
    "daemon_custom_plan_roles_test": "TestSelectedCustomPlanRolesAttestTheImplementation",
    "daemon_custom_repository_roles_refused_test": "TestSelectedCustomRepositoryRolesThatCannotLaunchAreRefused",
    "daemon_custom_repository_roles_test": "TestSelectedCustomRepositoryRolesAttestTheImplementation",
    "daemon_dependency_swap_x_test": "TestDependencySwapKeepsAttestationTargetsWhenXNeedsTheReport",
    "daemon_dependency_swap_y_test": "TestDependencySwapKeepsAttestationTargetsWhenYNeedsTheReport",
    "daemon_joined_checks_between_test": "TestJoinedChecksAttestTheirNamedInputsWithTheJoinedInputBetweenItsParts",
    "daemon_joined_checks_first_test": "TestJoinedChecksAttestTheirNamedInputsWithTheJoinedInputFirst",
    "daemon_unplanned_default_tasks_test": "TestUnplannedIssueRunsTheDefaultTasksInOrder",
}

# Each of these tests runs a daemon rig for each of its three cases, side by side. As one test of twelve
# cases they took up to 59.4 s in a shard of daemon_test, so each has a part of its own.
_STOPPED_WAITS = {
    "daemon_wait_blocker_stopped_around_word_test": "TestAWaitWhoseBlockerFinishesReachesAWorkerStoppedAroundItsWordOnceItIsRetried",
    "daemon_wait_blocker_stopped_test": "TestAWaitWhoseBlockerFinishesReachesAStoppedWorkerOnceItIsRetried",
    "daemon_wait_time_stopped_around_word_test": "TestAWaitWhoseTimeComesReachesAWorkerStoppedAroundItsWordOnceItIsRetried",
    "daemon_wait_time_stopped_test": "TestAWaitWhoseTimeComesReachesAStoppedWorkerOnceItIsRetried",
}

_READBACK_CASES_CHECK = "//packages/daemon/internal/daemon:readback_required_cases_run"

_READBACK_COMPOSED = ["outside-verified-close"]

_READBACK_INTAKE = {
    "daemon_readback_held_issue_read_test": "TestReadbackHoldsOneIssuesSecondReadBehindItsFirstAndLeavesAnotherIssueFree",
    "daemon_readback_forged_warning_test": "TestReadbackWarnsAndAcknowledgesEachForgedEventAtAVisibleRevision",
    "daemon_readback_forged_no_work_test": "TestReadbackAForgedEventChangesNoWorkAndMakesNoReceipt",
    "daemon_readback_genuine_after_forged_test": "TestReadbackTakesTheGenuineEventOnceAfterAForgedEvent",
    "daemon_readback_copied_payload_test": "TestReadbackAppliesACopiedPayloadOnlyOnceItsIDIsStored",
    "daemon_readback_other_issue_event_test": "TestReadbackTakesAnEventOnlyFromTheIssueDispatchStoresItFor",
    "daemon_readback_stored_sequence_test": "TestReadbackTakesTheStoredSequenceAndStatusOverTheNotice",
    "daemon_readback_stored_type_test": "TestReadbackAppliesTheStoredTypeOfTheNamedEventAndEachEventOnItsOwnNotice",
    "daemon_readback_stored_approver_test": "TestReadbackOpensTheGateOnlyForTheStoredPersonsApproval",
    "daemon_readback_stored_responder_test": "TestReadbackRecordsTheStoredResponderOfAnAnswer",
    "daemon_readback_stored_changes_reason_test": "TestReadbackTellsTheStoredActorAndReasonOfARequestForChanges",
    "daemon_readback_false_future_sequence_test": "TestReadbackAFalseFutureSequenceBlocksNeitherTheNextTaskStartNorTheHeldListing",
    "daemon_readback_duplicate_after_catch_up_test": "TestReadbackDuplicateAfterCatchUpMakesNoLookupOrEffect",
    "daemon_readback_failed_lookup_test": "TestReadbackRetriesAFailedEventLookup",
    "daemon_readback_failed_history_test": "TestReadbackRetriesAFailedHistoryRead",
    "daemon_readback_lagging_snapshot_test": "TestReadbackRetriesWhileTheSnapshotLags",
    "daemon_readback_both_reads_lag_test": "TestReadbackRetriesWhileBothReadsLag",
    "daemon_readback_stored_parent_change_test": "TestReadbackQueuesTheRootsOfAParentChangeOnlyDispatchStores",
    "daemon_readback_claimed_parent_change_test": "TestReadbackQueuesNoRootForAParentChangeOnlyTheNoticeClaims",
    "daemon_readback_stored_lifecycle_test": "TestReadbackTakesTheStoredLifecycleLabelsAndPriority",
    "daemon_readback_retrying_notice_test": "TestReadbackARetryingNoticeDoesNotDelayALaterGenuineNoticeOfTheSameIssue",
    "daemon_readback_lagging_notice_unacked_test": "TestReadbackALaggingNoticeStaysUnacknowledgedUntilItsEventTakesEffect",
    "daemon_readback_lagging_notice_frees_work_test": "TestReadbackARetryingNoticeHoldsNoLaterUnrelatedAdmission",
    "daemon_readback_lagging_notice_restart_test": "TestReadbackARestartDuringTheRetryLosesNoNotice",
    "daemon_readback_many_retrying_notices_test": "TestReadbackAThousandRetryingNoticesLeaveRoomForLaterWork",
}

_READBACK_CLOSE_RANK = {
    "daemon_readback_rank_foreign_genuine_test": "TestReadbackRankGenuineForeignEventUnderTheAbsentIDInvalidatesOnce",
    "daemon_readback_rank_future_update_test": "TestReadbackRankFutureUpdateGivesUpWithoutReceiptThenItsGenuineEventInvalidatesOnce",
    "daemon_readback_rank_gap_foreign_test": "TestReadbackRankGapAndAbsentForeignEventWarnAndLeaveTheDecisionValid",
}

_READBACK_DEPENDENCY = {
    "daemon_readback_dependency_earlier_test": "TestTheEarlierDispatchsDependencyNoticeStartsTheWaitingTask",
    "daemon_readback_dependency_current_test": "TestTheCurrentDispatchsDependencyNoticeStartsTheWaitingTask",
    "daemon_readback_dependency_source_test": "TestADependencyNoticeKeepsItsSourceAndAnotherProjectsReleasesNoWork",
    "daemon_readback_dependency_pre_v62_8_test": "TestAPreV62Point8DispatchsDependencyNoticeWithoutASequenceStartsTheWaitingTask",
}

_READBACK_DEPENDENCY_UNLISTED = {
    "daemon_readback_dependency_earlier_seq_omitted_test": "TestTheEarlierDispatchsDependencyNoticeOmitsTheSequence",
}

_RELEASE_ONE_DISPATCH = {
    "LEGION_TEST_RELEASE_ONE_DISPATCH": "//packages/envoy/scripts:dispatch_release_one_base_release",
}

_READBACK_DEPENDENCY_BUILDS = {
    "daemon_readback_dependency_earlier_seq_omitted_test": _RELEASE_ONE_DISPATCH,
    "daemon_readback_dependency_earlier_test": _RELEASE_ONE_DISPATCH,
    "daemon_readback_dependency_pre_v62_8_test": {
        "LEGION_TEST_EARLIER_DEPENDENCY_DISPATCH": "//packages/envoy/scripts:dispatch_dependency_wake_earlier_release",
    },
    "daemon_readback_dependency_source_test": _RELEASE_ONE_DISPATCH,
}

_JOINED_PUBLISHERS = {
    "daemon_joined_dependency_publishers_test": "TestTheDependencyNoticesOfTheCurrentAndTheEarlierDispatchReloadTheirIssueAndStartIt",
}

_JOINED_PUBLISHERS_EARLIER = "//packages/envoy/scripts:dispatch_dependency_wake_earlier_release"

_READBACK_ROLE_WAKE = {
    "daemon_readback_role_wake_current_current_live_test": "TestReadbackRoleWakeLiveRoleFirstInputIsItsMessageCurrentClientCurrentListener",
    "daemon_readback_role_wake_current_current_stopped_test": "TestReadbackRoleWakeStoppedRoleStaysUnclaimedCurrentClientCurrentListener",
    "daemon_readback_role_wake_current_current_unretained_test": "TestReadbackRoleWakeUnretainedOfferSuppliesNoInputCurrentClientCurrentListener",
    "daemon_readback_role_wake_earlier_current_live_test": "TestReadbackRoleWakeLiveRoleFirstInputIsItsMessageEarlierClientCurrentListener",
    "daemon_readback_role_wake_earlier_current_stopped_test": "TestReadbackRoleWakeStoppedRoleStaysUnclaimedEarlierClientCurrentListener",
    "daemon_readback_role_wake_earlier_current_unretained_test": "TestReadbackRoleWakeUnretainedOfferSuppliesNoInputEarlierClientCurrentListener",
    "daemon_readback_role_wake_earlier_earlier_flag_test": "TestReadbackRoleWakeEarlierWakeNamesTheRetentionFlagOnlyOnAKept202EarlierClientEarlierListener",
    "daemon_readback_role_wake_earlier_earlier_live_test": "TestReadbackRoleWakeLiveRoleFirstInputIsItsMessageEarlierClientEarlierListener",
    "daemon_readback_role_wake_earlier_earlier_stopped_test": "TestReadbackRoleWakeStoppedRoleStaysUnclaimedEarlierClientEarlierListener",
    "daemon_readback_role_wake_earlier_earlier_unretained_test": "TestReadbackRoleWakeUnretainedOfferSuppliesNoInputEarlierClientEarlierListener",
}

_READBACK_ROLE_WAKE_UNLISTED = {
    "daemon_readback_role_wake_earlier_earlier_flag_omitted_test": "TestReadbackRoleWakeEarlierWakeOmitsTheRetentionFlagForBoth202And404EarlierClientEarlierListener",
}

_READBACK_ROLE_WAKE_BUILDS = {
    "DISPATCH_RELEASE_ONE_LISTENER_BUILD": "//packages/envoy/scripts:dispatch_release_one_listener_release",
    "READBACK_RELEASE_ONE_BASE_CLIENT": "//packages/envoy-client:readback_publish_release_one_base",
    "READBACK_TREE_CLIENT": "//packages/envoy-client:readback_publish_tree",
}

_JOINED_READBACK = {
    "daemon_readback_joined_rank_test": "TestJoinedRankCuesAndStoredIssueChangesFollowDispatch",
    "daemon_readback_joined_story_test": "TestTheStoredEventDecidesEachNoticeAcrossOneIssuesStory",
}

_JOINED_BACKLOG_STOP_TEST = "TestReadbackABacklogStopEndsTheOriginalAgentAndItsWriterByItsDeadline"

_JOINED_BACKLOG_STOP = {
    "daemon_joined_backlog_stop_delivered_test": "delivered",
    "daemon_joined_backlog_stop_withheld_event_unread_test": "withheld_event_unread",
    "daemon_joined_backlog_stop_withheld_test": "withheld",
}

_READBACK_BACKLOG = {
    "daemon_readback_backlog_notice_test": "TestReadbackABacklogNoticeEndsTheOriginalAgentAndItsWriterWithinTheCommitBound",
    "daemon_readback_backlog_withheld_gap_test": "TestReadbackAWithheldBacklogMoveSeveralRevisionsPastTheRecordRecoversTheCurrentFacts",
    "daemon_readback_backlog_withheld_test": "TestReadbackAWithheldBacklogMoveRecoversTheCurrentFactsAndEndsTheOriginalAgentAndItsWriter",
}

_JOINED_ROLE_MESSAGE_PAIRS = {
    "daemon_joined_role_message_pair_current_current_test": "TestRoleMessagePairCurrentClientCurrentListener",
    "daemon_joined_role_message_pair_earlier_current_test": "TestRoleMessagePairEarlierClientCurrentListener",
    "daemon_joined_role_message_pair_earlier_earlier_test": "TestRoleMessagePairEarlierClientEarlierListener",
    "daemon_joined_role_message_wake_unflagged_test": "TestRoleMessageWakeWithoutItsRetentionFlagMovesTheDaemonTheSameWay",
}

_JOINED_ROLE_MESSAGE_PAIRS_BUILDS = {
    "LEGION_TEST_PAIRS_CURRENT_CLIENT": "//scripts:role_message_pairs_current",
    "LEGION_TEST_PAIRS_EARLIER": "//scripts:role_message_pairs_earlier",
}

PART_TESTS = (
    _PLUGIN_PACK
    + _KEPT_PROPERTY
    + _NATS_GRANT_SERVERS
    + _PROJECT_MOVE
    + _PROJECT_RELEASE_RESTART
    + _WORKER_STREAM_TLS
    + _STATE_EVENT_WIRE
    + _TASK_LAUNCH_ROLES
    + _HELD_CHILD_START
    + _STOPPED_HELPER_BOUND
    + _NEXT_CHANGE_DOORS
    + _HIDDEN_STOP_ORDERS
    + _HELD_SHUTDOWN
    + _TREE_STOP
    + _SESSION_PARK_STOP
    + _REAL_TASK_PROCESS
    + _ACCEPTANCE_BRIEF
    + _RETURNED_IMPLEMENTER
    + _RETRO_WAIT
    + _TASK_AGENTS
    + _ADMISSION_GRANT
    + _POD_UPDATE_ORDERS
    + _DELIVERED_END_TIMEOUT
    + _MARK_LAUNCH
    + sorted(_ATTESTATION.values())
    + sorted(_STOPPED_WAITS.values())
    + sorted(_MSGID_CLOSURE.values())
    + sorted(_READBACK_INTAKE.values())
    + sorted(_READBACK_CLOSE_RANK.values())
    + sorted(_READBACK_DEPENDENCY.values())
    + sorted(_READBACK_DEPENDENCY_UNLISTED.values())
    + sorted(_READBACK_ROLE_WAKE.values())
    + sorted(_READBACK_ROLE_WAKE_UNLISTED.values())
    + sorted(_READBACK_BACKLOG.values())
    + sorted(_JOINED_READBACK.values())
    + sorted(_JOINED_PUBLISHERS.values())
    + sorted(_JOINED_ROLE_MESSAGE_PAIRS.values())
    + [_JOINED_BACKLOG_STOP_TEST]
)

def composed_workflow_test_parts(daemon_test_env, daemon_test_data):
    for case in [
        "child-wait-defaults",
        "unplanned-takeover",
        "subset",
        "outside-verified-close",
        "review-pass-first",
        "review-pass-merge-only",
        "review-pass-ci-ok",
        "review-pass-ci-ok-after-merge",
        "nested-join",
        "pod-plan-to-close",
    ]:
        _composed_workflow_test_part(case.replace("-", "_"), case, anchored(["TestComposedWorkflowsLive"]), daemon_test_env, daemon_test_data)
    _composed_workflow_test_part("cancel_last_task", "cancel-last-task", anchored(["TestComposedCancelLastTaskLive"]), daemon_test_env, daemon_test_data)
    for name, rows in [
        ("original_team", "management-fence|original-team"),
        ("separate_team", "separate-team"),
    ]:
        _composed_workflow_test_part(
            "handover_" + name,
            "handover",
            anchored(["TestComposedWorkflowsLive"]) + "/^handover$$/^(" + rows + ")$$",
            daemon_test_env,
            daemon_test_data,
        )

def _composed_workflow_test_part(name, case, run, daemon_test_env, daemon_test_data):
    go_test_part(
        name = "composed_" + name + "_test",
        size = "small",
        timeout = "short",
        of = "step_records_writer_live_test",
        check = _READBACK_CASES_CHECK if case in _READBACK_COMPOSED else None,
        args = [
            "-test.run",
            run,
            "-test.v",
        ],
        data = daemon_test_data,
        deadline = 60,
        env = dict(daemon_test_env, LEGION_E2E_COMPOSED_CASES = case),
        images = [],
        services = ["postgres_dispatch"],
        shared = True,
        tools = [
            "bun",
            "git",
            "jj",
            "tmux",
        ],
    )

def daemon_test_parts(daemon_test_env):
    """Declares the parts, after daemon_test, whose env daemon_test_env is."""
    required_cases_check(
        name = "readback_required_cases",
        cases = "readback_required_cases.json",
    )
    sh_binary(
        name = "readback_required_cases_run",
        testonly = True,
        srcs = ["readback-required-cases.sh"],
        data = [":readback_required_cases"],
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
            "cpu:4",
            "resources:memory:768",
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
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_project_release_restart_test",
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_PROJECT_RELEASE_RESTART),
        ],
        deadline = 120,
        shared = True,
        tools = [
            "jj",
            "tmux",
        ],
    )

    for name, test in _MSGID_CLOSURE.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = [
                "-test.run",
                anchored([test]),
            ],
            deadline = 60,
            env = daemon_test_env,
            services = ["postgres"],
            shared = True,
            tags = ["x86_64"],
            tools = ["jj"],
        )
    native.test_suite(
        name = "daemon_msgid_closure_test",
        tests = [":" + name for name in sorted(_MSGID_CLOSURE)],
    )

    go_test_part(
        name = "daemon_worker_stream_tls_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_WORKER_STREAM_TLS),
        ],
        deadline = 60,
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_held_shutdown_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_HELD_SHUTDOWN),
        ],
        deadline = 60,
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_real_task_process_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_REAL_TASK_PROCESS),
        ],
        deadline = 60,
        images = [],
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_state_event_wire_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_STATE_EVENT_WIRE),
        ],
        deadline = 60,
        images = [],
        services = [],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )

    go_test_part(
        name = "daemon_task_launch_roles_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_TASK_LAUNCH_ROLES),
        ],
        deadline = 60,
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_held_child_start_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_HELD_CHILD_START),
        ],
        deadline = 60,
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_stopped_helper_bound_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_STOPPED_HELPER_BOUND),
        ],
        deadline = 60,
        images = [],
        services = [],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )

    go_test_part(
        name = "daemon_next_change_doors_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_NEXT_CHANGE_DOORS),
        ],
        deadline = 60,
        images = [],
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )

    for name, args in [
        ("root", ["-test.run", anchored(_HIDDEN_STOP_ORDERS) + "/^root,"]),
        ("children", ["-test.run", anchored(_HIDDEN_STOP_ORDERS), "-test.skip", anchored(_HIDDEN_STOP_ORDERS) + "/^root,"]),
    ]:
        go_test_part(
            name = "daemon_hidden_stop_orders_" + name + "_test",
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = args,
            deadline = 60,
            images = [],
            services = ["postgres"],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = ["jj"],
        )

    go_test_part(
        name = "daemon_tree_stop_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_TREE_STOP),
        ],
        deadline = 60,
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_session_park_stop_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_SESSION_PARK_STOP),
        ],
        deadline = 60,
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_acceptance_brief_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_ACCEPTANCE_BRIEF),
        ],
        deadline = 60,
        images = [],
        services = [],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )

    go_test_part(
        name = "daemon_returned_implementer_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_RETURNED_IMPLEMENTER),
        ],
        deadline = 60,
        images = [],
        services = ["postgres_dispatch"],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )

    go_test_part(
        name = "daemon_retro_wait_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_RETRO_WAIT),
        ],
        deadline = 60,
        images = [],
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )

    go_test_part(
        name = "daemon_task_agents_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_TASK_AGENTS),
        ],
        deadline = 60,
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_admission_grant_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_ADMISSION_GRANT),
        ],
        deadline = 60,
        shared = True,
        tags = ["x86_64"],
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_pod_update_orders_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_POD_UPDATE_ORDERS),
        ],
        deadline = 60,
        images = [],
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )

    go_test_part(
        name = "daemon_delivered_end_timeout_test",
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_DELIVERED_END_TIMEOUT),
        ],
        deadline = 120,
        shared = True,
        tools = [
            "jj",
            "tmux",
        ],
    )

    go_test_part(
        name = "daemon_mark_launch_test",
        case_caps = "//bazel/casecap/fragments:packages/daemon/internal/daemon/daemon_mark_launch_test.tsv",
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_MARK_LAUNCH),
        ],
        deadline = 120,
        shared = True,
        tools = [
            "jj",
            "tmux",
        ],
    )

    for name, test in _ATTESTATION.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = [
                "-test.run",
                anchored([test]),
            ],
            deadline = 60,
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres_dispatch",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = ["jj"],
        )

    for name, test in _STOPPED_WAITS.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = [
                "-test.run",
                anchored([test]),
            ],
            deadline = 60,
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in _READBACK_INTAKE.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            deadline = 60,
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in _JOINED_READBACK.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            deadline = 60,
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, case in _JOINED_BACKLOG_STOP.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([_JOINED_BACKLOG_STOP_TEST]) + "/" + anchored([case]),
                "-test.v",
            ],
            deadline = 60,
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in _READBACK_CLOSE_RANK.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            deadline = 60,
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in dict(_READBACK_DEPENDENCY, **_READBACK_DEPENDENCY_UNLISTED).items():
        builds = _READBACK_DEPENDENCY_BUILDS.get(name, {})
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = None if name in _READBACK_DEPENDENCY_UNLISTED else _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            data = builds.values() + [
                "//packages/envoy/scripts:dispatch-build-pins.txt",
            ] if builds else None,
            deadline = 60,
            env = daemon_test_env | {
                variable: "$(rlocationpath %s)" % build
                for variable, build in builds.items()
            },
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres_dispatch",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ] + (["manual"] if name in _READBACK_DEPENDENCY_UNLISTED else []),
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in _JOINED_PUBLISHERS.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            data = [_JOINED_PUBLISHERS_EARLIER],
            deadline = 60,
            env = daemon_test_env | {
                "LEGION_TEST_EARLIER_DEPENDENCY_DISPATCH": "$(rlocationpath %s)" % _JOINED_PUBLISHERS_EARLIER,
            },
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres_dispatch",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in dict(_READBACK_ROLE_WAKE, **_READBACK_ROLE_WAKE_UNLISTED).items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = None if name in _READBACK_ROLE_WAKE_UNLISTED else _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            data = _READBACK_ROLE_WAKE_BUILDS.values() + [
                "//packages/envoy-client:srcs",
                "//packages/envoy/scripts:dispatch-build-pins.txt",
            ],
            deadline = 60,
            env = dict(daemon_test_env, **{
                variable: "$(rlocationpath %s)" % build
                for variable, build in _READBACK_ROLE_WAKE_BUILDS.items()
            }),
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ] + (["manual"] if name in _READBACK_ROLE_WAKE_UNLISTED else []),
            tools = [
                "bun",
                "jj",
                "tmux",
            ],
        )

    for name, test in _READBACK_BACKLOG.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            deadline = 60,
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in _JOINED_ROLE_MESSAGE_PAIRS.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            check = _READBACK_CASES_CHECK,
            args = [
                "-test.run",
                anchored([test]),
                "-test.v",
            ],
            data = sorted(_JOINED_ROLE_MESSAGE_PAIRS_BUILDS.values()),
            deadline = 60,
            env = dict(daemon_test_env, **{
                variable: "$(rlocationpath %s)" % build
                for variable, build in _JOINED_ROLE_MESSAGE_PAIRS_BUILDS.items()
            }),
            images = [],
            services = [
                "nats_jetstream_pool",
                "postgres",
            ],
            shared = True,
            tags = [
                "cpu:4",
                "x86_64",
            ],
            tools = [
                "bun",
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

    plugin_pack_caps = go_case_cap(
        "daemon_plugin_pack_test",
        {},
        ["//bazel/go:wrapper.sh"],
        "//bazel/casecap/fragments:packages/daemon/internal/daemon/daemon_plugin_pack_test.tsv",
    )
    with_tools_test(
        name = "daemon_plugin_pack_test",
        size = "medium",
        args = [
            "$(rootpath :rig_binary)",
            "-test.paniconexit0",
            "-test.run",
            anchored(_PLUGIN_PACK),
        ],
        data = plugin_pack_caps.data + native.glob(["testdata/**"]) + [
            ":daemon_plugin_releases",
            ":rig_binary",
        ],
        deadline = 120,
        env = {
            "GO_TEST_RUN_FROM_BAZEL": "1",
            "LEGION_TEST_PLUGIN_RELEASES": "$(rlocationpath :daemon_plugin_releases)",
        } | plugin_pack_caps.env,
        services = [],
        tags = ["go-case-cap", "x86_64"] + part_of("daemon_test"),
        test = "//bazel/go:wrapper.sh",
        tools = [
            "jj",
            "jq",
            "omp",
            "tar",
        ],
    )

    plugin_pack(name = "daemon_plugin_releases")

    bun_output(
        name = "daemon_claude_envoy_build",
        srcs = PLUGIN_SOURCES + [
            "//:bazel_pins",
            "//packages/claude-envoy:tree",
            "//scripts:codex-skill-transform.ts",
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
        testonly = True,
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
            "$(rootpath :rig_binary)",
            "-test.run",
            anchored(_STEP_MODELS_CHAIN),
            "-test.v",
        ],
        data = caps.data + native.glob(["testdata/**"]) + PLUGIN_SOURCES + [
            ":daemon_step_models_chain_plugins",
            ":rig_binary",
            "//:go_work",
            "//packages/daemon/cmd/legion",
            "//packages/daemon/cmd/legiond",
            "//packages/envoy/cmd/dispatch:dispatch_test_plain",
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
        tags = ["go-case-cap", "x86_64"] + part_of("daemon_test"),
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

    go_test_part(
        name = "daemon_task_lifecycle_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(TASK_LIFECYCLE_TESTS),
        ],
        deadline = 60,
        images = [],
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
        tools = ["jj"],
    )
