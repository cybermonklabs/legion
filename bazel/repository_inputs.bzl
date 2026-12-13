"""Per-repository inputs checked against MODULE.bazel by tools/bazelci/repositoryinputs."""

REPOSITORY_INPUTS = {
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
    "com_github_pganalyze_pg_query_go_v6": [
        "//patches:pg_query_go-parser-headers.patch",
    ],
    "nats_server_linux_amd64": [
        "//:.github/ci-tools.yaml",
    ],
    "nats_server_linux_arm64": [
        "//:.github/ci-tools.yaml",
    ],
    "postgresql": [
        "//bazel/deb:packages.lock.json",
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
