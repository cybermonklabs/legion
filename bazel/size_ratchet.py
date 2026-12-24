"""Check exceptional Bazel test budgets against the graph and the change base."""

import contextlib
import json
import os
import re
import shlex
import subprocess
from dataclasses import dataclass
from fractions import Fraction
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
MODELS = Path("tests/models/manifest.json")
MODEL_LIMIT = 300
MODEL_WRAPPER = "//bazel/tools:with-tools.sh"
MODEL_CHECKOUT = "//bazel/sh:checkout.sh"
MODEL_BINARY = "//tools/models/cmd/models"
MODEL_ARGS = (
    "--",
    "bash",
    "tests/models/matrix-leg.sh",
    "run",
    f"$${{TEST_SRCDIR}}/_main/$(rootpath {MODEL_BINARY})",
)
DURATION_PART = re.compile(r"([0-9]+(?:\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h)")
DURATION_NANOS = {
    "ns": 1,
    "us": 1000,
    "µs": 1000,
    "μs": 1000,
    "ms": 1000000,
    "s": 1000000000,
    "m": 60000000000,
    "h": 3600000000000,
}


def within_model_limit(limit):
    if not isinstance(limit, str):
        return False
    remaining = limit.removeprefix("+")
    nanos = 0
    while remaining:
        part = DURATION_PART.match(remaining)
        if part is None:
            return False
        count, unit = part.groups()
        nanos += int(Fraction(count) * DURATION_NANOS[unit])
        if nanos > MODEL_LIMIT * DURATION_NANOS["s"]:
            return False
        remaining = remaining[part.end() :]
    return nanos > 0


def fast_model_legs(path):
    try:
        manifest = json.loads(path.read_bytes())
    except (OSError, ValueError):
        return set()
    if not isinstance(manifest, dict) or manifest.get("schema") != 1:
        return set()
    allowed = set()
    models = manifest.get("models")
    if not isinstance(models, list):
        return allowed
    for model in models:
        if not isinstance(model, dict) or not isinstance(model.get("id"), str):
            continue
        model_id = model["id"]
        depths = model.get("depths")
        ci = depths.get("ci") if isinstance(depths, dict) else None
        if not isinstance(ci, dict) or not within_model_limit(ci.get("limit")):
            continue
        legs = ci.get("legs")
        if legs is None:
            allowed.add(model_id)
        elif isinstance(legs, list):
            allowed.update(
                f"{model_id}/{leg['name']}"
                for leg in legs
                if isinstance(leg, dict) and isinstance(leg.get("name"), str)
            )
    return allowed


def holds_model_fast_check(rule, budget, legs):
    if (
        rule.kind != "sh_test"
        or budget.size != "small"
        or budget.timeout != "moderate"
        or (budget.deadline or 0) > MODEL_LIMIT
    ):
        return False
    srcs = values(rule.attrs.get("srcs"))
    args = values(rule.attrs.get("args"))
    data = values(rule.attrs.get("data"))
    env = {
        entry.get("key"): entry.get("value")
        for entry in rule.attrs.get("env", {}).get("stringDictValue", ())
    }
    if env.get("LEGION_WRAPPED_TEST") != f"$(rlocationpath {MODEL_CHECKOUT})":
        return False
    if MODEL_CHECKOUT not in data or f"{MODEL_BINARY}:models" not in data:
        return False
    if budget.deadline is None:
        if srcs != (MODEL_WRAPPER,):
            return False
    else:
        if (
            srcs != ("//bazel/sh:deadline.sh",)
            or MODEL_WRAPPER not in data
            or args[:2] != (str(budget.deadline), f"$(rootpath {MODEL_WRAPPER})")
        ):
            return False
        args = args[2:]
    if args[-1:] == ("ci",):
        args = args[:-1]
    return (
        len(args) == len(MODEL_ARGS) + 1
        and args[:-1] == MODEL_ARGS
        and args[-1] in legs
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


def limits(path):
    flags = []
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


def base_graph(base, scratch):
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


def declarations(graph, budgets, rows, model_legs, problems):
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
        if (
            count <= 1
            and row is None
            and holds_model_fast_check(graph.rules[label], budget, model_legs)
        ):
            continue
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
        declarations(graph, budgets, head, fast_model_legs(MODELS), problems)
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
            extra = (str(MODELS),)
            if check_cases:
                extra += ("bazel/casecap/graph.py",)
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
                old_graph = base_graph(base, scratch)
                unknown = []
                old_budgets = graph_budgets(old_graph, unknown)
                old_rules = declarations(
                    old_graph, old_budgets, before, fast_model_legs(files / MODELS), unknown
                )
                if unknown:
                    raise ValueError("\n".join(unknown))
                compare(head, budgets, before, caps, problems, old_budgets)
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
