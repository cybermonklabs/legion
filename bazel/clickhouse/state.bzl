def _one_gib_server(_os, _inputs_size):
    return {"cpu": 1, "memory": 1500}

def _two_gib_server(_os, _inputs_size):
    return {"cpu": 1, "memory": 2500}

_SERVER_RESOURCES = {
    "858993459": _one_gib_server,
    "1717986918": _two_gib_server,
}

def _clickhouse_state_impl(ctx):
    if ctx.attr.before and not ctx.attr.before.isdigit():
        fail("%s: before is a migration version, all digits, not %r" % (ctx.label, ctx.attr.before))
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add("-launcher", ctx.file._launcher)
    args.add("-clickhouse", ctx.file._clickhouse)
    args.add("-config", ctx.file._config)
    args.add("-users", ctx.file._users)
    args.add("-fixture-config", ctx.file._fixture_config)
    args.add("-fixture-users", ctx.file._fixture_users)
    if ctx.attr.before:
        args.add("-before", ctx.attr.before)
    if ctx.file.fill:
        args.add("-fill", ctx.file.fill)
    args.add("-memory", ctx.attr.memory)
    args.add("-out", out.path)
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args],
        inputs = [
            ctx.file._launcher,
            ctx.file._config,
            ctx.file._users,
            ctx.file._fixture_config,
            ctx.file._fixture_users,
        ] + ([ctx.file.fill] if ctx.file.fill else []),
        tools = [ctx.file._clickhouse],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _SERVER_RESOURCES[ctx.attr.memory],
        mnemonic = "ClickHouseState",
        progress_message = "Backing up the migrated event store for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

clickhouse_state = rule(
    implementation = _clickhouse_state_impl,
    attrs = {
        "before": attr.string(),
        "fill": attr.label(allow_single_file = True),
        "memory": attr.string(mandatory = True, values = sorted(_SERVER_RESOURCES)),
        "_clickhouse": attr.label(default = "//bazel/clickhouse:clickhouse", allow_single_file = True, cfg = "exec"),
        "_config": attr.label(default = "//bazel/clickhouse:config.xml", allow_single_file = True),
        "_fixture_config": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/legion.xml", allow_single_file = True),
        "_fixture_users": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/users.xml", allow_single_file = True),
        "_launcher": attr.label(default = "//bazel/clickhouse:run-clickhouse.sh", allow_single_file = True),
        "_tool": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate", executable = True, cfg = "exec"),
        "_users": attr.label(default = "//bazel/clickhouse:users.xml", allow_single_file = True),
    },
)

def _clickhouse_volume_state_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add("-launcher", ctx.file._launcher)
    args.add("-clickhouse", ctx.file._clickhouse)
    args.add("-config", ctx.file._config)
    args.add("-users", ctx.file._users)
    args.add("-fixture-config", ctx.file._fixture_config)
    args.add("-fixture-users", ctx.file._fixture_users)
    args.add("-base", ctx.file.base.path)
    args.add("-state-tool", ctx.executable._state_tool)
    args.add("-nats-server", ctx.file._nats_server)
    args.add("-reader", ctx.file._reader)
    args.add("-memory", ctx.attr.memory)
    args.add("-out", out.path)
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args],
        inputs = [
            ctx.file.base,
            ctx.file._launcher,
            ctx.file._config,
            ctx.file._users,
            ctx.file._fixture_config,
            ctx.file._fixture_users,
        ],
        tools = [
            ctx.file._clickhouse,
            ctx.attr._state_tool[DefaultInfo].files_to_run,
            ctx.file._nats_server,
            ctx.file._reader,
        ],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _SERVER_RESOURCES[ctx.attr.memory],
        mnemonic = "ClickHouseVolumeState",
        progress_message = "Filling the timeline volume store for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

# The filled store of the timeline volume case: cmd/timelinevolumestate restores base, runs the
# case's real fill through the reader, and backs the store up with the receipt of the fill. Its
# inputs are the fill's alone: the tool (the fixture and fill code, telemetrytest and the
# telemetry package it links, with the embedded migrations and reader config), base, the restore
# tool, ClickHouse and its config, nats-server and the reader.
clickhouse_volume_state = rule(
    implementation = _clickhouse_volume_state_impl,
    attrs = {
        "base": attr.label(mandatory = True, allow_single_file = True),
        "memory": attr.string(mandatory = True, values = sorted(_SERVER_RESOURCES)),
        "_clickhouse": attr.label(default = "//bazel/clickhouse:clickhouse", allow_single_file = True, cfg = "exec"),
        "_config": attr.label(default = "//bazel/clickhouse:config.xml", allow_single_file = True),
        "_fixture_config": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/legion.xml", allow_single_file = True),
        "_fixture_users": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/users.xml", allow_single_file = True),
        "_launcher": attr.label(default = "//bazel/clickhouse:run-clickhouse.sh", allow_single_file = True),
        "_nats_server": attr.label(default = "//bazel/tools:nats_server_2_15_4", allow_single_file = True, cfg = "exec"),
        "_reader": attr.label(default = "//bazel/redpanda:connect", allow_single_file = True, cfg = "exec"),
        "_state_tool": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate", executable = True, cfg = "exec"),
        "_tool": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/timelinevolumestate", executable = True, cfg = "exec"),
        "_users": attr.label(default = "//bazel/clickhouse:users.xml", allow_single_file = True),
    },
)
