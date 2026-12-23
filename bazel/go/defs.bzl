"""The Go rules Gazelle writes, through `# gazelle:map_kind` in //:BUILD.bazel.

Each is rules_go's rule of the same name, and each also declares its package's `all_files`, once:
a filegroup of every file of the package (`glob(["**"])`, which stops at a subpackage, so each file
of the repository is in exactly one package's `all_files`). A test that reads a whole tree holds
the tree's aggregate, `tree`, which holds the `all_files` of every package under its directory.

Each also declares its package's `context_files`, once: every file of the package but its Go test
files and its testdata (CONTEXT_EXCLUDED), which the root .dockerignore drops from the context of
an image build that copies packages/daemon or packages/envoy. An image target holds the
`context_tree` of such a directory, which holds the `context_files` of every package under it, so a
change to a test file or to testdata alone reaches no image target.

Each also declares its package's `go_files`, once: every non-test Go file of the package, whatever
its build constraint, by a glob, since a go_library's srcs leave out each file whose constraint
Gazelle reads as false. A step that reads every non-test Go file of a module holds the `go_tree` of
the module's directory, which holds the `go_files` of every package under it outside a Go module
of its own below it, and what those packages' Go targets read besides (`go_tree_srcs`).

The checksum check uses `go_import_tree`: Go sources including tests, and every `go.mod`.
Unlike `go_tree`, it includes nested modules so their `go.mod` files still mark module boundaries.

Each also declares its package's `go_archive_tree`, testonly, which holds no file: the compiled
packages of the package's go_library targets, testonly ones included, and of every package under
it outside a Go module of its own below it, as `go_tree` bounds its files, with everything they
import. A go_export_data (bazel/go/export_data.bzl) over a module directory's `go_archive_tree`
holds the export data of every go_library of the module.

all_files() declares the aggregates of every package, and every package calls it: through
these rules, or by hand where no rule of this file declares its targets (a package without Go).
Each aggregate holds what its package gives it and the aggregate of each subpackage directly below
it (for go_tree and go_archive_tree, that subpackage's go_subtree or go_archive_subtree), so no file
lists the packages of a directory: a package added below one is in its aggregates through its own
all_files().

Each also declares its package's `test_files`, once: every file of the package but its BUILD file
and its top-level documents (TEST_EXCLUDED: BUILD, BUILD.bazel, *.md at the package's top; a
document under testdata or another directory is a fixture and stays).

Each also declares its package's sleep_rule test, once, where it holds a TypeScript test file the
sleep rule of the TypeScript tests reads (packages/test-fixtures/sleep-rule/sleep_rule.bzl), so a
package that gains its first such file gets the test with no edit.

go_test also holds its package's `test_files` and //:bazel_pins (.bazelversion) in its data.
rules_go puts no source of the package in a test's runfiles, and a test runs in its package's
directory of them, so a test that reads a file beside it (its own sources, a fixture, an extract)
finds it there only through data. The bytes of the package's BUILD file and top-level documents
are no input of a Go test of the package that does not name them in its data (the file, or
:all_files): an edit to a document, or to a part of the BUILD file no rule of the test reads (a
comment, another target), changes no such test's key, while an edit to the test's own attributes
(its args, deps or data) still does, and an external test still runs on every route that requests
it. A test that lists its own directory lists only the files it reads (filepath.Glob("*.go") for
its Go files, which test_files holds), since a listing of everything would see fewer files and
could pass having read less; a file test_files leaves out, it names in its data. Bazel reads the
pin as no label, so this is how a change to it reaches every Go test, and its runfile is where a
test that runs in the checkout finds the checkout (packages/envoy/testcheckout).

go_test with `services` starts its servers with rules_itest. `<name>_inner` is the manual,
ci-inner Go test; `<name>_run` runs it after service health checks. The public label is a
service_test, or a timed_service_test around `<name>_service` when a deadline is set. The timed
wrapper covers service startup and cleanup as well as the test. Both public forms name the inner
Go target directly in data, alongside the files used by the test and its environment.

go_test and go_test_part take `tools`, the names of the tools (bazel/tools/defs.bzl) the test runs.
Tools, deadlines, checks and tags compose with services. A part inherits its base's services
unless it selects its own; tools and checks are per target.

go_test and go_test_part take `race_memory_limit_kb`, a memory cap in kB: the public test runs its
inner under bazel/tools/race_memory.py, through bazel/tools/with-tools.sh after the tools are
resolved, and fails when the largest process of the inner's tree passes the cap, also when every
test passed (race_memory_attributes). With services, the servers are svcinit's children, outside
that tree. The cap is per target, as tools are: a part takes none from its base.

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.
go_code_rules_vet is the linux vet of packages/envoy with its code-rule analyzers, one test that
loops over the tag sets, and go_analysis_test the go_test of a package of those analyzers, with a
part of its own for the census tests that stat the module's files, whose data is their paths alone.

A wrapped go_test: a test with services, tools, a memory cap, a deadline, a check or a tag, and
go_tagged_test.
Its public label runs the go_test `<name>_inner`, the inner test: the same go_test, tagged
ci-inner and manual, so no
wildcard and no selection names it, and only its public test runs it (bazel/test-inventory.sh
holds each ci-inner test to that). Bazel applies a test's args, env, env_inherit, size, timeout,
shard_count, flaky, local and tags only to the test it runs itself, the public one, so each goes
there and passes on to the inner; data and target_compatible_with go on both. The inner keeps its
args too, inert as only its public test runs it, so a reader of a go_test's args
(.github/scripts/go_name_lists.py) still finds each part's list of tests; with shared_inner it
keeps none, and a go_test_part with shared runs the same inner, compiled and linked once, with args
of its own (the wrapper names the inner in its args, or in LEGION_WRAPPED_TEST when it runs tools,
and that reader reads either).
- deadline: the hard outer deadline, in whole seconds (//bazel/sh:defs.bzl, deadline_test): the
  public test runs the inner, setup and cleanup included, under //bazel/sh:deadline.sh, is tagged
  deadline:<seconds>, and takes the shortest timeout category that covers it. The inner gets no
  -test.timeout from the wrapper: rules_go sets the inner's Go timeout from TEST_TIMEOUT, which
  deadline.sh sets to its budget, the deadline less 5 s (wrapper.sh, which runs a tagged or checked
  inner, to the whole seconds left of that budget less one), so t.Deadline(), and each wait a test
  budgets from it, has what is left of the budget. Go's alarm starts inside (*M).Run, so later by
  what a TestMain does before it; every TestMain runs its tests through testwait.Run
  (packages/envoy/testwait/run.go), which first shortens the alarm to the budget's end
  (LEGION_DEADLINE_END), and a check holds every TestMain of the repository to that. So the alarm,
  which prints every goroutine's stack, comes about 5 s before deadline.sh's TERM, and a wait of
  testwait gives up 30 s before the alarm. The TERM reaches every process of the run: the inner
  ignores it (rules_go does when TEST_TIMEOUT is set) while the processes the test started stop,
  and a service runner kills its inner on it. KILL ends the run 30 s after the TERM.
- tagged (go_test) or go_tagged_test's tag: the inner is compiled with gotags = [tag], and the
  public test runs only the tag's tests: //tools/bazelci/cmd/tagged-tests names them from the
  package's test files when the test runs, so nothing writes them into a BUILD file.
- check: an executable the public test runs once the inner has passed, over the inner's output.
wrapper.sh runs the inner for a tagged or checked test, and says how.
"""

