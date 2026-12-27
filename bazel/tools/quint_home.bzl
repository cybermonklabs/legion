"""quint_home: one directory holding the files of several declared tool repositories at their paths
in those repositories, the layout Quint and the models command read under QUINT_HOME: the
evaluator at rust-evaluator-v<version>/quint_evaluator and Apalache at
apalache-dist-<version>/apalache (tools/models/internal/runner's apalache.go and tlc.go). Each
repository's ci_tools_archive lays its files out at those paths. The home links to the declared
Apalache JAR and lays out the remaining files, so Quint fetches neither tool.
"""

def _quint_home_impl(ctx):
    marker = ctx.actions.declare_file(ctx.label.name + "/.root")
    ctx.actions.write(marker, "")
    jar = None
    copies = []
    inputs = []
    outputs = [marker]
    args = ctx.actions.args()
    seen = {}
    for src in ctx.files.srcs:
        root = src.owner.workspace_root
        if not root or not src.path.startswith(root + "/"):
            fail("%s: %s is no file of a tool repository" % (ctx.label, src.path))
        relative = src.path[len(root) + 1:]
        if relative in seen:
            fail("%s: %s and %s both lay out %s" % (ctx.label, seen[relative], src.owner, relative))
        seen[relative] = src.owner
        out = ctx.actions.declare_file(ctx.label.name + "/" + relative)
        outputs.append(out)
        if relative.endswith("/apalache/lib/apalache.jar"):
            if jar != None:
                fail("%s: multiple Apalache JARs" % ctx.label)
            jar = src
            ctx.actions.symlink(output = out, target_file = src)
        else:
            copies.append(out)
            inputs.append(src)
            args.add(out.path)
            args.add(src)
    if jar == None:
        fail("%s: missing Apalache JAR" % ctx.label)
    if copies:
        ctx.actions.run_shell(
            command = 'while [ "$#" -gt 0 ]; do mkdir -p "$(dirname "$1")"; cp -- "$2" "$1"; shift 2; done',
            arguments = [args],
            inputs = inputs,
            outputs = copies,
            mnemonic = "QuintHome",
            progress_message = "Laying out the QUINT_HOME of %{label}",
        )
    return [
        DefaultInfo(files = depset(outputs), runfiles = ctx.runfiles(files = outputs + [jar])),
        OutputGroupInfo(home_root = depset([marker])),
    ]

quint_home = rule(
    implementation = _quint_home_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The tool repositories' files, each laid out at its path in its repository."),
    },
    doc = "A directory of the srcs, each at its path in its own repository.",
)
