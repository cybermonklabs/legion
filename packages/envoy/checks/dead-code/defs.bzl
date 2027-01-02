"""dead_code_report and unused_report: the analyses for dead code in packages/envoy, as build actions.

Each prints one finding a line, `<file>:<line>:<column>: <what>`, with the file's path from packages/envoy,
and keeps them all in its output, also the findings of the directories of `pending`, which fail nothing.
It fails on any other finding, and where its tool fails, so a file that does not compile fails it, also
in a directory of `pending`. A build_test over the target gives it a label that `ci` runs. The work is
in build actions, so the limit on the time of a small test does not hold for it, and Bazel keeps each
action's result until one of its inputs changes.

dead_code_report runs a tool once over the declared sources, as deadcode, which needs the whole
program. The action lays out the sources in a new directory and runs the tool in packages/envoy,
offline: its modules come from @go_module_proxy. deadcode exits 1 on a file that does not compile.

unused_report runs staticcheck's analyzer unused, which golangci-lint's linter unused wraps, as
tools/unusedcheck does, in one action for each Go package of its trees: the go_library targets that
`roots` reach through `deps`, one in each directory. An action reads the package's source files, the
export data that rules_go builds for its direct imports, and the standard library's, so it compiles
nothing itself. It takes the package's own compile as an input too, so a package that go/types accepts
and the compiler refuses fails it. An edit to a package analyzes that package again, and the packages
that import it where its export data changed, side by side. A join action writes the findings in order
and fails where a Go file of the trees that go builds is in no analyzed package, so that every package
that `go list <tree>/...` names is read.
"""

load("@rules_go//go:def.bzl", "GoArchive")
load("@rules_go//go/private:providers.bzl", "GoConfigInfo", "GoStdLib")
load("//bazel/go:module_seed.bzl", "GO_ENVIRONMENT")

_BASE = "packages/envoy"

_FOUND = """
found=$(awk '
  FILENAME == ARGV[1] { pending[$0]; next }
  / unreachable func: | \\(unused\\)$/ && !/\\(typecheck\\)$/ && match($0, /^[^:]*\\//) && substr($0, 1, RLENGTH - 1) in pending { next }
  { print }
' "$pending" "$report")
if [ -n "$found" ]; then
  printf '%s\\n' "$found" "$label: each line above is dead code in packages/envoy, or a file there that does not compile" >&2
fi
if [ "$status" != 0 ]; then
  echo "$label: the tool failed with exit status $status" >&2
fi
[ -z "$found" ] && [ "$status" = 0 ]
"""

_RUN = """
set -euo pipefail
go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
tool=$PWD/$3
sources=$4
pending=$PWD/$5
report=$PWD/$6
label=$7
shift 7
work=$(mktemp -d "$PWD/dead-code.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null || :; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$work/ws"
tar -c -h -T "$sources" -f - | tar -x -C "$work/ws" -f -
""" + GO_ENVIRONMENT + """
export PATH="${go%/go}:$PATH"
cd "$work/ws/packages/envoy"

status=0
"$tool" "$@" >"$report" || status=$?
echo "$label: ${SECONDS} s" >&2
""" + _FOUND

def _memory_7000(_os, _inputs_size):
    return {"cpu": 1, "memory": 7000}

_MEMORY = {7000: _memory_7000}

def _dead_code_report_impl(ctx):
    for file in ctx.files.srcs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
    sources = ctx.actions.declare_file(ctx.label.name + ".sources")
    ctx.actions.write(sources, "".join([file.path + "\n" for file in ctx.files.srcs]))
    pending = ctx.actions.declare_file(ctx.label.name + ".pending")
    ctx.actions.write(pending, "".join([directory + "\n" for directory in ctx.attr.pending]))
    report = ctx.actions.declare_file(ctx.label.name + ".txt")
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    ctx.actions.run_shell(
        command = _RUN,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
            ctx.executable.tool.path,
            sources.path,
            pending.path,
            report.path,
            "//%s:%s" % (ctx.label.package, ctx.label.name),
        ] + ctx.attr.flags,
        inputs = depset(
            [sources, pending, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + ctx.files.srcs,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.executable.tool],
        outputs = [report],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _MEMORY[ctx.attr.memory],
        mnemonic = "DeadCode",
        progress_message = "Looking for dead code for %{label}",
    )
    return [DefaultInfo(files = depset([report]))]

