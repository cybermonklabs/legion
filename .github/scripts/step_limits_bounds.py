"""Bounded acquisition entries and the sizers that read their inputs from a tree and a step."""
from __future__ import annotations

import functools
import math
import re
from dataclasses import dataclass
from pathlib import Path
from typing import Any, NamedTuple

from ci_images import BUILT, UPSTREAM, row_kind, upstream_go
from workflow_paths import LOCAL_ACTION, one_line, shell_lines
from step_limits_yaml import _EXPR_RE, _load_yaml_file, _parse_int


@dataclass(frozen=True)
class BoundSpec:
    name: str
    bound_seconds: int
    case: str  # "alone" or "other work"
    note: str
    min_seconds: int  # the least bound that keeps a second attempt, which `limits` makes the bound no smaller than
    attempt_bound: int | None = None  # install-frozen-bun.sh's B, the bound `limits` makes smaller when it must
    one_fetch: int | None = None  # the bound of one fetch's attempts, its longest ladder: a step's least

    @property
    def min_minutes(self) -> int:
        return max(2, math.ceil(self.bound_seconds / 60))

    def least_minutes(self, job_minutes: int) -> int:
        """The least limit the step is held to: its bound's minutes; or, where neither its bound nor the least that
        keeps a second attempt fits below its job's limit less 1, one fetch's, at most the job's limit less 1.
        `check` reads no runs, so it reserves room for the other work of a step that does any beside its bounds.
        Its minimum must leave some of the job's remaining time for that work, as bounded_limit requires."""
        room = 60 * (job_minutes - 1)
        fits = self.min_seconds <= room if self.case == "alone" else self.min_seconds < room
        if self.one_fetch is None or fits:
            return self.min_minutes
        return min(job_minutes - 1, max(2, math.ceil(self.one_fetch / 60)))


# ci_tools_curl's ladder: curl 8.14.1 under `--retry 7 --retry-all-errors --retry-max-time 120` started its last
# attempt at about 127 s against a local server that refused at once, so a ladder's new
# attempts take 130 s, then that last attempt runs to the call's `--max-time`.
LADDER_NEW_ATTEMPTS = 130
# ci_tools_curl's window when the step sets no CI_TOOLS_RETRY_WINDOW, and the bounds that variable takes.
RETRY_WINDOW, RETRY_WINDOW_LEAST = 120, 30
# ci_tools_ghcr_token's per-attempt bound where its caller names none, the `--max-time` of the token ladder
# mirror-ci-tools.sh and tool-fallback-package-blobs.sh mint (`.github/scripts/ci-tools.sh#ci_tools_ghcr_token`).
GHCR_TOKEN_MAX_TIME = 60
# The ci_tools_curl ladders one source of a row of .github/ci-tools.yaml takes, each under the row's max_time, by the
# source's word: a ghcr-mirror source three, one after another (`.github/scripts/ci-tools.sh#ci_tools__fetch_ghcr`:
# the pull token ci_tools_ghcr_token mints, the blob request ci_tools__curl_held makes, and the store request that
# blob's redirect names, each a ladder of its own), and every other source one. A primary and a ghcr-mirror second
# source took 508.6 s in a probe of that chain, past the 380 s two ladders would give them, and below the 760 s four
# ladders do.
SOURCE_LADDERS = {"ghcr-mirror": 3}


def ladder(max_time: int, window: int = RETRY_WINDOW) -> int:
    """The seconds of one ci_tools_curl ladder: new attempts for the window (CI_TOOLS_RETRY_WINDOW, 120 s by
    default) and the 10 s past it in which curl still starts the last one, then that attempt's `--max-time`."""
    return window + LADDER_NEW_ATTEMPTS - RETRY_WINDOW + max_time


def _ladders(*max_times: int, window: int = RETRY_WINDOW) -> int:
    """The seconds of ci_tools_curl ladders, one for each `--max-time` given, each under `window`."""
    return sum(ladder(t, window) for t in max_times)


def _second_attempts(*max_times: int) -> int:
    """The least of those ladders that keeps a second attempt: each one attempt of its max-time, and a second."""
    return sum(2 * t for t in max_times)


def step_window(env: Any) -> int | None:
    """The CI_TOOLS_RETRY_WINDOW a step's `env:` sets, where it is a whole number of seconds ci_tools_curl takes;
    None for a step that sets none, or one ci_tools_curl would refuse."""
    value = env.get("CI_TOOLS_RETRY_WINDOW") if isinstance(env, dict) else None
    window = _parse_int(value) if value is not None and not str(value).startswith("0") else None
    return window if window is not None and RETRY_WINDOW_LEAST <= window <= RETRY_WINDOW else None


@functools.cache
def _tool_rows(root: Path) -> dict[str, dict[str, Any]]:
    """The rows of root's .github/ci-tools.yaml, by name."""
    doc = _load_yaml_file(root / ".github/ci-tools.yaml")
    tools = doc.get("tools") if isinstance(doc, dict) else None
    return {str(row["name"]): row for row in tools or [] if isinstance(row, dict) and row.get("name")}


def row_ladders(root: Path, row: str, how: str = "fetch") -> tuple[int, ...]:
    """The `--max-time` of each ci_tools_curl ladder a fetch of a row of root's .github/ci-tools.yaml can take, each
    its row's max_time: ci_tools_fetch (`fetch`) tries the row's primary, one ladder, where the row names one, then its
    second source's SOURCE_LADDERS; ci_tools_fetch_fallback (`fallback`) the second source alone;
    ci_tools_fetch_primary (`primary`) the primary alone. ValueError where that file holds no such row."""
    tool = _tool_rows(root).get(row)
    if tool is None:
        raise ValueError(f"it fetches the row {row} of .github/ci-tools.yaml, whose max_time and sources size its "
                         f"ladders, and that file of the tree holds no such row")
    max_time = int(tool["max_time"])
    primary = (max_time,) if tool.get("primary") and how != "fallback" else ()
    if how == "primary":
        return primary
    return primary + (max_time,) * SOURCE_LADDERS.get(str(tool.get("second_source")), 1)


