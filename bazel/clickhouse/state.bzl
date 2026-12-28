def _resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 1500}

def _clickhouse_state_impl(ctx):
    if ctx.attr.before and not ctx.attr.before.isdigit():
        fail("%s: before is a migration version, all digits, not %r" % (ctx.label, ctx.attr.before))
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add("-launcher", ctx.file.launcher)
    args.add("-clickhouse", ctx.file.clickhouse)
    args.add("-config", ctx.file.config)
    args.add("-users", ctx.file.users)
    args.add("-fixture-config", ctx.file.fixture_config)
    args.add("-fixture-users", ctx.file.fixture_users)
    if ctx.attr.before:
        args.add("-before", ctx.attr.before)
    if ctx.file.fill:
        args.add("-fill", ctx.file.fill)
    args.add("-out", out.path)
    ctx.actions.run(
        executable = ctx.executable.tool,
        arguments = [args],
        inputs = [
            ctx.file.launcher,
            ctx.file.config,
            ctx.file.users,
            ctx.file.fixture_config,
            ctx.file.fixture_users,
        ] + ([ctx.file.fill] if ctx.file.fill else []),
        tools = [ctx.file.clickhouse],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _resources,
        mnemonic = "ClickHouseState",
        progress_message = "Backing up the migrated event store for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

_clickhouse_state = rule(
    implementation = _clickhouse_state_impl,
    attrs = {
        "before": attr.string(),
        "clickhouse": attr.label(mandatory = True, allow_single_file = True),
        "config": attr.label(mandatory = True, allow_single_file = True),
        "fill": attr.label(allow_single_file = True),
        "fixture_config": attr.label(mandatory = True, allow_single_file = True),
        "fixture_users": attr.label(mandatory = True, allow_single_file = True),
        "launcher": attr.label(mandatory = True, allow_single_file = True),
        "tool": attr.label(mandatory = True, executable = True, cfg = "target"),
        "users": attr.label(mandatory = True, allow_single_file = True),
    },
)

def clickhouse_state(name, **kwargs):
    """A backup of the event store, migrated by storestate on a server that it starts for the build.

    Each program and file that the action takes is an attribute that this macro sets, and none is built
    in the exec configuration. A query of the build graph leaves out an attribute's default
    (--noimplicit_deps) and an exec tool (--notool_deps), and tools/testkeys keys a test by what that
    query shows. The programs run on the machine that builds the backup, so that machine has to be of
    the target's platform, as it is for each test that restores one.

    Args:
      name: the target's name, and the name of the directory that it makes.
      **kwargs: before, the version of the first migration to leave out; fill, the statements that add
        rows; and the common attributes.
    """
    _clickhouse_state(
        name = name,
        clickhouse = "//bazel/clickhouse:clickhouse",
        config = "//bazel/clickhouse:config.xml",
        fixture_config = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/legion.xml",
        fixture_users = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/users.xml",
        launcher = "//bazel/clickhouse:run-clickhouse.sh",
        tool = "//packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate",
        users = "//bazel/clickhouse:users.xml",
        **kwargs
    )
