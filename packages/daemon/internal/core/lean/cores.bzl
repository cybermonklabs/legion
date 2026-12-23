"""The Bazel targets of the daemon cores' Lean copies (README.md), each built with the Lean toolchain
MODULE.bazel declares (//bazel/tools:lean_toolchain): no elan and no network.

modules.bzl, which leancores writes from the Lean files' imports and the entry files, names every
module and what each entry builds; no BUILD line names a module. lean_cores declares:
- a lean_module target for each module of Cores, named after it (`Cores.Workflow.Step`): a
  LakeModule action (lean-module.sh), `lake build <module>` in a project of the action's own that
  holds the module's source, its imports' sources and their builds, so Lake builds that module
  alone. Bazel's action cache, and the remote cache, then rebuild a changed module and the modules
  that import it, and nothing else. A module that does not build, a proof among them, and a
  `#guard_msgs in #print axioms` line that prints another axiom fail its action; Bazel keeps no
  output of a failed action, so no cache serves a failure.
- for each step entry entries/<id>.json, these, named after the id with each - as _
  (step-workflow is step_workflow):
  - `<id>_archive` (lean_archive): the static archive of the entry's lean.archive and every module
    it imports, each module's C compiled once (_lean_object_aspect), as Lake's archive facet
    writes it;
  - `<id>_link` (lean_link): that archive and the toolchain's Lean runtime as a cc library: the
    include directory of lean.h, and the archive, libInit and libleanrt in one linker group with
    the static C++ runtime, gmp and libuv after it, as README.md's CGO_LDFLAGS link them;
  - `<id>_go_tests` (lean_go_tests): the entry's go_test targets, the ones Gazelle writes for its
    go.packages, built with the Go tag leancopy and with the label_flag :link set to `<id>_link`.
    Each Go package that links Lean takes :link as cdeps, so the binaries link the entry's
    archive; anywhere else :link is the empty :no_link, and a build without the tag reads no Lean;
  - `<id>_test` (entry-test.sh entry): the binaries' run, with lean and lake first on PATH, in a
    writable copy of their runfiles beside a copy of the project that holds the source and the
    build of each of the entry's modules and nothing else, where each TestLean_ test's own
    `lake build` finds every module it names built, so no test builds Lean (leancores refuses an
    entry whose theorem or fault names a module its lean.modules does not reach);
    every test the entry names and its checked-in fuzz corpus held to a pass, the binaries'
    packages to the entry's go.packages, and the run to the entry's limit, its deadline;
  - `<id>_fixed_seed_test`: extra fixed seeds and a control that must report a planted difference;
  - `<id>_seeded_compare` and `<id>_fuzz_compare`: explicit run targets for fresh inputs, with a
    result line and saved failures (README.md).
- `harness_archive`, `harness_link`, `harness_go_tests` and `harness_test`, the same for the harness
  every copy links (entries/harness/harness.json).
- `models_test`: every model entry's modules (entries/models/<id>.json) built, and no model entry
  at all a failure, as UNKNOWN.
"""

load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:defs.bzl", "go_case_cap")
load("//bazel/sh:defs.bzl", "deadline_test")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tools_test")
load(":modules.bzl", "ENTRIES", "HARNESS", "MODELS", "MODULES")

_LINK_FLAG = "//packages/daemon/internal/core/lean:link"
_GO_TAGS = "@rules_go//go/config:tags"
_GC_GOOPTS = "@rules_go//go/config:gc_goopts"

# The compiler flag `go test -fuzz` builds every package with but a few of the runtime's
# (cmd/go's FuzzInstrumentFlags): the coverage counters and comparison hooks the fuzzing engine
# reads. rules_go builds no test for -fuzz, so a binary built without it fuzzes blind: Go warns
# that it "was not built with coverage instrumentation". Set through gc_goopts it reaches every
# package, the standard library and the runtime included, which go test leaves out; a test binary
# so built fuzzes with coverage guidance (README.md).
_FUZZ_GC_GOOPTS = ["-d=libfuzzer"]

# The deadline of a step entry's test and of the harness's, in seconds (deadline_test: the deadline
# tag the CI legs read, and deadline.sh around the run): entry-test.sh holds each entry's limit
# equal to it.
_ENTRY_DEADLINE = 300

# The run targets' time limits, their TEST_TIMEOUT (compare.sh): the fresh-seed comparison's 20
# minutes under go test's 30, and the fuzz's 30 minutes, each with its setup.
_SEEDED_TIMEOUT = 1860
_FUZZ_TIMEOUT = 2100

