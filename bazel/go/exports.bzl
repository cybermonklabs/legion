"""go_exports: the export data a type check of Go packages reads, for a test that runs no go command.

A test that type-checks packages of this repository from their source, as
packages/envoy/internal/wirecheck does, imports each package they import from its compiler export
data. go_exports writes <name>.json, which names each file by its runfiles path:
- packages: each package of deps, its import path and its Go files, whatever their build
  constraints, which the test applies;
- exports: the export file rules_go compiled for each direct dependency of a package of deps, under
  its import path, its importmap and each of its aliases: rules_go compiles a package with only its
  direct dependencies, so each import of its files is among them;
- stdlib: the directory that holds an `<import path>.a` for each package of the standard library
  rules_go compiled for this configuration (GoStdLib, `<GOROOT>/pkg/<goos>_<goarch>`, with `_race`
  or `_msan` for those modes).
Those files are its runfiles, so the test compiles nothing to read them. The test holds the target in
data and names the manifest in env as $(rlocationpath).

A wrapped go_test is named by its public label; bazel/go/inner_archive.bzl's aspect takes its inner
test's GoArchive.
"""

load("@rules_go//go:def.bzl", "go_context", "go_rule")
load(":inner_archive.bzl", "go_archive", "inner_archive")

def _runfile(ctx, file):
    if file.short_path.startswith("../"):
        return file.short_path[len("../"):]
    return ctx.workspace_name + "/" + file.short_path

def _install_suffix(mode):
    suffix = mode.goos + "_" + mode.goarch
    if mode.race:
        return suffix + "_race"
    if mode.msan:
        return suffix + "_msan"
    return suffix

def _go_exports_impl(ctx):
    go = go_context(ctx)
    packages = []
    exports = {}
    files = []
    for dep in ctx.attr.deps:
        archive = go_archive("go_exports", dep)
        sources = [src for src in archive.data.srcs if src.extension == "go"]
        packages.append({
            "go_files": [_runfile(ctx, src) for src in sources],
            "import_path": archive.data.importpath,
        })
        files.extend(sources)
        for direct in archive.direct:
            export = direct.data.export_file
            for path in [direct.data.importpath, direct.data.importmap] + list(direct.data.importpath_aliases):
                exports[path] = _runfile(ctx, export)
            files.append(export)
    manifest = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(manifest, json.encode_indent({
        "exports": exports,
        "packages": packages,
        "stdlib": _runfile(ctx, go.stdlib.root_file) + "/" + _install_suffix(go.mode),
    }))
    return [DefaultInfo(
        files = depset([manifest]),
        runfiles = ctx.runfiles(files = [manifest] + files, transitive_files = go.stdlib.libs),
    )]

go_exports = go_rule(
    _go_exports_impl,
    attrs = {
        "deps": attr.label_list(
            aspects = [inner_archive],
            mandatory = True,
            doc = "The Go targets of the packages the test type-checks, including wrapped go_test public labels.",
        ),
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
    },
    doc = "A manifest of the export data that a type check of deps reads, with those files as its runfiles.",
)
