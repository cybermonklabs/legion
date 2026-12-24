"""Build the agent-session Lake project with the pinned Bazel Lean toolchain.

Each Lean module builds from its declared imports. The test runner links only
the session archive and checks every named test and checked-in fuzz input.
"""

load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tools_test")
load(":modules.bzl", "ENTRIES", "MODULES")

_PACKAGE = "//packages/daemon/internal/core/agentsession/lean"
_LINK_FLAG = _PACKAGE + ":link"
_LEANCORES = _PACKAGE + "/leancores"
_GO_TAGS = "@rules_go//go/config:tags"
_GC_GOOPTS = "@rules_go//go/config:gc_goopts"

# The compiler flag `go test -fuzz` builds every package with but a few of the runtime's
# (cmd/go's FuzzInstrumentFlags): the coverage counters and comparison hooks the fuzzing engine
# reads. rules_go builds no test for -fuzz, so a binary built without it fuzzes blind: Go warns
# that it "was not built with coverage instrumentation". Set through gc_goopts it reaches every
# package, the standard library and the runtime included, which go test leaves out; a test binary
# so built fuzzes with coverage guidance (README.md).
_FUZZ_GC_GOOPTS = ["-d=libfuzzer"]

# The entry registry and test runner use this same deadline.
_ENTRY_DEADLINE = 60

# The run targets' time limits, their TEST_TIMEOUT (compare.sh): the fresh-seed comparison's 20
# minutes under go test's 30, and the fuzz's 30 minutes, each with its setup.
_SEEDED_TIMEOUT = 1860
_FUZZ_TIMEOUT = 2100

# The fixed-seed test compares all 600 seeds from 9756, replays the corpus,
# then requires the planted difference at seed 9756.
_FIXED_SEED_DEADLINE = 60

LeanModuleInfo = provider(
    doc = "A module of the Lake project and what a build of a module that imports it reads.",
    fields = {
        "c": "The module's C file.",
        "files": "depset: the build files of the module and of every module it imports.",
        "srcs": "depset: the sources of the module and of every module it imports.",
    },
)

def _toolchain_files(ctx, keep):
    return [f for f in ctx.attr.toolchain[DefaultInfo].files.to_list() if keep(f.path)]

def _toolchain_file(files, suffix):
    for f in files:
        if f.path.endswith(suffix):
            return f
    fail("the Lean toolchain holds no file ending %s" % suffix)

def _lake_settings_reset_impl(_settings, _attr):
    return {
        _GC_GOOPTS: [],
        _GO_TAGS: [],
        _LINK_FLAG: Label(_PACKAGE + ":no_link"),
    }

# The Lean build reads no Go setting. The test holds the modules in the build's configuration, and
# the binaries reach an archive through :link in lean_go_tests' configuration; with the settings
# reset, the two are one configuration, so one action builds each module and each archive.
_lake_settings_reset = transition(
    implementation = _lake_settings_reset_impl,
    inputs = [],
    outputs = [_GC_GOOPTS, _GO_TAGS, _LINK_FLAG],
)

_TRANSITION_ALLOWLIST = attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist")

def _lean_module_impl(ctx):
    path = ctx.attr.module.replace(".", "/")
    lib = [ctx.actions.declare_file(".lake/build/lib/lean/%s.%s" % (path, ext)) for ext in ["olean", "olean.hash", "ilean", "ilean.hash", "trace"]]
    ir = [ctx.actions.declare_file(".lake/build/ir/%s.%s" % (path, ext)) for ext in ["c", "c.hash", "setup.json"]]
    outputs = lib + ir
    out = lib[0].path[:-len("/lib/lean/%s.olean" % path)]
    imports = [dep[LeanModuleInfo] for dep in ctx.attr.deps]
    srcs = depset([ctx.file.src], transitive = [i.srcs for i in imports])
    files = depset(transitive = [i.files for i in imports])
    project = [ctx.file.lakefile, ctx.file.lean_toolchain_file]
    args = ctx.actions.args()
    args.add("--module", ctx.attr.module)
    args.add("--package", ctx.label.package)
    args.add("--lake", ctx.file.lake)
    args.add("--row", ctx.file.lean_row)
    args.add("--out", out)
    args.add("--")
    args.add_all(project)
    args.add_all(srcs)
    args.add("--")
    args.add_all(files)
    ctx.actions.run(
        executable = ctx.executable._script,
        arguments = [args],
        inputs = depset(
            project + [ctx.file.lake, ctx.file.lean_row],
            transitive = [srcs, files, depset(_toolchain_files(ctx, lambda p: "/src/" not in p and "/share/" not in p))],
        ),
        outputs = outputs,
        mnemonic = "LakeModule",
        progress_message = "lake build %s" % ctx.attr.module,
        # The toolchain is a declared input and the project has no dependency: lake reads nothing
        # from the network, and this holds it to that.
        execution_requirements = {"block-network": ""},
        # bash and the coreutils of the machine, as a genrule's shell has them.
        use_default_shell_env = True,
    )
    all_files = depset(outputs, transitive = [files])
    return [
        DefaultInfo(
            files = depset(outputs),
            runfiles = ctx.runfiles(transitive_files = depset(project, transitive = [srcs, all_files])),
        ),
        LeanModuleInfo(c = ir[0], files = all_files, srcs = srcs),
    ]

