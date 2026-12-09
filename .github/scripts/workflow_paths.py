"""What a GitHub Actions workflow's path filters cover, read as GitHub reads them: a walk of the
repository's files, a path glob as a regex, an ordered pattern list where `!` negates, and a
workflow's events; the YAML helpers those checks use: a mapping's repeated scalar keys
(repeated_keys), a loader that records where each key is written and the alias it is written as
(KeyMarkLoader, whose record rule 4 of check-workflow-files.sh reads), a loader that refuses
scalar keys with repeated raw text and aliased merge keys (UniqueKeyLoader), and the composed-node
readers (mapping_get, scalar) that rules 5 and 6 of check-workflow-files.sh use. Rule 7
(postgres_service_steps.py) and rule 10 (bun_test_steps.py) import those readers themselves. And
what a Docker build's context holds: a `.dockerignore` read
as Docker reads it, the instructions of a Dockerfile, the sources and the destination of a COPY
or ADD, and the bind mounts of a RUN, each read one way for each check that reads them.
The workflow checks also share the expression and finite-matrix readers below.

check-image-trigger-paths.sh and check-image-build-inputs.sh import it from the repository they
check, running
`PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3` from that repository's root.
check-workflow-files.sh imports it from beside its own file, which a test fixture's link to that
script leads back to.
"""

import json
import posixpath
import re
import shlex
from collections.abc import Callable, Iterator
from itertools import product
from pathlib import Path

import yaml

# A quoted expression string doubles a single quote to escape it.
STRING = r"'(?:[^']|'')*'"
TOKEN = re.compile(r"""\s*(?:
    (?P<string>""" + STRING + r""")
  | (?P<number>-?\d+(?:\.\d+)?)
  | (?P<op>==|!=|&&|\|\||!|\(|\)|\[|\]|,|\.)
  | (?P<name>[A-Za-z_][A-Za-z0-9_-]*(?:\.(?:\*|[A-Za-z_][A-Za-z0-9_-]*))*)
)""", re.X)
MODELLED = re.compile(r"github\.event_name|github\.ref|github\.sha|github\.run_id|github\.run_attempt"
                      r"|github\.event\.pull_request\.number|github\.event\.pull_request\.draft"
                      r"|github\.event\.pull_request\.base\.sha|github\.event\.merge_group\.base_sha"
                      r"|runner\.temp|inputs\.[A-Za-z0-9_-]+|vars\.[A-Za-z0-9_-]+|matrix(?:\.[A-Za-z0-9_-]+)*"
                      r"|steps\.[A-Za-z0-9_-]+\.outputs(?:\.[A-Za-z0-9_-]+)?|steps\.[A-Za-z0-9_-]+\.outcome"
                      r"|needs\.[A-Za-z0-9_-]+(?:\.result|\.outputs(?:\.[A-Za-z0-9_-]+)?)?", re.I)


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


class Skipped(dict):
    """A skipped step's outputs read as null."""


class Succeeded(dict):
    """Missing jobs or steps succeeded and wrote no outputs."""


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
            if isinstance(value, Skipped):
                return None
            if isinstance(value, Succeeded) and not any(str(k).lower() == part.lower() for k in value):
                rest = [name.lower() for name in parts[at + 1:]]
                if rest in (["outcome"], ["result"]):
                    return "success"
                if len(rest) == 2 and rest[0] == "outputs":
                    return ""
                raise Refused(f"context {path} is outside the modelled contexts")
            key = next((k for k in value if str(k).lower() == part.lower()), None) if isinstance(value, dict) else None
            if key is None:
                if at == 3 and len(parts) == 4 and parts[0].lower() in ("steps", "needs") and parts[2].lower() == "outputs":
                    return ""
                refusal = Refused if parts[0].lower() == "matrix" else Unresolved
                raise refusal(f"context {path} is outside the modelled contexts")
            value = value[key]
        return value


def text_of(value):
    """A value as GitHub writes it into a string, output or input."""
    if isinstance(value, bool):
        return "true" if value else "false"
    if value is None:
        return ""
    if isinstance(value, float) and value.is_integer():
        return str(int(value))
    return str(value)


FORMAT_PART = re.compile(r"\{\{|\}\}|\{([0-9]+)\}|[{}]")


