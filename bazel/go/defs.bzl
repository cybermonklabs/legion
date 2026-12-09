"""The Go rules Gazelle writes, through `# gazelle:map_kind` in //:BUILD.bazel.

Each is rules_go's rule of the same name, and each also declares its package's `all_files`, once:
a filegroup of every file of the package (`glob(["**"])`, which stops at a subpackage, so each file
of the repository is in exactly one package's `all_files`). A test that reads a whole tree holds
the tree's aggregate (`tree`, written by bazel/tree-aggregates.sh), which lists the `all_files` of
every package under it.

Each also declares its package's `context_files`, once: every file of the package but its Go test
files and its testdata (CONTEXT_EXCLUDED), which the root .dockerignore drops from the context of
an image build that copies packages/daemon or packages/envoy. An image target holds the
`context_tree` of such a directory (written by bazel/tree-aggregates.sh), which lists the
`context_files` of every package under it, so a change to a test file or to testdata alone reaches
no image target.

Each also declares its package's `go_files`, once: every non-test Go file of the package, whatever
its build constraint, by a glob, since a go_library's srcs leave out each file whose constraint
Gazelle reads as false. A step that reads every non-test Go file of a module holds the `go_tree` of
the module's directory (written by bazel/tree-aggregates.sh), which lists the `go_files` of every
package under it outside a Go module of its own below it. A package whose rules are written by hand
under such a directory calls all_files().

Each also names its package's `go_directory` (bazel/go/srcs.bzl), declared once, among its
`aspect_hints`, after any the caller gives: the .go files of the package's directory, whatever
their build constraint, its test files among them, each of which the host go's package loader opens
when it loads the package. go_srcs reads them through its aspect. An aspect hint reaches an aspect
alone, so no compile of the package and no test's runfiles hold them, and a change to one reaches
no native build or test.

go_binary also declares the release cross-links for commands selected by bazel/go/release.bzl.
Those are real rules_go binaries in the command's package, separate from source-only closures.

go_test also holds its package's `all_files` and //:bazel_pins (.bazelversion and .bazelrc) in its
data. rules_go puts no source of the package in a test's runfiles, and a test runs in its package's
directory of them, so a test that reads a file beside it (its own sources, a fixture, an extract)
finds it there only through data. Bazel reads neither pin as a label, so this is how a change to
either reaches every Go test. A go_test or go_test_part that bazel/fetch/targets.json lists, one
that fetches at its own run time, also holds its own marker of @cache_fetch_drill
(bazel/fetch/defs.bzl). A go_test holds the tools it runs (bazel/tools/defs.bzl): its `tools`, or
where it names none, its module's (go_tools: every test of packages/daemon holds the gh, jj, tmux,
Oh My Pi and uv it drives).

go_test_report is a part of a go_test whose verdict also rests on a report over the events of its
run (the store-form backend count of packages/envoy/scripts/backend-count.sh).

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.
"""

load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/fetch:defs.bzl", "fetch_marker")
load("//bazel/go:srcs.bzl", "go_directory")
load("//bazel/tools:defs.bzl", "go_tools", "tool_attributes")
load("//bazel/go:host.bzl", "go_vet")
load(":release.bzl", "release_binaries")

# The files the root .dockerignore drops from an image build's context: testdata wherever it is
# (`**/testdata/**`), and the Go test files of packages/daemon and packages/envoy
# (`packages/daemon/**/*_test.go`, `packages/envoy/**/*_test.go`). An image target takes a
# package's context_files only where its context drops every file CONTEXT_EXCLUDED matches in that
# package, so the target's data hold every file the context keeps.
CONTEXT_EXCLUDED = ["**/*_test.go", "**/testdata/**"]

