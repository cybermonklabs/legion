"""forbidigo_report: golangci-lint with the forbidigo rule over the packages the envoy program links.

The action lays out the declared sources in a new directory and, in packages/envoy, offline (its
modules come from @go_module_proxy), lists the packages of github.com/sjawhar/envoy that
`go list -deps ./cmd/envoy` names for one GOOS and one set of build tags, and runs
`golangci-lint run --enable-only forbidigo` of the root .golangci.yml over them with that GOOS and
those tags. It fails where go list names no package, on a finding, and where golangci-lint itself
fails, so a package that does not compile fails it as a finding of `typecheck`. The output holds
golangci-lint's report.

A build_test over the target gives it a label that `ci` runs. The work is in the action, so the
limit on the time of a small test does not hold for it, and Bazel keeps its result until a declared
source changes.

golangci-lint reads compiled packages. With `seed`, a go_module_seed built with -trimpath for the
same GOOS, go takes those of the standard library and of other modules from the seed and compiles
this module's packages alone. go takes an entry of the seed only for the same files, flags and
imports, so the findings are those of a run without it.
"""

load("//bazel/go:module_seed.bzl", "GO_ENVIRONMENT")

_RUN = """
set -euo pipefail
go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
lint=$PWD/$3
sources=$4
report=$PWD/$5
label=$6
seedcache=$PWD/$7
seed=${8:+$PWD/$8}
goos=$9
tags=${10}
generated=${11}
work=$(mktemp -d "$PWD/forbidigo.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null || :; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$work/ws"
tar -c -h -T "$sources" -f - | tar -x -C "$work/ws" -f -
while IFS=$'\\t' read -r from to; do
  mkdir -p -- "$(dirname -- "$work/ws/$to")"
  cp -L -- "$from" "$work/ws/$to"
done <"$generated"
""" + GO_ENVIRONMENT + """
export PATH="${go%/go}:$PATH" GOLANGCI_LINT_CACHE="$work/lint" GOOS="$goos"
cd "$work/ws/packages/envoy"

module=github.com/sjawhar/envoy
packages=()
while read -r path; do
  if [ "$path" = "$module" ]; then
    packages+=(.)
  else
    packages+=("./${path#"$module"/}")
  fi
done < <("$go" list -deps -tags "$tags" -f '{{if .Module}}{{if eq .Module.Path "'"$module"'"}}{{.ImportPath}}{{end}}{{end}}' ./cmd/envoy)
if [ "${#packages[@]}" = 0 ]; then
  echo "$label: UNKNOWN: go list -deps ./cmd/envoy, GOOS=$goos, tags \\"$tags\\", named no package of $module" >&2
  exit 1
fi

if [ -n "$seed" ]; then
  # A seed's flags: without -trimpath, go keys a package by its directory, which is new in each run.
  export GOFLAGS="$GOFLAGS -trimpath"
  set -- "$seedcache" exec "$seed" "$lint"
else
  set -- "$lint"
fi
status=0
"$@" run --config ../../.golangci.yml --enable-only forbidigo --allow-parallel-runners ${tags:+--build-tags "$tags"} "${packages[@]}" >"$report" 2>&1 || status=$?
echo "$label: forbidigo over ${#packages[@]} packages, GOOS=$goos, tags \\"$tags\\": exit status $status, ${SECONDS} s" >&2
if [ "$status" != 0 ]; then
  cat -- "$report" >&2
  echo "$label: each finding above reads a setting outside clikit in a package the envoy program links, or is a file there that does not compile" >&2
  exit 1
fi
"""

def _resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 4000}

def _forbidigo_report_impl(ctx):
    sources = ctx.actions.declare_file(ctx.label.name + ".sources")
    ctx.actions.write(sources, "".join([file.path + "\n" for file in ctx.files.srcs if file.is_source]))
    generated = ctx.actions.declare_file(ctx.label.name + ".generated")
    ctx.actions.write(generated, "".join([file.path + "\t" + file.short_path + "\n" for file in ctx.files.srcs if not file.is_source]))
    report = ctx.actions.declare_file(ctx.label.name + ".txt")
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    ctx.actions.run_shell(
        command = _RUN,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
            ctx.executable._lint.path,
            sources.path,
            report.path,
            "//%s:%s" % (ctx.label.package, ctx.label.name),
            ctx.executable._seedcache.path,
            ctx.file.seed.path if ctx.file.seed else "",
            ctx.attr.goos,
            ctx.attr.build_tags,
            generated.path,
        ],
        inputs = depset(
            [sources, generated, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + ctx.files.srcs + ctx.files.seed,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.executable._lint, ctx.executable._seedcache],
        outputs = [report],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _resources,
        mnemonic = "Forbidigo",
        progress_message = "Linting the envoy program's setting reads for %{label}",
    )
    return [DefaultInfo(files = depset([report]))]

forbidigo_report = rule(
    implementation = _forbidigo_report_impl,
    attrs = {
        "build_tags": attr.string(doc = "The build tags of go list and golangci-lint, comma-separated; empty for none."),
        "goos": attr.string(mandatory = True, values = ["darwin", "linux"]),
        "seed": attr.label(allow_single_file = True, doc = "A go_module_seed built with -trimpath for goos."),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the run reads, copied under its path from the root: the root .golangci.yml, the workspace's module files and packages/envoy's Go tree.",
        ),
        "_lint": attr.label(default = "//bazel/tools:golangci_lint", allow_files = True, cfg = "exec", executable = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_seedcache": attr.label(default = "//bazel/go/internal/seedcache", executable = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "golangci-lint's forbidigo report over the packages of packages/envoy that the envoy program links for goos and build_tags. Its build fails on a finding.",
)
