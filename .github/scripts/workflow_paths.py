"""What a GitHub Actions workflow's path filters cover, read as GitHub and dorny/paths-filter read
them: a walk of the repository's files, a path glob as a regex, an ordered pattern list where `!`
negates, a dorny/paths-filter filter under its predicate quantifier, and a workflow's events; the
YAML those filters are written in, read as strictly as those readers read it: a mapping's repeated
keys, a loader that refuses a file holding one, and the composed-node readers (mapping_get,
scalar) that rules 5 and 6 of check-workflow-files.sh use. Rule 7 (postgres_service_steps.py) and
rule 10 (bun_test_steps.py) import those readers themselves. And what a Docker build's context
holds: a `.dockerignore` read
as Docker reads it, the instructions of a Dockerfile, the sources and the destination of a COPY
or ADD, and the bind mounts of a RUN, each read one way for each check that reads them.

check-image-trigger-paths.sh, check-image-build-inputs.sh and check-ci-filters.sh (through
ci_filter_coverage.py) import it from the repository they check, running
`PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3` from that repository's root.
check-workflow-files.sh imports it from beside its own file, which a test fixture's link to that
script leads back to.
"""

import json
import posixpath
import re
import shlex
from collections.abc import Callable, Iterator
from pathlib import Path

import yaml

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
# the check's name (check-workflow-files.sh, rule 9), and check-workflow-secrets.py reads the head's
# workflow from here.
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
    """A path glob as a regex over a repository-relative path, with picomatch's meaning — the
    matcher dorny/paths-filter runs (https://github.com/micromatch/picomatch#globbing-features):
    `**` spans directories, `*` and `?` stay inside one. `{` and `}` read as literal characters,
    where picomatch expands `{a,b}` and GitHub documents no meaning for them, so a check refuses
    them in either (unread_patterns, unread_filter_patterns). GitHub's own `paths` agree except
    for `?`, `+` and `\\`, which unread_patterns finds. A .dockerignore line and a COPY source read
    the same: Docker matches them with Go's filepath.Match, where `{` is a literal character."""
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


def copy_operands(arguments: str) -> tuple[list[str], str] | None:
    if arguments.startswith("["):
        try:
            entries = json.loads(arguments)
        except json.JSONDecodeError as error:
            raise DockerfileUnreadable(
                f"malformed JSON-array form: {error.msg}; write it as valid JSON, or as a "
                f"plain argument list"
            ) from error
        flags = []
    else:
        try:
            words = shlex.split(arguments)
        except ValueError as error:
            raise DockerfileUnreadable(
                f"unparseable: {error}; balance its quotes so a shell could read it"
            ) from error
        flags = [word for word in words if word.startswith("--")]
        entries = [word for word in words if not word.startswith("--")]
    if any(flag.startswith("--from=") for flag in flags):
        return None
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


def bind_mounts(arguments: str) -> list[tuple[str, str | None]]:
    try:
        words = shlex.split(arguments)
    except ValueError as error:
        raise DockerfileUnreadable(f"unparseable: {error}; balance its quotes so a shell could read it") from error
    mounts = []
    for word in words:
        if not word.startswith("--mount="):
            continue
        options = dict(
            item.split("=", 1) if "=" in item else (item, "")
            for item in word[len("--mount=") :].split(",")
        )
        if options.get("type", "bind") == "bind" and "from" not in options:
            source = options.get("source", options.get("src", "."))
            target = options.get("target", options.get("dst", options.get("destination")))
            mounts.append((source, target))
    return mounts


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


class PathsFilter:
    """One dorny/paths-filter filter, as v4.0.3 evaluates it (its `PredicateQuantifier`, the
    `SOME_WITH_EXCLUDES` case of its predicate and `createRuleItem`, at
    https://github.com/dorny/paths-filter/blob/ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d/src/filter.ts), under one of the two quantifiers this models.
    Under `some`, the default, a file matches when any pattern matches it; picomatch reads a
    leading `!` as "not this pattern", so there a `!` pattern matches every file outside it. Under
    `some-with-excludes` a file matches when a pattern without `!` matches it and no `!` pattern
    does, so a `!` pattern excludes."""

    QUANTIFIERS = ("some", "some-with-excludes")

    def __init__(self, patterns: list[str], quantifier: str):
        if quantifier not in self.QUANTIFIERS:
            raise ValueError(f"predicate-quantifier {quantifier} is not modelled")
        self.excludes = quantifier == "some-with-excludes"
        self.rules = [
            (p.startswith("!"), glob_regex(p.removeprefix("!"))) for p in patterns
        ]

    def covers(self, path: str) -> bool:
        if self.excludes:
            matched = [negated for negated, regex in self.rules if regex.fullmatch(path)]
            return False in matched and True not in matched
        return any(bool(regex.fullmatch(path)) != negated for negated, regex in self.rules)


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


