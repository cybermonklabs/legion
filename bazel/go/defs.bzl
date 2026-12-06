"""The Go rules Gazelle writes, through `# gazelle:map_kind` in //:BUILD.bazel.

Each is rules_go's rule of the same name, and each also declares its package's `all_files`, once:
a filegroup of every file of the package (`glob(["**"])`, which stops at a subpackage, so each file
of the repository is in exactly one package's `all_files`). A test that reads a whole tree holds
the tree's aggregate (`tree`, written by bazel/tree-aggregates.sh), which lists the `all_files` of
every package under it.

go_test also holds its package's `all_files` and //:bazel_pins (.bazelversion and .bazelrc) in its
data. rules_go puts no source of the package in a test's runfiles, and a test runs in its package's
directory of them, so a test that reads a file beside it (its own sources, a fixture, an extract)
finds it there only through data. Bazel reads neither pin as a label, so this is how a change to
either reaches every Go test. Its env holds GOPROXY=off unless it gives GOPROXY itself, so a test
that runs the host go fails at once, naming the module, where it would download one.

go_test with `services` starts its servers in the target (rules_itest). It writes three targets:
`<name>_inner`, rules_go's go_test, tagged manual; `<name>_run`, an sh_test tagged manual that runs
the inner binary (service-test-run.sh); and `<name>`, the service_test that starts the services,
waits for their health checks and runs `<name>_run` with each server's URL in its environment.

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
load("//bazel/sh:defs.bzl", "step_test")

# The URL of a server of //bazel/postgres as CI's job services gave it: superuser postgres with
# password ci, on the port svcinit assigned the service (`$${<label>}`), with no TLS.
_POSTGRES_URL = "postgres://postgres:ci@127.0.0.1:$${@@%s}/postgres?sslmode=disable"

# The services a go_test may name: each one's itest_service, and the variables it gives the test,
# the names the repository's tests already read for that server (docs/testing.md, "The server
# `LEGION_TEST_PG_DSN` names").
_SERVICES = {
    "postgres": struct(
        label = "//bazel/postgres:server",
        env = {
            "BROKER_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server",
            "DISPATCH_TEST_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server",
            "LEGION_TEST_PG_DSN": _POSTGRES_URL % "//bazel/postgres:server",
        },
    ),
    "postgres_pg_stat": struct(
        label = "//bazel/postgres:server_pg_stat",
        env = {
            "DISPATCH_PG_STAT_DATABASE_URL": _POSTGRES_URL % "//bazel/postgres:server_pg_stat",
        },
    ),
}

# The tags that take a test out of the sandbox or let it reach the network. A target with services
# runs in the sandbox under block-network: linux-sandbox gives it a network namespace of its own,
# so no other test takes the port svcinit assigned, and its servers answer on its own loopback.
_SANDBOX_EXITS = ["no-sandbox", "requires-network", "local"]

# How long and how a test runs, which the service_test takes from the inner test: Bazel times and
# shards the service_test, and svcinit passes TEST_SHARD_* on to the test it runs.
_RUN_ATTRS = ["size", "timeout", "shard_count", "flaky"]

def _label(name):
    return "//%s:%s" % (native.package_name(), name)

def _without(tags, dropped):
    """tags, each once, less those of dropped."""
    kept = []
    for tag in tags:
        if tag not in dropped and tag not in kept:
            kept.append(tag)
    return kept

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

def all_files():
    """The package's `all_files`, unless an earlier rule of the package declared it."""
    if not native.existing_rule("all_files"):
        native.filegroup(
            name = "all_files",
            srcs = native.glob(["**"]),
            visibility = ["//visibility:public"],
        )

def go_library(**kwargs):
    all_files()
    _go_library(**kwargs)

def go_binary(**kwargs):
    all_files()
    _go_binary(**kwargs)

def go_test(name, data = [], **kwargs):
    """rules_go's go_test, with the package's all_files and //:bazel_pins in its data.

    Args:
      name: the target's name.
      data: the files its tests read.
      **kwargs: rules_go's go_test attributes, and `services`: the names of the servers (keys of
        _SERVICES) the target starts for its tests, as the module's docstring says; none by
        default.
    """
    all_files()
    _test(name = name, data = data + [":all_files", "//:bazel_pins"], **kwargs)

def _test(name, data, env = {}, services = [], tags = [], args = [], env_inherit = [], visibility = None, **kwargs):
    """go_test, its data already holding the package's all_files and //:bazel_pins."""
    env = {"GOPROXY": "off"} | env
    if not services:
        _go_test(
            name = name,
            data = data,
            env = env,
            tags = tags,
            args = args,
            env_inherit = env_inherit,
            visibility = visibility,
            **kwargs
        )
        return
    given = {}
    for service in services:
        if service not in _SERVICES:
            fail("go_test %s: services names %s, and bazel/go/defs.bzl knows only %s" % (
                _label(name),
                repr(service),
                ", ".join(sorted(_SERVICES)),
            ))
        for key, value in _SERVICES[service].env.items():
            if key in env:
                fail("go_test %s: env gives %s, which its service %s gives the test as the URL of the server it starts" % (
                    _label(name),
                    key,
                    service,
                ))
            given[key] = value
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
    # env_inherit are the service_test's.
    service_test(
        name = name,
        test = ":" + name + "_run",
        services = [_SERVICES[service].label for service in services],
        env = env | given,
        args = args,
        env_inherit = env_inherit,
        tags = _without(tags, _SANDBOX_EXITS + ["block-network"]) + ["block-network"],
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

def go_test_part(name, of, args, data = None, **kwargs):
    """A second go_test of the go_test `of` written before it in this package: the same sources,
    dependencies and embedded library, with its own args (a `-test.run` of the tests it takes).
    A test group of a package: `of` passes the complementary `-test.skip`, so a test added later
    lands in `of`. Gazelle writes `of`, and the part follows each change of it with no edit.

    The part reads what `of` reads: `of`'s data, unless `data` names the part's own (the package's
    all_files and //:bazel_pins are added to it); and `of`'s env, env_inherit, x_defs, gc_goopts,
    size, timeout and tags, unless the part gives its own. Where `of` is a go_test with services,
    these are its `<of>_inner`'s but for its tags, which are the service_test's, and the part
    starts `of`'s services unless it names its own (`services`, as go_test takes them)."""
    base = native.existing_rule(of)
    if not base:
        fail("go_test_part %s: no go_test %s is written before it in this package" % (name, of))
    if base["kind"] == "service_test":
        wrapped = base
        base = native.existing_rule(of + "_inner")
        if not base:
            fail("go_test_part %s: %s is a service_test that go_test did not write (no %s_inner before it)" % (name, of, of))
        if "services" not in kwargs:
            kwargs["services"] = _services_of(wrapped)
        if "tags" not in kwargs:
            # The target's own tags with block-network, which go_test gives a part with services
            # again; the inner's hold manual.
            kwargs["tags"] = _without(wrapped["tags"], ["block-network"])
    for attr in _PART_INHERITS:
        if attr not in kwargs and base.get(attr):
            kwargs[attr] = base[attr]
    common = dict(
        name = name,
        srcs = base["srcs"],
        embed = base.get("embed", []),
        embedsrcs = base.get("embedsrcs", []),
        importpath = base.get("importpath", ""),
        deps = base.get("deps", []),
        args = args,
        **kwargs
    )
    if data == None:
        # `of`'s data already holds the package's all_files and //:bazel_pins.
        _test(data = base["data"], **common)
    else:
        go_test(data = data, **common)

def go_vet_darwin(name, data = [], tags = []):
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
    )
