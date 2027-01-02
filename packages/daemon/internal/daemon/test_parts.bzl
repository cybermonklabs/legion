"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap", "go_test_part")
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

# The test runs one scratch Dispatch and a daemon rig for each of its thirty cases, side by side, so it
# has a part of its own.
_NEW_WORK_CONTINUATION = [
    "TestNewWorkOnMergedWorkContinuesItsIssue",
]

_HELD_SHUTDOWN = [
    "TestAPersonsBacklogMoveDeliveredAgainWhileItsReleaseIsHeldEndsTheAgentOnce",
    "TestAStopRowForAClaimTheDaemonNeitherRunsNorStoresFinishesWithoutALauncherCall",
    "TestAStopTaskRetriedWhileItsWorkersShutdownIsHeldShutsTheWorkerDownOnce",
]

_LOST_ANSWER_RETRY = [
    "TestALostAnswerReachesItsRequesterOnTheRetryAndTheWriteActsOnce",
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
    "daemon_actual_dependency_child_test": "TestAChildsWaitersStartOnlyOnTheDeliveryEachNames",
    "daemon_actual_dependency_waiters_test": "TestEachWaiterStartsOnlyOnTheDeliveryItsDependencyNames",
    "daemon_agents_keys_test": "TestTheAgentsOfOneIssueFollowTheirKeysAndTheArchitectAcceptsItsOwnTask",
    "daemon_agents_lost_session_test": "TestALostOrIncompatibleKeyedSessionGetsAFreshAgentAndTheArchitectIsToldOnce",
    "daemon_controller_held_statistics_test": "TestAControllerIssueCommitsItsEventsAndRecoveryWhileItsStatisticsReadIsHeld",
    "daemon_custom_merge_plan_test": "TestAnEditedCustomPlanStartsItsMergeTaskAndRetroTogether",
    "daemon_custom_plan_roles_test": "TestSelectedCustomPlanRolesAttestTheImplementation",
    "daemon_custom_repository_roles_refused_test": "TestSelectedCustomRepositoryRolesThatCannotLaunchAreRefused",
    "daemon_custom_repository_roles_test": "TestSelectedCustomRepositoryRolesAttestTheImplementation",
    "daemon_dependency_swap_x_test": "TestDependencySwapKeepsAttestationTargetsWhenXNeedsTheReport",
    "daemon_dependency_swap_y_test": "TestDependencySwapKeepsAttestationTargetsWhenYNeedsTheReport",
    "daemon_joined_checks_between_test": "TestJoinedChecksAttestTheirNamedInputsWithTheJoinedInputBetweenItsParts",
    "daemon_joined_checks_first_test": "TestJoinedChecksAttestTheirNamedInputsWithTheJoinedInputFirst",
    "daemon_plan_version_change_test": "TestPlanVersionsChangeTasksAroundRunningWorkAndCancelOnlyWhatTheyName",
    "daemon_start_once_test": "TestAManagedChildStartsOnceAndOnlyItsManagingArchitectMovesIt",
    "daemon_together_custom_rounds_test": "TestCustomPlanRoundsCountConfirmedCheckersAndReturnEachInputOnce",
    "daemon_together_default_round_test": "TestTheDefaultRoundReturnsTheWorkOnceAndAcceptanceWaitsForBothNewPasses",
    "daemon_together_fresh_cancel_test": "TestTogetherCancelledRoundMemberSuppliesNoPassAndWaivesNoOtherCheck",
    "daemon_together_fresh_exit_test": "TestTogetherRoundMemberThatExitsRestartsOnlyAfterItsLaunchEnds",
    "daemon_together_fresh_release_test": "TestTogetherReleasedRoundMemberIsTakenAgainAndItsOldLaunchCannotPass",
    "daemon_unplanned_default_tasks_test": "TestUnplannedIssueRunsTheDefaultTasksInOrder",
    "daemon_wait_acceptance_story_test": "TestTheWaitsOfTwoLiveLaunchesEndOnlyAtTheirTimeOrByTheirOwnExactNewsWithOneWakeEach",
    "daemon_wait_retro_story_test": "TestAParallelRetrosWaitLetsTheMergeAndTheCloseGoAndItsTimeReachesItsStillOpenRun",
}

