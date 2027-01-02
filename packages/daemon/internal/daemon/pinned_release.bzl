"""The daemon of one pinned, published release, built offline from the release's own source.

A test starts this build as its own process and then boots the candidate over the store it leaves.
The build compiles legion and legiond from the release's source archive and module proxy
(bazel/dispatch_release_sources.bzl), with the release's own commit as their revision and the
release-order stamp in pinned-release/order.txt. That stamp was read with
scripts/daemon-contract-order.sh --stamp <commit> from main's history.

Each file in patches is applied to the release's source with git apply before the build, in the
order given, so a fault can reach the earlier build as well. build.json names the applied patches
and their sha256, so a test can tell a patched build from a plain one.
"""

load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")

_BUILD = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
bun=$(readlink -f "$3")
order=$PWD/$4
ref=$5 commit=$6
shift 6
root=$PWD
work=$out.work
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home" "$work/bin"
patches=()
tools=()
for argument in "$@"; do
  case $argument in
    patch=*) patches+=("$root/${argument#patch=}") ;;
    *) tools+=("$argument") ;;
  esac
done
for tool in "${tools[@]}"; do
  printf '#!/bin/sh\\nexec %q "$@"\\n' "$root/${tool#*=}" >"$work/bin/${tool%%=*}"
  chmod +x "$work/bin/${tool%%=*}"
done
export PATH="$work/bin:/usr/bin:/bin"
""" + UNPACK_RELEASE + """
export HOME="$work/home" TMPDIR="$work/tmp" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_CEILING_DIRECTORIES="$work"
tar -xf "$release/source.tar" -C "$work/src"
archived=$(git get-tar-commit-id <"$release/source.tar")
[[ $archived == "$commit" ]] || { echo "$ref: source.tar is the archive of $archived, not $commit" >&2; exit 1; }
applied='[]'
for patch in "${patches[@]}"; do
  (cd "$work/src" && git apply --whitespace=nowarn "$patch") || { echo "$ref: ${patch#"$root"/} does not apply to $commit" >&2; exit 1; }
  sum=$(sha256sum "$patch")
  applied=$(jq -c --arg name "${patch##*/}" --arg sha256 "${sum%% *}" '. + [{name:$name,sha256:$sha256}]' <<<"$applied")
done
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" GOFLAGS='-trimpath -modcacherw'
stamp=$(<"$order")
api=github.com/sjawhar/legion/daemon/internal/api
app=github.com/sjawhar/legion/daemon/internal/app
go -C "$work/src/packages/daemon" build -buildvcs=false \\
  -ldflags "-X main.revision=$commit -X $api.contractOrder=$stamp" -o "$out/legion" ./cmd/legion
go -C "$work/src/packages/daemon" build -buildvcs=false \\
  -ldflags "-X $app.revision=$commit -X $api.contractOrder=$stamp" -o "$out/legiond" ./cmd/legiond
"$out/legion" version >"$out/version.txt"
grep -qF "commit $commit" "$out/version.txt" || { echo "$ref: legion version says $(<"$out/version.txt"), not commit $commit" >&2; exit 1; }
jq -n --arg ref "$ref" --arg commit "$commit" --arg stamp "$stamp" --argjson patches "$applied" \\
  '{ref:$ref,commit:$commit,stamp:$stamp,patches:$patches}' >"$out/build.json"
"""

def _pinned_release_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    if release.commit != ctx.attr.commit:
        fail("%s: %s is the release source of %s, not %s" % (ctx.label, ctx.attr.release.label, release.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    tools = [("git", ctx.file._git), ("jq", ctx.file._jq), ("go", sdk.go)]
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [
            release.archive.path,
            output.path,
            ctx.file._bun.path,
            ctx.file.order.path,
            ctx.attr.ref,
            ctx.attr.commit,
        ] + ["%s=%s" % (name, file.path) for name, file in tools] + ["patch=" + patch.path for patch in ctx.files.patches],
        inputs = depset(
            [ctx.file._bun, ctx.file._git, ctx.file._jq, ctx.file.order, sdk.go, sdk.root_file, sdk.package_list] + ctx.files.patches,
            transitive = [
                release.files,
                sdk.tools,
                sdk.srcs,
                sdk.libs,
                sdk.headers,
                ctx.attr._git[DefaultInfo].default_runfiles.files,
                ctx.attr._jq[DefaultInfo].default_runfiles.files,
            ],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        resource_set = _pinned_release_resources,
        mnemonic = "PinnedDaemonRelease",
        progress_message = "Building the daemon of %s (%s) for %%{label}" % (ctx.attr.ref, ctx.attr.commit),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _pinned_release_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 6000}

pinned_release = rule(
    implementation = _pinned_release_impl,
    doc = "legion, legiond, version.txt and build.json of one pinned release, in one directory.",
    attrs = {
        "commit": attr.string(mandatory = True),
        "order": attr.label(allow_single_file = True, mandatory = True, doc = "The release-order stamp of the API contract entries."),
        "patches": attr.label_list(allow_files = [".patch"], doc = "Applied in order to the release's source before the build."),
        "recipe": attr.label(),
        "ref": attr.string(mandatory = True),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
