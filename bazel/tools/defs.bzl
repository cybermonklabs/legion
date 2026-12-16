"""Explicit tools for a test: with_tools_test(name, test, tools) and tool_harness_test.

with_tools_test makes the test `name`, an sh_test that runs with-tools.sh: the script resolves the
runfiles of the named tools (tool_attributes), then execs `test`, a wrapped executable, with this
target's args. The Go test macros use it around their inner Go binary or their checked/tagged
runner; deadline_test adds the outer deadline without another test target. Tool packages and the
complete SDK are runfiles. Host runtime bytes are keyed by LEGION_RUNNER_TOOLS and the PostgreSQL
repository's resolved-library manifest.
tool_harness_test is harness_test's default runner (bazel/sh/harness.sh: a copy of the runfiles,
the harness run there) under with-tools.sh, for a harness that runs tools.

Each tool is a declared input: a repository MODULE.bazel fetches and holds to a digest a file of
this repository pins (bazel/ci_tools.bzl), picked for the target platform's CPU by an alias of
bazel/tools/BUILD.bazel (linux_tool). A tool's struct names what with-tools.sh does with it:
- path: labels whose directory goes first on PATH, so the declared tool, and no host program of
  its name, answers its name;
- files: variables set to the absolute path of a label's file (the variable a test reads its tool
  from, LEGION_TEST_OMP for Oh My Pi);
- dirs: variables set to the absolute path of the directory of a label's file (PGBIN, QUINT_HOME);
- data: more runfiles the tool reads.
bun_checkout also holds //:bun_install_inputs and its publisher, //bazel/tools:bun-checkout.sh,
which with-tools.sh runs before the test and `bazel run //bazel/tools:publish_bun_checkout` runs
from a workflow step. The go tool also holds //:go_work, the workspace and module files its go
reads, and @go_module_proxy//:proxy, the modules those files name (bazel/go/module_proxy.bzl),
which with-tools.sh makes go's only module source: GOPROXY=file://<that tree>, GOSUMDB=off (the
tree's bytes are those go.sum pins), GOTOOLCHAIN=local, GOFLAGS=-modcacherw, and GOMODCACHE,
GOCACHE and GOPATH under the test's own $TEST_TMPDIR, so no module, toolchain or build-cache byte
comes from the runner.
"""

load("@rules_itest//:itest.bzl", "service_test")
load("//bazel/go:services.bzl", "SANDBOX_EXITS", "SERVICES", "service_data", "service_env", "without")
load("//bazel/sh:defs.bzl", "deadline_test", "job_url_inherit", "test_tags")

TOOLS = {
    "actionlint": struct(path = ["//bazel/tools:actionlint"]),
    "bazel": struct(path = ["//bazel/tools:bazel"]),
    "bun": struct(path = ["@bun//:bun"]),
    "bun_checkout": struct(
        files = {
            "LEGION_BUN_CHECKOUT_INSTALL": "@bun_checkout//:install",
            "LEGION_BUN_CHECKOUT_TOOL": "//bazel/tools:bun-checkout.sh",
        },
        data = ["//:bun_install_inputs"],
    ),
    "changie": struct(path = ["//bazel/tools:changie"]),
    "crane": struct(path = ["//bazel/tools:crane"]),
    # Docker Compose 2.12.2, the oldest release the deploy scripts support, as a plugin binary a
    # test hands docker itself.
    "docker_compose_2_12_2": struct(files = {"DOCKER_COMPOSE_2_12_2": "//bazel/tools:docker_compose_2_12_2"}),
    "claude": struct(path = ["//bazel/tools:claude"], files = {"LEGION_TEST_CLAUDE": "//bazel/tools:claude"}),
    "codex": struct(path = ["//bazel/tools:codex"], files = {"LEGION_TEST_CODEX": "//bazel/tools:codex"}),
    "go": struct(
        path = ["//bazel/tools:go"],
        files = {"LEGION_GO_PROXY": "@go_module_proxy//:proxy"},
        data = ["//:go_work"],
    ),
    "helm": struct(path = ["//bazel/tools:helm"]),
    "jj": struct(path = ["//bazel/tools:jj"]),
    # lean and lake of the toolchain lean-toolchain names, with its library beside them.
    "lean": struct(path = ["//bazel/tools:lean", "//bazel/tools:lake"], data = ["//bazel/tools:lean_toolchain"]),
    # The three nats-server releases a test starts by version, each in its own variable, since
    # every release answers to one program name.
    "nats_servers": struct(files = {
        "TESTNATS_SERVER_2_10_29": "//bazel/tools:nats_server_2_10_29",
        "TESTNATS_SERVER_2_15_1": "//bazel/tools:nats_server_2_15_1",
        "TESTNATS_SERVER_2_15_3": "//bazel/tools:nats_server_2_15_3",
    }),
    "omp": struct(path = ["//bazel/tools:omp"], files = {"LEGION_TEST_OMP": "//bazel/tools:omp"}),
    "postgresql": struct(path = ["@postgresql//:psql"], dirs = {"PGBIN": "@postgresql//:psql"}),
    # The PostgreSQL 18 tree of //bazel/postgres (checksum-pinned, with pgvector and pg_textsearch
    # merged in): its bin/ first on PATH (postgres, initdb, pg_ctl, psql, pg_isready, pg_config) and
    # in PGBIN, the server directory packages/daemon/docker/legion-testpg takes. Each of it and
    # "postgresql" sets PGBIN, so tool_attributes refuses a target that names both.
    "postgresql_server": struct(
        path = ["//bazel/postgres:bin_postgres"],
        dirs = {"PGBIN": "//bazel/postgres:bin_postgres"},
        data = ["//bazel/postgres:postgres"],
    ),
    "pulumi": struct(path = ["//bazel/tools:pulumi"]),
    # quint on PATH, and QUINT_HOME, where Quint and modelreplay find its pinned evaluator at
    # rust-evaluator-v<version>/quint_evaluator, so Quint downloads nothing.
    "quint": struct(
        path = ["//bazel/tools:quint"],
        dirs = {"QUINT_HOME": "//bazel/tools:quint_home"},
        data = ["//bazel/tools:quint_evaluator"],
    ),
    "shellcheck": struct(path = ["//bazel/tools:shellcheck"]),
    "squawk": struct(path = ["//bazel/tools:squawk"]),
}

