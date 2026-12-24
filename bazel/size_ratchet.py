"""Check exceptional Bazel test budgets against the graph and the change base."""

import contextlib
import io
import os
import re
import shlex
import subprocess
from dataclasses import dataclass
from pathlib import Path

from bazel_patterns import QueryFailed, RuleGraph, values

EXCEPTIONS = Path("bazel/test-size-exceptions.tsv")
SIZES = ("small", "medium", "large", "enormous")
RC = Path(".bazelrc")
TIMEOUTS = ("short", "moderate", "long", "eternal")
SIZE_TIMEOUT = dict(zip(SIZES, TIMEOUTS))
INTERNAL = {"ci-inner", "ci-service-inner"}
SEED_COMMIT = "607d8300b40c2ad36fd842afed96257846ffc0b5"
SEED_BLOB = "9efd4a811f7d05e89659c8e63db0dad21c999bea"
CI_LEG = Path(".github/scripts/ci-leg.sh")
WORKFLOWS = Path(".github/workflows")
CI_WORKFLOW = WORKFLOWS / "ci.yaml"
CI_SCRIPT = re.compile(
    r"(?<![\w./-])(?:\./)?((?:[\w.-]+/)*[\w.-]+\.(?:sh|bash|py|js|mjs|cjs|ts|rb|pl))\b"
)
LOCAL_ACTION = re.compile(r"^\s*(?:-\s*)?uses:\s*\./([\w./-]+)\s*$")
CI_TIMEOUT = re.compile(r"(?<![\w-])--test_timeout(?==|\s|$)(?:=|\s+)?([^\s;&|()<>]*)")
IMAGE_TARGET = re.compile(r"([A-Z_]+_TARGET)=(//\S+)")
TARGET_WORD = re.compile(r"\$\{?([A-Z_]+_TARGET)\}?")
TIMEOUT_FLAG = re.compile(r"--test_timeout(\S*)")
TIMEOUT_MENTION = re.compile(r"test_timeout(?!_filters=)")
BAZEL_FILE = re.compile(
    r"(?:^|/)(?:BUILD|BUILD\.bazel|MODULE\.bazel|MODULE\.bazel\.lock|REPO\.bazel"
    r"|WORKSPACE|WORKSPACE\.bazel|WORKSPACE\.bzlmod|\.bazelrc|\.bazelversion|\.bazelignore)$"
    r"|\.(?:bzl|scl)$|\.MODULE\.bazel$"
)


@dataclass(frozen=True)
class Budget:
    size: str
    timeout: str
    deadline: int | None

    def exceptional(self):
        return (
            self.size != "small" or self.timeout != "short" or (self.deadline or 0) > 60
        )

    def fields(self):
        return (
            self.size,
            self.timeout,
            str(self.deadline) if self.deadline is not None else "-",
        )


@dataclass(frozen=True)
class ExceptionRow:
    budget: Budget
    moved_from: str | None


def scalar(rule, attr, default, allowed):
    observed = values(rule.attrs[attr]) if attr in rule.attrs else (default,)
    if len(observed) != 1 or observed[0] not in allowed:
        raise ValueError(f"expected one Bazel {attr}, got {observed!r}")
    return observed[0]


def seconds(value):
    if not re.fullmatch(r"[1-9][0-9]*", value):
        raise ValueError(f"expected positive whole seconds, got {value!r}")
    return int(value)


def public_tests(graph):
    tags = {label: set(graph.values(label, "tags")) for label in graph.tests()}
    stack = [label for label, held in tags.items() if not INTERNAL & held]
    inners = set()
    while stack:
        label = stack.pop()
        kind = graph.rules[label].kind
        # The inventory checks ci-inner ownership via a public test's data. Service internals
        # need the actual service/test edge, not just a tag or a data dependency.
        links = []
        if not INTERNAL & tags[label]:
            links.append(("data", "ci-inner"))
        if kind == "timed_service_test":
            links.append(("service", "ci-service-inner"))
        elif kind == "service_test":
            links.append(("test", "ci-service-inner"))
        for attr, marker in links:
            for inner in graph.values(label, attr):
                if inner not in inners and {"manual", marker} <= tags.get(inner, set()):
                    inners.add(inner)
                    if marker == "ci-service-inner":
                        stack.append(inner)
    return sorted(tags.keys() - inners)


