"""The builds of this tree's envoy-dispatch with something changed that its tests run beside the
unchanged server, each made in the build graph, so a test compiles nothing.

Each changed server is a go_binary of BUILD.bazel linked again with one package changed
(link_variant, //bazel/go:variant.bzl), and each rule lays its builds out in one directory, beside
the files that say what was changed.

dispatch_next_release_build: release N+1, which the two-build tests' next-release rows boot
(nextRelease, twobuild_migrations_test.go): for each set of migrations a row edits, the server with
those files edited and each baseline that covers one of them left out. The directory holds, for
each set, <set>/envoy-dispatch, each edited file as <set>/<file>, and <set>.left-out, the list of
those baselines. dispatch_next_release_edits writes the edits and that list, with
//packages/envoy/cmd/dispatch/nextrelease.

dispatch_planted_migration_builds: the server with one migration planted beside the store's, for each
migration a two-build lane row plants (candidateWithLaneMigration, twobuild_step_test.go), as
<file>/envoy-dispatch beside the planted <file>/<file>.

dispatch_message_facts_builds: the server with recordNewMessageFacts false and with it true, for the
rows that run both beside each other (messageFactsBuild, twobuild_message_facts_test.go), as
<value>/envoy-dispatch beside the changed <value>/page_update_size.go.

dispatch_checkout_builds: the servers that dispatch_checkout_builds_test and the merge bot runtime
targets (dispatch_merge_bot_runtime_test and the dispatch_merge_bot_runtime_<part>_test targets that
run some of its subtests, dispatch_merge_bot_one_job_test,
dispatch_merge_bot_one_job_build_test, dispatch_merge_bot_results_test,
dispatch_merge_bot_results_group_ci_test, the three dispatch_merge_bot_results_<subtest>_test
targets of TestMergeBotResultsReadsRuntime, the four dispatch_merge_bot_group_ci_<subtest>_test
targets of TestMergeGroupCIAndDispatchResultsAreIndependent and dispatch_merge_bot_recovery_test) run:
envoy-dispatch-observations, a stamped server as it is, with
COMMIT, the commit it is stamped with; envoy-dispatch-newer, with a block schema manifest a version ahead,
newer-blocks.json (older_build_test.go); and envoy-dispatch-runtime-inactive, the stamped server with a log
line after each step of the merge bot (the merge bot runtime proof's inactive cases)."""

load("@rules_go//go:def.bzl", "GoArchive", "GoInfo")
load("//bazel/go:variant.bzl", "WITHOUT_GO_SETTINGS", "go_variant_rule", "link_variant", "program_attr", "variant_path")

_SERVER = "envoy-dispatch"

_MIGRATIONS = """
set -euo pipefail
out=$1 edits=$2 left_out=$3 planted=$4 sql=$5
shift 5
mkdir -p "$out"
cp --no-preserve=mode -- "$@" "$out/"
if [ -n "$edits" ]; then
  for edited in "$edits"/*; do
    name=${edited##*/}
    [ -f "$out/$name" ] || { echo "dispatch_next_release_build: this tree has no migration $name" >&2; exit 1; }
    cp -- "$edited" "$out/$name"
  done
  while IFS= read -r name; do
    [ -f "$out/$name" ] || { echo "dispatch_next_release_build: this tree has no baseline $name" >&2; exit 1; }
    rm -- "$out/$name"
  done <"$left_out"
fi
if [ -n "$planted" ]; then
  [ ! -e "$out/$planted" ] || { echo "dispatch_planted_migration_builds: this tree already has a migration $planted" >&2; exit 1; }
  printf '%s\\n' "$sql" >"$out/$planted"
fi
"""

def _migrations(ctx, name, edits = None, set = "", planted = "", sql = ""):
    """The store's migrations directory with a set's edits, or with a migration planted."""
    directory = ctx.attr.store.label.package + "/migrations/"
    files = [file for file in ctx.attr.store[GoInfo].embedsrcs if file.short_path.startswith(directory)]
    nested = [file.short_path for file in files if "/" in file.short_path.removeprefix(directory)]
    if nested:
        fail("%s: a variant's migrations are the files of one directory, and %s has %s below it" % (ctx.label, directory, ", ".join(nested)))
    out = ctx.actions.declare_directory(variant_path(ctx, name, "migrations"))
    args = ctx.actions.args()
    args.add_all([out], expand_directories = False)
    args.add("%s/%s" % (edits.path, set) if edits else "")
    args.add("%s/%s.left-out" % (edits.path, set) if edits else "")
    args.add_all([planted, sql])
    args.add_all(files)
    ctx.actions.run_shell(
        command = _MIGRATIONS,
        arguments = [args],
        inputs = files + ([edits] if edits else []),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchVariantMigrations",
        progress_message = "Writing the migrations of a server variant of %{label}",
    )
    return out

_LAY_OUT = """
set -euo pipefail
out=$1
shift
while [ "$#" -gt 0 ]; do
  case $1 in */*) mkdir -p "$out/${1%/*}" ;; esac
  cp -L -- "$2" "$out/$1"
  shift 2
done
"""

