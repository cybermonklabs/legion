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

go_test also holds its package's `all_files` and //:bazel_pins (.bazelversion) in its data. rules_go
puts no source of the package in a test's runfiles, and a test runs in its package's directory of
them, so a test that reads a file beside it (its own sources, a fixture, an extract) finds it there
only through data. Bazel reads the pin as no label, so this is how a change to it reaches every Go
test, and its runfile is where a test that runs in the checkout finds the checkout
(packages/envoy/testcheckout).

go_test and go_test_part take `tools`, the names of the tools (bazel/tools/defs.bzl) the test runs.
Tools, a deadline, a check or a build tag all use the same public test and inner Go test below.
The public test activates its tools before running the checked/tagged runner or the Go binary;
the outer deadline bounds tool setup, the binary and the check together. Tool activation and
daily-compare are per target, not inherited by a part. When data is omitted, a part takes its
inner's data; an explicit data list replaces it, with all_files and bazel_pins added.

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
  deadline:<seconds>, and takes the shortest timeout category that covers it. The inner gets no
  -test.timeout from the wrapper: rules_go sets the inner's Go timeout from TEST_TIMEOUT, which
  deadline.sh sets to the deadline (wrapper.sh, which runs a tagged or checked inner, to the whole
  seconds left of it less one), so t.Deadline(), and each wait a test budgets from it, has what is
  left of the deadline. Go's alarm, which starts inside (*M).Run, so later by what a TestMain does
  before it, and deadline.sh's TERM come within about a second of each other. The TERM reaches
  every process of the run: the inner ignores it (rules_go does when TEST_TIMEOUT is set) while
  the processes the test started stop, and an inner still running prints Go's goroutine dump at
  its alarm. KILL ends the run 30 s after the TERM.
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

# go test passes -test.paniconexit0 to each test binary and rules_go's go_test does not, so a test
# that calls os.Exit(0) before its tests end would pass. It comes first, as go test puts it, since
# Go stops reading flags at the first argument that is not one.
_PANIC_ON_EXIT0 = ["-test.paniconexit0"]

def go_test(name, data = [], tags = [], deadline = None, check = None, tagged = None, tools = [], cacheable = False, **kwargs):
    """A Go test with its package's all_files and //:bazel_pins in data.

    A deadline, a check, a tag or tools gives it one public shell test and one ci-inner Go test.
    tools and cacheable belong to this target. The public test runs the inner with args, env and
    env_inherit, and carries the class, execution and daily-compare tags. Every Go test binary
    takes -test.paniconexit0 first, as go test passes it."""
    all_files()
    kwargs["args"] = _PANIC_ON_EXIT0 + kwargs.get("args", [])
    _go_test_or_wrapper(
        name = name,
        data = merge_data(data, [":all_files", "//:bazel_pins"]),
        tags = tags,
        deadline = deadline,
        check = check,
        tagged = tagged,
        tools = tools,
        cacheable = cacheable,
        attrs = kwargs,
    )

# A wrapper's run attributes belong to its public test. Keep the user's env on the inner too so
# a part can inherit it without inheriting the generated tool env of the public test. Visibility
# is also needed on both: source collectors in another package can name the inner Go test.
_PUBLIC_ATTRS = ["env", "env_inherit", "size", "timeout", "shard_count", "flaky", "local", "visibility"]
_SHARED_ATTRS = ["env", "visibility"]
_TAGGED_TESTS = "//tools/bazelci/cmd/tagged-tests"