def unread_filter_patterns(patterns: list) -> list:
    """The patterns glob_regex would misread as dorny/paths-filter reads them: picomatch expands a
    brace (`{a,b}`, `{a..c}`), which glob_regex reads as literal characters. A check refuses these
    rather than guess."""
    return [p for p in patterns if any(char in str(p) for char in "{}")]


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
    copy and reports nothing, so a second `ci_router:` holding only 'docs/**' would leave the
    filter that and nothing else; js-yaml, which dorny/paths-filter reads its filters with, and
    GitHub's workflow parser both refuse the file instead, and so does this loader, in a mapping
    at any depth.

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
                        f"line {first.start_mark.line + 1} again: js-yaml (dorny/paths-filter's reader) and "
                        f"GitHub's workflow parser refuse a repeated key, where yaml.safe_load keeps the last "
                        f"copy and reports nothing")
        return node


# The fast YAML loader when libyaml is compiled in, falling back to SafeLoader.
YAML_LOADER = getattr(yaml, "CSafeLoader", yaml.SafeLoader)

# The ways a line of shell runs or sources a script, or keeps its path in a variable to run later:
# the path as a command's first word (a line's start, or after `;`, `&`, `|`, `!`, `$(`, `( `, a
# shell keyword, exec, time, env's assignments, timeout's limit, or bash or sh with their flags,
# `bash -c '<path>'` among them), a `${{ ... }}` expression allowed as its first part
# (`${{ github.workspace }}/.github/scripts/<x>`); `source` or `.` followed, anywhere later on the
# line, by the path or the bare name, however a `$(...)` builds its directory; and a shell
# assignment (no space around the `=`) whose value ends in the path. A path named in a comment, a
# description or a Python string runs nothing and is no reach.
COMMAND_PLACE = (
    r"(?:^|[;&|!]|\$\(|\(\s|\b(?:then|do|else|if|while|until|exec|time)\s|\b(?:bash|sh)(?:\s+-\w+)*\s"
    r"|\btimeout\s+\S+\s|\benv(?:\s+\w+=\S*)*\s)\s*[\"']?(?:\$\{\{[^}]*\}\})?[^\s\"';&|()]*/"
)
SOURCED = r"(?:^|[\s;&|\"'])(?:source|\.)\s+[\"']?(?:.*/)?"
ASSIGNED = r"(?:^|[\s;&|])[A-Za-z_]\w*=.*/"
# A local action, at the root of the checkout or of another checkout inside it (`./base/`).
LOCAL_ACTION = re.compile(r"^\./(?:[^/]+/)*\.github/actions/([^/]+)/?$")


def runs_any(text: str, names: set[str]) -> list[str]:
    """The names among `names` that a line of shell text outside a comment runs or sources, by a
    path ending in that name in one of the places above."""
    found = set()
    for line in text.splitlines():
        if line.lstrip().startswith("#"):
            continue
        for name in names:
            end = re.escape(name) + r"(?![\w.-])"
            if any(re.search(place + end, line) for place in (COMMAND_PLACE, SOURCED, ASSIGNED)):
                found.add(name)
    return sorted(found)


