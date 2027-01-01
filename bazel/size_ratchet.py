"""Check exceptional Bazel test budgets against the graph and the change base."""

import contextlib
import json
import os
import re
import shlex
import subprocess
import textwrap
from dataclasses import dataclass
from pathlib import Path

import bazel_patterns
from bazel_patterns import QueryFailed, RuleGraph, values
from ratchet_moves import by_row, consume_move, split_suites, take_shard

EXCEPTIONS = Path("bazel/test-size-exceptions.tsv")
SIZES = ("small", "medium", "large", "enormous")
RC = Path(".bazelrc")
CI_WORKFLOW = Path(".github/workflows/ci.yaml")
TIMEOUTS = ("short", "moderate", "long", "eternal")
BAZEL_TIMEOUTS = dict(zip(TIMEOUTS, (60, 300, 900, 3600)))
SIZE_TIMEOUT = dict(zip(SIZES, TIMEOUTS))
INTERNAL = {"ci-inner", "ci-service-inner"}
SEED_COMMIT = "607d8300b40c2ad36fd842afed96257846ffc0b5"
SEED_BLOB = "9efd4a811f7d05e89659c8e63db0dad21c999bea"
RUN_STEP = re.compile(r"""^ *(?:- +)?(?:run|'run'|"run"):\s*(.*)$""")
BLOCK_SCALAR = re.compile(r":\s*([|>])(?:[-+][1-9]?|[1-9][-+]?)?(?:\s+#.*)?\s*$")
BAZEL_TEST = re.compile(r"\bbazel(?:isk)?\s+test\b")
TIMEOUT_MENTION = re.compile(r"--test_timeout(?!_filters\b)")
HERE_DOC = re.compile(r"""(?<!<)<<(-?)(?!<)\s*(['"]?)([\w-]+)\2(?=\s|[;&|]|$)""")
SHELL_TOKENS = re.compile(r"""'[^']*'|"(?:\\.|[^"\\])*"|\\.|(?P<separator>[;&|]+)""")

CUT_FIXTURE = "//bazel/go/testdata/wrapped:cut_deadline_test"
DEADLINE_RUNNER = "//bazel/sh:deadline.sh"


def given(graph, name, attribute):
    held = graph.rules[name].attrs.get(attribute, {})
    return held.get("stringValue") if held.get("explicitlySpecified", False) else None


def timeout_of(graph, name):
    timeout = given(graph, name, "timeout") or SIZE_TIMEOUT.get(given(graph, name, "size") or "medium")
    if timeout not in TIMEOUTS:
        raise ValueError(f"{name} runs under the timeout {timeout!r}, none of {', '.join(TIMEOUTS)}")
    return timeout


