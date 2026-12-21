"""The pins CI runs from: the tool versions, CI images and tool copies, action pins, the Azure CLI
lock, the Go workspace sums, the testcontainers links, the worker image and the proof SDK.

Each is a target of //.github/scripts: its BUILD.bazel calls images_targets()."""

load("//bazel/sh:defs.bzl", "harness_test", "step_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

# The targets whose run reads YAML with PyYAML (a check, or the harness of a script that does) run
# under the declared pyyaml tool, which puts it on PYTHONPATH (bazel/tools/defs.bzl), so no host
# python3-yaml reaches a cached result.
_PYYAML = ["pyyaml"]

# The files of CI's reach (check-ci-images.sh) besides the workflows, the actions and the built
# images' Dockerfiles, which //:github_workflows, //.github/actions:tree, //:github_docker,
# //:github_pgvector_textsearch and //:github_tar_build hold: its REACH, file for file. The package
# mode reads each for the digests of the package its references pin (rule 9), so a change to any
# pin reaches the targets below that run that mode, and it refuses a REACH file it cannot read, so
# a file REACH gains and this list lacks fails that mode by name.
_CI_IMAGES_REACH = [
    "dispatch-browser-visual-suite.sh",
    "dispatch-e2e-prepare.sh",
    "//:MODULE.bazel",
    "//packages/daemon:docker/worker.Dockerfile",
    "//packages/daemon/internal/ompsessions:searchpath_test.go",
    "//packages/dispatch:e2e/visual-run.sh",
    "//packages/envoy:docker/Dockerfile",
    "//packages/envoy:docker/merge-window.Dockerfile",
    "//packages/envoy-client:test/nats-server.ts",
    "//packages/envoy/deploy/scripts:compose-2.12.2_test.sh",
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

# What check-ci-images.sh's package mode reads: the image list, the reference grammar, the build
# workflow and every registered build context (rule 10 hashes them), the Bun pin and the worker
# Dockerfile its rule 3 reads the pinned Bun and Go from (the Dockerfile is in the reach below),
# and every file of CI's reach, whose pins rule 9 reads.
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
    # Job test-arm64: the Bun pin check.
    tool_harness_test(
        name = "check_bun_version_test",
        timeout = "moderate",  # longest CI run: 50.9 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-bun-version.test.sh",
        data = [
            "check-bun-version.sh",
            "ci_images.py",
            "test-lib.sh",
        ],
        tools = _PYYAML,
    )

    # Job test-arm64: the Playwright version check. A case runs the check over this repository's own
    # lock, browser image and image list.
    tool_harness_test(
        name = "check_playwright_version_test",
        timeout = "short",  # longest CI run: 8.5 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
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

    # Job test-arm64: the frozen Bun workspace manifest check.
    harness_test(
        name = "check_bun_workspace_manifests_test",
        timeout = "short",  # longest CI run: 2.5 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-bun-workspace-manifests.test.sh",
        data = [
            "check-bun-workspace-manifests.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the zod version check.
    harness_test(
        name = "check_zod_version_test",
        timeout = "short",  # longest CI run: 6.0 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-zod-version.test.sh",
        data = [
            "check-zod-version.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the gh version check.
    harness_test(
        name = "check_gh_version_test",
        timeout = "short",  # longest CI run: 2.8 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-gh-version.test.sh",
        data = [
            "check-gh-version.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the gitleaks version check.
    harness_test(
        name = "check_gitleaks_version_test",
        timeout = "short",  # longest CI run: 3.3 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-gitleaks-version.test.sh",
        data = [
            "check-gitleaks-version.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the image trigger path check. Its fixtures link the two files the check reads
    # its context trees from, bazel/tree-aggregates.sh and bazel/go/defs.bzl.
    tool_harness_test(
        name = "check_image_trigger_paths_test",
        timeout = "long",  # longest CI run: 270.1 s (earlier runs; 214.2 s in runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-image-trigger-paths.test.sh",
        data = [
            "check-image-trigger-paths.sh",
            "test-lib.sh",
            "workflow_paths.py",
            "//bazel:bazel_patterns.py",
            "//bazel:tree-aggregates.sh",
            "//bazel/go:defs.bzl",
        ],
        tools = _PYYAML,
    )

    # Job test-arm64: the image build input check. Its cases run each fixture's Bun builds with the
    # declared Bun.
    tool_harness_test(
        name = "check_image_build_inputs_test",
        timeout = "moderate",  # longest CI run: 17.5 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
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

    # Job test-arm64: the CI image check. Its last case runs the package mode over this repository's
    # own image list, whose built rows it holds each to the recipe ci_images.recipe_sha256 hashes:
    # every file of that row's Dockerfile directory (.github/docker for the browser image,
    # .github/pgvector-textsearch for the pgvector-textsearch image, .github/tar-build for the
    # tar-build image) and .github/workflows/ci-image-build.yaml, the build workflow, and whose pins
    # it reads in every file of CI's reach.
    tool_harness_test(
        name = "check_ci_images_test",
        timeout = "moderate",  # longest CI run: 88.0 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-ci-images.test.sh",
        data = [
            "check-ci-images.sh",
            "test-lib.sh",
        ] + _CI_IMAGES_PACKAGE_DATA,
        tools = _PYYAML,
    )

    # Job test-arm64: the CI image mirror. A case hashes this repository's recipes as the check
    # above does: every Dockerfile directory and the build workflow, and runs the check's package
    # mode, which reads the pins of every file of CI's reach.
    tool_harness_test(
        name = "mirror_ci_images_test",
        timeout = "moderate",  # longest CI run: 27.4 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "mirror-ci-images.test.sh",
        data = [
            "check-ci-images.sh",
            "mirror-ci-images.sh",
            "test-lib.sh",
        ] + _CI_IMAGES_PACKAGE_DATA,
        tools = _PYYAML,
    )

    # Job test-arm64: the tool fetch helper. A stand-in origin on 127.0.0.1 serves the fetches; a
    # case reads this repository's own tool list.
    tool_harness_test(
        name = "ci_tools_test",
        timeout = "moderate",  # longest CI run: 84.0 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "ci-tools.test.sh",
        data = [
            "ci-tools.sh",
            "test-lib.sh",
            "//:.github/ci-tools.yaml",
        ],
        tools = _PYYAML,
    )

    # Job test-arm64: the fetch of a row's executable for scripts and tests outside
    # .github/actions. A file:// directory serves the releases; a case reads this repository's own
    # tool list.
    tool_harness_test(
        name = "fetch_ci_tool_test",
        timeout = "short",  # longest CI run: 12.7 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "fetch-ci-tool.test.sh",
        data = [
            "ci-tools.sh",
            "fetch-ci-tool.sh",
            "test-lib.sh",
            "//:.github/ci-tools.yaml",
        ],
        tools = _PYYAML,
    )

    # Job test-arm64: the tool copy filler. A stand-in registry on 127.0.0.1 takes the copies.
    tool_harness_test(
        name = "mirror_ci_tools_test",
        timeout = "moderate",  # longest CI run: 62.2 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "mirror-ci-tools.test.sh",
        data = [
            "ci-tools.sh",
            "mirror-ci-tools.sh",
            "test-lib.sh",
        ],
        tools = _PYYAML,
    )

    # Job test-arm64: the tool manifest check. Cases link the model tools' installer into their
    # trees.
    tool_harness_test(
        name = "check_ci_tools_test",
        timeout = "moderate",  # longest CI run: 60.1 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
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

    # Job test-arm64: the tool fallback rig.
    harness_test(
        name = "ci_tools_proof_test",
        timeout = "short",  # longest CI run: 1.5 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "ci-tools-proof.test.sh",
        data = [
            "ci-tools.sh",
            "ci-tools-proof.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the action pin check, and its rule that every buildx step skips the builder's
    # teardown.
    tool_harness_test(
        name = "check_action_pins_test",
        timeout = "moderate",  # longest CI run: 35.2 s (earlier runs; 15.0 s in runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-action-pins.test.sh",
        data = [
            "check-action-pins.sh",
            "test-lib.sh",
        ],
        tools = _PYYAML,
    )

    # Job test-arm64: the Azure CLI lock check, which :check_azure_cli_lock runs on every change.
    # Every case copies the worker image's requirements.in and its lock into a fixture of its own,
    # and the first passes over the two as they stand; stand-ins for uv, pip, pip3, curl and wget
    # first on PATH hold that the check runs none of them.
    harness_test(
        name = "check_azure_cli_lock_test",
        timeout = "short",  # longest CI run: 5.9 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-azure-cli-lock.test.sh",
        data = [
            "check-azure-cli-lock.sh",
            "test-lib.sh",
            "//packages/daemon:docker/azure-cli/requirements.in",
            "//packages/daemon:docker/azure-cli/requirements.txt",
        ],
    )

    # Job test-arm64: the worker image's contract order step (a scratch repository). It reads the
    # step out of the worker image's workflow.
    tool_harness_test(
        name = "worker_image_contract_order_test",
        timeout = "short",  # longest CI run: 5.2 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "worker-image-contract-order.test.sh",
        data = ["//:.github/workflows/worker-image.yaml"],
        tools = _PYYAML,
    )

    # Job test-arm64: the worker image's kept step, which keeps or replaces the image its commit's
    # tag names (a stand-in docker and gh).
    harness_test(
        name = "worker_image_keep_tag_test",
        timeout = "short",  # longest CI run: 8.7 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "worker-image-keep-tag.test.sh",
        data = [
            "test-lib.sh",
            "worker-image-keep-tag.sh",
        ],
    )

    # Job test-arm64: e2e.yaml's head-worker-image job, which dispatches the worker image's build of
    # the run's commit or waits on one that runs (a stand-in gh). The stand-in answers with GitHub's
    # captured answers under testdata/dispatch-worker-image. The script sources gh-read.sh and
    # includes workflow-run-pages.jq; the harness titles its probe and release runs from
    # worker-image.yaml's run-name, read with workflow_expressions.py.
    harness_test(
        name = "dispatch_worker_image_test",
        timeout = "moderate",  # longest CI run: 74.4 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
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

    # Job test-arm64: the testcontainers link check. The check runs go list over fixture modules
    # with the host go, GOPROXY=off and GOWORK=off, which writes the job's build cache (GOCACHE):
    # the sandbox mounts that read-only, so no-sandbox.
    harness_test(
        name = "testcontainers_links_test",
        timeout = "moderate",  # longest CI run: 18.2 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "testcontainers_links.test.sh",
        data = [
            "go_build_tags.py",
            "test-lib.sh",
            "testcontainers_links.py",
        ],
        tags = ["no-sandbox"],
    )

    # Job test-arm64: the go.work.sum check over fixture workspaces and a file proxy. The host go,
    # which the job installs from the daemon's go.mod, fetches from a file:// proxy of the harness's
    # own. Each fixture holds the check's two Python readers, as the checkout does.
    tool_harness_test(
        name = "check_go_work_sum_test",
        timeout = "moderate",  # longest CI run: 71.5 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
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

    # Job test-arm64: the check that every checksum a root workspace download needs is committed,
    # and every checksum a download in the worker image's workspace needs (go.work less the modules
    # the `go work edit -dropuse` flags of the go-modules stage of
    # packages/daemon/docker/worker.Dockerfile drop, which the check reads there with
    # workflow_paths.py and shell_commands.py, so all three are data), that go work sync changes no
    # go.mod of the modules go.work uses, and that go mod tidy with no workspace changes nothing in
    # each of those modules that commits a go.sum. Not a harness: the check itself, over a copy of
    # the root workspace's go.work, go.work.sum and the go.mod and go.sum of each module go.work
    # uses (//:go_work), with the other files of those modules linked in, since go work sync and go
    # mod tidy read their packages: each module's tree (//packages/envoy:tree holds
    # packages/envoy/infra), so a new import reaches the check too. It runs in the checkout, so no
    # runner copies those trees. The host go downloads every module, and the go.mod of each version
    # a module's own graph names, from the proxy into the job's module cache: no-sandbox,
    # requires-network.
    tool_harness_test(
        name = "check_go_work_sum",
        timeout = "moderate",  # longest CI run: 89.4 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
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

    # Job test-arm64: every row of .github/ci-images.yaml, and every digest of the package a file of
    # CI's reach pins, is in the package (`.github/scripts/check-ci-images.sh package`). It asks the
    # package (ghcr.io) for each row and each such pin, and holds each built row, with the crane on
    # PATH (.github/actions/install-crane), to the recipe ci_images.recipe_sha256 hashes: every file
    # of that row's Dockerfile directory (.github/docker for the browser image,
    # .github/pgvector-textsearch for the pgvector-textsearch image, .github/tar-build for the
    # tar-build image) and .github/workflows/ci-image-build.yaml, the build workflow. Every
    # workflow, action and file of REACH is in its data, so a change to any pin selects it. Rule 10
    # admits a row only main builds at the digest the change base pins, which it reads from
    # @ci_images_base (MODULE.bazel), keyed on LEGION_BASE_SHA. The copies into the package run
    # outside Bazel, in .github/workflows/image-publish.yaml.
    tool_harness_test(
        name = "check_ci_images_package",
        timeout = "short",  # longest CI run: 12.3 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        src = "check-ci-images.sh",
        args = ["package"],
        data = _CI_IMAGES_PACKAGE_DATA + ["@ci_images_base//:base"],
        env = {"CI_IMAGES_BASE_STATE": "$(rlocationpath @ci_images_base//:base)"},
        tags = ["requires-network"],
        tools = _PYYAML,
    )

    # Job test-arm64: no command or self-starting test binary links testcontainers-go, by go list
    # over the envoy and daemon modules of the checkout (the script finds the repository from its
    # own path), with the module cache go fills as it needs, so it runs in the checkout. Not
    # testcontainers_links_test, which is its harness's target.
    harness_test(
        name = "testcontainers_links",
        timeout = "moderate",  # longest CI run: 50.6 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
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

    # The cold and warm frozen installs, with only the community skill packages seeded, behind the
    # proxy that refuses the proof SDK's old GitHub route. Both installs and the proxy-log verdict
    # are part of this test; its workspace and cache are private.
    step_test(
        name = "proof_sdk_offline",
        timeout = "moderate",  # longest CI run: 59.4 s (runs 50601219288 50613743207 50622632621 50656501393 50741612783)
        command = [
            "bash",
            ".github/scripts/proof-sdk-offline.sh",
        ],
        data = [
            "ci-fault-proxy.py",
            "proof-sdk-offline.sh",
            "//:bun_install_inputs",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )
