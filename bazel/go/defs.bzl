"""The Go rules Gazelle writes, through `# gazelle:map_kind` in //:BUILD.bazel.

Each is rules_go's rule of the same name, and each also declares its package's `all_files`, once:
a filegroup of every file of the package (`glob(["**"])`, which stops at a subpackage, so each file
of the repository is in exactly one package's `all_files`). A test that reads a whole tree holds
the tree's aggregate, `tree`, which holds the `all_files` of every package under its directory.

Each also declares its package's `go_files`, once: every non-test Go file of the package, whatever
its build constraint, by a glob, since a go_library's srcs leave out each file whose constraint
Gazelle reads as false. A step that reads every non-test Go file of a module holds the `go_tree` of
the module's directory, which holds the `go_files` of every package under it outside a Go module
of its own below it, and what those packages' Go targets read besides (`go_tree_srcs`).

The checksum check uses `go_import_tree`: Go sources including tests, and every `go.mod`.
Unlike `go_tree`, it includes nested modules so their `go.mod` files still mark module boundaries.

The sleep list test reads `//:go_sleeps_tree`, the `go_sleeps.txt` files beside BUILD files.

Every package calls all_files(), through these rules or in its BUILD file. A consumer
that reads a directory tree declares workspace_sources() at that tree's root; it
joins the package filegroups directly without a target on each intermediate package.

Each also declares its package's sleep_rule test, once, where it holds a TypeScript test file the
sleep rule of the TypeScript tests reads (packages/test-fixtures/sleep-rule/sleep_rule.bzl), so a
package that gains its first such file gets the test with no edit.

A go_library's or go_test's `cdeps` apply only where rules_go compiles Go with cgo. On a platform
with @rules_go//go/toolchain:cgo_off, such as the darwin_arm64 vet's (bazel/go/vet.bzl), rules_go
compiles without cgo and never reads them, while analyzing them would still need a C/C++ toolchain
for that platform, and the repository registers none. So these rules give `cdeps` as a select that
is empty there, and vet_targets refuses a vetted Go target whose cdeps apply on every platform.

Go tests compile their `srcs`; only `data` makes a source file available to read at runtime.
Set `package_test_files = False` when `data` names the test's runtime files. Otherwise the
test also receives `test_files` (the package's Go files and `testdata/`), declared on demand.
The tagged test runner reads local `*_test.go` files to find and validate build constraints.
It still receives those files when the test does not take `test_files`.

go_test with `services` starts its servers with rules_itest. `<name>_inner` builds the Go
executable; `<name>_run` runs it after service health checks. The public label is a
service_test, or a timed_service_test around the `<name>_service` executable when a deadline is set. The timed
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

go_analysis_test runs the tests of one analyzer package.

Each public go_test runs its `<name>_inner` through wrapper.sh. The inner is an
executable, not a Bazel test target.
Bazel applies a test's args, env, env_inherit, size, timeout,
shard_count, flaky, local and tags only to the test it runs itself, the public one, so each goes
there and passes on to the inner; data and target_compatible_with go on both. The inner keeps its
args too, inert as only its public test runs it, so a reader of a go_test's args
(bazel/go/go_name_lists.py) still finds each part's list of tests; with shared_inner it
keeps none, and a go_test_part with shared runs the same inner, compiled and linked once, with args
of its own (each wrapper names the inner in its args).
- deadline: the hard outer deadline, in whole seconds (//bazel/sh:defs.bzl, deadline_test): the
  public test runs the inner, setup and cleanup included, under //bazel/sh:deadline.sh, is tagged
  deadline:<seconds>, and takes the shortest timeout category that covers it. The inner gets no
  -test.timeout from the wrapper: rules_go sets the inner's Go timeout from TEST_TIMEOUT, which
  deadline.sh sets to its budget. wrapper.sh gives the inner the whole seconds left of that
  budget less one, so t.Deadline() and each wait a test budgets from it count the time left.
  Go's alarm starts inside (*M).Run, so later by
  what a TestMain does before it; every TestMain runs its tests through testwait.Run
  (packages/envoy/testwait/run.go), which first shortens the alarm to the budget's end
  (LEGION_DEADLINE_END), and a check holds every TestMain of the repository to that. So the alarm,
  which prints every goroutine's stack, comes about 5 s before deadline.sh's TERM, and a wait of
  testwait gives up 30 s before the alarm. The TERM reaches every process of the run: the inner
  ignores it (rules_go does when TEST_TIMEOUT is set) while the processes the test started stop,
  and a service runner kills its inner on it. KILL ends the run 30 s after the TERM.
- tagged (go_test) or go_tagged_test's tag: the inner is compiled with gotags = [tag], and the
  public test runs only the tag's tests: //tools/tagged-tests names them from the
  package's test files when the test runs, so nothing writes them into a BUILD file.
- check: an executable the public test runs once the inner has passed, over the inner's output.
wrapper.sh runs every public Go test's cases and checks its target-local caps.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
    _go_test_binary = "go_test_binary",
)
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/control:defs.bzl", "control_sources")
load("//bazel/go:gofmt.bzl", "daemon_source_checks")
load("//bazel/go:record.bzl", "RECORD_FLAG", "hook_test_refusal", "record_refusal", "record_selects", "recorded_binary", "records_itself")
load("//bazel/go:services.bzl", "JOB_URLS", "SERVICES", "external_job_env_inherit", "service_data")
load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/go:test_pipeline.bzl", "public_tests", _go_case_cap = "go_case_cap")
load("//bazel/go:vet.bzl", "vet_module", "vet_tag_files", "vet_targets", "vet_twin")
load("//bazel/sh:defs.bzl", "DOCKER_ENV", "IMAGE_TAG", "deadline_of", "docker_images_check", "step_test", "test_tags", "without_docker")
load("//bazel/tools:defs.bzl", "merge_data", "with_tools_test")
load("//packages/envoy:source_checks.bzl", "envoy_source_checks")
load("//packages/envoy/internal/lint/testsleep:defs.bzl", "go_sleep_test", SLEEP_LIST = "LIST")
load("//packages/test-fixtures/sleep-rule:sleep_rule.bzl", "sleep_rule_test")
load("//tools:source_checks.bzl", "tools_source_checks")

_SERVICES = SERVICES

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
            return struct(env = env, env_inherit = env_inherit, error = "go_test %s: it is tagged %s, and env gives %s a value: its tests need no server, so it takes no server's URL" % (name, NO_TEST_SERVICES, key))
        if key in env_inherit and "env_inherit" not in inherited:
            return struct(env = env, env_inherit = env_inherit, error = "go_test %s: it is tagged %s, and env_inherit names the service variable %s: its tests need no server" % (name, NO_TEST_SERVICES, key))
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

def all_files(include_sleep_rule = True, exclude = []):
    """Declare a package's local filegroups and source checks, excluding the given paths."""
    graph_only = ["test-case-exceptions.tsv"] if native.package_name() == "bazel" else []
    if not native.existing_rule("all_files"):
        native.filegroup(
            name = "all_files",
            srcs = native.glob(["**"], exclude = exclude + graph_only),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("gazelle_files"):
        native.filegroup(
            name = "gazelle_files",
            srcs = native.glob(
                [
                    "**/*.MODULE.bazel",
                    "**/*.S",
                    "**/*.c",
                    "**/*.cc",
                    "**/*.cpp",
                    "**/*.cxx",
                    "**/*.go",
                    "**/*.h",
                    "**/*.hh",
                    "**/*.hpp",
                    "**/*.hxx",
                    "**/*.m",
                    "**/*.mm",
                    "**/*.proto",
                    "**/*.s",
                    "**/BUILD",
                    "**/BUILD.bazel",
                    "**/default.pgo",
                    "**/go.mod",
                ],
                exclude = ["**/testdata/**/*.go"] + exclude,
                allow_empty = True,
            ),
            visibility = ["//:__pkg__"],
        )
    if not native.existing_rule("go_sleep_test"):
        go_sleep_test()
    if not native.existing_rule("go_files"):
        native.filegroup(
            name = "go_files",
            srcs = native.glob(["**/*.go"], exclude = ["**/*_test.go"] + exclude, allow_empty = True),
            visibility = ["//visibility:public"],
        )
    if not native.existing_rule("go_import_files"):
        native.filegroup(
            name = "go_import_files",
            srcs = native.glob(["**/*.go", "**/go.mod"], exclude = exclude, allow_empty = True),
            visibility = ["//visibility:public"],
        )
        _go_tree_srcs(
            name = "go_tree_srcs",
            visibility = ["//visibility:public"],
        )
        _vet_package_inputs()
    if not native.existing_rule("go_sleeps"):
        native.filegroup(
            name = "go_sleeps",
            srcs = native.glob([SLEEP_LIST], allow_empty = True),
            visibility = ["//visibility:public"],
        )
    if include_sleep_rule and not native.existing_rule("sleep_rule"):
        sleep_rule_test()
    daemon_source_checks()
    envoy_source_checks()
    if (native.package_name() == "tools" or native.package_name().startswith("tools/")) and not native.existing_rule("tools_gofmt_test"):
        tools_source_checks()

def _vet_package_inputs():
    package = native.package_name()
    module = vet_module(package)
    if not module:
        return
    vet_tag_files()
    nested = [path[:-len("go.mod")] for path in native.glob(["**/go.mod"], allow_empty = True) if path != "go.mod"]
    vet_targets(
        name = "vet_inputs",
        children = [
            "//" + package + "/" + sub + ":vet_inputs_tree"
            for sub in native.subpackages(include = ["**"], allow_empty = True)
            if vet_module(package + "/" + sub) == module and not any([sub.startswith(other) for other in nested])
        ],
        visibility = ["//" + module + ":__subpackages__"],
    )

def _go_tree_srcs_impl(name, visibility):
    rules = native.existing_rules().values()
    binaries = sorted([rule["name"] for rule in rules if rule["kind"] == "go_binary" and not rule.get("testonly")])
    libraries = sorted([rule["name"] for rule in rules if rule["kind"] == "go_library" and not rule.get("testonly")])
    targets = binaries or libraries
    if not targets:
        native.filegroup(name = name, visibility = visibility)
        return
    go_srcs(
        name = name,
        deps = [":" + target for target in targets],
        visibility = visibility,
    )

_go_tree_srcs = macro(
    implementation = _go_tree_srcs_impl,
    finalizer = True,
    doc = "The go_srcs over the package's go_binary targets, or its go_library targets without one.",
)

def _control_selects(name, srcs, embedsrcs):
    """The sources of a target a go_control_run_test can patch.

    Returns:
      struct(attrs, unrecorded). attrs is srcs and embedsrcs, each a select of its control-patched copy
      (control_sources, in bazel/control/defs.bzl) when //bazel/control:library names this target, as a
      go_control_run_test's transition sets it, and of the sources as given otherwise. unrecorded is
      what record_selects chooses each from in a build that does not record."""
    match = name + "_control_enabled"
    match_unrecorded = name + "_control_enabled_unrecorded"
    mutant = name + "_control_sources"
    library = {"//bazel/control:library": _label(name)}
    native.config_setting(
        name = match,
        flag_values = library,
        visibility = ["//visibility:private"],
    )
    native.config_setting(
        name = match_unrecorded,
        flag_values = library | {RECORD_FLAG: "False"},
        visibility = ["//visibility:private"],
    )
    control_sources(
        name = mutant,
        srcs = srcs,
        embedsrcs = embedsrcs,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    selected = {}
    unrecorded = {}
    for attr_name, sources in {"srcs": srcs, "embedsrcs": embedsrcs}.items():
        patched = mutant + "_" + attr_name
        native.filegroup(
            name = patched,
            srcs = [":" + mutant],
            output_group = attr_name,
            tags = ["manual"],
            visibility = ["//visibility:private"],
        )
        if type(sources) == "select":
            group = name + "_original_" + attr_name
            native.filegroup(name = group, srcs = sources, visibility = ["//visibility:private"])
            sources = [":" + group]
        selected[attr_name] = select({
            ":" + match: [":" + patched],
            "//conditions:default": sources,
        })
        unrecorded[attr_name] = {
            ":" + match_unrecorded: [":" + patched],
            "//conditions:default": sources,
        }
    return struct(attrs = selected, unrecorded = unrecorded)

_CGO_OFF = Label("@rules_go//go/toolchain:cgo_off")

def _cgo_cdeps(name, kwargs):
    """kwargs with cdeps left out on a platform where rules_go compiles without cgo (the module docstring)."""
    cdeps = kwargs.get("cdeps")
    if not cdeps:
        return kwargs
    if type(cdeps) == "select":
        fail("%s: give cdeps as a list; the rule selects it per platform" % name)
    return kwargs | {"cdeps": select({_CGO_OFF: [], "//conditions:default": cdeps})}

def go_library(name, srcs = [], embedsrcs = [], **kwargs):
    all_files()
    control = _control_selects(name, srcs, embedsrcs)
    attrs = _cgo_cdeps(name, kwargs) | control.attrs
    if not records_itself():
        attrs = attrs | record_selects(
            name,
            attrs["srcs"],
            attrs["embedsrcs"],
            kwargs.get("deps", []),
            unrecorded = control.unrecorded,
            importpath = kwargs.get("importpath"),
            testonly = kwargs.get("testonly", False),
        )
    _go_library(name = name, **attrs)

def go_binary(**kwargs):
    all_files()
    _go_binary(**kwargs)

def _with_package_test_files(data):
    if not native.existing_rule("test_files"):
        native.filegroup(
            name = "test_files",
            srcs = native.glob(["*.go", "testdata/**"], allow_empty = True),
            visibility = ["//visibility:public"],
        )
    return merge_data(data, [":test_files"])

_PANIC_ON_EXIT0 = ["-test.paniconexit0"]

def go_test(name, data = [], tags = [], deadline = None, check = None, tagged = None, tools = [], cacheable = False, services = [], images = [], shared_inner = False, shards = None, shard_check_tags = [], race_memory_limit_kb = None, package_test_files = True, case_caps = None, fixture_binary = False, control_sources = False, record = False, **kwargs):
    """A Go test. Set package_test_files = False when data lists its runtime fixtures.

    The public shell test runs one ci-inner Go test. case_caps is a target-local fragment label;
    every shard of a test with shards reads the same fragment, keyed by `name`.
    fixture_binary builds a raw, manual ci-inner executable for a harness that tests the runner
    itself. The inventory requires a separate owning public test; it is not a standalone run.
    The public test passes the test args and environment to the inner and owns the execution
    tags. Every Go test binary takes -test.paniconexit0 first, as go test passes it. shared_inner
    leaves the args on the public test alone, so a go_test_part with shared runs the same binary
    with its own args (bazel/test-inventory.sh holds an inner's args to every test that runs it). images, with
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
    holds the binary to the deal: each test it lists in exactly one shard (shard-partition-check.sh).
    shard_check_tags applies to that check alone, not to the test shards.

    record = True gives the test a second public target, `<name>_record`, which runs the same
    tests from a binary built with the recorder's rewrite on (bazel/go/record.bzl). It is tagged
    manual, so only a run that names it builds it. A recorded run, of that target or of any built
    under --//bazel/go:record=true, leaves the raw marks of each test it ran in its undeclared
    outputs. A test the recorder could not name the declarations of is refused record = True.

    control_sources = True lets a go_control_run_test (bazel/controls.bzl) whose library is this
    test patch its srcs and embedsrcs, as one whose library is a go_library patches the library's;
    its parts and tagged tests, which compile those sources, take the same patch. A test without it
    keeps its sources as given."""
    if shard_check_tags and not shards:
        fail("%s: shard_check_tags requires shards" % name)
    all_files()
    kwargs = _cgo_cdeps(name, kwargs)
    vet_twin(name, kwargs)
    kwargs["args"] = _PANIC_ON_EXIT0 + kwargs.get("args", [])
    data = _with_package_test_files(data) if package_test_files else data
    if fixture_binary:
        if "manual" not in tags or "ci-inner" not in tags:
            fail("%s: fixture_binary needs manual and ci-inner tags" % name)
        if deadline != None or check or tagged or tools or services or images or shared_inner or shards or race_memory_limit_kb != None or case_caps:
            fail("%s: fixture_binary cannot set runner attributes" % name)
        _go_test(name = name, data = data, tags = tags, **kwargs)
        return
    unrecorded = {}
    if control_sources:
        control = _control_selects(name, kwargs.get("srcs", []), kwargs.get("embedsrcs", []))
        kwargs.update(control.attrs)
        unrecorded = control.unrecorded
    named = _record_naming(kwargs)
    refusal = record_refusal(record, bool(named), records_itself())
    if refusal:
        fail("%s: %s" % (_label(name), refusal))
    linked = kwargs.get("deps", [])
    embedded = kwargs.get("embed", [])
    linked = linked + embedded if type(linked) == "list" and type(embedded) == "list" else None
    refusal = hook_test_refusal(native.package_name(), linked)
    if refusal:
        fail("%s: %s" % (_label(name), refusal))
    record_target = _record_target(name, kwargs)
    if record_target:
        kwargs.update(record_selects(name, kwargs.get("srcs", []), kwargs.get("embedsrcs", []), kwargs.get("deps", []), unrecorded = unrecorded, external = True, testonly = True, **named))
    _go_test_or_wrapper(
        name = name,
        data = data,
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
        case_caps = case_caps,
        keep_inner_args = not shared_inner,
        shard_check_tags = shard_check_tags,
        shards = shards,
        record = record,
        record_target = record_target,
    )

def go_analysis_test(name, tools = [], **kwargs):
    """Use the declared Go SDK for analyzer tests with fixture packages."""
    if native.glob(["testdata/**"], allow_empty = True) and "go" not in tools:
        tools = tools + ["go"]
    go_test(name = name, tools = tools, **kwargs)

_PUBLIC_ATTRS = ["env", "env_inherit", "size", "timeout", "shard_count", "flaky", "local", "visibility"]
_SHARED_ATTRS = ["env", "visibility"]

def _test_service_env(name, tags, services, images, cacheable, env, env_inherit, inherited):
    if "env_inherit" in inherited:
        env_inherit = [key for key in env_inherit if key != "PATH" and key not in JOB_URLS and (images or key not in DOCKER_ENV)]
    external = "external" in test_tags(tags, cacheable = cacheable)
    if NO_TEST_SERVICES in tags:
        given = no_services_env(_label(name), services, env, env_inherit, inherited)
        if given.error:
            fail(given.error)
        env, env_inherit = given.env, given.env_inherit
    elif not services and external:
        env_inherit = external_job_env_inherit(env_inherit, env)
    if external and "PATH" not in env and "PATH" not in env_inherit:
        env_inherit = list(env_inherit) + ["PATH"]
    return env, env_inherit

_GO_WRAPPER = "//bazel/go:wrapper.sh"

go_case_cap = _go_case_cap

def model_go_case_cap(name, case_caps):
    """Declare caps for the Go replay stage of a model action."""
    adapter = "@rules_go//go/tools/bzltestutil/caprunner"
    return go_case_cap(
        name,
        {
            "LEGION_MODELS_GO_EXEC": "$(rlocationpath %s)" % _GO_WRAPPER,
            "LEGION_GO_CASE_ADAPTER": "$(rlocationpath %s)" % adapter,
        },
        [_GO_WRAPPER, adapter],
        case_caps,
    )

def _record_naming(attrs):
    """What names the declarations of a test's sources: its import path, or the library it embeds.

    The library carries its import path in its provider, so the order of the rules in a BUILD
    file decides nothing. A test that names neither records nothing: the recorder would have no
    name for its declarations, and a wrong name is worse than none.
    """
    if attrs.get("importpath"):
        return {"importpath": attrs["importpath"]}
    embed = attrs.get("embed") or []
    return {"library": embed[0]} if len(embed) == 1 else {}

def _record_target(name, attrs):
    """The label a recorded run of the public test `name` is recorded for, None where the recorder
    rewrites none of its sources. attrs are those of the go_test whose sources it compiles: a part
    takes its base's rewritten sources whether or not it takes what names them."""
    return _label(name) if not records_itself() and _record_naming(attrs) else None

def _go_test_or_wrapper(name, data, tags, deadline, check, tagged, tools, cacheable, attrs, services = [], images = [], inherited = [], keep_inner_args = True, shards = None, shard_check_tags = [], race_memory_limit_kb = None, case_caps = None, record = False, record_target = None):
    """Declare one public test, or with shards one a shard; its inner Go test is never independently selected."""
    if shards != None and (type(shards) != "int" or shards < 2):
        fail("%s: shards is the count of the test's shards, a whole number of 2 or more, not %r" % (name, shards))
    if shards != None and "shard_count" in attrs:
        fail("%s: give it shards or shard_count, not both: Bazel would shard each of its shards again" % name)
    docker_images_check("go_test " + _label(name), tags, images, env = attrs.get("env", {}))
    env, env_inherit = _test_service_env(
        name,
        tags,
        services,
        images,
        cacheable,
        attrs.get("env", {}),
        attrs.get("env_inherit", []),
        inherited,
    )
    attrs["env"] = env
    attrs["env_inherit"] = env_inherit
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
        package_files = native.package_relative_label(":test_files")
        if not any([native.package_relative_label(label) == package_files for label in data]):
            data = merge_data(data, native.glob(["*_test.go"], exclude = [".*_test.go"], allow_empty = True))
    inner = name + "_inner"

    keep_inner_args = keep_inner_args and not shards
    _go_test_binary(name = inner, data = data, tags = ["ci-inner"], testonly = True, **(attrs if keep_inner_args else {key: value for key, value in attrs.items() if key != "args"}))

    # A recorded run writes raw marks into its undeclared outputs and converts nothing, so no test
    # carries the converter or the core in its runfiles: a test action's key covers its runfiles,
    # and an edit to the core would otherwise rerun every Go test of the repository.
    public_tests(name, inner, list(attrs.get("args", [])), data, tags, deadline, check, tagged, shards, tools, images, services, cacheable, public, attrs.get("target_compatible_with"), race_memory_limit_kb, case_caps, record_target)
    if record:
        twin = name + "_record"
        recorded = inner + "_record"
        recorded_binary(name = recorded, binary = ":" + inner, recorded_as = ":" + twin + "_recorded", testonly = True, tags = ["manual"], visibility = ["//visibility:private"])
        public_tests(twin, recorded, list(attrs.get("args", [])), data, list(tags) + ["manual"], deadline, check, tagged, shards, tools, images, services, cacheable, public, attrs.get("target_compatible_with"), race_memory_limit_kb, case_caps, record_target)
    if shards:
        # Listing runs TestMain, so it needs the same command-line tools as the shards.
        checker = "//bazel/go:shard-partition-check.sh"
        partition = dict(
            name = name + "_shards_test",
            size = "small",
            args = ["$(rootpath :%s)" % inner, str(shards)],
            data = merge_data([":" + inner], data),
            env = attrs.get("env") or {},
            # List the same architecture's race binary that the shards run.
            tags = [tag for tag in tags if tag == "x86_64"] + shard_check_tags,
            target_compatible_with = attrs.get("target_compatible_with"),
        )
        if tools:
            with_tools_test(test = checker, tools = tools, **partition)
        else:
            sh_test(srcs = [checker], **partition)

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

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
                value = [tag for tag in value if not tag.startswith(IMAGE_TAG) and not (service and tag == "block-network") and not (cacheable and tag == "external" and not service)]
            attrs[attr] = value

def go_test_part(name, of, args, data = None, deadline = None, check = None, tools = [], cacheable = False, services = None, images = None, shared = False, shared_inner = False, race_memory_limit_kb = None, package_test_files = True, case_caps = None, fixture_binary = False, **kwargs):
    """A part of of's Go test: its sources, dependencies and embedded library with its own args.

    Read build attributes, data and the user's env from the inner of a wrapper, and run
    attributes from its public test. A deadline is inherited unless this part gives its own;
    deadline = 0 drops the inherited deadline. fixture_binary declares a manual executable,
    not a test run. Tools, check and race_memory_limit_kb are per target. A part starts
    `of`'s images, or those `images` names, and `images = []` with no requires-docker tag
    of its own starts none. A fixture binary loads no images; its caller owns execution.
    cacheable drops an inherited external tag, never an explicitly supplied one, nor one
    a service owner's public test gives, which keeps no sandbox exit to show what the external
    stands for (service_test_tags). Explicit data replaces of's data and adds package test_files
    unless package_test_files = False. Only a non-shared part can replace the inner's data.

    shared runs of's inner Go test itself, compiled and linked once for of and every shared part,
    under a public test of the part's own with the part's args, check, tools and images
    (_shared_part). A shared part or a part with deadline = 0 runs no memory cap.
    shared_inner, as go_test's, leaves the args off this part's own inner, on its public test
    alone, so that parts shared with this part run its binary with their own args."""
    if not package_test_files and (shared or data == None):
        fail("%s: package_test_files = False requires explicit data on a non-shared part" % name)
    public, build = _of(name, of)
    if fixture_binary and (deadline != 0 or case_caps != None or shared or shared_inner or check or tools or race_memory_limit_kb != None):
        fail("%s: fixture_binary needs deadline = 0 and no test-run attributes" % name)
    if race_memory_limit_kb != None and shared:
        fail("%s: a shared part uses its base's binary; give it a part of its own for race_memory_limit_kb" % name)
    if shared:
        if shared_inner:
            fail("%s: shared runs %s's binary, so it has no inner of its own for shared_inner to keep its args off" % (name, of))
        _shared_part(name, of, public, build, args, data, deadline, check, tools, cacheable, services, images, case_caps, kwargs)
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
    part_data = build["data"] if data == None else (_with_package_test_files(data) if package_test_files else data)
    part_tags = common.pop("tags", [])
    if no_deadline:
        part_tags = [tag for tag in part_tags if not tag.startswith("deadline:") and tag != "manual"] + ["manual"]
    given_images = _image_inheritance(public) if images == None else images
    if fixture_binary and given_images:
        fail("%s: a fixture binary loads no images; give it images = []" % name)
    if not given_images:
        part_tags = without_docker(part_tags)
    given_services = part_services(services, part_tags, of_services)
    if fixture_binary:
        if given_services or "manual" not in part_tags:
            fail("%s: a fixture binary needs services = [] and the manual tag" % name)
        _go_test(name = name, data = part_data, tags = test_tags(part_tags, cacheable = cacheable), **common)
        return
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
        case_caps = case_caps,
        record_target = _record_target(name, build),
    )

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

def _shared_part(name, of, public, build, args, data, deadline, check, tools, cacheable, services, images, case_caps, attrs):
    """go_test_part's shared: a public test, as _go_test_or_wrapper writes of's (public_tests),
    that runs of's inner Go test with this part's args, check and tools, so of and its shared parts
    take one compile and link of the package. of is a go_test with a deadline and shared_inner (or
    shards), whose inner keeps no args: an inner's args must be each of its wrappers' too
    (bazel/test-inventory.sh), and the part's args differ. The part takes of's data, env,
    env_inherit, size, timeout, tags and target_compatible_with unless it gives its own, its data in
    addition to of's inner's, and of's services and images unless it names its own.
    Its check and tools are its own: public_tests uses wrapper.sh for the check and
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
    tags = attrs.pop("tags", [])
    if not given_images:
        tags = without_docker(tags)
    docker_images_check("go_test_part " + _label(name), tags, given_images, env = env)
    of_services = _service_inheritance(public)
    given_services = part_services(services, tags, of_services)
    env, env_inherit = _test_service_env(name, tags, given_services, given_images, cacheable, env, env_inherit, inherited)
    part_data = build["data"] if data == None else merge_data(data, build["data"])
    if given_services:
        part_data = service_data(given_services, part_data)
    target_compatible_with = attrs.pop("target_compatible_with", None)
    public_tests(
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
        case_caps = case_caps,
        record_target = _record_target(name, build),
    )

def go_tagged_test(name, of, tag, deadline = None, check = None, tools = [], cacheable = False, services = None, images = None, shards = None, package_test_files = True, case_caps = None, **attrs):
    """The tests of the build tag `tag` of the package of the go_test `of`, written before it in
    this package: a wrapper whose inner is `of` compiled with gotags = [tag], and whose public test
    runs only the tests in the package's files constrained by `//go:build <tag>` alone, which
    //tools/tagged-tests names when the test runs (it refuses a constraint that names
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
      shards: the count of its shards, as go_test's shards.
      package_test_files: Add the package's test_files to explicit data. Set False to use only
        explicit data and the Go test sources inspected by the tag selector.
      **attrs: the test's own attributes, which win over `of`'s.
    """
    if not package_test_files and "data" not in attrs:
        fail("%s: package_test_files = False requires explicit data on a tagged test" % name)
    public, build = _of(name, of)
    of_services = _service_inheritance(public)
    inherited = [attr for attr in ["env", "env_inherit"] if attr not in attrs]
    _inherit(attrs, public, build, cacheable)
    if of_services and "importpath" not in attrs and build.get("importpath"):
        attrs["importpath"] = build["importpath"]
    record_target = None if "srcs" in attrs else _record_target(name, build)
    for attr in ["srcs", "deps", "embed", "embedsrcs"]:
        if attr not in attrs and build.get(attr):
            attrs[attr] = build[attr]
    if "data" in attrs:
        data = attrs.pop("data")
        if package_test_files:
            data = _with_package_test_files(data)
    else:
        data = build["data"]
    tags = attrs.pop("tags", [])
    attrs["args"] = _PANIC_ON_EXIT0 + attrs.get("args", [])
    given_services = part_services(services, tags, of_services)
    given_images = _image_inheritance(public) if images == None else images
    if not given_images:
        tags = without_docker(tags)
    _go_test_or_wrapper(name = name, data = data, tags = tags, deadline = deadline, check = check, tagged = tag, tools = tools, cacheable = cacheable, services = given_services, images = given_images, inherited = inherited, attrs = attrs, shards = shards, case_caps = case_caps, record_target = record_target)

def go_tagged_inner(name, of, tag, data = None, visibility = None, x_defs = {}, standalone = False):
    """Compile `of`'s test sources and dependencies with the selected build tag.

    A Bazel test wrapper holds the executable in its data and owns the run.
    A standalone fixture instead runs through its caller, such as the skill-scenario rig.

    Args:
      name: the inner go_test's name.
      of: the go_test whose package's tests it compiles.
      tag: the build tag.
      data: None inherits `of`'s data. A nonempty list adds the package's all_files.
        Use [] when the wrapper supplies the runtime inputs.
      visibility: the packages allowed to use the inner directly.
      x_defs: linker variable overrides for this driver.
      standalone: the caller runs this binary directly, not through a Bazel test wrapper.
    """
    _, build = _of(name, of)
    if data == None:
        data = build["data"]
    elif data:
        all_files()
        data = merge_data(data, [":all_files"])
    _go_test_binary(
        name = name,
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        data = data,
        x_defs = dict(build.get("x_defs", {}), **x_defs),
        gc_goopts = build.get("gc_goopts", []),
        gotags = [tag],
        target_compatible_with = build.get("target_compatible_with", []),
        tags = [] if standalone else ["ci-inner"],
        testonly = True,
        visibility = visibility,
    )

def _vet_each_tag_set(goos, goarch, tool):
    """The lines that end a vet's bash script, run in the module whose root is this package: a go
    vet of the module, with the vet tool at `tool` run through go-vet-tool.sh, for each tag set
    go_build_tags.py prints for goos and goarch, each set printed before its vet. goos, goarch and
    tool are shell text, tool inside double quotes. Every set is vetted before the script fails, so
    one run's log holds the findings of each."""
    root = "../" * (native.package_name().count("/") + 1)
    return [
        "sets=$$(python3 %sbazel/go/go_build_tags.py . %s %s)" % (root, goos, goarch),
        "status=0",
        "while IFS= read -r flag; do",
        "  echo \"Vetting for %s/%s with $$flag\"" % (goos, goarch),
        "  GOOS=%s GOARCH=%s GO_VET_TOOL=\"%s\" go vet -vettool=%sbazel/go/go-vet-tool.sh \"$$flag\" ./... || status=1" % (goos, goarch, tool, root),
        "done <<< \"$$sets\"",
        "exit \"$$status\"",
    ]

def go_vet_darwin(name, data = [], tags = [], deadline = None):
    """The darwin vet of the Go module whose root is this package.

    One GOOS=darwin GOARCH=arm64 go vet for each tag set go_build_tags.py reads
    off the module's own build constraints, run in the checkout by the host go (step_test), so its
    data are what that go reads: the module's tree, go_build_tags.py, go-vet-tool.sh, //:go_work
    (the root go.work and the module files it binds, which choose the toolchain and each module's
    version) and the trees of the other modules this one imports through go.work. Each vet runs
    cmd/vet through go-vet-tool.sh, which keeps the tag set out of the key go vet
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
            "//bazel/go:go-vet-tool.sh",
            "//bazel/go:go_build_tags.py",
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
    go vet -vettool=<it> <flag> ./... in the module for each flag go_build_tags.py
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
    go-vet-tool.sh, which keeps the multichecker's -tags flag out of each package's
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
            "//bazel/go:go-vet-tool.sh",
            "//bazel/go:go_build_tags.py",
        ],
        tags = tags,
        test = command,
        tools = [
            "go",
            "source_tree",
        ],
    )