load("//packages/test-fixtures/sleep-rule:sleep_rule.bzl", "sleep_rule_test")
load("@bazel_skylib//lib:shell.bzl", "shell")
load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("@rules_itest//:itest.bzl", "service_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:export_data.bzl", "go_archive_tree")
load("//bazel/go:services.bzl", "JOB_URLS", "SERVICES", "external_job_env_inherit", "service_data", "service_env", "service_test_tags")
load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/sh:defs.bzl", "DOCKER_ENV", "IMAGE_TAG", "deadline_of", "deadline_test", "docker_images_check", "service_deadline_test", "step_test", "test_tags", "without_docker")
load("//bazel/tools:defs.bzl", "image_attributes", "merge_data", "race_memory_attributes", "tool_attributes", "with_tools_test")
load("//packages/envoy:source_checks.bzl", "envoy_source_checks")
load("//tools:source_checks.bzl", "tools_source_checks")

# The services a go_test may name (bazel/go/services.bzl, which harness_test and deadline_test
# read too).
_SERVICES = SERVICES

# The tag of a go_test whose selected tests need no running server, though its sources reach a
# server's helper. Such a target names no services, and no variable a service of _SERVICES gives as
# its server's URL, nor any of JOB_URLS, reaches it: it names none in env or env_inherit, and the
# macros add none of JOB_URLS to its env_inherit.
NO_TEST_SERVICES = "no-test-services"

def _service_variables():
    """Each variable a service of _SERVICES gives a test, and each of JOB_URLS, sorted."""
    names = list(JOB_URLS)
    for service in _SERVICES.values():
        for key in service.env:
            if key not in names:
                names.append(key)
    return sorted(names)

def no_services_env(name, services, env, env_inherit, inherited = []):
    """The env and env_inherit of the go_test `name`, tagged NO_TEST_SERVICES.

    No service URL variable is in its env or env_inherit. A URL variable the caller gives a value,
    or inherits, is refused rather than dropped; one that go_test_part copied from its `of`
    (`inherited` names "env" or "env_inherit") is dropped, since the part's own tests need no
    server.

    Returns:
      struct(env, env_inherit, error), error "" when the target holds the tag's rules.
    """
    if services:
        return struct(env = env, env_inherit = env_inherit, error = "go_test %s: it is tagged %s, its tests need no server, and services names %s" % (name, NO_TEST_SERVICES, ", ".join(services)))
    variables = _service_variables()
    for key in variables:
        if env.get(key) and "env" not in inherited:
            # The value is not named: a server's URL may hold its password.
            return struct(env = env, env_inherit = env_inherit, error = "go_test %s: it is tagged %s, and env gives %s a value: its tests need no server, so it takes no server's URL" % (name, NO_TEST_SERVICES, key))
        if key in env_inherit and "env_inherit" not in inherited:
            return struct(env = env, env_inherit = env_inherit, error = "go_test %s: it is tagged %s, and env_inherit names %s, the URL of a job's server: its tests need no server, so it inherits no server's URL" % (name, NO_TEST_SERVICES, key))
    return struct(
        env = {key: value for key, value in env.items() if key not in variables},
        env_inherit = [variable for variable in env_inherit if variable not in variables],
        error = "",
    )

def part_services(services, tags, of_services):
    """The services go_test_part gives a part, from the part's own `services` and tags and the
    services its `of` starts.

    A part that names its services, [] among them, starts those; one tagged NO_TEST_SERVICES that
    names none starts none; any other part starts `of`'s. A part tagged NO_TEST_SERVICES that names
    a service keeps it, so _test hands it to no_services_env, which refuses it.

    Args:
      services: the part's own `services`, or None where it names none.
      tags: the part's tags, its own or those it takes from `of`.
      of_services: the names _SERVICES gives the services `of` starts, [] for a go_test with none.

    Returns:
      The names of the services the part starts.
    """
    if services != None:
        return services
    if NO_TEST_SERVICES in tags:
        return []
    return of_services

# How long and how a test runs, which the service_test takes from the inner test: Bazel times and
# shards the service_test, and svcinit passes TEST_SHARD_* on to the test it runs.
_SERVICE_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]

def _label(name):
    return "//%s:%s" % (native.package_name(), name)

def _services_of(test):
    """The names _SERVICES gives the services of the service_test `test`, an existing_rule."""
    names = {str(Label(service.label)): name for name, service in _SERVICES.items()}
    services = []
    for label in test["services"]:
        key = str(native.package_relative_label(label))
        if key not in names:
            fail("%s starts %s, which is no service of bazel/go/defs.bzl's go_test" % (_label(test["name"]), key))
        services.append(names[key])
    return services

# The files the root .dockerignore drops from an image build's context: testdata wherever it is
# (`**/testdata/**`), and the Go test files of packages/daemon and packages/envoy
# (`packages/daemon/**/*_test.go`, `packages/envoy/**/*_test.go`). An image target takes a
# package's context_files only where its context drops every file CONTEXT_EXCLUDED matches in that
# package, and .github/scripts/check-image-trigger-paths.sh holds the target's data to every file
# the context keeps, so a package whose kept file this leaves out fails that check.
CONTEXT_EXCLUDED = ["**/*_test.go", "**/testdata/**"]

