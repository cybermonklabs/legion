"""dispatch_web_build: the web app of one commit of this repository, as a build output.

The action fetches that one commit from the public repository into a bare repository of its own
and runs packages/envoy/scripts/build-dispatch-build.sh --web-only --repo on it, so its output is
the directory that script writes, `web/` with `COMMIT` beside it, which
packages/dispatch/e2e/legacy-web-dist.ts reads through DISPATCH_E2E_LEGACY_WEB_DIST. A commit is a
digest of its whole tree, so the commit, the script, the log guard it sources and the pinned Bun are
the action's inputs and the remote cache keeps the build: a run fetches and builds it only when the
cache has none.
The build runs on the pinned Bun, with `node` the same Bun, as bazel/bun/build.sh runs one.
"""

_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
build=$PWD/$2
output=$PWD/$5
work=$(mktemp -d "$PWD/dispatch-web-build.XXXXXX")
trap 'find "$work" -type d -exec chmod u+w {} + 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 "$3" "$4"
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" BUN_INSTALL_CACHE_DIR="$work/bun-cache" \
  DO_NOT_TRACK=1 NO_COLOR=1 "$build" --commit "$4" --web-only --repo "$work/repo" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/web" "$work/out/COMMIT" "$output/"
"""

def _dispatch_web_build_impl(ctx):
    if len(ctx.attr.commit) != 40:
        fail("%s: commit must be a full 40-character sha, not %r" % (ctx.label, ctx.attr.commit))
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _COMMAND,
        arguments = [
            ctx.file._bun.path,
            ctx.file._build_script.path,
            ctx.attr.remote,
            ctx.attr.commit,
            output.path,
        ],
        inputs = [ctx.file._bun, ctx.file._build_script, ctx.file._log_guard],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"requires-network": "1"},
        mnemonic = "DispatchWebBuild",
        progress_message = "Building the web app of %s for %%{label}" % ctx.attr.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_web_build = rule(
    implementation = _dispatch_web_build_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The full sha of the commit to build."),
        "remote": attr.string(mandatory = True, doc = "The public repository the action fetches the commit from."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_log_guard": attr.label(default = "//.github/scripts:ci-log-guard.sh", allow_single_file = True),
    },
    doc = "The web app of one commit, `web/` and `COMMIT`, built by build-dispatch-build.sh --web-only.",
)
