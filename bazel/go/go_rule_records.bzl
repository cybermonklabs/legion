"""go_rule_records: the go_binary and go_library rules of a package, as Bazel evaluated them.

all_files() (bazel/go/defs.bzl) declares a package's go_rule_records once. It is a finalizer, so it
reads each rule of the package after every macro of the BUILD file has run
(native.existing_rules), testonly ones left out: each go_binary with its x_defs and its embed, and
each go_library with its importpath. It writes <name>.jsonl, one rule a line in the form
`bazel query --output=streamed_jsonproto` prints it, which bazel/bazel_patterns.py's RuleGraph
reads: the rule's class, those attributes, and a go_binary's embed as its inputs. An x_defs that a
select() gives is written as configurable, with no value.

The records come from loading this repository's packages alone. A query or an aspect over the
go_binary targets would also load or analyze each package of another repository they depend on,
which fetches every Go module they build with.

//:go_rule_records_tree holds the records of every package (workspace_sources, kind go_rules).
"""

_KINDS = ("go_binary", "go_library")

def _label(value):
    label = native.package_relative_label(value)
    if label.workspace_name:
        return str(label)
    return "//%s:%s" % (label.package, label.name)

def _record(rule):
    attributes = []
    inputs = []
    if rule["kind"] == "go_library":
        attributes.append({"name": "importpath", "stringValue": rule.get("importpath") or ""})
    else:
        x_defs = rule.get("x_defs") or {}
        if type(x_defs) == "dict":
            attributes.append({
                "name": "x_defs",
                "stringDictValue": [{"key": key, "value": x_defs[key]} for key in sorted(x_defs)],
            })
        else:
            attributes.append({"name": "x_defs", "configurable": True})
        embed = rule.get("embed") or []
        if type(embed) in ("list", "tuple"):
            inputs = [_label(embedded) for embedded in embed]
    return json.encode({"type": "RULE", "rule": {
        "name": "//%s:%s" % (native.package_name(), rule["name"]),
        "ruleClass": rule["kind"],
        "attribute": attributes,
        "ruleInput": inputs,
    }})

def _records_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".jsonl")
    ctx.actions.write(out, "".join([record + "\n" for record in ctx.attr.records]))
    return [DefaultInfo(files = depset([out]))]

_records = rule(
    implementation = _records_impl,
    attrs = {"records": attr.string_list()},
)

def _go_rule_records_impl(name, visibility):
    rules = sorted(native.existing_rules().values(), key = lambda rule: rule["name"])
    _records(
        name = name,
        records = [_record(rule) for rule in rules if rule["kind"] in _KINDS and not rule.get("testonly")],
        visibility = visibility,
    )

go_rule_records = macro(
    implementation = _go_rule_records_impl,
    finalizer = True,
    doc = "The package's go_binary and go_library rules, each a record of RuleGraph's form in <name>.jsonl.",
)
