"""Shared GitHub expression, matrix and caller-input reader.

The Bazel graph owns CI selection (.github/scripts/ci-targets/targets.py). This module evaluates
literal workflow contexts for the readers that import it, ci-route.test.sh's reading of every
job's `if:` among them; it decides no route.
"""

import json
import re
from collections.abc import Callable, Iterator
from itertools import product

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


# Read only explicitly modelled contexts. An unresolved reference is never false or empty
# selection. Callers supply their concrete workflow, job, matrix and event values.
MODELLED = re.compile(r"github\.event_name|github\.ref|github\.sha|github\.run_id|github\.run_attempt"
                      r"|github\.triggering_actor|github\.job"
                      r"|github\.repository|github\.event\.pull_request\.number|github\.event\.pull_request\.draft"
                      r"|github\.event\.pull_request\.base\.sha|github\.event\.pull_request\.head\.repo\.full_name"
                      r"|github\.event\.pull_request\.head\.sha|github\.event\.action|github\.event\.label\.name"
                      r"|github\.event\.changes\.(?:title|body)"
                      r"|github\.event\.workflow_run\.(?:event|conclusion|head_repository\.full_name)"
                      r"|github\.event\.merge_group\.base_sha|github\.workflow"
                      r"|runner\.temp|inputs\.[A-Za-z0-9_-]+|vars\.[A-Za-z0-9_-]+|matrix(?:\.[A-Za-z0-9_-]+)*"
                      r"|env\.CI_DAILY_PAIR"
                      r"|steps\.[A-Za-z0-9_-]+\.outputs(?:\.[A-Za-z0-9_-]+)?|steps\.[A-Za-z0-9_-]+\.outcome"
                      r"|needs\.[A-Za-z0-9_-]+(?:\.result|\.outputs(?:\.[A-Za-z0-9_-]+)?)?", re.I)


class Skipped(dict):
    """The outputs of a step its `if:` skipped: any one of them reads as null, and the whole as
    an empty object, as GitHub reads them."""


class Succeeded(dict):
    """The steps of a called job, or the jobs a job needs, as --steps, --jobs and --ci-jobs read
    them: a run where every step and job before succeeded, so any of them not held here reads as
    one whose outcome or result is success and which wrote no output."""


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
    def __init__(self, context, *, failure=False, cancelled=False):
        self.context = context
        self.status = {"always": True, "success": not (failure or cancelled), "failure": failure,
                       "cancelled": cancelled}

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
            if function.lower() in self.status:
                return self.status[function.lower()]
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
        if function == "startswith" and len(args) == 2:
            return starts_with(*args)
        if function == "format":
            return formatted(args[0], args[1:])
        raise Refused(f"function {function} with {len(args)} arguments is not modelled")

    def lookup(self, path):
        parts = path.split(".")
        # A repository variable reads from the context's vars where the caller gives them, and
        # otherwise as unset, as on a repository that sets none: GitHub reads an unset one as empty.
        if parts[0].lower() == "vars":
            given = (self.context.get("vars") or {}) if isinstance(self.context, dict) else {}
            name = ".".join(parts[1:]).lower()
            return next((str(value) for key, value in given.items() if str(key).lower() == name), "")
        value = self.context
        for at, part in enumerate(parts):
            if isinstance(value, Unknown):
                known(value)
            if part == "*":
                if not isinstance(value, list):
                    raise Refused(f"{'.'.join(parts[:at])} is no array in {path}")
                rest = ".".join(parts[at + 1:])
                return [Evaluator(element).lookup(rest) if rest else element for element in value]
            if isinstance(value, Skipped):
                return None
            if isinstance(value, Succeeded) and not any(str(k).lower() == part.lower() for k in value):
                rest = [name.lower() for name in parts[at + 1:]]
                if rest in (["outcome"], ["result"]):
                    return "success"
                if len(rest) == 2 and rest[0] == "outputs":
                    return ""
                raise Refused(f"context {path} is outside the modelled contexts")
            # A property is found in any case, as GitHub's context dictionaries find it.
            key = next((k for k in value if str(k).lower() == part.lower()), None) if isinstance(value, dict) else None
            if key is None:
                if at >= 2 and path.lower() == "github.event.changes.title":
                    return None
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


def starts_with(search, prefix):
    """startsWith() as GitHub defines it: both values are primitives cast to strings as text_of
    writes them (null as nothing, a boolean as true or false, a whole number without a fraction),
    compared ignoring case; an array or an object on either side is false, never an error."""
    if isinstance(search, (dict, list)) or isinstance(prefix, (dict, list)):
        return False
    return text_of(search).lower().startswith(text_of(prefix).lower())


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


# Take }} before another character. Otherwise take the longest quoted string that leaves a }}
# at or after its end, as literal characters reach any later }}; a string may also end at the
# first quote of a doubled pair. Else take one literal character. Both suffix tables take
# constant work per position; opener searches resume after each match, and an opener with no
# end stays literal.
def embedded_expressions(text: str) -> Iterator[tuple[int, int, int, int]]:
    """Yield (expression start, body start, body end, expression end) in text order."""
    start = text.find("${{")
    if start < 0:
        return
    last_close = text.rfind("}}", start + 3)
    if last_close < 0:
        return
    length = len(text)
    quoted_tail = [None] * (length + 1)
    for at in range(length - 1, -1, -1):
        if text[at] != "'":
            quoted_tail[at] = quoted_tail[at + 1]
        elif at + 1 < length and text[at + 1] == "'" and quoted_tail[at + 2] is not None:
            quoted_tail[at] = quoted_tail[at + 2]
        elif at + 1 <= last_close:
            quoted_tail[at] = at + 1

    expression_end = [None] * (length + 1)
    for at in range(length - 1, -1, -1):
        if text.startswith("}}", at):
            expression_end[at] = at + 2
            continue
        tail = quoted_tail[at + 1] if text[at] == "'" else None
        end = expression_end[tail] if tail is not None else None
        expression_end[at] = end if end is not None else expression_end[at + 1]

    while start >= 0:
        end = expression_end[start + 3]
        if end is None:
            return
        yield start, start + 3, end - 2, end
        start = text.find("${{", end)


def substitute_embedded(text: str, replace: Callable[[tuple[int, int, int, int]], str]) -> str:
    """Replace each expression with the text its span's callback returns."""
    parts, previous = [], 0
    for span in embedded_expressions(text):
        parts.append(text[previous:span[0]])
        parts.append(replace(span))
        previous = span[3]
    if not parts:
        return text
    parts.append(text[previous:])
    return "".join(parts)


def interpolate(text, evaluator):
    """Keep literal and whole-expression values typed, and write embedded values as text."""
    if not isinstance(text, str):
        return text
    stripped = text.strip()
    if stripped.startswith("${{"):
        whole = next(embedded_expressions(stripped), None)
        if whole is not None and whole[3] == len(stripped):
            return evaluator.evaluate(stripped[whole[1]:whole[2]])
    return substitute_embedded(text, lambda span: text_of(evaluator.evaluate(text[span[1]:span[2]])))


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


def evaluated_env(step, evaluator):
    return {str(name): text_of(interpolate(value, evaluator))
            for name, value in (step.get("env") or {}).items()}


