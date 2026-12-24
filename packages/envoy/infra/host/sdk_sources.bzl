def _sdk_sources_impl(ctx):
    cli = ctx.file._cli
    provider = ctx.executable.provider
    outputs = ctx.outputs.outs
    args = ctx.actions.args()
    args.add(cli)
    args.add(provider)
    args.add(ctx.file._jq)
    args.add_all(outputs)
    ctx.actions.run_shell(
        inputs = depset([cli, ctx.file._jq], transitive = [ctx.attr._cli[DefaultInfo].data_runfiles.files]),
        tools = [ctx.attr.provider[DefaultInfo].files_to_run],
        outputs = outputs,
        arguments = [args],
        command = """set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cli="./$1"
provider="./$2"
jq="./$3"
shift 3
pulumi() {
    HOME="$work" PULUMI_HOME="$work" PULUMI_SKIP_UPDATE_CHECK=true \\
    PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true PULUMI_DISABLE_REGISTRY_RESOLVE=true \\
    PULUMI_IGNORE_AMBIENT_PLUGINS=true GOWORK=off "$cli" "$@"
}
# Match the SDK mode used by `pulumi package add`, without its Go module linking step.
pulumi package get-schema "$provider" | "$jq" -e '.supportPack = true' > "$work/schema.json"
pulumi package gen-sdk "$work/schema.json" --language go --out "$work/sdk"
for out; do
    cp "$work/sdk/go/envoyinfra/${out#*/sdk_generated/}" "$out"
done
""",
        mnemonic = "PulumiGoSDK",
    )
    return [DefaultInfo(files = depset(outputs))]

sdk_sources = rule(
    implementation = _sdk_sources_impl,
    attrs = {
        "outs": attr.output_list(mandatory = True),
        "provider": attr.label(executable = True, cfg = "exec", mandatory = True),
        "_cli": attr.label(default = "//bazel/tools:pulumi", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
    },
)
