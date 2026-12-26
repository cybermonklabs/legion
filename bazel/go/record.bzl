"""Rewrite a Go package's sources so that a run records the declarations it executes.

Under //bazel/go:recording every go_library and go_test of this repository compiles rewritten
copies of its sources: each top-level function gets a call that marks its declaration in the
record the goroutine holds, and one generated file registers the package's declaration table.
The rewriter is //tools/reusego/rewrite, and //tools/reusego/rechook holds the calls it inserts.

The generated file comes first in the source list, because Go initializes a package's variables
in declaration order and the registration must be initialized before any variable whose
initializer runs instrumented code. Its name carries the target's own suffix, because rules_go
compiles a library's rewritten sources and its test's into one Go package.

The generated file also stands in the package's own directory, and the rewritten ones in a
directory of the target's. rules_go looks for an embedded file under the directory of each source and
of the archive it writes, and where it compiles a library again for a test of another package, the
archive is in that package: the generated file alone then leads to the files the library embeds.

A public test whose sources are rewritten holds a recorded_as target in its data. In that
configuration it is one file, <public test>.recorded, which gives the label the run is recorded
for; wrapper.sh records a run where it finds the file, and fails one that then recorded nothing.
In every other configuration the target is empty, so the test's action is the one it would be with
no recorder. A `<name>_record` twin is not built in that configuration itself: it takes the file
from its binary, which is.
"""

load("@rules_go//go:def.bzl", "GoInfo")

RECORD_FLAG = "//bazel/go:record"
RECORD_SETTING = "//bazel/go:recording"
RECORD_HOOKS = ["//tools/reusego/rechook", "//tools/reusego/rechook/rectest"]

def _rewritten_impl(ctx):
    importpath = ctx.attr.importpath
    if not importpath and ctx.attr.library:
        importpath = ctx.attr.library[GoInfo].importpath
    if not importpath:
        fail("%s: the recorder needs the import path its declarations are named under" % ctx.label)

    go_srcs = [f for f in ctx.files.srcs if f.extension == "go"]
    other = [f for f in ctx.files.srcs if f.extension != "go"]
    if not go_srcs:
        return [DefaultInfo(files = depset(other))]

    seen = {}
    for f in go_srcs:
        if f.basename in seen:
            fail("%s: two sources are named %s; the recorder rewrites a package's files by base name" % (ctx.label, f.basename))
        seen[f.basename] = f

    def declare(suffix):
        return ctx.actions.declare_file("%s.record/legion_rec_%s%s" % (ctx.label.name, ctx.attr.var, suffix))

    gen = [declare(".go")]
    if ctx.attr.external:
        gen.append(declare("_x_test.go"))
    rewritten = [ctx.actions.declare_file("%s.record/%s" % (ctx.label.name, f.basename)) for f in go_srcs]
    report = declare("_report.json")

    args = ctx.actions.args()
    args.add("-importpath", importpath)
    args.add("-var", ctx.attr.var)
    args.add("-out", gen[0].dirname)
    if ctx.attr.external:
        args.add("-external")
    args.add_all(go_srcs)
    ctx.actions.run(
        executable = ctx.executable._rewrite,
        arguments = [args],
        inputs = go_srcs,
        outputs = gen + rewritten + [report],
        mnemonic = "GoRecordRewrite",
        progress_message = "Rewriting %s for the recorder" % importpath,
    )

    registered = []
    for f in gen:
        beside = ctx.actions.declare_file(f.basename)
        ctx.actions.symlink(output = beside, target_file = f)
        registered.append(beside)

    return [
        DefaultInfo(files = depset(registered + rewritten + other)),
        OutputGroupInfo(report = depset([report])),
    ]

_rewritten_srcs = rule(
    implementation = _rewritten_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True),
        "importpath": attr.string(),
        "library": attr.label(providers = [GoInfo]),
        "var": attr.string(mandatory = True),
        "external": attr.bool(default = False),
        "_rewrite": attr.label(
            default = "//tools/reusego/rewrite",
            executable = True,
            cfg = "exec",
        ),
    },
    doc = "The sources of one Go package, rewritten so that a run records what it executes.",
)

def _identifier(name):
    """What the generated files and the registration of a target are named after.

    It ends in a word of its own: Go reads the last underscore-separated word of a file name as a
    build constraint, so the file of a target named after a platform would be left out of a build."""
    out = ""
    for ch in name.elems():
        out += ch if (ch.isalnum() or ch == "_") else "_"

    return out + "_rec"

def records_itself():
    """Whether this package holds the recorder itself, which no rewrite may reach."""
    package = native.package_name()
    return package == "tools/reusego" or package.startswith("tools/reusego/")