def all_files():
    """The package's `all_files`, `context_files` and `go_files`, each unless an earlier rule of the
    package declared it."""
    if not native.existing_rule("all_files"):
        native.filegroup(
            name = "all_files",
            srcs = native.glob(["**"]),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("context_files"):
        native.filegroup(
            name = "context_files",
            srcs = native.glob(["**"], exclude = CONTEXT_EXCLUDED),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("go_files"):
        # Empty where the package holds only tests, or no Go at all.
        native.filegroup(
            name = "go_files",
            srcs = native.glob(["**/*.go"], exclude = ["**/*_test.go"], allow_empty = True),
            visibility = ["//visibility:public"],
        )

# The aspect hint every Go rule of a package names: its directory's .go files (bazel/go/srcs.bzl).
_GO_DIRECTORY = ":go_directory"

def _with_go_directory(kwargs):
    """kwargs with the package's go_directory, declared unless an earlier rule of the package
    declared it, among its aspect_hints after the caller's own, and named there once."""
    if not native.existing_rule("go_directory"):
        go_directory(
            name = "go_directory",
            # The go command reads no file whose name starts with . or _ (`go help packages`).
            srcs = native.glob(["*.go"], exclude = [".*", "_*"], allow_empty = True),
        )
    hints = list(kwargs.get("aspect_hints", []))
    own = native.package_relative_label(_GO_DIRECTORY)
    if own not in [native.package_relative_label(hint) for hint in hints]:
        hints.append(_GO_DIRECTORY)
    kwargs["aspect_hints"] = hints
    return kwargs

def go_library(**kwargs):
    all_files()
    _go_library(**_with_go_directory(kwargs))

def go_binary(**kwargs):
    all_files()
    kwargs = _with_go_directory(kwargs)
    _go_binary(**kwargs)
    release_binaries(kwargs)

def go_test(name, data = [], tools = None, env = {}, **kwargs):
    all_files()
    held = tool_attributes(go_tools(native.package_name()) if tools == None else tools)
    _go_test(
        name = name,
        data = data + [":all_files", "//:bazel_pins"] + held.data + fetch_marker(name),
        env = env | held.env if held.env else env,
        **_with_go_directory(kwargs)
    )

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# The attributes a part takes from `of` unless the part gives its own: what its tests read and
# need from the runner (env, the variables it inherits, x_defs stamps) and how long and where they
# may run (size, timeout, tags). A part's tests are some of `of`'s, so each holds for them as it
# holds for `of`.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout", "tags"]

def go_test_part(name, of, args, data = None, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with its own args (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part reads what `of` reads: `of`'s data, unless `data` names the part's own (the package's
    all_files and //:bazel_pins are added to it); and `of`'s env, env_inherit, x_defs, gc_goopts,
    size, timeout and tags, unless the part gives its own. It also holds its own fetch marker
    (bazel/fetch/defs.bzl), beside `of`'s where it takes `of`'s data: a select in that data cannot
    be taken apart, and the drill counts a target forced by its own marker alone. Its sources are
    `of`'s, so it names `of`'s aspect hints, its package's go_directory among them, after its own."""
    base = native.existing_rule(of)
    if not base:
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
    hints = list(kwargs.get("aspect_hints", []))
    named = [native.package_relative_label(hint) for hint in hints]
    for hint in base.get("aspect_hints") or []:
        if native.package_relative_label(hint) not in named:
            hints.append(hint)
    kwargs["aspect_hints"] = hints
    _with_go_directory(kwargs)
    common = dict(
        name = name,
        srcs = base["srcs"],
        embed = base.get("embed", []),
        embedsrcs = base.get("embedsrcs", []),
        deps = base.get("deps", []),
        args = args,
        **kwargs
    )
    if data == None:
        # `of`'s data already holds the package's all_files and //:bazel_pins. existing_rule gives
        # a list as a tuple, and a select as itself, which takes a list added to it.
        inherited = base["data"] if type(base["data"]) == "select" else list(base["data"])
        _go_test(data = inherited + fetch_marker(name), **common)
    else:
        go_test(data = data, **common)

# What a go_test_report takes from `of` unless it gives its own: what its run reads from the runner,
# and how long and where it may run, as a part does (x_defs and gc_goopts shape a build, and a
# report builds nothing).
_REPORT_INHERITS = ["env", "env_inherit", "size", "timeout", "tags"]

def go_test_report(name, of, tests, report, report_args = [], data = [], **kwargs):
    """A part of the go_test `of` written before it in this package whose verdict also rests on a
    report over its events: `of`'s own binary run with the `-test.run` of `tests`, as a
    go_test_part runs them, its output made go test -json events, and `report` run over them,
    `<report> --report <events> [<report_args>...]` (bazel/go/test-report.sh). It fails where a
    test failed or the report did. `of` passes the complementary `-test.skip`, as it does for a
    part, and .github/scripts/go_name_lists.py holds the pair as it holds a part's.

    It runs `of`'s binary and builds none of its own. It holds `of`, and so `of`'s data, in its
    data, beside `report`, `data`, the go whose test2json makes the events (the `go` tool of
    bazel/tools/defs.bzl), //:bazel_pins and its own fetch marker, and it takes `of`'s env,
    env_inherit, size, timeout and tags unless it gives its own. A go_test whose env names tools
    of its own (bazel/tools/defs.bzl) beyond that go is refused: their variables hold runfiles paths
    of labels this target would have to hold as well. `of`'s tools = ["go"] names the go this
    target holds already, so the variable is the same and is taken.

    Args:
      name: the target's name.
      of: the go_test whose binary runs, written before it in this package.
      tests: the top-level tests it runs.
      report: the script that reads the events.
      report_args: the report's arguments after the events.
      data: what the report reads beside them.
      **kwargs: passed to sh_test.
    """
    base = native.existing_rule(of)
    if not base or not base.get("embed"):
        fail("go_test_report %s: no go_test %s that embeds its package's library is written before it in this package" % (name, of))
    library = native.existing_rule(base["embed"][0].split(":")[-1])
    if not library or not library.get("importpath"):
        fail("go_test_report %s: %s embeds %s, which is no go_library of this package with an importpath" % (name, of, base["embed"][0]))
    for attr in _REPORT_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
    held = tool_attributes(["go"])
    env = dict(kwargs.pop("env", {}))
    for variable in env:
        if variable.startswith("LEGION_TOOL_") and env[variable] != held.env.get(variable):
            fail("go_test_report %s: %s's env names its tools (%s), which a report does not hold" % (name, of, variable))
    env.update(held.env)
    sh_test(
        name = name,
        srcs = ["//bazel/go:test-report.sh"],
        args = [
            "--binary",
            "$(rootpath :%s)" % of,
            "--package",
            library["importpath"],
            "-test.run",
            anchored(tests),
            "--",
            "$(rootpath %s)" % report,
        ] + report_args,
        data = [":" + of, report] + data + held.data + ["//:bazel_pins"] + fetch_marker(name),
        env = env,
        **kwargs
    )

def go_vet_darwin(name, data = [], tags = []):
    """The darwin vet of the Go module whose root is this package.

    One GOOS=darwin GOARCH=arm64 go vet for each tag set .github/scripts/go_build_tags.py reads
    off the module's own build constraints, run in the checkout (step_test) by the go of the Go SDK
    the target holds, first on its PATH (bazel/tools/defs.bzl), so its data are what that go reads:
    the module's tree, go_build_tags.py, //:go_work (the root go.work and the module files it
    binds, which choose the toolchain and each module's version) and the trees of the other modules
    this one imports through go.work.

    Args:
      name: the target's name.
      data: the trees of the other modules the module imports.
      tags: tags beside no-sandbox and requires-network (exclusive, where a unit runs it alone).
    """
    directory = native.package_name()
    root = "../" * (directory.count("/") + 1)
    go_vet(
        name = name,
        timeout = "long",
        packages = ["./..."],
        goos = "darwin",
        goarch = "arm64",
        tag_lines = ["python3", root + ".github/scripts/go_build_tags.py", ".", "darwin", "arm64"],
        data = [
            ":tree",
            "//.github/scripts:go_build_tags.py",
            "//:go_work",
        ] + data,
        directory = directory,
        tags = tags + [
            "no-sandbox",
            "requires-network",
        ],
        tools = ["go"],
    )