def check_deadlines(graph, caps, problems):
    checked = cut = wrapped = short = 0
    initial = len(problems)
    for name in sorted(graph.tests()):
        tags = [tag for tag in graph.values(name, "tags") if tag.startswith("deadline:")]
        if not tags:
            continue
        try:
            if len(tags) != 1:
                raise ValueError
            deadline = seconds(tags[0].removeprefix("deadline:"))
        except ValueError:
            problems.append(f"{name} carries the deadline tags {', '.join(tags)}, not one deadline of whole seconds above 0")
            return 2
        if name == CUT_FIXTURE:
            cut += 1
            continue
        checked += 1
        runner = None
        try:
            timeout = timeout_of(graph, name)
            if graph.rules[name].kind == "timed_service_test" or graph.values(name, "srcs") == (DEADLINE_RUNNER,):
                args = graph.values(name, "args")
                first = args[0] if args else "(none)"
                if not first.isdigit() or int(first) <= 0:
                    raise ValueError(f"{name} runs under {DEADLINE_RUNNER}, whose first arg {first!r} is no deadline of whole seconds above 0")
                runner = int(first)
                wrapped += 1
        except ValueError as error:
            problems.append(str(error))
            return 2
        if deadline > caps[timeout]:
            needed = next((category for category, cap in caps.items() if cap >= deadline), None)
            fix = (f'give it timeout = "{needed}" with the reason on that line, or a shorter deadline' if needed
                   else f"no category holds it: give it a deadline of at most {max(caps.values())} s")
            problems.append(f"{name}: its deadline of {deadline} s is longer than its timeout {timeout} "
                            f"({caps[timeout]} s), so Bazel ends it before its deadline: {fix}")
        elif runner is not None and deadline > runner:
            problems.append(f"{name}: its deadline of {deadline} s is longer than the {runner} s deadline.sh runs it "
                            "under (its first arg), so deadline.sh ends it before its deadline: give deadline.sh the deadline "
                            "as its first arg, or a shorter deadline")
        elif runner is not None and deadline < runner:
            short += 1
            problems.append(f"{name}: its deadline of {deadline} s is shorter than the {runner} s deadline.sh runs it "
                            "under (its first arg), so it may run past the deadline its tag gives, the limit the ratchet "
                            "compares: give deadline.sh the deadline as its first arg")
    skipped = f"; {cut} cut fixture(s) not read" if cut else ""
    if not checked:
        problems.append(f"UNKNOWN: no test of the {len(graph.rules)} rules in the answer "
                        f"carries a deadline:<seconds> tag{skipped}, so no deadline was compared")
        return 2
    ran = f"; deadline.sh runs {wrapped} of the {checked}"
    faults = len(problems) - initial
    if faults:
        counts = []
        if faults > short:
            counts.append(f"{faults - short} of the {checked} tests with a deadline run under a timeout shorter than it")
        if short:
            counts.append(f"{short} of the {checked} tests with a deadline carry one shorter than deadline.sh's first arg")
        print(f"{'; '.join(counts)}{skipped}{ran}")
        return 1
    print(f"each of the {checked} tests with a deadline runs under a timeout that holds "
          f"it{skipped}{ran}")
    return 0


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


NATIVE_REFILL = "//packages/envoy/scripts:e2e_refill_native"
NATIVE_REFILL_BUDGET = Budget("small", "eternal", 3600)
NATIVE_REFILL_APPROVAL = "dispatch://INFRA-8473/ask/babeb8d4-4316-46c1-84b7-4004cdd5516a#b-b6"
NATIVE_REFILL_ARGS = (
    "3600",
    "$(rootpath //bazel/sh:harness.sh)",
    "packages/envoy/scripts/e2e-refill.sh",
    "--binaries",
    "$(rootpath :e2e_refill_binaries)",
    "--listener-bin",
    "$(rootpath //packages/envoy/cmd/listener:listener)",
    "--original-fixtures",
    "--scenario",
    "all",
)
NATIVE_REFILL_DATA = (
    "//:bazel_pins",
    "//bazel/sh:harness.sh",
    "//bazel/tools:nats_server_2_14_10",
    "//packages/envoy/cmd/listener:listener",
    "//packages/envoy/scripts:e2e-refill-live.sh",
    "//packages/envoy/scripts:e2e-refill.sh",
    "//packages/envoy/scripts:e2e_refill_binaries",
    "//packages/envoy/scripts:lib/listener-rig.sh",
    "//packages/envoy/scripts:lib/nats-host.sh",
)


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
        if label == NATIVE_REFILL:
            continue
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
    inners.discard(NATIVE_REFILL)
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


def shard_counts(graph, labels, problems):
    """The shard_count of each label, 0 where it sets none, and a finding for each it cannot read."""
    counts = {}
    for label in labels:
        try:
            counts[label] = shard_count(graph.rules[label])
        except ValueError as error:
            problems.append(f"{label}: {error}")
    return counts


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