def record_selects(name, srcs, deps, unrecorded = None, importpath = None, library = None, external = False, testonly = False):
    """srcs and deps, each a select of its recorded form under the recorder's configuration.

    Where srcs is itself a select, no branch of another can hold it. unrecorded is then what it
    chooses from outside that configuration, under settings that do not hold in it, so that a query of
    the target's srcs still names its files. Without unrecorded such a select goes into a filegroup.

    srcs becomes the rewritten sources, the generated registration first; deps gains the hooks
    the rewritten code calls. The hooks are added to deps, which can itself be a select that no branch
    of another may hold. Outside that configuration both are as given. The import path the
    declarations are named under comes from importpath, or from the library the test embeds,
    whose provider holds it, so that the order of the rules in a BUILD file decides nothing.
    """
    if not importpath and not library:
        fail("%s: a recorded target needs importpath or library" % name)
    rewritten = name + "_record_sources"
    _rewritten_srcs(
        name = rewritten,
        srcs = srcs,
        importpath = importpath,
        library = library,
        var = _identifier(name),
        external = external,
        testonly = testonly,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    if unrecorded == None:
        if type(srcs) == "select":
            group = name + "_plain_sources"
            native.filegroup(name = group, srcs = srcs, testonly = testonly, visibility = ["//visibility:private"])
            srcs = [":" + group]
        unrecorded = {"//conditions:default": srcs}
    return {
        "srcs": select({RECORD_SETTING: [":" + rewritten]} | unrecorded),
        "deps": deps + select({
            RECORD_SETTING: RECORD_HOOKS,
            "//conditions:default": [],
        }),
    }

def record_refusal(record, named, itself):
    """Why a go_test may not take record = True, or "" where it may or does not.

    Args:
      record: the test's record.
      named: whether something names the declarations of its sources (_record_naming in defs.bzl).
      itself: whether its package holds the recorder (records_itself)."""
    if not record:
        return ""
    if itself:
        return "record = True records nothing here: no rewrite reaches the recorder's own packages"
    if not named:
        return "record = True records nothing without an importpath or exactly one embed, which name the declarations of the test's sources"
    return ""

def _recorded_as_impl(ctx):
    if not ctx.attr.recording:
        return [DefaultInfo()]
    files = []
    for test in ctx.attr.tests:
        out = ctx.actions.declare_file(test + ".recorded")
        ctx.actions.write(out, ctx.attr.target + "\n")
        files.append(out)
    return [DefaultInfo(files = depset(files), runfiles = ctx.runfiles(files))]

_recorded_as = rule(
    implementation = _recorded_as_impl,
    attrs = {
        "target": attr.string(mandatory = True),
        "tests": attr.string_list(mandatory = True),
        "recording": attr.bool(mandatory = True),
    },
)

def recorded_as(name, target, tests):
    """What tells wrapper.sh that a run of each of the public tests is recorded for the label target.

    Args:
      name: the name of the target.
      target: the label the records name.
      tests: the names of the public tests of this package, a test's shards each among them."""
    _recorded_as(
        name = name,
        target = target,
        tests = tests,
        recording = select({RECORD_SETTING: True, "//conditions:default": False}),
        testonly = True,
        visibility = ["//visibility:private"],
    )

def _record_transition_impl(_settings, _attr):
    return {RECORD_FLAG: True}

_record_transition = transition(
    implementation = _record_transition_impl,
    inputs = [],
    outputs = [RECORD_FLAG],
)

def _recorded_binary_impl(ctx):
    inner = ctx.attr.binary
    inner = inner[0] if type(inner) == "list" else inner
    info = inner[DefaultInfo]
    exe = info.files_to_run.executable
    if not exe:
        fail("%s: %s builds no executable to record" % (ctx.label, inner.label))
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = out, target_file = exe, is_executable = True)
    recorded_as = ctx.runfiles(transitive_files = depset(transitive = [t[DefaultInfo].files for t in ctx.attr.recorded_as]))
    return [DefaultInfo(executable = out, runfiles = info.default_runfiles.merge(recorded_as))]

recorded_binary = rule(
    implementation = _recorded_binary_impl,
    attrs = {
        "binary": attr.label(
            mandatory = True,
            cfg = _record_transition,
            doc = "The test binary, built again with the recorder's rewrite on.",
        ),
        "recorded_as": attr.label(
            mandatory = True,
            cfg = _record_transition,
            doc = "The recorded_as target of the public test that runs the binary.",
        ),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
    executable = True,
    doc = "One Go test binary of this repository, built so that its run records what it executes.",
)