lean_module = rule(
    implementation = _lean_module_impl,
    cfg = _lake_settings_reset,
    doc = "One module of the Lake project, built by lake build over its imports' builds (lean-module.sh).",
    attrs = {
        "deps": attr.label_list(providers = [LeanModuleInfo], doc = "The modules of the project it imports."),
        "lake": attr.label(allow_single_file = True, mandatory = True),
        "lakefile": attr.label(allow_single_file = True, mandatory = True),
        "lean_row": attr.label(allow_single_file = True, mandatory = True, doc = "The toolchain repository's ci_tools_row.txt, the release lean-toolchain must name."),
        "lean_toolchain_file": attr.label(allow_single_file = True, mandatory = True, doc = "The project's lean-toolchain."),
        "module": attr.string(mandatory = True),
        "src": attr.label(allow_single_file = [".lean"], mandatory = True),
        "toolchain": attr.label(mandatory = True, doc = "Every file of the Lean toolchain."),
        "_allowlist_function_transition": _TRANSITION_ALLOWLIST,
        "_script": attr.label(default = Label(_PACKAGE + ":lean-module.sh"), executable = True, cfg = "exec", allow_single_file = True),
    },
    provides = [LeanModuleInfo],
)

LeanObjectsInfo = provider(
    doc = "The objects of a module and of every module it imports.",
    fields = {"objects": "depset of .o files"},
)

def _lean_object_aspect_impl(target, ctx):
    c = target[LeanModuleInfo].c
    toolchain = ctx.rule.attr.toolchain[DefaultInfo].files.to_list()
    clang = _toolchain_file(toolchain, "/bin/clang")
    root = clang.dirname[:-len("/bin")]
    obj = ctx.actions.declare_file(c.basename[:-len(".c")] + ".o", sibling = c)

    # The compile Lake's archive facet runs for each module (its trace of `<module>.c.o.export`):
    # the toolchain's clang, its headers and sysroot.
    ctx.actions.run(
        executable = clang,
        arguments = [
            "-c",
            "-o",
            obj.path,
            c.path,
            "-I",
            root + "/include",
            "-fstack-clash-protection",
            "-ffp-contract=off",
            "-fdata-sections",
            "-ffunction-sections",
            "-fPIC",
            "-fvisibility=hidden",
            "-Wno-unused-command-line-argument",
            "--sysroot",
            root,
            "-nostdinc",
            "-isystem",
            root + "/include/clang",
            "-O3",
            "-DNDEBUG",
            "-DLEAN_EXPORTING",
        ],
        inputs = depset([c], transitive = [depset([f for f in toolchain if "/include/" in f.path or (f.dirname.endswith("/lib") and ".so" in f.basename)])]),
        outputs = [obj],
        mnemonic = "LeanObject",
        progress_message = "Compiling the C of %s" % ctx.rule.attr.module,
    )
    return [LeanObjectsInfo(objects = depset([obj], transitive = [dep[LeanObjectsInfo].objects for dep in ctx.rule.attr.deps]))]

_lean_object_aspect = aspect(
    implementation = _lean_object_aspect_impl,
    attr_aspects = ["deps"],
    required_providers = [LeanModuleInfo],
)

