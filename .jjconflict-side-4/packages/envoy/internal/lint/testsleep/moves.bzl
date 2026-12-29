"""moves_since_base: the maps of tools/moves/registry since the change base, in the order they apply.

A list of sleeps (each package's go_sleeps.txt, and the TypeScript tests' list) follows a file
through each map a change adds, so the lists' comparison with the base's joins a file's old and new
names. Maps apply in the order main's first-parent history adds them, never by id
(tools/moves/README.md, "The map"),
and a test in Bazel's sandbox reads no history, so this repository reads the order at fetch time:
moves.json is a JSON array of the manifests of the maps the head's registry holds and the base's
does not, each as the head holds it, in the order they apply, written by moves.sh; [] where no map
came since the base, or the run has no base.

It is keyed as bazel/change_base.bzl's repositories are, on LEGION_BASE_SHA, or on the no-base fact
CI_COMPARISON_KIND=none, and it watches the head's registry, so a map added or edited fetches it
again. A map that came since the base needs the first-parent history from the base to HEAD in the
checkout, and one not committed yet fails the fetch, as legion-carry refuses it.
"""

def _moves_since_base_impl(rctx):
    commit = rctx.getenv("LEGION_BASE_SHA", "")
    kind = rctx.getenv("CI_COMPARISON_KIND", None)
    rctx.watch_tree(rctx.path(Label("//tools/moves/registry:BUILD.bazel")).dirname)
    if kind != None and kind != "none":
        fail("moves_since_base: CI_COMPARISON_KIND is %r: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" % kind)
    if kind != None and commit:
        fail("moves_since_base: CI_COMPARISON_KIND is none and LEGION_BASE_SHA is %s: a run has its base or none" % commit)
    if commit:
        script = rctx.path(Label(":moves.sh"))
        reader = rctx.path(Label("//bazel:change-base.sh"))
        rctx.watch(script)
        rctx.watch(reader)
        result = rctx.execute(
            ["bash", script, rctx.path(Label("//:MODULE.bazel")).dirname, commit, reader, rctx.path("moves.json")],
            timeout = 600,
        )
        if result.return_code != 0:
            fail("moves_since_base: cannot read the maps since LEGION_BASE_SHA=%s: %s" % (commit, result.stderr.strip()))
    else:
        rctx.file("moves.json", "[]\n", executable = False)
    rctx.file("BUILD.bazel", 'exports_files(["moves.json"], visibility = ["//visibility:public"])\n', executable = False)

moves_since_base = repository_rule(
    implementation = _moves_since_base_impl,
    doc = "moves.json: the maps of tools/moves/registry since LEGION_BASE_SHA, in the order they apply.",
)