dead_code_report = rule(
    implementation = _dead_code_report_impl,
    attrs = {
        "flags": attr.string_list(mandatory = True, doc = "The tool's arguments. A path in them is from packages/envoy."),
        "memory": attr.int(
            mandatory = True,
            values = _MEMORY.keys(),
            doc = "The MB reserved from Bazel's local resources: more than the run holds at its peak on 4 CPUs.",
        ),
        "pending": attr.string_list(doc = "The directories, from packages/envoy, whose own findings fail nothing. A subdirectory needs a line of its own."),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the run reads, each a source file, copied under its path from the root.",
        ),
        "tool": attr.label(allow_files = True, cfg = "exec", executable = True, mandatory = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = """The report of a tool that names dead code, over sources of packages/envoy. Its build fails on a finding outside pending.

A go_tree leaves out each library that is testonly. A run over a tree that imports one also takes a
go_srcs over that library, or the tree does not compile.
""",
)

_UnusedPackagesInfo = provider(
    doc = "The go_library targets of this repository that unused_report's aspect analyzed, below a target.",
    fields = {"packages": "a depset of struct(directory, label, report, srcs), one for each analyzed go_library"},
)

def _archive_flag(archive):
    return "%s=%s" % (":".join([archive.data.importpath] + list(archive.data.importpath_aliases)), archive.data.export_file.path)

def _module_file(files, package):
    module = None
    for file in files:
        if file.basename == "go.mod" and (package + "/").startswith(file.dirname + "/"):
            if not module or len(file.dirname) > len(module.dirname):
                module = file
    return module

def _unused_aspect_impl(target, ctx):
    below = [dep[_UnusedPackagesInfo].packages for dep in getattr(ctx.rule.attr, "deps", []) if _UnusedPackagesInfo in dep]
    module = _module_file(ctx.files._go_work, target.label.package)
    if ctx.rule.kind != "go_library" or target.label.workspace_name or GoArchive not in target or not module:
        return [_UnusedPackagesInfo(packages = depset(transitive = below))]
    archive = target[GoArchive]
    stdlib = ctx.attr._go_context_data[GoStdLib]
    config = ctx.attr._go_context_data[GoConfigInfo]
    suffix = config.goos + "_" + config.goarch + ("_race" if config.race else "")
    report = ctx.actions.declare_file(target.label.name + ".unused.txt")
    args = ctx.actions.args()
    args.add("package")
    args.add("-importpath", archive.data.importpath)
    args.add("-gomod", module)
    args.add_all("-stdlib", [stdlib.root_file], format_each = "%s/" + suffix, expand_directories = False)
    args.add("-goos", config.goos)
    args.add("-goarch", config.goarch)
    args.add("-base", _BASE)
    args.add("-out", report)
    args.add_all(archive.direct, before_each = "-arc", map_each = _archive_flag)
    args.add_all(archive.data.srcs, before_each = "-src")
    args.use_param_file("@%s", use_always = True)
    args.set_param_file_format("multiline")
    ctx.actions.run(
        executable = ctx.executable._unusedcheck,
        arguments = [args],
        inputs = depset(
            list(archive.data.srcs) + [module, archive.data.export_file] + [dep.data.export_file for dep in archive.direct],
            transitive = [stdlib.libs],
        ),
        outputs = [report],
        mnemonic = "UnusedPackage",
        progress_message = "Looking for unused code in %{label}",
    )
    package = struct(
        directory = target.label.package,
        label = str(target.label),
        report = report,
        srcs = tuple([file for file in archive.data.srcs if file.is_source]),
    )
    return [_UnusedPackagesInfo(packages = depset([package], transitive = below))]

_unused_aspect = aspect(
    implementation = _unused_aspect_impl,
    attr_aspects = ["deps"],
    attrs = {
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
        "_go_work": attr.label(default = "//:go_work"),
        "_unusedcheck": attr.label(default = "//tools/unusedcheck", executable = True, cfg = "exec"),
    },
    doc = "One action for each go_library of this repository: unusedcheck's report of the package.",
)

_JOIN = """
set -euo pipefail
tool=$1
pending=$PWD/$2
report=$PWD/$3
label=$4
shift 4
status=0
"$tool" join -out "$report" "$@" || status=$?
[ -e "$report" ] || : >"$report"
""" + _FOUND

def _listed(trees, path):
    for tree in trees:
        if path.startswith(tree + "/"):
            directories = path[len(tree) + 1:].split("/")[:-1]
            return not [d for d in directories if d in ("testdata", "vendor") or d.startswith((".", "_"))]
    return False

def _unused_report_impl(ctx):
    trees = ctx.attr.trees
    analyzed = {}
    for package in depset(transitive = [root[_UnusedPackagesInfo].packages for root in ctx.attr.roots]).to_list():
        if _listed(trees, package.directory + "/BUILD.bazel"):
            analyzed.setdefault(package.directory, []).append(package)
    twice = ["%s: %s" % (directory, ", ".join([p.label for p in packages])) for directory, packages in analyzed.items() if len(packages) > 1]
    if twice:
        fail("%s: a directory of the trees has more than one go_library, and go reads one package there: %s" % (ctx.label, "; ".join(twice)))
    packages = [packages[0] for _, packages in sorted(analyzed.items())]
    claimed = {file.path: True for package in packages for file in package.srcs}
    unclaimed = [
        file
        for file in ctx.files.srcs
        if file.extension == "go" and not file.basename.endswith("_test.go") and _listed(trees, file.path) and file.path not in claimed
    ]

    pending = ctx.actions.declare_file(ctx.label.name + ".pending")
    ctx.actions.write(pending, "".join([directory + "\n" for directory in ctx.attr.pending]))
    report = ctx.actions.declare_file(ctx.label.name + ".txt")
    config = ctx.attr._go_context_data[GoConfigInfo]
    args = ctx.actions.args()
    args.add("-goos", config.goos)
    args.add("-goarch", config.goarch)
    args.add_all(trees, before_each = "-tree")
    args.add_all(unclaimed, before_each = "-file")
    args.add_all([package.report for package in packages], before_each = "-report")
    args.use_param_file("@%s", use_always = True)
    args.set_param_file_format("multiline")
    ctx.actions.run_shell(
        command = _JOIN,
        arguments = [
            ctx.executable._unusedcheck.path,
            pending.path,
            report.path,
            "//%s:%s" % (ctx.label.package, ctx.label.name),
            args,
        ],
        inputs = [pending] + unclaimed + [package.report for package in packages],
        tools = [ctx.executable._unusedcheck],
        outputs = [report],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "UnusedJoin",
        progress_message = "Joining the reports of unused code for %{label}",
    )
    return [DefaultInfo(files = depset([report]))]

unused_report = rule(
    implementation = _unused_report_impl,
    attrs = {
        "pending": attr.string_list(doc = "The directories, from packages/envoy, whose own findings fail nothing. A subdirectory needs a line of its own."),
        "roots": attr.label_list(
            aspects = [_unused_aspect],
            mandatory = True,
            doc = "Targets whose deps reach each go_library of the trees, such as a vet_inputs_tree.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "The Go files of the trees, such as their go_tree: each file that go builds must be in an analyzed package.",
        ),
        "trees": attr.string_list(mandatory = True, doc = "The directories, from the root, whose packages are analyzed, as `go list <tree>/...` names them."),
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
        "_unusedcheck": attr.label(default = "//tools/unusedcheck", executable = True, cfg = "exec"),
    },
    doc = "staticcheck's analyzer unused, as golangci-lint's linter unused runs it, over the packages of trees, one action for each package. Its build fails on a finding outside pending.",
)
