#!/usr/bin/env python3
"""Read GitHub Actions expressions for this repository's CI readers.

The library evaluates expressions over contexts its callers supply and provides workflow
conditions, interpolation, finite matrix expansion and the changes job's held-back outputs.
It reads the expressions themselves rather than a copy of them.

The supported language includes string, boolean, number and null literals; the github, runner,
inputs, vars, steps, needs and matrix properties named by MODELLED; `!`, `==`, `!=`, `&&`, `||`
and parentheses; contains, toJSON, fromJSON and format; and the status functions always(),
success(), failure() and cancelled(), read on a run where earlier steps and jobs succeeded.
String comparisons ignore case. `&&` and `||` yield an operand, as GitHub's do.
Unknown functions and contexts are refused rather than read as false.

Usage: ci_router_outputs.py <workflow> --event <name> [--changes-outputs <JSON>] --verdict-event

Print the EVENT that the verdict step (id `verdict`) of the workflow's ci-ok job hands
ci-ok.sh, evaluated on --event with a successful changes job whose outputs are the JSON object
--changes-outputs supplies (`{}` by default). The expression reads github.event_name and
needs.changes alone. An expression outside the supported language exits 2.
Run from anywhere."""
import argparse
import json
import re
import sys
from itertools import product
from pathlib import Path

import yaml

# Keep library consumers from leaving bytecode beside repository modules they import.
sys.dont_write_bytecode = True


# A quoted string of an expression, where a doubled single quote is one quote inside it.
STRING = r"'(?:[^']|'')*'"
TOKEN = re.compile(r"""\s*(?:
    (?P<string>""" + STRING + r""")
  | (?P<number>-?\d+(?:\.\d+)?)
  | (?P<op>==|!=|&&|\|\||!|\(|\)|\[|\]|,|\.)
  | (?P<name>[A-Za-z_][A-Za-z0-9_-]*(?:\.(?:\*|[A-Za-z_][A-Za-z0-9_-]*))*)
)""", re.X)


class Refused(Exception):
    pass


# The complete context properties an expression may read. Callers supply their values; matrix
# readers may supply matrix and its properties. A whole github.event or pull_request object is
# refused. Labels enter selection only through LABELS_READ or workflow_dispatch inputs.
MODELLED = re.compile(r"github\.event_name|github\.ref|github\.sha|github\.run_id|github\.run_attempt"
                      r"|github\.event\.pull_request\.number|github\.event\.pull_request\.draft"
                      r"|github\.event\.pull_request\.base\.sha|github\.event\.merge_group\.base_sha"
                      r"|runner\.temp|inputs\.[A-Za-z0-9_-]+|vars\.[A-Za-z0-9_-]+|matrix(?:\.[A-Za-z0-9_-]+)*"
                      r"|steps\.[A-Za-z0-9_-]+\.outputs(?:\.[A-Za-z0-9_-]+)?|steps\.[A-Za-z0-9_-]+\.outcome"
                      r"|needs\.[A-Za-z0-9_-]+(?:\.result|\.outputs(?:\.[A-Za-z0-9_-]+)?)?", re.I)
# The one read of the labels a run selects with: the event step's output, which
# bazel/bazel-select.sh event-fields writes. held_back finds the slow suites' outputs by it.
LABELS_READ = "steps.event.outputs.labels"


def tokens(text):
    out, at = [], 0
    while at < len(text):
        if text[at:].strip() == "":
            break
        match = TOKEN.match(text, at)
        if not match or match.end() == at:
            raise Refused(f"cannot read {text[at:at + 20]!r}")
        kind = match.lastgroup
        out.append((kind, match.group(kind)))
        at = match.end()
    return out


def truthy(value):
    return value not in (False, None, "", 0) and value == value


def equal(a, b):
    if isinstance(a, str) and isinstance(b, str):
        return a.lower() == b.lower()
    return a == b


def matrix_rows(axes: dict, includes: list | None = None, excludes: list | None = None) -> list:
    """Expand finite axes and apply GitHub's exclusions and non-overwriting includes.

    A missing matrix is one run; an explicit empty include or an exclude-only matrix has no rows.
    Exclusions require key presence, and concrete values use the expression reader's equality.
    """
    if not axes and includes is None and excludes is None:
        return [{}]
    originals = [dict(zip(axes, values)) for values in product(*axes.values())] if axes else []
    rows = [(row, dict(row)) for row in originals
            if not any(all(key in row and equal(row[key], value) for key, value in excluded.items())
                       for excluded in excludes or [])]
    added = []
    for included in includes or []:
        matched = False
        for original, row in rows:
            if all(key not in original or equal(original[key], value) for key, value in included.items()):
                # An original value stays as written; only added keys are set or overwritten.
                row.update({key: value for key, value in included.items() if key not in original})
                matched = True
        if not matched:
            added.append(dict(included))
    return [row for _, row in rows] + added


