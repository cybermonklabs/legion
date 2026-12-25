"""testsleep_base: the packages' lists, the seed and the repository's one list at the change base.

The change base is the commit a change lands onto, which CI names in LEGION_BASE_SHA, or the no-base
fact CI_COMPARISON_KIND=none (bazel/change_base.bzl says how each reaches a repository rule). Bazel
fetches this repository again whenever either variable changes. It holds:
  state      one line: `base`; `none`, the no-base fact; or `unset`, neither variable, as in a
             local run that names no base or a job that runs no test;
  files/<p>  under `base`, the bytes the base holds at each go_sleeps.txt of its tree outside a
             testdata directory, at the seed and at the repository's one list sleeps.txt, each
             where it holds them, which base.sh reads from the checkout's objects, or from its
             origin where the checkout lacks the commit;
and one target, :base, whose file is state and whose runfiles hold files/. None of them holds the
base's commit id: the lists' test's key holds the bytes it compares, so a new base that holds the
same bytes leaves the key, and the cached result, as they were.
"""

_BUILD = """\
filegroup(
    name = "base",
    srcs = ["state"],
    data = glob(["files/**"], allow_empty = True),
    visibility = ["//visibility:public"],
)
"""

def _testsleep_base_impl(rctx):
    commit = rctx.getenv("LEGION_BASE_SHA", "")
    kind = rctx.getenv("CI_COMPARISON_KIND", None)
    if kind != None and kind != "none":
        fail("testsleep_base: CI_COMPARISON_KIND is %r: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" % kind)
    if kind != None and commit:
        fail("testsleep_base: CI_COMPARISON_KIND is none and LEGION_BASE_SHA is %s: a run has its base or none" % commit)
    if kind != None:
        state = "none"
    elif commit:
        state = "base"
        script = rctx.path(Label(":base.sh"))
        reader = rctx.path(Label("//bazel:change-base.sh"))
        rctx.watch(script)
        rctx.watch(reader)
        result = rctx.execute(
            ["bash", script, rctx.path(Label("//:MODULE.bazel")).dirname, commit, reader, rctx.path(".")],
            timeout = 600,
        )
        if result.return_code != 0:
            fail("testsleep_base: cannot read the change base LEGION_BASE_SHA=%s: %s" % (commit, result.stderr.strip()))
    else:
        state = "unset"
    rctx.file("state", state + "\n", executable = False)
    rctx.file("BUILD.bazel", _BUILD, executable = False)

testsleep_base = repository_rule(
    implementation = _testsleep_base_impl,
    doc = "The packages' go_sleeps.txt, the seed and the one list sleeps.txt at LEGION_BASE_SHA, or the no-base fact, as the target :base.",
)
