"""go_srcs: the repository's own Go sources a host `go build` of some Go packages reads.

A Bun or shell test that runs `go build`, `go run` or `go test -c` itself names in its data a
go_srcs over the go_binary, go_library or go_test targets of the packages it builds. The target's
deps are those targets, so a change to any package they import reaches the test; its files are
the sources of each of them and of every
package of this repository they import (each package's srcs and embedsrcs, as rules_go holds
them), which the test's copy of its declared files must hold for the host go to build them. It
compiles nothing: only the source files are its outputs. The test also holds //:go_work, the
workspace and module files the host go reads.
"""

load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private/rules:transition.bzl", "go_transition")

def _go_srcs_impl(ctx):
    files = []
    for dep in ctx.attr.deps:
        for package in dep[GoArchive].transitive.to_list():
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
            providers = [GoArchive],
            mandatory = True,
            doc = "The go_binary, go_library or go_test targets of the packages the test builds.",
        ),
    },
    doc = "The repository's Go sources a host go build of deps reads, compiling nothing.",
)

# The same source closure after rules_go selects the requested platform and cgo mode.
# Keeping its transition also selects platform-specific dependency and embed edges.
go_srcs_for_platform = rule(
    implementation = _go_srcs_impl,
    cfg = go_transition,
    attrs = {
        "deps": attr.label_list(providers = [GoArchive], mandatory = True),
        "goos": attr.string(default = "auto"),
        "goarch": attr.string(default = "auto"),
        "pure": attr.string(default = "auto"),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
    doc = "The configured first-party source closure for one platform, without requesting compiled outputs.",
)