_LINUX_AMD64 = "@rules_go//go/platform:linux_amd64"
_LINUX_ARM64 = "@rules_go//go/platform:linux_arm64"

def linux_tool(name, repository, target, arm64 = True, row = True):
    """`name`, the target `target` of the repository `repository`_linux_amd64 or _linux_arm64, for
    the target platform's CPU. A host other than Linux resolves it only for analysis: a test that
    runs it is not built there. Without an arm64 build (arm64 = False) it is compatible with
    x86_64 alone, so a test that holds it is skipped on an arm64 platform rather than run on a
    binary the machine cannot execute; such a test also carries the x86_64 tag, which is what sends
    it to an x86_64 leg of CI (.github/scripts/ci-targets). With row, `name`_row is that
    repository's ci_tools_row.txt, the line naming the release it holds (bazel/ci_tools.bzl)."""
    for suffix, wanted in [("", target)] + ([("_row", "ci_tools_row.txt")] if row else []):
        amd64 = "@%s_linux_amd64//:%s" % (repository, wanted)
        if not arm64:
            native.filegroup(
                name = name + suffix,
                srcs = [amd64],
                target_compatible_with = ["@platforms//cpu:x86_64"],
                visibility = ["//visibility:public"],
            )
            continue
        native.alias(
            name = name + suffix,
            actual = select({
                _LINUX_AMD64: amd64,
                _LINUX_ARM64: "@%s_linux_arm64//:%s" % (repository, wanted),
                "//conditions:default": amd64,
            }),
            visibility = ["//visibility:public"],
        )

def tool_attributes(tools):
    """Returns the data and env with which with-tools.sh runs the named tools. Two named tools
    that set one variable (PGBIN, which postgresql and postgresql_server both set) are refused:
    the later would silently win, and both bin/ directories would be on PATH."""
    data = []
    path = []
    files = {}
    dirs = {}
    owners = {}
    for name in tools:
        tool = TOOLS.get(name)
        if tool == None:
            fail("no tool %s: choose from %s" % (name, ", ".join(sorted(TOOLS.keys()))))
        for variable in sorted(getattr(tool, "files", {}).keys()) + sorted(getattr(tool, "dirs", {}).keys()):
            if variable in owners and owners[variable] != name:
                fail("tools %s and %s both set %s: name one of them" % (owners[variable], name, variable))
            owners[variable] = name
        path.extend(getattr(tool, "path", []))
        files.update(getattr(tool, "files", {}))
        dirs.update(getattr(tool, "dirs", {}))
        data.extend(getattr(tool, "data", []))
    env = {}
    if path:
        env["LEGION_TOOL_PATH"] = " ".join(["$(rlocationpath %s)" % label for label in path])
    for variable, label in files.items():
        env[variable] = "$(rlocationpath %s)" % label
    if files:
        env["LEGION_TOOL_FILES"] = " ".join(sorted(files.keys()))
    for variable, label in dirs.items():
        env[variable] = "$(rlocationpath %s)" % label
    if dirs:
        env["LEGION_TOOL_DIRS"] = " ".join(sorted(dirs.keys()))
    data.extend(path + files.values() + dirs.values())
    return struct(data = {native.package_relative_label(label): label for label in data}.values(), env = env)

