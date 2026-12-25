"""Lean formal models as Bazel build actions, linked into Go tests through rules_go `cdeps`.

The Lean toolchain's libc++.a, libc++abi.a and libunwind.a name pthread, rt and dl in LLVM
dependent-library sections. LLD, the linker of the Zig C toolchain, resolves each such name as a
library to search for, and Zig's sysroot holds no such files, so the link fails. `lean_runtime`
links copies with those sections retyped as plain data, and names the libraries in its link flags
instead. lakebuild refuses to retype an archive that names a library those flags do not.

Zig's C toolchain is the only one registered (MODULE.bazel), and it links ELF with LLD, which
resolves symbols across all archives of a link in any order, so the cycle between libInit.a and
libleanrt.a needs no linker group.

Lake runs from the target configuration's Lean toolchain, the one whose runtime archives the link
uses, so its objects match the target; an executor of another architecture cannot run it.
"""

load("@rules_cc//cc:find_cc_toolchain.bzl", "find_cc_toolchain", "use_cc_toolchain")
load("@rules_cc//cc/common:cc_common.bzl", "cc_common")
load("@rules_cc//cc/common:cc_info.bzl", "CcInfo")
load("//bazel/go:export_data.bzl", "go_export_data")
load("//bazel/tools:defs.bzl", "merge_data", "with_tools_test")

LakeLibraryInfo = provider(
    doc = "A Lean model's Lake build: what a planted fault of it builds from.",
    fields = {
        "model": "the model's manifest id",
        "package": "the Lake package's directory, from the execution root",
        "proofs": "the proofs file, from the package directory",
        "srcs": "depset of the files the build stages",
        "axioms_script": "the axioms script File, or None",
        "verdict": "the build's verdict File",
        "lake_dir": "the built .lake directory, relocatable, which a fault's build starts from",
    },
)

_LINK_LIBRARIES = ["pthread", "dl", "m", "rt"]

_STATIC = ["lib/lean/libInit.a", "lib/lean/libleanrt.a", "lib/libgmp.a", "lib/libuv.a"]

_RETYPED = ["lib/libc++.a", "lib/libc++abi.a", "lib/libunwind.a"]

_SH_TOOLCHAIN = "@bazel_tools//tools/sh:toolchain_type"

_ACTION_ENV = {"PATH": "/usr/bin:/bin"}

def _toolchain_file(files, suffix):
    for f in files:
        if f.short_path.endswith("/" + suffix):
            return f
    fail("the Lean toolchain holds no " + suffix)

def _libraries(ctx, archives):
    cc_toolchain = find_cc_toolchain(ctx)
    features = cc_common.configure_features(
        ctx = ctx,
        cc_toolchain = cc_toolchain,
        requested_features = ctx.features,
        unsupported_features = ctx.disabled_features,
    )
    return depset([
        cc_common.create_library_to_link(
            actions = ctx.actions,
            cc_toolchain = cc_toolchain,
            feature_configuration = features,
            static_library = archive,
        )
        for archive in archives
    ])

def _allow(args):
    for library in _LINK_LIBRARIES:
        args.add("--allow", library)

