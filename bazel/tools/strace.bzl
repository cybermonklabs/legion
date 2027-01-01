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

_BUILD = r"""set -euo pipefail

archive="$PWD/$1"
manifest="$PWD/$2"
patches="$PWD/$3"
output="$PWD/$4"
busybox="$PWD/$5"
loader="$PWD/$6"
make_bin="$PWD/$7"
patch_bin="$PWD/$8"
zig="$PWD/$9"
target=${10}

work=$("$busybox" mktemp -d "$PWD/strace.XXXXXXXX")
trap '"$busybox" rm -rf -- "$work"' EXIT
"$busybox" mkdir -p "$work/bin" "$work/home" "$work/tmp"
"$busybox" --install -s "$work/bin"
export PATH="$work/bin" HOME="$work/home" TMPDIR="$work/tmp"
export CONFIG_SHELL="$work/bin/sh" CONFIG_SITE=/dev/null SHELL="$work/bin/sh"
export ZIG_GLOBAL_CACHE_DIR="$work/zig-global" ZIG_LOCAL_CACHE_DIR="$work/zig-local"

read -r version size digest < "$manifest"
if [ "$(stat -Lc %s -- "$archive")" != "$size" ]; then
    printf 'Expected a %s-byte strace archive\n' "$size" >&2
    exit 1
fi
printf '%s  %s\n' "$digest" "$archive" | sha256sum -cs
xzcat "$archive" | tar -xf - -C "$work"
src="$work/strace-$version"
{
    read -r header
    while read -r file checksum; do
        case "$file" in ''|*/*|.*) exit 1;; esac
        printf '%s  %s\n' "$checksum" "$patches/$file" | sha256sum -cs
        "$loader" "$patch_bin" --directory="$src" -p1 --batch --forward --fuzz=0 < "$patches/$file"
    done
} < "$manifest"

printf '#!%s\nexec "%s" "%s" "$@"\n' "$SHELL" "$loader" "$make_bin" > "$work/bin/make"
chmod +x "$work/bin/make"
cd "$src"
# These release helpers run directly from Makefile recipes rather than through $(SHELL).
for helper in src/generate_sen.sh src/gen_bpf_attr_check.sh src/xlat/gen.sh; do
    sed -i "1c\\#!$SHELL" "$helper"
done
machine=${target%%-*}
if [ "$(uname -m)" != "$machine" ]; then
    printf 'strace: %s requires a native %s build worker\n' "$target" "$machine" >&2
    exit 1
fi
cc="$zig cc -target $target"
MAKE="$work/bin/make" CC="$cc" CC_FOR_BUILD="$cc" AR="$zig ar" RANLIB="$zig ranlib" \
    CFLAGS="-O2 -g0 -ffile-prefix-map=$work=." LDFLAGS=-s \
    "$SHELL" ./configure --build="$machine-unknown-linux-gnu" --disable-maintainer-mode --enable-mpers=no \
        --enable-stacktrace=no --with-libselinux=no --enable-bundled=yes
make SHELL="$SHELL" MAKE="$work/bin/make" -j2 SUBDIRS="bundled src"
install -D -m 0755 "$src/src/strace" "$output"
"""

def _strace_impl(ctx):
    out = ctx.actions.declare_file("strace-build/bin/strace")
    patches = ctx.files.patches
    if any([patch.dirname != patches[0].dirname for patch in patches]):
        fail("%s: strace patches must be in one directory" % ctx.label)
    ctx.actions.run(
        executable = ctx.file._busybox,
        arguments = [
            "sh",
            "-c",
            _BUILD,
            "strace-build",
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
