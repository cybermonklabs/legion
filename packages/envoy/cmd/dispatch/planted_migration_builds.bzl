"""Builds this tree with each planted migration or declared fixture set.

Each variant copies the command's go_source_tree and adds migrations before running the
declared SDK with the offline module proxy. Tests receive executables, not Go build work.
The original plants variants hold one SQL file each. fixture_sets groups declared files
by their parent directory and builds one variant per group, named after that directory.
"""

_COMMAND = """
set -euo pipefail
go=$(readlink -f "$1")
tree=$PWD/$2
proxy=$PWD/$3
out=$PWD/$4
migrations=$5
shift 5
work=$out.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/home" "$out"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOWORK= GOTOOLCHAIN=local GOFLAGS=-modcacherw CGO_ENABLED=0 \\
  HOME="$work/home" GOPATH="$work/path" GOMODCACHE="$work/modcache" GOCACHE="$work/cache"
while [ "$#" -gt 0 ]; do
  mode=$1 name=$2
  shift 2
  # A copy in real files: the tree's files are links here, and go:embed refuses a link.
  rm -rf -- "$work/src"
  cp -RL -- "$tree" "$work/src"
  chmod -R u+w -- "$work/src"
  [ -d "$work/src/$migrations" ] || { echo "dispatch_planted_migration_builds: this tree has no directory $migrations" >&2; exit 1; }
  mkdir -p "$out/$name"
  if [ "$mode" = plant ]; then
    sql=$1
    shift
    [ ! -e "$work/src/$migrations/$name" ] || { echo "dispatch_planted_migration_builds: this tree already has a migration $migrations/$name" >&2; exit 1; }
    printf '%s\\n' "$sql" > "$out/$name/$name"
    cp -- "$out/$name/$name" "$work/src/$migrations/$name"
  else
    count=$1
    shift
    while [ "$count" -gt 0 ]; do
      source=$1 file=${1##*/}
      shift
      [ ! -e "$work/src/$migrations/$file" ] || { echo "dispatch_planted_migration_builds: this tree already has a migration $migrations/$file" >&2; exit 1; }
      cp -L -- "$source" "$out/$name/$file"
      cp -L -- "$source" "$work/src/$migrations/$file"
      count=$((count - 1))
    done
  fi
  (cd "$work/src/packages/envoy" &&
    "$go" build -tags testhooks -trimpath -buildvcs=false -o "$out/$name/envoy-dispatch" ./cmd/dispatch)
done
"""

def _planted_migration_builds_resources(_os, _inputs_size):
    return {"cpu": 3, "memory": 3800}

def _dispatch_planted_migration_builds_impl(ctx):
    if not ctx.attr.plants and not ctx.files.fixture_sets:
        fail("%s: name at least one plant or fixture set" % ctx.label)
    for name in ctx.attr.plants:
        if "/" in name or not name.endswith(".up.sql"):
            fail("%s: %r is no file name of an up migration" % (ctx.label, name))
    fixture_sets = {}
    directories = {}
    for file in ctx.files.fixture_sets:
        if not file.basename.endswith(".up.sql") and not file.basename.endswith(".down.sql"):
            fail("%s: %s is not a migration fixture" % (ctx.label, file.short_path))
        name = file.dirname.rpartition("/")[2]
        if name in ctx.attr.plants or (name in directories and directories[name] != file.dirname):
            fail("%s: fixture-set variant %r is not unique" % (ctx.label, name))
        directories[name] = file.dirname
        fixture_sets.setdefault(name, []).append(file.path)
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    arguments = [sdk.go.path, ctx.file.sources.path, ctx.file._proxy.path, out.path, ctx.attr.migrations]
    for name in sorted(ctx.attr.plants.keys()):
        arguments += ["plant", name, ctx.attr.plants[name]]
    for name in sorted(fixture_sets.keys()):
        files = sorted(fixture_sets[name])
        arguments += ["fixtures", name, str(len(files))] + files
    ctx.actions.run_shell(
        command = _COMMAND,
        arguments = arguments,
        inputs = depset(
            [ctx.file.sources, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + ctx.files.fixture_sets,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchPlantedMigrationBuilds",
        resource_set = _planted_migration_builds_resources,
        progress_message = "Building this tree with each planted migration for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

dispatch_planted_migration_builds = rule(
    implementation = _dispatch_planted_migration_builds_impl,
    attrs = {
        "fixture_sets": attr.label_list(allow_files = [".sql"], doc = "Declared migration fixtures, grouped by parent directory into variants named after that directory."),
        "migrations": attr.string(mandatory = True, doc = "The store's migrations directory, from the repository's root, as sources holds it."),
        "plants": attr.string_dict(doc = "Each single migration variant, by file name: SQL written with a final newline."),
        "sources": attr.label(mandatory = True, allow_single_file = True, doc = "This command's go_source_tree (bazel/go/srcs.bzl): its Go sources and the workspace's module files."),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True, doc = "The workspace's Go modules (bazel/go/module_proxy.bzl)."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "This tree's testhooks envoy-dispatch with each plant or fixture set embedded, beside those fixtures in <output>/<variant>/.",
)