def _lay_out(ctx, files):
    """The rule's directory: each file, or file of a directory, at the path files gives it."""
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add_all([out], expand_directories = False)
    inputs = {}
    for path, source in files.items():
        file, inner = source if type(source) == "tuple" else (source, "")
        inputs[file] = True
        args.add_all([path, file.path + inner])
    ctx.actions.run_shell(
        command = _LAY_OUT,
        arguments = [args],
        inputs = inputs.keys(),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchVariantBuilds",
        progress_message = "Laying out the server variants of %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

_NextReleaseEditsInfo = provider(
    doc = "The migration edits of releases N+1.",
    fields = {"edits": "The directory of the edited files and lists.", "sets": "The sets of migrations, each a release N+1."},
)

def _dispatch_next_release_edits_impl(ctx):
    if not ctx.attr.sets:
        fail("%s: name at least one set of migrations to edit" % ctx.label)
    stores = {file.dirname: True for file in ctx.files.migrations}
    if len(stores) != 1 or not ctx.files.migrations[0].dirname.endswith("/migrations"):
        fail("%s: migrations must be the files of one migrations directory, not of %s" % (ctx.label, sorted(stores.keys())))
    edits = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._generator,
        arguments = ["--store", ctx.files.migrations[0].dirname.removesuffix("/migrations"), "--out", edits.path] + ctx.attr.sets,
        inputs = ctx.files.migrations,
        outputs = [edits],
        mnemonic = "DispatchNextReleaseEdits",
        progress_message = "Writing release N+1's edited migrations for %{label}",
    )
    return [DefaultInfo(files = depset([edits])), _NextReleaseEditsInfo(edits = edits, sets = ctx.attr.sets)]

dispatch_next_release_edits = rule(
    _dispatch_next_release_edits_impl,
    attrs = {
        "migrations": attr.label_list(mandatory = True, allow_files = [".sql"], doc = "The store's migrations, which the edits are written from."),
        "sets": attr.string_list(mandatory = True, doc = "Each set of migrations a release N+1 edits, file names joined with commas."),
        "_generator": attr.label(default = "//packages/envoy/cmd/dispatch/nextrelease", executable = True, cfg = "exec"),
    },
    doc = "For each set, each edited file as <set>/<file>, and <set>.left-out, the baselines that cover one.",
)

def _dispatch_next_release_build_impl(ctx):
    edits = ctx.attr.edits[0][_NextReleaseEditsInfo].edits
    files = {}
    for index, set in enumerate(ctx.attr.edits[0][_NextReleaseEditsInfo].sets):
        name = str(index)
        changed = _migrations(ctx, name, edits = edits, set = set)
        files["%s/%s" % (set, _SERVER)] = link_variant(ctx, name, ctx.attr.server, ctx.attr.store, embeds = {"migrations": changed})
        files[set + ".left-out"] = (edits, "/%s.left-out" % set)
        for migration in set.split(","):
            files["%s/%s" % (set, migration)] = (edits, "/%s/%s" % (set, migration))
    return _lay_out(ctx, files)

_SERVER_ATTR = program_attr(doc = "The go_binary of the server each build changes.")

_STORE_ATTR = attr.label(default = "//packages/envoy/internal/dispatch/store", providers = [GoInfo], doc = "The package that embeds the migrations.")

dispatch_next_release_build = go_variant_rule(
    _dispatch_next_release_build_impl,
    attrs = {
        "edits": attr.label(mandatory = True, cfg = WITHOUT_GO_SETTINGS, providers = [_NextReleaseEditsInfo], doc = "The dispatch_next_release_edits of the releases N+1, built without this rule's tags."),
        "server": _SERVER_ATTR,
        "store": _STORE_ATTR,
    },
    doc = "For each set, release N+1: the server with the set's migrations edited and each baseline that covers one left out, beside the edited files and the list of those baselines.",
)

def _dispatch_planted_migration_builds_impl(ctx):
    if not ctx.attr.plants:
        fail("%s: name at least one migration to plant" % ctx.label)
    files = {}
    for index, (planted, sql) in enumerate(ctx.attr.plants.items()):
        if "/" in planted or not planted.endswith(".up.sql"):
            fail("%s: %r is no file name of an up migration" % (ctx.label, planted))
        name = str(index)
        changed = _migrations(ctx, name, planted = planted, sql = sql)
        files["%s/%s" % (planted, _SERVER)] = link_variant(ctx, name, ctx.attr.server, ctx.attr.store, embeds = {"migrations": changed})
        files["%s/%s" % (planted, planted)] = (changed, "/" + planted)
    return _lay_out(ctx, files)

dispatch_planted_migration_builds = go_variant_rule(
    _dispatch_planted_migration_builds_impl,
    attrs = {
        "plants": attr.string_dict(mandatory = True, doc = "Each migration to plant, by its file name: its SQL, which the file holds with a final newline."),
        "server": _SERVER_ATTR,
        "store": _STORE_ATTR,
    },
    doc = "For each planted migration, the server with the file added to the store's migrations, beside the file.",
)