def fetch_ladders(root: Path, *fetches: tuple[tuple[str, ...], str], window: int = RETRY_WINDOW) -> tuple[int, ...]:
    """The ladders of a step's fetches, each the rows it may fetch (an action picks one by the runner's architecture)
    and how (row_ladders): of each fetch, its row's whose ladders take longest under `window` (_ladders), so a row of
    more ladders is not passed over for one whose max_times sum to more."""
    def longest(rows: tuple[str, ...], how: str) -> tuple[int, ...]:
        return max((row_ladders(root, row, how) for row in rows), key=lambda times: _ladders(*times, window=window))

    return tuple(t for rows, how in fetches for t in longest(rows, how))


def _arch(row: str) -> tuple[str, str]:
    """A row of .github/ci-tools.yaml and its `-aarch64` twin, which an action fetches on an arm64 runner."""
    return row, f"{row}-aarch64"


def _fetch_action(what: str, *fetches: tuple[tuple[str, ...], str]) -> dict[str, Any]:
    """The row of an action that fetches rows of .github/ci-tools.yaml through ci_tools_fetch alone."""
    return {"kind": "action", "size": _size_fetches, "fetches": fetches, "case": "other work",
            "note": f"{what}: its ci_tools_fetch ladders + the unpack"}


# The B of each frozen install's attempt, which `limits` reads from each site's own installs (frozen_bun_b), but at
# these two sites, whose B stays whatever the reading gives: 90 s at claude-envoy, the B its throttled controls
# proved, and 105 s at the dashboard build (.github/ci-notes/step-limits.md#the-steps-that-run-their-bounded-command-alone).
FROZEN_BUN_KEPT: dict[tuple[str, str], int] = {
    ("ci-job-claude-envoy.yaml", "claude-envoy"): 90,
    ("dispatch-browser.yaml", "dashboard"): 105,
}
# The B in a frozen install's run text, which makes no new step: an install whose B changed is its site's step at the
# head (HeadSteps).
_FROZEN_B_RE = re.compile(r"(\binstall-frozen-bun\.sh[\"']?\s+)\d+\b")

_INSTALL_FROZEN_BUN_CMD_RE = re.compile(
    r"^\s*(?:\./)?(?:\$\{\{[^}]*\}\}/|\$GITHUB_WORKSPACE/)?\.github/scripts/install-frozen-bun\.sh\s+(\d+)(?:\s.*)?$"
)
_INSTALL_FROZEN_BUN_ANY_RE = re.compile(r"\binstall-frozen-bun\.sh\s+(\d+)\b")
# A call of the wrapper by any path, quoted or not, its seconds a number or a variable
# (ci-filters-generate.sh's base-tree install, build-dispatch-build.sh, scripts/e2e/lib/live-rig.sh).
_INSTALL_FROZEN_BUN_CALL_RE = re.compile(r"\binstall-frozen-bun\.sh[\"']?\s+\S")
# The reads a step's own loop attempts, each attempt writing the error file that loop reads before it tries again.
_ATTEMPT_READS = (r"\bskopeo\s+inspect\s+--raw\b[^\n]*inspect\.err"
                  r"|\bdocker\s+buildx\s+imagetools\s+inspect\b[^\n]*inspect\.err")
_ATTEMPT_READ_RE = re.compile(_ATTEMPT_READS)
_REGISTRY_READ_CMD_RE = re.compile(
    r"\bregistry_read\b"
    r"|release-push\.sh[\"']?\s+registry-read\b"
    rf"|{_ATTEMPT_READS}"
)
# ci-ok-hold.sh's pause between reads where its step's env sets no CI_OK_HOLD_POLL_SECONDS, and its last read:
# gh_read's window of new attempts and the last one, which `timeout 30` bounds.
HOLD_POLL, HOLD_READ = 30, RETRY_WINDOW + 30
# gh-read.sh's GH_WAIT_MARGIN: gh_read starts no second attempt, and cuts any, past the step's limit less this; a
# call whose first attempt starts past it makes that one attempt alone, bounded at this many seconds.
GH_WAIT_MARGIN = 30


def mirror_ladders(root: Path) -> tuple[int, ...]:
    """mirror-ci-tools.sh's ladders: its token's, of ci_tools_ghcr_token's own bound, then one for each row of root's
    .github/ci-tools.yaml whose second source is ghcr-mirror, of its max_time: a row it fetches where the package lacks
    its copy."""
    return (GHCR_TOKEN_MAX_TIME,) + tuple(int(row["max_time"]) for row in _tool_rows(root).values()
                                          if row.get("second_source") == "ghcr-mirror")


@functools.cache
def stage_ladders(root: Path) -> tuple[int, ...]:
    """`ci-tools-proof.sh stage`'s ladders: each row of the STAGED_ROWS of root's .github/scripts/ci-tools-proof.sh
    through ci_tools_fetch, or through ci_tools_fetch_primary alone where the row names a primary_member, whose
    archive the stage takes that member out of (`.github/scripts/ci-tools-proof.sh#STAGED_ROWS`)."""
    try:
        text = (root / ".github/scripts/ci-tools-proof.sh").read_text(encoding="utf-8")
    except OSError as exc:
        raise ValueError("its stage's ladders are the rows of ci-tools-proof.sh's STAGED_ROWS, and the tree holds no "
                         ".github/scripts/ci-tools-proof.sh") from exc
    staged = re.search(r'^STAGED_ROWS="([^"]*)"$', text, re.MULTILINE)
    if staged is None:
        raise ValueError("ci-tools-proof.sh sets no STAGED_ROWS for its stage's ladders to be read from")
    return fetch_ladders(root, *(((row,), "primary" if _tool_rows(root).get(row, {}).get("primary_member") else "fetch")
                                 for row in staged.group(1).split()))


