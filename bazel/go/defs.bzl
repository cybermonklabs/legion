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

go_test also holds its package's `all_files` and //:bazel_pins (.bazelversion and .bazelrc) in its
data. rules_go puts no source of the package in a test's runfiles, and a test runs in its package's
directory of them, so a test that reads a file beside it (its own sources, a fixture, an extract)
finds it there only through data. Bazel reads neither pin as a label, so this is how a change to
either reaches every Go test.

go_test and go_test_part take `tools`, the names of the tools (bazel/tools/defs.bzl) the test runs:
the target holds each tool's data and env. Each macro lists the labels it added to a target's data
for its tools, those the caller's data did not already hold, in the filegroup `<name>_tool_data`,
on which no target depends. When data is omitted, a go_test_part with no tools leaves out those
labels of `of` and keeps every caller-owned data label; a part naming tools keeps the base data.
An explicit data list replaces the inherited data, with all_files, bazel_pins and the part's own
tool data added. Tool activation is never inherited.

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.
"""

load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("//bazel/sh:defs.bzl", "step_test", "test_tags")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tool_env", "without_tool_env")

# The files the root .dockerignore drops from an image build's context: testdata wherever it is
# (`**/testdata/**`), and the Go test files of packages/daemon and packages/envoy
# (`packages/daemon/**/*_test.go`, `packages/envoy/**/*_test.go`). An image target takes a
# package's context_files only where its context drops every file CONTEXT_EXCLUDED matches in that
# package, and .github/scripts/check-image-trigger-paths.sh holds the target's data to every file
# the context keeps, so a package whose kept file this leaves out fails that check.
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

def go_library(**kwargs):
    all_files()
    _go_library(**kwargs)

def go_binary(**kwargs):
    all_files()
    _go_binary(**kwargs)

def _tool_data(name):
    """The name of the filegroup that lists the data name's macro added for its tools."""
    return name + "_tool_data"

def _with_tool_data(name, data, declared):
    """Returns data plus declared.data, the data of name's tools, and declares _tool_data(name)
    with the labels this adds, if any."""
    merged = merge_data(data, declared.data)
    added = merged[len(data):]  # merge_data appends what it adds.
    if added:
        native.filegroup(
            name = _tool_data(name),
            # As data, not srcs: a filegroup's data_runfiles, which a go_test reads, hold the
            # runfiles of its data (the Go SDK of //bazel/tools:go) and not those of its srcs.
            data = added,
            # go_test_part reads its labels; a wildcard leaves it out, so nothing builds it.
            tags = ["manual"],
            visibility = ["//visibility:private"],
        )
    return merged

def _without_tool_data(of, data):
    """Returns data, of's data, without the labels _with_tool_data added to it."""
    added = native.existing_rule(_tool_data(of))
    if not added:
        return data
    keys = {native.package_relative_label(label): True for label in added["data"]}
    return [label for label in data if native.package_relative_label(label) not in keys]

def go_test(name, data = [], tags = [], tools = [], cacheable = False, **kwargs):
    all_files()
    if tools:
        declared = tool_attributes(tools)
        data = _with_tool_data(name, data, declared)
        kwargs["env"] = with_tool_env(kwargs.pop("env", {}), declared)
    _go_test(
        name = name,
        data = merge_data(data, [":all_files", "//:bazel_pins"]),
        tags = test_tags(tags, cacheable = cacheable),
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

def go_test_part(name, of, args, data = None, tools = [], cacheable = False, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with its own args (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part inherits `of`'s env, env_inherit, x_defs, gc_goopts, size, timeout and tags unless it
    gives its own. When data is omitted, a part with no tools drops data the base macro added for
    its tools while keeping caller-owned data; a part naming tools keeps the base data.
    Explicit data replaces inherited data, with all_files, //:bazel_pins and the part's own tool
    data added. Tool activation is per target."""
    base = native.existing_rule(of)
    if not base:
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    if cacheable and "tags" not in kwargs:
        # Opting out is per target, not inherited from `of`; discard its inherited
        # protection, but preserve an external tag supplied on this part itself.
        kwargs["tags"] = [tag for tag in base.get("tags", []) if tag != "external"]
    inherit_env = "env" not in kwargs
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
    if inherit_env and kwargs.get("env"):
        kwargs["env"] = without_tool_env(kwargs["env"])
    declared = tool_attributes(tools)
    if declared.env:
        kwargs["env"] = with_tool_env(kwargs.get("env", {}), declared)
    kwargs["tags"] = test_tags(kwargs.get("tags", []), cacheable = cacheable)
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
        part_data = base["data"] if tools else _without_tool_data(of, base["data"])
    else:
        part_data = merge_data(data, [":all_files", "//:bazel_pins"])
    _go_test(data = _with_tool_data(name, part_data, declared), **common)

def go_vet_darwin(name, data = [], tags = [], tools = [], cacheable = False, job_go_build_cache = False):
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
      tools: the names of bazel/tools/defs.bzl's TOOLS the vet runs, passed to step_test.
      cacheable: opt out of automatic external tagging for this target only, passed to step_test.
      job_go_build_cache: read the Go build cache the job restored (LEGION_GO_BUILD_CACHE=job,
        bazel/tools/with-tools.sh) rather than one of the test's own.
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
        tools = tools,
        cacheable = cacheable,
        env = {"LEGION_GO_BUILD_CACHE": "job"} if job_go_build_cache else {},
    )