# Each of these tests runs a Dispatch, an Envoy listener and a daemon of its own for one delivery scenario,
# so each has a part of its own.
_DELIVER_EVENT = {
    "daemon_deliver_architect_return_test": "TestAMessageThatStartsTheRootArchitectAgainReachesItOnceAfterAFailedStart",
    "daemon_deliver_kept_review_test": "TestAKeptMessageWaitsForItsTaskAndReachesTheSessionThatTaskStartsOnce",
    "daemon_deliver_stopped_backlog_test": "TestAMessageToAStoppedTaskOrToAnIssueInBacklogStartsNothing",
}

# Each of these tests runs a daemon rig for each of its three cases, side by side. As one test of twelve
# cases they took up to 59.4 s in a shard of daemon_test, so each has a part of its own.
_STOPPED_WAITS = {
    "daemon_wait_blocker_stopped_around_word_test": "TestAWaitWhoseBlockerFinishesReachesAWorkerStoppedAroundItsWordOnceItIsRetried",
    "daemon_wait_blocker_stopped_test": "TestAWaitWhoseBlockerFinishesReachesAStoppedWorkerOnceItIsRetried",
    "daemon_wait_time_stopped_around_word_test": "TestAWaitWhoseTimeComesReachesAWorkerStoppedAroundItsWordOnceItIsRetried",
    "daemon_wait_time_stopped_test": "TestAWaitWhoseTimeComesReachesAStoppedWorkerOnceItIsRetried",
}

_CONFLICT_MERGE_TEST = "TestAMergeOfMainKeepsThePlannedRunsAndAMergeOfAnotherTasksHeadRunsThemAgain"

_CONFLICT_MERGE = {
    "daemon_conflict_merge_case1_test": "case1_resolved",
    "daemon_conflict_merge_case2_test": "case2_b_go_changed",
    "daemon_conflict_merge_case3_test": "case3_c_go_left_out",
    "daemon_conflict_merge_case4_test": "case4_task_b_head",
}

_CLOSE_READ = "TestTheCloseReadARunnerHoldsWhenItsIssueLeavesEndsWithThatAttempt"

_APPROVAL_LAUNCH = "TestOnlyANewPullHeadMakesTheDaemonRelaunchThePlannedPasses"

_APPROVAL_LAUNCH_CASES = {
    "daemon_approval_launch_case10_test": "case10_person_commit_without_trailer",
    "daemon_approval_launch_case1_test": "case1_implementer_commit_then_github_approvals",
    "daemon_approval_launch_case2_test": "case2_force_push_of_the_same_tree",
    "daemon_approval_launch_case3_test": "case3_rebase_after_main_moves",
    "daemon_approval_launch_case4_test": "case4_base_branch_becomes_release",
    "daemon_approval_launch_case5_test": "case5_person_approval_dismissed",
    "daemon_approval_launch_case6_test": "case6_other_reviewer_requests_changes",
    "daemon_approval_launch_case7_test": "case7_reviewing_agent_commit",
}

PART_TESTS = (
    _PLUGIN_PACK
    + _KEPT_PROPERTY
    + _NATS_GRANT_SERVERS
    + _PROJECT_MOVE
    + _WORKER_STREAM_TLS
    + _STATE_EVENT_WIRE
    + _TASK_LAUNCH_ROLES
    + _HELD_CHILD_START
    + _STOPPED_HELPER_BOUND
    + _NEXT_CHANGE_DOORS
    + _NEW_WORK_CONTINUATION
    + _HELD_SHUTDOWN
    + _LOST_ANSWER_RETRY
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
    + sorted(_DELIVER_EVENT.values())
    + sorted(_STOPPED_WAITS.values())
    + sorted(_MSGID_CLOSURE.values())
    + [_CLOSE_READ, _CONFLICT_MERGE_TEST]
    + [_APPROVAL_LAUNCH]
)

