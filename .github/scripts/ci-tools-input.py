#!/usr/bin/env python3
"""Collects what .github/scripts/check-ci-tools.sh judges into one JSON document, and judges none
of it: every rule lives in .github/ci-tools.schema.json and rules/conftest/ci-tools, which read
this document.

Run from the repository root, as that script runs it:

    python3 .github/scripts/ci-tools-input.py <children-directory> > <document>

<children-directory> holds the three commands that script ran before this one, each as
<name>.status, <name>.stdout and <name>.stderr: `inventory` (find's listing of every file under
.github/), `repo-paths` (plugin_download_url, with GITHUB_REPOSITORY taken out of its
environment) and `pairing` (ci_tools_check_quint_pairing). Each is copied into the document with
its status, both of its outputs, and whether each output decoded as UTF-8.

Every file is read the way the gate's own Python read it before this collector, so the policy
judges the same values:
- the manifest with PyYAML's SafeLoader and the line-recording loader below, so a duplicate key
  keeps its last value and line, `yes`, `1.10`, `0755`, a date and `null` keep PyYAML's types,
  and a field no rule reads is carried like any other;
- .bun-version with Path.read_text, and the Dockerfile, the Go constant's file, render-nats.sh,
  each decline's pinned_in and every file under .github/ as bytes decoded as UTF-8.
A node of the manifest carries its kind, its Python type, its JSON value where it is a scalar,
`text` (the gate's `str(value or "").strip()`, which is why numeric 0, false and null read as
empty), `hostname` (urllib.parse's reading of that text as an address), and its line: a
mapping's own line and each key's line, as `line_of` and `key_line` below give them.

A file that is missing, unreadable or not UTF-8 is recorded with that state, and so is a child
whose files are absent; nothing here refuses it. This script exits nonzero only when it cannot
write the document.
"""

import json
import math
import sys
import urllib.parse
from pathlib import Path

import yaml


class LineLoader(yaml.SafeLoader):
    """SafeLoader that records each mapping's line, so a problem names where to edit."""


class Mapping(dict):
    """A YAML mapping that remembers where it was written. The lines are attributes, not keys: a
    document is never searched for a key the loader invented."""

    line: int
    lines: dict[str, int]


def _mapping_with_line(loader, node):
    mapping = Mapping(loader.construct_mapping(node, deep=False))
    mapping.line = node.start_mark.line + 1
    mapping.lines = {
        key.value: key.start_mark.line + 1 for key, _ in node.value if hasattr(key, "value")
    }
    return mapping


LineLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _mapping_with_line)


def line_of(value: object) -> int:
    return getattr(value, "line", 0)


def key_line(mapping: object, name: str) -> int:
    return getattr(mapping, "lines", {}).get(name, line_of(mapping))


MANIFEST = Path(".github/ci-tools.yaml")
GITHUB = Path(".github")
BUN_PIN = Path(".bun-version")
# The files whose lines the pins are read from, as bytes decoded as UTF-8.
LINE_INPUTS = (
    Path("packages/daemon/docker/worker.Dockerfile"),
    Path("packages/envoy/infra/internal/pulumitest/pulumitest.go"),
    Path("packages/envoy/loadtest/cluster/render-nats.sh"),
)
DIRECTORIES = (Path(".github/actions/install-model-tools"),)
CHILDREN = ("inventory", "repo-paths", "pairing")


def scalar(value: object) -> object:
    """A scalar as JSON holds it: a value JSON has no word for (a date, bytes, an infinite float)
    is carried as Python's str of it, and `type` says what it was."""
    if value is None or isinstance(value, (bool, int, str)):
        return value
    if isinstance(value, float) and math.isfinite(value):
        return value
    return str(value)


def hostname(text: str) -> dict:
    try:
        return {"hostname": urllib.parse.urlsplit(text).hostname}
    except ValueError as error:
        return {"hostname": None, "hostname_error": str(error)}


def node(value: object, depth: int) -> dict:
    """The view of one YAML value. A mapping or a list is opened `depth` levels down, which
    reaches every field of every row and entry; below that a value is carried by its text."""
    view = {"type": "dict" if isinstance(value, dict) else type(value).__name__,
            "text": str(value or "").strip()}
    if isinstance(value, dict):
        view["kind"] = "mapping"
        view["line"] = line_of(value)
        if depth:
            view["fields"] = {
                key: {**node(item, depth - 1), "key_line": key_line(value, key)}
                for key, item in value.items()
                if isinstance(key, str)
            }
            view["other_keys"] = [str(key) for key in value if not isinstance(key, str)]
    elif isinstance(value, list):
        view["kind"] = "sequence"
        if depth:
            view["items"] = [node(item, depth - 1) for item in value]
    else:
        view["kind"] = "scalar"
        view["value"] = scalar(value)
        if view["text"]:
            view.update(hostname(view["text"]))
    return view


