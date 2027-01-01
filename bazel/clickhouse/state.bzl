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
        ] + ([ctx.file.base] if ctx.file.base else []) + ([ctx.file.fill] if ctx.file.fill else []),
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
        "base": attr.label(allow_single_file = True, doc = "A change_base: the state holds the migrations whose versions the base has, or all but the two newest where the change adds none or the run has no base (telemetrytest.MigrateBase)."),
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

def _two_replicas(_os, _inputs_size):
    return {"cpu": 2, "memory": 3000}

def _clickhouse_replicas(ctx, kind, out):
    args = ctx.actions.args()
    args.add("-replicas", kind)
    args.add("-launcher", ctx.file._launcher)
    args.add("-keeper-launcher", ctx.file._keeper_launcher)
    args.add("-clickhouse", ctx.file._clickhouse)
    args.add("-config", ctx.file._config)
    args.add("-users", ctx.file._users)
    args.add("-keeper-config", ctx.file._keeper_config)
    args.add("-fixture-config", ctx.file._fixture_config)
    args.add("-fixture-replica", ctx.file._fixture_replica)
    args.add("-fixture-users", ctx.file._fixture_users)
    args.add_all(ctx.files.migrations, before_each = "-migration")
    args.add("-out", out.path)
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args],
        inputs = [
            ctx.file._launcher,
            ctx.file._keeper_launcher,
            ctx.file._config,
            ctx.file._users,
            ctx.file._keeper_config,
            ctx.file._fixture_config,
            ctx.file._fixture_replica,
            ctx.file._fixture_users,
        ] + ctx.files.migrations,
        tools = [ctx.file._clickhouse],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _two_replicas,
        mnemonic = "ClickHouseReplicas" + kind.capitalize(),
        progress_message = "Migrating two live replicas and their Keeper for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

def _clickhouse_replicas_state_impl(ctx):
    return _clickhouse_replicas(ctx, "state", ctx.actions.declare_directory(ctx.label.name))

def _clickhouse_replicas_digest_impl(ctx):
    return _clickhouse_replicas(ctx, "digest", ctx.actions.declare_file(ctx.label.name + ".json"))

_REPLICAS_ATTRS = {
    # The schema's migration files. The action applies the migrations the tool embeds, and fails
    # unless each replica's ledger records each of these files' versions with its sha256.
    "migrations": attr.label_list(allow_files = [".up.sql"], allow_empty = False, mandatory = True),
    "_clickhouse": attr.label(default = "//bazel/clickhouse:clickhouse", allow_single_file = True, cfg = "exec"),
    "_config": attr.label(default = "//bazel/clickhouse:config.xml", allow_single_file = True),
    "_fixture_config": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/legion.xml", allow_single_file = True),
    "_fixture_replica": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/replica.xml", allow_single_file = True),
    "_fixture_users": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/users.xml", allow_single_file = True),
    "_keeper_config": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest:clickhouse/keeper.xml", allow_single_file = True),
    "_keeper_launcher": attr.label(default = "//bazel/clickhouse:run-keeper.sh", allow_single_file = True),
    "_launcher": attr.label(default = "//bazel/clickhouse:run-clickhouse.sh", allow_single_file = True),
    "_tool": attr.label(default = "//packages/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storestate", executable = True, cfg = "exec"),
    "_users": attr.label(default = "//bazel/clickhouse:users.xml", allow_single_file = True),
}

# The state two replicas and their Keeper hold once every migration ran on both live replicas:
# keeper/ holds Keeper's snapshot and state file, and clickhouse-1/data/ and clickhouse-2/data/ each
# replica's events database. The services replica_1_migrated and replica_2_migrated start from it.
clickhouse_replicas_state = rule(
    implementation = _clickhouse_replicas_state_impl,
    attrs = _REPLICAS_ATTRS,
)

# The digest of two replicas just migrated live, in a second action of its own, which the two_replicas
# target's equivalence check compares with the pair restored from clickhouse_replicas_state.
clickhouse_replicas_digest = rule(
    implementation = _clickhouse_replicas_digest_impl,
    attrs = _REPLICAS_ATTRS,
)
