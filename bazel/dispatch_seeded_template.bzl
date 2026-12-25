"""dispatch_seeded_template: a dump of Dispatch's store database, migrated and seeded once by the
store's test binary in a Bazel action, which the store's added-migrations tests restore."""

def _dispatch_seeded_template_impl(ctx):
    dump = ctx.actions.declare_file(ctx.label.name + ".dump")
    keys = ctx.actions.declare_file(ctx.label.name + ".keys")
    args = ctx.actions.args()
    if ctx.attr.role_policy_fixture:
        if ctx.attr.base:
            fail("%s: role_policy_fixture and base name different migration sets" % ctx.label)
        args.add("--fixture=role-policy")
    args.add(ctx.file._start)
    args.add(ctx.file._postgres)
    args.add(ctx.file._locale_ctype)
    args.add(ctx.executable.writer)
    args.add(dump)
    args.add(keys)
    base = []
    if ctx.attr.base:
        info = ctx.attr.base[DefaultInfo]
        states = [file for file in info.files.to_list() if file.basename == "state"]
        if len(states) != 1:
            fail("%s: base names %s, whose files hold %d files named state, not one" % (ctx.label, ctx.attr.base.label, len(states)))
        if not ctx.attr.migrations:
            fail("%s: base names a change base, so migrations names the directory of its set below the base's files/" % ctx.label)
        prefix = "%s/files/%s/" % (states[0].dirname, ctx.attr.migrations)
        base = states + [file for file in info.default_runfiles.files.to_list() if file.path.startswith(prefix)]
        args.add(states[0])
    ctx.actions.run(
        executable = ctx.file._script,
        arguments = [args],
        inputs = depset(
            [ctx.file._start, ctx.file._postgres, ctx.file._locale_ctype, ctx.executable.writer] + base,
            transitive = [ctx.attr._tree[DefaultInfo].files, ctx.attr._locale[DefaultInfo].files],
        ),
        outputs = [dump, keys],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _dispatch_seeded_template_resources,
        mnemonic = "DispatchSeededTemplate",
        progress_message = "Seeding the template %{label} on a PostgreSQL server of its own",
    )
    return [DefaultInfo(files = depset([dump]), runfiles = ctx.runfiles(files = [dump, keys]))]

def _dispatch_seeded_template_resources(_os, _inputs_size):
    return {"cpu": 3, "memory": 1024}

dispatch_seeded_template = rule(
    implementation = _dispatch_seeded_template_impl,
    doc = """A dump of Dispatch's store database, migrated and seeded by one action for each set of
    its inputs (dispatch_seeded_template.sh), so that a test restores it in place of migrating and
    seeding it.

    The action starts a PostgreSQL 18 server of its own as bazel/postgres/pg_start.sh starts the
    tests' servers, listening only on a Unix socket, and runs writer, the store's test binary, as the
    writer of the database: its TestMain migrates the database through the set and seeds it, and
    writes the set's digest, the made keys by schema, table and constraint name, and the role names
    that policies and grants depend on to <name>.keys, since a restore keeps names and not oids.
    pg_dump writes the database to <name>.dump. The target's file is the dump, and its runfiles hold
    the keys beside it. No role credentials or privileged role attributes are copied: a restore
    creates missing dependencies as NOLOGIN roles, preserves required membership options among new
    dependencies, and leaves existing roles unchanged. Incompatible existing memberships, dependency
    memberships involving the migrating login or predefined roles, and unsupported role defaults
    fail explicitly. Database-specific defaults for the database and its login are restored and
    copied with the template. The set is the
    writer's embedded one, or, where base names @dispatch_migrations_base//:base, the change base's,
    which the writer reads from the base's state and the files below migrations, the action's only
    inputs of the base; with a base whose state is not base, both files are empty.
    role_policy_fixture selects the writer's small role, policy and grant migration set instead.""",
    attrs = {
        "base": attr.label(allow_files = True, doc = "The change base's repository target, whose set the database is migrated through in place of the writer's embedded set."),
        "migrations": attr.string(doc = "The directory of the set below the base's files/."),
        "role_policy_fixture": attr.bool(doc = "Migrate and seed the writer's role/policy fixture set instead of the embedded set."),
        "writer": attr.label(mandatory = True, executable = True, cfg = "target", doc = "The store's test binary, in the configuration of the tests, which build it already. It is an input of the action and not a tool, so its runfiles, the data of its test, stay out of the action's key."),
        "_locale": attr.label(default = "//bazel/postgres:locale", cfg = "exec"),
        "_locale_ctype": attr.label(default = "//bazel/postgres:locale_ctype", allow_single_file = True, cfg = "exec"),
        "_postgres": attr.label(default = "//bazel/postgres:bin_postgres", allow_single_file = True, cfg = "exec"),
        "_script": attr.label(default = "//bazel:dispatch_seeded_template.sh", allow_single_file = True, cfg = "exec"),
        "_start": attr.label(default = "//bazel/postgres:pg_start.sh", allow_single_file = True, cfg = "exec"),
        "_tree": attr.label(default = "//bazel/postgres:postgres", cfg = "exec"),
    },
)
