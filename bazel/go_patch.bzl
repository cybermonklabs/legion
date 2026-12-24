"""go_patched_library: a Go library compiled from a copy of its sources with a patch applied.

patched_go_archive is the one apply-and-compile step of a patched Go library, which
go_patched_library and controls.bzl's go_control_test share. The patch applies to a copy of the
library's sources and embedded files, each at its path from the repository root, with the pinned
GNU patch (@patch) as `patch --batch --forward --fuzz=0 -p1`: no fuzz, so no hunk that `git apply`
refuses builds, and no reversal of a patch the library already holds. A patch that names a file the
library does not hold, or that adds or removes a file, fails, and so does a library with a file of
another repository, which a patch from the repository root cannot name. The copy compiles as the
library does: its own GoInfo with the patched files in place of its own, against the archives of
its dependencies that the graph already holds.
"""

load("@rules_go//go:def.bzl", "GoInfo", "go_context", "go_rule")

PATCH_ATTRS = {
    "_go_context_data": attr.label(default = Label("@rules_go//:go_context_data")),
    "_patch": attr.label(default = Label("@patch//:patch"), allow_single_file = True, cfg = "exec"),
}

_APPLY = """\
set -euo pipefail
who=$1
tool=$2
patch=$3
out=$4
shift 4
work=$(mktemp -d "${TMPDIR:-/tmp}/go-patch.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/tree"
held=()
sources=()
for pair in "$@"; do
  src=${pair%%=*}
  rel=${pair#*=}
  held+=("$rel")
  if [ "$src" = "$rel" ]; then
    sources+=("$rel")
  else
    mkdir -p "$work/tree/${rel%/*}"
    cp "$src" "$work/tree/$rel"
  fi
done
if [ "${#sources[@]}" -gt 0 ]; then
  cp --parents -t "$work/tree" "${sources[@]}"
fi
if ! answer=$("$tool" --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 -d "$work/tree" < "$patch" 2>&1); then
  printf '%s: %s does not apply to the package it mutates:\\n%s\\n' "$who" "$patch" "$answer" >&2
  exit 1
fi
(cd "$work/tree" && find . -type f | sed 's|^\\./||' | LC_ALL=C sort) > "$work/after"
printf '%s\\n' "${held[@]}" | LC_ALL=C sort > "$work/before"
changed=$(LC_ALL=C comm -3 "$work/before" "$work/after")
if [ -n "$changed" ]; then
  printf '%s: %s adds or removes files, where it may change only the files the package holds:\\n%s\\n' "$who" "$patch" "$changed" >&2
  exit 1
fi
mkdir -p "$out"
cp -R "$work/tree/." "$out/"
"""

def patched_go_archive(ctx, base, patch, who):
    """The Go library `base` compiled from a copy of its files with `patch` applied.

    The calling rule holds PATCH_ATTRS, and the copy goes under a directory of its target's name.

    Args:
      ctx: the calling rule's context.
      base: the go_library Target the patch changes.
      patch: the patch File, its paths from the repository root behind a/ and b/.
      who: the name each refusal of the apply opens with.

    Returns:
      The copy's GoInfo and its GoArchive.
    """
    info = base[GoInfo]
    files = info.srcs + info.embedsrcs
    patched = {}
    for f in files:
        if f.short_path.startswith("../"):
            fail("%s: %s is a file of another repository, which a patch from the repository root cannot name" % (ctx.label, f.short_path))
        patched[f] = ctx.actions.declare_file("%s/%s" % (ctx.label.name, f.short_path))
    args = ctx.actions.args()
    args.add(who)
    args.add(ctx.file._patch)
    args.add(patch)
    args.add(patched[files[0]].path.removesuffix(files[0].short_path))
    args.add_all(["%s=%s" % (f.path, f.short_path) for f in files])
    ctx.actions.run_shell(
        command = _APPLY,
        arguments = [args],
        inputs = depset(files + [patch, ctx.file._patch], transitive = [ctx.attr._patch[DefaultInfo].default_runfiles.files]),
        outputs = patched.values(),
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "GoPatch",
        progress_message = "%s: applying %s to a copy of %s" % (who, patch.short_path, base.label),
    )
    fields = {name: getattr(info, name) for name in dir(info) if name not in ("to_json", "to_proto")}
    fields.update(
        label = ctx.label,
        name = ctx.label.name,
        srcs = [patched[f] for f in info.srcs],
        embedsrcs = [patched[f] for f in info.embedsrcs],
        cover = depset(),
    )
    go_info = GoInfo(**fields)
    go = go_context(ctx, importpath = info.importpath, importmap = info.importmap)
    return go_info, go.archive(go, go_info)

def _go_patched_library_impl(ctx):
    go_info, archive = patched_go_archive(ctx, ctx.attr.base, ctx.file.patch, str(ctx.label))
    return [go_info, archive, DefaultInfo(files = depset([archive.data.export_file]))]

go_patched_library = go_rule(
    _go_patched_library_impl,
    attrs = PATCH_ATTRS | {
        "base": attr.label(mandatory = True, providers = [GoInfo], doc = "The go_library the patch changes."),
        "patch": attr.label(
            mandatory = True,
            allow_single_file = [".patch"],
            doc = "The patch, its paths from the repository root behind a/ and b/.",
        ),
    },
    doc = "The Go library `base` with `patch` applied (patched_go_archive), under base's import path and with base's dependencies: a binary that links it in place of base runs the code the patch plants.",
)
