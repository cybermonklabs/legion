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

go_test with `services` starts its servers in the target (rules_itest). It writes three targets:
`<name>_inner`, rules_go's go_test, tagged manual; `<name>_run`, an sh_test tagged manual that runs
the inner binary (service-test-run.sh); and `<name>`, the service_test that starts the services,
waits for their health checks and runs `<name>_run` with each server's URL in its environment.
The service_test holds the target's data too, so a `$(rlocationpath)` of the target's env, such as
the path of a pinned program a test starts itself, names a file of its runfiles.

go_test and go_test_part take `tools`, the names of the tools (bazel/tools/defs.bzl) the test runs.
Without services, a target that names tools is a with_tools_test of that name, which runs the
go_test `<name>_inner` with them: the wrapper holds the tools' data and env and the target's tags,
and runs as the target (its args, env, env_inherit, flaky, shard_count, size, timeout). It is
tagged wraps-go-test, by which .github/actions/bazel-test reads its sh_test result as a Go test's:
the wrapped binary writes the wrapper's own test.log. `<name>_inner` holds everything else and
keeps those run attributes too, so it reads as the go_test the target is without tools; its one
tag is manual, so no wildcard runs it on its own.
With services, `<name>_run` holds the tools' data and env too, and service-test-run.sh runs the
inner binary through bazel/tools/with-tools.sh, so the service_test still runs `<name>_run` and
bazel/go/srcs.bzl still finds `<name>_inner` there. A go_test_part reads its base from
`<of>_inner` when `of` names tools or services, and its tags from `of` except wraps-go-test,
which belongs to the target. When data is omitted, a part takes the data of its base; an explicit
data list replaces it, with all_files and bazel_pins added. Tool activation is per target: a part
runs only the tools it names.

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
load("//bazel/go:services.bzl", "JOB_URLS", "SANDBOX_EXITS", "SERVICES", "job_service_urls", "service_data", "service_env", "with_job_urls", "without")
load("//bazel/sh:defs.bzl", "step_test", "test_tags")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tools_test")

# The services a go_test may name (bazel/go/services.bzl, which harness_test reads too), and the
# tags that take a test out of the sandbox.
_SERVICES = SERVICES
_SANDBOX_EXITS = SANDBOX_EXITS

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

# The prefix of the tag that names each retained job service an owner's service_test reads
# (job_services), from which go_test_part gives a part the same job_services.
_JOB_SERVICE_TAG = "job-service="

def service_test_tags(tags, job_services):
    """The tags of an owner's service_test: tags less the sandbox exits, which the owner runs without.

    An owner that reads no job's server runs under block-network, so its tests reach nothing but
    the servers it starts. One that also reads a job's server (job_services) needs the runner's
    network to reach it, and that server's state is an input of no key, so it stays external:
    cacheable does not lift it. Such an owner also carries a _JOB_SERVICE_TAG tag for each."""
    kept = [tag for tag in without(tags, _SANDBOX_EXITS + ["block-network"]) if not tag.startswith(_JOB_SERVICE_TAG)]
    if job_services:
        return kept + ([] if "external" in kept else ["external"]) + [_JOB_SERVICE_TAG + service for service in job_services]
    return kept + ["block-network"]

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
_SERVICE_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]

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

def _wrapped(name):
    """The name of the go_test that the target name runs through a wrapper."""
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

def go_test(name, data = [], tags = [], tools = [], cacheable = False, services = [], job_services = [], **kwargs):
    """rules_go's go_test, with the package's all_files and //:bazel_pins in its data.

    Args:
      name: the target's name.
      data: the files its tests read.
      tags: the target's tags.
      tools: the tools this target runs (bazel/tools/defs.bzl); none by default.
      cacheable: opt out of automatic external tagging for this target only.
      services: the servers this target starts, using _SERVICES names; none by default.
      job_services: retained servers it reads beside those it starts, using _SERVICES names;
        none by default. A target that names one stays external (service_test_tags).
      **kwargs: rules_go's go_test attributes.
    """
    all_files()
    kwargs["args"] = _PANIC_ON_EXIT0 + kwargs.get("args", [])
    _test(
        name = name,
        data = merge_data(data, [":all_files", "//:bazel_pins"]),
        tags = tags,
        tools = tools,
        cacheable = cacheable,
        services = services,
        job_services = job_services,
        **kwargs
    )