_NEWER_SCHEMA = """.version += 1 | .types += [{name: "newer", content: "paragraph+", render: "host",
  attributes: {}, since: .version, creatable_since: .version}]"""

_STEP_LOG = """split("b.Step(ctx)") | if length != 2 then error("expected one merge bot step") else
  .[0] + "b.Step(ctx); slog.Info(\\"runtime inactive bot step completed\\")" + .[1] end"""

def _changed(ctx, flags, program, files, variant, path):
    """One file of a package's files, at path in it, as the jq program changes it."""
    sources = [file for file in files if file.short_path.endswith("/" + path)]
    if len(sources) != 1:
        fail("%s: %d files end in /%s, want one" % (ctx.label, len(sources), path))
    source = sources[0]
    out = ctx.actions.declare_file(variant_path(ctx, variant, path))
    ctx.actions.run_shell(
        command = '"$1" %s "$2" "$3" >"$4"' % flags,
        arguments = [ctx.executable._jq.path, program, source.path, out.path],
        inputs = [source],
        tools = [ctx.executable._jq],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchVariantSource",
        progress_message = "Changing %s for %%{label}" % source.short_path,
    )
    return out

def _dispatch_checkout_builds_impl(ctx):
    commit = ctx.actions.declare_file(ctx.label.name + ".COMMIT")
    ctx.actions.write(commit, ctx.attr.stamp + "\n")
    if ctx.attr.stamp not in ctx.attr.stamped[GoArchive].x_defs.values():
        fail("%s: %s is not stamped with %s" % (ctx.label, ctx.attr.stamped.label, ctx.attr.stamp))
    schema = _changed(ctx, "-S -c -j", _NEWER_SCHEMA, ctx.attr.pmdoc[GoInfo].embedsrcs, "newer", "schema/blocks.json")
    bot = _changed(ctx, "-R -s -j", _STEP_LOG, ctx.attr.mergebot[GoInfo].srcs, "inactive", "bot.go")
    return _lay_out(ctx, {
        "COMMIT": commit,
        "envoy-dispatch-newer": link_variant(ctx, "newer", ctx.attr.server, ctx.attr.pmdoc, embeds = {"schema/blocks.json": schema}),
        "envoy-dispatch-observations": ctx.executable.stamped,
        "envoy-dispatch-runtime-inactive": link_variant(ctx, "inactive", ctx.attr.stamped, ctx.attr.mergebot, srcs = {"bot.go": bot}),
        "newer-blocks.json": schema,
    })

dispatch_checkout_builds = go_variant_rule(
    _dispatch_checkout_builds_impl,
    attrs = {
        "mergebot": attr.label(default = "//packages/envoy/internal/dispatch/mergebot", providers = [GoInfo], doc = "The merge bot, whose bot.go holds its one b.Step(ctx)."),
        "pmdoc": attr.label(default = "//packages/envoy/internal/dispatch/pmdoc", providers = [GoInfo], doc = "The package that embeds the block schema manifest."),
        "server": _SERVER_ATTR,
        "stamp": attr.string(mandatory = True, doc = "The commit stamped is stamped with."),
        "stamped": program_attr(doc = "The go_binary of the server stamped with stamp.", executable = True, cfg = "target"),
        "_jq": attr.label(default = "//bazel/tools:jq", executable = True, allow_single_file = True, cfg = "exec"),
    },
    doc = "envoy-dispatch-observations, COMMIT, envoy-dispatch-newer with newer-blocks.json, and envoy-dispatch-runtime-inactive.",
)

_MESSAGE_FACTS = """split("const recordNewMessageFacts = ") | if length != 2 then error("expected one message facts setting") else
  .[0] + "const recordNewMessageFacts = %s" + (.[1] | sub("^(true|false)"; "")) end"""

def _dispatch_message_facts_builds_impl(ctx):
    path = "page_update_size.go"
    files = {}
    for value in ["false", "true"]:
        changed = _changed(ctx, "-R -s -j", _MESSAGE_FACTS % value, ctx.attr.docs[GoInfo].srcs, value, path)
        files["%s/%s" % (value, _SERVER)] = link_variant(ctx, value, ctx.attr.server, ctx.attr.docs, srcs = {path: changed})
        files["%s/%s" % (value, path)] = changed
    return _lay_out(ctx, files)

dispatch_message_facts_builds = go_variant_rule(
    _dispatch_message_facts_builds_impl,
    attrs = {
        "docs": attr.label(default = "//packages/envoy/internal/dispatch/docs", providers = [GoInfo], doc = "The package whose page_update_size.go holds recordNewMessageFacts."),
        "server": _SERVER_ATTR,
        "_jq": attr.label(default = "//bazel/tools:jq", executable = True, allow_single_file = True, cfg = "exec"),
    },
    doc = "The server with recordNewMessageFacts false and with it true, each beside its changed file.",
)
