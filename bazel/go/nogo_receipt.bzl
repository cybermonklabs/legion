def _receipt_impl(ctx):
    required = []
    for target in ctx.attr.required:
        files = [f for f in target[OutputGroupInfo]._validation.to_list() if f.owner == target.label]
        if not files:
            fail("%s did not produce a Go validation" % target.label)
        required.extend(files)
    if not ctx.files.module:
        fail("%s has no Go validations" % ctx.attr.module.label)
    receipt = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.run_shell(
        inputs = depset(ctx.files.module + required),
        outputs = [receipt],
        tools = [ctx.executable._nogo],
        arguments = [receipt.path, ctx.executable._nogo.path, ctx.attr.analyzer] + sorted([target.label.package for target in ctx.attr.required]),
        command = """
set -euo pipefail
receipt=$1 nogo=$2 analyzer=$3
shift 3
if ! "$nogo" -list_analyzers | grep -Fx "$analyzer" >/dev/null; then
  echo "the Go validation tool does not register $analyzer" >&2
  exit 1
fi
{ printf '%s validated\\n' "$analyzer"; printf '%s\\n' "$@"; } > "$receipt"
""",
        mnemonic = "NogoReceipt",
    )
    return [DefaultInfo(files = depset([receipt]))]

nogo_receipt = rule(
    implementation = _receipt_impl,
    attrs = {
        "analyzer": attr.string(mandatory = True),
        "module": attr.label(mandatory = True),
        "required": attr.label_list(mandatory = True),
        "_nogo": attr.label(default = Label("//bazel/go:nogo"), cfg = "exec", executable = True),
    },
)