class Evaluator:
    def __init__(self, context):
        self.context = context

    def evaluate(self, text):
        self.items, self.at = tokens(text), 0
        value = self.either()
        if self.at != len(self.items):
            raise Refused(f"unread {self.items[self.at][1]!r} in {text!r}")
        return value

    def peek(self):
        return self.items[self.at][1] if self.at < len(self.items) else None

    def take(self, op=None):
        kind, value = self.items[self.at]
        if op is not None and value != op:
            raise Refused(f"expected {op!r}, read {value!r}")
        self.at += 1
        return kind, value

    def either(self):
        left = self.both()
        while self.peek() == "||":
            self.take()
            right = self.both()
            left = left if truthy(left) else right
        return left

    def both(self):
        left = self.compare()
        while self.peek() == "&&":
            self.take()
            right = self.compare()
            left = right if truthy(left) else left
        return left

    def compare(self):
        left = self.unary()
        while self.peek() in ("==", "!="):
            op = self.take()[1]
            right = self.unary()
            left = equal(left, right) if op == "==" else not equal(left, right)
        return left

    def unary(self):
        if self.peek() == "!":
            self.take()
            return not truthy(self.unary())
        return self.primary()

    def primary(self):
        kind, value = self.take()
        if value == "(":
            result = self.either()
            self.take(")")
        elif kind == "string":
            result = value[1:-1].replace("''", "'")
        elif kind == "number":
            result = float(value)
        elif kind == "name":
            if value in ("true", "false"):
                result = value == "true"
            elif value == "null":
                result = None
            elif self.peek() == "(":
                result = self.call(value)
            elif not MODELLED.fullmatch(value):
                raise Refused(f"context {value} is outside the modelled contexts")
            else:
                result = self.lookup(value)
        else:
            raise Refused(f"cannot read {value!r} here")
        while self.peek() in (".", "["):
            if self.peek() == ".":
                self.take(".")
                pkind, attr = self.take()
                if pkind != "name":
                    raise Refused(f"expected property after '.', read {attr!r}")
                for part in attr.split("."):
                    if isinstance(result, dict):
                        key = next((k for k in result if str(k).lower() == part.lower()), None)
                        result = result[key] if key is not None else None
                    else:
                        result = None
            else:
                self.take("[")
                idx = self.either()
                self.take("]")
                if isinstance(result, dict):
                    key = next((k for k in result if str(k).lower() == str(idx).lower()), None)
                    result = result[key] if key is not None else None
                elif isinstance(result, list) and isinstance(idx, (int, float)):
                    i = int(idx)
                    result = result[i] if 0 <= i < len(result) else None
                else:
                    result = None
        return result

    def call(self, function):
        self.take("(")
        if self.peek() == ")":
            self.take(")")
            # Status functions describe a run where every earlier step and job succeeded.
            status = {"always": True, "success": True, "failure": False, "cancelled": False}
            if function.lower() in status:
                return status[function.lower()]
            raise Refused(f"function {function} with no argument is not modelled")
        args = [self.either()]
        while self.peek() == ",":
            self.take()
            args.append(self.either())
        self.take(")")
        function = function.lower()
        if function == "contains" and len(args) == 2:
            search, item = args
            if isinstance(search, list):
                return any(equal(element, item) for element in search)
            return str(item).lower() in str(search).lower()
        if function == "tojson" and len(args) == 1:
            return json.dumps(args[0], indent=2)
        if function == "fromjson" and len(args) == 1:
            try:
                return json.loads(text_of(args[0]))
            except ValueError as error:
                raise Refused(f"fromJSON({args[0]!r}) is not JSON: {error}") from error
        if function == "format":
            return formatted(args[0], args[1:])
        raise Refused(f"function {function} with {len(args)} arguments is not modelled")

    def lookup(self, path):
        parts = path.split(".")
        # A repository variable reads as unset, as on a repository that sets none: GitHub reads an
        # unset one as empty.
        if parts[0].lower() == "vars":
            return ""
        value = self.context
        for at, part in enumerate(parts):
            if part == "*":
                if not isinstance(value, list):
                    raise Refused(f"{'.'.join(parts[:at])} is no array in {path}")
                rest = ".".join(parts[at + 1:])
                return [Evaluator(element).lookup(rest) if rest else element for element in value]
            # A property is found in any case, as GitHub's context dictionaries find it.
            key = next((k for k in value if str(k).lower() == part.lower()), None) if isinstance(value, dict) else None
            if key is None:
                # An output a step of the job, or a job it needs, never wrote reads as empty, as
                # GitHub reads one.
                if at == 3 and len(parts) == 4 and parts[0].lower() in ("steps", "needs") and parts[2].lower() == "outputs":
                    return ""
                raise Refused(f"context {path} is outside the modelled contexts")
            value = value[key]
        return value


