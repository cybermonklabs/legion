"""legacy_web_dist: a prebuilt web app of one pinned commit, unpacked from a checked-in archive."""

_COMMAND = """
set -euo pipefail
mkdir -p "$2"
tar -xzf "$1" -C "$2"
[ "$(cat "$2/COMMIT")" = "$3" ] || { echo "$1 holds COMMIT $(cat "$2/COMMIT"), not $3" >&2; exit 1; }
[ -f "$2/web/index.html" ] || { echo "$1 holds no web/index.html" >&2; exit 1; }
"""

def _legacy_web_dist_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _COMMAND,
        arguments = [ctx.file.archive.path, output.path, ctx.attr.commit],
        inputs = [ctx.file.archive],
        outputs = [output],
        mnemonic = "LegacyWebDist",
        progress_message = "Unpacking the web app of %s for %%{label}" % ctx.attr.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

legacy_web_dist = rule(
    implementation = _legacy_web_dist_impl,
    attrs = {
        "archive": attr.label(mandatory = True, allow_single_file = [".tgz"], doc = "The archive of `web/` and `COMMIT`."),
        "commit": attr.string(mandatory = True, doc = "The full sha the archive's COMMIT must hold."),
    },
    doc = "The web app of one commit, `web/` and `COMMIT`, from an archive built once by build-dispatch-build.sh --web-only.",
)
