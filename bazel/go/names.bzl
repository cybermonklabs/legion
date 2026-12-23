"""go_names: the paths of a package's non-test Go files and those of its subpackages' go_names, each
the same empty file, written from glob() strings at loading time.

A census test stats each file or package directory a rule names and reads none of them (the
code-rule analyzers' census tests of packages/envoy/internal/lint, through linttest.RequireFiles and
RequirePackages). Its data is these names. The rule takes the paths as strings, not as files, so it
depends on no source file: an edit to a file reaches no census test, either in the build graph or in
a test's key. A file added, moved or deleted changes the strings, so it changes the key and reruns
the census.

Give it only to a check that reads no byte of these files: each reads as empty. A path the test also
holds as a file of its own (its package's test_files) keeps that file: Bazel puts a test's runfiles
files over these symlinks.
"""

def _go_names_impl(ctx):
    empty = ctx.actions.declare_file(ctx.label.name + ".empty")
    ctx.actions.write(empty, "")
    package = ctx.label.package
    symlinks = {(package + "/" + path if package else path): empty for path in ctx.attr.paths}
    runfiles = ctx.runfiles(symlinks = symlinks)
    for dep in ctx.attr.deps:
        runfiles = runfiles.merge(dep[DefaultInfo].default_runfiles)
    return [DefaultInfo(files = depset(), runfiles = runfiles)]

go_names = rule(
    implementation = _go_names_impl,
    attrs = {
        "deps": attr.label_list(doc = "The go_names of the subpackages directly below this package."),
        "paths": attr.string_list(doc = "This package's non-test Go files, relative to the package, from a glob."),
    },
    doc = "The runfiles paths of a package's non-test Go files and its subpackages', each the same empty file.",
)
