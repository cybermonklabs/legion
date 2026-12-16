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

go_test with `services` starts its servers with rules_itest. `<name>_inner` is the manual,
ci-inner Go test; `<name>_run` runs it after service health checks. The public label is a
service_test, or a timed_service_test around `<name>_service` when a deadline is set. The timed
wrapper covers service startup and cleanup as well as the test. Both public forms name the inner
Go target directly in data, alongside the files used by the test and its environment.

go_test and go_test_part take `tools`, the names of the tools (bazel/tools/defs.bzl) the test runs.
Tools, deadlines, checks and tags compose with services. A part inherits its base's services
unless it selects its own; tools and checks are per target.

go_vet_darwin is the darwin vet of one Go module, a step_test that its job's Bazel unit runs.

A wrapped go_test: a test with services, tools, a deadline, a check or a tag, and go_tagged_test.
Its public label runs an inner test: the go_test `<name>_inner`, the same go_test tagged ci-inner
and manual, so no wildcard and no selection names it, or, for a go_test_part that builds its
base's binary, its base's inner; only public tests run an inner, each holding all of its args,
data and env (bazel/test-inventory.sh holds each ci-inner test to that). Bazel applies a test's
args, env, env_inherit, size, timeout, shard_count, flaky, local and tags only to the test it runs
itself, the public one, so each goes there and passes on to the inner; data and
target_compatible_with go on both. Of its args the inner keeps only -test.paniconexit0, which every
public test passes first, so it holds nothing a public test does not pass. That lets a
go_test_part whose build is its base's run its base's inner instead of an inner of its own
(_can_share): the package compiles once for each build (race, tags, x_defs, gc_goopts and every
other build attribute), however many parts run it. A part that builds otherwise, or that holds
less data or env than its base's inner, keeps an inner of its own. A reader of a part's list of
tests (.github/scripts/go_name_lists.py) reads it off the public test's args.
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
load("@rules_itest//:itest.bzl", "service_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/go:services.bzl", "JOB_URLS", "SANDBOX_EXITS", "SERVICES", "job_service_urls", "service_data", "service_env", "with_job_urls", "without")
load("//bazel/sh:defs.bzl", "deadline_of", "deadline_test", "service_deadline_test", "step_test", "test_tags")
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
    """The tags of an owner's service_test: test_tags' tags of the target, less the sandbox exits,
    which the owner runs without.

    A sandbox exit says the target's tests read what no input of its key holds (the checkout, the
    host's tools), and linux-sandbox mounts the host's files read-only, so the owner's sandbox does
    not stop such a read: the external test_tags gave the target for it stays. An owner that reads
    no job's server runs under block-network, so its tests reach nothing but the servers it
    starts. One that also reads a job's server (job_services) needs requires-network to reach it,
    and that server's state is an input of no key, so it stays external: cacheable does not lift
    it. Such an owner also carries a _JOB_SERVICE_TAG tag for each."""
    kept = [tag for tag in without(tags, _SANDBOX_EXITS + ["block-network"]) if not tag.startswith(_JOB_SERVICE_TAG)]
    if job_services:
        return kept + ([] if "external" in kept else ["external"]) + ["requires-network"] + [_JOB_SERVICE_TAG + service for service in job_services]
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

# go test passes -test.paniconexit0 to each test binary and rules_go's go_test does not, so a test
# that calls os.Exit(0) before its tests end would pass. It comes first, as go test puts it, since
# Go stops reading flags at the first argument that is not one.
_PANIC_ON_EXIT0 = ["-test.paniconexit0"]

def go_test(name, data = [], tags = [], deadline = None, check = None, tagged = None, tools = [], cacheable = False, services = [], job_services = [], **kwargs):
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
        services = services,
        job_services = job_services,
        attrs = kwargs,
    )

# A wrapper's run attributes belong to its public test. Keep the user's env on the inner too so
# a part can inherit it without inheriting the generated tool env of the public test. Visibility
# is also needed on both: source collectors in another package can name the inner Go test.
_PUBLIC_ATTRS = ["env", "env_inherit", "size", "timeout", "shard_count", "flaky", "local", "visibility"]
_SHARED_ATTRS = ["env", "visibility"]
_TAGGED_TESTS = "//tools/bazelci/cmd/tagged-tests"

