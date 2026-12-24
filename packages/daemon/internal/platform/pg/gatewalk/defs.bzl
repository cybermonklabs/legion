def _receipt_impl(ctx):
    required = []
    for target in ctx.attr.required:
        files = target[OutputGroupInfo]._validation.to_list()
        if not files:
            fail("%s did not produce a Go validation" % target.label)
        required.extend(files)
    if not ctx.files.module:
        fail("the daemon has no Go validations")
    receipt = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.run_shell(
        inputs = depset(ctx.files.module + required),
        outputs = [receipt],
        tools = [ctx.executable._nogo],
        arguments = [receipt.path, ctx.executable._nogo.path],
        command = """
set -euo pipefail
if ! "$2" -list_analyzers | grep -Fx pggatewalk >/dev/null; then
  echo 'the Go validation tool does not register pggatewalk' >&2
  exit 1
fi
printf 'pg gate census validated\\n' > "$1"
""",
        mnemonic = "PgGateWalkReceipt",
    )
    return [DefaultInfo(files = depset([receipt]))]

gate_walk_receipt = rule(
    implementation = _receipt_impl,
    attrs = {
        "module": attr.label(mandatory = True),
        "required": attr.label_list(mandatory = True),
        "_nogo": attr.label(default = Label("//bazel/go:nogo"), cfg = "exec", executable = True),
    },
)
