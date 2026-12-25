def _resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 1500}

def _clickhouse_state_impl(ctx):
    before = ctx.attr.before
    if ctx.file.before_migration:
        if before:
            fail("%s: choose before or before_migration, not both" % ctx.label)
        before = ctx.file.before_migration.basename.split("_", 1)[0]
        if not before:
            fail("%s: migration filename must start with a version" % ctx.label)
    if before and not before.isdigit():
        fail("%s: before is a migration version, all digits, not %r" % (ctx.label, before))
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add("-launcher", ctx.file._launcher)
    args.add("-clickhouse", ctx.file._clickhouse)
    args.add("-config", ctx.file._config)
    args.add("-users", ctx.file._users)
    args.add("-fixture-config", ctx.file._fixture_config)
    args.add("-fixture-users", ctx.file._fixture_users)
    if before:
        args.add("-before", before)
    if ctx.file.fill:
        args.add("-fill", ctx.file.fill)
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
        resource_set = _resources,
        mnemonic = "ClickHouseState",
        progress_message = "Migrating the event store for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

clickhouse_state = rule(
    implementation = _clickhouse_state_impl,
    attrs = {
        "before": attr.string(),
        "before_migration": attr.label(allow_single_file = [".up.sql"]),
        "fill": attr.label(allow_single_file = True),
        "_clickhouse": attr.label(default = "//bazel/clickhouse:clickhouse", allow_single_file = True, cfg = "exec"),
        "_config": attr.label(default = "//bazel/clickhouse:config.xml", allow_single_file = True),
        "_fixture_config": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/legion.xml", allow_single_file = True),
        "_fixture_users": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/users.xml", allow_single_file = True),
        "_launcher": attr.label(default = "//bazel/clickhouse:run-clickhouse.sh", allow_single_file = True),
        "_tool": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate", executable = True, cfg = "exec"),
        "_users": attr.label(default = "//bazel/clickhouse:users.xml", allow_single_file = True),
    },
)