def _lean_runtime_impl(ctx):
    files = ctx.files.toolchain
    retyped = []
    for suffix in _RETYPED:
        source = _toolchain_file(files, suffix)
        copy = ctx.actions.declare_file(ctx.label.name + "/" + source.basename)
        args = ctx.actions.args()
        args.add("retype")
        _allow(args)
        args.add(source)
        args.add(copy)
        ctx.actions.run(
            executable = ctx.executable._lakebuild,
            arguments = [args],
            inputs = [source],
            outputs = [copy],
            env = _ACTION_ENV,
            mnemonic = "LeanRuntimeRetype",
            progress_message = "Retyping the dependent libraries of " + source.basename,
        )
        retyped.append(copy)
    headers = [f for f in files if "/include/lean/" in f.short_path and f.extension == "h"]
    lean_h = _toolchain_file(headers, "include/lean/lean.h")
    archives = [_toolchain_file(files, suffix) for suffix in _STATIC[:2]] + retyped + [_toolchain_file(files, suffix) for suffix in _STATIC[2:]]
    linker_input = cc_common.create_linker_input(
        owner = ctx.label,
        libraries = _libraries(ctx, archives),
        user_link_flags = ["-l" + library for library in _LINK_LIBRARIES],
    )
    return [
        DefaultInfo(files = depset(retyped)),
        CcInfo(
            compilation_context = cc_common.create_compilation_context(
                headers = depset(headers),
                system_includes = depset([lean_h.dirname.removesuffix("/lean")]),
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
    args.add("--lake", _toolchain_file(ctx.files._toolchain, "bin/lake"))
    args.add("--bash", ctx.toolchains[_SH_TOOLCHAIN].path)
    args.add("--package", package)
    args.add("--model", ctx.attr.model)
    args.add("--proofs", ctx.attr.proofs)
    args.add("--verdict", verdict)
    args.add("--lake-dir", lake_dir.path)
    _allow(args)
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
        env = _ACTION_ENV,
        mnemonic = "LakeBuild",
        progress_message = "Building the Lean model %s (%%{label})" % ctx.attr.model,
    )
    lean_libs = [_toolchain_file(ctx.files._toolchain, "lib/lean/lib%s.a" % lib) for lib in ctx.attr.lean_libs]
    linker_input = cc_common.create_linker_input(owner = ctx.label, libraries = _libraries(ctx, archives + lean_libs))
    own = CcInfo(linking_context = cc_common.create_linking_context(linker_inputs = depset([linker_input])))
    deps = [dep[CcInfo] for dep in ctx.attr.deps] + [ctx.attr._runtime[CcInfo]]
    return [
        DefaultInfo(files = depset([verdict] + archives + ([exe] if exe else []))),
        cc_common.merge_cc_infos(direct_cc_infos = [own], cc_infos = deps),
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
    doc = """A Lean model's Lake package, built in one cached action that writes `<name>.verdict.json`.

    srcs are every file the build reads, including those of another directory a lean_lib's srcDir
    names; each keeps its path from the checkout root. The action builds the proofs module and each
    lean_lib of archives, and fails, naming the theorems, when the build fails. A Go package with
    `import "C"` that names this target in its cdeps links the archives, in the order given, then
    lean_libs (the toolchain's Lean libraries the model imports beyond Init, such as Std), deps
    and the Lean runtime.
    """,
    attrs = {
        "srcs": attr.label_list(mandatory = True, allow_files = True),
        "package": attr.string(doc = "the Lake package's directory, this package's by default"),
        "model": attr.string(mandatory = True),
        "proofs": attr.string(mandatory = True),
        "axioms_script": attr.label(allow_single_file = True),
        "exe": attr.string(),
        "archives": attr.string_list(),
        "lean_libs": attr.string_list(),
        "deps": attr.label_list(providers = [CcInfo]),
        "_cc_toolchain": attr.label(default = "@rules_cc//cc:current_cc_toolchain"),
        "_lakebuild": attr.label(default = "//tools/models/cmd/lakebuild", executable = True, cfg = "exec"),
        "_runtime": attr.label(default = "//bazel/lean:runtime", providers = [CcInfo]),
        "_toolchain": attr.label(default = "//bazel/tools:lean_toolchain", allow_files = True),
    },
    fragments = ["cpp"],
    toolchains = use_cc_toolchain() + [_SH_TOOLCHAIN],
)

LakeFaultInfo = provider(
    doc = "A Lean planted fault's verdict.",
    fields = {"fault": "the fault's manifest name", "verdict": "the verdict File"},
)

def _lake_fault_action(ctx, command):
    library = ctx.attr.library[LakeLibraryInfo]
    fault = ctx.attr.fault or ctx.label.name
    verdict = ctx.actions.declare_file(ctx.label.name + ".verdict.json")
    git = ctx.attr._git[DefaultInfo]
    args = ctx.actions.args()
    args.add(command)
    args.add("--lake", _toolchain_file(ctx.files._toolchain, "bin/lake"))
    args.add("--bash", ctx.toolchains[_SH_TOOLCHAIN].path)
    args.add("--git", ctx.files._git[0])
    args.add("--library", library.verdict)
    args.add("--warm", library.lake_dir.path)
    args.add("--name", fault)
    args.add("--patch", ctx.file.patch)
    args.add("--violates", ctx.attr.violates)
    args.add("--theorem", ctx.attr.theorem)
    args.add("--verdict", verdict)
    args.add_all(library.srcs)
    inputs = [library.verdict, library.lake_dir, ctx.file.patch] + ([library.axioms_script] if library.axioms_script else [])
    ctx.actions.run(
        executable = ctx.executable._lakebuild,
        arguments = [args],
        inputs = depset(inputs, transitive = [library.srcs, depset(ctx.files._toolchain), git.files, git.default_runfiles.files]),
        outputs = [verdict],
        env = _ACTION_ENV,
        mnemonic = "LakeFault",
        progress_message = "Planting the Lean fault %s in %s (%%{label})" % (fault, library.model),
    )
    return fault, verdict

def _lake_fault_impl(ctx):
    fault, verdict = _lake_fault_action(ctx, "fault")
    return [DefaultInfo(files = depset([verdict])), LakeFaultInfo(fault = fault, verdict = verdict)]

def _lake_fault_control_impl(ctx):
    _, verdict = _lake_fault_action(ctx, "control-fault")
    return [DefaultInfo(files = depset([verdict]))]

_FAULT_ATTRS = {
    "library": attr.label(mandatory = True, providers = [LakeLibraryInfo]),
    "patch": attr.label(mandatory = True, allow_single_file = [".patch"]),
    "violates": attr.string(mandatory = True),
    "theorem": attr.string(mandatory = True),
    "fault": attr.string(doc = "the fault's manifest name, this target's name by default"),
    "_git": attr.label(default = "//bazel/tools:git", allow_files = True, cfg = "exec"),
    "_lakebuild": attr.label(default = "//tools/models/cmd/lakebuild", executable = True, cfg = "exec"),
    "_toolchain": attr.label(default = "//bazel/tools:lean_toolchain", allow_files = True),
}

lake_fault = rule(
    implementation = _lake_fault_impl,
    doc = """A Lean planted fault of a lake_library: one cached action that writes
    `<name>.verdict.json`, and fails naming the fault when the patched build does not catch it.

    The fault is caught when the patched build fails in theorem, or when it passes and theorem fails
    the library's own axioms script, whose unpatched baseline must pass.
    """,
    attrs = _FAULT_ATTRS,
    toolchains = [_SH_TOOLCHAIN],
)

lake_fault_control = rule(
    implementation = _lake_fault_control_impl,
    doc = """lake_fault's verdict for a fault the build does not catch, written without failing, so a
    control can show that the CI test reading it fails and names the fault.""",
    attrs = _FAULT_ATTRS,
    toolchains = [_SH_TOOLCHAIN],
)

def _rlocation(label):
    return "$(rlocationpath %s)" % label

def _lean_model_faults_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".json")
    report = {
        "model": ctx.attr.model,
        "legs": sorted(ctx.attr.legs),
        "lean_faults": sorted([fault[LakeFaultInfo].fault for fault in ctx.attr.lean_faults]),
        "go_faults": sorted(ctx.attr.go_faults),
    }
    ctx.actions.write(out, json.encode(report) + "\n")
    return [DefaultInfo(files = depset([out]))]

_lean_model_faults = rule(
    implementation = _lean_model_faults_impl,
    doc = "The legs and the fault names of a Lean model's Bazel targets, which `models validate` holds to the manifest.",
    attrs = {
        "model": attr.string(mandatory = True),
        "legs": attr.string_list(mandatory = True),
        "go_faults": attr.string_list(),
        "lean_faults": attr.label_list(providers = [LakeFaultInfo]),
    },
)

def lean_model_tests(name, model, legs, library, import_path, lean_faults = [], go_tests = {}, go_faults = {}, export_data = {}, controls = {}, data = [], tags = []):
    """One small test for each leg of a Lean model's ci depth, `<name>_<leg>`, running
    `tests/models/matrix-leg.sh run <models> <model>/<leg> ci` with MODELS_DECLARED, which names
    the build graph's Lean verdicts and Go test binaries, so the run compiles nothing and runs no
    lake. Every leg gets every declared verdict and binary; the manifest's leg decides what it runs.
    `<name>_faults` writes `<name>_faults.json`, the legs and the fault names of its targets, for
    //tests/models:formal_models_validate to hold to the manifest (MODELS_BAZEL_FAULTS).

    Args:
      name: the prefix of the tests.
      model: the model's manifest id.
      legs: the names of the manifest's depths.ci.legs.
      library: the model's lake_library.
      import_path: the import path of the Go package its go_tests test.
      lean_faults: its lake_fault targets, one for each Lean fault of the manifest.
      go_tests: {go_test name: the binary that runs it, a go_tagged_inner}.
      go_faults: {Go fault name: its binary from go_fault_binaries}; for a fault that patches only a
        file the tests read, {"baseline": go_test name, "files": {path: its patched copy}}.
      export_data: {environment variable: Go library}: each test gets the variable naming the
        go_export_data map of the library's compiled export data, so a test that reads export data
        need not run `go list -export`.
      controls: {suffix: {"leg": a leg, "lean_faults": [lake_fault_control targets], "expect": text}}:
        `<name>_<suffix>` runs the leg with the verdicts of lean_faults added, and passes only when the
        run fails and prints expect.
      data: what the run reads besides: the catalog's reads and the model's files.
      tags: added to each test's tags.
    """
    verdict = name + "_library_verdict"
    native.filegroup(name = verdict, srcs = [library], output_group = "verdict", testonly = True)
    declared = {
        "model": model,
        "lean_verdicts": [_rlocation(":" + verdict)] + [_rlocation(fault) for fault in lean_faults],
        "test2json": _rlocation("//bazel/go:test2json"),
        "go_tests": {test: {"binary": _rlocation(binary), "import_path": import_path} for test, binary in go_tests.items()},
        "go_faults": {},
    }
    declared_data = [":" + verdict, "//bazel/go:test2json"] + lean_faults + go_tests.values()
    for fault, given in go_faults.items():
        if type(given) == "string":
            declared["go_faults"][fault] = {"binary": _rlocation(given)}
            declared_data.append(given)
        else:
            declared["go_faults"][fault] = {
                "binary": _rlocation(go_tests[given["baseline"]]),
                "files": {path: _rlocation(copy) for path, copy in given["files"].items()},
            }
            declared_data += given["files"].values()
    _lean_model_faults(
        name = name + "_faults",
        go_faults = go_faults.keys(),
        lean_faults = lean_faults,
        legs = legs,
        model = model,
        visibility = ["//tests/models:__pkg__"],
    )
    env = {}
    for variable, library_label in export_data.items():
        exports = "%s_%s_exports" % (name, variable.lower())
        go_export_data(name = exports, dep = library_label, testonly = True)
        env[variable] = _rlocation(":" + exports)
        declared_data.append(":" + exports)
    runs = [(leg, leg, [], None) for leg in legs] + [(suffix, c["leg"], c["lean_faults"], c["expect"]) for suffix, c in controls.items()]
    for suffix, leg, extra, expect in runs:
        command = ["bash", "tests/models/matrix-leg.sh", "run", "$${TEST_SRCDIR}/_main/$(rootpath //tools/models/cmd/models)", "%s/%s" % (model, leg), "ci"]
        run_data, run_env = [], {}
        if expect:
            command = ["bash", "bazel/lean/expect-failure.sh"] + command
            run_data.append("//bazel/lean:expect-failure.sh")
            run_env["LEGION_EXPECT_FAILURE"] = expect
        this = dict(declared, lean_verdicts = declared["lean_verdicts"] + [_rlocation(fault) for fault in extra])
        with_tools_test(
            name = "%s_%s" % (name, suffix),
            size = "small",
            args = ["--"] + command,
            data = merge_data([], declared_data + extra + run_data + data + [
                "//bazel/go:test2json",
                "//tests/models:matrix-leg.sh",
                "//tools/models/cmd/models",
            ]),
            env = dict(env, MODELS_DECLARED = json.encode(this), **run_env),
            tags = ["block-network"] + [tag for tag in tags if tag != "block-network"],
            test = "//bazel/sh:checkout.sh",
            tools = ["git", "go_sdk", "jq", "source_tree"],
        )