def _lean_archive_impl(ctx):
    archive = ctx.actions.declare_file(ctx.label.name + ".a")
    llvm_ar = _toolchain_file(ctx.attr.toolchain[DefaultInfo].files.to_list(), "/bin/llvm-ar")
    objects = ctx.attr.module[LeanObjectsInfo].objects
    args = ctx.actions.args()
    args.add("rcs", archive)
    args.add_all(objects)
    args.use_param_file("@%s", use_always = True)
    ctx.actions.run(
        executable = llvm_ar,
        arguments = [args],
        inputs = objects,
        outputs = [archive],
        mnemonic = "LeanArchive",
        progress_message = "Archiving %{label}",
    )
    return [DefaultInfo(files = depset([archive]))]

lean_archive = rule(
    implementation = _lean_archive_impl,
    cfg = _lake_settings_reset,
    doc = "The static archive of a module and every module it imports, as Lake's archive facet writes it.",
    attrs = {
        "module": attr.label(providers = [LeanModuleInfo], aspects = [_lean_object_aspect], mandatory = True),
        "toolchain": attr.label(mandatory = True, doc = "Every file of the Lean toolchain."),
        "_allowlist_function_transition": _TRANSITION_ALLOWLIST,
    },
)

def _lean_link_impl(ctx):
    files = ctx.attr.toolchain[DefaultInfo].files.to_list()
    include = _toolchain_file(files, "/include/lean/lean.h").dirname[:-len("/lean")]
    headers = [f for f in files if f.path.startswith(include + "/lean/")]
    group = [ctx.file.archive] + [_toolchain_file(files, "/lib/lean/" + name) for name in ["libInit.a", "libleanrt.a"]]
    runtime = [_toolchain_file(files, "/lib/" + name) for name in ["libc++.a", "libc++abi.a", "libgmp.a", "libuv.a"]]
    # Lean's C++ archives name pthread and rt in ELF .deplibs. Zig resolves
    # explicit -l flags to files but does not forward -L to LLD for those
    # embedded requests. Give LLD a search path containing only those two
    # declared SDK libraries, without replacing Zig's libc or C++ link setup.
    glibc = [_toolchain_file(files, "/lib/glibc/" + name) for name in ["libpthread.so", "librt.so"]]
    autolink = []
    for source in glibc:
        lib = ctx.actions.declare_file(ctx.label.name + "_autolink/" + source.basename)
        ctx.actions.symlink(output = lib, target_file = source)
        autolink.append(lib)
    search = ctx.actions.declare_file(ctx.label.name + "_autolink.ld")
    ctx.actions.write(search, 'SEARCH_DIR("%s")\n' % autolink[0].dirname)

    # The static C++ runtime by its file: with -lc++ the linker takes the toolchain's libc++.so,
    # and the binary does not start (README.md). -static-libstdc++ is how rules_go is told to drop
    # the -lstdc++ of the C toolchain's link flags (rules_go's cgo_configure, #2545), which would
    # otherwise answer libleanrt's hidden references to the C++ runtime from libstdc++.so, and gold
    # refuses a hidden symbol a shared library defines.
    flags = ["-static-libstdc++", "-Wl,-T," + search.path, "-Wl,--start-group"] + [f.path for f in group] + ["-Wl,--end-group"] + [f.path for f in runtime] + ["-lpthread", "-ldl", "-lm", "-lrt"]
    return [CcInfo(
        compilation_context = cc_common.create_compilation_context(
            headers = depset(headers),
            system_includes = depset([include]),
        ),
        linking_context = cc_common.create_linking_context(
            linker_inputs = depset([cc_common.create_linker_input(
                owner = ctx.label,
                user_link_flags = depset(flags),
                additional_inputs = depset(group + runtime + glibc + autolink + [search]),
            )]),
        ),
    )]

lean_link = rule(
    implementation = _lean_link_impl,
    doc = "A Lake archive and the Lean runtime it calls, as the cdeps of a Go package that links Lean.",
    attrs = {
        "archive": attr.label(allow_single_file = [".a"], mandatory = True),
        "toolchain": attr.label(mandatory = True, doc = "Every file of the Lean toolchain."),
    },
    provides = [CcInfo],
)

def _lean_go_transition_impl(_settings, attr):
    return {
        _GC_GOOPTS: attr.gc_goopts,
        _GO_TAGS: ["leancopy"],
        _LINK_FLAG: attr.link,
    }