def graph_budgets(graph, problems):
    budgets = {}
    runnable = public_tests(graph)
    if not runnable:
        problems.append(
            "the rule graph contains no runnable tests; test budgets are unknown"
        )
    for label in runnable:
        rule = graph.rules[label]
        try:
            size = scalar(rule, "size", "medium", SIZES)
            timeout = scalar(rule, "timeout", SIZE_TIMEOUT[size], TIMEOUTS)
            deadlines = [
                seconds(tag.removeprefix("deadline:"))
                for tag in graph.values(label, "tags")
                if tag.startswith("deadline:")
            ]
            if len(deadlines) > 1:
                raise ValueError("expected at most one deadline tag")
            budgets[label] = Budget(size, timeout, deadlines[0] if deadlines else None)
        except ValueError as error:
            problems.append(f"{label}: {error}")
    return budgets


def shard_count(rule):
    value = rule.attrs.get("shard_count", {"intValue": 0}).get("intValue")
    if type(value) is not int:
        raise ValueError("expected one Bazel shard_count")
    return value


def main_label(label):
    return re.fullmatch(r"//[^:\s]*:[^:\s]+", label)


def read_exceptions(content, source):
    rows = {}
    for number, line in enumerate(content.decode().splitlines(), 1):
        if not line or line.startswith("#"):
            continue
        try:
            label, size, timeout, deadline, *extra = line.split("\t")
            if not main_label(label) or size not in SIZES or timeout not in TIMEOUTS:
                raise ValueError(
                    "expected a main-repository label, Bazel size, timeout and deadline seconds"
                )
            if label in rows:
                raise ValueError(f"duplicate exception for {label}")
            if len(extra) > 1 or (extra and not main_label(extra[0])):
                raise ValueError("from must name one main-repository target")
            rows[label] = ExceptionRow(
                Budget(size, timeout, None if deadline == "-" else seconds(deadline)),
                extra[0] if extra else None,
            )
        except ValueError as error:
            raise ValueError(f"{source}:{number}: {error}") from error
    return rows


def change_base():
    base = os.environ.get("LEGION_BASE_SHA", "")
    kind = os.environ.get("CI_COMPARISON_KIND")
    actions = os.environ.get("GITHUB_ACTIONS") == "true"
    if kind is not None and (kind != "none" or base or actions):
        raise ValueError(
            "comparison UNKNOWN: CI_COMPARISON_KIND=none is only for a local run without LEGION_BASE_SHA"
        )
    if actions and not base:
        # The graph check is a separate step: only ci-leg.sh's child processes inherit its
        # export. The targets job supplies the same base.txt to every graph-check route.
        temp = os.environ.get("RUNNER_TEMP")
        if not temp:
            raise ValueError(
                "comparison UNKNOWN: neither LEGION_BASE_SHA nor RUNNER_TEMP is set in GitHub Actions"
            )
        path = Path(temp, "ci-targets/base.txt")
        try:
            base = path.read_text().strip()
        except OSError as error:
            raise ValueError(
                f"comparison UNKNOWN: cannot read {path}: {error.strerror}"
            ) from error
    if (base or actions) and not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", base):
        raise ValueError(
            "comparison UNKNOWN: the change base must be a full Git commit ID"
        )
    return base


