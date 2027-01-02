"""Generate the broker reference from the Go packages that implement it."""

load("@rules_go//go:def.bzl", "GoArchive")

_ENVOY = "packages/envoy/"

def _broker_sources(ctx):
    return depset(ctx.files.srcs + [
        source
        for dep in ctx.attr.deps
        for pkg in dep[GoArchive].transitive.to_list()
        if not pkg.label.workspace_name
        for source in pkg.srcs
        if source.is_source and source.path.startswith(_ENVOY) and source.extension == "go" and not source.basename.endswith("_test.go")
    ])

def _cipher_reference_impl(ctx):
    sources = _broker_sources(ctx)
    manifest = ctx.actions.declare_file(ctx.label.name + ".inputs")
    ctx.actions.write(manifest, "\n".join(sorted([source.path for source in sources.to_list()])) + "\n")
    out = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        inputs = depset([manifest], transitive = [sources]),
        outputs = [out],
        tools = [ctx.attr._refgen[DefaultInfo].files_to_run],
        arguments = [ctx.executable._refgen.path, out.path, manifest.path],
        command = """set -eu
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
while IFS= read -r source; do
    mkdir -p "$root/${source%/*}"
    ln -s "$PWD/$source" "$root/$source"
done < "$3"
"$1" "$root" "$2"
""",
        mnemonic = "CipherReference",
        progress_message = "Generating the broker reference",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

_SOURCE_ATTRS = {
    "deps": attr.label_list(mandatory = True, providers = [GoArchive], doc = "Go commands whose first-party packages refgen parses."),
    "srcs": attr.label_list(allow_files = [".go"], doc = "Non-test Go files read outside the commands' compile graph."),
}

cipher_reference = rule(
    implementation = _cipher_reference_impl,
    attrs = dict(_SOURCE_ATTRS, _refgen = attr.label(
        default = "//packages/envoy/cmd/cipher-refgen",
        cfg = "exec",
        executable = True,
    )),
)

def _cipher_refusals_test_impl(ctx):
    root = ctx.label.name + "_root"
    refgen = ctx.executable._refgen
    runner = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(runner, """#!/usr/bin/env bash
set -eu
want="$TEST_SRCDIR/{workspace}/{want}"
got="$TEST_TMPDIR/refusals.json"
"$TEST_SRCDIR/{workspace}/{refgen}" --refusals "$TEST_SRCDIR/{root}" >"$got"
"$TEST_SRCDIR/{workspace}/{refgen}" "$TEST_SRCDIR/{root}" "$TEST_TMPDIR/pages"
for page in "$TEST_TMPDIR"/pages/*; do
    echo "PAGE-BEGIN ${{page##*/}}"
    gzip -9c <"$page" | base64 -w 200
    echo PAGE-END
done
exit 1
if ! cmp -s "$want" "$got"; then
    echo "{want} is not what cipher-refgen prints for the broker's source:" >&2
    diff -u "$want" "$got" >&2 || true
    echo "Regenerate it: cd packages/envoy && go run ./cmd/cipher-refgen --refusals ../.. >cmd/cipher-refgen/testdata/refusals.json" >&2
    exit 1
fi
""".format(workspace = ctx.workspace_name, want = ctx.file.refusals.short_path, refgen = refgen.short_path, root = root), is_executable = True)
    return [DefaultInfo(
        executable = runner,
        runfiles = ctx.runfiles(
            files = [refgen, ctx.file.refusals],
            root_symlinks = {root + "/" + source.path: source for source in _broker_sources(ctx).to_list()},
        ).merge(ctx.attr._refgen[DefaultInfo].default_runfiles),
    )]

cipher_refusals_test = rule(
    implementation = _cipher_refusals_test_impl,
    doc = "Compare a committed refusal inventory with what refgen prints for the broker's source.",
    attrs = dict(_SOURCE_ATTRS, refusals = attr.label(mandatory = True, allow_single_file = [".json"]), _refgen = attr.label(
        default = "//packages/envoy/cmd/cipher-refgen",
        cfg = "target",
        executable = True,
    )),
    test = True,
)
