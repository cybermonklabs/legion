"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//bazel/go:defs.bzl", "anchored", "go_tagged_inner", "go_test_part")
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
    "TestAProjectMovesToAnotherClusterAndBack",
]

_CAUSAL_STATUS_REQUESTS = [
    ("architect", "TestEveryOrderOfTwoStatusRequestsFromArchitectKeepsItsInitiatingRequest"),
    ("controller", "TestEveryOrderOfTwoStatusRequestsFromControllerKeepsItsInitiatingRequest"),
    ("person", "TestEveryOrderOfTwoStatusRequestsFromPersonKeepsItsInitiatingRequest"),
]

PART_TESTS = _PLUGIN_PACK + _KEPT_PROPERTY + _NATS_GRANT_SERVERS + _PROJECT_MOVE + [test for _, test in _CAUSAL_STATUS_REQUESTS]

def daemon_test_parts(daemon_test_env):
    """Declares the parts, after daemon_test, whose env daemon_test_env is."""
    for role, test in _CAUSAL_STATUS_REQUESTS:
        go_test_part(
            name = "daemon_causal_status_requests_" + role + "_test",
            of = "daemon_test",
            args = ["-test.run", anchored([test])],
            shared = True,
            tools = ["jj", "tmux"],
        )

    go_test_part(
        name = "daemon_kept_property_test",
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
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            anchored(_PLUGIN_PACK),
        ],
        data = native.glob(["testdata/**"]) + plugin_sources,
        deadline = 120,
        env = {},
        env_inherit = [],
        services = [],
        tags = ["x86_64"],
        tools = [
            "bun",
            "bun_checkout",
            "jj",
            "jq",
            "omp",
            "source_tree",
        ],
    )

    go_tagged_inner(
        name = "daemon_step_models_chain_test_inner",
        of = "daemon_plugin_pack_test",
        tag = "e2e",
    )

    bun_output(
        name = "daemon_step_models_chain_plugins",
        srcs = plugin_sources + [
            "//:bazel_pins",
            "//packages/claude-envoy:tree",
        ],
        command = [
            "bash",
            "-ec",
            """
for package in pi-envoy pi-legion; do
    tarball=$(bash scripts/e2e/lib/pack-plugin.sh "$package" "$1/$package")
    mv "$tarball" "$1/$package.tgz"
    rmdir "$1/$package"
done
bun packages/claude-envoy/scripts/build.ts --out "$1/claude-envoy"
""",
            "build-chain-plugins",
        ],
        tools = ["//bazel/tools:jq"],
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
        data = [
            ":daemon_step_models_chain_test_inner",
            ":daemon_step_models_chain_plugins",
            "//:go_work",
            "//packages/daemon/cmd/legion",
            "//packages/envoy/cmd/dispatch:dispatch_test_plain",
            "//packages/pi-legion:tree",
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
            "LEGION_TEST_CHAIN_PLUGINS": "$(rlocationpath :daemon_step_models_chain_plugins)",
        },
        services = [
            "nats_jetstream",
            "postgres",
        ],
        tags = ["x86_64"],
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
