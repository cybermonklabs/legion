"""Check exceptional Bazel test budgets against the graph and the change base."""

import contextlib
import os
import re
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
        raise ValueError("comparison UNKNOWN: LEGION_BASE_SHA is required in GitHub Actions")
    if (base or actions) and not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", base):
        raise ValueError(
            "comparison UNKNOWN: the change base must be a full Git commit ID"
        )
    return base


def rc_words(path):
    text = path.read_text()
    if "\0" in text:
        raise ValueError(f"{path}: NUL in Bazel rc")
    for line in text.replace("\\\n", "").split("\n"):
        chars = iter(line.strip(" \t\r\v\f"))
        words, word, quote = [], [], None
        for char in chars:
            if char == "\\":
                char = next(chars, None)
                if char is None:
                    raise ValueError(f"{path}: dangling escape in Bazel rc")
                word.append(char)
            elif quote:
                if char == quote:
                    quote = None
                else:
                    word.append(char)
            elif char == "#":
                break
            elif char in "'\"":
                quote = char
            elif char in " \t\r":
                if word:
                    words.append("".join(word))
                    word.clear()
            else:
                word.append(char)
        if quote:
            raise ValueError(f"{path}: unterminated quote in Bazel rc")
        if word:
            words.append("".join(word))
        if words:
            yield words


def limits(path):
    flags = []
    for command, *args in rc_words(path):
        if command.startswith(("import", "try-import")):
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
    moved = {}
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
            if source in moved:
                problems.append(
                    f"{label}: from {source}: source already moved to {moved[source]}"
                )
                continue
            moved[source] = label
        elif row and row.moved_from and row.moved_from != old.moved_from:
            problems.append(
                f"{label}: from is only for a newly moved exception"
            )
        if label not in budgets:
            continue
        if source not in earlier:
            if row is not None:
                problems.append(
                    f"{label}: the change base has no runnable {source} whose budget this exception keeps"
                )
            continue
        rises = []
        compare_budget(label, budgets[label], earlier[source], caps, rises)
        if row != before.get(label):
            budget = row.budget if row is not None else budgets[label]
            compare_budget(label, budget, old.budget, caps, rises)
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


def same_rules(base):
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


def base_graph(base, graph, scratch):
    if same_rules(base):
        return graph
    tree = scratch.resolve() / "size-base"

    def worktree(action, *args):
        result = subprocess.run(
            ["git", "worktree", action, *args],
            capture_output=True,
            text=True,
            check=False,
        )
        if result.returncode:
            raise ValueError(
                f"cannot {action} worktree for change base {base}: {result.stderr.strip()}"
            )

    worktree("add", "--quiet", "--detach", str(tree), base)
    try:
        with contextlib.chdir(tree):
            return RuleGraph.load(
                pattern='kind(".*_test rule", //...)',
                startup_flags=(
                    "--batch",
                    f"--output_base={tree.parent / 'size-base-output'}",
                ),
            )
    except (QueryFailed, KeyError, TypeError, ValueError) as error:
        raise ValueError(
            f"cannot read the rule graph at change base {base}: {error}"
        ) from error
    finally:
        worktree("remove", "--force", str(tree))


@dataclass
class Declarations:
    rows: dict[str, ExceptionRow]
    budgets: dict[str, Budget]
    shards: dict[str, int]
    findings: dict[tuple[str, str], str]

    def inherits(self, key, base, caps):
        if key not in base.findings:
            return False
        label, kind = key
        if kind == "budget":
            rises = []
            compare_budget(label, self.budgets[label], base.budgets[label], caps, rises)
            return not rises
        if kind == "shards":
            return self.shards[label] <= base.shards[label]
        return (
            self.budgets.get(label) == base.budgets.get(label)
            and self.rows[label] == base.rows[label]
        )


def declarations(graph, budgets, rows, problems):
    findings = {}
    shards = {}
    expected = set()
    for label, budget in budgets.items():
        try:
            count = shard_count(graph.rules[label])
        except ValueError as error:
            problems.append(f"{label}: {error}")
            continue
        shards[label] = count
        if not budget.exceptional() and count <= 1:
            continue
        row = rows.get(label)
        expected.add(label)
        shown = ", ".join(budget.fields())
        if row is None:
            if budget.exceptional():
                deadline_fix = (
                    " Set the deadline to at most 60 s."
                    if budget.deadline is not None and budget.deadline > 60
                    else ""
                )
                findings[label, "budget"] = (
                    f'{label}: unlisted test budget ({shown}): set size = "small" '
                    f'and use timeout "short" (60 s maximum).{deadline_fix} See CONTRIBUTING.md.'
                )
            if count > 1:
                findings[label, "shards"] = (
                    f"{label}: unlisted shard_count {count}; use at most one shard"
                )
        elif row.budget != budget:
            listed = ", ".join(row.budget.fields())
            findings[label, "mismatch"] = (
                f"{label}: exception disagrees with target ({listed} in list, {shown} in graph)"
            )
    for label in sorted(rows.keys() - expected):
        findings[label, "stale"] = (
            f"{label}: stale exception; no runnable test with an exceptional budget"
        )
    return Declarations(rows, budgets, shards, findings)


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
    current = (
        declarations(graph, budgets, head, problems)
        if head is not None
        else None
    )
    base = files = earlier = None
    try:
        base = change_base()
        if not base:
            print(
                "test size ratchet: comparison UNKNOWN (no change base). Checked head declarations and exceptions only."
            )
        else:
            extra = ("bazel/casecap/graph.py",) if check_cases else ()
            files = files_at(base, scratch, extra)
        if base and current is not None and caps is not None:
            old_caps = limits(files / RC)
            for category in TIMEOUTS:
                if caps[category] > old_caps[category]:
                    problems.append(
                        f"{RC}: CI {category} timeout rose from {old_caps[category]} to {caps[category]}"
                    )
            before, source = base_exceptions(base, files)
            if current.findings or head or before.keys() & budgets.keys():
                old_graph = base_graph(base, graph, scratch)
                unknown = []
                old_budgets = graph_budgets(old_graph, unknown)
                old_rules = declarations(old_graph, old_budgets, before, unknown)
                if unknown:
                    raise ValueError("\n".join(unknown))
                compare(head, budgets, before, caps, problems, old_budgets)
                for label, count in current.shards.items():
                    old_count = old_rules.shards.get(label, 1)
                    if label in head and count > max(1, old_count):
                        problems.append(
                            f"{label}: shard_count rose from {old_count} to {count}"
                        )
                earlier = old_rules
            summary = f"compared {len(head)} exception{'s' if len(head) != 1 else ''} with {source}"
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        problems.extend(
            line
            if line.startswith("comparison UNKNOWN")
            else f"comparison UNKNOWN: {line}"
            for line in str(error).splitlines()
        )
    inherited = []
    if current is not None:
        for key, message in current.findings.items():
            if earlier is not None and current.inherits(key, earlier, caps):
                inherited.append(message)
            else:
                problems.append(message)
    (scratch / "test-size-inherited").write_text(
        "".join(f"{finding}\n" for finding in inherited)
    )
    (scratch / "test-size-problems").write_text(
        "".join(f"{problem}\n" for problem in problems)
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
