"""Configured binding evidence, never a check catalog or selector.

consumer-bindings.v1.json contains the eight payload records and the actual
configured tool/runtime nodes visited by the aspect. A legacy payload has
native=false and no invented roles. The pin rule writes its own record with
quality_binding from defs.bzl; the aspect never visits that rule.

Native rule integrations supply QualityCheckInfo.tools with quality_tool, use
those same Files in their commands and inputs, and retain their configured
label attributes. Each role records its executable label/File, ownership kind,
resolution label/File, runtime Files and runtime target edges. The serializer
also records the matching configured attributes, configuration-bearing output
root, command, the adapter's described tool commands, fixed/private
environment and input closure.

The aspect adds what Bazel itself reports for each native payload: every
action the target registered (target.actions), with its mnemonic, argv, fixed
environment, inputs, outputs and, for a file write or template, its content;
and the test's runfiles. The pin policy requires exactly one action whose argv
is the provider's command, compares its environment and input closure with the
provider's, and reads each tool's input and use from that action, its argv and
the generated script/spec it consumes. A provider without that action, or
whose action the test never runs, cannot pass. The tie ends at the Bazel
action: whether an adapter honours the spec it reads is shown by its real spawn
and the wrong-tool plants, never by this metadata.

Language-owned executable integrations also publish their actual executable
through tool_attributes.native_tools and the pin rule's additional_tools
argument. In particular, a native Biome role must match expected_tools.biome;
a filename alone cannot establish package ownership. Missing native roles
remain refusals until their real configured targets exist.
"""

load(":defs.bzl", "QualityCheckInfo", "quality_binding", "quality_configuration")

_ConfiguredConsumerBindingInfo = provider(fields = ["record", "tool_files", "nodes"])

# Follow executable/helper/runtime attributes, not unrelated product source deps.
# The record keeps each payload's complete input closure as paths; tool_files holds
# only each role's executable, resolution and runtime Files.
_TRAVERSED_ATTRIBUTES = ["tool", "tools", "resolution", "resolutions", "runtime", "runner", "helpers", "go_root", "bun", "bun_install", "markdown_reader", "biome_native", "js_runtime_bin", "js_runtime_lib", "js_runtime_files", "_go", "_shell", "_posix_files"]

# Bazel documents an action's content for file writes and template expansions.
_CONTENT_MNEMONICS = ["FileWrite", "TemplateExpand"]

def _registered_action(action):
    """One action as Bazel registered it, never as a provider describes it."""
    return {
        "mnemonic": action.mnemonic,
        "argv": action.argv,
        "env": action.env,
        "inputs": sorted([file.path for file in action.inputs.to_list()]),
        "outputs": sorted([file.path for file in action.outputs.to_list()]),
        "content": action.content if action.mnemonic in _CONTENT_MNEMONICS else None,
    }

def _configured_consumer_impl(target, ctx):
    dependencies = []
    file_nodes = []
    if ctx.rule:
        for name in _TRAVERSED_ATTRIBUTES:
            value = getattr(ctx.rule.attr, name, None)
            values = value if type(value) == "list" else value.keys() if type(value) == "dict" else [value]
            for dep in values:
                if type(dep) != "Target":
                    continue
                if _ConfiguredConsumerBindingInfo in dep:
                    dependencies.append(dep)
                else:
                    # Bazel applies no aspect to a source file target (an exported file such as
                    # @bun//:bun): this aspect runs on every rule target an edge reaches, so the
                    # configured edge that reaches a file records the file's node.
                    file_nodes.append(json.encode({
                        "label": str(dep.label),
                        "files": sorted([file.path for file in dep[DefaultInfo].files.to_list()]),
                    }))
    native = QualityCheckInfo in target
    info = target[QualityCheckInfo] if native else None
    configuration = quality_configuration(ctx, info.platform if native else "")
    record = quality_binding(target.label, info, configuration, ctx.rule.attr) | {
        "actions": [_registered_action(action) for action in target.actions],
        "runfiles": sorted([file.path for file in target[DefaultInfo].default_runfiles.files.to_list()]),
    } if native else {
        "target": str(target.label),
        "configuration": configuration,
        "native": False,
        "rule_kind": ctx.rule.kind if ctx.rule else "source_file",
        "reason": "incomplete graph: configured payload has no native QualityCheckInfo",
    }
    node = json.encode({
        "label": str(target.label),
        "files": sorted([file.path for file in target[DefaultInfo].files.to_list()]),
    })
    roles = info.tools.values() if native else []
    return [_ConfiguredConsumerBindingInfo(
        record = record,
        tool_files = depset(
            [tool.file for tool in roles] + [tool.resolution for tool in roles if tool.resolution],
            transitive = [tool.runtime for tool in roles],
        ),
        nodes = depset([node] + file_nodes, transitive = [dep[_ConfiguredConsumerBindingInfo].nodes for dep in dependencies]),
    )]

configured_consumer_bindings = aspect(
    implementation = _configured_consumer_impl,
    attr_aspects = _TRAVERSED_ATTRIBUTES,
    doc = "Observe configured native payload/tool/runtime edges without executing a payload verdict.",
)

def _consumer_bindings_impl(ctx):
    output = ctx.actions.declare_file("consumer-bindings.v1.json")
    bindings = [target[_ConfiguredConsumerBindingInfo] for target in ctx.attr.consumers]
    nodes = depset(transitive = [binding.nodes for binding in bindings])
    tool_files = depset(transitive = [binding.tool_files for binding in bindings])
    ctx.actions.write(output, json.encode_indent({
        "schema": "legion.consumer-bindings.v1",
        "schema_version": 1,
        "origin": "configured_aspect",
        "targets": [binding.record for binding in bindings],
        "graph": [json.decode(node) for node in sorted(nodes.to_list())],
    }, indent = "  ") + "\n")

    # The pin action reads only this document. Its runfiles add each role's tool Files, never a
    # payload's projections or sources, so a tool change still re-runs that action.
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output], transitive_files = tool_files))]

consumer_bindings = rule(
    implementation = _consumer_bindings_impl,
    attrs = {"consumers": attr.label_list(mandatory = True, aspects = [configured_consumer_bindings])},
    doc = "Binding evidence for the named payload identities; missing native providers remain refusals.",
)
