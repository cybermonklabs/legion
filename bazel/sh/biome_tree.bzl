"""Biome checks in five disjoint parts with shared inputs for project rules."""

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
_MODE = "@biome_scope//:mode"


def _execute(rctx, command):
    result = rctx.execute(
        command,
        environment = {"GIT_NO_LAZY_FETCH": "1", "GIT_NO_REPLACE_OBJECTS": "1"},
        working_directory = str(rctx.workspace_root),
    )
    if result.return_code:
        fail("biome_scope: %s failed: %s" % (command, result.stderr.strip()))
    return result.stdout.strip()


def _git_path(rctx, git, name):
    return rctx.path(_execute(rctx, [git, "rev-parse", "--path-format=absolute", "--git-path", name]))


def _biome_scope_impl(rctx):
    base = rctx.getenv("LEGION_BASE_SHA", "")
    kind = rctx.getenv("CI_COMPARISON_KIND", "")
    path_files = [part + ".paths" for part in _PARTS]
    if kind and (kind != "none" or base):
        fail("biome_scope: a comparison must give either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
    if base:
        git = rctx.which("git")
        python = rctx.which("python3")
        if not git or not python:
            fail("biome_scope: comparison needs Git and Python 3")
        head_file = rctx.read(_git_path(rctx, git, "HEAD"), watch = "yes").strip()
        if head_file.startswith("ref: "):
            rctx.watch(_git_path(rctx, git, head_file[5:]))
            rctx.watch(_git_path(rctx, git, "packed-refs"))
        head = _execute(rctx, [git, "rev-parse", "--verify", "HEAD^{commit}"])
        selector = rctx.path(rctx.attr._selector)
        rctx.watch(selector)
        _execute(rctx, [python, "-I", selector, "biome-scope", base, head, rctx.path(".")])
    else:
        rctx.file("mode", (kind or "unset") + "\n", executable = False)
        for path in path_files:
            rctx.file(path, "", executable = False)
    rctx.file("BUILD.bazel", "exports_files(%r)\n" % (["mode"] + path_files), executable = False)


biome_scope = repository_rule(
    implementation = _biome_scope_impl,
    attrs = {"_selector": attr.label(default = "//:.github/scripts/ci-required.py", allow_single_file = True)},
)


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
        paths = "@biome_scope//:" + part + ".paths"
        harness_test(
            name = "check_biome_tree_" + part,
            size = "small",
            src = "check-biome-tree.sh",
            args = [
                "$(rootpath %s)" % _BIOME,
                "$(rlocationpath %s)" % _MODE,
                "$(rlocationpath %s)" % paths,
            ] + roots + ["--"] + previous,
            data = [":biome_tree_inputs", _BIOME, _MODE, paths],
            tags = ["block-network", "cpu:4"],
        )
        previous = previous + roots
