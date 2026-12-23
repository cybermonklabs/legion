"""The pins CI runs from: the tool versions, CI images and tool copies, action pins, the Azure CLI
lock, the Go workspace sums, the testcontainers links, the worker image and the proof SDK.

Each is a target of //.github/scripts: its BUILD.bazel calls images_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

_PYYAML = ["pyyaml"]

_CI_IMAGES_REACH = [
    "dispatch-browser-visual-suite.sh",
    "dispatch-e2e-prepare.sh",
    "//:.github/ci-tools/ci-tools.Dockerfile",
    "//:MODULE.bazel",
    "//packages/daemon:docker/worker.Dockerfile",
    "//packages/dispatch:e2e/visual-run.sh",
    "//packages/envoy:docker/Dockerfile",
    "//packages/envoy:docker/merge-window.Dockerfile",
    "//packages/envoy-client:test/nats-server.ts",
    "//packages/envoy/deploy/scripts:compose-2.12.2_test.sh",
    "//packages/envoy/infra:frontdoor-tailscale/frontdoor-tailscale.Dockerfile",
    "//packages/envoy/infra/host/heldportwrapper:Dockerfile",
    "//packages/envoy/internal/eventstoreimage:main.go",
    "//packages/envoy/internal/testnats:nats.go",
    "//packages/envoy/internal/testpg:testpg.go",
    "//packages/envoy/internal/tests3:seaweedfs.go",
    "//packages/pi-legion:scripts/skill-scenarios/rig.sh",
    "//scripts:e2e/automatic-upgrade-kind.sh",
    "//scripts:e2e/broker-boot-recovery.sh",
    "//scripts:e2e/issue-pod-start-kind.sh",
    "//scripts:e2e/role-profile-kind.sh",
    "//scripts:e2e/stage1-skeleton.sh",
    "//scripts:e2e/tar-pin.sh",
    "//scripts/e2e/lib:kind-sandbox.sh",
    "//tools/quality/internal/tools:shellcheck.go",
    "//tools/quality/internal/tools:sqruff.go",
]

_CI_IMAGES_PACKAGE_DATA = [
    "ci_images.py",
    "//.github/actions:tree",
    "//:.bun-version",
    "//:.github/ci-images.yaml",
    "//:.github/workflows/ci-image-build.yaml",
    "//:github_docker",
    "//:github_pgvector_textsearch",
    "//:github_tar_build",
    "//:github_workflows",
] + _CI_IMAGES_REACH

def images_targets():
    """Declares the targets."""
    tool_harness_test(
        name = "check_bun_version_test",
        src = "check-bun-version.test.sh",
        data = [
            "check-bun-version.sh",
            "ci_images.py",
            "test-lib.sh",
        ],
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "check_playwright_version_test",
        src = "check-playwright-version.test.sh",
        data = [
            "check-playwright-version.sh",
            "ci_images.py",
            "test-lib.sh",
            "//:.github/ci-images.yaml",
            "//:.github/docker/browser.Dockerfile",
            "//:bun.lock",
        ],
        tools = _PYYAML,
    )

    harness_test(
        name = "check_bun_workspace_manifests_test",
        src = "check-bun-workspace-manifests.test.sh",
        data = [
            "check-bun-workspace-manifests.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "check_zod_version_test",
        src = "check-zod-version.test.sh",
        data = [
            "check-zod-version.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "check_gh_version_test",
        src = "check-gh-version.test.sh",
        data = [
            "check-gh-version.sh",
            "test-lib.sh",
        ],
    )

    harness_test(
        name = "check_gitleaks_version_test",
        src = "check-gitleaks-version.test.sh",
        data = [
            "check-gitleaks-version.sh",
            "test-lib.sh",
        ],
    )

    tool_harness_test(
        name = "check_image_trigger_paths_test",
        src = "check-image-trigger-paths.test.sh",
        data = [
            "check-image-trigger-paths.sh",
            "test-lib.sh",
            "workflow_paths.py",
            "//bazel:bazel_patterns.py",
        ],
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "check_image_build_inputs_test",
        src = "check-image-build-inputs.test.sh",
        data = [
            "check-image-build-inputs.sh",
            "image_build_entries.py",
            "test-lib.sh",
            "workflow_paths.py",
        ],
        tools = [
            "bun",
            "pyyaml",
        ],
    )

    tool_harness_test(
        name = "check_ci_images_test",
        src = "check-ci-images.test.sh",
        data = [
            "check-ci-images.sh",
            "test-lib.sh",
        ] + _CI_IMAGES_PACKAGE_DATA,
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "mirror_ci_images_test",
        src = "mirror-ci-images.test.sh",
        data = [
            "check-ci-images.sh",
            "mirror-ci-images.sh",
            "test-lib.sh",
        ] + _CI_IMAGES_PACKAGE_DATA,
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "ci_tools_test",
        src = "ci-tools.test.sh",
        data = [
            "ci-tools.sh",
            "test-lib.sh",
            "//:.github/ci-tools.yaml",
        ],
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "fetch_ci_tool_test",
        src = "fetch-ci-tool.test.sh",
        data = [
            "ci-tools.sh",
            "fetch-ci-tool.sh",
            "test-lib.sh",
            "//:.github/ci-tools.yaml",
        ],
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "mirror_ci_tools_test",
        src = "mirror-ci-tools.test.sh",
        data = [
            "ci-tools.sh",
            "mirror-ci-tools.sh",
            "test-lib.sh",
        ],
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "check_ci_tools_test",
        src = "check-ci-tools.test.sh",
        data = [
            "check-ci-tools.sh",
            "ci-tools.sh",
            "repo-paths.sh",
            "test-lib.sh",
            "//.github/actions/install-model-tools:install.sh",
        ],
        tools = _PYYAML,
    )

    harness_test(
        name = "ci_tools_proof_test",
        src = "ci-tools-proof.test.sh",
        data = [
            "ci-tools.sh",
            "ci-tools-proof.sh",
            "test-lib.sh",
        ],
    )

    tool_harness_test(
        name = "check_action_pins_test",
        src = "check-action-pins.test.sh",
        data = [
            "check-action-pins.sh",
            "test-lib.sh",
        ],
        tools = _PYYAML,
    )

    harness_test(
        name = "check_azure_cli_lock_test",
        src = "check-azure-cli-lock.test.sh",
        data = [
            "check-azure-cli-lock.sh",
            "test-lib.sh",
            "//packages/daemon:docker/azure-cli/requirements.in",
            "//packages/daemon:docker/azure-cli/requirements.txt",
        ],
    )

    tool_harness_test(
        name = "worker_image_contract_order_test",
        src = "worker-image-contract-order.test.sh",
        data = ["//:.github/workflows/worker-image.yaml"],
        tools = _PYYAML,
    )

    harness_test(
        name = "worker_image_keep_tag_test",
        src = "worker-image-keep-tag.test.sh",
        data = [
            "test-lib.sh",
            "worker-image-keep-tag.sh",
        ],
    )

    harness_test(
        name = "dispatch_worker_image_test",
        src = "dispatch-worker-image.test.sh",
        data = native.glob(["testdata/dispatch-worker-image/**"]) + [
            "dispatch-worker-image.sh",
            "gh-read.sh",
            "test-lib.sh",
            "workflow-run-pages.jq",
            "workflow_expressions.py",
            "testdata/gh-read/api-401.stderr",
            "testdata/gh-read/api-403.stderr",
            "testdata/gh-read/api-404.stderr",
            "testdata/gh-read/api-410.stderr",
            "testdata/gh-read/api-502.stderr",
            "//:github_workflows",
        ],
    )

    harness_test(
        name = "testcontainers_links_test",
        src = "testcontainers_links.test.sh",
        data = [
            "go_build_tags.py",
            "test-lib.sh",
            "testcontainers_links.py",
        ],
        tags = ["no-sandbox"],
    )

    tool_harness_test(
        name = "check_go_work_sum_test",
        src = "check-go-work-sum.test.sh",
        data = [
            "check-go-work-sum.sh",
            "shell_commands.py",
            "test-lib.sh",
            "workflow_paths.py",
            "//packages/daemon:go.mod",
        ],
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "check_go_work_sum",
        src = "check-go-work-sum.sh",
        checkout = True,
        data = [
            "shell_commands.py",
            "workflow_paths.py",
            "//:go_work",
            "//packages/daemon:docker/worker.Dockerfile",
            "//packages/daemon:tree",
            "//packages/envoy:tree",
            "//tools:tree",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
        tools = _PYYAML,
    )

    tool_harness_test(
        name = "check_ci_images_package",
        src = "check-ci-images.sh",
        args = ["package"],
        data = _CI_IMAGES_PACKAGE_DATA + ["@ci_images_base//:base"],
        env = {"CI_IMAGES_BASE_STATE": "$(rlocationpath @ci_images_base//:base)"},
        tags = ["requires-network"],
        tools = _PYYAML,
    )

    harness_test(
        name = "testcontainers_links",
        src = "testcontainers_links.py",
        checkout = True,
        data = [
            "go_build_tags.py",
            "//:go_work",
            "//packages/daemon:tree",
            "//packages/envoy:tree",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )

    tool_harness_test(
        name = "proof_sdk_offline",
        src = "proof-sdk-offline.sh",
        args = [
            "check",
            "$(rlocationpath @proof_sdk_offline_fetch//:fetch)",
        ],
        data = [
            "ci-fault-proxy.py",
            "@proof_sdk_offline_fetch//:fetch",
            "//:bun_install_inputs",
        ],
        tools = ["bun"],
    )
