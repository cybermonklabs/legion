"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap", "go_test_part")
load("//bazel/tools:defs.bzl", "with_tools_test")
load("//scripts/e2e/lib:plugin_pack.bzl", "PLUGIN_SOURCES", "plugin_pack")
load(":merged_directories.bzl", _merged_directories = "merged_directories_rule")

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
    "TestScriptedStandinIdentifiesOnlyIssuedSystemContexts",
    "TestScriptedStandinRetainsEachIssuedSubagentContext",
    "TestStepModelsLive",
    "TestStepModelsStandinIdentifiesOnlyItsSystemContext",
    "TestStepModelsStandinKeepsClaudePromptIdentity",
    "TestStepModelsStandinKeepsSideAndPhaseGates",
    "TestStepModelsStandinProgressesFromMainThroughChildAndBack",
    "TestTheProofsOmpHomeWaitsForABrowserChildWithoutHome",
]

_PROJECT_MOVE = [
    "TestAProjectMovesToAnotherClusterAndBack",
]

_WORKER_STREAM_TLS = [
    "TestTheDaemonServesTheWorkerStreamOnItsTLSAPIPort",
]

_STATE_EVENT_WIRE = [
    "TestAnAdmissionStateEventNamesNoIssue",
]

ANSWER_PROOF = {
    "daemon_answer_proof_files_test": "TestAnswerProofFiles",
    "daemon_answer_proof_postgres_test": "TestAnswerProofPostgres",
    "daemon_answer_proof_broker_test": "TestAnswerProofBroker",
}

PART_TESTS = _PLUGIN_PACK + _KEPT_PROPERTY + _NATS_GRANT_SERVERS + _PROJECT_MOVE + _WORKER_STREAM_TLS + _STATE_EVENT_WIRE + ANSWER_PROOF.values()

def daemon_test_parts(daemon_test_env):
    """Declares the parts, after daemon_test, whose env daemon_test_env is."""
    for name, test in ANSWER_PROOF.items():
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = ["-test.run", anchored([test]), "-test.v"],
            data = [
                ":rig_executable",
                "//packages/daemon/cmd/legion",
                "//packages/daemon/internal/answer:answer_proof_engine_binary",
                "//packages/daemon/internal/answerloop:answer_proof_binary",
                "//packages/daemon/internal/githubtest/cmd/ghshim",
                "//packages/dispatch-client:dispatch_js",
            ] + ([
                "//packages/envoy/cmd/dispatch:dispatch_test_plain",
                "//packages/envoy/cmd/listener:listener_test_plain",
                "//packages/envoy/internal/testnats/cmd/fixturebuckets:fixturebuckets_test_plain",
                "//packages/envoy/internal/testnats/cmd/natsd:natsd_test_plain",
            ] if test != "TestAnswerProofBroker" else []),
            deadline = 60,
            env = daemon_test_env | {
                "LEGION_E2E_ANSWER_PROOF_BINARY": "$(rlocationpath //packages/daemon/internal/answerloop:answer_proof_binary)",
                "LEGION_E2E_BROKER_CLI": "$(rlocationpath //packages/dispatch-client:dispatch_js)/dispatch.js",
                "LEGION_TEST_ANSWER_CLI": "$(rlocationpath //packages/daemon/cmd/legion)",
                "LEGION_TEST_ANSWER_DAEMON": "$(rlocationpath :rig_executable)",
                "LEGION_TEST_ANSWER_ENGINE": "$(rlocationpath //packages/daemon/internal/answer:answer_proof_engine_binary)",
                "LEGION_TEST_DISPATCH_JS": "$(rlocationpath //packages/dispatch-client:dispatch_js)/dispatch.js",
                "LEGION_TEST_GHSHIM": "$(rlocationpath //packages/daemon/internal/githubtest/cmd/ghshim)",
            },
            services = ["nats_jetstream", "postgres_bun"],
            shared = True,
            # These targets run the native answer engine. Use answer_test's
            # scheduling costs when they share a worker with other proofs.
            tags = [
                "cpu:4",
                "resources:memory:2100",
                "x86_64",
            ],
            tools = ["bun", "gh", "jj", "omp", "tmux"],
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
