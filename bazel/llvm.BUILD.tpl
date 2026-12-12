# The C and C++ toolchain bazel/llvm.bzl's llvm_toolchain writes over /opt/llvm of the LLVM image
# .github/ci-images.yaml pins (.github/llvm/llvm.Dockerfile). The flags follow those Bazel's own
# configuration of a host clang writes, with lld as the linker and no C++ standard library: the
# one C++ library this repository compiles, v8go, links its own.
load("@rules_cc//cc:defs.bzl", "cc_toolchain")
load("@rules_cc//cc/private/toolchain:unix_cc_toolchain_config.bzl", "cc_toolchain_config")

package(default_visibility = ["//visibility:public"])

filegroup(
    name = "clang",
    srcs = [
        "bin/clang",
        "bin/clang++",
        "bin/clang-cpp",
        "bin/clang-{clang_major}",
    ],
)

filegroup(
    name = "compiler_files",
    srcs = [":clang"] + glob(["lib/clang/{clang_major}/include/**"]),
)

filegroup(
    name = "linker_files",
    srcs = [
        ":clang",
        "bin/ld.lld",
        "bin/lld",
    ] + glob(["lib/*.so*"], allow_empty = True),
)

filegroup(
    name = "ar_files",
    srcs = [
        "bin/llvm-ar",
        "bin/llvm-ranlib",
    ],
)

filegroup(
    name = "all_files",
    srcs = [
        ":ar_files",
        ":compiler_files",
        ":linker_files",
    ],
)

filegroup(name = "empty")

cc_toolchain_config(
    name = "config",
    abi_libc_version = "glibc",
    abi_version = "clang",
    compile_flags = [
        "-fstack-protector",
        "-Wall",
        "-Wthread-safety",
        "-Wself-assign",
        "-Wunused-but-set-parameter",
        "-Wno-free-nonheap-object",
        "-fcolor-diagnostics",
        "-fno-omit-frame-pointer",
    ],
    compiler = "clang",
    coverage_compile_flags = ["--coverage"],
    coverage_link_flags = ["--coverage"],
    cpu = "{cpu}",
    # The host's C headers. clang's own resource headers are inputs of every compile
    # (compiler_files), so the inclusion check finds them without a directory here.
    cxx_builtin_include_directories = [
        "%package(@@{repository}//)%/lib/clang/{clang_major}/include",
        "/usr/include",
        "/usr/local/include",
        "/usr/lib/gcc",
    ],
    cxx_flags = ["-std=c++17"],
    dbg_compile_flags = ["-g"],
    host_system_name = "local",
    link_flags = [
        "-fuse-ld=lld",
        "-Wl,-no-as-needed",
        "-Wl,-z,relro,-z,now",
    ],
    link_libs = ["-lm"],
    opt_compile_flags = [
        "-g0",
        "-O2",
        "-D_FORTIFY_SOURCE=1",
        "-DNDEBUG",
        "-ffunction-sections",
        "-fdata-sections",
    ],
    opt_link_flags = ["-Wl,--gc-sections"],
    supports_start_end_lib = True,
    target_libc = "glibc",
    target_system_name = "{triple}",
    # Tools this toolchain does not ship are /bin/false, as Bazel's own configuration writes a
    # tool it does not find: no Go or C build of this repository runs them.
    tool_paths = {
        "ar": "bin/llvm-ar",
        "cpp": "bin/clang-cpp",
        "dwp": "/bin/false",
        "gcc": "bin/clang",
        "gcov": "/bin/false",
        "ld": "bin/ld.lld",
        "nm": "/bin/false",
        "objcopy": "/bin/false",
        "objdump": "/bin/false",
        "strip": "/bin/false",
    },
    toolchain_identifier = "llvm-{clang_major}-{triple}",
    unfiltered_compile_flags = [
        "-no-canonical-prefixes",
        "-Wno-builtin-macro-redefined",
        "-D__DATE__=\"redacted\"",
        "-D__TIMESTAMP__=\"redacted\"",
        "-D__TIME__=\"redacted\"",
    ],
)

cc_toolchain(
    name = "cc_toolchain",
    all_files = ":all_files",
    ar_files = ":ar_files",
    as_files = ":compiler_files",
    compiler_files = ":compiler_files",
    dwp_files = ":empty",
    linker_files = ":linker_files",
    objcopy_files = ":empty",
    strip_files = ":empty",
    supports_param_files = True,
    toolchain_config = ":config",
)

toolchain(
    name = "toolchain",
    exec_compatible_with = [
        "@platforms//os:linux",
        "{cpu_constraint}",
    ],
    target_compatible_with = [
        "@platforms//os:linux",
        "{cpu_constraint}",
    ],
    toolchain = ":cc_toolchain",
    toolchain_type = "@bazel_tools//tools/cpp:toolchain_type",
)
