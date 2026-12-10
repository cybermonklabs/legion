#!/usr/bin/env python3
"""Frame raw changes outputs for the router harness and its reader fixtures."""

import json
import sys
from pathlib import Path


def read_outputs(text, declared_names) -> dict[str, str]:
    """Read declared name=value records, retaining multiline string values."""
    declared = set(declared_names)
    records = {}
    current = None
    lines = text.split("\n")
    if lines[-1] == "":
        lines.pop()  # The producer's final newline terminates its last record.
    for line in lines:
        name, separator, value = line.partition("=")
        if separator and name in declared:
            current = name
            records[current] = [value]
        elif current is None:
            raise ValueError(f"text before the first declared output: {line!r}")
        else:
            records[current].append(line)
    return {name: "\n".join(parts) for name, parts in records.items()}


def declared_outputs(workflow):
    import yaml

    return list(yaml.safe_load(Path(workflow).read_text())["jobs"]["changes"]["outputs"])


def reader_fixture(workflow, text):
    """Emit assertion results even when a reader mutation rejects the fixture."""
    names = declared_outputs(workflow)
    units = {"worker-image": {"worker-image": [1]}}
    try:
        outputs = read_outputs(text, names)
    except Exception:
        outputs = None

    def row(name, predicate):
        try:
            result = bool(predicate())
        except Exception:
            result = False
        print(f"{name}\t{str(result).lower()}")

    row("reads the complete multiline bazel_units value",
        lambda: "\n" in outputs["bazel_units"] and json.loads(outputs["bazel_units"]) == units)
    row("reads test before the multiline value", lambda: outputs["test"] == "true")
    row("reads the exact scalar records beside the multiline value",
        lambda: all(outputs[name] == value for name, value in {
            "proof_sdk_offline": "false", "selector_failed": "false", "pull_request": "",
            "base": "3333333333333333333333333333333333333333",
        }.items()))
    row("reads ref_is_main after the multiline value", lambda: outputs["ref_is_main"] == "false")
    row("reads only complete changes output records", lambda: list(outputs) == names)

    def refuses_prefix():
        try:
            read_outputs("diagnostic before records\n" + text, names)
        except ValueError:
            return True
        return False

    row("refuses leading non-record text (variant)", refuses_prefix)

    def retains_continuation():
        undeclared = "reader_fixture_undeclared"
        if undeclared in names:
            raise ValueError("the continuation fixture must not name a declared output")
        got = read_outputs(f"test=true\n{undeclared}=continuation\nbase=tail\n", names)
        return (list(got) == ["test", "base"]
                and got["test"] == f"true\n{undeclared}=continuation"
                and got["base"] == "tail")

    row("retains an undeclared name=value continuation (variant)", retains_continuation)
    row("preserves another = in a value (variant)",
        lambda: read_outputs("test=value=with=equals\n", names) == {"test": "value=with=equals"})


def main():
    mode, workflow, text = sys.argv[1:]
    if mode != "reader":
        raise ValueError(f"unknown fixture mode: {mode}")
    reader_fixture(workflow, text)


if __name__ == "__main__":
    main()
