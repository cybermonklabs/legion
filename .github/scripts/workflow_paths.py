"""What a GitHub Actions workflow's path filters cover, read as GitHub reads them: a walk of the
repository's files, a path glob as a regex, an ordered pattern list where `!` negates, and a
workflow's events; the YAML those filters are written in, read as strictly as GitHub reads it: a
mapping's repeated keys, a loader that refuses a file holding one, and the composed-node readers
(mapping_get, scalar) that rules 5 and 6 of check-workflow-files.sh use. Rule 7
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


def equal(a, b):
    if isinstance(a, str) and isinstance(b, str):
        return a.lower() == b.lower()
    return a == b


def matrix_rows(axes: dict, includes: list | None = None, excludes: list | None = None) -> list:
    """Expand finite axes and apply GitHub's exclusions and non-overwriting includes."""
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
                raise Refused(f"context {path} is outside the modelled contexts")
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
    """Keep a whole expression's value typed, and write embedded values as text."""
    text = str(text)
    stripped = text.strip()
    whole = EMBEDDED.match(stripped)
    if whole and whole.end() == len(stripped):
        return evaluator.evaluate(whole.group(1))
    return EMBEDDED.sub(lambda m: text_of(evaluator.evaluate(m.group(1))), text)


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


# The tag a plain `<<` key resolves to: a YAML merge key, which hands its mapping's keys to the
# mapping it is written in rather than being one of them.
MERGE_TAG = "tag:yaml.org,2002:merge"


def repeated_keys(
    node: yaml.MappingNode, normal: Callable[[yaml.ScalarNode], str | None]
) -> Iterator[tuple[yaml.ScalarNode, yaml.ScalarNode]]:
    """Each key of one composed mapping that repeats an earlier key of that same mapping, as the
    node of its first copy and the node of the repeat, in the order they are written. Two keys are
    one key when `normal` gives them the same text; a key it gives None is compared with none,
    and so is a key that is not a scalar. The mapping alone is read, not the nodes below it:
    whoever walks a tree calls this on each mapping of it. check-workflow-files.sh folds keys to
    upper case, as GitHub's workflow parser compares them; UniqueKeyLoader compares them exactly,
    as js-yaml does."""
    first_seen: dict[str, yaml.ScalarNode] = {}
    for name, _ in node.value:
        if not isinstance(name, yaml.ScalarNode):
            continue
        key = normal(name)
        if key is None:
            continue
        first = first_seen.setdefault(key, name)
        if first is not name:
            yield first, name


def written_key(name: yaml.ScalarNode) -> str | None:
    """A key as js-yaml compares it: its text exactly, and a merge key not at all, since js-yaml
    lets a mapping hold any number of `<<` keys (lib/loader.js, storeMappingPair)."""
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


class UniqueKeyLoader(yaml.SafeLoader):
    """yaml.SafeLoader, refusing a mapping that holds one key twice. yaml.safe_load keeps the last
    copy and reports nothing, so a second `jobs:` would leave the mapping holding that copy
    and nothing else; js-yaml and GitHub's workflow parser both refuse the file instead, and so
    does this loader, in a mapping at any depth.

    Only the keys written in a mapping are compared: a key a merge key (`<<`) supplies may be
    overridden by one written beside it, as js-yaml allows. So the test runs as each mapping node
    is composed, when it holds exactly what was written, and not in the constructor, whose
    flatten_mapping rewrites a mapping's node in place once another mapping merges it, which can
    be before that mapping is itself constructed. Anchors and aliases read as yaml.safe_load reads
    them: an alias is the node its anchor composed, tested once. The refusal names both lines
    itself and carries no mark, whose snippet would only repeat the line, and whose stream name is
    `<unicode string>` for the text every reader passes, where the reader names the file."""

    def compose_mapping_node(self, anchor):
        node = super().compose_mapping_node(anchor)
        for first, repeat in repeated_keys(node, written_key):
            raise yaml.composer.ComposerError(
                problem=f"the mapping key '{repeat.value}' of line {repeat.start_mark.line + 1} is the key of "
                        f"line {first.start_mark.line + 1} again: js-yaml and "
                        f"GitHub's workflow parser refuse a repeated key, where yaml.safe_load keeps the last "
                        f"copy and reports nothing")
        return node
