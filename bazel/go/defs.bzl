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

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.

A wrapped go_test: go_test and go_test_part given a `deadline`, a `check` or (go_test only) a tag,
and go_tagged_test. The label stays the test's, now of an sh_test, the public test, that runs the
go_test `<name>_inner`, the inner test: the same go_test, tagged ci-inner and manual, so no
wildcard and no selection names it, and only its public test runs it (bazel/test-inventory.sh
holds each ci-inner test to that). Bazel applies a test's args, env, env_inherit, size, timeout,
shard_count, flaky, local and tags only to the test it runs itself, the public one, so each goes
there and passes on to the inner; data and target_compatible_with go on both. The inner keeps its
args too, inert as only its public test runs it, so a reader of a go_test's args
(.github/scripts/go_name_lists.py) still finds each part's list of tests.
- deadline: the hard outer deadline, in whole seconds (//bazel/sh:defs.bzl, deadline_test): the
  public test runs the inner, setup and cleanup included, under //bazel/sh:deadline.sh, is tagged
  deadline:<seconds>, and takes the shortest timeout category that covers it. The inner also gets
  -test.timeout at the deadline less 60 s (for a deadline above 60 s), only for the goroutine
  dump Go prints at it.
- tagged (go_test) or go_tagged_test's tag: the inner is compiled with gotags = [tag], and the
  public test runs only the tag's tests: //tools/bazelci/cmd/tagged-tests names them from the
  package's test files when the test runs, so nothing writes them into a BUILD file.
- check: an executable the public test runs once the inner has passed, over the inner's output.
wrapper.sh runs the inner for a tagged or checked test, and says how.
"""

load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("//bazel/sh:defs.bzl", "deadline_of", "deadline_test", "step_test", "test_tags")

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

def go_test(name, data = [], tags = [], deadline = None, check = None, tagged = None, **kwargs):
    """A go_test, with its package's all_files and //:bazel_pins in its data.

    Args:
      name: the test's name.
      data: the files the test reads beside those.
      tags: the test's tags.
      deadline: the hard outer deadline, in whole seconds: the test becomes a wrapper.
      check: the label of an executable run over the inner's output once it passes: the test
        becomes a wrapper.
      tagged: a build tag: the test becomes a wrapper that runs only the tests of that tag, for a
        package each of whose test files carries it, so the go_test keeps its Gazelle name.
      **kwargs: passed to rules_go's go_test (to the public test, for a wrapper's run attributes).
    """
    all_files()
    _go_test_or_wrapper(
        name = name,
        data = data + [":all_files", "//:bazel_pins"],
        tags = test_tags(tags),
        deadline = deadline,
        check = check,
        tagged = tagged,
        attrs = kwargs,
    )

# The attributes Bazel applies only to the test it runs: a wrapper's go on its public test (args
# too, which the inner also keeps).
_PUBLIC_ATTRS = ["env", "env_inherit", "size", "timeout", "shard_count", "flaky", "local", "visibility"]

# What the public test of a tagged wrapper runs to name the tag's tests.
_TAGGED_TESTS = "//tools/bazelci/cmd/tagged-tests"

def _go_test_or_wrapper(name, data, tags, deadline, check, tagged, attrs):
    """The go_test name; or, given a deadline, a check or a tag, the inner go_test <name>_inner
    and the public test name over it. data and tags are the test's whole (all_files, pins and
    test_tags applied); attrs are its other attributes."""
    if deadline == None and check == None and tagged == None:
        _go_test(name = name, data = data, tags = tags, **attrs)
        return
    public = {}
    for attr in _PUBLIC_ATTRS:
        if attr in attrs:
            public[attr] = attrs.pop(attr)
    # rules_go's go_test gives its test GO_TEST_RUN_FROM_BAZEL=1, the variable on which the test
    # changes to its package's directory (its rundir) before it runs. Bazel runs the public test,
    # never the inner, so the public test passes the variable on to the inner it runs.
    public["env"] = dict(public.get("env") or {}, GO_TEST_RUN_FROM_BAZEL = "1")
    if tagged:
        attrs["gotags"] = [tagged] + [tag for tag in attrs.get("gotags", []) if tag != tagged]
    inner = name + "_inner"
    _go_test(name = inner, data = data, tags = ["ci-inner", "manual"], **attrs)

    inner_args = list(attrs.get("args", []))
    if deadline != None and deadline > 60:
        inner_args = ["-test.timeout=%ds" % (deadline - 60)] + inner_args
    if tagged or check:
        runner_args = []
        runner_data = []
        if tagged:
            runner_args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tagged, native.package_name() or "."]
            runner_data.append(_TAGGED_TESTS)
        if check:
            runner_args += ["--check", "$(rootpath %s)" % check]
            runner_data.append(check)
        src = "//bazel/go:wrapper.sh"
        data = [":" + inner] + runner_data + (list(data) if type(data) == "tuple" else data)
        args = runner_args + ["$(rootpath :%s)" % inner] + inner_args
    else:
        # deadline.sh runs the inner itself.
        src = ":" + inner
        args = inner_args
    deadline_test(
        name = name,
        src = src,
        deadline = deadline,
        data = data,
        args = args,
        tags = tags,
        target_compatible_with = attrs.get("target_compatible_with"),
        **public
    )

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# The attributes a part takes from `of` unless the part gives its own: what its tests read and
# need from the runner (env, the variables it inherits, x_defs stamps) and how long and where they
# may run (size, timeout, tags). A part's tests are some of `of`'s, so each holds for them as it
# holds for `of`. Of a wrapper, x_defs and gc_goopts are its inner's (_BUILD_INHERITS), the others
# its public test's.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout", "tags"]
_BUILD_INHERITS = ["x_defs", "gc_goopts"]

def _of(name, of):
    """The go_test `of` written before name in this package, as (the test that runs, the go_test
    that builds): of's rule twice for a plain go_test, and for a wrapper its public test and its
    inner."""
    base = native.existing_rule(of)
    if not base:
        fail("%s: no go_test %s is written before it in this package" % (name, of))
    inner = native.existing_rule(of + "_inner")
    if base["kind"] == "sh_test" and inner and "ci-inner" in (inner.get("tags") or []):
        return base, inner
    return base, base

def _inherit(attrs, public, build):
    """Each attribute of _PART_INHERITS attrs does not give, from of (public and build, _of's)."""
    for attr in _PART_INHERITS:
        source = build if attr in _BUILD_INHERITS else public
        if attr not in attrs and source.get(attr):
            attrs[attr] = source[attr]

def go_test_part(name, of, args, data = None, deadline = None, check = None, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with its own args (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part reads what `of` reads: `of`'s data, unless `data` names the part's own (the package's
    all_files and //:bazel_pins are added to it); and `of`'s env, env_inherit, x_defs, gc_goopts,
    size, timeout and tags, unless the part gives its own.

    Of a wrapper (a go_test given a deadline, a check or a tag), the part is built from the inner:
    its sources, dependencies, embedded library, data, x_defs, gc_goopts and gotags; it takes the
    rest from the public test. A part of a test with a deadline is a deadline wrapper too, with
    that deadline unless deadline gives its own; check is the part's own, as for go_test."""
    public, build = _of(name, of)
    _inherit(kwargs, public, build)
    if build["name"] != public["name"] and "gotags" not in kwargs and build.get("gotags"):
        kwargs["gotags"] = build["gotags"]
    if deadline == None:
        deadline = deadline_of(public)
    common = dict(
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        args = args,
        **kwargs
    )
    tags = test_tags(common.pop("tags", []))
    if data == None:
        # `of`'s data (its inner's) already holds the package's all_files and //:bazel_pins.
        _go_test_or_wrapper(name = name, data = build["data"], tags = tags, deadline = deadline, check = check, tagged = None, attrs = common)
    else:
        go_test(name = name, data = data, tags = tags, deadline = deadline, check = check, **common)

def go_tagged_test(name, of, tag, deadline = None, check = None, **attrs):
    """The tests of the build tag `tag` of the package of the go_test `of`, written before it in
    this package: a wrapper whose inner is `of` compiled with gotags = [tag], and whose public test
    runs only the tests in the package's files constrained by `//go:build <tag>` alone, which
    //tools/bazelci/cmd/tagged-tests names when the test runs (it refuses a constraint that names
    the tag in another shape, and a package with no such test). For a package each of whose test
    files carries the tag, give go_test `tagged` instead, which keeps the plain label.

    It takes, unless it gives its own, `of`'s sources, dependencies, embedded library, data and
    the attributes a go_test_part inherits (env, env_inherit, x_defs, gc_goopts, size, timeout,
    tags), from `of`'s inner for a wrapper; never `of`'s race, as a tagged run is a plain one.

    Args:
      name: the public test's name.
      of: the go_test whose package's tests it runs.
      tag: the build tag.
      deadline: the hard outer deadline, in whole seconds.
      check: the label of an executable run over the inner's output once it passes.
      **attrs: the test's own attributes, which win over `of`'s.
    """
    public, build = _of(name, of)
    _inherit(attrs, public, build)
    for attr in ["srcs", "deps", "embed", "embedsrcs"]:
        if attr not in attrs and build.get(attr):
            attrs[attr] = build[attr]
    if "data" in attrs:
        all_files()
        data = attrs.pop("data") + [":all_files", "//:bazel_pins"]
    else:
        # `of`'s data (its inner's) already holds the package's all_files and //:bazel_pins.
        data = build["data"]
    tags = test_tags(attrs.pop("tags", []))
    _go_test_or_wrapper(name = name, data = data, tags = tags, deadline = deadline, check = check, tagged = tag, attrs = attrs)

def go_tagged_inner(name, of, tag):
    """Only the inner test of a tagged wrapper, for a wrapper macro of its own: the go_test name
    (`<its public test>_inner`), `of`'s sources, dependencies, embedded library, data, x_defs,
    gc_goopts and target_compatible_with (its inner's, for a wrapper) compiled with
    gotags = [tag], tagged ci-inner and manual. The public test holds it in its data and carries
    every attribute of the run (bazel/test-inventory.sh names one left on the inner alone)."""
    _, build = _of(name, of)
    _go_test(
        name = name,
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        data = build["data"],
        x_defs = build.get("x_defs", {}),
        gc_goopts = build.get("gc_goopts", []),
        gotags = [tag],
        target_compatible_with = build.get("target_compatible_with", []),
        tags = ["ci-inner", "manual"],
    )

def go_vet_darwin(name, data = [], tags = [], deadline = None):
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
      deadline: the hard outer deadline of the vet, in seconds (step_test).
    """
    directory = native.package_name()
    root = "../" * (directory.count("/") + 1)
    step_test(
        name = name,
        timeout = "long",
        deadline = deadline,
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
