"""The release checks: the release scripts' harnesses, the cross-built release binaries, their
third-party notices and the version paths of the legion release.

Each is a target of //.github/scripts: its BUILD.bazel calls release_targets()."""

load("@rules_go//go:def.bzl", "go_binary", "go_cross_binary")
load("//bazel/go:defs.bzl", "go_test")
load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

_RELEASE_PUSH = [
    "check-private-names.sh",
    "release-build-legion.sh",
    "release-push.sh",
    "//:.github/changelog-packages",
    "//:.github/go-release-targets.json",
    "//:.github/private-names.toml",
    "//:.github/workflows/private-names.yaml",
]

_LEGION_RELEASE_TARGETS = [
    "linux/amd64",
    "linux/arm64",
    "darwin/amd64",
    "darwin/arm64",
]

_AGENT_SECRETS_CLIENT_TARGETS = [
    "darwin/amd64",
    "darwin/arm64",
]

_ENVOY_INFRA_TARGETS = [
    "linux/amd64",
    "linux/arm64",
    "darwin/amd64",
    "darwin/arm64",
]

_LEGION_RELEASE_X_DEFS = {
    "main.revision": "0000000000000000000000000000000000000000",
    "main.release": "v0.0.0",
    "main.piLegionVersion": "0.0.0",
    "main.piEnvoyVersion": "0.0.0",
    "github.com/sjawhar/legion/daemon/internal/api.contractOrder": "v1:",
}

_LEGIOND_RELEASE_X_DEFS = {
    "github.com/sjawhar/legion/daemon/internal/app.revision": "0000000000000000000000000000000000000000",
    "github.com/sjawhar/legion/daemon/internal/app.release": "v0.0.0",
    "github.com/sjawhar/legion/daemon/internal/app.piLegionVersion": "0.0.0",
    "github.com/sjawhar/legion/daemon/internal/app.piEnvoyVersion": "0.0.0",
    "github.com/sjawhar/legion/daemon/internal/api.contractOrder": "v1:",
}

_RELEASE_BINARIES = [
    (command, ":%s_release" % command, target)
    for command in [
        "legion",
        "legiond",
    ]
    for target in _LEGION_RELEASE_TARGETS
] + [
    ("cipher", "//packages/envoy/cmd/cipher", target)
    for target in _AGENT_SECRETS_CLIENT_TARGETS
] + [
    (command, "//packages/envoy/infra/cmd/" + command, target)
    for command in [
        "envoy-infra",
        "pulumi-resource-envoy-infra",
    ]
    for target in _ENVOY_INFRA_TARGETS
]

