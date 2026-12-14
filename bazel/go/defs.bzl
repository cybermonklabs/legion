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

go_test and go_test_part take `tools`, the names of the tools (bazel/tools/defs.bzl) the test runs.
A target that names tools is a with_tools_test of that name, which runs the go_test `<name>_inner`
with them: the wrapper holds the tools' data and env and the target's tags, and runs as the target
(its args, env, env_inherit, flaky, shard_count, size, timeout). It is also tagged wraps-go-test,
the tag by which .github/actions/bazel-test reads that sh_test's result as a Go test's: the wrapped
binary writes the wrapper's own test.log. `<name>_inner` holds everything else and keeps those run
attributes too, so it reads as the go_test the target is without tools; its one tag is manual, so
no wildcard runs it on its own. A go_test_part whose `of` is such a target reads its base from
`<of>_inner` and its tags from `of`. When data is omitted, a part takes the data of its base; an
explicit data list replaces it, with all_files and bazel_pins added. Tool activation is per target:
a part runs only the tools it names.

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.
"""

load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("//bazel/sh:defs.bzl", "step_test", "test_tags")
load("//bazel/tools:defs.bzl", "merge_data", "with_tools_test")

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

def _wrapped(name):
    """The name of the go_test that the target name runs through with_tools_test."""
    return name + "_inner"

# The attributes of how a test runs, which the with_tools_test of a target that names tools takes.
# The wrapped go_test keeps them as well: `bazel test` of it alone runs as the target does without
# tools, go_test_part reads a base from it, and readers of the args of go_test rules
# (.github/scripts/go_name_lists.py) read them there. Bazel passes a target's args to that target's
# executable only, so the wrapped binary runs with the wrapper's args, given once.
_RUN_ATTRS = ["args", "env", "env_inherit", "flaky", "shard_count", "size", "timeout", "visibility"]

# The tag of the with_tools_test of a Go test. .github/actions/bazel-test converts the test.log of an
# sh_test's result into Go test events only where its target carries this tag, since any other
# sh_test may run anything.
_WRAPS_GO_TEST = "wraps-go-test"

# go test passes -test.paniconexit0 to each test binary and rules_go's go_test does not, so a test
# that calls os.Exit(0) before its tests end would pass. It comes first, as go test puts it, since
# Go stops reading flags at the first argument that is not one.
_PANIC_ON_EXIT0 = ["-test.paniconexit0"]

def _go_test_with_tools(name, data, tags, tools, cacheable, kwargs):
    """Declares the go_test _wrapped(name), tagged manual alone, and the test name: the
    with_tools_test that runs it with tools, the tags, _WRAPS_GO_TEST and the run attributes of
    kwargs."""
    _go_test(name = _wrapped(name), data = data, tags = ["manual"], **kwargs)
    run = {attr: kwargs[attr] for attr in _RUN_ATTRS if attr in kwargs}

    # rules_go's go_test sets GO_TEST_RUN_FROM_BAZEL in its own run environment, which Bazel reads
    # only where it runs that go_test itself; without it the binary stays in the runfiles root
    # instead of changing to its package's directory, where its tests read their files.
    run["env"] = dict(run.get("env", {}), GO_TEST_RUN_FROM_BAZEL = "1")
    with_tools_test(
        name = name,
        test = ":" + _wrapped(name),
        tools = tools,
        tags = [tag for tag in tags if tag != _WRAPS_GO_TEST] + [_WRAPS_GO_TEST],
        cacheable = cacheable,
        **run
    )

def go_test(name, data = [], tags = [], tools = [], cacheable = False, **kwargs):
    all_files()
    kwargs["args"] = _PANIC_ON_EXIT0 + kwargs.get("args", [])
    data = merge_data(data, [":all_files", "//:bazel_pins"])
    if tools:
        _go_test_with_tools(name, data, tags, tools, cacheable, kwargs)
    else:
        _go_test(name = name, data = data, tags = test_tags(tags, cacheable = cacheable), **kwargs)

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# The attributes a part takes from `of` unless the part gives its own: what its tests read and
# need from the runner (env, the variables it inherits, x_defs stamps) and how long and where they
# may run (size, timeout, and tags but _OWN_TAGS). A part's tests are some of `of`'s, so each holds
# for them as it holds for `of`.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout"]

# The tags a part never takes from `of`: whether the scheduled run on main compares a target's
# cached and fresh results (bazel-cache daily) is that target's own, as its tools are, and so is
# _WRAPS_GO_TEST, which a part has only where it names tools itself.
_OWN_TAGS = ["daily-compare", _WRAPS_GO_TEST]

def _part_base(name, of):
    """The go_test of `of`, and the tags `of` runs with: where `of` names tools, `of` is a
    with_tools_test, and its wrapped go_test _wrapped(of) holds every attribute but the tags."""
    base = native.existing_rule(of)
    if base and base["kind"] == "go_test":
        return base, base.get("tags", [])
    wrapped = native.existing_rule(_wrapped(of))
    if not base or not wrapped or wrapped["kind"] != "go_test":
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    return wrapped, base.get("tags", [])

def go_test_part(name, of, args, data = None, tools = [], cacheable = False, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with its own args (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part inherits `of`'s env, env_inherit, x_defs, gc_goopts, size, timeout and tags (but
    daily-compare and wraps-go-test) unless it gives its own. When data is omitted, it takes the
    data of `of`'s go_test; explicit data replaces it, with all_files and //:bazel_pins added.
    Tools are per target: a part that names tools is a with_tools_test, as a go_test that names
    them is."""
    base, base_tags = _part_base(name, of)
    tags = kwargs.pop("tags", None)
    if tags == None:
        # Opting out is per target, not inherited from `of`: a cacheable part discards its
        # inherited protection, but keeps an external tag supplied on this part itself.
        tags = [tag for tag in base_tags if tag not in _OWN_TAGS and not (cacheable and tag == "external")]
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
    common = dict(
        srcs = base["srcs"],
        embed = base.get("embed", []),
        embedsrcs = base.get("embedsrcs", []),
        deps = base.get("deps", []),
        args = _PANIC_ON_EXIT0 + args,
        **kwargs
    )
    part_data = base["data"] if data == None else merge_data(data, [":all_files", "//:bazel_pins"])
    if tools:
        _go_test_with_tools(name, part_data, tags, tools, cacheable, common)
    else:
        _go_test(name = name, data = part_data, tags = test_tags(tags, cacheable = cacheable), **common)