# Each step entry's fixed-seed test (<id>_fixed_seed_test): `count` seeds from `base`, which follow
# the seeds its entry test compares (the Go tests' stepSeedBase and wfSeedBase, 6532, and their
# counts, 1024 and 48), and `test`, the Go test whose seed comparison its control runs with one
# difference planted (LEANCOMPARE_PLANT=1). The counts keep each test inside its deadline,
# _FIXED_SEED_DEADLINE (Bazel's moderate timeout), on CI's hosted arm64 runner, the slowest machine
# that runs it, where a seed takes 2.2 times as long as on a 16-CPU arm64 build pod for
# step-workflow (1024 seeds: 14.2 s there, 6.4 s on the pod) and 4.1 times for step-daemon (48
# seeds and the fixed cases: 10.3 s there, 2.5 s on the pod). On that pod step-workflow took 68 s at
# 12000 seeds, about 150 s on CI's runner, and step-daemon 51 s at 900, about 209 s there (1600
# seeds took 72 s, about 295 s there). close-wait's entry test compares 20000 generated facts from
# 6532 (record/leancopy's genSeedBase and genSeedCount), and that whole test, its fixed cases
# included, took 65 s on such a pod, so 10000 more seeds stay well inside the deadline even at
# step-daemon's 4.1 times there.
#
# A run target's finding becomes a fixed seed by a pull request: a failing seed <n> (the run's
# `difference at seed <n>` lines, failures.txt, or a fuzz run's kept input, which holds the seed)
# goes in the file <fuzz package>/testdata/fuzz/<fuzz target>/seed-<n> (the entry's go.fuzz),
# holding the two lines `go test fuzz v1` and `uint64(<n>)`. The fuzz target compares that seed as
# the fresh-seed comparison does, and a Go test binary runs its fuzz targets' corpus whenever it runs
# without -test.fuzz, so the fixed-seed test and the entry test run it from then on. Where the package
# has no testdata directory yet, `bazel run //:gazelle` adds it to its go_test's data.
_FIXED_SEEDS = {
    "close-wait": struct(base = 26532, count = 10000, test = "^TestCloseWaitAgreesWithLean$/^generated$"),
    "step-daemon": struct(base = 6580, count = 900, test = "^TestWorkflowStepAgreesWithLean$"),
    "step-workflow": struct(base = 7556, count = 12000, test = "^TestStepAgreesWithLean$/^seeds$"),
}
_FIXED_SEED_DEADLINE = 300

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
        _LINK_FLAG: Label("//packages/daemon/internal/core/lean:no_link"),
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
        "_script": attr.label(default = Label("//packages/daemon/internal/core/lean:lean-module.sh"), executable = True, cfg = "exec", allow_single_file = True),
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

    # The static C++ runtime by its file: with -lc++ the linker takes the toolchain's libc++.so,
    # and the binary does not start (README.md). -static-libstdc++ is how rules_go is told to drop
    # the -lstdc++ of the C toolchain's link flags (rules_go's cgo_configure, #2545), which would
    # otherwise answer libleanrt's hidden references to the C++ runtime from libstdc++.so, and gold
    # refuses a hidden symbol a shared library defines.
    flags = ["-static-libstdc++", "-Wl,--start-group"] + [f.path for f in group] + ["-Wl,--end-group"] + [f.path for f in runtime] + ["-lpthread", "-ldl", "-lm", "-lrt"]
    return [CcInfo(
        compilation_context = cc_common.create_compilation_context(
            headers = depset(headers),
            system_includes = depset([include]),
        ),
        linking_context = cc_common.create_linking_context(
            linker_inputs = depset([cc_common.create_linker_input(
                owner = ctx.label,
                user_link_flags = depset(flags),
                additional_inputs = depset(group + runtime),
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

def _lean_go_tests_impl(ctx):
    executables = []
    runfiles = ctx.runfiles()
    for test in ctx.attr.tests:
        executable = test[DefaultInfo].files_to_run.executable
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
    executable = ctx.attr.test[0][DefaultInfo].files_to_run.executable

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

def _entry_tests(name, entry, modules, archive, go_tests, fuzz_test, mode_args, size, cap_files, replay = [], fixed = None):
    """Build an entry's archive and linked tests, and its comparison commands if it has a fuzzer."""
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
        tests = [target + "_inner" for target in go_tests],
    )
    fuzz_binary = None
    if fuzz_test:
        fuzz_binary = name + "_fuzz_binary"
        lean_fuzz_binary(
            name = fuzz_binary,
            gc_goopts = _FUZZ_GC_GOOPTS,
            link = link,
            tags = ["manual"],
            testonly = True,
            test = fuzz_test + "_inner",
        )

    # The archive the binaries link as well as the modules: the binaries reach it through :link,
    # which `bazel query` does not follow, so without it a change to a module only the archive
    # imports would select no test of the entry.
    linked = [":%s_archive" % name] + replay
    go_binary = name + "_go_tests"
    _runner(name + "_test", mode_args, entry, linked + [":" + module for module in modules], go_binary, size, _ENTRY_DEADLINE, cap_files.get(name + "_test"))
    if fuzz_test:
        _runner(
            name + "_fixed_seed_test",
            # Bazel expands $, so double the regex pattern's anchors.
            ["fixed-seed", str(fixed.base), str(fixed.count), fixed.test.replace("$", "$$")],
            entry,
            linked,
            go_binary,
            size,
            _FIXED_SEED_DEADLINE,
            cap_files.get(name + "_fixed_seed_test"),
        )
        _compare(name + "_seeded_compare", ["seeded"], entry, linked, go_binary, None, _SEEDED_TIMEOUT)
        _compare(name + "_fuzz_compare", ["fuzz"], entry, linked, go_binary, fuzz_binary, _FUZZ_TIMEOUT)

def _runner_attributes(mode_args, entry, data, go_tests, fuzz_binary):
    """The args, env and data with which entry-test.sh runs: lean, lake, go (its test2json) and
    leancores, and the coverage-instrumented fuzz binary in FUZZ_BINARY."""
    args = list(mode_args)
    env = {"LEANCORES": "$(rlocationpath //packages/daemon/internal/core/lean/leancores)"}
    if entry:
        args.append("$(rlocationpath %s)" % entry)
        data = data + [entry]
    if go_tests:
        args.append("$(rlocationpaths :%s)" % go_tests)
        data = data + [":" + go_tests]
    if fuzz_binary:
        env["FUZZ_BINARY"] = "$(rlocationpath :%s)" % fuzz_binary
        data = data + [":" + fuzz_binary]
    data = data + [
        "lakefile.lean",
        "lean-toolchain",
        "//:bazel_pins",
        "//packages/daemon/internal/core/lean/leancores",
    ]
    return args, env, data

_TOOLS = [
    "go",
    "lean",
]

def _runner(name, mode_args, entry, data, go_tests, size, deadline, case_caps):
    """A test that runs entry-test.sh under with-tools.sh without the instrumented fuzzer."""
    args, env, data = _runner_attributes(mode_args, entry, data, go_tests, None)
    wrapper = "//bazel/go:wrapper.sh"
    env["LEAN_GO_WRAPPER"] = "$(rlocationpath %s)" % wrapper
    capped = go_case_cap(name, env, data + [wrapper], case_caps)
    with_tools_test(
        name = name,
        test = ":entry-test.sh",
        tools = _TOOLS,
        args = args,
        data = capped.data,
        env = capped.env,
        size = size,
        tags = ["go-case-cap"],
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

def _fuzz_test(id, entry, go_tests):
    """The go_test target of go_tests in the package of the entry's go.fuzz target."""
    for label in go_tests:
        if native.package_relative_label(label).package == entry["fuzz_package"]:
            return label
    fail("lean_cores: entries/%s.json fuzzes in %s, and its go_tests hold no target of that package" % (id, entry["fuzz_package"]))

def lean_cores(go_tests, sizes, case_caps = {}):
    """The targets of every module, entry, model entry and of the harness (modules.bzl).

    Args:
      go_tests: for each step entry's id and for "harness", the go_test targets of its go.packages,
        which its test holds to them. An entry without them, and an id with no entry, fail here.
      sizes: measured Bazel test sizes, keyed by entry id, plus "harness" and "models".
      case_caps: fragment labels keyed by each public Go test's target name.
    """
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

    for id in go_tests:
        if id != "harness" and id not in ENTRIES:
            fail("lean_cores: go_tests names %s, and entries/ holds no %s.json" % (id, id))
    for id, entry in ENTRIES.items():
        if id not in go_tests:
            fail("lean_cores: entries/%s.json has no go_tests, the go_test targets of its go.packages" % id)
        name = id.replace("-", "_")
        entry_file = "entries/%s.json" % id
        fuzz_test = _fuzz_test(id, entry, go_tests[id])
        if id not in _FIXED_SEEDS:
            fail("lean_cores: entries/%s.json has no fixed seeds: give it a row of _FIXED_SEEDS" % id)
        _entry_tests(
            name = name,
            entry = entry_file,
            modules = entry["modules"],
            archive = entry["archive"],
            go_tests = go_tests[id],
            fuzz_test = fuzz_test,
            mode_args = ["entry", str(_ENTRY_DEADLINE)],
            size = sizes[id],
            cap_files = case_caps,
            replay = native.glob(["replay/%s/*" % id], allow_empty = True),
            fixed = _FIXED_SEEDS[id],
        )

    if "harness" not in go_tests:
        fail("lean_cores: entries/harness/harness.json has no go_tests, the go_test targets of its go.packages")
    _entry_tests(
        name = "harness",
        entry = "entries/harness/harness.json",
        modules = HARNESS["modules"],
        archive = HARNESS["archive"],
        go_tests = go_tests["harness"],
        fuzz_test = None,
        mode_args = ["harness"],
        size = sizes["harness"],
        cap_files = case_caps,
    )

    models = sorted({module: True for modules in MODELS.values() for module in modules}.keys())
    deadline_test(
        name = "models_test",
        src = ":entry-test.sh",
        args = ["models"] + models,
        data = [":" + module for module in models] + ["//:bazel_pins"],
        size = sizes["models"],
    )