def _go_test_or_wrapper(name, data, tags, deadline, check, tagged, tools, cacheable, attrs, services = [], job_services = [], inherited = [], share = None):
    """Declare one public test; its inner Go test is never independently selected. share, where
    given, is an existing ci-inner Go test of this package (go_test_part's base's) that the public
    test runs in place of an inner of its own wherever _can_share says the two are one binary."""
    env = attrs.get("env", {})
    env_inherit = attrs.get("env_inherit", [])
    if "env_inherit" in inherited:
        env_inherit = [key for key in env_inherit if key not in JOB_URLS]
    error = job_services_error(_label(name), services, job_services, tags)
    if error:
        fail(error)
    service_env("go_test " + _label(name), job_services, env)
    if NO_TEST_SERVICES in tags:
        given = no_services_env(_label(name), services, env, env_inherit, inherited)
        if given.error:
            fail(given.error)
        env, env_inherit = given.env, given.env_inherit
    elif not services and "external" in test_tags(tags, cacheable = cacheable):
        # A target's fixed value wins over a job URL, including an empty value that selects a
        # private fixture instead of a partially configured job service.
        env_inherit = with_job_urls(
            [key for key in env_inherit if key not in env],
            [key for key in JOB_URLS if key not in env],
        )
    attrs["env"] = env
    attrs["env_inherit"] = env_inherit
    if deadline == None and check == None and tagged == None and not tools and not services:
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

    # The inner keeps only -test.paniconexit0 of its args, which every public test passes it
    # first; the public test passes it the rest, as Bazel applies args only to the test it runs. So
    # an inner holds nothing one public test passes and another does not, and the inner of one
    # test can serve another of the same build: share's, where it builds the same binary.
    inner_args = list(attrs.get("args", []))
    shared = share and _can_share(share, attrs, data)
    inner = share["name"] if shared else name + "_inner"
    if not shared:
        _go_test(name = inner, data = data, tags = ["ci-inner", "manual"], **(attrs | {"args": [arg for arg in _PANIC_ON_EXIT0 if arg in inner_args]}))

    # No -test.timeout here: rules_go sets the inner's from TEST_TIMEOUT, which deadline.sh and
    # wrapper.sh set (the module docstring says how).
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
    if services:
        _service_go_test(name, inner, src, args, data, tags, tools, cacheable, deadline, services, job_services, public, attrs)
        return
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

