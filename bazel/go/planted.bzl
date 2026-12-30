"""Planted faults of Go packages, applied to copies of the package's files in the build graph.

`patched_files` copies a set of files, each at its path from the repository root, and applies
one planted fault's patch to the copies with `patch --batch --forward --fuzz=0 -p1`. A patch that
does not apply, or that adds or removes a file, fails the action and names the fault.
"""

_APPLY = """\
set -euo pipefail
fault=$1
patch=$2
out=$3
shift 3
work=$(mktemp -d "${TMPDIR:-/tmp}/fault.XXXXXX")
trap 'rm -rf "$work"' EXIT
for pair in "$@"; do
  src=${pair%%=*}
  rel=${pair#*=}
  mkdir -p "$work/tree/$(dirname "$rel")"
  cp "$src" "$work/tree/$rel"
  printf '%s\\n' "$rel" >>"$work/held"
done
if ! answer=$(patch --batch --forward --fuzz=0 -p1 -d "$work/tree" <"$patch" 2>&1); then
  printf 'planted fault %s: %s does not apply to the files it patches:\\n%s\\n' "$fault" "$patch" "$answer" >&2
  exit 1
fi
find "$work/tree" -type f \\( -name '*.orig' -o -name '*.rej' \\) -delete
(cd "$work/tree" && find . -type f | sed 's|^\\./||' | LC_ALL=C sort) >"$work/after"
LC_ALL=C sort "$work/held" >"$work/before"
changed=$(LC_ALL=C comm -3 "$work/before" "$work/after")
if [ -n "$changed" ]; then
  printf 'planted fault %s: %s adds or removes files:\\n%s\\n' "$fault" "$patch" "$changed" >&2
  exit 1
fi
while IFS= read -r rel; do
  mkdir -p "$out/$(dirname "$rel")"
  cp "$work/tree/$rel" "$out/$rel"
done <"$work/before"
"""

def _patched_files_impl(ctx):
    fault = ctx.attr.fault or ctx.label.name
    outputs = {}
    for f in ctx.files.srcs:
        if f.short_path.startswith("../"):
            fail("%s: %s is a file of another repository, which no planted fault patches" % (ctx.label, f.short_path))
        outputs[f] = ctx.actions.declare_file("%s/%s" % (ctx.label.name, f.short_path))
    first = ctx.files.srcs[0]
    args = ctx.actions.args()
    args.add(fault)
    args.add(ctx.file.patch)
    args.add(outputs[first].path.removesuffix(first.short_path))
    args.add_all(["%s=%s" % (f.path, f.short_path) for f in ctx.files.srcs])
    ctx.actions.run_shell(
        command = _APPLY,
        arguments = [args],
        inputs = ctx.files.srcs + [ctx.file.patch],
        outputs = outputs.values(),
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "PlantFault",
        progress_message = "Planting fault %s in a copy of its files" % fault,
    )
    return [DefaultInfo(files = depset(outputs.values()))]

patched_files = rule(
    implementation = _patched_files_impl,
    doc = "Copies of srcs, each at its path from the repository root, with a planted fault's patch applied.",
    attrs = {
        "srcs": attr.label_list(mandatory = True, allow_files = True),
        "patch": attr.label(mandatory = True, allow_single_file = [".patch"]),
        "fault": attr.string(doc = "the fault's manifest name, this target's name by default"),
    },
)

def _patched_subset_impl(ctx):
    copies = {}
    for f in ctx.files.tree:
        copies[f.short_path.removeprefix(ctx.attr.tree.label.package + "/" + ctx.attr.tree.label.name + "/")] = f
    picked = []
    for f in ctx.files.files:
        if f.short_path not in copies:
            fail("%s: %s holds no patched copy of %s" % (ctx.label, ctx.attr.tree.label, f.short_path))
        picked.append(copies[f.short_path])
    return [DefaultInfo(files = depset(picked))]

patched_subset = rule(
    implementation = _patched_subset_impl,
    doc = "The patched copies, from a patched_files tree, of the files given, in their order.",
    attrs = {
        "tree": attr.label(mandatory = True),
        "files": attr.label_list(mandatory = True, allow_files = True),
    },
)