def limits(path):
    flags = []
    # Bazel joins continued lines before reading their tokens. A flag on another
    # command can still take effect through --config, and an import can hide flags.
    for line in path.read_text().replace("\\\n", "").splitlines():
        tokens = shlex.split(line, comments=True)
        if not tokens:
            continue
        command, *args = tokens
        if command in ("import", "try-import"):
            raise ValueError(f"{path}: rc imports can override the test timeouts")
        flags.extend(
            (command, arg)
            for arg in args
            if arg == "--test_timeout" or arg.startswith("--test_timeout=")
        )
    if (
        len(flags) != 1
        or flags[0][0] != "test:ci"
        or not flags[0][1].startswith("--test_timeout=")
    ):
        raise ValueError(f"{path}: expected one test:ci --test_timeout= line")
    numbers = flags[0][1].split("=", 1)[1].split(",")
    if len(numbers) != len(TIMEOUTS):
        raise ValueError(f"{path}: expected four CI timeout category values")
    return dict(zip(TIMEOUTS, map(seconds, numbers)))


def compare_budget(label, budget, old, caps, problems):
    if SIZES.index(budget.size) > SIZES.index(old.size):
        problems.append(f"{label}: size rose from {old.size} to {budget.size}")
    if TIMEOUTS.index(budget.timeout) > TIMEOUTS.index(old.timeout):
        problems.append(f"{label}: timeout rose from {old.timeout} to {budget.timeout}")
    if old.deadline is not None:
        if budget.deadline is None and caps[budget.timeout] > old.deadline:
            problems.append(
                f"{label}: removing deadline {old.deadline} raises the cap to {caps[budget.timeout]}"
            )
        elif budget.deadline is not None and budget.deadline > old.deadline:
            problems.append(
                f"{label}: deadline rose from {old.deadline} to {budget.deadline}"
            )


def compare(head, budgets, before, caps, problems, earlier):
    """Each row against the change base's list, and each listed test's budget against the budget
    it had at the base. A row keeps or moves only a budget a runnable test of the base had
    (earlier, the base graph's budgets), and a row the change adds or edits stays within the base
    row as well: an inherited budget above its row lifts neither."""
    for label in sorted(head.keys() | (before.keys() & budgets.keys())):
        row = head.get(label)
        old = before.get(label)
        source = label
        if old is None:
            source = row.moved_from
            if source is None:
                problems.append(
                    f"{label}: exception added after the change base; make the test small/short/60 s"
                )
                continue
            if source in head:
                problems.append(
                    f"{label}: from {source}: source still has a head exception"
                )
                continue
            old = before.get(source)
            if old is None:
                problems.append(
                    f"{label}: from {source}: source has no exception at the change base"
                )
                continue
        elif row and row.moved_from and row.moved_from != old.moved_from:
            problems.append(
                f"{label}: from is only for a newly moved or split exception"
            )
        if label not in budgets:
            continue
        if source not in earlier:
            if row is not None and budgets[label].exceptional():
                problems.append(
                    f"{label}: the change base has no runnable {source} whose budget this exception keeps; "
                    "make the test small/short/60 s"
                )
            continue
        rises = []
        compare_budget(label, budgets[label], earlier[source], caps, rises)
        if row is not None and row != before.get(label):
            compare_budget(label, budgets[label], old.budget, caps, rises)
        problems.extend(dict.fromkeys(rises))


