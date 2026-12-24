"""The lint checks over the tree, the private-name check and the checks that compare a change with
its base, each with its harnesses.

Each is a target of //.github/scripts: its BUILD.bazel calls tree_checks_targets()."""

load("//bazel:shellcheck.bzl", "shellcheck_results")
load("//bazel:tree_files.bzl", "tree_files")
load("//bazel/bun:defs.bzl", "bun_script_test")
load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

_TREE_CHECKS = {
}

_FILE_CHECKS = {
    "check_playwright_version": ("check-playwright-version.sh", [
        "ci_images.py",
        "//:.github/ci-images.yaml",
        "//:.github/docker/browser.Dockerfile",
        "//:bun.lock",
    ]),
    "check_zod_version": ("check-zod-version.sh", ["//:bun_install_inputs"]),
    "check_gh_version": ("check-gh-version.sh", [
        "//packages/daemon:docker/worker.Dockerfile",
        "//packages/daemon/cmd/legion:testdata/gh-help/VERSION",
    ]),
    "check_gitleaks_version": ("check-gitleaks-version.sh", [
        "release-push.sh",
        "//packages/daemon:go.mod",
    ]),
    "check_fireevent_reasons": ("check-fireevent-reasons.sh", ["//packages/dispatch:reads_github_scripts"]),
    "check_readers_place": ("check-readers-place.sh", [
        "//packages/dispatch:reads_github_scripts",
        "//packages/proof-editor:reads_github_scripts",
    ]),
    "check_release_credentials": ("check-release-credentials.sh", [
        "check-private-names.sh",
        "release-push.sh",
        "shell_commands.py",
        "workflow_conditions.py",
        "//:github_workflows",
        "//.github/actions/install-changie:all_files",
        "//.github/actions/install-pulumi:all_files",
        "//.github/actions/private-names-packed-plugin:all_files",
        "//.github/actions/private-names-release-notes:all_files",
        "//.github/actions/setup-bun:all_files",
    ]),
}

_WALK_CHECKS = {
    "check_bun_version": {
        "data": ["ci_images.py"],
        "files": {
            "directories": [
                ".config/mise",
                ".github/workflows",
                ".mise",
            ],
            "name_prefixes": ["Dockerfile."],
            "name_suffixes": [".Dockerfile"],
            "names": [
                ".mise.local.toml",
                ".mise.toml",
                ".tool-versions",
                "Dockerfile",
                "action.yaml",
                "action.yml",
                "mise.local.toml",
                "mise.toml",
            ],
            "paths": [
                ".bun-version",
                ".github/ci-images.yaml",
                "MODULE.bazel",
            ],
        },
        "src": "check-bun-version.sh",
    },
    "check_bun_workspace_manifests": {
        "data": [],
        "files": {
            "name_prefixes": ["Dockerfile."],
            "name_suffixes": [".Dockerfile"],
            "names": [
                "Dockerfile",
                "package.json",
            ],
        },
        "src": "check-bun-workspace-manifests.sh",
    },
    "check_ci_tools": {
        "data": [],
        "files": {
            "directories": [".github"],
            "name_prefixes": ["Dockerfile."],
            "name_suffixes": [".Dockerfile"],
            "names": ["Dockerfile"],
            "paths": [
                ".bazelversion",
                ".bun-version",
                "packages/daemon/docker/worker.Dockerfile",
                "packages/envoy/infra/internal/pulumitest/pulumitest.go",
                "packages/envoy/loadtest/cluster/render-nats.sh",
            ],
        },
        "src": "check-ci-tools.sh",
    },
    "check_action_pins": {
        "data": [],
        "files": {
            "directories": [".github/workflows"],
            "names": [
                "action.yaml",
                "action.yml",
            ],
        },
        "src": "check-action-pins.sh",
    },
    "check_go_build_tags": {
        "data": [],
        "files": {
            "name_suffixes": [".go"],
            "names": [
                "BUILD",
                "BUILD.bazel",
            ],
        },
        "src": "check-go-build-tags.sh",
    },
}

_CHECKOUT_CHECKS = {
    "check_plugin_names": ["check-plugin-names.sh"],
    "check_kept_for_one_release": ["check-kept-for-one-release.sh"],
    "release_push_fold_orphans": [
        "release-push.sh",
        "fold-orphans",
        "@.github/changelog-packages",
    ],
    "quality_class_census": ["quality-class-census.sh"],
}

