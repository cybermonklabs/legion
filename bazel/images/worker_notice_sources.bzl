"""Fetch the source files that the worker's third-party notices cite or include."""

def _worker_notice_sources_impl(ctx):
    pins = json.decode(ctx.read(ctx.attr.lock))
    files = []
    for path, sha256 in sorted(pins.items()):
        # Flat names keep upstream BUILD files out of Bazel's package namespace.
        name = path.replace("/", "+")
        files.append(name)
        ctx.download(
            url = "https://raw.githubusercontent.com/" + path,
            output = name,
            sha256 = sha256,
        )
    ctx.file("BUILD.bazel", """
load("@rules_pkg//pkg:mappings.bzl", "pkg_attributes", "pkg_files")
pkg_files(
    name = "files",
    srcs = %s,
    attributes = pkg_attributes(mode = "0644"),
    visibility = ["//visibility:public"],
)
""" % json.encode(files))

worker_notice_sources = repository_rule(
    implementation = _worker_notice_sources_impl,
    attrs = {"lock": attr.label(allow_single_file = True, mandatory = True)},
)
