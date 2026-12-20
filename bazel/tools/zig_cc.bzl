"""zig_cc: Zig's C compiler, `zig cc`, for one CPU, as the C compiler a test's go command runs.

A go command compiles C when cgo is on and a package it builds or lists compiled (`go list
-compiled`, which golangci-lint's loader asks for) holds cgo files, such as the standard library's
runtime/cgo, net and os/user. Go turns cgo on wherever it finds a C compiler, and CI's runners hold
gcc, so their go commands compile that C with the host's gcc and its headers. This repository holds
Zig's release for x86_64 or aarch64 Linux instead, fetched by its SHA-256 (ziglang.org's
download/index.json gives the same), and bin/cc runs `zig cc` (clang) for <cpu>-linux-gnu.2.39,
the glibc of CI's Ubuntu 24.04 runners, with Zig's own glibc headers and stubs and the baseline CPU:
a target named in full, so clang searches no header directory of the host and no feature of the
machine's CPU reaches its output. Zig writes the libraries it builds (compiler_rt, the glibc stubs)
to ZIG_GLOBAL_CACHE_DIR and ZIG_LOCAL_CACHE_DIR, under the test's TEST_TMPDIR unless set.

The repository keeps zig, its LICENSE and lib/ but for what `zig cc` reads for no glibc Linux
target: the C++ runtimes, the thread sanitizer, the docs and the C libraries and headers of other
systems. //bazel/tools:tool_cc_test compiles, links and runs a C program with it, and holds its
header search to the repository.
"""

_VERSION = "0.17.1"

_SHA256 = {
    "aarch64": "a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795",
    "x86_64": "3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a",
}

_DROPPED = [
    "doc",
    "README.md",
    "lib/build-web",
    "lib/docs",
    "lib/libc/darwin",
    "lib/libc/freebsd",
    "lib/libc/mingw",
    "lib/libc/musl",
    "lib/libc/netbsd",
    "lib/libc/openbsd",
    "lib/libc/wasi",
    "lib/libcxx",
    "lib/libcxxabi",
    "lib/libtsan",
]

# The header directories `zig cc` searches for an x86_64 or aarch64 glibc target.
_HEADERS = [
    "aarch64-linux-any",
    "aarch64-linux-gnu",
    "any-linux-any",
    "generic-glibc",
    "x86-linux-any",
    "x86-linux-gnu",
]

_WRAPPER = """#!/bin/sh
# zig cc of Zig {version} for {arch}-linux-gnu.2.39 (bazel/tools/zig_cc.bzl).
self=$(readlink -f -- "$0") || exit 2
here=${{self%/*/*}}
cache=${{TEST_TMPDIR:-${{TMPDIR:-/tmp}}}}/zig-cc
export ZIG_GLOBAL_CACHE_DIR="${{ZIG_GLOBAL_CACHE_DIR:-$cache/global}}" ZIG_LOCAL_CACHE_DIR="${{ZIG_LOCAL_CACHE_DIR:-$cache/local}}"
exec "$here/zig/zig" cc -target {arch}-linux-gnu.2.39 -mcpu=baseline "$@"
"""

_BUILD = """filegroup(
    name = "cc",
    srcs = ["bin/cc"],
    data = glob(["zig/**"]),
    visibility = ["//visibility:public"],
)
"""

def _zig_cc_impl(rctx):
    arch = rctx.attr.arch
    rctx.download_and_extract(
        url = "https://ziglang.org/download/%s/zig-%s-linux-%s.tar.xz" % (_VERSION, arch, _VERSION),
        output = "zig",
        sha256 = _SHA256[arch],
        strip_prefix = "zig-%s-linux-%s" % (arch, _VERSION),
    )
    for path in _DROPPED:
        rctx.delete("zig/" + path)
    for directory in rctx.path("zig/lib/libc/include").readdir():
        if directory.basename not in _HEADERS:
            rctx.delete(directory)
    rctx.file("bin/cc", _WRAPPER.format(arch = arch, version = _VERSION))
    rctx.file("BUILD.bazel", _BUILD, executable = False)

zig_cc = repository_rule(
    implementation = _zig_cc_impl,
    attrs = {"arch": attr.string(mandatory = True, values = ["aarch64", "x86_64"])},
    doc = "Zig's zig cc for one CPU's glibc Linux, as bin/cc and the target :cc.",
)