def limits(path, *, required=True):
    flags = []
    for command, *args in rc_words(path):
        if command.startswith(("import", "try-import")):
            raise ValueError(f"{path}: rc imports can override the test timeouts")
        flags.extend(
            (command, arg)
            for arg in args
            if arg == "--test_timeout" or arg.startswith("--test_timeout=")
        )
    if not flags and not required:
        return None
    if len(flags) != 1 or flags[0][0] != "test:ci" or not flags[0][1].startswith("--test_timeout="):
        count = "one" if required else "at most one"
        raise ValueError(f"{path}: expected {count} test:ci --test_timeout= line")
    try:
        return dict(zip(TIMEOUTS, timeout_pin(flags[0][1].split("=", 1)[1], scalar=False)))
    except ValueError as error:
        raise ValueError(f"{path}: {error}") from error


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


def compare(head, budgets, shards, before, caps, problems, earlier):
    """A moved or changed row cannot exceed the base row or the source test's budget. A new test whose
    row names a source that keeps its own row takes one shard that source gives up (take_shard), with
    its size and timeout and no later deadline, and keeps its own shard_count."""
    moved, moved_from, taken = {}, {}, {}
    for label in sorted(head.keys() | (before.keys() & budgets.keys())):
        row = head.get(label)
        if label == NATIVE_REFILL or (row and native_refill_row_problem(label, row.moved_from)):
            continue
        old = before.get(label)
        source = label
        shard = False
        if old is None:
            source = row.moved_from
            if source is None:
                problems.append(
                    f"{label}: exception added after the change base; make the test small/short/60 s"
                )
                continue
            shard = source in head
            old = before.get(source)
            if old is None:
                problems.append(
                    f"{label}: from {source}: source has no exception at the change base"
                )
                continue
            previous = None if shard else consume_move(moved, source, label)
            if previous is not None:
                problems.append(f"{label}: from {source}: source already moved to {previous}")
                continue
        elif row and row.moved_from and row.moved_from != old.moved_from:
            problems.append(
                f"{label}: from is only for a newly moved exception"
            )
        if label not in budgets:
            continue
        if source not in earlier.budgets:
            if row is not None and budgets[label].exceptional():
                problems.append(
                    f"{label}: the change base has no runnable {source} whose budget this exception keeps; "
                    "make the test small/short/60 s"
                )
            continue
        rises = []
        compare_budget(label, budgets[label], earlier.budgets[source], caps, rises)
        if row is not None and row != before.get(label):
            compare_budget(label, budgets[label], old.budget, caps, rises)
        origin, budget = earlier.budgets[source], budgets[label]
        if shard and not rises and (budget.size, budget.timeout) != (origin.size, origin.timeout):
            rises.append(
                f"{label}: from {source}: a test that takes a shard keeps the size and timeout of its source "
                f"({origin.size}, {origin.timeout}), not ({budget.size}, {budget.timeout})"
            )
        if shard and not rises and (problem := take_shard(taken, source, label, shards, earlier.shards)):
            rises.append(f"{label}: from {source}: source still has a head exception, and {problem}")
        problems.extend(dict.fromkeys(rises))
        if source != label and label not in earlier.budgets and not rises and not shard:
            moved_from[label] = source
    return moved_from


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
            str(CI_WORKFLOW),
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


def base_tree(scratch):
    """The worktree of the change base that base_graph adds in scratch and removes."""
    return scratch.resolve() / "size-base"


def base_graph(base, scratch):
    tree = base_tree(scratch)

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
class Earlier:
    """The change base's list, and the budget and shard_count of each of its runnable tests."""

    rows: dict[str, ExceptionRow]
    budgets: dict[str, Budget]
    shards: dict[str, int]
    caps: dict[str, int]

    def changed(self, label, budget, row):
        return (self.budgets.get(label), self.rows.get(label)) != (budget, row)

    def worse(self, label, budget):
        old = self.budgets.get(label)
        if old is None or not old.exceptional() or label in self.rows:
            return True
        rises = []
        compare_budget(label, budget, old, self.caps, rises)
        return bool(rises)

    def more_shards(self, label, shards):
        old = self.shards.get(label)
        return old is None or label in self.rows or shards > old

    def needs_row(self, label):
        budget = self.budgets.get(label)
        return self.shards.get(label, 0) > 1 or (
            budget is not None and budget.exceptional()
        )


