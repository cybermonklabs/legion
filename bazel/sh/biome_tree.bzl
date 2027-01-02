"""The whole-tree Biome check, with one small test per part of the workspace."""

load("//bazel/sh:defs.bzl", "harness_test")

_PARTS = {
    "dispatch_server": ["packages/envoy/internal/dispatch", "dispatch/internal"],
    "envoy": ["packages/envoy"],
    "daemon": ["packages/daemon"],
    "dispatch_web": ["packages/contracts", "packages/dispatch"],
    "rest": ["."],
}

_EXTENSIONS = [
    "ts",
    "tsx",
    "js",
    "jsx",
    "cjs",
    "mjs",
    "cts",
    "mts",
    "json",
    "jsonc",
    "json5",
    "css",
    "html",
    "svg",
    "grit",
    "webmanifest",
    "graphql",
    "gql",
    "vue",
    "svelte",
    "astro",
]
_CONTEXT_FILES = [".gitignore", ".ignore", ".editorconfig", "bun.lock"]
_BIOME = "//bazel/bun:biome"


def _biome_inputs_impl(ctx):
    sources = [
        file
        for file in ctx.files.srcs
        if file.is_source and not file.short_path.startswith("../") and (
            file.basename in _CONTEXT_FILES or file.extension in _EXTENSIONS
        )
    ]
    return [DefaultInfo(files = depset(sources), runfiles = ctx.runfiles(files = sources))]


_biome_inputs = rule(
    implementation = _biome_inputs_impl,
    attrs = {"srcs": attr.label_list(allow_files = True)},
)


def biome_tree_tests():
    """Check each part, keeping the shared inputs for Biome's project rules."""
    _biome_inputs(
        name = "biome_tree_inputs",
        srcs = ["//:tree"],
        testonly = True,
    )
    previous = []
    for part, roots in _PARTS.items():
        harness_test(
            name = "check_biome_tree_" + part,
            size = "small",
            src = "check-biome-tree.sh",
            args = ["$(rootpath %s)" % _BIOME] + roots + ["--"] + previous,
            data = [":biome_tree_inputs", _BIOME],
            tags = ["block-network", "cpu:4"],
        )
        previous = previous + roots
