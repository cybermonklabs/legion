#!/usr/bin/env python3
"""timeout_raises.py --base <file> [--head <file>]: fail a pull request that raises a test's Bazel
timeout, or gives a new test more than short, without a comment that says why on the line that
sets it.

Each test that no tag manual takes out of CI carries its timeout in its BUILD call (or the .bzl
call that declares it), set from its longest passing attempt in CI's runs; a test whose call gives
neither a timeout nor a size runs under short, 60 s (bazel/timeouts.bzl). A test's timeout is its
`timeout`, or the one its `size` implies (Bazel's `medium` where it gives none, for a rule outside
the repository's macros). A pull request raises a test's timeout where the head's is a longer
category than the base's, or, for a test the base does not hold, longer than short.

The `targets` job of .github/workflows/ci.yaml runs this on the pull_request route, after
.github/scripts/ci-targets/impacted.sh wrote the base's tests (--base): `bazel query 'tests(//...)'`
in the base's worktree. The head's tests come from the same query in the checkout, with each rule's
instantiation stack (--head reads a saved answer instead). For each raise it finds the line that
sets the timeout: the first `timeout =` line, from the outermost frame inward, in the call that a
frame of the stack names (the BUILD file's call, then each .bzl call under it; the macros under
bazel/ set no test's timeout of their own). That line passes when it carries a comment
(`timeout = "long",  # <why>`) or the line above it is one. A raise whose line has neither, or
whose timeout no such line sets, fails by name.

Where impacted.sh wrote no base (the base names another Bazel version, or holds no MODULE.bazel),
nothing can be compared: the check says UNKNOWN and passes, as the selection then runs every test.

Exits 0 on a pass, 1 when a raise has no reason, 2 on a usage error or an answer it cannot read.
"""

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

ORDER = ["short", "moderate", "long", "eternal"]
SIZE_TIMEOUTS = {"small": "short", "medium": "moderate", "large": "long", "enormous": "eternal"}
QUERY = ["query", "tests(//...)", "--output=streamed_jsonproto", "--noproto:rule_inputs_and_outputs",
         "--proto:output_rule_attrs=size,tags,timeout"]
# A frame or a location: <path>:<line>:<column>, then anything.
FRAME = re.compile(r"^(?P<path>[^:]+):(?P<line>\d+):(?P<column>\d+)")


class Unreadable(Exception):
    pass


def tests(lines):
    """{label: (timeout, manual, frames)} of each test rule of a streamed_jsonproto answer."""
    found = {}
    for number, line in enumerate(lines, 1):
        if not line.strip():
            continue
        try:
            record = json.loads(line)
        except json.JSONDecodeError as error:
            raise Unreadable(f"line {number} is no JSON: {error}") from None
        if record.get("type") != "RULE":
            continue
        rule = record["rule"]
        if not rule.get("ruleClass", "").endswith("_test"):
            continue
        attrs = {a["name"]: a for a in rule.get("attribute", [])}
        tags = attrs.get("tags", {}).get("stringListValue", [])

        def given(name):
            attr = attrs.get(name)
            if attr is None or attr.get("explicitlySpecified") is False:
                return None
            return attr.get("stringValue")

        timeout = given("timeout") or SIZE_TIMEOUTS.get(given("size") or "medium")
        if timeout not in ORDER:
            raise Unreadable(f"{rule['name']} has the timeout {timeout!r}, none of {', '.join(ORDER)}")
        frames = ([rule["location"]] if rule.get("location") else []) + list(rule.get("instantiationStack", []))
        found[rule["name"]] = (timeout, "manual" in tags, frames)
    return found


def call_block(lines, start):
    """The lines of the call whose first line is lines[start]: to where its parentheses close."""
    depth = 0
    opened = False
    for index in range(start, len(lines)):
        code = re.sub(r'"(?:[^"\\]|\\.)*"|\'(?:[^\'\\]|\\.)*\'', '""', lines[index]).split("#", 1)[0]
        depth += code.count("(") + code.count("[") + code.count("{") - code.count(")") - code.count("]") - code.count("}")
        opened = opened or "(" in code
        if opened and depth <= 0:
            return start, index
    return start, len(lines) - 1