class StepPlace(NamedTuple):
    """A step by where it is: its workflow file under the root, its job's id, and its display name."""
    workflow: str
    job: str
    name: str


# The `images:` lines of pull-test-images that are an expression their step resolves only when it runs, by the
# workflow file and the job of the step that names it and that expression, each with the file whose FROM lines it
# stands for at the head. A `steps.` expression names an output of a step of its own job, so the same expression in
# another job stands for whatever that job's step writes. ci-job-envoy-smoke.yaml's step "Read the smoke image's base
# images" writes one line for each line of that Dockerfile whose first word is FROM (dockerfile_froms).
PULL_IMAGES_FROM: dict[tuple[str, str, str], str] = {
    (".github/workflows/ci-job-envoy-smoke.yaml", "envoy-smoke", "steps.base-images.outputs.images"):
        "packages/envoy/docker/Dockerfile",
}


@functools.cache
def dockerfile_froms(root: Path, path: str) -> tuple[str, ...]:
    """The images the step that writes a PULL_IMAGES_FROM expression prints from root's file at `path`, as its awk
    reads that file: the second word of each line whose first word is FROM, each repeat kept, and none for a FROM line
    with no second word, whose empty line pull-test-images.sh skips. Its awk also puts in each ARG's default, which
    changes no count."""
    try:
        text = (root / path).read_text(encoding="utf-8")
    except OSError as exc:
        raise ValueError(f"its images are the FROM lines of {path}, and the tree holds no such file") from exc
    return tuple(words[1] for words in map(str.split, text.splitlines()) if len(words) > 1 and words[0] == "FROM")


def pull_images(root: Path, step: StepPlace | None, inputs: dict[str, Any] | None, each: int) -> tuple[int, str]:
    """The images pull-test-images.sh pulls for a step's `with:` map, each in a window of `each` seconds of its own,
    and the note that names them, counted as the script counts them: each line of its `consts:` that names a file and
    each line of its `images:` that is not blank, a repeat pulled again, and for an `images:` line that is a
    PULL_IMAGES_FROM expression of the step's job, the FROM lines of its file in the tree at `root`
    (dockerfile_froms). ValueError for a line of either that holds any other expression, whose images are known only
    when the step runs."""
    counts = {"consts": 0, "images": 0}
    resolved: list[str] = []
    for key in counts:
        for line in str((inputs or {}).get(key) or "").splitlines():
            if "${{" not in line:
                if line.split():
                    counts[key] += 1
                continue
            expr = _EXPR_RE.match(line.strip())
            path = (PULL_IMAGES_FROM.get((step.workflow, step.job, expr.group(1)))
                    if expr and key == "images" and step is not None else None)
            if path is None:
                raise ValueError(f"pull-test-images: the line {line.strip()!r} of its {key} input holds an expression "
                                 f"no row of PULL_IMAGES_FROM resolves in its job, so how many images it pulls, each "
                                 f"in a {each}-s window of its own, is known only when it runs: add the row of what "
                                 f"it stands for")
            froms = dockerfile_froms(root, path)
            counts[key] += len(froms)
            resolved.append(f"{expr.group(1)} is the {len(froms)} FROM lines of {path}")
    total = sum(counts.values())
    named = f"{counts['consts']} of its consts and {counts['images']} of its images" + (
        f" ({'; '.join(resolved)})" if resolved else "")
    return total, (f"pull-test-images.sh: {total} image{'' if total == 1 else 's'} x {each} s, {named}, each pulled "
                   f"again after waits of 5, 10, 20, 40 s within {each} s of its first pull, + the pulls")


@functools.cache
def _ci_image_rows(root: Path) -> tuple[tuple[str, str], ...]:
    """The kind and the source of each row of root's .github/ci-images.yaml that ci_images.row_kind reads, the one
    reader of a row's kind that mirror-ci-images.sh and check-ci-images.sh share; neither reads the registry for any
    other row. ValueError where that file holds no `images:` list."""
    doc = _load_yaml_file(root / ".github/ci-images.yaml")
    rows = doc.get("images") if isinstance(doc, dict) else None
    if not isinstance(rows, list):
        raise ValueError("its registry reads are counted by the rows of .github/ci-images.yaml, and the tree holds no "
                         "such file with an `images:` list")
    return tuple(kind for kind in map(row_kind, rows) if kind is not None)


def mirror_image_reads(root: Path, each: int) -> tuple[int, str]:
    """mirror-ci-images.sh's registry reads, each in a window of its own (gh-read.sh's registry_read), for the rows of
    root's .github/ci-images.yaml, and the note that counts them: for each row it copies (upstream), the read of its
    tag's digest and the same read again after the copy (--after-write), and for each row whose upstream claims a Go
    (ci_images.upstream_go, the script's claimed_go), the read of its config too (check_go); none for a row this
    repository builds."""
    copied = [source for kind, source in _ci_image_rows(root) if kind == UPSTREAM]
    golang = sum(1 for source in copied if upstream_go(source))
    reads = 2 * len(copied) + golang
    return reads, (f"mirror-ci-images.sh: {reads} registry reads x {each} s, the digest of each of the {len(copied)} "
                   f"rows of .github/ci-images.yaml it copies and that digest again after the copy, and the config of "
                   f"its {golang} library/golang row(s), + the copies")