def composed_workflow_test_parts(daemon_test_env, daemon_test_data):
    for case in [
        "child-wait-defaults",
        "unplanned-takeover",
        "public-take",
        "subset",
        "outside-verified-close",
        "outside-backlog",
        "review-pass-first",
        "review-pass-merge-only",
        "review-pass-ci-ok",
        "review-pass-ci-ok-after-merge",
        "nested-join",
        "pod-plan-to-close",
        "existing-pr",
    ]:
        _composed_workflow_test_part(case.replace("-", "_"), case, anchored(["TestComposedWorkflowsLive"]), daemon_test_env, daemon_test_data)
    _composed_workflow_test_part("cancel_last_task", "cancel-last-task", anchored(["TestComposedCancelLastTaskLive"]), daemon_test_env, daemon_test_data)
    for name, row in [
        ("before", "restart-before-custody"),
        ("after", "restart-after-custody"),
    ]:
        _composed_workflow_test_part(
            "handover_joined_" + name,
            "handover-joined",
            anchored(["TestComposedHandoverKeepsTheOriginalWorkAndFencesTheFormerHolderLive"]) + "/^" + row + "$$",
            daemon_test_env,
            daemon_test_data,
        )
    for name, test in [
        ("review_pass_merge_only_joined", "TestAReviewPassWithOnlyMergeChecksLeftStartsOwnerAcceptanceLive"),
        ("review_pass_ci_ok_joined", "TestAReviewPassWaitsForQueuedCIOKBeforeOwnerAcceptanceLive"),
    ]:
        _composed_workflow_test_part(name, name.replace("_", "-"), anchored([test]), daemon_test_env, daemon_test_data)
    _composed_workflow_test_part("outside_claim", "outside-claim", anchored(["TestComposedOutsideTaskClaimLive"]), daemon_test_env, daemon_test_data)
    for name, test in [
        ("review_readiness_wait", "TestComposedReviewReadinessWaitLive"),
        ("review_readiness_merge", "TestComposedReviewReadinessMergeLive"),
    ]:
        _composed_workflow_test_part(name, "review-pass-ci-ok", anchored([test]), daemon_test_env, daemon_test_data)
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
    for name, row in [
        ("live_holder", "live-holder"),
        ("silent_holder", "silent-holder"),
        ("race_launch_first", "independent-launch-queued-first"),
        ("race_first_taker_first", "first-taker-queued-first"),
        ("race_second_taker_first", "second-taker-queued-first"),
        ("race_at_once", "all-three-at-once"),
    ]:
        _composed_workflow_test_part(
            "takeover_" + name,
            "unplanned-takeover-live",
            anchored(["TestComposedUnplannedTakeoverLive"]) + "/^" + row + "$$",
            daemon_test_env,
            daemon_test_data,
        )
    for test, cases in [
        ("TestComposedWorkflowReturnLifecycleLive", [
            "failed-review",
            "standalone-tester",
            "acceptance-returns-tester",
            "prerequisite-tester",
            "standalone-planner",
        ]),
        ("TestComposedWorkflowReturnSixRoundsLive", ["six-rounds"]),
    ]:
        for case in cases:
            _composed_workflow_test_part("return_" + case.replace("-", "_"), case, anchored([test]), daemon_test_env, daemon_test_data)
    for case in ["prerequisite-tester", "standalone-planner"]:
        _composed_workflow_test_part("return_links_" + case.replace("-", "_"), case, anchored(["TestComposedWorkflowReturnRoundLinksLive"]), daemon_test_env, daemon_test_data)

def _composed_workflow_test_part(name, case, run, daemon_test_env, daemon_test_data):
    go_test_part(
        name = "composed_" + name + "_test",
        size = "small",
        timeout = "short",
        of = "step_records_writer_live_test",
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
    go_test_part(
        name = "daemon_close_read_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored([_CLOSE_READ]),
        ],
        deadline = 60,
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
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
        name = "daemon_lost_answer_retry_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_LOST_ANSWER_RETRY),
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

    go_test_part(
        name = "daemon_new_work_continuation_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_NEW_WORK_CONTINUATION),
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
            tools = [
                "jj",
                "tmux",
            ],
        )

    for name, test in _DELIVER_EVENT.items():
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

    for name, case in _CONFLICT_MERGE.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = [
                "-test.run",
                anchored([_CONFLICT_MERGE_TEST]) + "/^" + case + "$$",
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

    for name, case in _APPROVAL_LAUNCH_CASES.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = [
                "-test.run",
                "^" + _APPROVAL_LAUNCH + "$$/^" + case + "$$",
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