_lean_go_transition = transition(
    implementation = _lean_go_transition_impl,
    inputs = [],
    outputs = [_GC_GOOPTS, _GO_TAGS, _LINK_FLAG],
)

_LEAN_GO_ATTRS = {
    "gc_goopts": attr.string_list(doc = "The compiler flags of every package the binaries build."),
    "link": attr.string(mandatory = True, doc = "The lean_link the binaries link, as a label."),
    "_allowlist_function_transition": _TRANSITION_ALLOWLIST,
}

# entry-test.sh runs each binary with Go test flags from its package directory, so it needs the Go
# test binary itself: a public go_test runs its `_inner` binary through one of these wrappers.
_TEST_WRAPPERS = ["bazel/sh/deadline.sh", "bazel/go/wrapper.sh", "bazel/tools/with-tools.sh", "bazel/go/service-test-run.sh"]

def _go_test_executable(target):
    executable = target[DefaultInfo].files_to_run.executable
    if executable == None:
        fail("%s is not an executable" % target.label)
    wrappers = [f.short_path for f in target[DefaultInfo].default_runfiles.files.to_list() if f.short_path in _TEST_WRAPPERS]
    if wrappers:
        fail("%s is a wrapper (%s in its runfiles), not the Go test binary entry-test.sh runs with test flags: name its _inner" % (target.label, ", ".join(wrappers)))
    return executable

def _lean_go_tests_impl(ctx):
    executables = []
    runfiles = ctx.runfiles()
    for test in ctx.attr.tests:
        executable = _go_test_executable(test)
        executables.append(executable)
        runfiles = runfiles.merge(ctx.runfiles([executable])).merge(test[DefaultInfo].default_runfiles)
    return [DefaultInfo(files = depset(executables), runfiles = runfiles)]

lean_go_tests = rule(
    implementation = _lean_go_tests_impl,
    doc = "Go test binaries built with the tag leancopy and the label_flag :link set to `link`, with their runfiles.",
    attrs = dict(
        _LEAN_GO_ATTRS,
        tests = attr.label_list(cfg = _lean_go_transition, mandatory = True),
    ),
)

def _lean_fuzz_binary_impl(ctx):
    executable = _go_test_executable(ctx.attr.test[0])

    # Under a path of this target's own: the binary has the short path of the uninstrumented one
    # lean_go_tests builds, and a test that holds both would hold two files at one runfiles path.
    # Its data are that one's too, which the test's runfiles hold.
    binary = ctx.actions.declare_file("%s/%s" % (ctx.label.name, executable.basename))
    ctx.actions.symlink(output = binary, target_file = executable, is_executable = True)
    return [DefaultInfo(files = depset([binary]), runfiles = ctx.runfiles([binary]))]

lean_fuzz_binary = rule(
    implementation = _lean_fuzz_binary_impl,
    doc = "One Go test binary as lean_go_tests builds it, under this target's name, to fuzz with gc_goopts.",
    attrs = dict(
        _LEAN_GO_ATTRS,
        test = attr.label(cfg = _lean_go_transition, mandatory = True),
    ),
)

def _entry_tests(name, entry, modules, archive, go_tests, compare_test):
    """Build the linked entry tests and the comparison binaries."""
    lean_archive(
        name = name + "_archive",
        module = ":" + archive,
        toolchain = "//bazel/tools:lean_toolchain",
    )
    lean_link(
        name = name + "_link",
        archive = ":%s_archive" % name,
        toolchain = "//bazel/tools:lean_toolchain",
        visibility = ["//packages/daemon:__subpackages__"],
    )
    link = str(native.package_relative_label(":%s_link" % name))
    lean_go_tests(
        name = name + "_go_tests",
        link = link,
        testonly = True,
        tests = go_tests,
    )
    lean_go_tests(
        name = name + "_compare_go_tests",
        link = link,
        testonly = True,
        tests = [compare_test],
    )
    fuzz_binary = name + "_fuzz_binary"
    lean_fuzz_binary(
        name = fuzz_binary,
        gc_goopts = _FUZZ_GC_GOOPTS,
        link = link,
        tags = ["manual"],
        testonly = True,
        test = compare_test,
    )

    # The archive the binaries link as well as the modules: the binaries reach it through :link,
    # which `bazel query` does not follow, so without it a change to a module only the archive
    # imports would select no test of the entry.
    linked = [":%s_archive" % name] + native.glob(["replay/step-agentsession/*"], allow_empty = True)
    _runner(name + "_test", ["entry", str(_ENTRY_DEADLINE)], entry, linked + [":" + module for module in modules], name + "_go_tests", _ENTRY_DEADLINE)
    go_binary = name + "_compare_go_tests"
    _runner(
        name + "_fixed_seed_test",
        # Bazel expands $, so double the regex pattern's anchor.
        ["fixed-seed", "9756", "600", "^TestStepAgreesWithLean$$"],
        entry,
        linked,
        go_binary,
        _FIXED_SEED_DEADLINE,
    )
    _compare(name + "_seeded_compare", ["seeded"], entry, linked, go_binary, None, _SEEDED_TIMEOUT)
    _compare(name + "_fuzz_compare", ["fuzz"], entry, linked, go_binary, fuzz_binary, _FUZZ_TIMEOUT)

