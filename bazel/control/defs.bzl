"""Apply an existing-file control patch without loading test-runner rules."""

_APPLY = """\
set -euo pipefail
who=$1
tool=$2
patch=$3
out=$4
added_reason=$5
shift 5
work=$(mktemp -d "${TMPDIR:-/tmp}/patch.XXXXXX")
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
  printf '%s: %s adds or removes files, %s:\\n%s\\n' "$who" "$patch" "$added_reason" "$changed" >&2
  exit 1
fi
mkdir -p "$out"
cp -R "$work/tree/." "$out/"
"""

def apply_patch(
        ctx,
        patch,
        files,
        who,
        output_dir,
        tool = None,
        tool_runfiles = None,
        mnemonic = "ControlPatch",
        progress_message = None,
        added_reason = "where it may change only the files the package holds",
        other_repo_reason = "which a patch from the repository root cannot name"):
    """Apply an existing-file patch, preserving the order and multiplicity of files."""
    if not files:
        fail("%s: no source files to patch" % ctx.label)
    patched = {}
    for f in files:
        if f.short_path.startswith("../"):
            fail("%s: %s is a file of another repository, %s" % (ctx.label, f.short_path, other_repo_reason))
        patched[f] = ctx.actions.declare_file("%s/%s" % (output_dir, f.short_path))
    args = ctx.actions.args()
    args.add(who)
    args.add(tool if tool != None else "patch")
    args.add(patch)
    args.add(patched[files[0]].path.removesuffix(files[0].short_path))
    args.add(added_reason)
    args.add_all(["%s=%s" % (f.path, f.short_path) for f in files])
    base_inputs = files + [patch]
    if tool != None:
        inputs = depset(base_inputs + [tool], transitive = [tool_runfiles] if tool_runfiles else [])
    else:
        inputs = base_inputs
    ctx.actions.run_shell(
        command = _APPLY,
        arguments = [args],
        inputs = inputs,
        outputs = patched.values(),
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = mnemonic,
        progress_message = progress_message or "%s: applying %s for %s" % (who, patch.short_path, ctx.label),
    )
    return patched

def apply_control(ctx, patch, files):
    """Apply a control patch to files with the host patch binary under <target>.patched."""
    control = patch.basename.removesuffix(".patch")
    return apply_patch(
        ctx,
        patch,
        {f: None for f in files}.keys(),
        who = "control " + control,
        output_dir = "%s.patched" % ctx.label.name,
        mnemonic = "ControlPatch",
        progress_message = "Applying control %s for %s" % (control, ctx.label),
        added_reason = "which this test does not compile",
        other_repo_reason = "which no control patch applies to",
    )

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