def tree_checks_targets():
    """Declares the targets."""
    harness_test(
        name = "check_private_names_test",
        src = "check-private-names.test.sh",
        data = [
            "check-pr-text.sh",
            "check-private-names.sh",
            "check-private-names-test-lib.sh",
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "find-pr-payload.sh",
            "gh-read.sh",
            "merge-group-entries.sh",
            "pr-title-check.sh",
            "test-lib.sh",
        ],
    )

    bun_script_test(
        name = "check_private_names_terms_test",
        command = [
            "bash",
            ".github/scripts/check-private-names-terms.test.sh",
        ],
        data = [
            "check-pr-text.sh",
            "check-private-names.sh",
            "check-private-names-terms.test.sh",
            "check-private-names-test-lib.sh",
            "gh-read.sh",
            "private-names-text-rules.sh",
            "test-lib.sh",
        ],
        directory = "",
    )

    harness_test(
        name = "check_private_names_port_test",
        src = "check-private-names-port.test.sh",
        data = [
            "check-private-names.sh",
            "test-lib.sh",
            "//:.github/private-names.toml",
            "//packages/daemon/cmd/legion",
        ],
        env = {"PRIVATE_NAMES_PORT_LEGION": "$(rootpath //packages/daemon/cmd/legion)"},
    )

    harness_test(
        name = "check_plugin_names_test",
        src = "check-plugin-names.test.sh",
        data = [
            "check-plugin-names.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "check_kept_for_one_release_test",
        src = "check-kept-for-one-release.test.sh",
        data = [
            "check-kept-for-one-release.sh",
            "test-lib.sh",
        ],
    )

    tool_harness_test(
        name = "envoy_test_tags_test",
        src = "envoy-test-tags.test.sh",
        data = [
            "envoy-test-tags-exceptions.txt",
            "envoy_test_tags.py",
            "source_tokens.py",
            "test-lib.sh",
            "workflow_paths.py",
        ],
        tools = ["pyyaml"],
    )

    harness_test(
        name = "check_fireevent_reasons_test",
        src = "check-fireevent-reasons.test.sh",
        data = [
            "check-fireevent-reasons.sh",
            "test-lib.sh",
            "//packages/dispatch:reads_github_scripts",
        ],
    )

    harness_test(
        name = "check_readers_place_test",
        src = "check-readers-place.test.sh",
        data = [
            "check-readers-place.sh",
            "test-lib.sh",
            "//packages/dispatch:reads_github_scripts",
            "//packages/proof-editor:reads_github_scripts",
        ],
    )

    harness_test(
        name = "check_go_build_tags_test",
        src = "check-go-build-tags.test.sh",
        data = [
            "check-go-build-tags.sh",
            "test-lib.sh",
        ],
    )

    bun_script_test(
        name = "check_biome_tree_test",
        command = [
            "bash",
            ".github/scripts/check-biome-tree.test.sh",
        ],
        data = [
            "check-biome-tree.sh",
            "check-biome-tree.test.sh",
            "test-lib.sh",
        ],
        directory = "",
    )

    harness_test(
        name = "check_daemon_api_contract_test",
        src = "check-daemon-api-contract.test.sh",
        data = [
            "check-daemon-api-contract.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "shellcheck_tree_test",
        src = "shellcheck-tree.test.sh",
        data = [
            "shellcheck-tree.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "private_names_sweep_test",
        src = "private-names-sweep.test.sh",
        data = [
            "private-names-sweep.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "repo_paths_test",
        src = "repo-paths.test.sh",
        data = [
            "repo-paths.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "squawk_migrations_test",
        src = "squawk-migrations.test.sh",
        data = [
            "squawk-migrations.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "dispatch_modules_mode_test",
        src = "dispatch-modules-mode.test.sh",
        data = [
            "dispatch-modules-mode.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
            "with-legion-base.sh",
        ],
    )


    for name, command in _TREE_CHECKS.items():
        tool_harness_test(
            name = name,
            src = command[0],
            args = command[1:],
            data = ["//:tree"],
            tools = ["pyyaml"],
        )

    for name, (src, data) in _FILE_CHECKS.items():
        tool_harness_test(
            name = name,
            src = src,
            data = data,
            tools = ["pyyaml"],
        )

    for name, check in _WALK_CHECKS.items():
        tree_files(
            name = name + "_files",
            srcs = ["//:tree"],
            **check["files"]
        )
        tool_harness_test(
            name = name,
            src = check["src"],
            data = check["data"] + [":%s_files" % name],
            tools = ["pyyaml"],
        )

    for name, command in _CHECKOUT_CHECKS.items():
        harness_test(
            name = name,
            src = command[0],
            args = command[1:],
            checkout = True,
            data = ["//:tree"],
            tags = ["no-sandbox"],
        )

    tool_harness_test(
        name = "check_ci_images_tree",
        src = "check-ci-images.sh",
        args = ["tree"],
        checkout = True,
        data = ["//:tree"],
        tags = ["no-sandbox"],
        tools = ["pyyaml"],
    )

    tool_harness_test(
        name = "envoy_test_tags",
        src = "envoy_test_tags.py",
        checkout = True,
        data = ["//:tree"],
        tags = ["no-sandbox"],
        tools = ["pyyaml"],
    )

    harness_test(
        name = "check_azure_cli_lock",
        timeout = "short",
        src = "check-azure-cli-lock.sh",
        data = [
            "//packages/daemon:docker/azure-cli/requirements.in",
            "//packages/daemon:docker/azure-cli/requirements.txt",
        ],
    )

    harness_test(
        name = "check_private_names",
        src = "check-private-names.sh",
        checkout = True,
        data = ["//:tree"],
        env = {"PRIVATE_NAME_PUBLIC_ONLY": "yes"},
        tags = ["no-sandbox"],
    )

    harness_test(
        name = "check_biome_tree",
        src = "check-biome-tree.sh",
        checkout = True,
        data = ["//:tree"],
        tags = [
            "no-sandbox",
            "resources:memory:3500",
        ],
    )

    harness_test(
        name = "check_biome_sleeps",
        size = "medium",
        src = "with-legion-base.sh",
        args = [
            "BIOME_SLEEP_BASE",
            ".github/scripts/check-biome-sleeps.sh",
        ],
        checkout = True,
        data = [
            "check-biome-sleeps.sh",
            "check-biome-sleeps.ts",
            "//:tree",
        ],
        env_inherit = [
            "CI_COMPARISON_KIND",
            "LEGION_BASE_SHA",
        ],
        tags = [
            "cpu:4",
            "no-sandbox",
            "requires-network",
        ],
    )

    tool_harness_test(
        name = "check_image_build_inputs",
        timeout = "long",
        src = "check-image-build-inputs.sh",
        checkout = True,
        data = ["//:tree"],
        tags = ["no-sandbox"],
        tools = ["pyyaml"],
    )

    bun_script_test(
        name = "check_bun_lock",
        command = [
            "bash",
            ".github/scripts/check-bun-lock.sh",
        ],
        data = [
            "check-bun-lock.sh",
            "//:bun_install_inputs",
        ],
        directory = "",
        install = False,
    )

    harness_test(
        name = "check_daemon_api_contract",
        src = "with-legion-base.sh",
        args = [
            "DAEMON_API_CONTRACT_BASE",
            ".github/scripts/check-daemon-api-contract.sh",
        ],
        checkout = True,
        data = [
            "check-daemon-api-contract.sh",
            "//:tree",
        ],
        env_inherit = [
            "CI_COMPARISON_KIND",
            "LEGION_BASE_SHA",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )

    tree_files(
        name = "shellcheck_tree_files",
        srcs = ["//:tree"],
        directories = ["packages/daemon/docker"],
        name_suffixes = [
            ".bash",
            ".sh",
        ],
        parent_names = ["bin"],
        paths = [
            ".github/scripts/ci-log-command",
            "docs/site/media/broker/agent/bashrc",
            "packages/envoy/scripts/airlock/credential-helper",
            "packages/envoy/scripts/scrub-github-fixture",
            "packages/envoy/scripts/with-envoy-secrets",
        ],
    )
    shellcheck_results(
        name = "shellcheck_tree_results",
        srcs = [":shellcheck_tree_files"],
        tree = "//:tree",
    )
    harness_test(
        name = "shellcheck_tree",
        src = "shellcheck-tree.sh",
        args = [
            ".github/scripts/shellcheck_tree_results",
            ".github/scripts/shellcheck_tree_results.paths",
            ".gitattributes",
        ],
        data = [
            ":shellcheck_tree_results",
            "//:.gitattributes",
        ],
    )

    harness_test(
        name = "dispatch_boundary",
        timeout = "long",
        src = "with-legion-base.sh",
        args = [
            "DISPATCH_MODULES_BASE",
            ".github/scripts/dispatch-boundary.sh",
        ],
        checkout = True,
        data = [
            "dispatch-boundary.sh",
            "dispatch-modules-mode.sh",
            "//:dispatch_architecture",
            "//:go_work",
            "//packages/envoy:.golangci-boundaries.yml",
            "//packages/envoy:go_tree",
            "//packages/envoy/cmd/dispatch:tree",
            "//packages/envoy/cmd/dispatch-modules:baseline.txt",
            "//packages/envoy/internal/dispatch:tree",
            "//tools:pinned_golangci_lint",
            "//tools/quality/internal/tools:golangci.go",
        ],
        env_inherit = [
            "CI_COMPARISON_KIND",
            "LEGION_BASE_SHA",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
            "resources:memory:1300",
        ],
    )

    harness_test(
        name = "check_test_sleeps",
        timeout = "long",
        src = "with-legion-base.sh",
        args = [
            "BASE",
            ".github/scripts/check-test-sleeps-since-base.sh",
        ],
        checkout = True,
        data = [
            "check-test-sleeps-since-base.sh",
            "//:go_work",
            "//packages/envoy:.golangci-test-sleep.yml",
            "//packages/envoy:go_tree",
            "//packages/envoy:tree",
            "//packages/envoy/internal/testnats:all_files",
            "//packages/envoy/scripts:forced-order.sh",
            "//tools:pinned_golangci_lint",
            "//tools/quality/internal/tools:golangci.go",
        ],
        env_inherit = ["LEGION_BASE_SHA"],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )
