"""Pinned source inputs and the native build action for the strace that tests run."""

load(":alpine_tools.bzl", "alpine_registry", "fetch_alpine_packages")

def _source_impl(ctx):
    pin = json.decode(ctx.read(ctx.attr.pin))
    ctx.download(
        url = pin["archive_url"],
        output = "strace.tar.xz",
        sha256 = pin["archive_sha256"],
    )
    alpine = json.decode(ctx.read(ctx.attr.alpine_lock))
    tools = alpine["strace_packages"] | {"musl": alpine["packages"]["musl"]}
    arches = ["aarch64", "x86_64"]
    fetch_alpine_packages(ctx, alpine["release"], arches, tools, alpine_registry(ctx))
    for arch in arches:
        for package in tools:
            ctx.extract(archive = "downloads/%s/%s.tar.gz" % (arch, package), output = arch)
    ctx.delete("downloads")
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

strace_source = repository_rule(
    implementation = _source_impl,
    attrs = {
        "alpine_lock": attr.label(default = "//bazel/tools:alpine-tools.lock.json", allow_single_file = True),
        "ci_tools": attr.label(default = "//:.github/ci-tools.yaml", allow_single_file = True),
        "pin": attr.label(mandatory = True, allow_single_file = True),
    },
)

def _strace_impl(ctx):
    out = ctx.actions.declare_file("strace-build/bin/strace")
    patches = ctx.files.patches
    if any([patch.dirname != patches[0].dirname for patch in patches]):
        fail("%s: strace patches must be in one directory" % ctx.label)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            "-archive=" + ctx.file._archive.path,
            "-manifest=" + ctx.file._manifest.path,
            "-patches=" + patches[0].dirname,
            "-out=" + out.path,
            "-busybox=" + ctx.file._busybox.path,
            "-loader=" + ctx.file._loader.path,
            "-make=" + ctx.file._make.path,
            "-patch=" + ctx.file._patch.path,
            "-zig=" + ctx.file._zig.path,
            "-target=" + ctx.attr.target,
        ],
        inputs = [ctx.file._archive, ctx.file._manifest] + patches,
        tools = [ctx.file._busybox, ctx.file._loader, ctx.file._make, ctx.file._patch, ctx.file._zig] + ctx.files._zig_lib,
        outputs = [out],
        env = {"PATH": "", "LC_ALL": "C", "TZ": "UTC", "SOURCE_DATE_EPOCH": "0"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "Strace",
        progress_message = "Building the pinned strace %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

strace = rule(
    implementation = _strace_impl,
    attrs = {
        "patches": attr.label_list(allow_files = [".patch"], allow_empty = False, mandatory = True),
        "target": attr.string(mandatory = True),
        "_archive": attr.label(default = "@strace_source//:strace.tar.xz", allow_single_file = True),
        "_build": attr.label(default = "//bazel/tools/stracebuild", cfg = "exec", executable = True),
        "_busybox": attr.label(default = "@strace_source//:busybox", cfg = "exec", allow_single_file = True),
        "_loader": attr.label(default = "@strace_source//:loader", cfg = "exec", allow_single_file = True),
        "_make": attr.label(default = "@strace_source//:make", cfg = "exec", allow_single_file = True),
        "_manifest": attr.label(default = "@strace_source//:source-manifest.txt", allow_single_file = True),
        "_patch": attr.label(default = "@strace_source//:patch", cfg = "exec", allow_single_file = True),
        "_zig": attr.label(default = "//bazel/tools:zig", cfg = "exec", allow_single_file = True),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec", allow_files = True),
    },
    doc = "strace built from verified source for a native Linux worker, for tests that trace a program.",
)
