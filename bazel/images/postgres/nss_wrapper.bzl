"""Package the account lookup shim used by initdb for numeric Docker users."""

def _nss_wrapper_impl(ctx):
    ctx.download(ctx.attr.url, "nss-wrapper.deb", sha256 = ctx.attr.sha256)
    ctx.extract("nss-wrapper.deb", "deb")
    data = [path for path in ctx.path("deb").readdir() if path.basename.startswith("data.tar.")]
    if len(data) != 1:
        fail("%s has no unique data.tar member" % ctx.attr.url)
    ctx.extract(data[0])
    ctx.delete("deb")
    ctx.delete("nss-wrapper.deb")
    ctx.file("BUILD.bazel", """\
filegroup(
    name = "files",
    srcs = [%r, "usr/share/doc/libnss-wrapper/copyright"],
    visibility = ["//visibility:public"],
)
""" % ("usr/lib/%s-linux-gnu/libnss_wrapper.so" % ctx.attr.cpu))

nss_wrapper = repository_rule(
    implementation = _nss_wrapper_impl,
    attrs = {
        "cpu": attr.string(mandatory = True),
        "sha256": attr.string(mandatory = True),
        "url": attr.string(mandatory = True),
    },
)