def files_at(base, scratch, extra_paths=()):
    result = subprocess.run(
        [
            "bash",
            "bazel/change-base.sh",
            ".",
            base,
            str(scratch),
            str(EXCEPTIONS),
            str(RC),
            *extra_paths,
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode:
        raise ValueError(f"cannot read change base {base}: {result.stderr.strip()}")
    return scratch / "files"


def base_exceptions(base, files):
    path = files / EXCEPTIONS
    if path.is_file():
        return read_exceptions(
            path.read_bytes(), f"{base}:{EXCEPTIONS}"
        ), f"change base {base}"
    # While main has not adopted the list, use its audited seed by object ID. Never
    # use a proposed exception file as its own baseline or fall back after adoption.
    ancestor = subprocess.run(
        ["git", "merge-base", "--is-ancestor", SEED_COMMIT, base],
        capture_output=True,
        check=False,
    )
    prior_checker = subprocess.check_output(
        ["git", "ls-tree", base, "--", "bazel/size_ratchet.py"]
    )
    if ancestor.returncode or prior_checker:
        raise ValueError(
            f"change base {base} has no {EXCEPTIONS}; only the introducing change may use the audited seed"
        )
    try:
        seed = subprocess.check_output(["git", "cat-file", "blob", SEED_BLOB])
    except subprocess.CalledProcessError as error:
        raise ValueError(f"cannot read the pinned seed blob {SEED_BLOB}") from error
    return (
        read_exceptions(seed, f"audited seed {SEED_BLOB}"),
        f"audited seed blob {SEED_BLOB} (seed commit {SEED_COMMIT}; trusted base {base} predates the list)",
    )


@dataclass
class Earlier:
    """The change base's list, and the budget and shard_count of each of its runnable tests."""

    rows: dict
    budgets: dict
    shards: dict
    caps: dict

    def changed(self, label, budget, row):
        return (self.budgets.get(label), self.rows.get(label)) != (budget, row)

    def worse(self, label, budget):
        old = self.budgets.get(label)
        if old is None or label in self.rows:
            return True
        rises = []
        compare_budget(label, budget, old, self.caps, rises)
        return bool(rises)

    def more_shards(self, label, shards):
        old = self.shards.get(label)
        return old is None or label in self.rows or shards > old


def ledger(graph, budgets, rows, earlier, problems):
    """The head's budgets against its list. With the change base's state, a finding the base
    already had for the same target, budget and row is the base's, not the change's."""
    expected = set()
    for label, budget in budgets.items():
        try:
            shards = shard_count(graph.rules[label])
        except ValueError as error:
            problems.append(f"{label}: {error}")
            continue
        if not budget.exceptional() and shards <= 1:
            continue
        expected.add(label)
        shown = ", ".join(budget.fields())
        row = rows.get(label)
        if row is None:
            if budget.exceptional() and (
                earlier is None or earlier.worse(label, budget)
            ):
                deadline_fix = (
                    " Set the deadline to at most 60 s."
                    if budget.deadline is not None and budget.deadline > 60
                    else ""
                )
                problems.append(
                    f'{label}: unlisted test budget ({shown}): set size = "small" '
                    f'and use timeout "short" (60 s maximum).{deadline_fix} See CONTRIBUTING.md.'
                )
            if shards > 1 and (earlier is None or earlier.more_shards(label, shards)):
                problems.append(
                    f"{label}: unlisted shard_count {shards}; use at most one shard"
                )
        elif row.budget != budget and (
            earlier is None or earlier.changed(label, budget, row)
        ):
            listed = ", ".join(row.budget.fields())
            problems.append(
                f"{label}: exception disagrees with target ({listed} in list, {shown} in graph)"
            )
    for label in sorted(rows.keys() - expected):
        if earlier is None or earlier.changed(label, budgets.get(label), rows[label]):
            problems.append(
                f"{label}: stale exception; no runnable test with an exceptional budget"
            )


def shell_comment_start(line):
    quote = ""
    escaped = False
    at_word_start = True
    for index, char in enumerate(line):
        if escaped:
            escaped = False
        elif char == "\\" and quote != "'":
            escaped = True
        elif quote:
            if char == quote:
                quote = ""
        elif char in "'\"":
            quote = char
        elif char == "#" and at_word_start:
            return index
        elif char in " \t;&|<>()":
            at_word_start = True
            continue
        at_word_start = False
    return len(line)


def shell_lines(text):
    """Read logical command lines, excluding comments and joining escaped newlines."""
    lines, current = [], ""
    for line in text.split("\n"):
        current += line
        comment = shell_comment_start(current)
        if comment == len(current) and (len(current) - len(current.rstrip("\\"))) % 2:
            current = current[:-1]
            continue
        lines.append(current[:comment])
        current = ""
    return lines


def image_test_timeouts(path):
    """{label: seconds} of each --test_timeout that ci-leg.sh passes, read from its words as Bash
    reads them, each held to the one "$<NAME>_TARGET" its command runs. A flag of any other form,
    or on a command that runs no such target or more than one, is refused rather than read."""
    lines = shell_lines(path.read_text())
    labels = dict(
        match.groups()
        for match in (IMAGE_TARGET.fullmatch(line.strip()) for line in lines)
        if match
    )
    found = {}
    for line in lines:
        mentions = len(TIMEOUT_MENTION.findall(re.sub(r"[\"'\\]", "", line)))
        if not mentions:
            continue
        try:
            words = shlex.split(line)
        except ValueError as error:
            raise ValueError(
                f"{path}: cannot read the words of {line.strip()!r}: {error}"
            ) from error
        values = []
        for index, word in enumerate(words):
            for flag in TIMEOUT_FLAG.finditer(word):
                if flag.group(1).startswith("_filters="):
                    continue
                if word == "--test_timeout" and index + 1 < len(words):
                    values.append(words[index + 1])
                elif flag.start() == 0 and flag.group(1).startswith("="):
                    values.append(flag.group(1)[1:])
                else:
                    raise ValueError(
                        f"{path}: {word!r} is a --test_timeout form this check does not read"
                    )
        if len(values) != mentions:
            raise ValueError(
                f"{path}: {line.strip()!r} spells --test_timeout in a form this check does not read"
            )
        targets = {
            labels.get(match.group(1))
            for match in map(TARGET_WORD.fullmatch, words)
            if match
        }
        if len(values) != 1 or len(targets) != 1 or None in targets:
            raise ValueError(
                f"{path}: {line.strip()!r} passes --test_timeout to no one image target that a <NAME>_TARGET= line names"
            )
        (label,) = targets
        if label in found:
            raise ValueError(f"{path}: {label} has more than one --test_timeout")
        try:
            found[label] = seconds(values[0])
        except ValueError as error:
            raise ValueError(f"{path}: {label}: {error}") from error
    return found


def compare_image_timeouts(current, previous, problems):
    for label, now in sorted(current.items()):
        before = previous.get(label)
        if before is None:
            problems.append(
                f"{CI_LEG}: --test_timeout={now} for {label} is new; the change base passes none"
            )
        elif now > before:
            problems.append(
                f"{CI_LEG}: --test_timeout for {label} rose from {before} to {now}"
            )
    for label in sorted(previous.keys() - current.keys()):
        problems.append(
            f"{CI_LEG}: --test_timeout={previous[label]} for {label} is removed, so .bazelrc's category value bounds it"
        )


def timeout_pins(path, commands):
    pins = set()
    for line in commands:
        for match in CI_TIMEOUT.finditer(re.sub(r"[\"'\\]", "", line)):
            value = match[1]
            if path.suffix not in (".sh", ".bash", ".yml", ".yaml") and not re.match(
                r"[+-]?[0-9]", value
            ):
                continue
            try:
                values = tuple(map(seconds, value.split(",")))
                if len(values) not in (1, len(TIMEOUTS)):
                    raise ValueError("expected one or four category values")
            except ValueError as error:
                raise ValueError(f"{path}: --test_timeout={value}: {error}") from error
            pins.add(values if len(values) > 1 else values * len(TIMEOUTS))
    return pins


def lower_timeout_caps(caps, pins):
    return dict(zip(TIMEOUTS, map(min, zip(caps.values(), *pins))))


def ci_timeout_pins(root):
    def read(paths):
        for path in sorted(paths):
            if (root / path).is_file():
                yield path, (root / path).read_text()

    workflows = (path.relative_to(root) for path in (root / WORKFLOWS).glob("*"))
    return collect_ci_timeout_pins(workflows, read)


def base_ci_timeout_pins(base):
    blobs = {}
    entries = subprocess.check_output(["git", "ls-tree", "--full-tree", "-rz", base])
    for record in entries.split(b"\0")[:-1]:
        entry, filename = record.split(b"\t", 1)
        mode, kind, oid = entry.split()
        if kind == b"blob" and mode in (b"100644", b"100755"):
            blobs[Path(os.fsdecode(filename))] = oid

    def read(paths):
        existing = sorted(paths & blobs.keys())
        if not existing:
            return
        content = subprocess.check_output(
            ["git", "cat-file", "--batch"],
            input=b"".join(blobs[path] + b"\n" for path in existing),
        )
        with io.BytesIO(content) as response:
            for path in existing:
                header = response.readline().split()
                if len(header) != 3 or header[:2] != [blobs[path], b"blob"]:
                    raise ValueError(f"cannot read {path} at change base {base}")
                text = response.read(int(header[2])).decode()
                if response.read(1) != b"\n":
                    raise ValueError(f"incomplete content for {path} at change base {base}")
                yield path, text

    workflows = (path for path in blobs if path.parent == WORKFLOWS)
    return collect_ci_timeout_pins(workflows, read)


def collect_ci_timeout_pins(workflows, read):
    pending = {path for path in workflows if path.suffix in (".yaml", ".yml")}
    seen = set()
    pins = {}
    while pending:
        seen.update(pending)
        refs = set()
        for path, text in read(pending):
            commands = shell_lines(text)
            if values := timeout_pins(path, commands):
                pins[path] = values
            for line in commands:
                words = re.sub(r"[\"'\\]", "", line)
                for match in CI_SCRIPT.finditer(words):
                    ref = Path(match[1])
                    refs.add(ref)
                    if path.suffix not in (".yaml", ".yml"):
                        refs.add(path.parent / ref)
                if action := LOCAL_ACTION.fullmatch(words):
                    refs.update(Path(action[1]) / name for name in ("action.yml", "action.yaml"))
        pending = {
            path for path in refs - seen
            if path != CI_LEG
            and not {"..", "testdata"}.intersection(path.parts)
            and not path.name.endswith(("_test.py", ".test.sh"))
        }
    return pins


def compare_ci_timeout_pins(current, previous, old_caps, problems):
    caps = lower_timeout_caps(old_caps, [pin for pins in previous.values() for pin in pins])
    for path, pins in current.items():
        for pin in sorted(pins - previous.get(path, set())):
            for category, value in zip(TIMEOUTS, pin):
                if value > caps[category]:
                    problems.append(
                        f"{path}: --test_timeout={value} exceeds the base's {category} timeout ({caps[category]} s)"
                    )


def same_rules(base):
    """Whether the tree's rules are the change base's: no file Bazel reads rules from differs, and
    no file is added, deleted or renamed, since a glob can make a new file a new target."""
    changes = subprocess.check_output(
        ["git", "diff", "--name-status", "--no-renames", "-z", base, "--"], text=True
    ).split("\0")[:-1]
    untracked = subprocess.check_output(
        ["git", "ls-files", "--others", "--exclude-standard", "-z"], text=True
    )
    return not untracked and all(
        status == "M" and not BAZEL_FILE.search(path)
        for status, path in zip(changes[::2], changes[1::2])
    )


def graph_at(base, scratch):
    worktree = Path(scratch) / "change-base-tree"
    try:
        subprocess.run(
            ["git", "worktree", "add", "--quiet", "--detach", str(worktree), base],
            capture_output=True,
            text=True,
            check=True,
        )
        with contextlib.chdir(worktree):
            return RuleGraph.load()
    except subprocess.CalledProcessError as error:
        raise ValueError(
            f"cannot check out change base {base} to read its rule graph: {error.stderr.strip()}"
        ) from error
    except QueryFailed as error:
        raise ValueError(
            f"cannot read the rule graph at change base {base}: {error}"
        ) from error
    finally:
        if worktree.exists():
            subprocess.run(
                [os.environ.get("BAZEL", "bazel"), "clean", "--expunge"],
                cwd=worktree,
                capture_output=True,
                check=False,
            )
            subprocess.run(
                ["git", "worktree", "remove", "--force", str(worktree)],
                capture_output=True,
                check=False,
            )


def base_graph(base, graph, scratch):
    if same_rules(base):
        return (
            graph,
            "the tree's own rule graph, since no file Bazel reads rules from differs",
        )
    return graph_at(base, scratch), f"the rule graph at {base}"


def earlier_state(base, graph, budgets, before, caps, scratch):
    earlier_graph, source = base_graph(base, graph, scratch)
    earlier_budgets = (
        budgets if earlier_graph is graph else graph_budgets(earlier_graph, [])
    )
    shards = {}
    for label in earlier_budgets:
        with contextlib.suppress(ValueError):
            shards[label] = shard_count(earlier_graph.rules[label])
    return Earlier(before, earlier_budgets, shards, caps), source


def check(graph, scratch, *, check_cases=None):
    problems = []
    budgets = graph_budgets(graph, problems)
    head = caps = None
    summary = None
    try:
        caps = limits(RC)
    except (OSError, ValueError) as error:
        problems.append(str(error))
    try:
        head = read_exceptions(EXCEPTIONS.read_bytes(), EXCEPTIONS)
    except (OSError, ValueError) as error:
        problems.append(str(error))
    base = files = earlier = None
    relative = []
    try:
        base = change_base()
        if not base:
            print(
                "test size ratchet: comparison UNKNOWN (no change base). Checked head declarations and exceptions only."
            )
        else:
            extra = ("bazel/casecap/graph.py",) if check_cases else ()
            files = files_at(base, scratch, (str(CI_LEG), *extra))
        if base and head is not None and caps is not None:
            old_caps = limits(files / RC)
            for category in TIMEOUTS:
                if caps[category] > old_caps[category]:
                    relative.append(
                        f"{RC}: CI {category} timeout rose from {old_caps[category]} to {caps[category]}"
                    )
            if CI_LEG.exists():
                base_leg = files / CI_LEG
                compare_image_timeouts(
                    image_test_timeouts(CI_LEG),
                    image_test_timeouts(base_leg) if base_leg.is_file() else {},
                    relative,
                )
            else:
                compare_ci_timeout_pins(
                    ci_timeout_pins(Path(".")),
                    base_ci_timeout_pins(base),
                    old_caps,
                    relative,
                )
            before, source = base_exceptions(base, files)
            earlier, graph_source = earlier_state(
                base, graph, budgets, before, caps, scratch
            )
            compare(head, budgets, before, caps, relative, earlier.budgets)
            summary = (
                f"compared {len(head)} exception{'s' if len(head) != 1 else ''} with {source}, "
                f"and each test's budget with {graph_source}"
            )
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        relative.extend(
            line
            if line.startswith("comparison UNKNOWN")
            else f"comparison UNKNOWN: {line}"
            for line in str(error).splitlines()
        )
    inherited = []
    if head is not None:
        ledger(graph, budgets, head, earlier, problems)
        if earlier is not None:
            ledger(graph, budgets, head, None, inherited)
            inherited = [finding for finding in inherited if finding not in problems]
    problems.extend(relative)
    (scratch / "test-size-problems").write_text(
        "".join(f"{problem}\n" for problem in problems)
    )
    (scratch / "test-size-inherited").write_text(
        "".join(f"{finding}\n" for finding in inherited)
    )
    if summary is not None:
        print(f"test size ratchet: {summary}")
    if check_cases and caps is not None:
        ceilings = {
            label: min(caps[budget.timeout], budget.deadline or caps[budget.timeout])
            for label, budget in budgets.items()
        }
        case_problems = []
        check_cases(
            graph,
            Path("."),
            ceilings,
            base if files is not None else None,
            files,
            case_problems,
        )
        (scratch / "test-case-problems").write_text(
            "".join(f"{problem}\n" for problem in case_problems)
        )
    return base if files is not None else None
