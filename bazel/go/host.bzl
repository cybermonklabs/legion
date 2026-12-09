"""Configured descriptions of commands that compile checkout Go sources.

The constructors below use one value for execution and inventory. The private rule has no
outputs: holding a description is not compilation or execution. bazel-tags reads its configured
attribute through the executing test's configured input edge.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/fetch:defs.bzl", "fetch_marker")
load("//bazel/sh:defs.bzl", "harness_test", "step_test")

HostGoInfo = provider(fields = {"command": "The configured execution description."})

def _host_go_compile_impl(ctx):
    return [HostGoInfo(command = json.decode(ctx.attr.host_go)), DefaultInfo()]

_host_go_compile = rule(
    implementation = _host_go_compile_impl,
    attrs = {"host_go": attr.string(mandatory = True)},
)

def host_go_commands(name, command, holder):
    """A configured command description, held directly by the executing test `holder`."""
    # Markers must exist at loading time, before configured descriptions can be queried.
    # Refuse a missing committed membership rather than silently omitting a runtime fetcher.
    if not fetch_marker(holder):
        fail("%s: a host-Go execution needs its own bazel/fetch/targets.json marker" % holder)
    _host_go_compile(
        name = name,
        host_go = json.encode(command),
        testonly = True,
        visibility = ["//visibility:private"],
    )

def _description(holder, command):
    description = holder + "_host_go"
    host_go_commands(name = description, holder = holder, command = command)
    return [":" + description]

def go_vet(name, packages, directory = None, goos = "", goarch = "", flags = [], tag_lines = [], data = [], **kwargs):
    """A step_test whose vet argv and compile description have the same inputs.

    tag_lines is the argv of a generator printing one additional Go flag per line.
    All remaining step_test attributes, including its tools and timeout, pass through unchanged.
    """
    directory = native.package_name() if directory == None else directory
    environment = (["GOOS=" + goos] if goos else []) + (["GOARCH=" + goarch] if goarch else [])
    recipe = dict(directory = directory, env = environment, argv = ["vet"] + flags + packages, tag_lines = tag_lines)
    command = (["env"] + environment if environment else []) + ["go", "vet"] + flags + packages
    if tag_lines:
        # Keep the existing step_test/tool quoting and the Darwin loop's failure semantics.
        prefix = " ".join(environment) + " " if environment else ""
        command = [
            "bash",
            "-eo",
            "pipefail",
            "-c",
            "flags=$$(" + " ".join([shell.quote(word) for word in tag_lines]) + "); " +
            "while IFS= read -r flag; do echo \"Vetting for " + goos + " with $$flag\"; " +
            prefix + "go vet \"$$flag\" " + " ".join([shell.quote(word) for word in flags + packages]) + "; done <<< \"$$flags\"",
        ]
    step_test(
        name = name,
        command = command,
        directory = directory,
        data = data + _description(name, recipe),
        **kwargs
    )

def host_go_harness(name, src, args = [], data = [], **kwargs):
    """A harness whose -list mode lists files only after its actual build preparation.

    The same src and args serve execution and listing; neither packages nor server variants
    are restated in an inventory. The harness keeps its no-argument interface.
    """
    path = native.package_name() + "/" + src
    recipe = dict(directory = ".", list_command = ["bash", path, "-list"] + args)
    harness_test(
        name = name,
        src = src,
        args = args,
        data = data + _description(name, recipe),
        **kwargs
    )
