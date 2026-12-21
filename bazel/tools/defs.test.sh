#!/usr/bin/env bash
# tool_harness_test (bazel/tools/defs.bzl), run by Python over its own Starlark source with the
# macros it calls stood in for, as .github/scripts/go-build-tags.test.sh runs bazel/go/defs.bzl's
# vets: an absolute // label runs directly, while : and @ labels and a checkout run without
# no-sandbox are refused; a file src runs under //bazel/sh:harness.sh, or
# //bazel/sh:checkout.sh with checkout = True, as <package>/<src>.
#
# Run from anywhere: bash bazel/tools/defs.test.sh [<defs.bzl>]
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
defs=${1:-$here/defs.bzl}
PYTHONDONTWRITEBYTECODE=1 python3 - "$defs" <<'PY'
import ast
import sys
from pathlib import Path
from types import SimpleNamespace

source = ast.parse(Path(sys.argv[1]).read_text())
functions = [node for node in source.body if isinstance(node, ast.FunctionDef) and node.name == "tool_harness_test"]
if len(functions) != 1:
    sys.exit("FAIL: %s holds %d definitions of tool_harness_test, want 1" % (sys.argv[1], len(functions)))


class Refused(Exception):
    pass


def refuse(message):
    raise Refused(message)


tests = []
scope = {
    "fail": refuse,
    "native": SimpleNamespace(package_name=lambda: "pkg"),
    "job_url_inherit": lambda inherited, tags: inherited or [],
    "test_tags": lambda tags, cacheable=False: tags,
    "with_tools_test": lambda **test: tests.append(test),
}
exec(compile(ast.Module(body=functions, type_ignores=[]), sys.argv[1], "exec"), scope)

cases = failures = 0


def case(name, want_refusal, **attrs):
    """Call the macro with attrs; want_refusal is a text the refusal must hold, or None for a test."""
    global cases, failures
    cases += 1
    tests.clear()
    try:
        scope["tool_harness_test"](name="t", **attrs)
    except Refused as refusal:
        if want_refusal and want_refusal in str(refusal):
            print("ok: %s (refused: %s)" % (name, refusal))
            return None
        print("FAIL: %s: refused with %r, want %s" % (name, str(refusal), "a refusal naming %r" % want_refusal if want_refusal else "a test"))
        failures += 1
        return None
    if want_refusal:
        print("FAIL: %s: made %r, want a refusal naming %r" % (name, tests, want_refusal))
        failures += 1
        return None
    print("ok: %s" % name)
    return tests[0]


# The refusals first, so a pass below is not a macro that refuses nothing.
case("a // label src with checkout is refused", "parts and checkout", src="//other:harness.sh", checkout=True, tags=["no-sandbox"])
case("a // label src with parts is refused", "parts and checkout", src="//other:harness.sh", parts="--list")
case("a : label src is refused", "is a label", src=":harness.sh")
case("an @ label src is refused", "is a label", src="@repo//x:harness.sh")
case("a checkout run without no-sandbox is refused", "no-sandbox", src="harness.sh", checkout=True)
case("checkout with parts is refused", "two runners", src="harness.sh", checkout=True, parts="--list", tags=["no-sandbox"])

test = case("a // label src runs directly", None, src="//other:harness.sh", args=["--x"], tools=["gofmt"])
if test is not None:
    cases += 1
    if test["test"] == "//other:harness.sh" and test["args"] == ["--x"] and test["tools"] == ["gofmt"] and "//other:harness.sh" in test["data"]:
        print("ok: its runner, args, tools and data")
    else:
        print("FAIL: its runner, args, tools and data: %r" % test)
        failures += 1

test = case("a file src in the checkout runs checkout.sh over <package>/<src>", None, src="harness.sh", checkout=True, tags=["no-sandbox"], tools=["bun_checkout"])
if test is not None:
    cases += 1
    if test["test"] == "//bazel/sh:checkout.sh" and test["args"] == ["pkg/harness.sh"] and test["tools"] == ["bun_checkout"] and "harness.sh" in test["data"]:
        print("ok: its runner, args, tools and data")
    else:
        print("FAIL: its runner, args, tools and data: %r" % test)
        failures += 1
test = case("a file src runs harness.sh over <package>/<src>", None, src="harness.sh", args=["--x"])
if test is not None:
    cases += 1
    if test["test"] == "//bazel/sh:harness.sh" and test["args"] == ["pkg/harness.sh", "--x"]:
        print("ok: its runner and args")
    else:
        print("FAIL: its runner and args: %r" % test)
        failures += 1

print("%d case(s), %d failure(s)" % (cases, failures))
sys.exit(1 if failures else 0)
PY