def _runner_attributes(mode_args, entry, data, go_tests, fuzz_binary):
    """The args, env and data with which entry-test.sh runs: lean, lake, go (its test2json) and
    leancores, and the coverage-instrumented fuzz binary in FUZZ_BINARY."""
    args = list(mode_args)
    env = {"LEANCORES": "$(rlocationpath %s)" % _LEANCORES}
    args.append("$(rlocationpath %s)" % entry)
    args.append("$(rlocationpaths :%s)" % go_tests)
    data = data + [entry, ":" + go_tests]
    if fuzz_binary:
        env["FUZZ_BINARY"] = "$(rlocationpath :%s)" % fuzz_binary
        data = data + [":" + fuzz_binary]
    data = data + [
        "lakefile.lean",
        "lean-toolchain",
        "//:bazel_pins",
        _LEANCORES,
    ]
    return args, env, data

_TOOLS = [
    "go",
    "lean",
    "tar",
]

def _runner(name, mode_args, entry, data, go_tests, deadline):
    """A test that runs entry-test.sh under with-tools.sh without the instrumented fuzzer."""
    args, env, data = _runner_attributes(mode_args, entry, data, go_tests, None)
    with_tools_test(
        name = name,
        test = ":entry-test.sh",
        tools = _TOOLS,
        args = args,
        data = data,
        env = env,
        size = "small",
        deadline = deadline,
    )

def _compare(name, mode_args, entry, data, go_tests, fuzz_binary, timeout):
    """A run target (`bazel run`) that runs entry-test.sh under with-tools.sh as _runner's test
    does, through compare.sh, which gives it the variables Bazel gives a test, its TEST_TIMEOUT the
    timeout here."""
    args, env, data = _runner_attributes(mode_args, entry, data, go_tests, fuzz_binary)
    declared = tool_attributes(_TOOLS)
    env.update(declared.env)
    env.update(
        LEANCOMPARE_TARGET = name,
        LEANCOMPARE_TIMEOUT = str(timeout),
        LEGION_WRAPPED_TEST = "$(rlocationpath :entry-test.sh)",
    )
    sh_binary(
        name = name,
        testonly = True,
        srcs = ["compare.sh"],
        args = args,
        data = merge_data(merge_data([":entry-test.sh", "//bazel/sh:deadline.sh", "//bazel/tools:with-tools.sh"], data), declared.data),
        env = env,
    )

def lean_cores(go_tests, compare_test):
    """Declare the session Lake modules and their Go comparisons."""
    for module, imports in MODULES.items():
        lean_module(
            name = module,
            src = module.replace(".", "/") + ".lean",
            module = module,
            deps = [":" + i for i in imports],
            lake = "//bazel/tools:lake",
            lakefile = "lakefile.lean",
            lean_row = "//bazel/tools:lean_row",
            lean_toolchain_file = "lean-toolchain",
            toolchain = "//bazel/tools:lean_toolchain",
        )

    entry = ENTRIES["step-agentsession"]
    if compare_test not in go_tests or native.package_relative_label(compare_test).package != entry["fuzz_package"]:
        fail("step-agentsession must run its declared fuzzer's package in the entry and comparison tests")
    _entry_tests("step_agentsession", "entries/step-agentsession.json", entry["modules"], entry["archive"], go_tests, compare_test)