def _go_test_or_wrapper(name, data, tags, deadline, check, tagged, tools, cacheable, attrs):
    """Declare one public test; its inner Go test is data, never independently selected."""
    if deadline == None and check == None and tagged == None and not tools:
        _go_test(name = name, data = data, tags = test_tags(tags, cacheable = cacheable), **attrs)
        return
    public = {}
    for attr in _PUBLIC_ATTRS:
        if attr in attrs:
            public[attr] = attrs[attr]
            if attr not in _SHARED_ATTRS:
                attrs.pop(attr)
    public["env"] = dict(public.get("env") or {}, GO_TEST_RUN_FROM_BAZEL = "1")
    if tagged:
        attrs["gotags"] = [tagged] + [tag for tag in attrs.get("gotags", []) if tag != tagged]
    inner = name + "_inner"
    _go_test(name = inner, data = data, tags = ["ci-inner", "manual"], **attrs)

    # No -test.timeout here: rules_go sets the inner's from TEST_TIMEOUT, which deadline.sh and
    # wrapper.sh set (the module docstring says how).
    inner_args = list(attrs.get("args", []))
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
        data = merge_data([":" + inner], merge_data(runner_data, data))
        args = runner_args + ["$(rootpath :%s)" % inner] + inner_args
    else:
        src = ":" + inner
        args = inner_args
    run = dict(
        name = name,
        deadline = deadline,
        data = data,
        args = args,
        tags = tags,
        cacheable = cacheable,
        target_compatible_with = attrs.get("target_compatible_with"),
        **public
    )
    if tools:
        with_tools_test(test = src, tools = tools, **run)
    else:
        deadline_test(src = src, **run)

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# Parts inherit user env and build attributes from the inner, and run attributes from the public
# test. The public test's env also holds generated tool variables: inheriting those would give a
# part tools it did not name, or point LEGION_WRAPPED_TEST at its parent's binary.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout", "tags", "target_compatible_with"]
_BUILD_INHERITS = ["env", "x_defs", "gc_goopts"]
_OWN_TAGS = ["daily-compare"]

def _of(name, of):
    """Return of's public test and its Go build rule, which differ only for a wrapper."""
    base = native.existing_rule(of)
    if not base:
        fail("%s: no go_test %s is written before it in this package" % (name, of))
    inner = native.existing_rule(of + "_inner")
    if base["kind"] == "sh_test" and inner and "ci-inner" in (inner.get("tags") or []):
        return base, inner
    return base, base

def _inherit(attrs, public, build, cacheable):
    """Take only missing attributes. Pairing and opting out of external are each target's own."""
    for attr in _PART_INHERITS:
        source = build if attr in _BUILD_INHERITS else public
        if attr not in attrs and source.get(attr):
            value = source[attr]
            if attr == "tags":
                value = [tag for tag in value if tag not in _OWN_TAGS and not (cacheable and tag == "external")]
            attrs[attr] = value

def go_test_part(name, of, args, data = None, deadline = None, check = None, tools = [], cacheable = False, **kwargs):
    """A part of of's Go test: its sources, dependencies and embedded library with its own args.

    Read build attributes, data and the user's env from the inner of a wrapper, and run
    attributes from its public test. A deadline is inherited unless this part gives its own.
    Tools, check and daily-compare are per target. cacheable drops an inherited external tag,
    never an explicitly supplied one. Explicit data replaces of's data plus all_files and pins."""
    public, build = _of(name, of)
    _inherit(kwargs, public, build, cacheable)
    if build["name"] != public["name"] and "gotags" not in kwargs and build.get("gotags"):
        kwargs["gotags"] = build["gotags"]
    if deadline == None:
        deadline = deadline_of(public)
    common = dict(
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        args = _PANIC_ON_EXIT0 + args,
        **kwargs
    )
    part_data = build["data"] if data == None else merge_data(data, [":all_files", "//:bazel_pins"])
    _go_test_or_wrapper(
        name = name,
        data = part_data,
        tags = common.pop("tags", []),
        deadline = deadline,
        check = check,
        tagged = None,
        tools = tools,
        cacheable = cacheable,
        attrs = common,
    )

def go_tagged_test(name, of, tag, deadline = None, check = None, tools = [], cacheable = False, **attrs):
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
    _inherit(attrs, public, build, cacheable)
    for attr in ["srcs", "deps", "embed", "embedsrcs"]:
        if attr not in attrs and build.get(attr):
            attrs[attr] = build[attr]
    if "data" in attrs:
        all_files()
        data = attrs.pop("data") + [":all_files", "//:bazel_pins"]
    else:
        # `of`'s data (its inner's) already holds the package's all_files and //:bazel_pins.
        data = build["data"]
    tags = attrs.pop("tags", [])
    attrs["args"] = _PANIC_ON_EXIT0 + attrs.get("args", [])
    _go_test_or_wrapper(name = name, data = data, tags = tags, deadline = deadline, check = check, tagged = tag, tools = tools, cacheable = cacheable, attrs = attrs)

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