def formatted(template, values):
    """GitHub's format(): numbered arguments and doubled braces, refusing unknown braces."""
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


EMBEDDED = re.compile(r"\$\{\{((?:" + STRING + r"|.)*?)\}\}", re.S)


def interpolate(text, evaluator):
    """Keep literal and whole-expression values typed, and write embedded values as text."""
    if not isinstance(text, str):
        return text
    stripped = text.strip()
    whole = EMBEDDED.match(stripped)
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
    """Read a job or step condition, refusing an empty or unsupported condition."""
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


SKIP_DIRS = {".git", ".jj", "node_modules", ".venv", "vendor"}
# The checks main's ruleset requires, by check run name: the one list every checker reads them
# from (.github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs, the
# sentence "Main's ruleset requires ci-ok and pr-title"). private-names joins the ruleset once its
# pull_request_target workflow reports it.
REQUIRED_CHECKS = ("ci-ok", "pr-title", "private-names")
# The required checks ci.yaml posts on a merge group, each mapped to the workflow whose job of the
# check's own id posts it on a pull request's head
# (.github/ci-notes/ci.md#the-private-names-job-on-a-merge-group). Each one's ci.yaml job runs where
# MERGE_GROUP_CHECK_JOB_IF holds, on a group's first attempt (MERGE_GROUP_CHECK_IF) and on a
# scheduled run (SCHEDULE_IF), and carries the name merge_group_check_name gives it, which is the
# check where MERGE_GROUP_CHECK_IF holds and `<check> (schedule)` on a scheduled run: GitHub
# evaluates no name for a job it skips, so every other run posts the expression's text and never
# the check's name, a skip hands no event a passing required check, and a run no merge group
# started carries no check of the required name. Those two jobs are the only ones that may carry
# the check's name (check-workflow-files.sh, rule 9).
MERGE_GROUP_CHECKS = {"private-names": ".github/workflows/private-names.yaml"}
MERGE_GROUP_CHECK_IF = "github.event_name == 'merge_group' && github.run_attempt == '1'"
SCHEDULE_IF = "github.event_name == 'schedule'"
MERGE_GROUP_CHECK_JOB_IF = f"({MERGE_GROUP_CHECK_IF}) || {SCHEDULE_IF}"


def merge_group_check_name(check: str) -> str:
    return (f"${{{{ {MERGE_GROUP_CHECK_IF} && '{check}' || {SCHEDULE_IF} && '{check} (schedule)' || "
            f"'{check} (not run)' }}}}")


def walk(root: Path = Path(".")) -> list[str]:
    """Every file under root, as a path relative to the working directory. It walks the tree rather
    than asking git, so an unsnapshotted change cannot read green locally."""
    found = []
    stack = [root]
    while stack:
        for entry in sorted(stack.pop().iterdir()):
            if entry.is_symlink() and entry.is_dir():
                continue
            if entry.is_dir():
                if entry.name not in SKIP_DIRS:
                    stack.append(entry)
            else:
                found.append(entry.as_posix())
    return found


def glob_regex(pattern: str) -> re.Pattern:
    """A path glob as a regex over a repository-relative path: `**` spans directories, `*` and `?`
    stay inside one, and `[...]` is a class. `{` and `}` read as literal characters, where GitHub
    documents no meaning for them, so a check refuses them in a `paths` list (unread_patterns),
    as it does `?`, `+` and `\\`, which GitHub reads another way. A .dockerignore line and a COPY
    source read the same: Docker matches them with Go's filepath.Match, where `{` is a literal
    character."""
    out, index = "", 0
    while index < len(pattern):
        if pattern.startswith("**/", index):
            out += "(?:.*/)?"
            index += 3
        elif pattern.startswith("**", index):
            out += ".*"
            index += 2
        elif pattern[index] == "*":
            out += "[^/]*"
            index += 1
        elif pattern[index] == "?":
            out += "[^/]"
            index += 1
        elif pattern[index] == "[" and "]" in pattern[index + 1 :]:
            end = pattern.index("]", index + 1)
            out += pattern[index : end + 1]
            index = end + 1
        else:
            out += re.escape(pattern[index])
            index += 1
    return re.compile(out)


