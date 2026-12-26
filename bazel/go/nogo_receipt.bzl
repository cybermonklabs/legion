load(":inner_archive.bzl", "go_archive")

def _census_inputs(ctx, packages):
    paths = {path.rpartition("/")[0]: path for path in ctx.attr.census_sources}
    owners = sorted(paths)
    if not owners or owners != packages:
        fail("census source packages do not match required validation packages: sources %s, required %s" % (owners, packages))

    census = []
    for target in ctx.attr.required:
        package = target.label.package
        path = paths[package]
        archive = go_archive("nogo_receipt", target).data
        importpath = "github.com/sjawhar/legion/daemon/" + package.removeprefix("packages/daemon/")
        if archive.importpath != importpath:
            fail("%s validates %s, not the Go package %s that owns %s" % (target.label, archive.importpath, importpath, path))
        sources = [f for f in archive.srcs if f.is_source and f.short_path == path]
        if not sources:
            fail("%s is missing from the configured Go sources of %s" % (path, target.label))
        census.extend(sources)
    return census

def _receipt_impl(ctx):
    required = []
    for target in ctx.attr.required:
        files = [f for f in target[OutputGroupInfo]._validation.to_list() if f.owner == target.label]
        if not files:
            fail("%s did not produce a Go validation" % target.label)
        required.extend(files)
    if not ctx.files.module:
        fail("%s has no Go validations" % ctx.attr.module.label)
    packages = sorted([target.label.package for target in ctx.attr.required])
    census = _census_inputs(ctx, packages) if ctx.attr.analyzer == "barriercensus" else []
    receipt = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.run_shell(
        inputs = depset(ctx.files.module + required),
        outputs = [receipt],
        tools = [ctx.executable._nogo],
        arguments = [receipt.path, ctx.executable._nogo.path, ctx.attr.analyzer] + packages,
        command = """
set -euo pipefail
receipt=$1 nogo=$2 analyzer=$3
shift 3
if ! "$nogo" -list_analyzers | grep -Fx "$analyzer" >/dev/null; then
  echo "the Go validation tool does not register $analyzer" >&2
  exit 1
fi
{ printf '%s validated\\n' "$analyzer"; printf '%s\\n' "$@"; } > "$receipt"
""",
        mnemonic = "NogoReceipt",
    )
    return [DefaultInfo(files = depset([receipt]), runfiles = ctx.runfiles(files = census))]

nogo_receipt = rule(
    implementation = _receipt_impl,
    attrs = {
        "analyzer": attr.string(mandatory = True),
        "census_sources": attr.string_list(doc = "Independently discovered workspace paths of barrier census tables."),
        "module": attr.label(mandatory = True),
        "required": attr.label_list(mandatory = True),
        "_nogo": attr.label(default = Label("//bazel/go:nogo"), cfg = "exec", executable = True),
    },
)
