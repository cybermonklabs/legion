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
import io
import json
import os
import re
import subprocess
import sys
import tokenize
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


def direct_timeout(lines, start):
    """(line number, has reason) of the `timeout =` keyword argument given directly to the call that
    opens on lines[start] (0-based), or None. Starlark's strings and comments are Python's, so
    Python's tokenizer reads them: a bracket inside a string, or a `timeout =` inside a nested
    call (`struct(timeout = ...)`), is not the call's. The reason is a comment token on the setter's
    line, or a line above it that holds only a comment, with text after its `#`."""
    source = io.StringIO("\n".join(lines[start:]) + "\n")
    depth = 0
    pending = None
    setter_row = None
    closed = False
    comments = {}
    try:
        for token in tokenize.generate_tokens(source.readline):
            kind, text, (row, _), _, _ = token
            if kind == tokenize.COMMENT:
                comments[row] = text
                continue
            if closed:
                # Past the closing bracket, only that line's comment is read: its end stops the read.
                if kind in (tokenize.NL, tokenize.NEWLINE):
                    break
                continue
            if kind in (tokenize.NL, tokenize.NEWLINE, tokenize.INDENT, tokenize.DEDENT):
                continue
            if pending is not None:
                if kind == tokenize.OP and text == "=" and setter_row is None:
                    setter_row = pending
                pending = None
            if kind == tokenize.OP and text in "([{":
                depth += 1
            elif kind == tokenize.OP and text in ")]}":
                depth -= 1
                closed = depth == 0
            elif depth == 1 and kind == tokenize.NAME and text == "timeout":
                pending = row
    except (tokenize.TokenError, IndentationError, SyntaxError):
        return None
    if setter_row is None:
        return None

    def says(row):
        return bool(comments.get(row, "").lstrip("#").strip())

    above = setter_row - 1
    reason = says(setter_row) or (says(above) and lines[start + above - 1].lstrip().startswith("#"))
    return start + setter_row, reason


def frame_site(root, frame):
    """(path, path from the root, line number) of the call a frame names, or None for a frame that is
    no location or names a file outside the root."""
    match = FRAME.match(frame)
    if not match:
        return None
    path = Path(match["path"])
    if not path.is_absolute():
        path = root / path
    try:
        relative = path.resolve().relative_to(root.resolve())
    except ValueError:
        return None
    return path, relative, int(match["line"])


def passes_on(path, relative):
    """Whether the call is in a macro under bazel/, which passes a test's timeout on and sets none."""
    return relative.parts[:1] == ("bazel",) and path.suffix == ".bzl"


def setter(root, frames):
    """(path, line number, has reason) of the line that sets the timeout, or None."""
    seen = set()
    for frame in frames:
        site = frame_site(root, frame)
        if site is None:
            continue
        path, relative, line = site
        if passes_on(path, relative) or (relative, line) in seen:
            continue
        seen.add((relative, line))
        try:
            text = path.read_text().splitlines()
        except OSError:
            continue
        found = direct_timeout(text, line - 1)
        if found is not None:
            return str(relative), found[0], found[1]
    return None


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
        elif not found[2]:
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