def dockerignore_filter(path: str | None):
    if path is None:
        return lambda _: False
    rules = []
    for line in docker_lines(read_docker_file(path)):
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        negated = line.startswith("!")
        pattern = posixpath.normpath(line.removeprefix("!").lstrip("/"))
        rules.append((negated, glob_regex(pattern)))

    def ignored(relative: str) -> bool:
        parts = relative.split("/")
        prefixes = ["/".join(parts[: n + 1]) for n in range(len(parts))]
        dropped = False
        for negated, regex in rules:
            if any(regex.fullmatch(prefix) for prefix in prefixes):
                dropped = not negated
        return dropped

    return ignored


def read_docker_file(path: str | Path) -> str:
    """The text of a Dockerfile or a .dockerignore as its bytes hold it: read with no translation of
    its line ends, which Path.read_text would make, turning a lone carriage return into a line
    feed before docker_lines reads it."""
    with open(path, newline="") as file:
        return file.read()


def docker_lines(text: str) -> list[str]:
    """The lines of a Dockerfile or a .dockerignore as Docker reads them: Go's bufio.ScanLines,
    which BuildKit's parser and the .dockerignore reader scan with, ends a line at a line feed
    alone and drops one carriage return before it. So a vertical tab, a form feed or a lone
    carriage return stays in its line, where str.splitlines would end one there, and inside an
    instruction it is white space (INSTRUCTION_WORD_END). Read the text with read_docker_file."""
    lines = text.split("\n")
    if lines[-1] == "":
        lines.pop()
    return [line.removesuffix("\r") for line in lines]


class DockerfileUnreadable(ValueError):
    pass


# The white space that ends the word of a Dockerfile instruction: BuildKit's reWhitespace
# (frontend/dockerfile/parser/parser.go), at which its splitCommand splits the trimmed instruction
# once, into the command and its arguments. So `COPY<tab>src dst` is a COPY, as Docker reads it.
INSTRUCTION_WORD_END = re.compile(r"[\t\v\f\r ]+")


def _command(instruction: str) -> tuple[str, str]:
    command, *arguments = INSTRUCTION_WORD_END.split(instruction.strip(), maxsplit=1)
    return command.upper(), "".join(arguments).strip()


def dockerfile_instructions(text: str) -> Iterator[tuple[int, str, str]]:
    """(line, command, arguments) of each instruction of a Dockerfile, as Docker reads one: its
    lines as BuildKit ends them (docker_lines), comment lines dropped, also inside a continuation,
    continuation lines joined, blank lines skipped, the command in upper case and ended by any white
    space (_command), the line the one the instruction starts on. check-image-trigger-paths.sh
    reads the context sources of each, and check-image-build-inputs.sh where each puts them."""
    pending, start = "", 0
    for number, raw in enumerate(docker_lines(text), start=1):
        stripped = raw.strip()
        if not pending:
            start = number
        if stripped.startswith("#") or (not pending and not stripped):
            continue
        if stripped.endswith("\\"):
            pending += stripped[:-1] + " "
            continue
        command, arguments = _command(pending + stripped)
        pending = ""
        yield start, command, arguments
    if pending:
        yield start, *_command(pending)


def instruction_flags(arguments: str) -> tuple[list[str], str]:
    """Leading Dockerfile flags and the untouched command or operand text after them."""
    flags = []
    while arguments.startswith("--"):
        match = re.match(r"""(--[\w-]+(?:=(?:"[^"]*"|'[^']*'|[^\s]+))?)\s+""", arguments)
        if not match:
            raise DockerfileUnreadable("unparseable instruction flags; write each as --name=value")
        flags.extend(shlex.split(match.group(1)))
        arguments = arguments[match.end():].lstrip()
    return flags, arguments


def copy_operands(arguments: str, *, include_from: bool = False) -> tuple[list[str], str] | None:
    flags, arguments = instruction_flags(arguments)
    if any(flag.startswith("--from=") for flag in flags) and not include_from:
        return None
    if arguments.startswith("["):
        try:
            entries = json.loads(arguments)
        except json.JSONDecodeError as error:
            raise DockerfileUnreadable(
                f"malformed JSON-array form: {error.msg}; write it as valid JSON, or as a "
                f"plain argument list"
            ) from error
    else:
        try:
            entries = shlex.split(arguments)
        except ValueError as error:
            raise DockerfileUnreadable(
                f"unparseable: {error}; balance its quotes so a shell could read it"
            ) from error
    if not isinstance(entries, list) or len(entries) < 2:
        raise DockerfileUnreadable("no source and destination; give it both")
    sources = []
    for source in entries[:-1]:
        if "://" in source or source.startswith("git@"):
            continue
        if source.startswith("<<"):
            raise DockerfileUnreadable(
                "a heredoc source, which this check cannot read; write the content into a "
                "file the context carries, and COPY that"
            )
        sources.append(source)
    return sources, entries[-1]


