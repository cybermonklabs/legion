"""Lean formal models as Bazel build actions.

`lake_library` builds a model's Lake package with //tools/models/cmd/lakebuild in one cached
action. The action writes `<name>.verdict.json`, which records the build's verdict, the axioms
script's output and the sha256 of every input, and it declares each named lean_lib's static
archive. The target gives CcInfo: those archives, the Lean runtime's archives and the Lean C
headers, so a Go package's `import "C"` reaches the model through rules_go's `cdeps`.

The Lean toolchain's C++ runtime archives name pthread, rt and dl in dependent-library sections,
which LLD, the Zig C toolchain's linker, resolves as libraries to search for and fails to find in
Zig's sysroot. `lean_runtime` links copies with those sections retyped as plain data; the link
flags name the libraries instead.
"""

load("@rules_cc//cc:find_cc_toolchain.bzl", "find_cc_toolchain", "use_cc_toolchain")
load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/common:cc_info.bzl", "CcInfo")

LakeLibraryInfo = provider(
    doc = "A Lean model's Lake build: what a planted fault of it builds from.",
    fields = {
        "model": "the model's manifest id",
        "package": "the Lake package's directory, from the execution root",
        "proofs": "the proofs file, from the package directory",
        "srcs": "depset of the files the build copies",
        "axioms_script": "the axioms script File, or None",
        "verdict": "the build's verdict File",
        "lake_dir": "the built .lake directory, which warms a fault's build",
    },
)

_LINK_FLAGS = ["-lpthread", "-ldl", "-lm", "-lrt"]

_STATIC = ["lib/lean/libInit.a", "lib/lean/libleanrt.a", "lib/libgmp.a", "lib/libuv.a"]

_RETYPED = ["lib/libc++.a", "lib/libc++abi.a", "lib/libunwind.a"]

def _toolchain_file(files, suffix):
    for f in files:
        if f.short_path.endswith("/" + suffix):
            return f
    fail("the Lean toolchain holds no " + suffix)

def _library(ctx, cc_toolchain, features, archive):
    return cc_common.create_library_to_link(
        actions = ctx.actions,
        cc_toolchain = cc_toolchain,
        feature_configuration = features,
        static_library = archive,
    )

def _features(ctx, cc_toolchain):
    return cc_common.configure_features(
        ctx = ctx,
        cc_toolchain = cc_toolchain,
        requested_features = ctx.features,
        unsupported_features = ctx.disabled_features,
    )

def _lean_runtime_impl(ctx):
    files = ctx.files.toolchain
    retyped = []
    for suffix in _RETYPED:
        source = _toolchain_file(files, suffix)
        copy = ctx.actions.declare_file(ctx.label.name + "/" + source.basename)
        ctx.actions.run(
            executable = ctx.executable._lakebuild,
            arguments = ["retype", source.path, copy.path],
            inputs = [source],
            outputs = [copy],
            mnemonic = "LeanRuntimeRetype",
            progress_message = "Retyping the dependent libraries of " + source.basename,
        )
        retyped.append(copy)
    headers = [f for f in files if "/include/lean/" in f.short_path and f.extension == "h"]
    lean_h = _toolchain_file(headers, "include/lean/lean.h")
    include = lean_h.dirname[:-len("/lean")]
    cc_toolchain = find_cc_toolchain(ctx)
    features = _features(ctx, cc_toolchain)
    archives = [_toolchain_file(files, suffix) for suffix in _STATIC[:2]] + retyped + [_toolchain_file(files, suffix) for suffix in _STATIC[2:]]
    linker_input = cc_common.create_linker_input(
        owner = ctx.label,
        libraries = depset([_library(ctx, cc_toolchain, features, archive) for archive in archives]),
        user_link_flags = _LINK_FLAGS,
    )
    return [
        DefaultInfo(files = depset(retyped)),
        CcInfo(
            compilation_context = cc_common.create_compilation_context(
                headers = depset(headers),
                system_includes = depset([include]),
            ),
            linking_context = cc_common.create_linking_context(linker_inputs = depset([linker_input])),
        ),
    ]

lean_runtime = rule(
    implementation = _lean_runtime_impl,
    doc = "The Lean runtime a Go link of a Lean model needs: headers, archives and link flags.",
    attrs = {
        "toolchain": attr.label(mandatory = True, allow_files = True),
        "_cc_toolchain": attr.label(default = "@rules_cc//cc:current_cc_toolchain"),
        "_lakebuild": attr.label(default = "//tools/models/cmd/lakebuild", executable = True, cfg = "exec"),
    },
    fragments = ["cpp"],
    toolchains = use_cc_toolchain(),
)