def helper_reachers(helper: str = "gh-read.sh", root: Path = Path(".")) -> tuple[set[str], set[str]]:
    """The basenames of the scripts of .github/scripts that reach `helper`, `helper` itself among
    them, and the names of the actions of .github/actions whose steps' `run:` reaches one: a
    script reaches it when a line of it runs or sources `helper` or a script that does
    (runs_any), followed until nothing more joins. Test files and their libraries run no step's
    API call and are left out."""
    texts: dict[str, str] = {}
    for script in (root / ".github/scripts").glob("*.sh"):
        if script.name.endswith(".test.sh") or "test-lib" in script.name:
            continue
        try:
            texts[script.name] = script.read_text(errors="replace")
        except OSError:
            continue
    scripts = {helper}
    while True:
        joined = {name for name, text in texts.items() if name not in scripts and runs_any(text, scripts)}
        if not joined:
            break
        scripts |= joined
    actions: set[str] = set()
    for action in (root / ".github/actions").glob("*/action.y*ml"):
        try:
            doc = yaml.load(action.read_text(errors="replace"), Loader=YAML_LOADER)
        except (OSError, yaml.YAMLError):
            continue
        runs = doc.get("runs") if isinstance(doc, dict) else None
        steps = runs.get("steps") if isinstance(runs, dict) else None
        if not isinstance(steps, list):
            continue
        text = "\n".join(str(step.get("run", "")) for step in steps if isinstance(step, dict))
        if runs_any(text, scripts):
            actions.add(action.parent.name)
    return scripts, actions


# Generalised script reach for step-limits.py: every repository script under .github/scripts,
# .github/actions, scripts, or packages/*/scripts (test files, fixtures and non-scripts aside)
# that a workflow step, a local action or another reached script runs or sources.
_SKIP_SCRIPT_DIRS = {"testdata", "fixtures", "__fixtures__", "__tests__", "node_modules", "__pycache__"}
_TEST_SCRIPT_SUFFIXES = (
    ".test.sh", ".test.bash", ".test.ts", ".test.mts", ".test.js", ".test.mjs", ".test.cjs",
    ".test.py", "_test.go", "_test.py",
)
_NON_SCRIPT_SUFFIXES = (
    ".md", ".mdx", ".txt", ".json", ".jsonc", ".jsonl", ".yaml", ".yml", ".go", ".jq", ".toml",
    ".golden", ".patch", ".tsv", ".csv", ".log", ".png", ".jpg", ".svg", ".lock", ".html", ".css",
)
# The heredoc a line of shell starts: its first `<<` or `<<-` outside quotes that is no here-string
# (`<<<`), with the text before it (`before`, whose last command reads the body) and its delimiter
# (`end`), quoted or not. `echo "notes<<EOF" >> "$GITHUB_OUTPUT"` and `tr a b <<< foo` start none.
HEREDOC_START = re.compile(
    r"""^(?P<before>(?:[^'"\\<]|\\.|'[^']*'|"(?:[^"\\]|\\.)*"|<<<|<(?!<))*)"""
    r"""<<-?\s*(?P<quote>['"]?)(?P<end>[A-Za-z_][A-Za-z0-9_]*)(?P=quote)"""
)
_LAST_COMMAND = re.compile(r"&&|\|\||[;&|`]|\$\(|(?<!\$)[({]")
_SUBSHELL_CMD = re.compile(r"\$\(([^()]+)\)")
_ENV_ASSIGN = re.compile(r"^[A-Za-z_]\w*=(.*)$")
_SHELL_KEYWORDS = {"then", "do", "else", "elif", "if", "while", "until", "exec", "time", "!", "sudo"}
_INTERPRETERS = {"bash", "sh", "python3", "python", "bun", "node"}
_ACTION_PATH_VAR = re.compile(r"^(?:\$GITHUB_ACTION_PATH|\$\{GITHUB_ACTION_PATH\})/(.+)$")
_DIRNAME_VAR = re.compile(r"^\$\(dirname[^)]*\)/(.+)$")
_LEADING_VAR = re.compile(r"^(?:\$\{\{[^}]*\}\}|\$\{?[A-Za-z_]\w*\}?)/+")
_LEADING_DOTSLASH = re.compile(r"^(?:\./)+")


def is_test_script(path: Path) -> bool:
    """Whether `path` is a test file, test helper library or fixture excluded from script reach."""
    name = path.name
    if set(path.parts) & _SKIP_SCRIPT_DIRS:
        return True
    if name.endswith(_TEST_SCRIPT_SUFFIXES) or "test-lib" in name:
        return True
    return False


