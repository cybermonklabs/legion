"""The Go rules Gazelle writes, through `# gazelle:map_kind` in //:BUILD.bazel.

Each is rules_go's rule of the same name, and each also declares its package's `all_files`, once:
a filegroup of every file of the package (`glob(["**"])`, which stops at a subpackage, so each file
of the repository is in exactly one package's `all_files`). A test that reads a whole tree holds
the tree's aggregate (`tree`, written by bazel/tree-aggregates.sh), which lists the `all_files` of
every package under it.

go_test also holds its package's `all_files` and //:bazel_pins (.bazelversion and .bazelrc) in its
data. rules_go puts no source of the package in a test's runfiles, and a test runs in its package's
directory of them, so a test that reads a file beside it (its own sources, a fixture, an extract)
finds it there only through data. Bazel reads neither pin as a label, so this is how a change to
either reaches every Go test. A go_test or go_test_part that bazel/fetch/targets.json lists, one
that fetches at its own run time, also holds its own marker of @cache_fetch_drill
(bazel/fetch/defs.bzl). A go_test holds the tools it runs (bazel/tools/defs.bzl): its `tools`, or
where it names none, its module's (go_tools: every test of packages/daemon holds the gh, jj, tmux,
Oh My Pi and uv it drives).

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.
"""

load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("//bazel/fetch:defs.bzl", "fetch_marker")
load("//bazel/tools:defs.bzl", "go_tools", "tool_attributes")
load("//bazel/sh:defs.bzl", "step_test")

def all_files():
    """The package's `all_files`, unless an earlier rule of the package declared it."""
    if not native.existing_rule("all_files"):
        native.filegroup(
            name = "all_files",
            srcs = native.glob(["**"]),
            visibility = ["//visibility:public"],
        )

def go_library(**kwargs):
    all_files()
    _go_library(**kwargs)

def go_binary(**kwargs):
    all_files()
    _go_binary(**kwargs)

def go_test(name, data = [], tools = None, env = {}, **kwargs):
    all_files()
    held = tool_attributes(go_tools(native.package_name()) if tools == None else tools)
    _go_test(
        name = name,
        data = data + [":all_files", "//:bazel_pins"] + held.data + fetch_marker(name),
        env = env | held.env if held.env else env,
        **kwargs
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
    be taken apart, and the drill counts a target forced by its own marker alone."""
    base = native.existing_rule(of)
    if not base:
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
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

def go_vet_darwin(name, data = [], tags = []):
    """The darwin vet of the Go module whose root is this package.

    One GOOS=darwin GOARCH=arm64 go vet for each tag set .github/scripts/go_build_tags.py reads
    off the module's own build constraints, run in the checkout by the host go (step_test), so its
    data are what that go reads: the module's tree, go_build_tags.py, //:go_work (the root go.work
    and the module files it binds, which choose the toolchain and each module's version) and the
    trees of the other modules this one imports through go.work.

    Args:
      name: the target's name.
      data: the trees of the other modules the module imports.
      tags: tags beside no-sandbox and requires-network (exclusive, where a unit runs it alone).
    """
    directory = native.package_name()
    root = "../" * (directory.count("/") + 1)
    step_test(
        name = name,
        timeout = "long",
        command = [
            "bash",
            "-eo",
            "pipefail",
            "-c",
            "flags=$$(python3 " + root + ".github/scripts/go_build_tags.py . darwin arm64); " +
            "while IFS= read -r flag; do echo \"Vetting for darwin with $$flag\"; " +
            "GOOS=darwin GOARCH=arm64 go vet \"$$flag\" ./...; done <<< \"$$flags\"",
        ],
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
    )
