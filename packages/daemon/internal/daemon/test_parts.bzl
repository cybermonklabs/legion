"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap", "go_test_part")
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

# Each test of these lists starts a whole daemon rig of its own under the race detector, which
# holds up to about 9.6 GiB, so each test runs in a part of its own.
_SESSION_PARK_WRITERS = [
    "TestAFirstAssignmentHeldAcrossASessionsParkAssignsNothing",
    "TestAQueuedStartHeldAcrossASessionsParkStartsNothing",
    "TestAResumeAfterASessionsParkServesTheHeldAssignmentOnce",
    "TestARetryHeldAcrossASessionsParkStartsNothing",
    "TestASessionsParkStopsAConnectedTeamsWritesWithinTenSeconds",
    "TestASessionsParkStopsADisconnectedTeamsWritesAtTheFirstCheck",
    "TestAWaitWakeHeldAcrossASessionsParkStartsNothing",
    "TestParkWriterProcess",
]

_SESSION_PARK_PROTECTED_REFUSALS = [
    "TestAProtectedProjectKeepsAWithheldControllerParksAuthorityAtCommitment",
    "TestAProtectedProjectRefusesAWorkersRemovalOfTheLegionLabel",
    "TestAProtectedProjectRefusesAnArchitectsParkOfAChildItDoesNotManage",
    "TestAProtectedProjectRefusesAnOrdinarySessionsPark",
    "TestAProtectedProjectRefusesTheManagingArchitectsDeferralOfItsChild",
    "TestAProtectedProjectsParentCannotUndoAPersonsStop",
    "TestAProtectedProjectsParentCannotUndoTheControllersStop",
]

_SESSION_PARK_PROTECTED_RESUMES = [
    "TestACompatibilityProjectEndsAVerificationOnAnOrdinarySessionsPark",
    "TestAProtectedProjectKeepsAVerifyingChildStoppedOnTheCurrentControllersPark",
    "TestAProtectedProjectsManagingParentParksItsActiveChild",
    "TestAProtectedProjectsManagingParentResumesTheChildItParked",
    "TestAProtectedProjectsResumedRootLeavesItsChildStoppedUntilItsOwnTodo",
    "TestAProtectedProjectsStoppedRootDoesNotResumeOnTheControllersTodo",
]

_SESSION_PARK_ADMITTED_TREES = [
    "TestACompatibilityModeSessionParkOfAnAdmittedRootEndsItsOpenChildsWorkerProcessAndReplaysOnce",
    "TestAParkReplayedAfterALawfulResumeStopsNothing",
    "TestAPersonsParkOfAnAdmittedRootEndsItsOpenChildsWorkerProcess",
    "TestASessionsCommittedParkOfAnAdmittedRootEndsItsOpenChildsWorkerProcess",
    "TestASessionsParkWhoseChildNoticeArrivesFirstEndsTheChildOnce",
    "TestATaskAddedAfterItsIssuePodWasBuiltStartsAfterThePodsUpdateRound",
]

_SESSION_PARK_KEPT_STOPS = [
    "TestAMoveBetweenParkedStatesKeepsTheStop",
    "TestAPersonsRetitleOfAParkedRootKeepsItsStop",
    "TestASessionsParkIsRefusedWhereTheProjectHasProvenSessions",
    "TestASessionsRetitleOfAParkedRootKeepsItsStop",
    "TestASessionsTitleEditOfAnAdmittedRootStopsNothing",
    "TestAWithheldParkIsRecoveredFromDispatchHistoryAcrossARestart",
]

_SESSION_PARK = _SESSION_PARK_WRITERS + _SESSION_PARK_PROTECTED_REFUSALS + _SESSION_PARK_PROTECTED_RESUMES + _SESSION_PARK_ADMITTED_TREES + _SESSION_PARK_KEPT_STOPS

def _session_park_part(test):
    words = ""
    for c in test[len("Test"):].elems():
        if c.isupper():
            words += ("_" if words else "") + c.lower()
        else:
            words += c
    return "daemon_session_park_%s_test" % words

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

_RETRO_WAIT = [
    "TestAParallelRetrosWaitStandsBesideTheMergeAndItsDeadlineReachesItsOpenRun",
]

_TASK_AGENTS = [
    "TestALostKeyedSessionStartsTheNextTaskFreshAndTellsTheArchitectOnce",
    "TestDefaultTestAndReviewRunTogetherOnTwoAgentsAtOneRevision",
    "TestTwoChecksOfOneKeyTakeTurnsOnItsOneSessionAtOneRevision",
]

_ADMISSION_GRANT = [
    "TestAGrantWhoseAnswerWasLostHoldsTheLastSlotAcrossARestart",
    "TestProductionOutsideTaskUsesExecutingAdmission",
]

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
    + _HELD_SHUTDOWN
    + _TREE_STOP
    + _SESSION_PARK_STOP
    + _REAL_TASK_PROCESS
    + _ACCEPTANCE_BRIEF
    + _RETRO_WAIT
    + _TASK_AGENTS
    + _ADMISSION_GRANT
    + _SESSION_PARK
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

    for test in _SESSION_PARK:
        go_test_part(
            name = _session_park_part(test),
            size = "small",
            timeout = "short",
            of = "daemon_test",
            # A testwait wait here gives up 9 s before the binary's 53 s -test.timeout, not a quarter of
            # it (13.25 s): twice the longest cleanup measured after such a give-up, 4.48 s in build Job
            # run 20270101T022538Z-9b46de45019e-f294, where two admitted-tree tests gave up in cleanup
            # at 39.75 s. A body and its cleanup get 44 s (docs/testing/bazel-test-deadlines.md).
            args = [
                "-test.parallel",
                "1",
                "-test.run",
                anchored([test]),
                "-testwait.margin=9s",
            ],
            deadline = 60,
            shared = True,
            tags = [
                "cpu:10",
                "resources:memory:9600",
                "x86_64",
            ],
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
        tags = ["go-case-cap", "x86_64"],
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