# The files of a package that no Go test holds unless it names them in its data: its BUILD file and
# its top-level documents. A glob's * stops at a slash, so a document under testdata stays a
# fixture of the package's tests.
TEST_EXCLUDED = ["BUILD", "BUILD.bazel", "*.md"]

def all_files(include_sleep_rule = True):
    """The package's filegroups and their recursive aggregates, once.

    Also declares the sleep_rule test where it holds a TypeScript test file in the rule's scope,
    unless include_sleep_rule is False.
    """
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
    if not native.existing_rule("test_files"):
        # Empty where the package holds only its BUILD file and documents.
        native.filegroup(
            name = "test_files",
            srcs = native.glob(["**"], exclude = TEST_EXCLUDED, allow_empty = True),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("go_files"):
        # Empty where the package holds only tests, or no Go at all.
        native.filegroup(
            name = "go_files",
            srcs = native.glob(["**/*.go"], exclude = ["**/*_test.go"], allow_empty = True),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("go_import_files"):
        native.filegroup(
            name = "go_import_files",
            srcs = native.glob(["**/*.go", "**/go.mod"], allow_empty = True),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("tree"):
        _aggregates()
    if include_sleep_rule and not native.existing_rule("sleep_rule"):
        sleep_rule_test()
    if (native.package_name() == "packages/envoy" or native.package_name().startswith("packages/envoy/")) and not native.existing_rule("envoy_gofmt_subtree"):
        envoy_source_checks()
    if (native.package_name() == "tools" or native.package_name().startswith("tools/")) and not native.existing_rule("tools_gofmt_subtree"):
        tools_source_checks()

def _aggregates():
    """The package's aggregates. Each holds the package's own filegroup, or its go_library targets
    for go_archive_tree, and the same aggregate of each subpackage directly below it
    (native.subpackages: a package under this one with no package between them), which holds those
    of its own subpackages in turn. go_tree and go_archive_tree take a subpackage's go_subtree or
    go_archive_subtree instead, which give nothing where a Go module of its own starts."""
    package = native.package_name()
    prefix = "//" + package + "/" if package else "//"
    below = native.subpackages(include = ["**"], allow_empty = True)
    native.filegroup(
        name = "tree",
        srcs = [":all_files"] + [prefix + sub + ":tree" for sub in below],
        visibility = ["//visibility:public"],
    )
    native.filegroup(
        name = "context_tree",
        srcs = [":context_files"] + [prefix + sub + ":context_tree" for sub in below],
        visibility = ["//visibility:public"],
    )
    native.filegroup(
        name = "go_import_tree",
        srcs = [":go_import_files"] + [prefix + sub + ":go_import_tree" for sub in below],
        visibility = ["//visibility:public"],
    )

    # A go.mod below this package's directory starts a Go module of its own. A subpackage that
    # holds one, or lies below one, gives this package's go_tree and go_archive_tree nothing through
    # its go_subtree or go_archive_subtree. A package of such a module still reaches them as the
    # source or archive of a package here that imports it (go_tree_srcs, an archive's imports), and
    # go_files' glob, which stops at no go.mod, takes the Go files of one in this package's own
    # directories.
    modules = [path[:-len("go.mod")] for path in native.glob(["**/go.mod"], allow_empty = True) if path != "go.mod"]
    go_below = [sub for sub in below if not [module for module in modules if sub.startswith(module)]]
    module_root = native.glob(["go.mod"], allow_empty = True)
    native.filegroup(
        name = "go_tree",
        srcs = [":go_files", ":go_tree_srcs"] + [prefix + sub + ":go_subtree" for sub in go_below],
        visibility = ["//visibility:public"],
    )

    # What this package gives the go_tree of the package above it: its go_tree, or nothing where
    # it is the root of a Go module of its own.
    native.filegroup(
        name = "go_subtree",
        srcs = [] if module_root else [":go_tree"],
        visibility = ["//visibility:public"],
    )
    _go_tree_srcs(
        name = "go_tree_srcs",
        visibility = ["//visibility:public"],
    )
    _go_archive_tree(
        name = "go_archive_tree",
        trees = [prefix + sub + ":go_archive_subtree" for sub in go_below],
        visibility = ["//visibility:public"],
    )

    # What this package gives the go_archive_tree above it, as go_subtree gives go_tree. A
    # filegroup would drop the provider, so it is a go_archive_tree too.
    go_archive_tree(
        name = "go_archive_subtree",
        testonly = True,
        trees = [] if module_root else [":go_archive_tree"],
        visibility = ["//visibility:public"],
    )

def _go_tree_srcs_impl(name, visibility):
    rules = native.existing_rules().values()
    binaries = sorted([rule["name"] for rule in rules if rule["kind"] == "go_binary" and not rule.get("testonly")])
    libraries = sorted([rule["name"] for rule in rules if rule["kind"] == "go_library" and not rule.get("testonly")])
    targets = binaries or libraries
    if not targets:
        # A package with no Go target reads nothing that go_tree's globs miss.
        native.filegroup(name = name, visibility = visibility)
        return
    go_srcs(
        name = name,
        deps = [":" + target for target in targets],
        visibility = visibility,
    )

# What go_tree's globs miss: a go_srcs (bazel/go/srcs.bzl) over the package's go_library targets, or
# its go_binary targets where it has any (Gazelle makes a main package's go_library private, and its
# binary embeds it), which holds the files they embed and the sources of every package of this
# repository they import. Testonly targets are left out: go_tree_srcs is not testonly, so it cannot
# depend on one. A finalizer, since it reads every rule of the package.
_go_tree_srcs = macro(
    implementation = _go_tree_srcs_impl,
    finalizer = True,
    doc = "The go_srcs over the package's go_binary targets, or its go_library targets without one.",
)

def _go_archive_tree_impl(name, visibility, trees):
    rules = native.existing_rules().values()
    go_archive_tree(
        name = name,
        testonly = True,
        libraries = sorted([":" + rule["name"] for rule in rules if rule["kind"] == "go_library"]),
        trees = trees,
        visibility = visibility,
    )

# The go_archive_tree (bazel/go/export_data.bzl) over the package's go_library targets and trees.
# Testonly, so it holds the testonly libraries too: a package of the module can import a test
# helper, and a go_export_data over the module's aggregate needs that helper's export data. A
# finalizer, since it reads every rule of the package.
_go_archive_tree = macro(
    implementation = _go_archive_tree_impl,
    attrs = {
        "trees": attr.label_list(
            configurable = False,
            doc = "The go_archive_subtree of each subpackage directly below the package in its Go module.",
        ),
    },
    finalizer = True,
    doc = "The go_archive_tree over the package's go_library targets, testonly ones included, and trees.",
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

def go_test(name, data = [], tags = [], deadline = None, check = None, tagged = None, tools = [], cacheable = False, services = [], images = [], shared_inner = False, shards = None, race_memory_limit_kb = None, **kwargs):
    """A Go test with its package's test_files and //:bazel_pins in data.

    A deadline, a check, a tag, tools, images or shards gives it one public shell test and one
    ci-inner Go test. tools, images and cacheable belong to this target. The public test runs the
    inner with args, env and env_inherit, and carries the class and execution tags. Every Go test
    binary takes -test.paniconexit0 first, as go test passes it. shared_inner leaves the args off the
    inner, on the public test alone, so a go_test_part with shared runs the same binary with its own
    args (bazel/test-inventory.sh holds an inner's args to every test that runs it). images, with
    the tag requires-docker, are the oci_load targets (bazel/images) of the containers the test
    starts, loaded into its Docker before it runs (bazel/sh/defs.bzl says what the tag gives a
    test). race_memory_limit_kb, a memory cap in kB, wraps it too (the module docstring).

    shards, a count of 2 or more, splits the inner's tests into that many public tests of one inner,
    compiled and linked once: `name` runs shard 1 and `<name>_shard_<n>` shard n, each through
    wrapper.sh --shard, which hands rules_go's test main its shard (TEST_SHARD_INDEX and
    TEST_TOTAL_SHARDS), so the binary runs the tests whose place in its list falls to that shard.
    Each shard is a test target of its own with every attribute of the test, so CI places each in a
    leg as it places any test, where Bazel's shard_count would run every shard of one target in one
    leg. A test added, renamed or removed lands in a shard with no edit here. `<name>_shards_test`
    holds the binary to the deal: each test it lists in exactly one shard (shard-partition-check.sh)."""
    all_files()
    kwargs["args"] = _PANIC_ON_EXIT0 + kwargs.get("args", [])
    _go_test_or_wrapper(
        name = name,
        data = merge_data(data, [":test_files", "//:bazel_pins"]),
        tags = tags,
        deadline = deadline,
        check = check,
        tagged = tagged,
        tools = tools,
        cacheable = cacheable,
        services = services,
        images = images,
        race_memory_limit_kb = race_memory_limit_kb,
        attrs = kwargs,
        keep_inner_args = not shared_inner,
        shards = shards,
    )

# The paths of the files of the Envoy module, packages/envoy, each the same empty file
# (bazel/tree_names.bzl): the data of a go_analysis_test's census part.
_MODULE_NAMES = "//packages/envoy:go_tree_names"

def go_analysis_test(name, tools = [], census = [], **kwargs):
    """The go_test of a package of code-rule analyzers (packages/envoy/internal/lint), the kind
    Gazelle writes there (that directory's `# gazelle:map_kind`), so a new analyzer's test needs no
    hand edit. analysistest loads a test's testdata packages with go list, so a test whose package
    has a testdata directory runs the declared go (the tool go, bazel/tools/defs.bzl); the
    inventory test of internal/lint itself, which has none, runs no go and declares none.

    census names the tests that stat each file or package directory of the module the analyzer's
    data names, and read none of them (linttest.RequireFiles, RequirePackages). They run in
    `<name less _test>_census_test`, a go_test_part (shared) on this test's binary whose data is
    the module's paths alone (_MODULE_NAMES), and this test skips them and holds no file of the
    module. So an edit to a file of the module changes the key of neither, and Bazel answers the
    census part from its cache; a file added, moved or deleted changes the census part's key alone."""
    if native.glob(["testdata/**"], allow_empty = True) and "go" not in tools:
        tools = tools + ["go"]
    if not census:
        go_test(name = name, tools = tools, **kwargs)
        return
    if "args" in kwargs or "shared_inner" in kwargs:
        fail("%s: census gives this test its args (-test.skip of the census) and shared_inner, so it takes neither" % name)
    go_test(name = name, tools = tools, args = ["-test.skip", anchored(census)], shared_inner = True, **kwargs)
    go_test_part(
        name = (name[:-len("_test")] if name.endswith("_test") else name) + "_census_test",
        of = name,
        args = ["-test.run", anchored(census)],
        data = [_MODULE_NAMES],
        deadline = 300,
        shared = True,
    )

# A wrapper's run attributes belong to its public test. Keep the user's env on the inner too so
# a part can inherit it without inheriting the generated tool env of the public test. Visibility
# is also needed on both: source collectors in another package can name the inner Go test.
_PUBLIC_ATTRS = ["env", "env_inherit", "size", "timeout", "shard_count", "flaky", "local", "visibility"]
_SHARED_ATTRS = ["env", "visibility"]
_TAGGED_TESTS = "//tools/bazelci/cmd/tagged-tests"

def _go_test_or_wrapper(name, data, tags, deadline, check, tagged, tools, cacheable, attrs, services = [], images = [], inherited = [], keep_inner_args = True, shards = None, race_memory_limit_kb = None):
    """Declare one public test, or with shards one a shard; its inner Go test is never independently selected."""
    if shards != None and (type(shards) != "int" or shards < 2):
        fail("%s: shards is the count of the test's shards, a whole number of 2 or more, not %r" % (name, shards))
    if shards != None and "shard_count" in attrs:
        fail("%s: give it shards or shard_count, not both: Bazel would shard each of its shards again" % name)
    docker_images_check("go_test " + _label(name), tags, images, env = attrs.get("env", {}))
    env = attrs.get("env", {})
    env_inherit = attrs.get("env_inherit", [])
    if "env_inherit" in inherited:
        # A part's copy of its base's: no job's server URL, and no test Docker's settings where it
        # starts no image (bazel/tools/defs.bzl gives a requires-docker test DOCKER_ENV).
        env_inherit = [key for key in env_inherit if key not in JOB_URLS and (images or key not in DOCKER_ENV)]
    if NO_TEST_SERVICES in tags:
        given = no_services_env(_label(name), services, env, env_inherit, inherited)
        if given.error:
            fail(given.error)
        env, env_inherit = given.env, given.env_inherit
    elif not services and "external" in test_tags(tags, cacheable = cacheable):
        env_inherit = external_job_env_inherit(env_inherit, env)
    attrs["env"] = env
    attrs["env_inherit"] = env_inherit
    if deadline == None and check == None and tagged == None and not tools and not services and not images and not shards and race_memory_limit_kb == None:
        if not keep_inner_args:
            fail("%s: shared_inner keeps the args off a wrapper's inner, and this go_test has no wrapper: give it a deadline" % name)
        _go_test(name = name, data = data, tags = test_tags(tags, cacheable = cacheable), **attrs)
        return
    if services:
        data = service_data(services, data)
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

    # Every shard passes the args, so with shards the inner keeps none (as shared_inner).
    keep_inner_args = keep_inner_args and not shards
    _go_test(name = inner, data = data, tags = ["ci-inner", "manual"], **(attrs if keep_inner_args else {key: value for key, value in attrs.items() if key != "args"}))

    # No -test.timeout here: rules_go sets the inner's from TEST_TIMEOUT, which deadline.sh and
    # wrapper.sh set (the module docstring says how).
    _public_tests(name, inner, list(attrs.get("args", [])), data, tags, deadline, check, tagged, shards, tools, images, services, cacheable, public, attrs.get("target_compatible_with"), race_memory_limit_kb)
    if shards:
        # The deal of the inner's tests over its shards, held: each test the binary lists runs in
        # exactly one shard (bazel/go/shard-partition-check.sh). It holds the inner, so it carries
        # the inner's data and env, as every test that runs an inner does (bazel/test-inventory.sh).
        sh_test(
            name = name + "_shards_test",
            srcs = ["//bazel/go:shard-partition-check.sh"],
            args = ["$(rootpath :%s)" % inner, str(shards)],
            data = merge_data([":" + inner], data),
            env = attrs.get("env") or {},
            target_compatible_with = attrs.get("target_compatible_with"),
        )

def _public_tests(name, inner, inner_args, data, tags, deadline, check, tagged, shards, tools, images, services, cacheable, public, target_compatible_with, race_memory_limit_kb = None):
    """The public tests that run the go_test `inner` with inner_args: one, `name`, or with shards
    one a shard, `name` the first and `<name>_shard_<n>` the n-th. A tag, a check or shards runs
    the inner through wrapper.sh; public holds the run attributes (env, env_inherit, size, ...)."""
    for index in range(shards or 1):
        public_name = name if index == 0 else "%s_shard_%d" % (name, index + 1)
        runner_args = []
        runner_data = []
        if tagged:
            runner_args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tagged, native.package_name() or "."]
            runner_data.append(_TAGGED_TESTS)
        if shards:
            runner_args += ["--shard", str(index), str(shards)]
        if check:
            runner_args += ["--check", "$(rootpath %s)" % check]
            runner_data.append(check)
        if runner_args:
            src = "//bazel/go:wrapper.sh"
            run_data = merge_data([":" + inner], merge_data(runner_data, data))
            args = runner_args + ["$(rootpath :%s)" % inner] + inner_args
        else:
            src = ":" + inner
            run_data = data
            args = inner_args
        if services:
            _service_go_test(public_name, inner, src, args, run_data, tags, tools, cacheable, deadline, services, images, public, target_compatible_with, race_memory_limit_kb)
            continue
        run = dict(
            name = public_name,
            deadline = deadline,
            data = run_data,
            args = args,
            tags = tags,
            cacheable = cacheable,
            target_compatible_with = target_compatible_with,
            **public
        )
        if tools or images or race_memory_limit_kb != None:
            with_tools_test(test = src, tools = tools, images = images, race_memory_limit_kb = race_memory_limit_kb, **run)
        else:
            deadline_test(src = src, **run)

def _service_go_test(name, inner, src, args, data, tags, tools, cacheable, deadline, services, images, public, target_compatible_with, race_memory_limit_kb):
    env = dict(public.get("env") or {})
    env.pop("GO_TEST_RUN_FROM_BAZEL", None)
    given = service_env("go_test " + _label(name), services, env)
    run_env = {
        "SERVICE_TEST_INNER": "$(rlocationpath %s)" % src,
    }
    run_data = merge_data([":" + inner], [src, "//bazel/go:service-test-run.sh"])
    run_data = merge_data(run_data, data)
    env_inherit = public.get("env_inherit", [])
    if tools or images or race_memory_limit_kb != None:
        # svcinit starts the servers before service-test-run.sh sets up tools and loads the images.
        declared = tool_attributes(tools)
        capped = race_memory_attributes(race_memory_limit_kb)
        loaded = image_attributes(images)
        run_env.update(declared.env)
        run_env.update(capped.env)
        run_env.update(loaded.env)
        run_env["SERVICE_TEST_TOOLS"] = "$(rlocationpath //bazel/tools:with-tools.sh)"
        run_data = merge_data(run_data, declared.data + capped.data + loaded.data + ["//bazel/tools:with-tools.sh"])
        env = {key: value for key, value in env.items() if key not in run_env}
        env_inherit = list(env_inherit) + [key for key in loaded.env_inherit if key not in env_inherit]
        tags = list(tags) + loaded.tags
    sh_test(
        name = name + "_run",
        srcs = ["//bazel/go:service-test-run.sh"],
        data = run_data,
        env = run_env,
        tags = ["manual", "ci-service-inner"],
        visibility = ["//visibility:private"],
        target_compatible_with = target_compatible_with,
    )

    # test_tags first: a target tagged with a sandbox exit stays external unless it is cacheable
    # (requires-network: even then), and service_test_tags then drops only the exits.
    public_tags = service_test_tags(test_tags(tags, cacheable = cacheable))
    service_name = name + "_service" if deadline != None else name
    service_data_files = merge_data(data, run_data)
    run_attrs = {attr: public[attr] for attr in _SERVICE_RUN_ATTRS + ["visibility"] if attr in public}
    if target_compatible_with != None:
        run_attrs["target_compatible_with"] = target_compatible_with
    service_test(
        name = service_name,
        test = ":" + name + "_run",
        services = [_SERVICES[service].label for service in services],
        data = service_data_files,
        env = env | given,
        args = args,
        env_inherit = env_inherit,
        tags = ["manual", "ci-service-inner"] if deadline != None else public_tags,
        **run_attrs
    )
    if deadline != None:
        service_deadline_test(
            name = name,
            service = ":" + service_name,
            deadline = deadline,
            args = args,
            data = service_data_files,
            tags = public_tags,
            **run_attrs
        )

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# The args of a go_test_part that runs every benchmark of its package once and no test, so a
# benchmark that fails or does not finish fails CI: BenchmarkKeystrokeOnTheFixtureBesideReads
# waited out its binary's deadline for five days before INFRA-7430 found it, since CI ran no
# benchmark. `$$` is `$`, as in anchored. Which packages have such a part:
# docs/testing/running-tests-with-bazel.md#benchmarks-a-gate-reads.
BENCH_ONCE = ["-test.run", "^$$", "-test.bench", ".", "-test.benchtime", "1x"]

# Parts inherit user env and build attributes from the inner, and run attributes from the public
# test. The public test's env also holds generated tool variables: inheriting those would give a
# part tools it did not name, or point LEGION_WRAPPED_TEST at its parent's binary.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout", "tags", "target_compatible_with"]
_BUILD_INHERITS = ["env", "x_defs", "gc_goopts"]

def _of(name, of):
    """Return of's public test and its Go build rule, which differ only for a wrapper."""
    base = native.existing_rule(of)
    if not base:
        fail("%s: no go_test %s is written before it in this package" % (name, of))
    inner = native.existing_rule(of + "_inner")
    if base["kind"] in ["sh_test", "service_test", "timed_service_test"] and inner and "ci-inner" in (inner.get("tags") or []):
        return base, inner
    return base, base

def _service_of(public):
    if public["kind"] == "service_test":
        return public
    if public["kind"] == "timed_service_test":
        return native.existing_rule(public["name"] + "_service")
    return None

def _service_inheritance(public):
    service = _service_of(public)
    return _services_of(service) if service else []

def _image_inheritance(public):
    """The images `of`'s public test loads, from its IMAGE_TAG tags (bazel/tools/defs.bzl)."""
    return [tag[len(IMAGE_TAG):] for tag in public.get("tags") or [] if tag.startswith(IMAGE_TAG)]

def _inherit(attrs, public, build, cacheable):
    """Take only missing attributes. Opting out of external is each target's own."""
    for attr in _PART_INHERITS:
        service = _service_of(public)
        source = build if attr in _BUILD_INHERITS else (service if attr == "env_inherit" and service else public)
        if attr not in attrs and source.get(attr):
            value = source[attr]
            if attr == "tags":
                # Image tags belong to the target that declares the images.
                value = [tag for tag in value if not tag.startswith(IMAGE_TAG) and not (service and tag == "block-network") and not (cacheable and tag == "external" and not service)]
            attrs[attr] = value

def go_test_part(name, of, args, data = None, deadline = None, check = None, tools = [], cacheable = False, services = None, images = None, shared = False, shared_inner = False, race_memory_limit_kb = None, **kwargs):
    """A part of of's Go test: its sources, dependencies and embedded library with its own args.

    Read build attributes, data and the user's env from the inner of a wrapper, and run
    attributes from its public test. A deadline is inherited unless this part gives its own;
    deadline = 0 gives it none, for a part that is no test run of its own (a rig's executable,
    which its runner calls with test flags, so it must be the Go test binary, not a wrapper).
    Tools, check and race_memory_limit_kb are per target. A part starts `of`'s images, or those
    `images` names, and `images = []` with no requires-docker tag of its own starts none; a part
    with deadline = 0, the Go test binary itself, loads none, so it is refused images, its base's
    included. cacheable drops an inherited external tag, never an explicitly supplied one, nor one
    a service owner's public test gives, which keeps no sandbox exit to show what the external
    stands for (service_test_tags). Explicit data replaces of's data plus test_files and pins.

    shared runs of's inner Go test itself, compiled and linked once for of and every shared part,
    under a public test of the part's own with the part's args, check, tools and images
    (_shared_part). A shared part or a part with deadline = 0 runs no memory cap.
    shared_inner, as go_test's, leaves the args off this part's own inner, on its public test
    alone, so that parts shared with this part run its binary with their own args."""
    public, build = _of(name, of)
    if race_memory_limit_kb != None and (shared or deadline == 0):
        fail("%s: %s runs the Go test binary with no wrapper of the memory cap's: give it a part of its own with a deadline, or no race_memory_limit_kb" % (name, "shared" if shared else "deadline = 0"))
    if shared:
        if shared_inner:
            fail("%s: shared runs %s's binary, so it has no inner of its own for shared_inner to keep its args off" % (name, of))
        _shared_part(name, of, public, build, args, data, deadline, check, tools, cacheable, services, images, kwargs)
        return
    of_services = _service_inheritance(public)
    inherited = [attr for attr in ["env", "env_inherit"] if attr not in kwargs]
    _inherit(kwargs, public, build, cacheable)
    if of_services and "importpath" not in kwargs and build.get("importpath"):
        kwargs["importpath"] = build["importpath"]
    if build["name"] != public["name"] and "gotags" not in kwargs and build.get("gotags"):
        kwargs["gotags"] = build["gotags"]
    no_deadline = deadline == 0
    if deadline == None:
        deadline = deadline_of(public)
    elif no_deadline:
        deadline = None
    common = dict(
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        args = _PANIC_ON_EXIT0 + args,
        **kwargs
    )
    part_data = build["data"] if data == None else merge_data(data, [":test_files", "//:bazel_pins"])
    part_tags = common.pop("tags", [])
    if no_deadline:
        # The base's deadline tag came with its tags: a part with no deadline claims none.
        part_tags = [tag for tag in part_tags if not tag.startswith("deadline:")]
    given_images = _image_inheritance(public) if images == None else images
    if no_deadline and given_images:
        fail("%s: deadline = 0 makes a part the Go test binary itself, which loads no images: give it images = [] (its base %s loads %s), or a deadline" % (name, of, ", ".join(given_images)))
    if not given_images:
        part_tags = without_docker(part_tags)
    given_services = part_services(services, part_tags, of_services)
    _go_test_or_wrapper(
        name = name,
        data = part_data,
        tags = part_tags,
        deadline = deadline,
        check = check,
        tagged = None,
        tools = tools,
        cacheable = cacheable,
        services = given_services,
        images = given_images,
        inherited = inherited,
        attrs = common,
        keep_inner_args = not shared_inner,
        race_memory_limit_kb = race_memory_limit_kb,
    )

# The attributes a shared part may give: those of its run. Its binary is of's inner as built.
_SHARED_PART_ATTRS = ["env", "env_inherit", "size", "timeout", "tags", "flaky", "visibility"]

def shared_deadline_refusal(of, public, deadline):
    """Why a shared part of the go_test of, whose public test is public (its native.existing_rule),
    may not run with deadline, the part's own (None where it names none), or "" where it may.

    A shared part is a test run of its own, bounded by a deadline: its own, else of's (deadline_of).
    So a deadline of 0 is refused, and so is none where of's public test carries none, as a base
    whose wrapper runs only tools or a check does."""
    if deadline == 0:
        return "shared is a test run of its own, which takes a deadline"
    if deadline == None and deadline_of(public) == None:
        return "shared runs under %s's deadline where it names none, and %s has none: give it a deadline" % (of, of)
    return ""

def _shared_part(name, of, public, build, args, data, deadline, check, tools, cacheable, services, images, attrs):
    """go_test_part's shared: a public test, as _go_test_or_wrapper writes of's (_public_tests),
    that runs of's inner Go test with this part's args, check and tools, so of and its shared parts
    take one compile and link of the package. of is a go_test with a deadline and shared_inner (or
    shards), whose inner keeps no args: an inner's args must be each of its wrappers' too
    (bazel/test-inventory.sh), and the part's args differ. The part takes of's data, env,
    env_inherit, size, timeout, tags and target_compatible_with unless it gives its own, its data in
    addition to of's inner's, and of's services and images unless it names its own.
    Its check and tools are its own: _public_tests uses wrapper.sh for the check and
    with-tools.sh to set up tools and load images, after starting any services."""
    if build["name"] == public["name"] or public["kind"] not in ["sh_test", "service_test", "timed_service_test"]:
        fail("%s: shared runs the inner Go test of a go_test with a deadline, and %s is none" % (name, of))
    if build.get("args"):
        fail("%s: %s keeps %s's args, which the part's args contradict on the same binary: give %s shared_inner = True" % (name, build["name"], of, of))
    given = sorted([attr for attr in attrs if attr not in _SHARED_PART_ATTRS])
    if given:
        fail("%s: shared runs %s's binary as built, so it takes no %s: give it a part of its own" % (name, of, ", ".join(given)))
    refusal = shared_deadline_refusal(of, public, deadline)
    if refusal:
        fail("%s: %s" % (name, refusal))
    inherited = [attr for attr in ["env", "env_inherit"] if attr not in attrs]
    _inherit(attrs, public, build, cacheable)
    for attr in _BUILD_INHERITS:
        if attr != "env":
            attrs.pop(attr, None)
    env = dict(attrs.pop("env", None) or {}, GO_TEST_RUN_FROM_BAZEL = "1")
    given_images = _image_inheritance(public) if images == None else images
    env_inherit = attrs.pop("env_inherit", None) or []
    if "env_inherit" in inherited:
        env_inherit = [key for key in env_inherit if key not in JOB_URLS and (given_images or key not in DOCKER_ENV)]
    tags = attrs.pop("tags", [])
    if not given_images:
        tags = without_docker(tags)
    docker_images_check("go_test_part " + _label(name), tags, given_images, env = env)
    of_services = _service_inheritance(public)
    given_services = part_services(services, tags, of_services)
    if not given_services and "external" in test_tags(tags, cacheable = cacheable):
        env_inherit = external_job_env_inherit(env_inherit, env)
    part_data = build["data"] if data == None else merge_data(data, build["data"])
    if given_services:
        part_data = service_data(given_services, part_data)
    target_compatible_with = attrs.pop("target_compatible_with", None)
    _public_tests(
        name = name,
        inner = build["name"],
        inner_args = _PANIC_ON_EXIT0 + args,
        data = part_data,
        tags = tags,
        deadline = deadline_of(public) if deadline == None else deadline,
        check = check,
        tagged = None,
        shards = None,
        tools = tools,
        images = given_images,
        services = given_services,
        cacheable = cacheable,
        public = dict(attrs, env = env, env_inherit = env_inherit),
        target_compatible_with = target_compatible_with,
    )

def go_tagged_test(name, of, tag, deadline = None, check = None, tools = [], cacheable = False, services = None, images = None, **attrs):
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
      images: the images it loads, `of`'s unless it names its own ([] for none; go_test_part).
      **attrs: the test's own attributes, which win over `of`'s.
    """
    public, build = _of(name, of)
    of_services = _service_inheritance(public)
    inherited = [attr for attr in ["env", "env_inherit"] if attr not in attrs]
    _inherit(attrs, public, build, cacheable)
    if of_services and "importpath" not in attrs and build.get("importpath"):
        attrs["importpath"] = build["importpath"]
    for attr in ["srcs", "deps", "embed", "embedsrcs"]:
        if attr not in attrs and build.get(attr):
            attrs[attr] = build[attr]
    if "data" in attrs:
        all_files()
        data = attrs.pop("data") + [":test_files", "//:bazel_pins"]
    else:
        # `of`'s data (its inner's) already holds the package's test_files and //:bazel_pins.
        data = build["data"]
    tags = attrs.pop("tags", [])
    attrs["args"] = _PANIC_ON_EXIT0 + attrs.get("args", [])
    given_services = part_services(services, tags, of_services)
    given_images = _image_inheritance(public) if images == None else images
    if not given_images:
        tags = without_docker(tags)
    _go_test_or_wrapper(name = name, data = data, tags = tags, deadline = deadline, check = check, tagged = tag, tools = tools, cacheable = cacheable, services = given_services, images = given_images, inherited = inherited, attrs = attrs)

def go_tagged_inner(name, of, tag, data = None):
    """Only the inner test of a tagged wrapper, for a wrapper macro of its own: the go_test name
    (`<its public test>_inner`), `of`'s sources, dependencies, embedded library, data, x_defs,
    gc_goopts and target_compatible_with (its inner's, for a wrapper) compiled with
    gotags = [tag], tagged ci-inner and manual. The public test holds it in its data and carries
    every attribute of the run (bazel/test-inventory.sh names one left on the inner alone).

    Args:
      name: the inner go_test's name.
      of: the go_test whose package's tests it compiles.
      tag: the build tag.
      data: the files the tag's tests read, in place of `of`'s data, with the package's all_files
        and //:bazel_pins added, as go_tagged_test adds them: `of`'s data serves every tag's tests
        and makes a test that reads less rerun on a change to what only the others read.
    """
    _, build = _of(name, of)
    if data == None:
        data = build["data"]
    else:
        all_files()
        data = data + [":all_files", "//:bazel_pins"]
    _go_test(
        name = name,
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        data = data,
        x_defs = build.get("x_defs", {}),
        gc_goopts = build.get("gc_goopts", []),
        gotags = [tag],
        target_compatible_with = build.get("target_compatible_with", []),
        tags = ["ci-inner", "manual"],
    )

def _vet_each_tag_set(goos, goarch, tool):
    """The lines that end a vet's bash script, run in the module whose root is this package: a go
    vet of the module, with the vet tool at `tool` run through go-vet-tool.sh, for each tag set
    go_build_tags.py prints for goos and goarch, each set printed before its vet. goos, goarch and
    tool are shell text, tool inside double quotes. Every set is vetted before the script fails, so
    one run's log holds the findings of each."""
    root = "../" * (native.package_name().count("/") + 1)
    return [
        "sets=$$(python3 %s.github/scripts/go_build_tags.py . %s %s)" % (root, goos, goarch),
        "status=0",
        "while IFS= read -r flag; do",
        "  echo \"Vetting for %s/%s with $$flag\"" % (goos, goarch),
        "  GOOS=%s GOARCH=%s GO_VET_TOOL=\"%s\" go vet -vettool=%s.github/scripts/go-vet-tool.sh \"$$flag\" ./... || status=1" % (goos, goarch, tool, root),
        "done <<< \"$$sets\"",
        "exit \"$$status\"",
    ]

def go_vet_darwin(name, data = [], tags = [], deadline = None):
    """The darwin vet of the Go module whose root is this package.

    One GOOS=darwin GOARCH=arm64 go vet for each tag set .github/scripts/go_build_tags.py reads
    off the module's own build constraints, run in the checkout by the host go (step_test), so its
    data are what that go reads: the module's tree, go_build_tags.py, go-vet-tool.sh, //:go_work
    (the root go.work and the module files it binds, which choose the toolchain and each module's
    version) and the trees of the other modules this one imports through go.work. Each vet runs
    cmd/vet through .github/scripts/go-vet-tool.sh, which keeps the tag set out of the key go vet
    caches each package's vet under, so a package that two sets build alike is vetted once (that
    script says why). The loop is _vet_each_tag_set's.

    Its build cache is the directory LEGION_DARWIN_VET_GOCACHE names, which it inherits, where that
    is set, and else the GOCACHE the unit passes (.bazelrc's test:ci --test_env=GOCACHE). A step of
    ci.yaml's test-x86_64 sets it in a leg whose part holds //packages/envoy:go_vet_darwin, after
    restoring there ci-caches.yaml's go-envoy-darwin-vet entry, so that vet reads the darwin objects
    its fill compiled, and no other test's leg downloads them. The other modules' vets run in
    test-arm64 legs, which set no such directory: the infra module's reads its darwin objects from
    go-envoy-infra, in the leg's GOCACHE.

    Args:
      name: the target's name.
      data: the trees of the other modules the module imports.
      tags: tags beside no-sandbox and requires-network (exclusive-if-local, where a unit runs it alone).
      deadline: the hard outer deadline of the vet, in seconds (step_test).
    """
    directory = native.package_name()
    step_test(
        name = name,
        timeout = "long",
        deadline = deadline,
        command = [
            "bash",
            "-eo",
            "pipefail",
            "-c",
            "\n".join([
                "if [ -n \"$${LEGION_DARWIN_VET_GOCACHE:-}\" ]; then export GOCACHE=\"$$LEGION_DARWIN_VET_GOCACHE\"; fi",
            ] + _vet_each_tag_set("darwin", "arm64", "$$(go env GOTOOLDIR)/vet")),
        ],
        data = [
            ":tree",
            "//.github/scripts:go-vet-tool.sh",
            "//.github/scripts:go_build_tags.py",
            "//:go_work",
        ] + data,
        directory = directory,
        env_inherit = ["LEGION_DARWIN_VET_GOCACHE"],
        tags = tags + [
            "no-sandbox",
            "requires-network",
        ],
    )

def go_code_rules_vet(name, command, tags = []):
    """The code-rule vet of the Go module whose root is this package.

    The test builds the module's cmd/code-rules, the multichecker of every analyzer of
    internal/lint, prints its analyzers (`code-rules help`), and runs GOOS=linux
    go vet -vettool=<it> <flag> ./... in the module for each flag .github/scripts/go_build_tags.py
    prints for linux and the machine's GOARCH, in _vet_each_tag_set's loop. A finding is a line
    `<file>:<line>:<column>: <analyzer>: <detail>` and fails go vet, so the test.

    It runs `command`, bazel/sh/checkout.sh in the tree of its declared files (source_tree), with
    the declared go and module proxy (bazel/tools/defs.bzl), in the sandbox, as go_vet_linux runs,
    so Bazel reuses a result until a file of the module, go_build_tags.py or go-vet-tool.sh
    changes. The go tool gives go a GOCACHE under the test's own TEST_TMPDIR, so the vet starts
    from an empty build cache, as it must: a vet result's cache key holds only the files the build
    compiles, and some analyzers also read the files it leaves out (pass.IgnoredFiles; each says so
    in its doc), so a cache an earlier tree warmed would reuse a package's result after a change to
    one of those. The sets share that one cache, and code-rules runs through
    .github/scripts/go-vet-tool.sh, which keeps the multichecker's -tags flag out of each package's
    vet key (that script says why), so a package two sets build alike is compiled and vetted once.
    The vet's cgo compiles (pg_query_go, which cmd/code-rules and the module link) use the runner's
    C compiler, as go_vet_linux's do.

    Args:
      name: the test's name.
      command: an sh_binary of bazel/sh/checkout.sh whose data are the module's tree, //:go_work
        and //:bazel_pins.
      tags: the test's tags.
    """
    directory = native.package_name()
    with_tools_test(
        name = name,
        timeout = "long",
        args = ["--in", directory, "--"] + [shell.quote(word) for word in [
            "bash",
            "-c",
            "\n".join([
                "set -euo pipefail",
                "tool=$$TEST_TMPDIR/code-rules",
                "go build -o \"$$tool\" ./cmd/code-rules",
                "\"$$tool\" help",
                "arch=$$(go env GOARCH)",
            ] + _vet_each_tag_set("linux", "$$arch", "$$tool")),
        ]],
        data = [
            "//.github/scripts:go-vet-tool.sh",
            "//.github/scripts:go_build_tags.py",
        ],
        tags = tags,
        test = command,
        tools = [
            "go",
            "source_tree",
        ],
    )