def merge_data(data, extra):
    """Returns data plus labels from extra not already present, keyed by canonical label."""
    seen = {native.package_relative_label(label): True for label in data}
    merged = list(data)
    for label in extra:
        key = native.package_relative_label(label)
        if key not in seen:
            seen[key] = True
            merged.append(label)
    return merged

def with_tools_test(name, test, tools, env = {}, tags = [], cacheable = False, deadline = None, data = [], services = [], **kwargs):
    """The public test name: with-tools.sh resolves the tools' runfiles and execs test, the label
    of the wrapped executable, with this target's args. test can be an inner test or the script
    that runs it and checks its output. The wrapped test's own env and args are not read; this
    public test carries them and its data. data also holds labels named by this target's args or
    env through $(rlocationpath), which Bazel expands only for labels in its own data. With a
    deadline, deadline_test puts the complete run, tool setup and checks included, under
    deadline.sh without creating another selectable test. With services, the public test is the
    rules_itest service_test that starts those servers (bazel/go/services.bzl), health-checks
    them, assigns and holds each one's port and gives the test their URLs, around an inner test
    that no selection runs on its own (manual, ci-service-inner), as bazel/sh/defs.bzl's
    harness_test does."""
    if not tools:
        fail("with_tools_test %s: no tools; make the test %s the target" % (name, test))
    declared = tool_attributes(tools)
    test_env = dict(env)
    test_env.update(declared.env)
    test_env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % test
    data = merge_data(merge_data([test], data), declared.data)
    if not services:
        deadline_test(
            name = name,
            src = "//bazel/tools:with-tools.sh",
            deadline = deadline,
            data = data,
            env = test_env,
            tags = tags,
            cacheable = cacheable,
            **kwargs
        )
        return
    if deadline != None:
        fail("with_tools_test %s: a deadline around a service owner is service_deadline_test's" % name)
    label = "//%s:%s" % (native.package_name(), name)
    given = service_env(label, services, test_env)
    data = service_data(services, data)
    env_inherit = kwargs.pop("env_inherit", [])

    # The owner carries the run: svcinit passes it the arguments, the environment and the servers'
    # URLs, and runs the inner test with them, as bazel/sh/defs.bzl's harness_test does. rules_itest
    # refuses an environment variable set on both the owner and its inner test.
    args = kwargs.pop("args", [])
    deadline_test(
        name = name + "_inner",
        src = "//bazel/tools:with-tools.sh",
        data = data,
        tags = ["manual", "ci-service-inner"],
        **kwargs
    )

    # The owner runs in the sandbox under block-network, without the sandbox exits, as
    # bazel/sh/defs.bzl's harness_test owner does (bazel/go/services.bzl says why): its servers
    # answer on its own loopback, and it reaches nothing else.
    service_test(
        name = name,
        test = ":" + name + "_inner",
        services = [SERVICES[service].label for service in services],
        args = args,
        data = data,
        env = test_env | given,
        env_inherit = env_inherit,
        tags = without(test_tags(tags, cacheable = cacheable), SANDBOX_EXITS + ["block-network"]) + ["block-network"],
        **{attr: kwargs[attr] for attr in ["size", "timeout", "shard_count", "flaky", "visibility", "target_compatible_with"] if attr in kwargs}
    )

def tool_harness_test(name, src, tools, data = [], args = [], tags = [], cacheable = False, **kwargs):
    """A shell harness that runs tools: harness_test's default runner, //bazel/sh:harness.sh (the
    runfiles' main tree copied into real files, the harness run there by its own path), under
    with-tools.sh, which puts the tools first on PATH and sets their variables before the copy.
    src is a file of this package; data, every file it reads; args, its arguments. A tool's own
    repository is not copied: harness.sh copies the main tree alone."""
    package = native.package_name()
    with_tools_test(
        name = name,
        test = "//bazel/sh:harness.sh",
        tools = tools,
        args = [package + "/" + src if package else src] + args,
        data = [src] + data + ["//:bazel_pins"],
        env_inherit = job_url_inherit(kwargs.pop("env_inherit", None), test_tags(tags, cacheable = cacheable)),
        tags = tags,
        cacheable = cacheable,
        **kwargs
    )

def _go_sdk_tool_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    files = depset([sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])
    return [DefaultInfo(files = depset([sdk.go]), runfiles = ctx.runfiles(transitive_files = files))]

go_sdk_tool = rule(
    implementation = _go_sdk_tool_impl,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The go command and complete SDK selected by go.work, as test runfiles.",
)