def _service_go_test(name, inner, src, args, data, tags, tools, cacheable, deadline, services, job_services, public, attrs):
    env = dict(public.get("env") or {})
    env.pop("GO_TEST_RUN_FROM_BAZEL", None)
    given = service_env("go_test " + _label(name), services, env)
    run_env = {
        "SERVICE_TEST_GO_CPU_EXEC": "$(rlocationpath //.github/scripts:go-cpu-exec.py)",
        "SERVICE_TEST_INNER": "$(rlocationpath %s)" % src,
    }
    run_data = merge_data([":" + inner], [src, "//bazel/go:service-test-run.sh", "//.github/scripts:go-cpu-exec.py"])
    run_data = merge_data(run_data, data)
    if tools:
        declared = tool_attributes(tools)
        run_env.update(declared.env)
        run_env["SERVICE_TEST_TOOLS"] = "$(rlocationpath //bazel/tools:with-tools.sh)"
        run_data = merge_data(run_data, declared.data + ["//bazel/tools:with-tools.sh"])
        env = {key: value for key, value in env.items() if key not in run_env}
    sh_test(
        name = name + "_run",
        srcs = ["//bazel/go:service-test-run.sh"],
        data = run_data,
        env = run_env,
        tags = ["manual", "ci-service-inner"],
        visibility = ["//visibility:private"],
        target_compatible_with = attrs.get("target_compatible_with"),
    )

    # test_tags first: a target tagged with a sandbox exit stays external unless it is cacheable
    # (requires-network: even then), and service_test_tags then drops only the exits.
    public_tags = service_test_tags(test_tags(tags, cacheable = cacheable), job_services)
    service_name = name + "_service" if deadline != None else name
    service_data_files = merge_data(data, run_data)
    run_attrs = {attr: public[attr] for attr in _SERVICE_RUN_ATTRS + ["visibility"] if attr in public}
    if attrs.get("target_compatible_with") != None:
        run_attrs["target_compatible_with"] = attrs["target_compatible_with"]
    service_test(
        name = service_name,
        test = ":" + name + "_run",
        services = [_SERVICES[service].label for service in services],
        data = service_data_files,
        env = env | given,
        args = args,
        env_inherit = with_job_urls(public.get("env_inherit", []), job_service_urls(job_services)),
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

# Parts inherit user env and build attributes from the inner, and run attributes from the public
# test. The public test's env also holds generated tool variables: inheriting those would give a
# part tools it did not name, or point LEGION_WRAPPED_TEST at its parent's binary.
_PART_INHERITS = ["env", "env_inherit", "x_defs", "gc_goopts", "size", "timeout", "tags", "target_compatible_with"]
_BUILD_INHERITS = ["env", "x_defs", "gc_goopts"]
_OWN_TAGS = ["daily-compare"]

def _of(name, of):
    """Return of's public test and its Go build rule, which differ only for a wrapper: the inner it
    runs, its own `<of>_inner` or the one it shares (_held_inner)."""
    base = native.existing_rule(of)
    if not base:
        fail("%s: no go_test %s is written before it in this package" % (name, of))
    if base["kind"] in ["sh_test", "service_test", "timed_service_test"]:
        inner = _held_inner(base, of + "_inner")
        if inner:
            return base, inner
    return base, base

def _ci_inner(name):
    rule = native.existing_rule(name)
    return rule if rule and rule["kind"] == "go_test" and "ci-inner" in (rule.get("tags") or []) else None

# The env keys through which a wrapper names what it runs: a service runner's inner or wrapper.sh
# (service-test-run.sh), and with-tools.sh's wrapped test.
_RUNS_ENV = ["SERVICE_TEST_INNER", "LEGION_WRAPPED_TEST"]

# wrapper.sh's own options ahead of the test it runs, and how many operands each takes
# (_go_test_or_wrapper's runner_args): a check may itself be a Go test's inner.
_RUNNER_OPTIONS = {"--check": 1, "--tagged": 3}

def _named_inner(text):
    """The ci-inner Go test of this package that text, $(rootpath :x) or $(rlocationpath :x), names;
    None for any other text."""
    for prefix in ["$(rootpath ", "$(rlocationpath "]:
        if text.startswith(prefix) and text.endswith(")"):
            named = native.package_relative_label(text[len(prefix):-1])
            if named.repo_name == "" and named.package == native.package_name():
                return _ci_inner(named.name)
    return None

def _held_inner(public, own):
    """The ci-inner Go test of this package that the wrapper public runs: own, its own inner, or
    else the one its runner names, which it shares with the test that declared it (_can_share).
    _go_test_or_wrapper names the inner as $(rootpath :x) or $(rlocationpath :x): in a service
    runner's or a tools wrapper's env (_RUNS_ENV), or in a shell wrapper's or a checked service's
    args, after wrapper.sh's options (_RUNNER_OPTIONS) and ahead of the test's own args. Only those
    keys and that argument are read: a check, and a user's env, args and data, may name other
    inners."""
    inner = _ci_inner(own)
    if inner:
        return inner
    for rule in [native.existing_rule(public["name"] + "_run"), public]:
        if not rule:
            continue
        env = rule.get("env") or {}
        for key in _RUNS_ENV:
            inner = _named_inner(env.get(key, ""))
            if inner:
                return inner
        skip = 0
        for text in rule.get("args") or []:
            if skip:
                skip -= 1
            elif text in _RUNNER_OPTIONS:
                skip = _RUNNER_OPTIONS[text]
            else:
                inner = _named_inner(text)
                if inner:
                    return inner
    return None

# What a part may set and still run its base's inner: the build attributes _can_share compares,
# on both sides, and the attributes of its run, which its public test carries. _SHARE_COMPARED
# names every attribute of rules_go's go_test (0.65.0, go/private/rules/test.bzl) that reaches the
# test binary, rundir among them, which the generated test main compiles in, and two of Bazel's
# common ones: features, which rules_go's C toolchain context reads, and toolchains, whose make
# variables it expands in gc_goopts and x_defs (go/private/context.bzl). A base inner that sets one
# the part does not, or the other way round, is another binary.
_SHARE_COMPARED = [
    "features",
    "toolchains",
    "srcs",
    "embed",
    "embedsrcs",
    "deps",
    "importpath",
    "race",
    "msan",
    "pure",
    "static",
    "cgo",
    "cdeps",
    "copts",
    "cppopts",
    "cxxopts",
    "clinkopts",
    "goos",
    "goarch",
    "gotags",
    "x_defs",
    "gc_goopts",
    "gc_linkopts",
    "linkmode",
    "rundir",
    "target_compatible_with",
]
_SHARE_RUN = ["args", "env", "env_inherit", "size", "timeout", "shard_count", "flaky", "local", "visibility"]

def _share_value(key, value):
    """value, an attribute of a go_test as written or as native.existing_rule reads it (a list as
    a tuple), with rules_go's defaults as one value: an unset mode, goos, goarch or linkmode is
    "auto", cgo False, an unset list or dict empty."""
    if key in ["race", "msan", "pure", "static", "goos", "goarch", "linkmode"] and value in [None, "", "auto"]:
        return "auto"
    if key == "cgo" and value in [None, False]:
        return None
    if type(value) in ["list", "tuple"]:
        value = list(value)
    if type(value) == "dict":
        value = dict(value)
    if value in [None, "", [], {}]:
        return None
    return value

def _can_share(inner, attrs, data):
    """Whether a wrapper whose inner would be a go_test of attrs (its public attributes taken out)
    and data may run inner, an existing ci-inner go_test of this package, in its place: the two
    build one test binary, and inner holds no env and no data the wrapper lacks, so the wrapper
    holds everything its run reads, as bazel/test-inventory.sh holds a wrapper to."""
    for key in attrs:
        if key not in _SHARE_COMPARED + _SHARE_RUN:
            return False
    for key in _SHARE_COMPARED:
        if _share_value(key, attrs.get(key)) != _share_value(key, inner.get(key)):
            return False
    env = attrs.get("env") or {}
    for key, value in (inner.get("env") or {}).items():
        if env.get(key) != value:
            return False
    if type(data) not in ["list", "tuple"] or type(inner.get("data") or []) not in ["list", "tuple"]:
        return False
    held = [str(native.package_relative_label(label)) for label in data]
    for label in inner.get("data") or []:
        if str(native.package_relative_label(label)) not in held:
            return False
    return True

def _service_of(public):
    if public["kind"] == "service_test":
        return public
    if public["kind"] == "timed_service_test":
        return native.existing_rule(public["name"] + "_service")
    return None

def _service_inheritance(public):
    service = _service_of(public)
    if not service:
        return [], []
    tags = public.get("tags", [])
    return _services_of(service), [tag[len(_JOB_SERVICE_TAG):] for tag in tags if tag.startswith(_JOB_SERVICE_TAG)]

def _inherit(attrs, public, build, cacheable):
    """Take only missing attributes. Pairing and opting out of external are each target's own."""
    for attr in _PART_INHERITS:
        service = _service_of(public)
        source = build if attr in _BUILD_INHERITS else (service if attr == "env_inherit" and service else public)
        if attr not in attrs and source.get(attr):
            value = source[attr]
            if attr == "tags":
                value = [tag for tag in value if tag not in _OWN_TAGS and not (service and (tag == "block-network" or tag.startswith(_JOB_SERVICE_TAG))) and not (cacheable and tag == "external" and not service)]
            attrs[attr] = value

def go_test_part(name, of, args, data = None, deadline = None, check = None, tools = [], cacheable = False, services = None, job_services = None, **kwargs):
    """A part of of's Go test: its sources, dependencies and embedded library with its own args.

    Read build attributes, data and the user's env from the inner of a wrapper, and run
    attributes from its public test. A deadline is inherited unless this part gives its own;
    deadline = 0 gives it none, for a part that is no test run of its own (a rig's executable,
    which its runner calls with test flags, so it must be the Go test binary, not a wrapper).
    Tools, check and daily-compare are per target. cacheable drops an inherited external tag,
    never an explicitly supplied one, nor one a service owner's public test gives, which keeps no
    sandbox exit to show what the external stands for (service_test_tags). Explicit data replaces
    of's data plus all_files and pins. A wrapped part whose build is its base's runs its base's
    inner, compiling nothing of its own (_can_share)."""
    public, build = _of(name, of)
    of_services, of_job_services = _service_inheritance(public)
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
    part_data = build["data"] if data == None else merge_data(data, [":all_files", "//:bazel_pins"])
    part_tags = common.pop("tags", [])
    if no_deadline:
        # The base's deadline tag came with its tags: a part with no deadline claims none.
        part_tags = [tag for tag in part_tags if not tag.startswith("deadline:")]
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
        job_services = (of_job_services if job_services == None else job_services) if given_services else (job_services or []),
        inherited = inherited,
        attrs = common,
        # A part that builds its base's test binary runs its base's inner rather than compile
        # the package again (_can_share): one compile for each build of the package.
        share = build if build["name"] != public["name"] else None,
    )

def go_tagged_test(name, of, tag, deadline = None, check = None, tools = [], cacheable = False, services = None, job_services = None, **attrs):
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
    of_services, of_job_services = _service_inheritance(public)
    inherited = [attr for attr in ["env", "env_inherit"] if attr not in attrs]
    _inherit(attrs, public, build, cacheable)
    if of_services and "importpath" not in attrs and build.get("importpath"):
        attrs["importpath"] = build["importpath"]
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
    given_services = part_services(services, tags, of_services)
    _go_test_or_wrapper(name = name, data = data, tags = tags, deadline = deadline, check = check, tagged = tag, tools = tools, cacheable = cacheable, services = given_services, job_services = (of_job_services if job_services == None else job_services) if given_services else (job_services or []), inherited = inherited, attrs = attrs)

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
            "if [ -n \"$${LEGION_DARWIN_VET_GOCACHE:-}\" ]; then export GOCACHE=\"$$LEGION_DARWIN_VET_GOCACHE\"; fi; " +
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
        env_inherit = ["LEGION_DARWIN_VET_GOCACHE"],
        tags = tags + [
            "no-sandbox",
            "requires-network",
        ],
    )
