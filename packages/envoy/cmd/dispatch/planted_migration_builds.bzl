"""dispatch_planted_migration_builds: this tree's envoy-dispatch with one migration planted beside the
store's, for each migration a two-build lane row plants (candidateWithLaneMigration,
twobuild_step_test.go), made by an action Bazel caches rather than in the test.

For each planted file the action copies this command's go_source_tree, adds the file to the store's
migrations and runs the declared go with the workspace's modules (@go_module_proxy), as
dispatch_next_release_build (packages/envoy/scripts/defs.bzl) builds release N+1, so the test gets
the binaries and compiles nothing. Each build is unstamped and built with testhooks, as the row's
go build -overlay of the same file is."""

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
  name=$1 sql=$2
  shift 2
  # A copy in real files: the tree's files are links here, and go:embed refuses a link.
  rm -rf -- "$work/src"
  cp -RL -- "$tree" "$work/src"
  chmod -R u+w -- "$work/src"
  [ -d "$work/src/$migrations" ] || { echo "dispatch_planted_migration_builds: this tree has no directory $migrations" >&2; exit 1; }
  [ ! -e "$work/src/$migrations/$name" ] || { echo "dispatch_planted_migration_builds: this tree already has a migration $migrations/$name" >&2; exit 1; }
  mkdir -p "$out/$name"
  printf '%s\\n' "$sql" > "$out/$name/$name"
  cp -- "$out/$name/$name" "$work/src/$migrations/$name"
  (cd "$work/src/packages/envoy" &&
    "$go" build -tags testhooks -trimpath -buildvcs=false -o "$out/$name/envoy-dispatch" ./cmd/dispatch)
done
"""

# checkout_builds.bzl's reservation, whose action also runs go builds of envoy-dispatch.
def _planted_migration_builds_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 5800}

def _dispatch_planted_migration_builds_impl(ctx):
    if not ctx.attr.plants:
        fail("%s: name at least one migration to plant" % ctx.label)
    for name in ctx.attr.plants:
        if "/" in name or not name.endswith(".up.sql"):
            fail("%s: %r is no file name of an up migration" % (ctx.label, name))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    arguments = [sdk.go.path, ctx.file.sources.path, ctx.file._proxy.path, out.path, ctx.attr.migrations]
    for name in sorted(ctx.attr.plants.keys()):
        arguments += [name, ctx.attr.plants[name]]
    ctx.actions.run_shell(
        command = _COMMAND,
        arguments = arguments,
        inputs = depset(
            [ctx.file.sources, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        # No requires-network: the modules come from the declared tree alone.
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchPlantedMigrationBuilds",
        resource_set = _planted_migration_builds_resources,
        progress_message = "Building this tree with each planted migration for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

dispatch_planted_migration_builds = rule(
    implementation = _dispatch_planted_migration_builds_impl,
    attrs = {
        "migrations": attr.string(mandatory = True, doc = "The store's migrations directory, from the repository's root, as sources holds it."),
        "plants": attr.string_dict(mandatory = True, doc = "Each migration to plant, by its file name: its SQL, which the file holds with a final newline."),
        "sources": attr.label(mandatory = True, allow_single_file = True, doc = "This command's go_source_tree (bazel/go/srcs.bzl): its Go sources and the workspace's module files."),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True, doc = "The workspace's Go modules (bazel/go/module_proxy.bzl)."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "For each planted migration, this tree's envoy-dispatch built offline with the file added to the store's migrations, beside the file.",
)
