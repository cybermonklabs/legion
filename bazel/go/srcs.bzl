"""go_srcs: the repository's own Go sources a host `go build` of some Go packages reads.

A Bun or shell test that runs `go build`, `go run` or `go test -c` itself names in its data a
go_srcs over the go_binary, go_library or go_test targets of the packages it builds. The target's
deps are those targets, so a change to any package they import reaches the test; its files are
the sources of each of them and of every
package of this repository they import (each package's srcs and embedsrcs, as rules_go holds
them), which the test's copy of its declared files must hold for the host go to build them. It
compiles nothing: only the source files are its outputs. The test also holds //:go_work, the
workspace and module files the host go reads.

A go_test with services (bazel/go/defs.bzl) is named by its public label too, that of the
service_test `<name>`, which runs the sh_test `<name>_run`, which runs rules_go's go_test
`<name>_inner`. An aspect on deps follows the service_test's `test` to that runner, which its one
src, //bazel/go:service-test-run.sh, tells from any other sh_test, and takes the GoArchive of the
go_test in the runner's data: the files are `<name>_inner`'s, as a dep on `<name>_inner` would
give, and still nothing is compiled. Any other dep, the service_test of a harness_test among them,
fails the target with its label, rather than add no file.
"""

load("@rules_go//go:def.bzl", "GoArchive")

# The one src of the sh_test `<name>_run` that bazel/go/defs.bzl's go_test writes for a test with
# services; that sh_test's data holds the go_test `<name>_inner` it runs.
_RUNNER = Label("//bazel/go:service-test-run.sh")

_RunnerArchiveInfo = provider(
    doc = "The GoArchive of the go_test `<name>_inner` that the runner `<name>_run` runs.",
    fields = {"archive": "The GoArchive of `<name>_inner`."},
)

_ServiceTestArchiveInfo = provider(
    doc = "The GoArchive of the go_test `<name>_inner` that the service_test `<name>` runs.",
    fields = {"archive": "The GoArchive of `<name>_inner`."},
)

def _service_test_archive_impl(_target, ctx):
    attr = ctx.rule.attr
    if ctx.rule.kind == "service_test":
        if attr.test and _RunnerArchiveInfo in attr.test:
            return [_ServiceTestArchiveInfo(archive = attr.test[_RunnerArchiveInfo].archive)]
    elif ctx.rule.kind == "sh_test" and [src.label for src in attr.srcs] == [_RUNNER]:
        archives = [dep[GoArchive] for dep in attr.data if GoArchive in dep]
        if len(archives) == 1:
            return [_RunnerArchiveInfo(archive = archives[0])]
    return []

_service_test_archive = aspect(
    implementation = _service_test_archive_impl,
    attr_aspects = ["test"],
    doc = "The GoArchive of the go_test a service_test of bazel/go/defs.bzl's go_test runs.",
)

def _go_srcs_impl(ctx):
    files = []
    for dep in ctx.attr.deps:
        if GoArchive in dep:
            archive = dep[GoArchive]
        elif _ServiceTestArchiveInfo in dep:
            archive = dep[_ServiceTestArchiveInfo].archive
        else:
            fail(("go_srcs %s: %s is neither a go_binary, go_library or go_test nor the service_test " +
                  "of a go_test with services (bazel/go/defs.bzl), so it names no Go sources") % (ctx.label, dep.label))
        for package in archive.transitive.to_list():
            if package.label.workspace_name:
                # A module the host go fetches from its proxy or its module cache.
                continue

            # _embedsrcs is rules_go 0.65.0's own field of GoArchiveData (actions/archive.bzl):
            # the files a package's //go:embed lines name.
            files.extend([f for f in package.srcs + package._embedsrcs if f.is_source])
    files = depset(files)
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

go_srcs = rule(
    implementation = _go_srcs_impl,
    attrs = {
        "deps": attr.label_list(
            aspects = [_service_test_archive],
            mandatory = True,
            doc = "The go_binary, go_library or go_test targets of the packages the test builds; " +
                  "a go_test with services by its service_test.",
        ),
    },
    doc = "The repository's Go sources a host go build of deps reads, compiling nothing.",
)
