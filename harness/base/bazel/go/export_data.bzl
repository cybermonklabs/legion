"""Expose the compiler's export data so a source-walk test need not compile its dependencies again."""

load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private:providers.bzl", "GoStdLib")

def _runfiles_path(ctx, file):
    if file.short_path.startswith("../"):
        return file.short_path[len("../"):]
    return ctx.workspace_name + "/" + file.short_path


def _go_export_data_impl(ctx):
    packages = {}
    files = []
    for data in ctx.attr.dep[GoArchive].transitive.to_list():
        if data.export_file == None or data.importpath in packages:
            continue
        packages[data.importpath] = _runfiles_path(ctx, data.export_file)
        files.append(data.export_file)
    stdlib = ctx.attr._stdlib[GoStdLib].root_file
    manifest = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(manifest, json.encode({
        "packages": {path: packages[path] for path in sorted(packages)},
        "stdlib": _runfiles_path(ctx, stdlib),
    }) + "\n")
    return [DefaultInfo(
        files = depset([manifest]),
        runfiles = ctx.runfiles(files = [manifest, stdlib] + files),
    )]


go_export_data = rule(
    implementation = _go_export_data_impl,
    attrs = {
        "dep": attr.label(mandatory = True, providers = [GoArchive]),
        "_stdlib": attr.label(default = "@rules_go//:stdlib", providers = [GoStdLib]),
    },
)
