"""dispatch_web_build: the web app of one commit of this repository, as a build output.

The action fetches that one commit from the public repository into a bare repository of its own
and runs packages/envoy/scripts/build-dispatch-build.sh --web-only --repo on it, so its output is
the directory that script writes, `web/` with `COMMIT` beside it, which
packages/dispatch/e2e/legacy-web-dist.ts reads through DISPATCH_E2E_LEGACY_WEB_DIST. A commit is a
digest of its whole tree, so the commit, the script, and the pinned Bun and Go are the action's
inputs. The remote cache keeps the build. The action uses the checkout's workspace and module
manifests when the historical build needs Go to generate its own API declarations.
"""

_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
build=$PWD/$3
output=$PWD/$6
work=$(mktemp -d "$PWD/dispatch-web-build.XXXXXX")
trap 'find "$work" -type d -exec chmod u+w {} + 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
ln -s "$go" "$work/bin/go"
git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 "$4" "$5"
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" BUN_INSTALL_CACHE_DIR="$work/bun-cache" \\
  GOENV=off GOTOOLCHAIN=auto GOFLAGS="-trimpath -modcacherw" CGO_ENABLED=0 \\
  GOPATH="$work/gopath" GOCACHE="$work/gocache" GOMODCACHE="$work/modcache" \\
  DO_NOT_TRACK=1 NO_COLOR=1 "$build" --commit "$5" --web-only --repo "$work/repo" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/web" "$work/out/COMMIT" "$output/"
"""

# The memory the build reserves from Bazel's local resources, where Bazel reserves 250 MB for an
# action that names none. Its Vite build's node held 3,920 or 4,686 MB (the two web builds of run
# 50592398535's test-browser (7) ran at once, 06:47:14Z, and the line does not say which is which;
# the larger, with a tenth more). A resource_set callback must be a top-level function.
def _dispatch_web_build_memory(_os, _inputs_size):
    return {"cpu": 1, "memory": 5200}

def _dispatch_web_build_impl(ctx):
    if len(ctx.attr.commit) != 40:
        fail("%s: commit must be a full 40-character sha, not %r" % (ctx.label, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _COMMAND,
        arguments = [
            ctx.file._bun.path,
            sdk.go.path,
            ctx.file._build_script.path,
            ctx.attr.remote,
            ctx.attr.commit,
            output.path,
        ],
        inputs = depset(
            [ctx.file._bun, ctx.file._build_script, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"requires-network": "1"},
        mnemonic = "DispatchWebBuild",
        progress_message = "Building the web app of %s for %%{label}" % ctx.attr.commit,
        resource_set = _dispatch_web_build_memory,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_web_build = rule(
    implementation = _dispatch_web_build_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The full sha of the commit to build."),
        "remote": attr.string(mandatory = True, doc = "The public repository the action fetches the commit from."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The web app of one commit, `web/` and `COMMIT`, built by build-dispatch-build.sh --web-only.",
)
