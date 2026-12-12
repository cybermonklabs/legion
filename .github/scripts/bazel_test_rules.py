"""Associate with_tools_test result labels with the rules their executables run."""

import argparse
import json
from pathlib import Path
import re
import sys

WITH_TOOLS = "//bazel/tools:with-tools.sh"


def canonical(label, owner=""):
    if label.startswith(("@@//", "@//")):
        label = label.lstrip("@")
    if label.startswith(":"):
        return owner.partition(":")[0] + label
    return label


def parse_rule(target):
    rule = target.get("rule")
    if not rule:
        return None
    label = canonical(rule["name"])
    attrs = {attr["name"]: attr for attr in rule.get("attribute", [])}
    result = {"kind": rule.get("ruleClass"), **{
        key: attrs.get(key, {}).get("stringListValue", []) for key in ("srcs", "data", "args", "tags")}}
    for key in ("srcs", "data"):
        result[key] = [canonical(value, label) for value in result[key]]
    result["env"] = {entry["key"]: entry["value"] for entry in attrs.get("env", {}).get("stringDictValue", [])}
    return label, result


def wrapped_label(label, rule):
    if rule["kind"] != "sh_test" or rule["srcs"] != [WITH_TOOLS]:
        return None
    match = re.fullmatch(r"\$\(rlocationpath ([^\s()]+)\)", rule.get("env", {}).get("LEGION_WRAPPED_TEST", ""))
    if match:
        inner = canonical(match[1], label)
        if inner != label and inner in rule["data"]:
            return inner
    return None


def wrapped_test(label, rules):
    inner = wrapped_label(label, rules[label])
    if inner in rules and rules[inner]["kind"].endswith("_test"):
        return inner
    return None


def wrappers(rules):
    return {label: inner for label in rules if (inner := wrapped_test(label, rules)) is not None}


def read_rules(query, expression):
    def read(text):
        return dict(parsed for line in query(text, "streamed_jsonproto")
                    if (parsed := parse_rule(json.loads(line))) is not None)

    rules = read(expression)
    missing = {inner for label, rule in rules.items()
               if (inner := wrapped_label(label, rule)) is not None and inner not in rules}
    if missing:
        rules.update(read("set(" + " ".join(sorted(missing)) + ")"))
    return rules


def selected(labels, patterns, manual):
    explicit = set()
    for pattern in patterns:
        pattern = canonical(pattern)
        if pattern.startswith("//") and "..." not in pattern:
            package, colon, name = pattern.partition(":")
            if not colon:
                name = package.rsplit("/", 1)[-1]
            if name not in ("all", "*", "all-targets"):
                explicit.add(f"{package}:{name}")
    return set(labels) - (set(manual) - explicit)


def go_result_labels(events, metadata=None):
    configured = {event["id"]["targetConfigured"]["label"]: event.get("configured", {}).get("targetKind")
                  for event in events if "targetConfigured" in event.get("id", {})}
    labels = {label for label, kind in configured.items() if kind == "go_test rule"}
    if metadata is None:
        return labels
    if metadata.get("version") != 1 or not isinstance(metadata.get("rules"), dict):
        raise ValueError("invalid test-rules.json")
    rules = metadata["rules"]
    for label, kind in configured.items():
        if kind == "sh_test rule" and rules.get(canonical(label), {}).get("kind") != "sh_test":
            raise ValueError(f"test-rules.json has no shell rule for {label}")
        if kind == "sh_test rule":
            outer = canonical(label)
            inner = wrapped_label(outer, rules[outer])
            if inner is not None and inner not in rules:
                raise ValueError(f"test-rules.json has no wrapped rule for {label}")
    go_wrappers = {label for label, inner in wrappers(rules).items()
                   if rules[inner]["kind"] == "go_test"
                   and label.partition(":")[0] == inner.partition(":")[0]}
    return labels | {label for label, kind in configured.items()
                     if kind == "sh_test rule" and canonical(label) in go_wrappers}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bep", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "bazel"))
    import bazel_patterns

    events = [json.loads(line) for line in args.bep.read_text().splitlines()]
    shell = sorted({canonical(event["id"]["targetConfigured"]["label"]) for event in events
                    if "targetConfigured" in event.get("id", {})
                    and event.get("configured", {}).get("targetKind") == "sh_test rule"})
    rules = read_rules(bazel_patterns.query, "set(" + " ".join(shell) + ")") if shell else {}
    metadata = {"version": 1, "rules": rules}
    labels = go_result_labels(events, metadata)
    args.out.write_text(json.dumps(metadata, sort_keys=True) + "\n")
    print(json.dumps(sorted(labels)))


if __name__ == "__main__":
    main()
