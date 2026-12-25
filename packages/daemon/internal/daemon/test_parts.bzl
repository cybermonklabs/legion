"""The parts of //packages/daemon/internal/daemon:daemon_test that run their tests apart."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap", "go_tagged_inner", "go_test_part")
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

PART_TESTS = _PLUGIN_PACK + _KEPT_PROPERTY + _NATS_GRANT_SERVERS + _PROJECT_MOVE

def daemon_test_parts(daemon_test_env):
    """Declares the parts, after daemon_test, whose env daemon_test_env is."""
    approval_news = "^TestAnApprovedVersionReachesItsHolderLive$$/"
    approval_services = ["nats_jetstream", "postgres"]
    approval_tools = ["git", "jj", "tmux"]
    go_test_part(
        name = "approved_version_news_active_work_test",
        of = "daemon_test",
        args = ["-test.run", approval_news + "^active_work$$", "-test.v"],
        deadline = 60,
        gotags = ["e2e"],
        race = "off",
        services = approval_services,
        shared_inner = True,
        size = "small",
        tags = ["x86_64"],
        timeout = "short",
        tools = approval_tools,
    )
    approval_parts = ["active_work", "verification", "merge", "disabled"]
    for part in approval_parts[1:]:
        go_test_part(
            name = "approved_version_news_" + part + "_test",
            of = "approved_version_news_active_work_test",
            args = ["-test.run", approval_news + "^" + part + "$$", "-test.v"],
            deadline = 60,
            services = approval_services,
            shared = True,
            size = "small",
            timeout = "short",
            tools = approval_tools,
        )
    native.test_suite(
        name = "approved_version_news_part_one_test",
        tests = [":approved_version_news_" + part + "_test" for part in approval_parts],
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
            "//packages/envoy/cmd/listener:listener_test_plain",
            "//packages/envoy/internal/testnats/cmd/fixturebuckets:fixturebuckets_test_plain",
            "//packages/envoy/internal/testnats/cmd/natsd:natsd_test_plain",
        ],
        deadline = 120,
        env = {
            "GO_TEST_RUN_FROM_BAZEL": "1",
            "LEGION_TEST_BUILD_BAZEL": "1",
            "LEGION_TEST_BUILD_DISPATCH": "$(rlocationpath //packages/envoy/cmd/dispatch:dispatch_test_plain)",
            "LEGION_TEST_BUILD_FIXTUREBUCKETS": daemon_test_env["LEGION_TEST_BUILD_FIXTUREBUCKETS"],
            "LEGION_TEST_BUILD_LEGION": "$(rlocationpath //packages/daemon/cmd/legion)",
            "LEGION_TEST_BUILD_LEGIOND": "$(rlocationpath //packages/daemon/cmd/legiond)",
            "LEGION_TEST_BUILD_LISTENER": daemon_test_env["LEGION_TEST_BUILD_LISTENER"],
            "LEGION_TEST_BUILD_NATSD": daemon_test_env["LEGION_TEST_BUILD_NATSD"],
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