def native_refill_literal_attributes(rule, names):
    record = json.loads(rule.line)
    raw = record["rule"]
    if (record["type"], raw["name"], raw["ruleClass"]) != ("RULE", NATIVE_REFILL, rule.kind):
        return False
    attrs = [attr for attr in raw["attribute"] if attr["name"] in names]
    if len(attrs) != len({attr["name"] for attr in attrs}):
        return False
    if any("selectorList" in attr or attr.get("type") == "SELECTOR_LIST" for attr in attrs):
        return False
    env = rule.attrs.get("env", {})
    inherit = rule.attrs.get("env_inherit", {})
    metadata = {"name", "type", "explicitlySpecified", "nodep", "sourceAspectName"}
    return (
        env.keys() <= metadata | {"stringDictValue"}
        and env.get("type") == "STRING_DICT"
        and env.get("stringDictValue") == [{
            "key": "REFILL_LEGACY_NATS_RUNFILE",
            "value": "$(rlocationpath //bazel/tools:nats_server_2_14_10)",
        }]
        and inherit.keys() <= metadata | {"stringListValue"}
        and inherit.get("type") == "STRING_LIST"
        and inherit.get("stringListValue", []) == []
    )


def native_refill_false(attr):
    return (
        attr.get("type") == "BOOLEAN"
        and attr.get("booleanValue") is False
        and attr.get("intValue", 0) == 0
        and attr.get("stringValue", "false") == "false"
    )


def native_refill_literals_match(rule):
    """Verify the exact declaration against the inventory and a query that preserves selectors."""
    budget = NATIVE_REFILL_BUDGET
    execution_flags = ("local", "flaky")
    platforms = tuple(platform.lstrip("@") for platform in values(rule.attrs.get("target_compatible_with")))
    if not (
        rule.kind == "sh_test"
        and values(rule.attrs.get("size")) == (budget.size,)
        and values(rule.attrs.get("timeout")) == (budget.timeout,)
        and "shard_count" in rule.attrs and shard_count(rule) == 0
        and set(values(rule.attrs.get("tags"))) == {"manual", f"deadline:{budget.deadline}"}
        and sorted(platforms) == ["platforms//cpu:aarch64", "platforms//os:linux"]
        and values(rule.attrs.get("srcs")) == (DEADLINE_RUNNER,)
        and values(rule.attrs.get("args")) == NATIVE_REFILL_ARGS
        and rule.attrs.get("data", {}).get("type") == "LABEL_LIST"
        and tuple(sorted(values(rule.attrs["data"]))) == NATIVE_REFILL_DATA
    ):
        return False
    attributes = ("size", "timeout", "target_compatible_with", "tags", "srcs", "args", "data")
    names = (*attributes, "shard_count", "env", "env_inherit", *execution_flags)
    flags = ("--noproto:locations", "--noproto:flatten_selects", "--proto:default_values",
             f"--proto:output_rule_attrs={','.join(names)}")
    lines = list(bazel_patterns.query_lines(NATIVE_REFILL, "streamed_jsonproto", flags))
    exact = RuleGraph(lines)
    if len(lines) != 1 or set(exact.rules) != {NATIVE_REFILL}:
        raise ValueError("expected one native refill rule with its selectors intact")
    native = exact.rules[NATIVE_REFILL]
    return (
        native.kind == rule.kind
        and "shard_count" in native.attrs
        and shard_count(native) == shard_count(rule)
        and native_refill_literal_attributes(native, names)
        and native_refill_literal_attributes(rule, names)
        and native.attrs.get("data", {}).get("type") == "LABEL_LIST"
        and all(native_refill_false(native.attrs.get(name, {})) for name in execution_flags)
        and all(name not in rule.attrs or native_refill_false(rule.attrs[name]) for name in execution_flags)
        and all(values(native.attrs.get(name)) == values(rule.attrs.get(name)) for name in attributes)
    )


