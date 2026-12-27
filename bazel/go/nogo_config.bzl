"""The config of //bazel/go:nogo.

This file loads nothing. Bazel counts every file that a rule's own file loads as part of the rule, and
//bazel/go:nogo checks the Go packages, so an edit of a file loaded here would select all of them.
"""

_SOURCE = "^(bazel-out/[^/]+/bin/(.+/)?[^/]+_control_sources\\.patched/)?"

_ENVOY_FILES = {_SOURCE + "packages/envoy/": "packages/envoy, the module whose code rules these are"}
_ENVOY_OTHER_MODULES = {_SOURCE + "packages/envoy/infra/": "packages/envoy/infra, a Go module of its own"}

def _nogo_config_impl(ctx):
    config = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(config, json.encode_indent({
        name: {
            "exclude_files": _ENVOY_OTHER_MODULES,
            "only_files": _ENVOY_FILES,
        }
        for name in ctx.attr.envoy
    }))
    return [DefaultInfo(files = depset([config]))]

nogo_config = rule(
    implementation = _nogo_config_impl,
    attrs = {
        "envoy": attr.string_list(mandatory = True, doc = "The names of packages/envoy's code-rule analyzers."),
    },
    doc = "The config of //bazel/go:nogo: each code rule of packages/envoy reports in that module's files alone, in the source tree and in the copy that a control patches (control_sources, bazel/control/defs.bzl), whatever configuration directory holds the copy.",
)