def manifest() -> tuple[dict, object]:
    record: dict = {"path": str(MANIFEST)}
    if not MANIFEST.is_file():
        record["state"] = "missing"
        return record, None
    try:
        text = MANIFEST.read_text()
    except OSError as error:
        record.update(state="unreadable", error=str(error))
        return record, None
    except UnicodeDecodeError as error:
        record.update(state="undecodable", error=str(error))
        return record, None
    try:
        document = yaml.load(text, Loader=LineLoader)
    except yaml.YAMLError as error:
        record.update(state="invalid", error=str(error))
        return record, None
    record.update(state="parsed", root=node(document, 3))
    return record, document


def file_text(path: Path) -> dict:
    """A file's bytes decoded as UTF-8, with the state of that read."""
    record: dict = {"path": str(path)}
    if not path.is_file():
        record["state"] = "missing"
        return record
    try:
        data = path.read_bytes()
    except OSError as error:
        record.update(state="unreadable", error=str(error))
        return record
    try:
        record.update(state="text", text=data.decode("utf-8"))
    except UnicodeDecodeError as error:
        record.update(state="undecodable", error=str(error))
    return record


def with_lines(record: dict) -> dict:
    if record["state"] == "text":
        record["lines"] = record["text"].splitlines()
    return record


def bun_pin() -> dict:
    record: dict = {"path": str(BUN_PIN)}
    if not BUN_PIN.is_file():
        record["state"] = "missing"
        return record
    try:
        record.update(state="text", text=BUN_PIN.read_text())
    except OSError as error:
        record.update(state="unreadable", error=str(error))
    except UnicodeDecodeError as error:
        record.update(state="undecodable", error=str(error))
    return record


def pins(document: object) -> list[dict]:
    """The file each no_second_source entry names as its pin, read once per distinct name."""
    entries = document.get("no_second_source") if isinstance(document, dict) else None
    named: list[str] = []
    for entry in entries if isinstance(entries, list) else ():
        text = str(entry.get("pinned_in") or "").strip() if isinstance(entry, dict) else ""
        if text and text not in named:
            named.append(text)
    records = []
    for text in named:
        path = Path(text)
        records.append({"pinned_in": text, "name": path.name, **with_lines(file_text(path))})
    return records


def output(data: bytes) -> tuple[str, bool]:
    """A child's output and whether it is UTF-8. Bytes that are not are carried with Python's
    surrogate escapes, which is how a path name that is not UTF-8 reads as a Path too."""
    try:
        return data.decode("utf-8"), True
    except UnicodeDecodeError:
        return data.decode("utf-8", "surrogateescape"), False


def child(directory: Path, name: str) -> dict:
    record: dict = {"name": name}
    try:
        record["status"] = int((directory / f"{name}.status").read_text().strip())
        stdout = (directory / f"{name}.stdout").read_bytes()
        stderr = (directory / f"{name}.stderr").read_bytes()
    except (OSError, ValueError) as error:
        record.update(state="missing", error=str(error))
        return record
    record["state"] = "ran"
    record["stdout"], record["stdout_utf8"] = output(stdout)
    record["stderr"], record["stderr_utf8"] = output(stderr)
    return record


def main() -> None:
    if len(sys.argv) != 2:
        raise SystemExit("usage: ci-tools-input.py <children-directory>")
    directory = Path(sys.argv[1])
    manifest_record, document = manifest()
    # The walk the gate's sweep makes, in its order: every file under .github/, untracked ones
    # included, as Path sorts them. find's listing of the same tree is the `inventory` child,
    # which the policy holds this list to.
    files = [file_text(path) for path in sorted(GITHUB.rglob("*")) if path.is_file()]
    payload = {
        "manifest": manifest_record,
        "inputs": [bun_pin(), *(with_lines(file_text(path)) for path in LINE_INPUTS)],
        "directories": [{"path": str(path), "is_dir": path.is_dir()} for path in DIRECTORIES],
        "pins": pins(document),
        "files": files,
        "children": [child(directory, name) for name in CHILDREN],
    }
    json.dump(payload, sys.stdout)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
