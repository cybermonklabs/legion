"""Configured binding evidence, never a check catalog or selector.

consumer-bindings.v1.json contains the seven payload records and the actual
configured tool/runtime nodes visited by the aspect. A legacy payload has
native=false and no invented roles. The pin rule writes its own record with
quality_binding from defs.bzl; the aspect never visits that rule.

Native rule integrations supply QualityCheckInfo.tools with quality_tool, use
those same Files in their commands and inputs, and retain their configured
label attributes. Each role records its executable label/File, ownership kind,
resolution label/File, runtime Files and runtime target edges. The serializer
also records the matching configured attributes, configuration-bearing output
root, command, standard-tool argv, fixed/private environment and input closure.
A provider or an inventory entry without its executable dependency cannot pass.

Language-owned executable integrations also publish their actual executable
through tool_attributes.native_tools and the pin rule's additional_tools
argument. In particular, a native Biome role must match expected_tools.biome;
a filename alone cannot establish package ownership. Missing native roles
remain refusals until their real configured targets exist.
"""

load(":defs.bzl", "QualityCheckInfo", "quality_binding", "quality_configuration")

_ConfiguredConsumerBindingInfo = provider(fields = ["record", "inputs", "nodes"])

# Follow executable/helper/runtime attributes, not unrelated product source deps.
# Their DefaultInfo runfiles and the provider's inputs retain the complete Files.
_TRAVERSED_ATTRIBUTES = ["tool", "tools", "resolution", "resolutions", "runtime", "runner", "helpers", "go_root", "bun", "bun_install", "markdown_reader", "biome_native", "js_runtime_bin", "js_runtime_lib", "js_runtime_files", "_go", "_shell", "_posix_files"]

def _configured_consumer_impl(target, ctx):
    dependencies = []
    if ctx.rule:
        for name in _TRAVERSED_ATTRIBUTES:
            value = getattr(ctx.rule.attr, name, None)
            values = value if type(value) == "list" else value.keys() if type(value) == "dict" else [value]
            dependencies.extend([dep for dep in values if type(dep) == "Target" and _ConfiguredConsumerBindingInfo in dep])
    native = QualityCheckInfo in target
    info = target[QualityCheckInfo] if native else None
    configuration = quality_configuration(ctx, info.platform if native else "")
    record = quality_binding(target.label, info, configuration, ctx.rule.attr) if native else {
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
    return [_ConfiguredConsumerBindingInfo(
        record = record,
        inputs = info.inputs if native else depset(),
        nodes = depset([node], transitive = [dep[_ConfiguredConsumerBindingInfo].nodes for dep in dependencies]),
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
    inputs = depset(transitive = [binding.inputs for binding in bindings])
    ctx.actions.write(output, json.encode_indent({
        "schema": "legion.consumer-bindings.v1",
        "schema_version": 1,
        "origin": "configured_aspect",
        "targets": [binding.record for binding in bindings],
        "graph": [json.decode(node) for node in sorted(nodes.to_list())],
    }, indent = "  ") + "\n")
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output], transitive_files = inputs))]

consumer_bindings = rule(
    implementation = _consumer_bindings_impl,
    attrs = {"consumers": attr.label_list(mandatory = True, aspects = [configured_consumer_bindings])},
    doc = "Binding evidence for the named payload identities; missing native providers remain refusals.",
)
