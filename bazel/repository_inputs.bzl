"""Per-repository inputs checked against MODULE.bazel by tools/bazelci/repositoryinputs."""

REPOSITORY_INPUTS = {
    "airlock_fuzz_corpus": [],
    "apalache": [
        "//:.github/ci-tools.yaml"
    ],
    "bazel_remote": [
        "//:.github/ci-tools.yaml"
    ],
    "bun": [
        "//:.bun-version",
        "//:.github/ci-tools.yaml"
    ],
    "bun_deps": [
        "//:.bun-version",
        "//:.github/ci-tools.yaml",
        "//:bun_frozen_install_inputs",
        "//:package.json"
    ],
    "cache_fetch_drill": [
        "//bazel/fetch:targets.json"
    ],
    "changie": [
        "//:.github/ci-tools.yaml"
    ],
    "claude_code": [
        "//:.github/ci-tools.yaml"
    ],
    "crane": [
        "//:.github/ci-tools.yaml"
    ],
    "dispatch_first_rollout_source": [
        "//packages/envoy/scripts:dispatch-first-rollout-commit.txt"
    ],
    "dispatch_previous_source": [
        "//packages/envoy/scripts:dispatch-previous-build-commit.txt"
    ],
    "dispatch_release_source_mismatch": [
        "//bazel/dispatch:testdata/archive.txt",
        "//bazel/dispatch:testdata/mismatch-pin.txt"
    ],
    "gh": [
        "//:.github/ci-tools.yaml"
    ],
    "helm": [
        "//:.github/ci-tools.yaml"
    ],
    "jj": [
        "//:.github/ci-tools.yaml"
    ],
    "lean_toolchain": [
        "//:.github/ci-tools.yaml",
        "//packages/envoy/internal/cipher/proxyrules:lean/lean-toolchain"
    ],
    "node": [
        "//:.github/ci-tools.yaml"
    ],
    "omp": [
        "//:.github/ci-tools.yaml"
    ],
    "patch": [
        "//bazel/deb:packages.lock.json"
    ],
    "playwright_chromium": [
        "//:bun.lock",
        "//bazel/playwright:browsers.lock.json"
    ],
    "postgresql": [
        "//bazel/deb:packages.lock.json"
    ],
    "pulumi": [
        "//:.github/ci-tools.yaml"
    ],
    "pulumi_docker": [
        "//:.github/ci-tools.yaml"
    ],
    "quint": [
        "//:.github/ci-tools.yaml"
    ],
    "quint_evaluator": [
        "//:.github/ci-tools.yaml"
    ],
    "shellcheck": [
        "//:.github/ci-tools.yaml"
    ],
    "temurin_jre": [
        "//:.github/ci-tools.yaml"
    ],
    "tmux": [
        "//bazel/deb:packages.lock.json"
    ],
    "tool_row_fixture": [
        "//tools/bazelci/pins:testdata/rows.golden.json",
        "//tools/bazelci/pins:testdata/rows.yaml"
    ],
    "uv": [
        "//:.github/ci-tools.yaml"
    ],
    "zsh": [
        "//bazel/deb:packages.lock.json"
    ]
}

def repository_inputs(name):
    """Expose input sets tagged with apparent and Bazel-resolved canonical repository names."""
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
