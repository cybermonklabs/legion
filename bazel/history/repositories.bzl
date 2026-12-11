"""Real Git objects keyed by names.sh's commit ids and shallow-file digest."""

_NAMES = [
    "LEGION_HISTORY_HEAD",
    "LEGION_HISTORY_BASE",
    "LEGION_HISTORY_GIT_DIR",
    "LEGION_HISTORY_SHALLOW",
]

def _git_facts_impl(rctx):
    # getenv registers each dependency, including unset and empty values. Never resolve a ref
    # here: query and bazel-diff must load without access to a checkout's history.
    names = {name: rctx.getenv(name, "") for name in _NAMES}
    generator = rctx.path(rctx.attr._generator)
    rctx.read(rctx.attr._generator)
    arguments = ["python3", str(generator), "--mode", rctx.attr.mode, "--output", str(rctx.path("."))]
    if rctx.attr.packages:
        packages = rctx.path(rctx.attr.packages)
        rctx.read(rctx.attr.packages)
        arguments += ["--packages", str(packages)]
    result = rctx.execute(arguments, environment = names, timeout = 180)
    if result.return_code:
        fail("git_facts: %s" % result.stderr)
    rctx.file("BUILD.bazel", """exports_files(["facts.json"], visibility = ["//visibility:public"])
filegroup(
    name = "facts",
    srcs = ["facts.json"] + glob(["pack-*.pack", "pack-*.idx"], allow_empty = True),
    visibility = ["//visibility:public"],
)
""", executable = False)

git_facts = repository_rule(
    implementation = _git_facts_impl,
    attrs = {
        "mode": attr.string(mandatory = True, values = ["changelog", "moves"]),
        "packages": attr.label(allow_single_file = True),
        "_generator": attr.label(default = "//bazel/history:pack.py", allow_single_file = True),
    },
    doc = "The real objects needed by a history checker, or absent facts when names.sh was not exported.",
)
