"""The build checks of the live proofs' control patches (scripts/e2e/docs/control-patches.md).

go_control_test: one control patch of a driver, applied to a copy of the Go packages it mutates
and compiled, with no run. A driver's control mutates a private copy of the tree and builds it before
it runs the mutant, so a patch that no longer applies, or a mutant that no longer compiles, ends the
driver's run at that control, after every step before it ran. This test makes the same apply and
compile in the build graph, so a pull request that changes the patch, its driver, the package or
anything the package's compile reads runs it, and fails, naming the control.

The patch applies to a copy of the package's sources and embedded files, each at its path from the
repository root, with `patch --batch --forward --fuzz=0 -p1`: no fuzz, as each driver applies its
controls, and no reversal of a patch the package already holds. A patch that names a file the
package does not hold, or that adds or removes a file, fails. The copy then compiles as the package
does: the library's own GoInfo with the copied files in place of its own, against the archives of
its dependencies that the graph already holds, so a run compiles the mutated package alone, not the
binary the driver links.

ts_control_test: one TypeScript control, its patch applied in a bun_script_test's copy of the tree
and the mutant type-checked.

control_inventory_test: every patch under the control directories has one control test that
applies it, or a reason it has none. A test counts for the patch its apply step reads, which each
control rule gives as ControlPatchInfo, not for a patch its runfiles merely hold.
"""

load("@rules_go//go:def.bzl", "GoInfo", "go_context", "go_rule")
load("//bazel/bun:defs.bzl", "API_GENERATED", "bun_script_test")

ControlPatchInfo = provider(
    doc = "The control patch a control test applies: the one file its apply step reads.",
    fields = {"patch": "The patch File."},
)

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
if ! answer=$(patch --batch --forward --fuzz=0 -p1 -d "$work/tree" < "$patch" 2>&1); then
  printf 'control %s: %s does not apply to the package it mutates:\\n%s\\n' "$control" "$patch" "$answer" >&2
  exit 1
fi
find "$work/tree" -type f \\( -name '*.orig' -o -name '*.rej' \\) -delete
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

def _go_control_test_impl(ctx):
    libraries = [ctx.attr.library] + ctx.attr.additional_libraries
    control = ctx.file.patch.basename.removesuffix(".patch")
    patched = {}
    args = ctx.actions.args()
    args.add(control)
    args.add(ctx.file.patch)
    files = depset([f for lib in libraries for f in lib[GoInfo].srcs + lib[GoInfo].embedsrcs]).to_list()
    for f in files:
        if f.short_path.startswith("../"):
            fail("%s: %s is a file of another repository, which no control patch applies to" % (ctx.label, f.short_path))
        patched[f] = ctx.actions.declare_file("%s/%s" % (ctx.label.name, f.short_path))

    # The copy's root: each output is its file's path from the repository root under it.
    args.add(patched[files[0]].path.removesuffix(files[0].short_path))
    args.add_all(["%s=%s" % (f.path, f.short_path) for f in files])
    ctx.actions.run_shell(
        command = _APPLY,
        arguments = [args],
        inputs = files + [ctx.file.patch],
        outputs = patched.values(),
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "ControlPatch",
        progress_message = "Applying control %s to a copy of %s" % (control, ", ".join([str(lib.label) for lib in libraries])),
    )
    archives = []
    for i, lib in enumerate(libraries):
        info = lib[GoInfo]
        fields = {name: getattr(info, name) for name in dir(info) if name not in ("to_json", "to_proto")}
        fields.update(
            label = ctx.label,
            name = "%s_%d" % (ctx.label.name, i) if i else ctx.label.name,
            srcs = [patched[f] for f in info.srcs],
            embedsrcs = [patched[f] for f in info.embedsrcs],
            cover = depset(),
        )
        go = go_context(ctx, importpath = info.importpath, importmap = info.importmap)
        archives.append(go.archive(go, GoInfo(**fields)).data.file)
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        script,
        "#!/usr/bin/env bash\necho %s\n" % _quote("control %s: %s applies to %s and the mutant compiles" % (control, ctx.file.patch.short_path, ", ".join([str(lib.label) for lib in libraries]))),
        is_executable = True,
    )
    runfiles = ctx.runfiles(files = archives + [ctx.file.patch] + ctx.files.driver + ctx.files.data)
    return [DefaultInfo(executable = script, runfiles = runfiles), ControlPatchInfo(patch = ctx.file.patch)]

_go_control_test = go_rule(
    _go_control_test_impl,
    attrs = {
        "library": attr.label(mandatory = True, providers = [GoInfo], doc = "The go_library the patch mutates."),
        "additional_libraries": attr.label_list(providers = [GoInfo], doc = "Other Go packages the same patch also mutates."),
        "patch": attr.label(
            mandatory = True,
            allow_single_file = [".patch"],
            doc = "The control's patch, its paths from the repository root behind a/ and b/; its name less .patch names the control in each message.",
        ),
        "driver": attr.label(
            mandatory = True,
            allow_single_file = True,
            doc = "The script that applies the patch, which the test does not read: a change to it selects the test.",
        ),
        "data": attr.label_list(
            allow_files = True,
            doc = "More files the test holds: the repository's pins (//:bazel_pins), as every test does, so a new Bazel runs it again.",
        ),
        "_go_context_data": attr.label(default = Label("@rules_go//:go_context_data")),
    },
    test = True,
    doc = "A control patch applied to a copy of the Go package it mutates, and the copy compiled.",
)