def native_refill_problem(rule):
    try:
        if native_refill_literals_match(rule):
            return None
    except (QueryFailed, AttributeError, KeyError, TypeError, ValueError) as error:
        return f"{NATIVE_REFILL}: could not verify the literal native refill attributes: {error}"
    return (
        f"{NATIVE_REFILL}: native refill budget requires the unsharded manual Linux Arm64 "
        "e2e-refill.sh invocation under deadline.sh 3600 with --original-fixtures --scenario all, "
        "the NATS 2.14.10 runfile environment, and no declared inherited environment names. "
        'Use exactly the approved data and the tags "manual" and "deadline:3600", with local and flaky disabled.'
    )


def check_native_refill(graph, problems):
    rule = graph.rules.get(NATIVE_REFILL)
    if rule is None:
        return
    if problem := native_refill_problem(rule):
        problems.append(problem)
    else:
        print(f"{NATIVE_REFILL}: {NATIVE_REFILL_BUDGET.deadline} s native refill budget approved by {NATIVE_REFILL_APPROVAL}")


def native_refill_row_problem(label, source):
    """Refuse ledger rows and transfers that name the native test's report path."""
    native_path = NATIVE_REFILL.removeprefix("//").replace(":", "/")

    def names_native(label):
        return label.startswith("//") and label[2:].replace(":", "/").lstrip("/") == native_path

    reserved = names_native(label)
    if source is not None and (reserved or names_native(source)):
        return "native refill budget cannot be transferred"
    if reserved:
        return "native refill budget has no exception row"
    return None


def ledger(counts, budgets, rows, earlier, moved_from, problems, warnings, inherited):
    prohibited = set()
    for label, row in rows.items():
        if problem := native_refill_row_problem(label, row.moved_from):
            source = f"from {row.moved_from}: " if row.moved_from else ""
            problems.append(f"{label}: {source}{problem}")
            prohibited.add(label)
    expected = set()
    for label, budget in budgets.items():
        if label == NATIVE_REFILL or label in prohibited or label not in counts:
            continue
        shards = counts[label]
        if not budget.exceptional() and shards <= 1:
            continue
        expected.add(label)
        shown = ", ".join(budget.fields())
        row = rows.get(label)
        if row is None:
            if budget.exceptional():
                deadline_fix = (
                    " Set the deadline to at most 60 s."
                    if budget.deadline is not None and budget.deadline > 60
                    else ""
                )
                findings = problems if earlier is None or earlier.worse(label, budget) else inherited
                findings.append(
                    f'{label}: unlisted test budget ({shown}): set size = "small" '
                    f'and use timeout "short" (60 s maximum).{deadline_fix} See CONTRIBUTING.md.'
                )
            if shards > 1:
                findings = problems if earlier is None or earlier.more_shards(label, shards) else inherited
                findings.append(f"{label}: unlisted shard_count {shards}; use at most one shard")
        else:
            if earlier is not None:
                old_count = earlier.shards.get(moved_from.get(label, label), 1)
                if shards > max(1, old_count):
                    problems.append(
                        f"{label}: shard_count rose from {old_count} to {shards}"
                    )
            if row.budget != budget:
                listed = ", ".join(row.budget.fields())
                findings = problems if (
                    earlier is None or not earlier.needs_row(label) or earlier.changed(label, budget, row)
                ) else inherited
                findings.append(
                    f"{label}: exception disagrees with target ({listed} in list, {shown} in graph)"
                )
    for label in sorted(rows.keys() - expected - prohibited):
        finding = f"{label}: stale exception; no runnable test with an exceptional budget"
        if label not in budgets and (earlier is None or earlier.rows.get(label) == rows[label]):
            warnings.append(finding)
        elif (
            earlier is None
            or earlier.needs_row(label)
            or earlier.changed(label, budgets.get(label), rows[label])
        ):
            problems.append(finding)
        else:
            inherited.append(finding)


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
    current = ""
    fixture = False
    heredoc = None
    for line in text.splitlines():
        if heredoc:
            delimiter, strip_tabs = heredoc
            if (line.lstrip("\t") if strip_tabs else line) == delimiter:
                heredoc = None
                continue
            if not fixture and (TIMEOUT_MENTION.search(line) or BAZEL_TEST.search(line)):
                raise ValueError("cannot read a --test_timeout inside an executable here-document")
            continue
        current += line
        comment = shell_comment_start(current)
        if comment == len(current) and (len(current) - len(current.rstrip("\\"))) % 2:
            current = current[:-1]
            continue
        line, current = current[:comment], ""
        if match := HERE_DOC.search(line):
            heredoc = match[3], bool(match[1])
            fixture = (
                bool(match[2])
                and re.fullmatch(r"\s*cat\s+>[^\s;&|]+\s*", line[:match.start()])
                and not line[match.end():].strip()
            )
        yield line
    if current or heredoc:
        raise ValueError("incomplete shell line or here-document")


