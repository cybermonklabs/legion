"""Pinned source inputs and the native build action for the push-test recorder."""

_TOOLS = {
    "busybox-static": {
        "version": "1.37.0-r24",
        "aarch64": "109b73f1c6cddcc7b4f16daf95fa2c2b907c80fe19287978a30f84c5efdc336c",
        "x86_64": "df999906665ef6e59baf870715fc8a19bd350788ba016747f726f29ed3040f22",
    },
    "make": {
        "version": "4.4.1-r3",
        "aarch64": "5f9be4c947b967b060ea665907b7d0bf159baf78d6972c9e3e617f2061bbe4a7",
        "x86_64": "5b66eb4c2db0b0452f1c88d19909397f09e72425d1d9769a480d6370d8a9c310",
    },
    "patch": {
        "version": "2.8-r0",
        "aarch64": "f27c2d1c55950c62f065f3f33c0c6501676ff02f327ab37a345e7fb1ab7c0a8b",
        "x86_64": "f34098dde672a06d7b601c12d2e585bbf473292dd08d7e0a81e9ad27962196a6",
    },
}

def _source_impl(ctx):
    pin = json.decode(ctx.read(ctx.attr.pin))
    ctx.download(
        url = pin["archive_url"],
        output = "strace.tar.xz",
        sha256 = pin["archive_sha256"],
    )
    alpine = json.decode(ctx.read(ctx.attr.alpine_lock))
    tools = _TOOLS | {"musl": alpine["packages"]["musl"]}
    pending = []
    for arch in ["aarch64", "x86_64"]:
        for package, entry in tools.items():
            archive = "%s/%s.tar.gz" % (arch, package)
            result = ctx.download(
                url = "https://dl-cdn.alpinelinux.org/alpine/{}/main/{}/{}-{}.apk".format(alpine["release"], arch, package, entry["version"]),
                output = archive,
                sha256 = entry[arch],
                block = False,
            )
            pending.append((result, archive, arch))
    for result, archive, arch in pending:
        result.wait()
        ctx.extract(archive, output = arch)
        ctx.delete(archive)
    ctx.file(
        "source-manifest.txt",
        "%s %s %s\n" % (pin["version"], pin["archive_size"], pin["archive_sha256"]) +
        "".join(["%s %s\n" % (patch["file"], patch["sha256"]) for patch in pin["patches"]]),
        executable = False,
    )
    build = ['exports_files(["strace.tar.xz", "source-manifest.txt"], visibility = ["//visibility:public"])']
    for name, path in {
        "busybox": "bin/busybox.static",
        "make": "usr/bin/make",
        "patch": "usr/bin/patch",
        "loader": "lib/ld-musl-{arch}.so.1",
    }.items():
        build.append("""
filegroup(
    name = {name},
    srcs = select({{
        "@platforms//cpu:aarch64": [{arm64}],
        "//conditions:default": [{amd64}],
    }}),
    visibility = ["//visibility:public"],
)
""".format(
            name = repr(name),
            arm64 = repr("aarch64/" + path.format(arch = "aarch64")),
            amd64 = repr("x86_64/" + path.format(arch = "x86_64")),
        ))
    ctx.file("BUILD.bazel", "\n".join(build))

prepush_strace_source = repository_rule(
    implementation = _source_impl,
    attrs = {
        "alpine_lock": attr.label(default = "//bazel/tools:alpine-tools.lock.json", allow_single_file = True),
        "pin": attr.label(mandatory = True, allow_single_file = True),
    },
)

def _prepush_strace_impl(ctx):
    out = ctx.actions.declare_file("prepush-strace/bin/strace")
    patches = ctx.files.patches
    if any([patch.dirname != patches[0].dirname for patch in patches]):
        fail("%s: recorder patches must be in one directory" % ctx.label)
    ctx.actions.run(
        executable = ctx.file._busybox,
        arguments = [
            "sh",
            ctx.file._build.path,
            ctx.file._archive.path,
            ctx.file._manifest.path,
            patches[0].dirname,
            out.path,
            ctx.file._busybox.path,
            ctx.file._loader.path,
            ctx.file._make.path,
            ctx.file._patch.path,
            ctx.file._zig.path,
            ctx.attr.target,
        ],
        inputs = [ctx.file._build, ctx.file._archive, ctx.file._manifest] + patches,
        tools = [ctx.file._busybox, ctx.file._loader, ctx.file._make, ctx.file._patch, ctx.file._zig] + ctx.files._zig_lib,
        outputs = [out],
        env = {"PATH": "", "LC_ALL": "C", "TZ": "UTC", "SOURCE_DATE_EPOCH": "0"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "PrepushStrace",
        progress_message = "Building the pinned push recorder %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

prepush_strace = rule(
    implementation = _prepush_strace_impl,
    attrs = {
        "patches": attr.label_list(allow_files = [".patch"], allow_empty = False, mandatory = True),
        "target": attr.string(mandatory = True),
        "_archive": attr.label(default = "@prepush_strace_source//:strace.tar.xz", allow_single_file = True),
        "_build": attr.label(default = "//bazel/tools:prepush-strace/build.sh", allow_single_file = True),
        "_busybox": attr.label(default = "@prepush_strace_source//:busybox", cfg = "exec", allow_single_file = True),
        "_loader": attr.label(default = "@prepush_strace_source//:loader", cfg = "exec", allow_single_file = True),
        "_make": attr.label(default = "@prepush_strace_source//:make", cfg = "exec", allow_single_file = True),
        "_manifest": attr.label(default = "@prepush_strace_source//:source-manifest.txt", allow_single_file = True),
        "_patch": attr.label(default = "@prepush_strace_source//:patch", cfg = "exec", allow_single_file = True),
        "_zig": attr.label(default = "//bazel/tools:zig", cfg = "exec", allow_single_file = True),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec", allow_files = True),
    },
    doc = "The push-test strace recorder built from verified source for a native Linux worker.",
)