def text_of(value):
    """A value as GitHub writes it into a string, an output or an input: a boolean as true or
    false, null as nothing."""
    if isinstance(value, bool):
        return "true" if value else "false"
    if value is None:
        return ""
    if isinstance(value, float) and value.is_integer():
        return str(int(value))
    return str(value)


def input_enabled(value=True):
    """A composite action's switch is disabled only by false, as `inputs.flag != 'false'`
    reads it: booleans use their GitHub text, comparison ignores case but not whitespace."""
    return text_of(value).lower() != "false"


FORMAT_PART = re.compile(r"\{\{|\}\}|\{([0-9]+)\}|[{}]")


def formatted(template, values):
    """format() as GitHub defines it: in the template `{0}` is the first value written as text_of
    writes it, `{1}` the second and so on, and `{{` and `}}` are a brace each. A brace that is
    neither, or a `{N}` past the values given, is refused, as GitHub fails the call."""
    template = text_of(template)

    def part(match):
        text = match.group(0)
        if text in ("{{", "}}"):
            return text[0]
        if match.group(1) is None or int(match.group(1)) >= len(values):
            raise Refused(f"format of {template!r} holds {text!r}, which is no doubled brace and names "
                          f"none of the {len(values)} value(s) after it")
        return text_of(values[int(match.group(1))])

    return FORMAT_PART.sub(part, template)


# A closing delimiter inside a quoted string is part of the expression.
EMBEDDED = re.compile(r"\$\{\{((?:" + STRING + r"|.)*?)\}\}", re.S)


def interpolate(text, evaluator):
    """Keep a whole expression's value typed, and write embedded values as text."""
    text = str(text)
    stripped = text.strip()
    whole = EMBEDDED.match(stripped)
    # fullmatch could backtrack past the first closing delimiter and join several expressions.
    if whole and whole.end() == len(stripped):
        return evaluator.evaluate(whole.group(1))
    return EMBEDDED.sub(lambda m: text_of(evaluator.evaluate(m.group(1))), text)


def expression_of(text):
    text = str(text).strip()
    return text[3:-2] if text.startswith("${{") and text.endswith("}}") else None


def runs(holder, evaluator, where):
    """Whether a job or a step runs: its `if:` as GitHub reads one, the whole text or the
    expression one `${{ }}` holds, and true when it has none. The one reader of a condition here,
    for the changes job's steps and for a called workflow's jobs and steps alike. An `if:` with no
    text, or one that is not a string or a boolean, is refused, naming where it is."""
    if "if" not in holder:
        return True
    value = holder["if"]
    if isinstance(value, bool):
        return value
    if not isinstance(value, str) or not value.strip():
        raise Refused(f"{where} has `if: {value!r}`, which holds no condition this reader can evaluate")
    text = value.strip()
    expression = expression_of(text)
    return truthy(evaluator.evaluate(expression if expression is not None else text))


def verdict_event(document, event, outputs):
    """What the EVENT the verdict step (id `verdict`) of the workflow's ci-ok job hands ci-ok.sh,
    read off the file as it writes it, evaluates to (--verdict-event), as the runner evaluates it on
    a run of that event whose changes job succeeded and wrote those outputs: the context holds
    `github.event_name` and needs.changes alone."""
    steps = document["jobs"]["ci-ok"]["steps"]
    expression = str(next(step for step in steps if step.get("id") == "verdict")["env"]["EVENT"])
    text = expression_of(expression)
    if text is None:
        raise Refused(f"the verdict step's EVENT is no expression: {str(expression).strip()}")
    context = {"github": {"event_name": event}, "needs": {"changes": {"result": "success", "outputs": outputs}}}
    return text_of(Evaluator(context).evaluate(text))


def held_back(document, read):
    """The outputs of the changes job that a pull request holds back without a label: the slow
    suites'. Each reads the labels the run selects with (LABELS_READ), found in its text rather than
    by evaluating it, so a broken label term cannot drop it from the list. The output of a job ci-ok
    reads as pull request only (`read`, the caller's reading of ci-ok's classes through
    ci_ok_classes.py, off each job's own `if:`) is left out: dispatch_browser_pr reads the labels
    too, to give way to the full browser lane, but holds nothing back. lane-verdicts.py reads them."""
    outputs = document["jobs"]["changes"]["outputs"]
    pr_only = {read["selected_by"][job] for job in read["pull_request_only"]}
    return [name for name, expression in outputs.items()
            if name not in pr_only and LABELS_READ in str(expression)]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("workflow")
    parser.add_argument("--event", required=True)
    parser.add_argument("--verdict-event", action="store_true", required=True)
    parser.add_argument("--changes-outputs", default="{}")
    args = parser.parse_args()
    document = yaml.safe_load(Path(args.workflow).read_text())
    try:
        print(verdict_event(document, args.event, json.loads(args.changes_outputs)))
    except Refused as refusal:
        print(f"ci_router_outputs: --verdict-event: {refusal}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
