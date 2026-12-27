"""The platform-selected Bash bootstrap and its declared runfiles."""

def shell_runtime_data(data):
    """Add the shared entry runtime once, including when a macro receives a select."""
    if type(data) == "tuple":
        data = list(data)
    if type(data) == "list" and Label("//bazel/sh:runtime") in [native.package_relative_label(entry) for entry in data]:
        return data
    return data + ["//bazel/sh:runtime"]

def _runfiles_path(ctx, file):
    if file.short_path.startswith("../"):
        return file.short_path[3:]
    return ctx.workspace_name + "/" + file.short_path

def _bash_runtime_impl(ctx):
    bootstrap = ctx.actions.declare_file(ctx.label.name + ".sh")
    files = [bootstrap]
    runfiles = ctx.runfiles()
    if ctx.attr.bash:
        bash = ctx.file.bash
        link = ctx.actions.declare_file(ctx.label.name + "/bin/bash")
        ctx.actions.symlink(output = link, target_file = bash)
        files.append(link)
        ctx.actions.write(bootstrap, """legion_bash="$legion_runfiles/{bash}"
legion_bash_path="$legion_runfiles/{bin}"
if [ ! -x "$legion_bash" ]; then
  printf '%s\\n' "Bash runtime: missing declared interpreter $legion_bash" >&2
  exit 2
fi
if [ ! -x "$legion_bash_path/bash" ]; then
  printf '%s\\n' "Bash runtime: missing declared interpreter $legion_bash_path/bash" >&2
  exit 2
fi
case ${{PATH:-}} in
  "$legion_bash_path:"*) ;;
  *) PATH="$legion_bash_path:${{PATH:-}}" ;;
esac
export PATH
legion_bash_bootstrap() {{
  if [ -z "${{BASH_VERSION:-}}" ] || [ ! "${{BASH:-}}" -ef "$legion_bash" ]; then
    exec "$legion_bash" "$0" "$@"
  fi
}}
""".format(bash = _runfiles_path(ctx, bash), bin = _runfiles_path(ctx, link).rsplit("/", 1)[0]))
        runfiles = runfiles.merge(ctx.attr.bash[DefaultInfo].default_runfiles)
    else:
        ctx.actions.write(bootstrap, """legion_bash_path=
legion_bash_bootstrap() {
  if [ -z "${BASH_VERSION:-}" ] || [ "${BASH##*/}" = sh ]; then
    exec bash "$0" "$@"
  fi
}
""")
    return [DefaultInfo(files = depset([bootstrap]), runfiles = runfiles.merge(ctx.runfiles(files = files)))]

bash_runtime = rule(
    implementation = _bash_runtime_impl,
    attrs = {"bash": attr.label(allow_single_file = True)},
    doc = "A POSIX-sourceable bootstrap that selects the declared Bash on Linux and the existing Bash elsewhere.",
)