def repository_scripts(root: Path = Path(".")) -> set[str]:
    """Every non-test script path (POSIX, relative to `root`) under .github/scripts,
    .github/actions, scripts and packages/*/scripts."""
    resolved = root.resolve()
    found: set[str] = set()
    roots: list[Path] = []
    for rel in (".github/scripts", ".github/actions", "scripts"):
        base = resolved / rel
        if base.is_dir():
            roots.append(base)
    packages_dir = resolved / "packages"
    if packages_dir.is_dir():
        for pkg_scripts in sorted(packages_dir.glob("*/scripts")):
            if pkg_scripts.is_dir():
                roots.append(pkg_scripts)
    for base in roots:
        for path in base.rglob("*"):
            if not path.is_file():
                continue
            rel_path = path.relative_to(resolved)
            if is_test_script(rel_path):
                continue
            name = rel_path.name
            if name.endswith(_NON_SCRIPT_SUFFIXES):
                continue
            if rel_path.suffix == "" and name in {"README", "LICENSE", "Makefile"}:
                continue
            found.add(rel_path.as_posix())
    return found


def local_action_dir(uses: str, root: Path = Path(".")) -> Path | None:
    """The action directory under `root` for a local `uses:` (including `./base/.github/actions/<x>`
    from a second checkout, falling back to `root/.github/actions/<x>` where the second checkout
    directory is absent on disk), or None if `uses` is not a local action."""
    match = LOCAL_ACTION.match(uses.strip())
    if not match:
        return None
    action_name = match.group(1)
    direct = root / uses.strip().removeprefix("./").rstrip("/")
    if direct.is_dir() and ((direct / "action.yml").is_file() or (direct / "action.yaml").is_file()):
        return direct
    fallback = root / ".github/actions" / action_name
    if fallback.is_dir() and ((fallback / "action.yml").is_file() or (fallback / "action.yaml").is_file()):
        return fallback
    return None


def heredoc_interpreter(before: str) -> str | None:
    """The interpreter whose program a heredoc's body is, from the text before its `<<`: `python3`
    for `python3 - <<'PY'` or `out=$(python3 <<'PY'`, `bash` for `sudo bash -s <<EOF`; None for a
    body that is data, as `cat <<EOF`'s is, or that a script file or `-c` program reads."""
    words = _split_shell_words(_LAST_COMMAND.split(before)[-1])
    idx = 0
    while idx < len(words) and (words[idx] in _SHELL_KEYWORDS or words[idx] == "env"
                                or _ENV_ASSIGN.match(words[idx])):
        idx += 1
    if idx < len(words) and words[idx] == "timeout":
        idx += 1
        while idx < len(words) and words[idx].startswith("-"):
            idx += 2 if words[idx] in ("-k", "-s", "--kill-after", "--signal") else 1
        idx += 1
    if idx >= len(words) or posixpath.basename(words[idx]) not in _INTERPRETERS:
        return None
    interpreter = posixpath.basename(words[idx])
    options = [w for w in words[idx + 1:] if w.startswith("-") and w not in ("-", "--")]
    operands = [w for w in words[idx + 1:] if w == "-" or not w.startswith("-")]
    if {"-c", "-e"} & set(options):
        return None
    if "-s" in options or not operands or operands[0] == "-":
        return interpreter
    return None


def shell_parts(text: str) -> tuple[list[str], list[tuple[str, list[str]]]]:
    """The non-empty lines of shell text outside `#` comments and heredoc bodies, and the body of
    each heredoc that is an interpreter's program (heredoc_interpreter), with that interpreter."""
    lines: list[str] = []
    programs: list[tuple[str, list[str]]] = []
    heredoc_end: str | None = None
    interpreter: str | None = None
    body: list[str] = []
    for line in text.splitlines():
        if heredoc_end is not None:
            if line.strip() == heredoc_end:
                if interpreter is not None:
                    programs.append((interpreter, body))
                heredoc_end, interpreter, body = None, None, []
            elif interpreter is not None:
                body.append(line)
            continue
        stripped = line.lstrip()
        if not stripped or stripped.startswith("#"):
            continue
        lines.append(line)
        match = HEREDOC_START.match(line)
        if match:
            heredoc_end = match.group("end")
            interpreter = heredoc_interpreter(match.group("before"))
    if heredoc_end is not None and interpreter is not None:
        programs.append((interpreter, body))
    return lines, programs