def workflow_runs(text):
    """Read the workflow's inline and literal run steps, not YAML data or descriptions."""
    lines = iter(text.splitlines())
    line = next(lines, None)
    while line is not None:
        run = RUN_STEP.fullmatch(line)
        block = BLOCK_SCALAR.search(line)
        if block is None:
            if run:
                script = run[1]
                if script.startswith("'") and script.endswith("'"):
                    script = script[1:-1].replace("''", "'")
                elif script.startswith('"') and script.endswith('"'):
                    script = json.loads(script)
                yield script
            line = next(lines, None)
            continue
        indent = len(line) - len(line.lstrip(" ")) + (2 if line.lstrip().startswith("- ") else 0)
        body = []
        line = next(lines, None)
        while line is not None and (not line.strip() or len(line) - len(line.lstrip(" ")) > indent):
            body.append(line)
            line = next(lines, None)
        if run and block[1] == "|":
            yield textwrap.dedent("\n".join(body))
        elif run and any(TIMEOUT_MENTION.search(word) or BAZEL_TEST.search(word) for word in body):
            raise ValueError("read the Bazel test timeout from an inline or literal YAML run step")


def timeout_pin(value, *, scalar=True):
    values = tuple(map(seconds, value.split(",")))
    if scalar and len(values) == 1:
        return values * len(TIMEOUTS)
    if len(values) != len(TIMEOUTS):
        raise ValueError("expected four CI timeout category values")
    return values


def shell_commands(line):
    start = 0
    for match in SHELL_TOKENS.finditer(line):
        if match["separator"]:
            yield line[start:match.start()]
            start = match.end()
    yield line[start:]


def command_timeout_source(args):
    identity = []
    use_ci = False
    index = 0
    while index < len(args):
        word = args[index]
        if word == "--":
            identity.extend(args[index:])
            break
        if word == "--config=ci":
            use_ci = True
        elif args[index:index + 2] == ["--config", "ci"]:
            use_ci = True
            index += 1
        else:
            identity.append(word)
        index += 1
    return tuple(identity), use_ci