def release_targets():
    """Declares the targets."""

    tool_harness_test(
        name = "release_push_test",
        timeout = "long",
        src = "release-push.test.sh",
        data = [
            "ci-tools.sh",
            "gh-read.sh",
            "go-release-notices.sh",
            "release-build-legion.sh",
            "release-bump.sh",
            "release-push.sh",
            "test-lib.sh",
            "workflow_conditions.py",
            "//:.github/ci-tools.yaml",
            "//:.github/private-names.toml",
            "//:.github/workflows/release.yaml",
            "//:.github/workflows/release-envoy-listener.yaml",
            "//packages/pi-legion:.changie.yaml",
        ],
        tools = [
            "changie",
            "pyyaml",
            "tar",
        ],
    )

    harness_test(
        name = "release_push_host_keys_test",
        src = "release-push-host-keys.test.sh",
        data = [
            "release-push.sh",
            "test-lib.sh",
            "//:.github/private-names.toml",
        ],
        tags = ["requires-network"],
    )

    harness_test(
        name = "release_bump_test",
        src = "release-bump.test.sh",
        data = [
            "release-bump.sh",
            "test-lib.sh",
        ],
    )

    tool_harness_test(
        name = "release_nats_hub_archive_test",
        size = "small",
        src = "release_nats_hub_archive_test.py",
        data = ["//:.github/workflows/release-envoy-infra.yaml"],
        tools = ["jq", "pyyaml", "tar"],
    )

    go_test(
        name = "release_concurrency_test",
        srcs = [
            "release_concurrency_expressions_test.go",
            "release_concurrency_receipts_test.go",
            "release_concurrency_test.go",
            "release_concurrency_workflows_test.go",
        ],
        data = [
            "release-bump.sh",
            "release-push.sh",
            "//:.github/workflows/aws-provider.yaml",
            "//:.github/workflows/release-aws-provider.yaml",
            "//:.github/workflows/ci.yaml",
            "//:.github/workflows/image-candidate.yaml",
            "//:.github/workflows/release-envoy-infra.yaml",
            "//:.github/workflows/release-envoy-listener.yaml",
            "//:.github/workflows/release-tree-tested.yaml",
            "//:.github/workflows/release.yaml",
            "//:.github/workflows/worker-image.yaml",
        ],
        deps = ["@in_gopkg_yaml_v3//:yaml_v3"],
        importpath = "github.com/sjawhar/legion/releaseconcurrency",
        case_caps = "//bazel/casecap/fragments:.github/scripts/release_concurrency_test.tsv",
    )

    tool_harness_test(
        name = "check_changelog_fragments_test",
        src = "check-changelog-fragments.test.sh",
        data = [
            "check-changelog-fragments.py",
            "edited-migrations-base.sh",
            "test-lib.sh",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "check_release_credentials_test",
        src = "check-release-credentials.test.sh",
        data = [
            "check-release-credentials.sh",
            "shell_commands.py",
            "test-lib.sh",
            "workflow_conditions.py",
        ],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "check_legion_release_paths_test",
        src = "check-legion-release-paths.test.sh",
        data = [
            "check-legion-release-paths.sh",
            "gh-read.sh",
            "release-build-legion.sh",
            "release-bump.sh",
            "release-push.sh",
            "test-lib.sh",
        ],
        tags = ["no-sandbox"],
        tools = ["pyyaml"],
    )

    harness_test(
        name = "release_build_legion_test",
        src = "release-build-legion.test.sh",
        data = [
            "release-build-legion.sh",
            "release-push.sh",
            "release-smoke-legion.sh",
            "test-lib.sh",
            "//:.github/go-release-targets.json",
        ],
        tags = ["no-sandbox"],
    )

    harness_test(
        name = "release_push_fold_check",
        src = "release-push.sh",
        args = [
            "fold-check",
            "@.github/changelog-packages",
        ],
        checkout = True,
        data = [
            "ci-tools.sh",
            "//:.github/changelog-packages",
            "//:.github/ci-tools.yaml",
            "//.github/actions/install-changie:all_files",
            "//packages/claude-envoy:changelog",
            "//packages/contracts:changelog",
            "//packages/daemon:changelog",
            "//packages/envoy:changelog",
            "//packages/envoy-client:changelog",
            "//packages/pi-envoy:changelog",
            "//packages/pi-legion:changelog",
        ],
        tags = ["no-sandbox"],
    )

    go_srcs(
        name = "go_release_notices_go_srcs",
        deps = [
            "//packages/daemon/cmd/legion",
            "//packages/daemon/cmd/legiond",
            "//packages/envoy/cmd/cipher",
            "//packages/envoy/cmd/cipher-helper",
            "//packages/envoy/cmd/listener",
            "//packages/envoy/infra/cmd/envoy-infra",
            "//packages/envoy/infra/cmd/pulumi-resource-envoy-infra",
        ],
    )

    go_binary(
        name = "legion_release",
        embed = ["//packages/daemon/cmd/legion:legion_lib"],
        tags = ["manual"],
        x_defs = _LEGION_RELEASE_X_DEFS,
    )

    go_binary(
        name = "legiond_release",
        embed = ["//packages/daemon/cmd/legiond:legiond_lib"],
        tags = ["manual"],
        x_defs = _LEGIOND_RELEASE_X_DEFS,
    )

    for command, binary, target in _RELEASE_BINARIES:
        go_cross_binary(
            name = "release_%s_%s" % (command, target.replace("/", "_")),
            platform = "@rules_go//go/toolchain:" + target.replace("/", "_"),
            tags = ["manual"],
            target = binary,
        )

    for command, binary, target in _RELEASE_BINARIES:
        native.genrule(
            name = "release_%s_%s_sha256" % (command, target.replace("/", "_")),
            srcs = [":release_%s_%s" % (command, target.replace("/", "_"))],
            outs = ["release-binaries/%s_%s" % (command, target.replace("/", "_"))],
            cmd = "sha256sum < $< | cut -d ' ' -f 1 > $@",
            tags = ["manual"],
        )

    harness_test(
        name = "go_release_notices",
        timeout = "long",
        src = "go-release-notices.sh",
        args = ["$${TEST_TMPDIR}/notices"] + [
            "$${TEST_SRCDIR}/$(rlocationpath :release-binaries/%s_%s)" % (command, target.replace("/", "_"))
            for command, binary, target in _RELEASE_BINARIES
        ],
        checkout = True,
        data = _RELEASE_PUSH + [
            ":go_release_notices_go_srcs",
            "//:.github/agent-secrets-client-targets.json",
            "//:.github/envoy-infra-targets.json",
            "//:go_work",
            "//packages/envoy/infra/internal/natschart:all_files",
            "//scripts:go-third-party-notices.sh",
            "//tools:pinned_go_licenses",
        ] + [
            ":release-binaries/%s_%s" % (command, target.replace("/", "_"))
            for command, binary, target in _RELEASE_BINARIES
        ],
        env = {
            "LEGIOND_RELEASE_LDFLAGS": " ".join(["-X %s=%s" % item for item in _LEGIOND_RELEASE_X_DEFS.items()]),
            "LEGION_RELEASE_LDFLAGS": " ".join(["-X %s=%s" % item for item in _LEGION_RELEASE_X_DEFS.items()]),
        },
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )

    tool_harness_test(
        name = "check_legion_release_paths",
        timeout = "long",
        src = "check-legion-release-paths.sh",
        checkout = True,
        data = _RELEASE_PUSH + [
            "//:.github/workflows/release.yaml",
            "//:go_work",
            "//packages/daemon:legion_go_srcs",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
        tools = ["pyyaml"],
    )
