"""quint_home: one directory holding the files of several declared tool repositories at their paths
in those repositories, the layout Quint and the models command read under QUINT_HOME: the
evaluator at rust-evaluator-v<version>/quint_evaluator and Apalache at
apalache-dist-<version>/apalache (tools/models/internal/runner's apalache.go and tlc.go). Each
repository's ci_tools_archive lays its files out at those paths; this rule copies them into one
tree artifact, so the directory a test's QUINT_HOME names holds both and Quint fetches neither.
"""

def _quint_home_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(out.path)
    seen = {}
    for src in ctx.files.srcs:
        root = src.owner.workspace_root
        if not root or not src.path.startswith(root + "/"):
            fail("%s: %s is no file of a tool repository" % (ctx.label, src.path))
        relative = src.path[len(root) + 1:]
        if relative in seen:
            fail("%s: %s and %s both lay out %s" % (ctx.label, seen[relative], src.owner, relative))
        seen[relative] = src.owner
        args.add(relative)
        args.add(src)
    ctx.actions.run_shell(
        command = 'out=$1; shift; while [ "$#" -gt 0 ]; do mkdir -p "$out/$(dirname "$1")"; cp -- "$2" "$out/$1"; shift 2; done',
        arguments = [args],
        inputs = ctx.files.srcs,
        outputs = [out],
        mnemonic = "QuintHome",
        progress_message = "Laying out the QUINT_HOME of %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

quint_home = rule(
    implementation = _quint_home_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The tool repositories' files, each laid out at its path in its repository."),
    },
    doc = "A directory of the srcs, each at its path in its own repository.",
)