def _test(name, data, tags, tools, cacheable, services = [], job_services = [], inherited = [], **kwargs):
    """go_test, its data already holding the package's all_files and //:bazel_pins. `inherited`
    names the attributes go_test_part copied from its `of`."""
    env = kwargs.get("env", {})
    env_inherit = kwargs.get("env_inherit", [])
    if "env_inherit" in inherited:
        # The job URLs `of` inherits are `of`'s; the part takes its own below.
        env_inherit = [key for key in env_inherit if key not in JOB_URLS]
        kwargs["env_inherit"] = env_inherit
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
        kwargs["env"] = env
        kwargs["env_inherit"] = env_inherit
    if not services:
        # Only an external target inherits the job's servers: a target whose result may be reused
        # reads none.
        if NO_TEST_SERVICES not in tags and "external" in test_tags(tags, cacheable = cacheable):
            kwargs["env_inherit"] = with_job_urls(env_inherit, JOB_URLS)
        if tools:
            _go_test_with_tools(name, data, tags, tools, cacheable, kwargs)
        else:
            _go_test(name = name, data = data, tags = test_tags(tags, cacheable = cacheable), **kwargs)
        return
    given = service_env("go_test " + _label(name), services, env)
    data = service_data(services, data)
    _go_test(
        name = _wrapped(name),
        data = data,
        tags = ["manual"] + _without(tags, _SANDBOX_EXITS + ["manual"]),
        **kwargs
    )
    run_env = {
        "SERVICE_TEST_GO_CPU_EXEC": "$(rlocationpath //.github/scripts:go-cpu-exec.py)",
        "SERVICE_TEST_INNER": "$(rlocationpath :%s)" % _wrapped(name),
    }
    run_data = [
        ":" + _wrapped(name),
        "//.github/scripts:go-cpu-exec.py",
    ]
    if tools:
        declared = tool_attributes(tools)
        run_env = run_env | declared.env | {"SERVICE_TEST_TOOLS": "$(rlocationpath //bazel/tools:with-tools.sh)"}
        run_data = merge_data(run_data, declared.data + ["//bazel/tools:with-tools.sh"])

        # The tool variables win over the caller's, as with_tools_test's do, and rules_itest refuses
        # a key that both the service_test and the test it runs set.
        env = {key: value for key, value in env.items() if key not in run_env}
    sh_test(
        name = name + "_run",
        srcs = ["//bazel/go:service-test-run.sh"],
        data = run_data,
        env = run_env,
        tags = ["manual"],
        visibility = ["//visibility:private"],
    )
    run = ":" + name + "_run"

    # svcinit runs the test it is given with its own arguments and its own environment, the
    # service_test's env merged in: rules_itest drops the test's args (rules_itest #54), and Bazel
    # applies a test's env only to a test it runs itself. So the inner test's args, env and
    # env_inherit are the service_test's, and so is its data, against which the service_test
    # expands each `$(rlocationpath)` of that env.
    service_test(
        name = name,
        test = run,
        services = [_SERVICES[service].label for service in services],
        data = data,
        env = env | given,
        args = kwargs.get("args", []),
        env_inherit = with_job_urls(env_inherit, job_service_urls(job_services)),
        # test_tags first: a target that leaves the sandbox stays external unless it is cacheable,
        # and service_test_tags then drops only the tags that leave the sandbox, keeping external
        # on a target that reads a job's server.
        tags = service_test_tags(test_tags(tags, cacheable = cacheable), job_services),
        visibility = kwargs.get("visibility"),
        **{attr: kwargs[attr] for attr in _SERVICE_RUN_ATTRS if attr in kwargs}
    )