def shell_lines(text: str) -> list[str]:
    """Non-empty shell lines outside `#` comments and heredoc bodies."""
    return shell_parts(text)[0]


def _split_clauses(line: str) -> list[str]:
    """Split a shell line into command clauses on unquoted &&, ||, ;, &, |, plus inner $(...)
    command substitutions (without tearing apart `source "$(dirname "$0")/foo.sh"`)."""
    clauses: list[str] = []
    buf: list[str] = []
    quote: str | None = None
    i = 0
    n = len(line)
    while i < n:
        ch = line[i]
        if quote:
            buf.append(ch)
            if ch == quote:
                quote = None
            i += 1
            continue
        if ch in ("'", '"'):
            quote = ch
            buf.append(ch)
            i += 1
            continue
        if line[i:i + 2] in ("&&", "||"):
            clauses.append("".join(buf))
            buf = []
            i += 2
            continue
        if ch in (";", "&", "|"):
            clauses.append("".join(buf))
            buf = []
            i += 1
            continue
        if ch == "(" and (i == 0 or line[i - 1] != "$"):
            clauses.append("".join(buf))
            buf = []
            i += 1
            continue
        buf.append(ch)
        i += 1
    if buf:
        clauses.append("".join(buf))
    for m in _SUBSHELL_CMD.finditer(line):
        inner = m.group(1).strip()
        if inner and not inner.startswith("dirname "):
            clauses.append(inner)
    return clauses


def _split_shell_words(clause: str) -> list[str]:
    words: list[str] = []
    i = 0
    n = len(clause)
    while i < n:
        while i < n and clause[i].isspace():
            i += 1
        if i >= n:
            break
        start = i
        quote: str | None = None
        while i < n:
            ch = clause[i]
            if quote:
                if ch == quote:
                    quote = None
                i += 1
            elif ch in ("'", '"'):
                quote = ch
                i += 1
            elif clause[i:i + 3] == "${{":
                end = clause.find("}}", i + 3)
                i = end + 2 if end >= 0 else n
            elif clause[i:i + 2] == "$(":
                depth = 1
                i += 2
                while i < n and depth > 0:
                    if clause[i] == "(":
                        depth += 1
                    elif clause[i] == ")":
                        depth -= 1
                    i += 1
            elif ch.isspace():
                break
            else:
                i += 1
        words.append(clause[start:i])
    return words


def _norm_rel(base_rel: str, target: str) -> str | None:
    joined = posixpath.normpath(posixpath.join(base_rel, target)) if base_rel else posixpath.normpath(target)
    if joined.startswith("..") or joined == ".":
        return None
    return joined


def _resolve_script_token(
    tok: str,
    candidates: set[str],
    current_rel: str | None,
    working_dir: str | None,
    allow_bare: bool,
) -> str | None:
    tok = tok.strip("\"'`").rstrip(")")
    if not tok:
        return None
    if not allow_bare and "/" not in tok:
        return None
    m_act = _ACTION_PATH_VAR.match(tok)
    if m_act and current_rel is not None:
        rel = _norm_rel(current_rel, m_act.group(1))
        return rel if rel in candidates else None
    m_dir = _DIRNAME_VAR.match(tok)
    if m_dir and current_rel is not None:
        rel = _norm_rel(current_rel, m_dir.group(1))
        return rel if rel in candidates else None
    cleaned = _LEADING_VAR.sub("", tok)
    cleaned = _LEADING_DOTSLASH.sub("", cleaned)
    if cleaned in candidates:
        return cleaned
    if working_dir:
        rel = _norm_rel(working_dir.rstrip("/"), cleaned)
        if rel in candidates:
            return rel
    if current_rel is not None:
        rel = _norm_rel(current_rel, cleaned)
        if rel in candidates:
            return rel
    for prefix in (".github/scripts/", ".github/actions/", "scripts/", "packages/"):
        idx = cleaned.find(prefix)
        if idx >= 0:
            sub = cleaned[idx:]
            if sub in candidates:
                return sub
    return None