def package_check_reads(root: Path, each: int) -> tuple[int, str]:
    """`check-ci-images.sh package`'s registry reads, each in a window of its own (its registry_read_py), for the rows
    of root's .github/ci-images.yaml, and the note that counts them: the pull token, the manifest HEAD of each row, and
    the config of each row this repository builds (built), whose label it reads."""
    rows = _ci_image_rows(root)
    built = sum(1 for kind, _ in rows if kind == BUILT)
    reads = 1 + len(rows) + built
    return reads, (f"check-ci-images.sh package: {reads} registry reads x {each} s, the pull token, the manifest HEAD "
                   f"of each of the {len(rows)} rows of .github/ci-images.yaml, and the config of its {built} built "
                   f"row(s)")


def candidate_reads(legs: list[dict[str, Any]] | None, each: int) -> tuple[int, str]:
    """The archives image-candidate.yaml's "Push the candidate" reads back, each in a window of its own, and the note
    that counts them: it refuses unless it holds as many as its job's env LEGS, the `legs` of its matrix row, so the
    largest `legs` of the rows it runs on. ValueError where none of them names a whole number."""
    counts = [n for n in (_parse_int(leg.get("legs")) for leg in legs or []) if n is not None]
    if not counts:
        raise ValueError(f"its run reads back as many archives as its matrix row's legs, each in a {each}-s window of "
                         f"its own, and no row it runs on names a whole number of legs")
    return max(counts), (f"Push the candidate: {max(counts)} archive{'' if max(counts) == 1 else 's'} x {each} s, the "
                         f"largest legs of its job's matrix rows, each read back within {each} s, + the pushes")


def _shell_commands(text: str) -> list[str]:
    """The commands of shell text, split at each line end, `;`, `&`, `|`, `(` and `)` outside quotes, with no comment:
    a backslash keeps the character after it, a line end too, and a redirection's `>&`, `<&` and `&>` stay whole."""
    commands: list[str] = []
    buf: list[str] = []
    quote: str | None = None
    i = 0
    while i < len(text):
        ch = text[i]
        if quote == "'":
            quote = None if ch == "'" else quote
        elif ch == "\\":
            buf.append(text[i:i + 2])
            i += 2
            continue
        elif quote == '"':
            quote = None if ch == '"' else quote
        elif ch in "'\"":
            quote = ch
        elif ch == "#" and (not buf or buf[-1][-1:].isspace()):
            end = text.find("\n", i)
            i = len(text) if end < 0 else end
            continue
        elif ch in "\n;|()" or (ch == "&" and text[i - 1:i] not in ("<", ">") and text[i + 1:i + 2] != ">"):
            commands.append("".join(buf))
            buf = []
            i += 1
            continue
        buf.append(ch)
        i += 1
    commands.append("".join(buf))
    return [command.strip() for command in commands if command.strip()]


# The words that may come before a command without being it.
_COMMAND_LEADS = frozenset({"do", "done", "then", "else", "elif", "if", "!", "time", "{", "}"})


_FUNCTION_RE = re.compile(
    r"(?:^|[;\n])\s*(?:function\s+([A-Za-z_]\w*)(?:\s*\(\s*\))?|([A-Za-z_]\w*)\s*\(\s*\))\s*\{")
_SHELL_BRACE_RE = re.compile(r"""'[^']*'|"(?:[^"\\]|\\.)*"|\\.|(?<!\S)\#[^\n]*|[{}]""")


def _shell_functions(text: str) -> dict[str, str]:
    """The bodies of functions the step defines, with braces in quotes, escapes and comments left out."""
    functions: dict[str, str] = {}
    for match in _FUNCTION_RE.finditer(text):
        depth = 1
        for token in _SHELL_BRACE_RE.finditer(text, match.end()):
            if token[0] == "{":
                depth += 1
            elif token[0] == "}":
                depth -= 1
                if depth == 0:
                    functions[match.group(1) or match.group(2)] = text[match.end():token.start()]
                    break
    return functions


def _calls_read_function(command: str, names: set[str]) -> bool:
    """Whether a command, or a command substitution on it, calls one of the step's registry-reading functions."""
    if not names:
        return False
    for part in _shell_commands(command):
        words = part.split()
        while words and (words[0] in _COMMAND_LEADS or words[0] in ("while", "until", "command")
                         or re.match(r"^[A-Za-z_]\w*=", words[0])):
            words.pop(0)
        if words and words[0] in names:
            return True
    return any(re.search(rf"\$\(\s*{re.escape(name)}(?=\s|\))", command) for name in names)


def _read_loop(text: str) -> str | None:
    """The first loop of a registry-read step's shell text that reads the registry once for each of its items, as the
    text writes its first line: a `for`, `select`, `while` or `until` loop that holds a registry read in its condition
    or its body, or an `xargs` that runs one. A call of a function the step defines is a read when its body reads,
    through other functions too. A `while :` or `while true` loop around a read it attempts itself
    (_ATTEMPT_READ_RE) is that read's attempts, which end within the read's window, so it is no loop of items."""
    functions = _shell_functions(text)
    readers = {name for name, body in functions.items() if _REGISTRY_READ_CMD_RE.search(body)}
    while True:
        reached = {name for name, body in functions.items() if _calls_read_function(body, readers)}
        if reached <= readers:
            break
        readers.update(reached)
    loops: list[tuple[str, bool]] = []  # each loop open at a command: its first line, and whether it is attempts
    for command in _shell_commands(text):
        words = command.split()
        while words and words[0] in _COMMAND_LEADS:
            if words.pop(0) == "done" and loops:
                loops.pop()
        if not words:
            continue
        if words[0] in ("for", "select"):
            loops.append((command, False))
            continue
        if words[0] in ("while", "until"):
            loops.append((command, words[0] == "while" and words[1:] in ([":"], ["true"])))
        xargs = re.search(r"\bxargs\b(.*)", command)
        if xargs and (_REGISTRY_READ_CMD_RE.search(xargs.group(1)) or _calls_read_function(xargs.group(1), readers)):
            return command
        indirect = _calls_read_function(command, readers)
        if _REGISTRY_READ_CMD_RE.search(command) or indirect:
            attempt = not indirect and bool(_ATTEMPT_READ_RE.search(command))
            outer = next((first for first, attempts in loops if not (attempts and attempt)), None)
            if outer is not None:
                return outer
    return None


