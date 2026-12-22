"""Apply an existing-file control patch without loading test-runner rules."""

_APPLY = """\
set -euo pipefail
control=$1
patch=$2
out=$3
shift 3
work=$(mktemp -d "${TMPDIR:-/tmp}/control.XXXXXX")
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
# The files of the source tree in one copy, which keeps each at its path from the repository root.
if [ "${#sources[@]}" -gt 0 ]; then
  cp --parents -t "$work/tree" "${sources[@]}"
fi
if ! answer=$(patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 -d "$work/tree" < "$patch" 2>&1); then
  printf 'control %s: %s does not apply to the package it mutates:\\n%s\\n' "$control" "$patch" "$answer" >&2
  exit 1
fi
(cd "$work/tree" && find . -type f | sed 's|^\\./||' | LC_ALL=C sort) > "$work/after"
printf '%s\\n' "${held[@]}" | LC_ALL=C sort > "$work/before"
changed=$(LC_ALL=C comm -3 "$work/before" "$work/after")
if [ -n "$changed" ]; then
  printf 'control %s: %s adds or removes files, which this test does not compile:\\n%s\\n' "$control" "$patch" "$changed" >&2
  exit 1
fi
mkdir -p "$out"
cp -R "$work/tree/." "$out/"
"""

def apply_control(ctx, patch, files):
    if not files:
        fail("%s: no source files to patch" % ctx.label)
    control = patch.basename.removesuffix(".patch")
    patched = {}
    args = ctx.actions.args()
    args.add(control)
    args.add(patch)
    for f in files:
        if f.short_path.startswith("../"):
            fail("%s: %s is a file of another repository, which no control patch applies to" % (ctx.label, f.short_path))
        patched[f] = ctx.actions.declare_file("%s.patched/%s" % (ctx.label.name, f.short_path))

    args.add(patched[files[0]].path.removesuffix(files[0].short_path))
    args.add_all(["%s=%s" % (f.path, f.short_path) for f in patched])
    ctx.actions.run_shell(
        command = _APPLY,
        arguments = [args],
        inputs = patched.keys() + [patch],
        outputs = patched.values(),
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "ControlPatch",
        progress_message = "Applying control %s for %s" % (control, ctx.label),
    )
    return patched

def _control_sources_impl(ctx):
    patched = apply_control(ctx, ctx.file._patch, ctx.files.srcs + ctx.files.embedsrcs)
    return OutputGroupInfo(
        srcs = depset([patched[f] for f in ctx.files.srcs]),
        embedsrcs = depset([patched[f] for f in ctx.files.embedsrcs]),
    )

control_sources = rule(
    implementation = _control_sources_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True),
        "embedsrcs": attr.label_list(allow_files = True),
        "_patch": attr.label(default = "//bazel/control:patch", allow_single_file = [".patch"]),
    },
)
