"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap", "go_test_part")
load("//bazel/tools:defs.bzl", "with_tools_test")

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
    ("daemon_project_move_test", "TestAProjectMovesToAnotherClusterAndBack"),
    ("daemon_project_move_recovery_test", "TestAProjectReleaseRecoversASuspendedWorkerAndRestartsInPlace"),
    ("daemon_project_move_interruption_test", "TestAProjectRestartDistinguishesAnInterruptedReleaseFromHandDeletion"),
]

_CAUSAL_REQUESTS = [
    ("architect", "TestEveryOrderOfTwoStatusRequestsFromArchitectKeepsItsInitiatingRequest"),
    ("controller", "TestEveryOrderOfTwoStatusRequestsFromControllerKeepsItsInitiatingRequest"),
    ("person", "TestEveryOrderOfTwoStatusRequestsFromPersonKeepsItsInitiatingRequest"),
    ("person_person", "TestEveryOrderOfTwoStatusRequestsFromPersonToPersonKeepsItsInitiatingRequest"),
]

PART_TESTS = _PLUGIN_PACK + _KEPT_PROPERTY + _NATS_GRANT_SERVERS + [test for _, test in _PROJECT_MOVE + _CAUSAL_REQUESTS]

def daemon_test_parts(daemon_test_env):
    """Declares the parts, after daemon_test, whose env daemon_test_env is."""
    for role, test in _CAUSAL_REQUESTS:
        go_test_part(
            name = "daemon_causal_status_requests_" + role + "_test",
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = ["-test.run", anchored([test])],
            deadline = 60,
            shared = True,
            tools = ["jj", "tmux"],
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

    for name, test in _PROJECT_MOVE:
        go_test_part(
            name = name,
            size = "small",
            timeout = "short",
            of = "daemon_test",
            args = ["-test.run", anchored([test])],
            deadline = 60,
            shared = True,
            tags = [
                "cpu:8",
                "resources:memory:2048",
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
        "//packages/pi-envoy:pack_inputs",
        "//packages/pi-legion:pack_inputs",
        "//scripts/e2e/lib:pack-plugin.sh",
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
        data = native.glob(["testdata/**"]) + plugin_sources + [":daemon_step_models_chain_plugins"],
        deadline = 120,
        env = {"LEGION_TEST_PACKED_PLUGINS": "$(rlocationpath :daemon_step_models_chain_plugins)"},
        env_inherit = [],
        package_test_files = False,
        services = [],
        tags = [
            "cpu:10",
            "resources:memory:3072",
            "x86_64",
        ],
        tools = [
            "bun",
            "bun_checkout",
            "jj",
            "jq",
            "omp",
            "source_tree",
        ],
    )

    bun_output(
        name = "daemon_step_models_chain_plugins",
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
            "build-chain-plugins",
        ],
        tools = ["//bazel/tools:jq"],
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
        data = caps.data + native.glob(["testdata/**"]) + [
            ":rig_binary",
            ":daemon_step_models_chain_plugins",
            "//:go_work",
            "//packages/claude-envoy:built",
            "//packages/daemon/cmd/legion",
            "//packages/daemon/cmd/legiond",
            "//packages/envoy/cmd/dispatch:dispatch_test_plain",
            "//packages/pi-legion:agents/deep-worker.md",
            "//scripts:e2e/step-models-check.sh",
            "//scripts/e2e/lib:dispatch-read.sh",
            "//scripts/e2e/lib:step-models-check.ts",
        ],
        deadline = 120,
        env = {
            "GO_TEST_RUN_FROM_BAZEL": "1",
            "LEGION_TEST_BUILD_BAZEL": "1",
            "LEGION_TEST_CHAIN_CLAUDE_PLUGIN": "$(rlocationpath //packages/claude-envoy:built)/plugin",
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