def setter(root, frames):
    """(path, line number, text, the line above) of the line that sets the timeout, or None."""
    seen = set()
    for frame in frames:
        match = FRAME.match(frame)
        if not match:
            continue
        path = Path(match["path"])
        if not path.is_absolute():
            path = root / path
        try:
            relative = path.resolve().relative_to(root.resolve())
        except ValueError:
            continue
        # The macros under bazel/ pass a test's timeout on; they set none of their own.
        if (relative.parts[:1] == ("bazel",) and path.suffix == ".bzl") or (relative, match["line"]) in seen:
            continue
        seen.add((relative, match["line"]))
        try:
            text = path.read_text().splitlines()
        except OSError:
            continue
        first, last = call_block(text, int(match["line"]) - 1)
        for index in range(first, last + 1):
            if re.match(r"^\s*timeout\s*=", text[index]):
                above = text[index - 1] if index > 0 else ""
                return str(relative), index + 1, text[index], above
    return None


def has_reason(line, above):
    code_and_comment = line.split("#", 1)
    trailing = len(code_and_comment) == 2 and code_and_comment[1].strip()
    return bool(trailing) or bool(re.match(r"^\s*#\s*\S", above))


def head_answer(root, saved):
    if saved:
        return Path(saved).read_text().splitlines()
    bazel = os.environ.get("BAZEL", "bazel")
    result = subprocess.run([bazel, *QUERY, "--proto:instantiation_stack"], cwd=root, capture_output=True, text=True)
    if result.returncode != 0:
        sys.stderr.write(result.stderr)
        raise Unreadable(f"`{bazel} query 'tests(//...)'` exited {result.returncode} at the head")
    return result.stdout.splitlines()


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--base", required=True, help="impacted.sh's answer of the base's tests")
    parser.add_argument("--head", help="a saved answer of the head's tests, with instantiation stacks")
    parser.add_argument("--root", default=".", help="the head's checkout (default: the working directory)")
    args = parser.parse_args(argv)
    root = Path(args.root)
    try:
        if not Path(args.base).is_file():
            print(f"::notice::timeout_raises.py: UNKNOWN: no answer of the base's tests at {args.base} (impacted.sh "
                  "writes none where the base cannot be compared), so no timeout was compared")
            return 0
        base = tests(Path(args.base).read_text().splitlines())
        head = tests(head_answer(root, args.head))
    except (Unreadable, OSError) as failure:
        print(f"::error::timeout_raises.py: {failure}", file=sys.stderr)
        return 2
    if not head:
        print("::error::timeout_raises.py: UNKNOWN: the head's answer holds no test, so no timeout was compared",
              file=sys.stderr)
        return 2
    raises = faults = 0
    for label in sorted(head):
        timeout, manual, frames = head[label]
        if manual:
            continue
        before = base[label][0] if label in base and not base[label][1] else "short"
        if ORDER.index(timeout) <= ORDER.index(before):
            continue
        raises += 1
        found = setter(root, frames)
        what = f"{label}: its timeout rises from {before} to {timeout}"
        if found is None:
            faults += 1
            print(f"::error::{what}, and no `timeout =` line of its BUILD call or the .bzl calls under it sets it: "
                  f"give `timeout = \"{timeout}\",  # <why it needs that long>` in its call")
        elif not has_reason(found[2], found[3]):
            faults += 1
            print(f"::error file={found[0]},line={found[1]}::{what} at {found[0]}:{found[1]}, which says no reason: "
                  "add a comment on that line, or on the line above it, that says why it needs that long")
        else:
            print(f"timeout_raises.py: {what}, with its reason at {found[0]}:{found[1]}")
    print(f"timeout_raises.py: {len(head)} tests at the head, {len(base)} at the base: {raises} raise(s), "
          f"{faults} without a reason")
    return 1 if faults else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