def anchored(names):
    """The `-test.run` or `-test.skip` pattern that takes exactly the top-level tests names, as
    `^(A|B)$`; the `$` is written `$$`, since Bazel expands make variables in a test's args."""
    return "^(" + "|".join(names) + ")$$"

# The attributes a part takes from `of` unless the part gives its own: what its tests read and
# need from the runner (env, the variables it inherits, x_defs stamps) and how long and where they
# may run (size, timeout, and tags but _OWN_TAGS). A part's tests are some of `of`'s, so each holds
# for them as it holds for `of`.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout"]

# The tags a part never takes from `of`: _WRAPS_GO_TEST, which a tools wrapper adds to its own
# target.
_OWN_TAGS = [_WRAPS_GO_TEST]

def _part_base(name, of):
    """The go_test of `of`, its public tags, its services and its job_services. A tools or
    services wrapper's go_test _wrapped(of) holds the inherited attributes but not the public tags."""
    base = native.existing_rule(of)
    if base and base["kind"] == "go_test":
        return base, base.get("tags", []), [], []
    wrapped = native.existing_rule(_wrapped(of))
    if not base or not wrapped or wrapped["kind"] != "go_test":
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    tags = base.get("tags", [])
    services = []
    job_services = []
    if base["kind"] == "service_test":
        job_services = [tag[len(_JOB_SERVICE_TAG):] for tag in tags if tag.startswith(_JOB_SERVICE_TAG)]
        tags = [tag for tag in _without(tags, ["block-network"]) if not tag.startswith(_JOB_SERVICE_TAG)]
        services = _services_of(base)
    return wrapped, tags, services, job_services

def go_test_part(name, of, args, data = None, tools = [], cacheable = False, services = None, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with its own args (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part inherits `of`'s env, env_inherit, x_defs, gc_goopts, size, timeout and tags (but
    wraps-go-test) unless it gives its own. When data is omitted, it takes the data of `of`'s
    go_test; explicit data replaces it, with all_files and //:bazel_pins added. Where `of` names
    tools or services, these are its `<of>_inner`'s but for its tags, which are `of`'s. Tools are
    per target: a part runs only the tools it names.

    The part starts the services part_services gives it: its own (`services`, as go_test takes
    them) where it names them, none where it is tagged NO_TEST_SERVICES, else `of`'s. A part whose
    tests need a server names its own, so its services stay the same when `of`'s change. A part
    that starts services reads the job's servers `of` reads (its job_services) too."""
    base, base_tags, of_services, of_job_services = _part_base(name, of)
    if of_services and "importpath" not in kwargs and base.get("importpath"):
        kwargs["importpath"] = base["importpath"]
    tags = kwargs.pop("tags", None)
    if tags == None:
        # Opting out is per target, not inherited from `of`: a cacheable part discards the external
        # of a go_test `of`, whose sandbox exits it takes as well, so test_tags gives external back
        # where they still call for it. An owner's service_test keeps no sandbox exit to read it
        # from, so a part of an owner keeps its external. An external supplied on the part stays.
        tags = [tag for tag in base_tags if tag not in _OWN_TAGS and not (cacheable and tag == "external" and not of_services)]
    inherited = []
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
            inherited.append(attr)
    common = dict(
        srcs = base["srcs"],
        embed = base.get("embed", []),
        embedsrcs = base.get("embedsrcs", []),
        deps = base.get("deps", []),
        args = _PANIC_ON_EXIT0 + args,
        **kwargs
    )
    part_data = base["data"] if data == None else merge_data(data, [":all_files", "//:bazel_pins"])
    given_services = part_services(services, tags, of_services)
    _test(
        name = name,
        data = part_data,
        tags = tags,
        tools = tools,
        cacheable = cacheable,
        services = given_services,
        job_services = of_job_services if given_services else [],
        inherited = inherited,
        **common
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
