"""azure_venv: the worker image's azure-cli, as one layer.

azure_venv(name, requirements, wheels, uv, wrapper) runs azure-venv.sh, with the bsdtar of
tar.bzl's toolchain, the `uv` binary and the CPython of the target's Python toolchain: it installs
`wheels`, every wheel the hashed lock `requirements` names, into a relocatable virtual environment
on that CPython, and writes `<name>.tar.gz`, the layer of /opt/azure-cli with `wrapper` as
/opt/azure-cli/bin/az, and the two licence files the notices read, as the output groups
`azure_cli_license` and `python_license`. The action reads no network.
"""

_TAR = "@tar.bzl//tar/toolchain:type"
_PYTHON = "@rules_python//python:toolchain_type"

def _azure_venv_impl(ctx):
    bsdtar = ctx.toolchains[_TAR]
    runtime = ctx.toolchains[_PYTHON].py3_runtime
    info = runtime.interpreter_version_info
    if not getattr(info, "micro", None):
        fail("azure_venv %s: the Python toolchain's runtime names no micro version, which the CPython's directory names" % ctx.label)
    version = "%s.%s.%s" % (info.major, info.minor, info.micro)

    # Each file of the CPython, at its path in the toolchain repository's tree.
    runtime_lines = []
    for file in runtime.files.to_list():
        root = file.owner.workspace_root + "/"
        if not file.path.startswith(root):
            fail("azure_venv %s: %s is not under its repository's root %s" % (ctx.label, file.path, root))
        runtime_lines.append("%s\t%s\n" % (file.path, file.path[len(root):]))
    runtime_manifest = ctx.actions.declare_file(ctx.label.name + ".runtime.tsv")
    ctx.actions.write(runtime_manifest, "".join(runtime_lines))

    wheels = [file for target in ctx.attr.wheels for file in target[DefaultInfo].files.to_list()]
    others = [file.path for file in wheels if not file.basename.endswith(".whl")]
    if others:
        fail("azure_venv %s: wheels holds files that are no wheel: %s" % (ctx.label, others))
    wheels_list = ctx.actions.declare_file(ctx.label.name + ".wheels")
    ctx.actions.write(wheels_list, "".join([file.path + "\n" for file in wheels]))

    layer = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    azure_cli_license = ctx.actions.declare_file(ctx.label.name + ".LICENSE.txt")
    python_license = ctx.actions.declare_file(ctx.label.name + ".python-LICENSE.txt")
    ctx.actions.run_shell(
        command = 'bash "$@"',
        arguments = [
            ctx.file._script.path,
            bsdtar.tarinfo.binary.path,
            ctx.executable.uv.path,
            version,
            runtime_manifest.path,
            ctx.file.requirements.path,
            wheels_list.path,
            ctx.file.wrapper.path,
            layer.path,
            azure_cli_license.path,
            python_license.path,
        ],
        inputs = depset(
            [ctx.file._script, runtime_manifest, ctx.file.requirements, wheels_list, ctx.file.wrapper] + wheels,
            transitive = [runtime.files],
        ),
        tools = depset([ctx.executable.uv], transitive = [bsdtar.default.files]),
        outputs = [layer, azure_cli_license, python_license],
        env = bsdtar.tarinfo.default_env | {"PATH": "/usr/bin:/bin"},
        mnemonic = "AzureVenv",
        progress_message = "Installing azure-cli for %{label}",
    )
    return [
        DefaultInfo(files = depset([layer])),
        OutputGroupInfo(
            azure_cli_license = depset([azure_cli_license]),
            python_license = depset([python_license]),
        ),
    ]

azure_venv = rule(
    implementation = _azure_venv_impl,
    attrs = {
        "requirements": attr.label(mandatory = True, allow_single_file = True, doc = "The hashed lock: every requirement pinned, with the hash of each of its files."),
        "uv": attr.label(mandatory = True, allow_single_file = True, executable = True, cfg = "exec", doc = "The uv that makes the environment and installs into it."),
        "wheels": attr.label_list(mandatory = True, allow_empty = False, doc = "A wheel of each requirement of the lock."),
        "wrapper": attr.label(mandatory = True, allow_single_file = True, doc = "/opt/azure-cli/bin/az, which runs the environment's az."),
        "_script": attr.label(default = Label(":azure-venv.sh"), allow_single_file = True),
    },
    toolchains = [_TAR, _PYTHON],
    doc = "The layer of /opt/azure-cli, installed from the lock's wheels with no network.",
)
