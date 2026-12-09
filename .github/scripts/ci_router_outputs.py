#!/usr/bin/env python3
"""Read GitHub Actions expressions for this repository's CI readers.

The library evaluates expressions over contexts its callers supply and provides workflow
conditions, interpolation, finite matrix expansion and the changes job's held-back outputs.
It reads the expressions themselves rather than a copy of them.

The supported language includes string, boolean, number and null literals; the github, runner,
inputs, vars, steps, needs and matrix properties named by MODELLED; `!`, `==`, `!=`, `&&`, `||`
and parentheses; contains, toJSON, fromJSON and format; and the status functions always(),
success(), failure() and cancelled(), read on a run where earlier steps and jobs succeeded.
String comparisons ignore case, mismatched primitive types compare as numbers, and arrays and
objects compare by identity. `&&` and `||` yield an operand, as GitHub's do.
`github.repository` and `github.event.pull_request.head.repo.full_name` are read only where a
caller's context supplies them, as ci_workflow_rules.py's check_pr_disk_cache_saves does.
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


class Unresolved(Refused):
    """A value exists only when the workflow runs, rather than being malformed."""


class Unknown:
    def __init__(self, description):
        self.description = description


def unknown_in(value):
    if isinstance(value, Unknown):
        return value
    if isinstance(value, (dict, list)):
        for item in value.values() if isinstance(value, dict) else value:
            unknown = unknown_in(item)
            if unknown is not None:
                return unknown
    return None


def known(value):
    unknown = unknown_in(value)
    if unknown is not None:
        raise Unresolved(unknown.description)
    return value


# The complete context properties an expression may read. Callers supply their values; matrix
# readers may supply matrix and its properties, and cache-save checks `github.repository` and
# `github.event.pull_request.head.repo.full_name`. A whole github.event or pull_request object is
# refused. Labels enter selection only through LABELS_READ or workflow_dispatch inputs.
MODELLED = re.compile(r"github\.event_name|github\.ref|github\.sha|github\.run_id|github\.run_attempt"
                      r"|github\.repository|github\.event\.pull_request\.number|github\.event\.pull_request\.draft"
                      r"|github\.event\.pull_request\.base\.sha|github\.event\.pull_request\.head\.repo\.full_name"
                      r"|github\.event\.merge_group\.base_sha"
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


def number(value):
    """GitHub's numeric coercion for equality, including its string-number syntax."""
    if value is None:
        return 0
    if isinstance(value, (bool, int, float)):
        return float(value)
    if isinstance(value, str):
        text = value.strip()
        if not text:
            return 0
        if re.fullmatch(r"[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?", text):
            return float(text)
        if text in ("Infinity", "-Infinity"):
            return float(text)
        if re.fullmatch(r"0x[0-9a-fA-F]+|0o[0-7]+", text):
            integer = int(text[2:], 16 if text[1] == "x" else 8)
            if integer < 2 ** 32:
                return integer if integer < 2 ** 31 else integer - 2 ** 32
    return float("nan")


def equal(a, b):
    """Expression AbstractEqual: case-insensitive strings, numeric primitive coercion,
    and reference equality for arrays and objects."""
    known(a)
    known(b)
    if isinstance(a, (dict, list)) or isinstance(b, (dict, list)):
        return a is b
    if isinstance(a, str) and isinstance(b, str):
        return a.lower() == b.lower()
    if type(a) is type(b) and not isinstance(a, (int, float)):
        return a == b
    return number(a) == number(b)


def matrix_match(value, wanted):
    """Match each filter leaf, as actions/runner's MatrixFilter does, not whole objects.
    None means a runtime value prevents proving either a match or a mismatch."""
    if isinstance(value, Unknown) or isinstance(wanted, Unknown):
        return None
    if isinstance(wanted, dict):
        actual = {str(key).lower(): item for key, item in value.items()} if isinstance(value, dict) else {}
        matches = [matrix_match(actual.get(str(key).lower()), item) for key, item in wanted.items()]
    elif isinstance(wanted, list):
        matches = [matrix_match(value[index] if isinstance(value, list) and index < len(value) else None, item)
                   for index, item in enumerate(wanted)]
    else:
        return equal(value, wanted)
    return False if False in matches else None if None in matches else True


