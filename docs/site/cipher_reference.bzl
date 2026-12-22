"""Generate the broker reference from the Go packages that implement it."""

load("@rules_go//go:def.bzl", "GoArchive")

_ENVOY = "packages/envoy/"


def _cipher_reference_impl(ctx):
    sources = depset(ctx.files.srcs + [
        source
        for dep in ctx.attr.deps
        for pkg in dep[GoArchive].transitive.to_list()
        if not pkg.label.workspace_name
        for source in pkg.srcs
        if source.is_source and source.path.startswith(_ENVOY) and source.extension == "go" and not source.basename.endswith("_test.go")
    ])
    manifest = ctx.actions.declare_file(ctx.label.name + ".inputs")
    ctx.actions.write(manifest, "\n".join(sorted([source.path for source in sources.to_list()])) + "\n")
    out = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        inputs = depset([manifest], transitive = [sources]),
        outputs = [out],
        tools = [ctx.attr._refgen[DefaultInfo].files_to_run],
        arguments = [ctx.executable._refgen.path, out.path, manifest.path],
        # Refgen discovers files by walking directories. Give it only declared sources even
        # when Bazel executes the action without a sandbox.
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

cipher_reference = rule(
    implementation = _cipher_reference_impl,
    attrs = {
        "deps": attr.label_list(mandatory = True, providers = [GoArchive], doc = "Go commands whose first-party packages refgen parses."),
        "srcs": attr.label_list(allow_files = [".go"], doc = "Non-test Go files read outside the commands' compile graph."),
        "_refgen": attr.label(
            default = "//packages/envoy/cmd/cipher-refgen",
            cfg = "exec",
            executable = True,
        ),
    },
)
