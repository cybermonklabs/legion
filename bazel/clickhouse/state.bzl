def _one_gib_server(_os, _inputs_size):
    return {"cpu": 1, "memory": 1500}

def _two_gib_server(_os, _inputs_size):
    return {"cpu": 1, "memory": 2500}

_SERVER_RESOURCES = {
    "858993459": _one_gib_server,
    "1717986918": _two_gib_server,
}

_SCHEMA = "packages/envoy/internal/dispatch/telemetry/schema"

def _basename(file):
    return file.basename

def _clickhouse_state_impl(ctx):
    if ctx.attr.before and not ctx.attr.before.isdigit():
        fail("%s: before is a migration version, all digits, not %r" % (ctx.label, ctx.attr.before))
    if ctx.attr.before and ctx.attr.base:
        fail("%s: give before or base, not both" % ctx.label)
    base = [
        file
        for file in ctx.attr.base[DefaultInfo].default_runfiles.files.to_list()
        if file.dirname.endswith("/files/" + _SCHEMA)
    ] if ctx.attr.base else []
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
    if ctx.attr.base:
        args.add("-base-state", ctx.file.base)
        args.add_all(base, before_each = "-base-name", map_each = _basename)
    old_rows = []
    for target, version in ctx.attr.old_rows.items():
        if not version.isdigit():
            fail("%s: old_rows gives %s the version %r, which is not all digits" % (ctx.label, target.label, version))
        file = target.files.to_list()[0]
        old_rows.append(file)
        args.add("-old-rows", "%s=%s" % (version, file.path))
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
        ] + old_rows + ([ctx.file.base] if ctx.file.base else []) + ([ctx.file.fill] if ctx.file.fill else []),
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
        "base": attr.label(allow_single_file = True, doc = "A change_base: the state holds the migrations whose versions the base has, or all but the newest where the change adds none or the run has no base."),
        "before": attr.string(),
        "fill": attr.label(allow_single_file = True),
        "old_rows": attr.label_keyed_string_dict(allow_files = True, doc = "Files of statements, each with a migration's version: the file's rows are stored before that migration runs, so it and the later ones meet them."),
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
