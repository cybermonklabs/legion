"""Rewrite a Go package's sources so that a run records the declarations it executes.

Under //bazel/go:recording every go_library and go_test of this repository compiles rewritten
copies of its sources: each top-level function gets a call that marks its declaration in the
record the goroutine holds, and one generated file registers the package's declaration table.
The rewriter is //tools/reusego/rewrite, and //tools/reusego/rechook holds the calls it inserts.

The generated file comes first in the source list, because Go initializes a package's variables
in declaration order and the registration must be initialized before any variable whose
initializer runs instrumented code. Its name carries the target's own suffix, because rules_go
compiles a library's rewritten sources and its test's into one Go package.

The rewritten sources stand in a directory of the target's own, and the files the package embeds
stand there with them, each at its path in the package. rules_go looks for an embedded file under the
directories of the sources and of the archive it writes. Where it compiles a library again for a
test of another package, that archive is in the other package, and the sources alone lead to the
files.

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

    return [
        DefaultInfo(files = depset(gen + rewritten + other)),
        OutputGroupInfo(report = depset([report]), embedsrcs = depset(_embedded_beside(ctx, seen))),
    ]

def _embedded_beside(ctx, sources):
    """The files the package embeds, each linked beside the rewritten sources at its path in the package.

    A file of another package, which no pattern of this one can name, is given as it is. So is one
    that is a source too: what embeds it must find what a person wrote, and not the rewritten copy."""
    package = ctx.label.package + "/" if ctx.label.package else ""
    beside = []
    for f in ctx.files.embedsrcs:
        path = f.short_path[len(package):]
        if not f.short_path.startswith(package) or path in sources:
            beside.append(f)
            continue
        path = "%s.record/%s" % (ctx.label.name, path)
        out = ctx.actions.declare_directory(path) if f.is_directory else ctx.actions.declare_file(path)
        ctx.actions.symlink(output = out, target_file = f)
        beside.append(out)
    return beside

_rewritten_srcs = rule(
    implementation = _rewritten_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True),
        "embedsrcs": attr.label_list(allow_files = True),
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

def record_selects(name, srcs, embedsrcs, deps, unrecorded = {}, importpath = None, library = None, external = False, testonly = False):
    """srcs, embedsrcs and deps, each a select of its recorded form under the recorder's configuration.

    Where srcs or embedsrcs is itself a select, no branch of another can hold it. unrecorded then gives,
    by the attribute's name, what it chooses from outside that configuration, under settings that do
    not hold in it, so that a query of the target still names its files. A select that unrecorded does
    not give goes into a filegroup.

    srcs becomes the rewritten sources, the generated registration first; embedsrcs becomes links to
    the same files beside them; deps gains the hooks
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
        embedsrcs = embedsrcs,
        importpath = importpath,
        library = library,
        var = _identifier(name),
        external = external,
        testonly = testonly,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    embedded = name + "_record_embedded"
    native.filegroup(
        name = embedded,
        srcs = [":" + rewritten],
        output_group = "embedsrcs",
        testonly = testonly,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    plain = {}
    for attr_name, given in {"srcs": srcs, "embedsrcs": embedsrcs}.items():
        if type(given) == "select" and attr_name not in unrecorded:
            group = "%s_plain_%s" % (name, attr_name)
            native.filegroup(name = group, srcs = given, testonly = testonly, visibility = ["//visibility:private"])
            given = [":" + group]
        plain[attr_name] = unrecorded.get(attr_name, {"//conditions:default": given})
    return {
        "srcs": select({RECORD_SETTING: [":" + rewritten]} | plain["srcs"]),
        "embedsrcs": select({RECORD_SETTING: [":" + embedded]} | plain["embedsrcs"]),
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

def hook_test_refusal(package, deps):
    """Why a test of a hook package may not take these dependencies, or "" where it may.

    The rewrite reaches every package of this repository but the recorder's own, and each rewritten
    package imports the hooks. So a test of a hook package that links a rewritten package closes a
    cycle through its own library, which only a build under the setting shows.

    Args:
      package: the package the test is declared in, as native.package_name() gives it.
      deps: the labels the test links, or None where they are no plain list."""
    if "//" + package not in RECORD_HOOKS:
        return ""
    if type(deps) != "list":
        return "a test of the recorder's hooks names each dependency on its own, so that this rule can read them"
    rewritten = [dep for dep in deps if dep.startswith("//") and not dep.startswith("//tools/reusego")]
    if rewritten:
        return "a test of the recorder's hooks may link no package the rewrite reaches, and it links %s: under //bazel/go:record that package imports the hooks, and the test's own library closes the cycle" % ", ".join(rewritten)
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

def _as_written_impl(_settings, _attr):
    return {RECORD_FLAG: False}

# A rule that reads the Go sources of its deps reads the files a person wrote. Under
# //bazel/go:record a package's sources are the recorder's rewritten copies, which are no source
# files and stand in a directory of their target's, so a reader that keeps the source files alone
# would be given none of that package. Every such reader takes this transition on the attribute it
# reads, and AS_WRITTEN_ATTRS beside it. bazel/go/as_written_check.py holds each of them to it.
AS_WRITTEN = transition(implementation = _as_written_impl, inputs = [], outputs = [RECORD_FLAG])

AS_WRITTEN_ATTRS = {
    "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
}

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