def mount_options(arguments: str) -> Iterator[dict[str, str]]:
    """Options of RUN's leading --mount flags, never mount-like words in its shell command."""
    flags, _ = instruction_flags(arguments)
    for flag in flags:
        if flag.startswith("--mount="):
            yield dict(
                item.split("=", 1) if "=" in item else (item, "")
                for item in flag[len("--mount="):].split(",")
            )


def bind_mounts(arguments: str) -> list[tuple[str, str | None]]:
    mounts = []
    for options in mount_options(arguments):
        if options.get("type", "bind") == "bind" and "from" not in options:
            source = options.get("source", options.get("src", "."))
            target = options.get("target", options.get("dst", options.get("destination")))
            mounts.append((source, target))
    return mounts


def named_context_sources(command: str, arguments: str) -> list[tuple[str, str]]:
    """(from name, source) for COPY/ADD and RUN mounts that read a stage or named context.

    The caller decides whether a name is a declared context or a stage/image reference.
    Main-context sources stay in copy_operands and bind_mounts.
    """
    if command not in {"COPY", "ADD", "RUN"}:
        return []
    if command in {"COPY", "ADD"}:
        flags, _ = instruction_flags(arguments)
        names = [flag.removeprefix("--from=") for flag in flags if flag.startswith("--from=")]
        if not names:
            return []
        if len(names) != 1:
            raise DockerfileUnreadable("multiple --from flags; name one source context")
        operands = copy_operands(arguments, include_from=True)
        return [(names[0], source) for source in operands[0]]
    found = []
    for options in mount_options(arguments):
        if "from" in options:
            if options.get("type", "bind") not in {"bind", "cache"}:
                raise DockerfileUnreadable("from= on an unsupported mount type")
            found.append((options["from"], options.get("source", options.get("src", "."))))
    return found


class Filter:
    """An ordered pattern list where the last match wins and `!` negates, as GitHub reads
    `paths`. `everything` is an event with no path filter."""

    def __init__(self, patterns: list[str] | None, ignore: bool = False):
        self.everything = patterns is None
        self.ignore = ignore
        self.rules = [
            (p.startswith("!"), glob_regex(p.removeprefix("!"))) for p in (patterns or [])
        ]

    def covers(self, path: str) -> bool:
        if self.everything:
            return True
        matched = False
        for negated, regex in self.rules:
            if regex.fullmatch(path):
                matched = not negated
        return not matched if self.ignore else matched


def events(document: dict) -> dict:
    """The workflow's `on:` as a mapping; YAML 1.1 reads a bare `on` key as True."""
    triggers = document.get("on", document.get(True))
    if isinstance(triggers, str):
        return {triggers: None}
    if isinstance(triggers, list):
        return {name: None for name in triggers}
    return triggers if isinstance(triggers, dict) else {}


def unread_patterns(patterns: list) -> list:
    """The patterns glob_regex would misread as GitHub reads them: GitHub's filter patterns give
    `?` and `+` regex meanings (zero or one, one or more of the preceding character) and read `\\`
    as an escape
    (https://docs.github.com/en/actions/writing-workflows/workflow-syntax-for-github-actions#filter-pattern-cheat-sheet),
    and that cheat sheet documents no meaning for `{` or `}`, which glob_regex reads literally.
    A check refuses these rather than guess."""
    return [p for p in patterns if any(char in str(p) for char in "?+\\{}")]


# The YAML tag of a plain `<<` merge key.
MERGE_TAG = "tag:yaml.org,2002:merge"