def command_timeout_pins(line):
    spelling = re.sub(r"[\"'\\]", "", line)
    if not (BAZEL_TEST.search(spelling) or TIMEOUT_MENTION.search(spelling)):
        return
    for segment in shell_commands(line):
        command = shlex.split(segment)
        if not command:
            continue
        if command[0] in {"echo", "printf"} and not any("$(" in word or "`" in word for word in command[1:]):
            continue
        if len(command) < 2 or Path(command[0]).name not in {"bazel", "bazelisk"} or command[1] != "test":
            command_line = " ".join(command)
            if TIMEOUT_MENTION.search(command_line) or BAZEL_TEST.search(command_line):
                raise ValueError("cannot read --test_timeout outside a direct Bazel test command")
            continue
        args = command[2:]
        indexes = [i for i, word in enumerate(args) if TIMEOUT_MENTION.search(word)]
        if not indexes:
            identity, use_ci = command_timeout_source(args)
            yield identity, (None, use_ci)
            continue
        if len(indexes) != 1 or ("--" in args and indexes[0] > args.index("--")):
            raise ValueError("each Bazel test command may pass only one literal --test_timeout")
        index = indexes[0]
        flag = args[index]
        if flag.startswith("--test_timeout="):
            value = flag.split("=", 1)[1]
            end = index + 1
        elif flag == "--test_timeout" and index + 1 < len(args):
            value = args[index + 1]
            end = index + 2
        else:
            raise ValueError(f"cannot read {flag!r} as a literal --test_timeout")
        identity, use_ci = command_timeout_source(args[:index] + args[end:])
        yield identity, (timeout_pin(value), use_ci)


def workflow_timeout_pins(path, *, required=True):
    """The literal pin and whether each Bazel test command loads the CI configuration."""
    try:
        commands = {}
        occurrences = {}
        for script in workflow_runs(path.read_text()):
            for line in shell_lines(script):
                for arguments, pin in command_timeout_pins(line):
                    index = occurrences.get(arguments, 0)
                    occurrences[arguments] = index + 1
                    commands[arguments, index] = pin
        if required and not commands:
            raise ValueError("no direct Bazel test command")
        return commands
    except ValueError as error:
        raise ValueError(f"{path}: {error}") from error


def command_timeout_caps(rc, pin, use_ci):
    if pin is not None:
        return dict(zip(TIMEOUTS, pin))
    return rc if use_ci and rc is not None else BAZEL_TIMEOUTS


def timeout_caps(rc, commands):
    limits = [command_timeout_caps(rc, *options).values() for options in commands.values() or ((None, True),)]
    return dict(zip(TIMEOUTS, map(min, zip(*limits))))


def compare_timeout_pins(rc, pins, old_rc, old_pins, problems):
    old_config = command_timeout_caps(old_rc, None, True)
    for category, value in command_timeout_caps(rc, None, True).items():
        if value > old_config[category]:
            problems.append(f"{RC}: CI {category} timeout rose from {old_config[category]} to {value}")
    fallback = timeout_caps(old_rc, old_pins)
    for command, (pin, use_ci) in pins.items():
        before = command_timeout_caps(old_rc, *old_pins[command]) if command in old_pins else fallback
        for category, value in command_timeout_caps(rc, pin, use_ci).items():
            if value <= before[category]:
                continue
            if pin is None:
                if use_ci and before[category] == old_config[category]:
                    continue  # The same increase was already reported for the CI rc.
                source = RC if use_ci and rc is not None else "Bazel defaults"
                message = f"effective CI {category} timeout rose from {before[category]} to {value} via {source}"
            else:
                message = f"--test_timeout={value} exceeds the base's {category} timeout ({before[category]} s)"
            problems.append(f"{CI_WORKFLOW}: {message}")


def earlier_state(earlier_graph, before, caps):
    unknown = []
    budgets = graph_budgets(earlier_graph, unknown)
    shards = shard_counts(earlier_graph, budgets, unknown)
    if unknown:
        raise ValueError("\n".join(unknown))
    suites = split_suites(earlier_graph)
    return Earlier(before, by_row(budgets, suites), by_row(shards, suites), caps)


@dataclass
class CheckResult:
    base: str | None
    base_graph: RuleGraph | None
    caps: dict[str, int] | None
    errors: list[str]
    warnings: list[str]