def _lake_library_impl(ctx):
    package = ctx.attr.package or ctx.label.package
    verdict = ctx.actions.declare_file(ctx.label.name + ".verdict.json")
    lake_dir = ctx.actions.declare_directory(ctx.label.name + "_lake/lake")
    archives = [ctx.actions.declare_file("%s_lake/lib%s.a" % (ctx.label.name, lib)) for lib in ctx.attr.archives]
    outputs = [verdict, lake_dir] + archives
    args = ctx.actions.args()
    args.add("build")
    lake = _toolchain_file(ctx.files._toolchain, "bin/lake")
    args.add("--lake", lake)
    args.add("--package", package)
    args.add("--model", ctx.attr.model)
    args.add("--proofs", ctx.attr.proofs)
    args.add("--verdict", verdict)
    args.add("--lake-dir", lake_dir.path)
    inputs = list(ctx.files.srcs)
    if ctx.file.axioms_script:
        args.add("--axioms-script", ctx.file.axioms_script)
        inputs.append(ctx.file.axioms_script)
    for lib, archive in zip(ctx.attr.archives, archives):
        args.add("--archive", "%s=%s" % (lib, archive.path))
    exe = None
    if ctx.attr.exe:
        exe = ctx.actions.declare_file("%s_lake/%s" % (ctx.label.name, ctx.attr.exe))
        outputs.append(exe)
        args.add("--exe", "%s=%s" % (ctx.attr.exe, exe.path))
    args.add_all(ctx.files.srcs)
    ctx.actions.run(
        executable = ctx.executable._lakebuild,
        arguments = [args],
        inputs = depset(inputs, transitive = [depset(ctx.files._toolchain)]),
        outputs = outputs,
        mnemonic = "LakeBuild",
        progress_message = "Building the Lean model %s (%%{label})" % ctx.attr.model,
        use_default_shell_env = True,
    )
    cc_toolchain = find_cc_toolchain(ctx)
    features = _features(ctx, cc_toolchain)
    linker_input = cc_common.create_linker_input(
        owner = ctx.label,
        libraries = depset([_library(ctx, cc_toolchain, features, archive) for archive in archives]),
    )
    own = CcInfo(linking_context = cc_common.create_linking_context(linker_inputs = depset([linker_input])))
    return [
        DefaultInfo(files = depset([verdict] + archives + ([exe] if exe else []))),
        cc_common.merge_cc_infos(direct_cc_infos = [own], cc_infos = [ctx.attr._runtime[CcInfo]]),
        OutputGroupInfo(verdict = depset([verdict]), lake_dir = depset([lake_dir]), exe = depset([exe] if exe else [])),
        LakeLibraryInfo(
            model = ctx.attr.model,
            package = package,
            proofs = ctx.attr.proofs,
            srcs = depset(ctx.files.srcs),
            axioms_script = ctx.file.axioms_script,
            verdict = verdict,
            lake_dir = lake_dir,
        ),
    ]

lake_library = rule(
    implementation = _lake_library_impl,
    doc = """A Lean model's Lake package, built in one cached action.

    srcs are every file the build reads, including those of other directories a lean_lib's srcDir
    names; each keeps its path from the checkout root. The action fails when the build fails and
    names the theorems its errors fall in. archives names the lean_libs whose static archives the
    target links, in dependency order.
    """,
    attrs = {
        "srcs": attr.label_list(mandatory = True, allow_files = True),
        "package": attr.string(doc = "the Lake package's directory, this package's by default"),
        "model": attr.string(mandatory = True),
        "proofs": attr.string(mandatory = True),
        "axioms_script": attr.label(allow_single_file = True),
        "exe": attr.string(),
        "archives": attr.string_list(),
        "_cc_toolchain": attr.label(default = "@rules_cc//cc:current_cc_toolchain"),
        "_lakebuild": attr.label(default = "//tools/models/cmd/lakebuild", executable = True, cfg = "exec"),
        "_runtime": attr.label(default = "//bazel/lean:runtime", providers = [CcInfo]),
        "_toolchain": attr.label(default = "//bazel/tools:lean_toolchain", allow_files = True, cfg = "exec"),
    },
    fragments = ["cpp"],
    toolchains = use_cc_toolchain(),
)
