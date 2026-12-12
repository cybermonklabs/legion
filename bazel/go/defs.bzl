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

go_test with `services` starts its servers in the target (rules_itest). Its manual inner Go
test runs through service-test-run.sh, which preserves package-directory and CPU-recording
behavior. A tool-using owner composes the shared tool executor around that adapter. The public
service_test starts the services, waits for health and forwards its args and environment.
It also holds the caller's data so its `$(rlocationpath)` values resolve against those inputs.

go_test and go_test_part take `tools`, the names in bazel/tools/defs.bzl. A tool-using target
runs through the shared with_tools_test executor, with no run_under flag. Its inner Go test
keeps the caller's source, data and run attributes; tools belong only to the wrapper. A part
reads its base from that inner Go test and its tags from the public target, except daily-compare,
which is per target. Each part activates only the tools it names.

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.
"""

load(
    "@rules_go//go:def.bzl",
    _go_binary = "go_binary",
    _go_library = "go_library",
    _go_test = "go_test",
)
load("@rules_itest//:itest.bzl", "service_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "SANDBOX_EXITS", "SERVICES", "service_data", "service_env", "without")
load("//bazel/sh:defs.bzl", "step_test")
load("//bazel/tools:defs.bzl", "merge_data", "test_tags", "with_tools_test")

# The services a go_test may name (bazel/go/services.bzl, which harness_test reads too), and the
# tags that take a test out of the sandbox.
_SERVICES = SERVICES
_SANDBOX_EXITS = SANDBOX_EXITS

# The tag of a go_test whose selected tests need no running server, though its sources reach a
# server's helper. Such a target names no services, and each variable a service of _SERVICES gives
# as its server's URL, and each of _JOB_NATS_URLS, is empty in the target's env: a test's own env
# overrides --test_env, so the job's server URL .bazelrc still passes reaches none of its tests.
NO_TEST_SERVICES = "no-test-services"

# The URLs of the NATS server a CI job runs. No service of _SERVICES gives them; a target tagged
# NO_TEST_SERVICES takes each empty, so a job or a caller that sets one reaches none of its tests.
_JOB_NATS_URLS = ["LEGION_TEST_NATS_MONITOR_URL", "LEGION_TEST_NATS_URL"]

def _service_variables():
    """Each variable a service of _SERVICES gives a test, and each of _JOB_NATS_URLS, sorted."""
    names = list(_JOB_NATS_URLS)
    for service in _SERVICES.values():
        for key in service.env:
            if key not in names:
                names.append(key)
    return sorted(names)

def no_services_env(name, services, env, env_inherit, inherited = []):
    """The env and env_inherit of the go_test `name`, tagged NO_TEST_SERVICES.

    Each service URL variable is "" in its env and is none of its env_inherit (a variable Bazel
    inherits overrides one the env gives). A URL variable the caller gives a value, or inherits,
    is refused rather than dropped; one that go_test_part copied from its `of` (`inherited` names
    "env" or "env_inherit") is dropped, since the part's own tests need no server.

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
        env = {key: value for key, value in env.items() if key not in variables} | {key: "" for key in variables},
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

def service_test_tags(tags, job_services):
    """Sandbox tags for an owner that may also read a retained job service."""
    kept = without(tags, _SANDBOX_EXITS + ["block-network"])
    return kept if job_services else kept + ["block-network"]

def job_services_error(name, services, job_services, tags):
    """An invalid mixed-ownership declaration's refusal, or an empty string."""
    if not job_services:
        return ""
    if not services:
        return "go_test %s: job_services requires non-empty services" % name
    for service in job_services:
        if service in services:
            return "go_test %s: %s is in both services and job_services" % (name, service)
    if NO_TEST_SERVICES in tags:
        return "go_test %s: job_services is incompatible with %s" % (name, NO_TEST_SERVICES)
    return ""

# How long and how a test runs, which the service_test takes from the inner test: Bazel times and
# shards the service_test, and svcinit passes TEST_SHARD_* on to the test it runs.
_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]
_TOOL_RUN_ATTRS = _RUN_ATTRS + ["args", "env", "env_inherit", "visibility"]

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

def go_test(name, data = [], tags = [], tools = [], cacheable = False, **kwargs):
    """rules_go's go_test, with package data, declared tools and optional owned services.

    Args:
      name: the public test target's name.
      data: the files its tests read, with the package's all_files and //:bazel_pins added.
      tags: the target's tags.
      tools: the tools this target activates (bazel/tools/defs.bzl).
      cacheable: opt out of automatic external tagging for this target only; an explicit
        external tag still wins.
      **kwargs: rules_go's go_test attributes, services for the servers this target starts,
        and job_services for retained servers it reads beside those it starts.
        Both lists use _SERVICES names and default to empty.
    """
    all_files()
    _test(
        name = name,
        data = merge_data(data, [":all_files", "//:bazel_pins"]),
        tags = tags,
        tools = tools,
        cacheable = cacheable,
        **kwargs
    )