def check(graph, scratch, *, check_cases=None, base_rules: Path | None = None):
    """Compare budgets using a rule graph captured at the declared change base if supplied."""
    problems = []
    check_native_refill(graph, problems)
    budgets = graph_budgets(graph, problems)
    shards = shard_counts(graph, [label for label in budgets if label != NATIVE_REFILL], problems)
    suites = split_suites(graph)
    head = caps = None
    summary = None
    try:
        rc = limits(RC, required=False)
        pins = workflow_timeout_pins(CI_WORKFLOW)
        caps = timeout_caps(rc, pins)
    except (OSError, ValueError) as error:
        problems.append(str(error))
    try:
        head = read_exceptions(EXCEPTIONS.read_bytes(), EXCEPTIONS)
    except (OSError, ValueError) as error:
        problems.append(str(error))
    for name in suites if head is not None else ():
        if head.pop(f"{name}_shard_1", None) is not None:
            problems.append(f"{name}_shard_1: the exception of a split test's first part has the label {name}; "
                            "the change that makes its suite keeps the other parts as they are")
    base = files = earlier = previous_graph = None
    relative = []
    moved_from = {}
    try:
        base = change_base()
        if not base:
            if base_rules is not None:
                raise ValueError("a saved base rule graph requires LEGION_BASE_SHA")
            print(
                "test size ratchet: comparison UNKNOWN (no change base). Checked head declarations and exceptions only."
            )
        else:
            extra = ("bazel/casecap/graph.py",) if check_cases else ()
            files = files_at(base, scratch, extra)
        if base and head is not None and caps is not None:
            old_rc = limits(files / RC, required=False)
            old_pins = workflow_timeout_pins(files / CI_WORKFLOW, required=False)
            compare_timeout_pins(rc, pins, old_rc, old_pins, relative)
            before, source = base_exceptions(base, files)
            if base_rules is None:
                previous_graph = base_graph(base, scratch)
            else:
                try:
                    with base_rules.open() as answer:
                        previous_graph = RuleGraph(line for line in answer if line.strip())
                except (AttributeError, KeyError, OSError, TypeError, ValueError) as error:
                    raise ValueError(f"{base_rules}: {error}") from error
            try:
                earlier = earlier_state(previous_graph, before, caps)
            except ValueError as error:
                if base_rules is not None:
                    raise ValueError(f"{base_rules}: {error}") from error
                raise
            suites = split_suites(graph, previous_graph)
            moved_from = compare(head, by_row(budgets, suites), by_row(shards, suites), before, caps, relative, earlier)
            summary = (
                f"compared {len(head)} exception{'s' if len(head) != 1 else ''} with {source}, "
                f"and each test's budget with the rule graph at {base}"
            )
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        relative.extend(
            line
            if line.startswith("comparison UNKNOWN")
            else f"comparison UNKNOWN: {line}"
            for line in str(error).splitlines()
        )
    inherited = []
    warnings = []
    if head is not None:
        ledger(
            by_row(shards, suites), by_row(budgets, suites), head, earlier, moved_from, problems, warnings, inherited
        )
    problems.extend(relative)
    if summary is not None:
        print(f"test size ratchet: {summary}")
    case_problems, case_warnings = [], []
    if check_cases and caps is not None:
        ceilings = {
            label: min(caps[budget.timeout], budget.deadline or caps[budget.timeout])
            for label, budget in budgets.items()
        }
        check_cases(
            graph,
            Path("."),
            ceilings,
            base if files is not None else None,
            files,
            case_problems,
            case_warnings,
            base_tests=earlier.budgets.keys() if earlier is not None else None,
            earlier=previous_graph if earlier is not None else None,
        )
    return CheckResult(
        base if files is not None else None,
        previous_graph,
        caps,
        [f"test size ratchet: {problem}" for problem in problems]
        + [f"test case ratchet: {problem}" for problem in case_problems],
        [f"test size ratchet: the change base has this already: {finding}" for finding in inherited]
        + [f"test size ratchet: {warning}" for warning in warnings]
        + [f"test case ratchet: {warning}" for warning in case_warnings],
    )