def go_control_test(name, library, patch, driver, **kwargs):
    """The build check `name` of the control patch `patch` of `driver` on `library`.

    Small, since its run prints one line, and visible to //scripts:e2e_control_patches, which holds
    every control patch to one such check."""
    _go_control_test(
        name = name,
        library = library,
        patch = patch,
        driver = driver,
        data = ["//:bazel_pins"],
        size = "small",
        visibility = ["//scripts:__pkg__"],
        **kwargs
    )

def _control_patch_impl(ctx):
    return [DefaultInfo(files = depset([ctx.file.patch])), ControlPatchInfo(patch = ctx.file.patch)]

_control_patch = rule(
    _control_patch_impl,
    attrs = {
        "patch": attr.label(mandatory = True, allow_single_file = [".patch"], doc = "The patch the test's apply step reads."),
        "test": attr.label(mandatory = True, doc = "The ts_control_test whose apply step reads it."),
    },
    doc = "The control patch a ts_control_test applies, for the inventory, which reads no test's script.",
)

def ts_control_test(name, patch, driver, command, data, checks = "", **kwargs):
    """A TypeScript control: its patch applied to a bun_script_test's copy, and the mutant checked.

    The test's copy holds contracts' generated API modules (API_GENERATED, its overlay), and its
    `before` script applies the patch with `patch --batch --forward --fuzz=0 -p1`, failing with the
    control's name where it does not apply.
    The apply line and the `name`_patch target, which the inventory reads, are both written from
    the one `patch` here, so a test cannot carry a patch the inventory counts and apply another.

    Args:
      name: the test's name; `name`_patch names the patch its apply step reads.
      patch: the control's patch, a file of this package named by its path from the package.
      driver: the script that applies the patch, which the test does not read: a change to it
        selects the test.
      command: the last check, run in `directory`, as bun_script_test's command.
      data: the files the checks read.
      checks: more of the `before` script, run after the apply.
      **kwargs: the rest of bun_script_test's attributes, `directory` among them.
    """
    if patch.startswith("//") or patch.startswith(":") or ":" in patch:
        fail("ts_control_test %s: patch %s must be a file of this package, named by its path from it" % (name, patch))
    bun_script_test(
        name = name,
        before = """patch --batch --forward --fuzz=0 -p1 < {path} ||
  {{ echo 'control {control}: the patch does not apply' >&2; exit 1; }}
""".format(path = native.package_name() + "/" + patch, control = patch.split("/")[-1].removesuffix(".patch")) + checks,
        overlay = API_GENERATED,
        command = command,
        data = [driver, patch] + data,
        **kwargs
    )
    _control_patch(
        name = name + "_patch",
        patch = patch,
        test = ":" + name,
        testonly = True,
        visibility = ["//scripts:__pkg__"],
    )

def _control_inventory_test_impl(ctx):
    roots = ctx.attr.roots
    held = sorted([f.short_path for f in ctx.files.patches])
    covered = {}
    problems = []
    for control in ctx.attr.controls:
        if ControlPatchInfo not in control:
            problems.append("%s names no patch its apply step reads: list a go_control_test, or the _patch target of a ts_control_test" % control.label)
            continue
        covered.setdefault(control[ControlPatchInfo].patch.short_path, []).append(str(control.label))
    for path, controls in sorted(covered.items()):
        if len(controls) > 1:
            problems.append("%s: %d control tests apply it (%s); one does" % (path, len(controls), ", ".join(controls)))
    for path in held:
        if path in covered and path in ctx.attr.excluded:
            problems.append("%s: a control test applies it, and excluded names it too" % path)
        elif path not in covered and path not in ctx.attr.excluded:
            problems.append("%s: no control test applies and compiles it; add one beside the package it mutates (scripts/e2e/docs/control-patches.md), or name it in excluded with the reason no driver builds it from this tree" % path)
    for path in sorted(covered.keys()):
        if path not in held:
            problems.append("%s: a control test applies it, and the patches glob does not hold it" % path)
    for path in sorted(ctx.attr.excluded.keys()):
        if path not in held:
            problems.append("%s: excluded names it, and no such patch is under %s" % (path, ", ".join(roots)))
    if not held:
        problems.append("UNKNOWN: no patch found under %s, so no patch was checked" % ", ".join(roots))
    if problems:
        body = "".join(["echo %s >&2\n" % _quote(problem) for problem in problems]) + "exit 1\n"
    else:
        body = "echo %s\n" % _quote("%d control patches under %s: %d applied and built by a control test each, %d excluded with a reason" % (len(held), ", ".join(roots), len(covered), len(ctx.attr.excluded)))
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(script, "#!/usr/bin/env bash\n" + body, is_executable = True)
    return [DefaultInfo(executable = script)]

def _quote(text):
    return "'" + text.replace("'", "'\\''") + "'"

control_inventory_test = rule(
    _control_inventory_test_impl,
    attrs = {
        "controls": attr.label_list(doc = "Every control: each go_control_test, and the _patch target of each ts_control_test, which name the patch their apply step reads (ControlPatchInfo)."),
        "patches": attr.label_list(allow_files = [".patch"], doc = "Every patch under roots."),
        "roots": attr.string_list(mandatory = True, doc = "The directories, from the repository root and ending in /, that hold control patches."),
        "excluded": attr.string_dict(doc = "Each patch under roots that no control test applies: its path, to the reason."),
    },
    test = True,
    doc = "Every patch under roots has one control test, or a reason it has none.",
)