def _extract_clause_scripts(
    clause: str,
    candidates: set[str],
    current_rel: str | None,
    working_dir: str | None,
) -> set[str]:
    found: set[str] = set()
    words = _split_shell_words(clause)
    if not words:
        return found
    idx = 0
    while idx < len(words):
        word = words[idx]
        if word in _SHELL_KEYWORDS:
            idx += 1
            continue
        m_asg = _ENV_ASSIGN.match(word)
        if m_asg:
            ref = _resolve_script_token(m_asg.group(1), candidates, current_rel, working_dir, False)
            if ref:
                found.add(ref)
            idx += 1
            continue
        break
    if idx >= len(words):
        return found
    cmd = words[idx]
    if cmd in ("source", "."):
        if idx + 1 < len(words):
            ref = _resolve_script_token(words[idx + 1], candidates, current_rel, working_dir, True)
            if ref:
                found.add(ref)
        return found
    if cmd == "env":
        idx += 1
        while idx < len(words):
            if words[idx] in ("-u", "-C"):
                idx += 2
            elif words[idx].startswith("-") or "=" in words[idx]:
                idx += 1
            else:
                break
        if idx >= len(words):
            return found
        cmd = words[idx]
    if cmd == "timeout":
        idx += 1
        while idx < len(words) and words[idx].startswith("-"):
            if words[idx] in ("-k", "-s", "--kill-after", "--signal"):
                idx += 2
            else:
                idx += 1
        idx += 1
        if idx >= len(words):
            return found
        cmd = words[idx]
    if cmd in _INTERPRETERS:
        idx += 1
        is_inline = False
        while idx < len(words) and words[idx].startswith("-"):
            if words[idx] in ("-c", "-e"):
                is_inline = True
            idx += 1
        if idx < len(words):
            if is_inline and cmd in ("bash", "sh"):
                inner = words[idx].strip("\"'")
                for sub in _split_clauses(inner):
                    found.update(_extract_clause_scripts(sub, candidates, current_rel, working_dir))
                return found
            if cmd == "bun" and words[idx] == "run" and idx + 1 < len(words):
                idx += 1
            ref = _resolve_script_token(words[idx], candidates, current_rel, working_dir, False)
            if ref:
                found.add(ref)
        return found
    ref = _resolve_script_token(cmd, candidates, current_rel, working_dir, False)
    if ref:
        found.add(ref)
    return found


# The suffixes of scripts of another language than shell, whose lines run or source no script.
LANGUAGE_SUFFIXES = (".py", ".ts", ".mts", ".js", ".mjs", ".cjs")


def find_reached_scripts(
    text: str,
    candidates: set[str],
    root: Path = Path("."),
    current_dir: Path | None = None,
    working_dir: str | None = None,
) -> set[str]:
    """Every script in `candidates` that `text` directly runs, sources or assigns as a path.
    `current_dir`, the directory the text lives in, is read relative to `root`."""
    current_rel: str | None = None
    if current_dir is not None:
        try:
            current_rel = current_dir.relative_to(root).as_posix()
        except ValueError:
            try:
                current_rel = current_dir.resolve().relative_to(root.resolve()).as_posix()
            except ValueError:
                current_rel = current_dir.as_posix()
    found: set[str] = set()
    for line in shell_lines(text):
        for clause in _split_clauses(line):
            found.update(_extract_clause_scripts(clause, candidates, current_rel, working_dir))
    return found


def expand_reached_scripts(
    initial: set[str],
    candidates: set[str],
    root: Path = Path("."),
    edges_cache: dict[str, set[str]] | None = None,
) -> set[str]:
    """Transitive closure of scripts reached from `initial` through run/source/assign."""
    seen = set(initial)
    queue = list(initial)
    while queue:
        cur = queue.pop()
        if edges_cache is not None and cur in edges_cache:
            neighbors = edges_cache[cur]
        else:
            neighbors = set()
            if not cur.endswith(LANGUAGE_SUFFIXES):
                path = root / cur
                try:
                    text = path.read_text(errors="replace")
                except OSError:
                    pass
                else:
                    neighbors = find_reached_scripts(text, candidates, root, current_dir=path.parent)
            if edges_cache is not None:
                edges_cache[cur] = neighbors
        for nxt in neighbors:
            if nxt not in seen:
                seen.add(nxt)
                queue.append(nxt)
    return seen
