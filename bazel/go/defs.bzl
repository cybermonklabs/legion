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

go_test with `services` starts its servers in the target (rules_itest). It writes three targets:
`<name>_inner`, rules_go's go_test, tagged manual; `<name>_run`, an sh_test tagged manual that runs
the inner binary (service-test-run.sh); and `<name>`, the service_test that starts the services,
waits for their health checks and runs `<name>_run` with each server's URL in its environment.
The service_test holds the target's data too, so a `$(rlocationpath)` of the target's env, such as
the path of a pinned program a test starts itself, names a file of its runfiles.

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
load("@rules_itest//:itest.bzl", "service_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "SANDBOX_EXITS", "SERVICES", "service_data", "service_env", "without")
load("//bazel/sh:defs.bzl", "step_test", "test_tags")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tool_env", "without_tool_env")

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

def _label(name):
    return "//%s:%s" % (native.package_name(), name)

_without = without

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
    """rules_go's go_test, with the package's all_files and //:bazel_pins in its data.

    Args:
      name: the target's name.
      data: the files its tests read.
      tags: the target's tags.
      tools: the tools this target activates (bazel/tools/defs.bzl).
      cacheable: opt out of automatic external tagging for this target only.
      **kwargs: rules_go's go_test attributes, `services` for the servers this target starts,
        and `job_services` for retained servers it reads beside those it starts.
        Both lists use _SERVICES names and default to empty.
    """
    all_files()
    if tools:
        declared = tool_attributes(tools)
        data = _with_tool_data(name, data, declared)
        kwargs["env"] = with_tool_env(kwargs.pop("env", {}), declared)
    _test(
        name = name,
        data = merge_data(data, [":all_files", "//:bazel_pins"]),
        tags = tags,
        cacheable = cacheable,
        **kwargs
    )

def _test(name, data, env = {}, services = [], job_services = [], tags = [], args = [], env_inherit = [], visibility = None, inherited = [], cacheable = False, **kwargs):
    """go_test, its data already holding the package's all_files and //:bazel_pins. `inherited`
    names the attributes go_test_part copied from its `of`."""
    error = job_services_error(_label(name), services, job_services, tags)
    if error:
        fail(error)
    # Validate retained names and env collisions, but never replace their inherited URLs.
    service_env("go_test " + _label(name), job_services, env)
    if NO_TEST_SERVICES in tags:
        given = no_services_env(_label(name), services, env, env_inherit, inherited)
        if given.error:
            fail(given.error)
        env, env_inherit = given.env, given.env_inherit
    if not services:
        _go_test(
            name = name,
            data = data,
            env = env,
            tags = test_tags(tags, cacheable = cacheable),
            args = args,
            env_inherit = env_inherit,
            visibility = visibility,
            **kwargs
        )
        return
    given = service_env("go_test " + _label(name), services, env)
    data = service_data(services, data)
    _go_test(
        name = name + "_inner",
        data = data,
        env = env,
        args = args,
        env_inherit = env_inherit,
        tags = ["manual"] + _without(tags, _SANDBOX_EXITS + ["manual"]),
        visibility = visibility,
        **kwargs
    )
    sh_test(
        name = name + "_run",
        srcs = ["//bazel/go:service-test-run.sh"],
        data = [
            ":" + name + "_inner",
            "//.github/scripts:go-cpu-exec.py",
        ],
        env = {
            "SERVICE_TEST_GO_CPU_EXEC": "$(rlocationpath //.github/scripts:go-cpu-exec.py)",
            "SERVICE_TEST_INNER": "$(rlocationpath :%s_inner)" % name,
        },
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )

    # svcinit runs the test it is given with its own arguments and its own environment, the
    # service_test's env merged in: rules_itest drops the test's args (rules_itest #54), and Bazel
    # applies a test's env only to a test it runs itself. So the inner test's args, env and
    # env_inherit are the service_test's, and so is its data, against which the service_test
    # expands each `$(rlocationpath)` of that env.
    service_test(
        name = name,
        test = ":" + name + "_run",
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
# may run (size, timeout, tags). A part's tests are some of `of`'s, so each holds for them as it
# holds for `of`.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout", "tags"]

def go_test_part(name, of, args, data = None, tools = [], cacheable = False, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with its own args (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part inherits `of`'s env, env_inherit, x_defs, gc_goopts, size, timeout and tags unless it
    gives its own. When data is omitted, a part with no tools drops only data the base macro added
    solely for its tools while keeping caller-owned data; a part naming tools keeps the base data.
    Explicit data replaces inherited data, with all_files, //:bazel_pins and the part's own tool
    data added. Where `of` has services, inherited attributes come from `<of>_inner`, except tags,
    which come from the public service_test. Tool activation and cacheable are per target.

    The part starts the services part_services gives it: its own (`services`, as go_test takes
    them) where it names them, none where it is tagged NO_TEST_SERVICES, else `of`'s. A part whose
    tests need a server names its own, so its services stay the same when `of`'s change."""
    base = native.existing_rule(of)
    if not base:
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    inherit_tags = "tags" not in kwargs
    inherit_env = "env" not in kwargs
    of_services = []
    if base["kind"] == "service_test":
        wrapped = base
        base = native.existing_rule(of + "_inner")
        if not base:
            fail("go_test_part %s: %s is a service_test that go_test did not write (no %s_inner before it)" % (name, of, of))
        if "importpath" not in kwargs and base.get("importpath"):
            kwargs["importpath"] = base["importpath"]
        if "tags" not in kwargs:
            # The target's own tags with block-network, which go_test gives a part with services
            # again; the inner's hold manual.
            kwargs["tags"] = _without(wrapped["tags"], ["block-network"])
        of_services = _services_of(wrapped)
    inherited = []
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
            inherited.append(attr)
    if cacheable and inherit_tags:
        # Opting out is per target, not inherited from `of`; discard its inherited
        # protection, but preserve an external tag supplied on this part itself.
        kwargs["tags"] = [tag for tag in kwargs.get("tags", []) if tag != "external"]
    if inherit_env and kwargs.get("env"):
        kwargs["env"] = without_tool_env(kwargs["env"])
    declared = tool_attributes(tools)
    if declared.env:
        kwargs["env"] = with_tool_env(kwargs.get("env", {}), declared)
    kwargs["services"] = part_services(kwargs.get("services"), kwargs.get("tags", []), of_services)
    common = dict(
        name = name,
        srcs = base["srcs"],
        embed = base.get("embed", []),
        embedsrcs = base.get("embedsrcs", []),
        deps = base.get("deps", []),
        args = args,
        inherited = inherited,
        **kwargs
    )
    if data == None:
        part_data = base["data"] if tools else _without_tool_data(of, base["data"])
    else:
        part_data = merge_data(data, [":all_files", "//:bazel_pins"])
    _test(data = _with_tool_data(name, part_data, declared), cacheable = cacheable, **common)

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