def _go_test_with_tools(name, data, tags, tools, cacheable, kwargs):
    """Keep the Go declaration available to parts; run its binary with the shared executor."""
    _go_test(name = name + "_inner", data = data, tags = ["manual"], **kwargs)
    run = {attr: kwargs[attr] for attr in _TOOL_RUN_ATTRS if attr in kwargs}
    # rules_go sets this only when Bazel runs its go_test directly.
    run["env"] = dict(run.get("env", {}), GO_TEST_RUN_FROM_BAZEL = "1")
    with_tools_test(
        name = name,
        test = ":" + name + "_inner",
        tools = tools,
        data = data,
        tags = tags,
        cacheable = cacheable,
        **run
    )

def _test(name, data, env = {}, services = [], job_services = [], tags = [], args = [], env_inherit = [], visibility = None, inherited = [], tools = [], cacheable = False, **kwargs):
    """Build the Go test and compose service ownership with the shared tool executor."""
    error = job_services_error(_label(name), services, job_services, tags)
    if error:
        fail(error)
    service_env("go_test " + _label(name), job_services, env)
    if NO_TEST_SERVICES in tags:
        given = no_services_env(_label(name), services, env, env_inherit, inherited)
        if given.error:
            fail(given.error)
        env, env_inherit = given.env, given.env_inherit
    common = dict(env = env, args = args, env_inherit = env_inherit, visibility = visibility, **kwargs)
    if not services:
        if tools:
            _go_test_with_tools(name, data, tags, tools, cacheable, common)
        else:
            _go_test(name = name, data = data, tags = test_tags(tags, cacheable = cacheable), **common)
        return
    given = service_env("go_test " + _label(name), services, env)
    data = service_data(services, data)
    _go_test(
        name = name + "_inner",
        data = data,
        tags = ["manual"] + without(tags, _SANDBOX_EXITS + ["manual"]),
        **common
    )
    run_env = {
        "SERVICE_TEST_GO_CPU_EXEC": "$(rlocationpath //.github/scripts:go-cpu-exec.py)",
        "SERVICE_TEST_INNER": "$(rlocationpath :%s_inner)" % name,
    }
    sh_test(
        name = name + "_run",
        srcs = ["//bazel/go:service-test-run.sh"],
        data = [
            ":" + name + "_inner",
            "//.github/scripts:go-cpu-exec.py",
        ],
        env = {} if tools else run_env,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    executable = ":" + name + "_run"
    if tools:
        with_tools_test(
            name = name + "_tools",
            test = executable,
            tools = tools,
            data = [":" + name + "_inner", "//.github/scripts:go-cpu-exec.py"],
            env = run_env,
            tags = ["manual"],
            visibility = ["//visibility:private"],
        )
        executable = ":" + name + "_tools"
    # svcinit forwards this target's args and merges its executable's RunEnvironmentInfo.
    # Caller/service env is set only here, so it cannot collide with the tool wrapper's env.
    service_test(
        name = name,
        test = executable,
        services = [_SERVICES[service].label for service in services],
        data = data,
        env = env | given,
        args = args,
        env_inherit = env_inherit,
        tags = service_test_tags(tags, job_services),
        visibility = visibility,
        **{attr: kwargs[attr] for attr in _RUN_ATTRS if attr in kwargs}
    )

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# The attributes a part takes from `of` unless the part gives its own: what its tests read and
# need from the runner (env, the variables it inherits, x_defs stamps) and how long and where they
# may run (size, timeout and tags but daily-compare). Each part declares its own tools.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout"]
_OWN_TAGS = ["daily-compare"]

def go_test_part(name, of, args, data = None, tools = [], cacheable = False, **kwargs):
    """A test group of `of`, with its sources and inherited run attributes.

    A wrapper keeps tool data outside the Go declaration, so omitted data inherits caller-owned
    base data without activating its tools. Explicit data replaces it, with all_files and pins
    added. Services follow part_services; cacheable and daily-compare are per target.
    """
    public = native.existing_rule(of)
    if not public:
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    base = public if public["kind"] == "go_test" else native.existing_rule(of + "_inner")
    if not base or base["kind"] != "go_test":
        fail("go_test_part %s: %s has no inner go_test written before it in this package" % (name, of))
    tags = kwargs.pop("tags", None)
    if tags == None:
        tags = [tag for tag in public.get("tags", []) if tag not in _OWN_TAGS and not (cacheable and tag == "external")]
        if public["kind"] == "service_test":
            tags = without(tags, ["block-network"])
    if "importpath" not in kwargs and base.get("importpath"):
        kwargs["importpath"] = base["importpath"]
    inherited = []
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
            inherited.append(attr)
    of_services = _services_of(public) if public["kind"] == "service_test" else []
    kwargs["services"] = part_services(kwargs.get("services"), tags, of_services)
    part_data = base["data"] if data == None else merge_data(data, [":all_files", "//:bazel_pins"])
    _test(
        name = name,
        data = part_data,
        srcs = base["srcs"],
        embed = base.get("embed", []),
        embedsrcs = base.get("embedsrcs", []),
        deps = base.get("deps", []),
        args = args,
        tags = tags,
        inherited = inherited,
        tools = tools,
        cacheable = cacheable,
        **kwargs
    )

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
