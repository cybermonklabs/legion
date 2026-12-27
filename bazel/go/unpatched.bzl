"""unpatched_tool, a tool of a control's build made without the control's patch."""

def _unpatched_impl(_settings, _attr):
    return {
        "//bazel/control:library": "",
        "//bazel/control:patch": "//bazel/control:no_patch",
    }

_unpatched = transition(
    implementation = _unpatched_impl,
    inputs = [],
    outputs = ["//bazel/control:library", "//bazel/control:patch"],
)

def _unpatched_tool_impl(ctx):
    tool = ctx.attr.tool[0][DefaultInfo]
    executable = None
    runfiles = tool.default_runfiles
    if tool.files_to_run.executable:
        executable = ctx.actions.declare_file("%s/%s" % (ctx.label.name, tool.files_to_run.executable.basename))
        ctx.actions.symlink(output = executable, target_file = tool.files_to_run.executable, is_executable = True)
        runfiles = runfiles.merge(ctx.runfiles([executable]))
    return [DefaultInfo(files = tool.files, runfiles = runfiles, executable = executable)]

unpatched_tool = rule(
    implementation = _unpatched_tool_impl,
    attrs = {
        "tool": attr.label(mandatory = True, cfg = _unpatched),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
    doc = "`tool` with //bazel/control:library and //bazel/control:patch at their defaults, and every other setting as the control's build has it. Its executable is a symlink, since Bazel refuses one that another target declares.",
)
