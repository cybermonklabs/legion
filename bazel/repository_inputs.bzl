"""Per-repository inputs checked against MODULE.bazel by tools/bazelci/repositoryinputs.

Each repository a repository rule of MODULE.bazel makes, or whose module MODULE.bazel patches, maps
to the workspace files it reads: a change to one changes the repository, which no Bazel graph edge
shows. The merge bot's failed-target writer adds them to the inputs of each failed target that
reaches the repository.
"""

REPOSITORY_INPUTS = {
    "actionlint_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "actionlint_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "bazel_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "bazel_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "bun": [
        "//:.bun-version",
        "//:.github/ci-tools.yaml",
    ],
    "bun_checkout": [
        "//:.bun-version",
        "//:.github/ci-tools.yaml",
        "//:bun_install_inputs",
        "//:package.json",
        "//bazel/bun:finalize-cyclic-bins.mjs",
        "//bazel/tools:bun-checkout.sh",
    ],
    "bun_deps": [
        "//:.bun-version",
        "//:.github/ci-tools.yaml",
        "//:bun_install_inputs",
        "//:package.json",
        "//bazel/bun:finalize-cyclic-bins.mjs",
    ],
    "changie_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "changie_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "claude_code_linux_amd64": [
        "//:.claude-code-pin",
    ],
    "claude_code_linux_arm64": [
        "//:.claude-code-pin",
    ],
    "codex_linux_amd64": [
        "//:.codex-pin",
    ],
    "codex_linux_arm64": [
        "//:.codex-pin",
    ],
    "com_github_pganalyze_pg_query_go_v6": [
        "//patches:pg_query_go-parser-headers.patch",
    ],
    "com_google_cloud_go_storage": [
        "//patches:cloud_storage-conformance-fixtures.patch",
    ],
    "crane_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "crane_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "docker_compose_2_12_2_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "docker_compose_2_12_2_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "go_module_proxy": [],
    "helm_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "helm_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "jj_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "jj_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "lean_linux_amd64": [
        "//:.github/ci-tools.yaml",
        "//packages/envoy/internal/cipher/proxyrules:lean/lean-toolchain",
    ],
    "lean_linux_arm64": [
        "//:.github/ci-tools.yaml",
        "//packages/envoy/internal/cipher/proxyrules:lean/lean-toolchain",
    ],
    "nats_server_2_10_29_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "nats_server_2_10_29_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "nats_server_2_15_1_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "nats_server_2_15_1_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "nats_server_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "nats_server_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "omp_linux_amd64": [
        "//:.omp-pin",
        "//packages/daemon:docker/worker.Dockerfile",
    ],
    "postgresql": [
        "//bazel/deb:packages.lock.json",
    ],
    "pulumi_cli_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "pulumi_cli_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "quint_evaluator_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "quint_evaluator_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "quint_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "quint_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "rules_go": [
        "//patches:rules_go-action-memory.patch",
    ],
    "rules_itest": [
        "//bazel/patches:rules_itest-hold-service-ports.patch",
        "//bazel/patches:rules_itest-processstate-race.patch",
    ],
    "seaweedfs_linux_amd64": [],
    "seaweedfs_linux_arm64": [],
    "shellcheck_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "shellcheck_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "squawk_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "squawk_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
}

def repository_inputs(name):
    groups = []
    for repository, inputs in REPOSITORY_INPUTS.items():
        group = name + "__" + repository
        native.filegroup(
            name = group,
            srcs = inputs,
            tags = [
                "repository-inputs=" + repository,
                "repository-inputs=" + Label("@" + repository + "//:__inputs__").repo_name,
            ],
        )
        groups.append(":" + group)
    native.filegroup(
        name = name,
        srcs = groups,
        tags = ["repository-inputs"],
        visibility = ["//visibility:public"],
    )
