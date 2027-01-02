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

_TASK_IMPORT_RESULTS = [
    "TestImportDoesNotRestartDeliveredStepsWithoutResults",
    "TestImportKeepsAcceptedInputsAcrossIntermediateCommits",
    "TestImportKeepsDeliveredDependentsOfMissingResultsInEitherTaskOrder",
    "TestImportKeepsExactUnmergedHandoffWithoutGivingItAPass",
    "TestImportKeepsOnlyAnAcceptedUnchangedResultBeforeAStop",
    "TestImportKeepsTheQueuedCompletionOfTheDefaultPlanner",
    "TestImportKeepsTheRecordedBindingOfAnUnmergedLegacyResult",
    "TestImportRefusesARequiredGapBeforeAnUnfinishedStepOfAMergedTask",
    "TestImportRejectsDeliveredResultsWithStaleTransitiveInputsInEitherTaskOrder",
]

_TASK_IMPORT_FAILED_HISTORY = [
    "TestImportKeepsCountedFailedEarlierWorkAsHistory",
    "TestImportKeepsTheResultOfAnEarlierPassedJoiner",
    "TestImportedHistoricalGapRequestsCloseWithoutGivingTheGapAResult",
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

# This test runs a scratch Dispatch and a daemon through about forty steps, one after another. In a shard of
# daemon_test, beside the shard's other tests, it took 64.5 s and 73.1 s in Full CI run 53281334596, over the
# 60 s that a case may take. So it runs in a part of its own, without those tests beside it. Its case keeps
# the 60 s cap: alone, it took 42 to 54 s.
_BLOCKED_SCRATCH_DISPATCH = [
    "TestBlockedIssuesAreNotStartedAgainstScratchDispatch",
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
    + _TASK_IMPORT_RESULTS
    + _TASK_IMPORT_FAILED_HISTORY
    + _RETRO_WAIT
    + _TASK_AGENTS
    + _ADMISSION_GRANT
    + _POD_UPDATE_ORDERS
    + _DELIVERED_END_TIMEOUT
    + _MARK_LAUNCH
    + _BLOCKED_SCRATCH_DISPATCH
    + sorted(_ATTESTATION.values())
    + sorted(_STOPPED_WAITS.values())
    + sorted(_MSGID_CLOSURE.values())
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
    _composed_workflow_test_part(
        "frozen_approved_version_authored_spec_launch",
        "frozen-approved-spec-v3",
        anchored(["TestFrozenApprovedVersionAuthoredSpecLaunchLive"]),
        daemon_test_env,
        daemon_test_data,
    )
    for case in [
        "failed-review",
        "standalone-tester",
        "six-rounds",
        "acceptance-returns-tester",
        "prerequisite-tester",
        "standalone-planner",
    ]:
        _composed_workflow_test_part(
            "return_" + case.replace("-", "_"),
            case,
            anchored(["TestComposedWorkflowReturnLifecycleLive"]) + "/" + anchored([case]),
            daemon_test_env,
            daemon_test_data,
            tags = ["manual"],
        )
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

def _composed_workflow_test_part(name, case, run, daemon_test_env, daemon_test_data, **kwargs):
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
        **kwargs
    )

def daemon_test_parts(daemon_test_env):
    """Declares the parts, after daemon_test, whose env daemon_test_env is."""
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
        name = "task_import_results_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_TASK_IMPORT_RESULTS),
            "-test.v",
        ],
        deadline = 60,
        images = [],
        services = [],
        shared = True,
        tags = ["x86_64"],
        tools = [],
    )

    go_test_part(
        name = "task_import_failed_history_test",
        size = "small",
        timeout = "short",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_TASK_IMPORT_FAILED_HISTORY),
            "-test.v",
        ],
        deadline = 60,
        images = [],
        services = ["postgres"],
        shared = True,
        tags = ["x86_64"],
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

    go_test_part(
        name = "daemon_blocked_scratch_dispatch_test",
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_BLOCKED_SCRATCH_DISPATCH),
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