def matrix_rows(axes: dict, includes: list | None = None, excludes: list | None = None) -> list:
    """Product, exclusions, then non-overwriting includes, retaining possible runtime rows.

    Unknown axes stand for possible values, not empty arrays. Only a proven exclusion removes
    a row. Include filters compare original-axis leaves with expression equality; extras from
    later includes replace earlier extras, never the original values.
    Keys match without regard to case; replacing an extra keeps its first spelling.
    """
    if not axes and includes is None and excludes is None:
        return [{}]
    axis_names = {str(key).lower() for key in axes}
    vectors = ([values] if isinstance(values, Unknown) else values for values in axes.values())
    originals = [dict(zip(axes, values)) for values in product(*vectors)] if axes else []
    rows = [(row, dict(row)) for row in originals
            if isinstance(excludes, Unknown)
            or not any(all(str(key).lower() in axis_names for key in excluded) and matrix_match(row, excluded) is True
                       for excluded in excludes or [])]
    if isinstance(includes, Unknown):
        # It may enrich any product row or add a new row. Its unknown shape must not delete
        # finite axes, nor prove that an include-only matrix has no users.
        return [row for _, row in rows] + [includes]
    added = []
    for index, included in enumerate(includes or []):
        matched = False
        filters = {key: value for key, value in included.items() if str(key).lower() in axis_names}
        extras = {key: value for key, value in included.items() if str(key).lower() not in axis_names}
        for original, row in rows:
            match = matrix_match(original, filters)
            if match is True:
                matched = True
            elif match is False:
                continue
            row_names = {str(key).lower(): key for key in row}
            for key, value in extras.items():
                row[row_names.setdefault(str(key).lower(), key)] = (
                    value if match is True
                    else Unknown(f"matrix.include entry {index + 1} depends on runtime matrix values"))
        if not matched:
            added.append(dict(included))
    return [row for _, row in rows] + added


def resolved_matrix(matrix, evaluator):
    """Resolve each matrix part independently, keeping runtime-only parts unknown.

    A refused runtime lookup is unknown; an evaluated value of the wrong type, invalid JSON or
    unsupported syntax is malformed and remains a refusal. Callers choose which resulting
    properties their runner or cache contract needs; this reader selects no event or targets.
    """
    unresolved = {}

    def value(raw, where):
        try:
            return interpolate(raw, evaluator)
        except Unresolved as failure:
            unresolved[where] = raw
            return Unknown(f"matrix.{where} cannot be resolved: {failure}" if where != "matrix"
                           else f"matrix cannot be resolved: {failure}")

    matrix = value(matrix, "matrix")
    if isinstance(matrix, Unknown):
        return [matrix], unresolved
    if not isinstance(matrix, dict):
        raise Refused(f"matrix is not an object: {matrix!r}")
    parts = {key: value(raw, key) for key, raw in matrix.items()}
    for key, part in parts.items():
        if isinstance(part, Unknown):
            continue
        if not isinstance(part, list):
            raise Refused(f"matrix.{key} is not an array: {part!r}")
        if key in ("include", "exclude") and any(not isinstance(entry, dict) for entry in part):
            raise Refused(f"matrix.{key} entries must be objects: {part!r}")
    included, excluded = parts.pop("include", None), parts.pop("exclude", None)
    return matrix_rows(parts, included, excluded), unresolved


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
                    if isinstance(result, Unknown):
                        known(result)
                    if isinstance(result, dict):
                        key = next((k for k in result if str(k).lower() == part.lower()), None)
                        result = result[key] if key is not None else None
                    else:
                        result = None
            else:
                self.take("[")
                idx = self.either()
                self.take("]")
                if isinstance(result, Unknown):
                    known(result)
                if isinstance(result, dict):
                    key = next((k for k in result if str(k).lower() == str(idx).lower()), None)
                    result = result[key] if key is not None else None
                elif isinstance(result, list) and isinstance(idx, (int, float)):
                    i = int(idx)
                    result = result[i] if 0 <= i < len(result) else None
                else:
                    result = None
        return known(result)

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
            if isinstance(value, Unknown):
                known(value)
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
                refusal = Refused if parts[0].lower() == "matrix" else Unresolved
                raise refusal(f"context {path} is outside the modelled contexts")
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
    """Keep literal and whole-expression values typed, and write embedded values as text."""
    if not isinstance(text, str):
        return text
    stripped = text.strip()
    whole = EMBEDDED.match(stripped)
    # fullmatch could backtrack past the first closing delimiter and join several expressions.
    if whole and whole.end() == len(stripped):
        return evaluator.evaluate(whole.group(1))
    return EMBEDDED.sub(lambda m: text_of(evaluator.evaluate(m.group(1))), text)


def workflow_inputs(document, given, context):
    """Known typed workflow_call inputs, including defaults. A passed runtime expression
    replaces its default with an unknown input, never with expression text."""
    triggers = document.get("on", document.get(True)) or {}
    declared = ((triggers.get("workflow_call") if isinstance(triggers, dict) else None) or {}).get("inputs") or {}
    defaults = {"boolean": False, "number": 0, "string": ""}
    values = {str(name): (spec or {}).get("default", defaults.get((spec or {}).get("type"), ""))
              for name, spec in declared.items()}
    values.update({str(name): value for name, value in given.items()})
    passed = {}
    for name, value in values.items():
        try:
            passed[name] = interpolate(value, Evaluator(context))
        except Refused:
            pass
    return passed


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