def repeated_keys(
    node: yaml.MappingNode, normal: Callable[[yaml.ScalarNode], str | None]
) -> Iterator[tuple[int, int]]:
    """Yield a (first, repeat) position pair for each repeated scalar key, in written order.
    The positions index this mapping's node.value.
    Keys repeat when `normal` returns the same text for them; None and non-scalar keys are not
    compared. Only this mapping is read, not its children. check-workflow-files.sh compares
    upper-cased ScalarNode.value strings; UniqueKeyLoader uses written_key's raw key text and
    merge-tag exclusion."""
    first_seen: dict[str, int] = {}
    for position, (name, _) in enumerate(node.value):
        if not isinstance(name, yaml.ScalarNode):
            continue
        key = normal(name)
        if key is None:
            continue
        if key in first_seen:
            yield first_seen[key], position
        else:
            first_seen[key] = position


class KeyMarkLoader(yaml.SafeLoader):
    """yaml.SafeLoader recording, on each mapping node it composes, where each of its keys is
    written and the alias it is written as, if any (`key_marks`, in the order of node.value).
    PyYAML composes an alias as the node its anchor composed, which carries only the anchor's line,
    so the node alone cannot say on which line a key written as an alias stands."""

    def compose_node(self, parent, index):
        # A mapping's key is composed with no index; its value with the key as the index.
        if isinstance(parent, yaml.MappingNode) and index is None:
            event = self.peek_event()
            alias = event.anchor if isinstance(event, yaml.AliasEvent) else None
            parent.__dict__.setdefault("key_marks", []).append((event.start_mark, alias))
        return super().compose_node(parent, index)


def key_mark(node: yaml.MappingNode, position: int) -> tuple[yaml.Mark, str | None]:
    """Where the key at `position` of a mapping is written, and the alias it is written as or None:
    the record KeyMarkLoader kept while it composed the node. The node must be one that
    KeyMarkLoader, or a loader built on it, composed: no other node holds the record."""
    return node.__dict__["key_marks"][position]


def written_key(name: yaml.ScalarNode) -> str | None:
    """The raw ScalarNode.value for comparison, or None for a merge-tagged key."""
    return None if name.tag == MERGE_TAG else name.value


def mapping_get(node: object, key: str) -> object:
    if not isinstance(node, yaml.MappingNode):
        return None
    for name, value in node.value:
        if isinstance(name, yaml.ScalarNode) and name.value == key:
            return value
    return None


def scalar(node: object) -> str | None:
    return node.value.strip() if isinstance(node, yaml.ScalarNode) else None


def one_line(text: object) -> str:
    return " ".join(str(text).split())


class UniqueKeyLoader(KeyMarkLoader):
    """Refuse repeated written scalar keys in each composed mapping at any depth.

    Compare raw ScalarNode.value strings, excluding merge-tagged keys (written_key). Check during
    composition, before PyYAML 6.0.2's flatten_mapping mutates mapping nodes during merge construction
    (https://github.com/yaml/pyyaml/blob/6.0.2/lib/yaml/constructor.py).
    This keeps keys supplied by a merge out of this written-key test. A written key may therefore
    override a merged key. Refuse an alias targeting a merge-tagged scalar in key position before
    composing that alias.

    Repetition diagnostics use KeyMarkLoader's per-position marks and alias names. They carry no
    stream mark or snippet; the caller chooses how to attribute the error to its input."""

    def compose_node(self, parent, index):
        if isinstance(parent, yaml.MappingNode) and index is None and self.check_event(yaml.AliasEvent):
            event = self.peek_event()
            merge = self.anchors.get(event.anchor)
            if isinstance(merge, yaml.ScalarNode) and merge.tag == MERGE_TAG:
                raise yaml.composer.ComposerError(
                    problem=f"the mapping key '<<' of line {event.start_mark.line + 1} is the merge key of line "
                            f"{merge.start_mark.line + 1} written as an alias (*{event.anchor}): "
                            f"this loader does not support aliased merge keys")
        return super().compose_node(parent, index)

    def compose_mapping_node(self, anchor):
        node = super().compose_mapping_node(anchor)
        for first, repeat in repeated_keys(node, written_key):
            (mark, alias), (first_mark, _) = key_mark(node, repeat), key_mark(node, first)
            written = f", written as the alias *{alias}," if alias is not None else ""
            raise yaml.composer.ComposerError(
                problem=f"the mapping key '{node.value[repeat][0].value}' of line {mark.line + 1}{written} is the key "
                        f"of line {first_mark.line + 1} again: this loader refuses repeated written scalar keys")
        return node
