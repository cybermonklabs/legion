"""Fetch the recorder source pinned by prepush-strace/source.json, without unpacking it."""

def _source_impl(ctx):
    pin = json.decode(ctx.read(ctx.attr.pin))
    ctx.download(
        url = pin["archive_url"],
        output = "strace.tar.xz",
        sha256 = pin["archive_sha256"],
    )
    ctx.file("BUILD.bazel", 'exports_files(["strace.tar.xz"], visibility = ["//visibility:public"])\n')

prepush_strace_source = repository_rule(
    implementation = _source_impl,
    attrs = {"pin": attr.label(mandatory = True, allow_single_file = True)},
)
