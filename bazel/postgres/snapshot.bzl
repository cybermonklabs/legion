"""postgres_snapshot, the archive of a stopped PostgreSQL cluster that holds a migrated template."""

_TAR = "@tar.bzl//tar/toolchain:type"

def _postgres_snapshot_impl(ctx):
    tar = ctx.toolchains[_TAR]
    output = ctx.actions.declare_file(ctx.label.name + ".tar.zst")
    files = [
        ctx.file._launcher,
        ctx.file._postgres,
        ctx.file._locale_ctype,
        ctx.file._clock,
    ]
    arguments = [file.path for file in files] + [
        ctx.executable.builder.path,
        tar.tarinfo.binary.path,
        output.path,
    ] + [ctx.expand_location(arg, targets = ctx.attr.builder_inputs) for arg in ctx.attr.builder_args]
    scripts = [ctx.file._script]
    command = 'bash "$@"'
    checker = ctx.file.check_fill
    if ctx.attr.check and checker:
        fail("check and check_fill are separate snapshot checks")
    if ctx.attr.check:
        if ctx.attr.builder_args:
            fail("check = True takes no builder_args: pg_snapshot_check.sh runs the builder without any")

        # The check's script reads the archive pg_snapshot.sh wrote, so the action fails before Bazel
        # keeps an archive the check refused.
        scripts.append(ctx.file._check_script)
        command = 'bash "$1" "${@:3}" && bash "$2" "${@:3}"'
    inputs = depset(
        [ctx.file._locales, ctx.file._host_libc] + files + ctx.files.builder_inputs,
        transitive = [ctx.attr._distribution.files, ctx.attr._locale.files, tar.default.files],
    )
    tools = [ctx.attr.builder[DefaultInfo].files_to_run]
    env = tar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"} | (
        {"PG_SNAPSHOT_STEPPED_CLOCK": "1"} if ctx.attr.stepped_clock else {}
    )
    requirements = {"block-network": "1"} | ({"no-remote-exec": "1"} if ctx.attr.client else {})
    outputs = [output]
    producer_env = env
    if checker:
        reference = ctx.actions.declare_file(ctx.label.name + ".reference.tar.zst")
        source = ctx.actions.declare_file(ctx.label.name + ".source")
        digest = ctx.actions.declare_file(ctx.label.name + ".sha256")
        execution = ctx.actions.declare_file(ctx.label.name + ".execution")
        outputs += [reference, source, digest, execution]
        producer_env = env | {
            "PG_SNAPSHOT_CHECK_FILL": "1",
            "PG_SNAPSHOT_REFERENCE": reference.path,
            "PG_SNAPSHOT_FILL_SOURCE": source.path,
            "PG_SNAPSHOT_ARCHIVE_DIGEST": digest.path,
            "PG_SNAPSHOT_FILL_EXECUTION": execution.path,
        }
    ctx.actions.run_shell(
        command = command,
        arguments = [script.path for script in scripts] + arguments,
        # Nothing reads _host_libc. It keeps machines with different GNU libc versions apart in a
        # shared cache. It names the machine that runs Bazel, so for a remote executor the image in
        # the platform's properties does that (bazel/remote/README.md).
        inputs = depset(scripts, transitive = [inputs]),
        tools = tools,
        outputs = outputs,
        env = producer_env,
        execution_requirements = requirements,
        mnemonic = "PostgresSnapshot",
        progress_message = "Building the migrated PostgreSQL snapshot %{label}",
    )
    if checker:
        verified = ctx.actions.declare_directory(ctx.label.name + ".verified")
        ctx.actions.run_shell(
            command = 'bash "$@"',
            arguments = [checker.path] + arguments + [f.path for f in [reference, source, digest, execution, verified]],
            inputs = depset([checker] + outputs, transitive = [inputs]),
            tools = tools,
            outputs = [verified],
            env = env,
            execution_requirements = requirements | {"no-cache": "1"},
            mnemonic = "PostgresSnapshotEquivalence",
            progress_message = "Checking the filled PostgreSQL snapshot against a fresh fill %{label}",
        )
        return [DefaultInfo(files = depset([verified]))]
    return [DefaultInfo(files = depset([output]))]

postgres_snapshot = rule(
    implementation = _postgres_snapshot_impl,
    attrs = {
        "builder": attr.label(cfg = "target", executable = True, mandatory = True),
        "builder_args": attr.string_list(),
        "builder_inputs": attr.label_list(allow_files = True),
        "check": attr.bool(
            default = False,
            doc = "Whether the action also runs pg_snapshot_check.sh: the builder answers `compare`, " +
                  "and the archive, restored on a test service's settings, must equal a second build " +
                  "made as pg_snapshot.sh makes the first.",
        ),
        "check_fill": attr.label(
            allow_single_file = True,
            doc = "The uncached equivalence program for a filled archive. It compares the " +
                  "restored bytes with a fresh fill from the same migrated base before exposing the archive.",
        ),
        "client": attr.bool(doc = "Build on the same client that restores the snapshot."),
        "stepped_clock": attr.bool(
            default = False,
            doc = "Whether the builder may move the servers' fixed clock: each server of the action, " +
                  "and the builder, get FIXED_CLOCK_STEP, a file of 8 bytes that holds the " +
                  "microseconds the clock reads past FIXED_CLOCK (fixed_clock.c). The clock moves " +
                  "only when the builder writes the file, so each build dates its rows alike.",
        ),
        "_check_script": attr.label(default = ":pg_snapshot_check.sh", allow_single_file = True),
        "_clock": attr.label(default = ":libfixed_clock.so", allow_single_file = True),
        "_distribution": attr.label(default = ":postgres"),
        "_host_libc": attr.label(default = "@postgres_snapshot_host//:libc-version.txt", allow_single_file = True),
        "_launcher": attr.label(default = ":pg_server.sh", allow_single_file = True),
        "_locale": attr.label(default = ":locale"),
        "_locale_ctype": attr.label(default = ":locale_ctype", allow_single_file = True),
        "_locales": attr.label(default = ":bin/locale", allow_single_file = True),
        "_postgres": attr.label(default = ":bin_postgres", allow_single_file = True),
        "_script": attr.label(default = ":pg_snapshot.sh", allow_single_file = True),
    },
    toolchains = [_TAR],
)
