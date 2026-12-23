"""Fetch the recorder source pinned by prepush-strace/source.json, without unpacking it."""

_MAKE_VERSION = "4.4.1-r3"
_MAKE_DIGESTS = {
    "aarch64": "5f9be4c947b967b060ea665907b7d0bf159baf78d6972c9e3e617f2061bbe4a7",
    "x86_64": "5b66eb4c2db0b0452f1c88d19909397f09e72425d1d9769a480d6370d8a9c310",
}

def _source_impl(ctx):
    pin = json.decode(ctx.read(ctx.attr.pin))
    ctx.download(
        url = pin["archive_url"],
        output = "strace.tar.xz",
        sha256 = pin["archive_sha256"],
    )
    alpine = json.decode(ctx.read(ctx.attr.alpine_lock))
    musl = alpine["packages"]["musl"]
    for arch, digest in _MAKE_DIGESTS.items():
        for package, version, sha256 in [("make", _MAKE_VERSION, digest), ("musl", musl["version"], musl[arch])]:
            ctx.download_and_extract(
                url = "https://dl-cdn.alpinelinux.org/alpine/{}/main/{}/{}-{}.apk".format(alpine["release"], arch, package, version),
                output = arch,
                sha256 = sha256,
                type = "tar.gz",
            )
    ctx.file("BUILD.bazel", """
package(default_visibility = ["//visibility:public"])
exports_files(["strace.tar.xz"])
filegroup(
    name = "make",
    srcs = select({
        "@platforms//cpu:aarch64": ["aarch64/usr/bin/make"],
        "//conditions:default": ["x86_64/usr/bin/make"],
    }),
)
filegroup(
    name = "make_loader",
    srcs = select({
        "@platforms//cpu:aarch64": ["aarch64/lib/ld-musl-aarch64.so.1"],
        "//conditions:default": ["x86_64/lib/ld-musl-x86_64.so.1"],
    }),
)
""")

prepush_strace_source = repository_rule(
    implementation = _source_impl,
    attrs = {
        "alpine_lock": attr.label(default = "//bazel/tools:alpine-tools.lock.json", allow_single_file = True),
        "pin": attr.label(mandatory = True, allow_single_file = True),
    },
)
