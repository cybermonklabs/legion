"""The GNU wget binary the ClickHouse backup script calls."""

def _wget_impl(ctx):
    ctx.download_and_extract(url = ctx.attr.url, sha256 = ctx.attr.sha256, type = "deb", output = "deb")
    ctx.extract("deb/data.tar.xz", stripPrefix = "usr/bin")
    ctx.delete("deb")
    ctx.file("BUILD.bazel", 'exports_files(["wget"])\n')

wget_deb = repository_rule(
    implementation = _wget_impl,
    attrs = {
        "sha256": attr.string(mandatory = True),
        "url": attr.string(mandatory = True),
    },
)