@dataclass(frozen=True)
class _BoundInput:
    root: Path
    run: str
    inputs: dict[str, Any] | None
    env: Any
    legs: list[dict[str, Any]] | None
    step: StepPlace | None
    lines: list[str]

    @property
    def window(self) -> int:
        return step_window(self.env) or RETRY_WINDOW


def _size_fixed(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return BoundSpec(name, int(entry["bound_seconds"]), entry["case"], entry["note"], int(entry["min_seconds"]))


def _sized_ladders(name: str, entry: dict[str, Any], context: _BoundInput, rows: tuple[int, ...],
                   derived: bool = False) -> BoundSpec:
    note = entry["note"]
    if derived:
        note += (f": {len(rows)} ci_tools_curl ladders, each 130 s of new attempts and a last "
                 f"attempt of its row's max_time")
    if rows and context.window != RETRY_WINDOW:
        note += f", each ladder's new attempts in a CI_TOOLS_RETRY_WINDOW of {context.window} s"
    return BoundSpec(name, _ladders(*rows, window=context.window), entry["case"], note, _second_attempts(*rows),
                     one_fetch=ladder(max(rows), context.window) if rows else None)


def _size_ladders(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_ladders(name, entry, context, entry["ladders"])


def _size_fetches(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_ladders(name, entry, context, fetch_ladders(context.root, *entry["fetches"], window=context.window),
                          derived=True)


def _size_mirror_tools(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_ladders(name, entry, context, mirror_ladders(context.root), derived=True)


def _size_stage(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_ladders(name, entry, context, stage_ladders(context.root), derived=True)


def _size_frozen_bun(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    alone = len(context.lines) == 1 and _INSTALL_FROZEN_BUN_CMD_RE.match(context.lines[0]) is not None
    match = _INSTALL_FROZEN_BUN_ANY_RE.search(context.run)
    assert match is not None
    b = int(match.group(1))
    return BoundSpec(f"{name} {b}", entry["formula"](b), "alone" if alone else "other work",
                     entry["note"] + ("" if alone else " (with other commands in step)"),
                     entry["formula"](entry["min_attempt_bound"]), attempt_bound=b)


def _size_hold(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec | None:
    """The hold's age, pause, last read, and margin; no bound for an env the script refuses."""
    env = context.env if isinstance(context.env, dict) else {}
    age = _parse_int(env.get("CI_OK_HOLD_AGE_SECONDS"))
    poll = _parse_int(env.get("CI_OK_HOLD_POLL_SECONDS", HOLD_POLL))
    if age is None or poll is None:
        return None
    bound = age + poll + HOLD_READ + GH_WAIT_MARGIN
    return BoundSpec(name, bound, entry["case"],
                     f"{entry['note']}: {age} + {poll} + {HOLD_READ} + {GH_WAIT_MARGIN} s", bound)


def _sized_items(name: str, entry: dict[str, Any], items: int, note: str) -> BoundSpec:
    # Each item's whole window keeps its second attempt; one item's window is one fetch under D15.
    each = int(entry["window"])
    return BoundSpec(name, items * each, entry["case"], note, items * each, one_fetch=each)


def _size_pull_images(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_items(name, entry, *pull_images(context.root, context.step, context.inputs, int(entry["window"])))


def _size_mirror_images(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_items(name, entry, *mirror_image_reads(context.root, int(entry["window"])))


def _size_package_check(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_items(name, entry, *package_check_reads(context.root, int(entry["window"])))


def _size_candidate(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    return _sized_items(name, entry, *candidate_reads(context.legs, int(entry["window"])))


def _size_latest(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    each = int(entry["window"])
    return _sized_items(name, entry, 1,
                        f"Determine latest: two registry reads before the loop, then one for each main commit newer "
                        f"than the run's; no run fixes that count, so it takes one read's {each}-s window and its run "
                        f"(D15), each read trying again only within the step's limit")


def _size_registry(name: str, entry: dict[str, Any], context: _BoundInput) -> BoundSpec:
    loop = _read_loop(context.run)
    if loop is not None:
        raise ValueError(f"its run reads the registry once for each item of the loop {one_line(loop)!r}, each read "
                         f"in a {entry['window']}-s window of its own, and no identity entry of "
                         f"step_limits_bounds.BOUNDS counts its items: add the row of this step")
    reads = registry_reads(context.run)
    if reads:
        return BoundSpec(name, sum(reads), entry["case"],
                         f"{len(reads)} registry read(s), each started within its window "
                         f"({' + '.join(f'{w} s' for w in reads)}) + surrounding step work", sum(reads))
    return _sized_items(name, entry, 1, entry["note"])


def _bound_entry(uses: str, context: _BoundInput) -> tuple[str, dict[str, Any]] | None:
    """One BOUNDS entry, by step identity before action or command."""
    entry = BOUNDS.get(context.step) if context.step is not None else None
    if entry is not None:
        return entry["name"], entry
    local = LOCAL_ACTION.match(uses.strip())
    if local:
        name = local.group(1)
        if name == "install-model-tools" and str((context.inputs or {}).get("java", "")).strip().lower() == "true":
            name = "install-model-tools java"
        entry = BOUNDS.get(name)
        return (name, entry) if entry is not None and entry["kind"] == "action" else None
    return next(((entry.get("name", name), entry) for name, entry in BOUNDS.items()
                 if entry.get("command") is not None and entry["command"].search(context.run)), None)


def match_bound(root: Path, uses: str, run: str, inputs: dict[str, Any] | None = None, env: Any = None,
                legs: list[dict[str, Any]] | None = None, step: StepPlace | None = None) -> BoundSpec | None:
    """Find a step's entry once, then let its sizer read the tree, inputs, env, and applicable matrix legs.
    A registry loop whose per-item reads no entry sizes is refused by name."""
    lines = shell_lines(run) if run else []
    context = _BoundInput(root, "\n".join(lines), inputs, env, legs, step, lines)
    matched = _bound_entry(uses, context)
    if matched is None:
        return None
    name, entry = matched
    return entry["size"](name, entry, context)


_REGISTRY_CALL_RE = re.compile(r"\bregistry_read\b(.*)")
_WINDOW_ARG_RE = re.compile(r"--window\s+(\d+)\b")


def registry_reads(run: str) -> list[int] | None:
    """The window of each registry_read call of a step's run text, where any names one with --window (gh-read.sh's
    gh_read starts no new attempt past it); a call that names none, GH_READ_WINDOW's 120 s. None where no call
    names a window: the row's own bound stands."""
    windows: list[int] = []
    named = False
    for line in shell_lines(run):
        for m in _REGISTRY_CALL_RE.finditer(line):
            w = _WINDOW_ARG_RE.search(m.group(1))
            named = named or w is not None
            windows.append(int(w.group(1)) if w else RETRY_WINDOW)
    return windows if named else None


# Each entry owns its sizer and its matching rule: a StepPlace identity, an action's key, or a command pattern.
# Identity entries precede every command match, so rewriting a step's shell does not change which count it takes.
# The name in a result describes the bounded operation; several entries can size registry reads in different ways.
BOUNDS: dict[str | StepPlace, dict[str, Any]] = {
    "install-frozen-bun.sh": {
        "kind": "command",
        "command": _INSTALL_FROZEN_BUN_ANY_RE,
        "size": _size_frozen_bun,
        "case": "alone",
        "formula": lambda b: 2 * (b + 5) + 10,
        # 90 s is the B throttled controls proved: an install of 88.5 s passed in one attempt, and a stalled
        # first attempt was cut and the second passed.
        "min_attempt_bound": 90,
        "note": "#6900's install-frozen-bun.sh <B>: 2 attempts * (B + 5 s kill grace) + 10 s wrapper",
    },
    # install-noble-packages.sh zsh: two packages for the runner's architecture (zsh-common, zsh), each from up to two
    # sources (the cloud mirror of Ubuntu's pool, then Ubuntu's own), each source on ci_tools_curl's whole ladder with
    # 10 s per attempt. A package that one source stalls on is asked of the other, and the source that served it is
    # asked first for the next, so a source that serves one package and stalls on the next costs every package both
    # ladders: 2 packages x 2 sources.
    "install-zsh": {
        "kind": "action",
        "size": _size_ladders,
        "ladders": (10, 10, 10, 10),
        "case": "other work",
        "note": ("install-noble-packages.sh zsh (ci_tools_curl): 2 packages x 2 sources x (130 s of new attempts + "
                 "10 s last attempt) + dpkg"),
    },
    "install-omp": {
        "kind": "action",
        "command": re.compile(r"\binstall-omp\.sh\b"),
        "size": _size_ladders,
        "ladders": (60,),
        "case": "other work",
        "note": "install-omp.sh (ci_tools_curl): 130 s of new attempts + 60 s last attempt + sha256/tar unpack",
    },
    # install-noble-packages.sh tmux: three packages for the runner's architecture (libevent-core, libutempter0, tmux),
    # each from up to two sources as install-zsh's, each source on ci_tools_curl's whole ladder with 10 s per attempt:
    # 3 packages x 2 sources.
    "install-tmux": {
        "kind": "action",
        "size": _size_ladders,
        "ladders": (10, 10, 10, 10, 10, 10),
        "case": "other work",
        "note": ("install-noble-packages.sh tmux (ci_tools_curl): 3 packages x 2 sources x (130 s of new attempts + "
                 "10 s last attempt) + dpkg"),
    },
    "install-pgdg-key.sh": {
        "kind": "command",
        "command": re.compile(r"\binstall-pgdg-key\.sh\b"),
        "size": _size_ladders,
        "ladders": (30,),
        "case": "other work",
        "note": "install-pgdg-key.sh (ci_tools_curl): 130 s of new attempts + 30 s last attempt + sha256/apt",
    },
    "go-install-archive.sh": {
        "kind": "command",
        "command": re.compile(r"\bgo-install-archive\.sh\b"),
        "size": _size_ladders,
        "ladders": (15, 45),
        "case": "other work",
        "note": "go-install-archive.sh (ci_tools_curl): listing (130 + 15 s) + archive (130 + 45 s) + sha256/tar unpack",
    },
    # A window restarts for each read or image. Its whole window keeps a second attempt, and one item's window
    # supplies one_fetch when all of them do not fit (D15).
    StepPlace(".github/workflows/image-candidate.yaml", "listener", "Push the candidate"): {
        "kind": "identity",
        "name": "registry-read",
        "size": _size_candidate,
        "window": 120,
        "case": "other work",
    },
    StepPlace(".github/workflows/release-envoy-listener.yaml", "release_publish", "Determine latest"): {
        "kind": "identity",
        "name": "registry-read",
        "size": _size_latest,
        "window": 120,
        "case": "other work",
    },
    "mirror-ci-images.sh": {
        "kind": "command",
        "name": "registry-read",
        "command": re.compile(r"\bmirror-ci-images\.sh\b"),
        "size": _size_mirror_images,
        "window": 120,
        "case": "other work",
    },
    "check-ci-images.sh package": {
        "kind": "command",
        "name": "registry-read",
        "command": re.compile(r"\bcheck-ci-images\.sh\s+package\b"),
        "size": _size_package_check,
        "window": 120,
        "case": "other work",
    },
    "registry-read": {
        "kind": "command",
        "command": _REGISTRY_READ_CMD_RE,
        "size": _size_registry,
        "window": 120,
        "case": "other work",
        "note": "registry read (120 s ladder window) + surrounding step work",
    },
    # pull-test-images.sh pulls an image again after waits of 5, 10, 20, 40, then 40 s while a wait still ends within
    # 120 s of that image's first pull, so its last pull starts before 120 s; it starts that window anew for each image.
    "pull-test-images": {
        "kind": "action",
        "size": _size_pull_images,
        "window": 120,
        "case": "other work",
    },
    # build-dispatch-build.sh runs install-frozen-bun.sh 90 in the archive of the commit it builds, beside the
    # build itself; its --resolve builds and installs nothing. 90 s is the proved B, so its least is its bound.
    "build-dispatch-build.sh": {
        "kind": "command",
        "command": re.compile(r"\bbuild-dispatch-build\.sh\b[^\n]*\s--out\b"),
        "size": _size_fixed,
        "bound_seconds": 2 * (90 + 5) + 10,
        "min_seconds": 2 * (90 + 5) + 10,
        "case": "other work",
        "note": ("build-dispatch-build.sh: install-frozen-bun.sh 90 in the commit's archive, 2 attempts * (90 + 5 s "
                 "kill grace) + 10 s, + the build"),
    },
    # The steps that fetch through ci_tools_fetch (.github/scripts/ci-tools.sh): the ladders of each source a fetch
    # can try (row_ladders), a row's primary and then its second source, or its second source alone where the row
    # names no primary or the step fetches through ci_tools_fetch_fallback, each by the row's own second_source and
    # max_time in .github/ci-tools.yaml (match_bound reads them).
    "install-changie": _fetch_action("install-changie", (_arch("changie"), "fetch")),
    "install-crane": _fetch_action("install-crane", (_arch("crane"), "fetch")),
    "install-docker-plugin": _fetch_action("install-docker-plugin", (("pulumi-docker",), "fetch")),
    "install-elan": _fetch_action("install-elan", (_arch("elan"), "fetch")),
    "install-gotestsum": _fetch_action("install-gotestsum", (_arch("gotestsum"), "fetch")),
    "install-helm": _fetch_action("install-helm", (("helm",), "fetch")),
    "install-pulumi": _fetch_action("install-pulumi", (("pulumi-cli",), "fetch")),
    "install-uv": _fetch_action("install-uv", (("uv",), "fetch")),
    "install-jj": {
        "kind": "action",
        "size": _size_fetches,
        "fetches": ((_arch("mise"), "fetch"), (_arch("jj"), "fallback")),
        "case": "other work",
        "note": ("install-jj: ci_tools_fetch of the mise row + ci_tools_fetch_fallback of the jj row where mise did "
                 "not install it, + mise's own install of jj"),
    },
    "install-model-tools": {
        "kind": "action",
        "size": _size_fetches,
        "fetches": ((_arch("quint"), "fetch"), (_arch("quint-evaluator"), "fetch")),
        "case": "other work",
        "note": "install-model-tools/install.sh: ci_tools_fetch of quint and quint-evaluator, + the unpack",
    },
    "install-model-tools java": {
        "kind": "action",
        "size": _size_fetches,
        "fetches": ((_arch("quint"), "fetch"), (_arch("quint-evaluator"), "fetch"), (_arch("temurin-jre"), "fetch"),
                    (("apalache",), "fetch")),
        "case": "other work",
        "note": ("install-model-tools/install.sh with java: ci_tools_fetch of quint, quint-evaluator, temurin-jre and "
                 "apalache, + the unpack"),
    },
    # setup-bun's first source is oven-sh/setup-bun, an action whose own retry this change leaves as it is: its time
    # is the step's other work, which the reading sizes, and no bound of this repository's.
    "setup-bun": {
        "kind": "action",
        "size": _size_fetches,
        "fetches": ((("bun-linux-x64", "bun-linux-x64-baseline", "bun-linux-aarch64"), "fallback"),),
        "case": "other work",
        "note": ("setup-bun: ci_tools_fetch_fallback of its bun row, + oven-sh/setup-bun's download with its own "
                 "retry and the checks, the other work"),
    },
    # ci-tools-proof.sh stage fetches each row of its STAGED_ROWS (stage_ladders).
    "ci-tools-proof.sh stage": {
        "kind": "command",
        "command": re.compile(r"\bci-tools-proof\.sh\s+stage\b"),
        "size": _size_stage,
        "case": "other work",
        "note": "ci-tools-proof.sh stage: the ladders of each of its STAGED_ROWS, + the packing",
    },
    # The steps below bound their own run by a time of their own, which the 1.5 rule cut: each takes that bound.
    # ci-filters-generate.sh, which ci.yaml's changes job runs alone, stops this tree's generation and the base
    # tree's install and generation within one budget of 300 s, each run killed 15 s after its share ends, and
    # bounds the base's fetch before them at 175 s, killed 5 s later.
    "ci-filters-generate.sh": {
        "kind": "command",
        "command": re.compile(r"\bci-filters-generate\.sh\b"),
        "size": _size_fixed,
        "bound_seconds": 300 + 15 + 175 + 5,
        "min_seconds": 300 + 15 + 175 + 5,
        "case": "alone",
        "note": ("ci-filters-generate.sh: both trees' work within `.github/scripts/ci-filters-generate.sh#LIMIT`, "
                 "300 s, killed 15 s later, + the base's fetch before it, 175 s, killed 5 s later"),
    },
    # ci-ok-hold.sh, which ci.yaml's ci-ok job runs alone, holds until its group is CI_OK_HOLD_AGE_SECONDS old
    # (its step's env), then pauses once more and reads once more: its bound is that age, its pause and its last
    # read's ladder, and the margin gh-read.sh keeps before the step's limit, inside which that read must end whole
    # (_size_hold reads the age and the pause from the step's env).
    "ci-ok-hold.sh": {
        "kind": "command",
        "command": re.compile(r"\bci-ok-hold\.sh\b"),
        "size": _size_hold,
        "case": "alone",
        "note": ("ci-ok-hold.sh: `.github/workflows/ci.yaml#CI_OK_HOLD_AGE_SECONDS` from the run's creation, + "
                 "the last pause, `.github/scripts/ci-ok-hold.sh#CI_OK_HOLD_POLL_SECONDS`, + the last read, "
                 "`.github/scripts/gh-read.sh#GH_READ_WINDOW` of new attempts and one under `timeout 30`, + "
                 "`.github/scripts/gh-read.sh#GH_WAIT_MARGIN`, which its deadline keeps before the step's limit"),
    },
    # forced-order.sh runs go test -timeout 10m, at whose end the test binary prints its goroutine dump and exits; go
    # test signals a binary still running a minute later and kills it a minute after that (cmd/go's testKillTimeout
    # and testWaitDelay, which a 10-minute timeout makes a minute each). The module download and the compiles before
    # it are the step's other work.
    "forced-order.sh": {
        "kind": "command",
        "command": re.compile(r"\bforced-order\.sh\b"),
        "size": _size_fixed,
        "bound_seconds": 600 + 60 + 60,
        "min_seconds": 600 + 60 + 60,
        "case": "other work",
        "note": ("forced-order.sh: `packages/envoy/scripts/forced-order.sh#GO_TEST_TIMEOUT`, go test's 10-minute "
                 "-timeout, + go test's minute before it signals the test binary and its minute before it kills it, "
                 "+ the module download and the compiles"),
    },
    # dispatch-browser-fetch-artifact.sh reads the run's artifact list through url-fetch.sh's ci_tools__curl_held, a
    # ladder with a last attempt of 30 s, before its reads of the archive, whose attempts a speed limit and not a time
    # ends.
    "dispatch-browser-fetch-artifact.sh": {
        "kind": "command",
        "command": re.compile(r"\bdispatch-browser-fetch-artifact\.sh\b"),
        "size": _size_fixed,
        "bound_seconds": ladder(30),
        "min_seconds": _second_attempts(30),
        "case": "other work",
        "note": ("dispatch-browser-fetch-artifact.sh: "
                 "`.github/scripts/dispatch-browser-fetch-artifact.sh#fetch_list`, 130 s of new attempts + 30 s "
                 "last attempt, + the archive's reads and the unzip"),
    },
    # release-push.sh's release, release-section and push-tag run its leak guard, whose first run in a job fetches
    # the scanner through url-fetch.sh's ci_tools_curl, a ladder with a last attempt of 120 s.
    "release-push.sh leak guard": {
        "kind": "command",
        "command": re.compile(r"\brelease-push\.sh[\"']?\s+(?:release|release-section|push-tag)\b"),
        "size": _size_fixed,
        "bound_seconds": ladder(120),
        "min_seconds": _second_attempts(120),
        "case": "other work",
        "note": ("release-push.sh leak guard: `.github/scripts/release-push.sh#leak_engine_fetch`, 130 s of new "
                 "attempts + 120 s last attempt, + the scan and the write"),
    },
    # tool-fallback-package-blobs.sh mints the package's pull token (ci_tools_ghcr_token, one ladder of its own
    # bound) before its reads of each mirrored row's blob, HEADs that are no ladder.
    "tool-fallback-package-blobs.sh": {
        "kind": "command",
        "command": re.compile(r"\btool-fallback-package-blobs\.sh\b"),
        "size": _size_ladders,
        "ladders": (GHCR_TOKEN_MAX_TIME,),
        "case": "other work",
        "note": ("tool-fallback-package-blobs.sh: `.github/scripts/ci-tools.sh#ci_tools_ghcr_token`, + the blob "
                 "reads"),
    },
    # mirror-ci-tools.sh mints its pull,push token, then fetches the primary of each ghcr-mirror row of
    # .github/ci-tools.yaml the package lacks, one ladder each (mirror_ladders).
    "mirror-ci-tools.sh": {
        "kind": "command",
        "command": re.compile(r"\bmirror-ci-tools\.sh\b"),
        "size": _size_mirror_tools,
        "case": "other work",
        "note": ("mirror-ci-tools.sh: `.github/scripts/ci-tools.sh#ci_tools_ghcr_token` and "
                 "`.github/scripts/mirror-ci-tools.sh#ci_tools_curl` of each ghcr-mirror row, + the registry reads "
                 "and pushes"),
    },
}