def go_vet_darwin(name, data = [], tags = []):
    """The darwin vet of the Go module whose root is this package.

    One GOOS=darwin GOARCH=arm64 go vet for each tag set .github/scripts/go_build_tags.py reads
    off the module's own build constraints, run in the checkout by the host go (step_test), so its
    data are what that go reads: the module's tree, go_build_tags.py, go-vet-tool.sh, //:go_work
    (the root go.work and the module files it binds, which choose the toolchain and each module's
    version) and the trees of the other modules this one imports through go.work. Each vet runs
    cmd/vet through .github/scripts/go-vet-tool.sh, which keeps the tag set out of the key go vet
    caches each package's vet under, so a package that two sets build alike is vetted once (that
    script says why).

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
            "tool=$$(go env GOTOOLDIR)/vet; " +
            "flags=$$(python3 " + root + ".github/scripts/go_build_tags.py . darwin arm64); " +
            "while IFS= read -r flag; do echo \"Vetting for darwin with $$flag\"; " +
            "GOOS=darwin GOARCH=arm64 GO_VET_TOOL=\"$$tool\" go vet -vettool=" + root +
            ".github/scripts/go-vet-tool.sh \"$$flag\" ./...; done <<< \"$$flags\"",
        ],
        data = [
            ":tree",
            "//.github/scripts:go-vet-tool.sh",
            "//.github/scripts:go_build_tags.py",
            "//:go_work",
        ] + data,
        directory = directory,
        tags = tags + [
            "no-sandbox",
            "requires-network",
        ],
    )
