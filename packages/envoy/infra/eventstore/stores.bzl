"""The stores eventstore's backup test starts from, migrated in a build action, not in each run of the test."""

def _stores_server(_os, _inputs_size):
    return {"cpu": 2, "memory": 4000}

def _backup_stores_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    args = ctx.actions.args()
    args.add("-clickhouse", ctx.file._clickhouse)
    args.add("-out", out)
    ctx.actions.run(
        executable = ctx.executable._tool,
        arguments = [args],
        tools = [ctx.file._clickhouse],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _stores_server,
        mnemonic = "EventStoreBackupStores",
        progress_message = "Migrating the backup test's source and destination for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

backup_stores = rule(
    implementation = _backup_stores_impl,
    attrs = {
        "_clickhouse": attr.label(default = "//bazel/clickhouse:clickhouse", allow_single_file = True, cfg = "exec"),
        "_tool": attr.label(default = "//packages/envoy/infra/eventstore/eventstoretest/cmd/backupstores", executable = True, cfg = "exec"),
    },
)
