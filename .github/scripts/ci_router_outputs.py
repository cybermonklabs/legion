#!/usr/bin/env python3
"""What each output of `.github/workflows/ci.yaml#changes` job evaluates to for one event, one
ref, one set of pull request labels, one set of workflow_dispatch inputs and one answer of the
tool (bazel/bazel-select.sh's outputs), read as GitHub Actions evaluates an expression. Its
harness, ci-router-outputs.test.sh, holds the outputs' label terms to what they promise: a
`lane:<output>` label turns on that one output, and every other label, `full-ci` among them,
turns on nothing
(.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request); it holds a
dispatched run's selection and the workflow's cancel key to what they promise: a dispatch of
main selects every job, a dispatch of a branch selects what a merge group with the same answer
selects and its answer is measured against its merge base with main as a merge group's is
against its base, and a newer dispatch of a branch cancels that branch's older one
(.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job),
while a dispatch naming as-pull-request-labels selects as a pull request with those labels and
never runs a slow suite the same dispatch without them would not
(.github/ci-notes/ci.md#a-dispatch-that-selects-as-a-pull-request);
it holds a scheduled run to selecting every job, in a group keyed on its own run id
(.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip); it
reads, with --steps, whether each step a called workflow gates on what the changes job hands it
runs (the step gates go_notices and dispatch_two_builds_go), and, with --jobs, whether each job of
a called workflow runs and the legs its matrix lists (the fail-open jobs' sub-jobs when `changes`
did not succeed); and it reads, with --ci-jobs, whether each job of the workflow runs, and, with
--verdict-event, the EVENT ci-ok's verdict step hands ci-ok.sh: the harness holds the worker-image
job to running on a merge group's first attempt alone, where the tool reached the image's target,
and ci-ok's verdict on each run to that job's result. The browser and pgvector-textsearch image
jobs instead run whole without a graph gate, and ci-ok requires their success even when the
tool reaches no target.

It reads the expressions themselves rather than a copy of them, so a change to an output's text
is what the harness tests. It runs the `changes` job's steps in order the way the runner would:
a step's `if:`, `env:` and `with:` are evaluated when it starts, over the outputs of the steps
before it alone, a step whose `if:` is false is skipped and its outputs read as null, a `run:`
step that carries an `id` runs in bash, from the root of this repository, with its `env:` and
GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_SHA, GITHUB_OUTPUT, RUNNER_TEMP (a directory of its own) and
GITHUB_EVENT_PATH set, and its outputs are what it wrote there. GITHUB_EVENT_PATH names the
payload GitHub would write for the run (payload()), so the `event` step, which runs
bazel/bazel-select.sh event-fields, says whether the run selects as a pull request and with which
labels by the script's own reading of that payload. The steps that read
the repository, Bazel or the network it models instead of running (MODELLED_STEPS): the `select`
step's outputs are the answer given; the `base` step's `sha` is the --base given, since that step
fetches main's history to find it; and the `plan` step and the Bazel steps after it write nothing
(--step-outputs gives what one wrote, the plan's `query` among them). Each step's
`outcome` is `success` where it ran and `skipped` where it did not. One reader, runs(), decides
whether each job and step runs, here and under --steps, --jobs and --ci-jobs. It evaluates the
subset of GitHub's expression language those use:
string, boolean, number and null literals; the contexts `github.event_name`, `github.ref`,
`github.sha`, `github.run_id`, `github.run_attempt`, `github.event.pull_request.number`,
`github.event.pull_request.draft` (false), `github.event.pull_request.base.sha`,
`github.event.merge_group.base_sha`, `runner.temp` (the runner's temporary directory,
/home/runner/work/_temp), `inputs.<name>` (a workflow_dispatch input this workflow declares, and
under --steps and --jobs an input of the called workflow), `vars.<name>` (a repository variable,
read as unset), `steps.<id>.outputs.<name>`, `steps.<id>.outputs`
and `steps.<id>.outcome`, and under --steps, --jobs, --ci-jobs and --verdict-event
`needs.changes.result`, `needs.changes.outputs.<name>` and `needs.changes`, and under the first
three any other job's result and outputs, read as a job that succeeded and wrote
none; `github.repository` and `github.event.pull_request.head.repo.full_name` only where a caller's
context supplies them, as ci_workflow_rules.py's check_pr_disk_cache_saves does, and the router's
own context does not, so it refuses a read of either; `!`, `==`, `!=`, `&&`, `||` and parentheses; the functions `contains`,
`toJSON`, `fromJSON` and `format`; and the status functions `always()`, `success()`, `failure()`
and `cancelled()` with no argument, read as on a run where every step and job before succeeded.
`&&` and `||` yield an operand, as GitHub's do (a non-empty string such as
'false' is truthy), `==` and `!=` compare strings without regard to case and coerce mismatched
primitive types to numbers; arrays and objects compare by identity. `contains` of an array
asks whether an element equals the item, and `contains` of a string whether it holds the item,
without regard to case. `format` is GitHub's: in its first argument `{0}` is the argument after it
written as text, `{1}` the one after that and so on, `{{` and `}}` are a brace each, and any other
brace, or a number past the arguments given, is refused. An output a step of the changes job did
not write is empty, as GitHub reads one, and so is an output a needed job did not write. Anything else, an unknown function or a context it does
not model, is refused by name with exit 2, never read as false.

Usage: ci_router_outputs.py <workflow> --event <name> [--ref <ref>] [--sha <sha>]
  [--run-id <id>] [--run-attempt <n>] [--base <sha>] [--pull-base <sha>] [--group-base <sha>]
  [--input <name>=<value>]... [--label <name>]...
  [--verdict <output>=<value>]... [--verdicts <true|false>] [--step-outputs <id>=<file>]...
  [--concurrency | --step-env <step name> | --steps <job> [--changes-result <result>]
   | --jobs <job> [--changes-result <result>] | --ci-jobs [--changes-result <result>]]
       ci_router_outputs.py <workflow> --held-back
       ci_router_outputs.py <workflow> --event <name> [--changes-outputs <JSON>] --verdict-event
Prints `<output>=<value>` for each output of the `changes` job, in the file's order. The answer
is the `select` step's outputs: one for each output of the changes job that reads
steps.select.outputs.<name>. --verdicts sets the tool's answer for every job and step gate
(default true); --verdict overrides one, bazel_units and selector_failed among them (by default
`{}` and `false`). --ref defaults to a pull request's merge ref (on pull_request and
pull_request_review, whose payload carries the pull request as well), the queue's branch, or
refs/heads/main for any other event; --sha to forty 1s; --run-id, the run's `github.run_id`, to
eleven 1s; --run-attempt, its `github.run_attempt`, to 1. --base is the commit the run is measured
against, forty 3s by default: the commit the
`base` step finds - the first parent of a pull request's merge commit, the merge base with main
on a merge group and on a dispatch. --pull-base is the pull request event's own base.sha,
--base by default, which is older than the first parent whenever main has moved since the
branch's base (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). --group-base is
the merge group event's own base_sha, --base by default: the head of the group ahead of it, for
any group behind the queue's front. --step-outputs gives the outputs of the changes
job's step <id> as that step wrote them, a GITHUB_OUTPUT file of `<name>=<value>` lines, in place
of running or modelling it. --step-env prints, as one JSON object, the whole `env:` of the changes
job's step of that name, evaluated when it starts, and refuses a step that is skipped;
--concurrency prints the workflow's concurrency `group` and `cancel-in-progress`. --steps <job>
prints instead, for the workflow that job of <workflow> calls, `<step>=<true|false>` for each step
whose `if:` reads an input the job fills from the changes job, with that job's `with:` evaluated
over those outputs and needs.changes.result (default success); a step of the called job reads any
step of that job before it as one that succeeded and wrote no output, as the status functions read
(the run --steps and --jobs read is one where every step and job before succeeded). --jobs <job>
prints instead, for that called workflow, `<job>=<true|false>` for each of its jobs, its `with:` and
needs.changes.result read as under --steps, and for each job that runs, `<job>.matrix.<key>=<JSON>`
for each key of its matrix whose value is an expression, as that expression evaluates. --ci-jobs
prints instead `<job>=<true|false>` for each job of <workflow> itself, its `if:` evaluated over the
changes job's outputs and needs.changes.result as under --steps, on the run's attempt and a pull
request that is no draft.
--held-back prints, one per line, the outputs a pull request holds back without a label, the slow
suites'. It finds each by the
label read in its expression's text rather than by evaluating it, so a broken term cannot drop one
from that list.
--verdict-event prints what the EVENT that the verdict step (id `verdict`) of <workflow>'s ci-ok
job hands ci-ok.sh evaluates to, the expression read off the file as it writes it, on a run of
--event whose changes job succeeded and wrote the outputs --changes-outputs gives (a JSON object,
`{}` by default): it reads `github.event_name` and needs.changes alone.
Run from anywhere; ci.yaml's test job runs its harness."""
import argparse
import json
import math
import os
import re
import subprocess
import sys
import tempfile
from collections.abc import Callable, Iterator
from itertools import product
from pathlib import Path

import yaml

# No __pycache__ beside the module this one imports: Python opens a valid .pyc in its source's
# place, so one left there would be a file in the tree no change made.
sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from ci_ok_classes import classes, select_reads  # noqa: E402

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


def first_unknown(*values):
    """The first of values that is a value only the run knows, else None."""
    return next((value for value in values if isinstance(value, Unknown)), None)


# The contexts an expression may read, whole: the event's name, the run's ref, commit, id, attempt
# and repository, the pull request's number, draft, base commit and head repository full_name, the
# merge group's base commit, the runner's temporary directory, an input, a repository variable, and
# a step's outputs, one of them or its outcome; and under --steps, --jobs, --ci-jobs and
# --verdict-event the changes job's result and outputs, and under the first three any other needed
# job's result and outputs (read as a job that succeeded and wrote none), which only those modes'
# context holds. Matrix readers may supply matrix and its properties, and cache-save checks may
# supply `github.repository` and `github.event.pull_request.head.repo.full_name`. A read of anything
# else, `github.event.pull_request` or `github.event` as a whole among them, is refused, save in a
# job's strategy (STRATEGY_CONTEXTS). The pull request's labels are refused too: an output reads
# them only from the event step (LABELS_READ), which reads them, or a dispatch's
# as-pull-request-labels, off the payload, so no expression decides a second way which labels a
# run selects with.
MODELLED = re.compile(r"github\.event_name|github\.ref|github\.sha|github\.run_id|github\.run_attempt"
                      r"|github\.repository|github\.event\.pull_request\.number|github\.event\.pull_request\.draft"
                      r"|github\.event\.pull_request\.base\.sha|github\.event\.pull_request\.head\.repo\.full_name"
                      r"|github\.event\.merge_group\.base_sha"
                      r"|runner\.temp|inputs\.[A-Za-z0-9_-]+|vars\.[A-Za-z0-9_-]+|matrix(?:\.[A-Za-z0-9_-]+)*"
                      r"|steps\.[A-Za-z0-9_-]+\.outputs(?:\.[A-Za-z0-9_-]+)?|steps\.[A-Za-z0-9_-]+\.outcome"
                      r"|needs\.[A-Za-z0-9_-]+(?:\.result|\.outputs(?:\.[A-Za-z0-9_-]+)?)?", re.I)
# The contexts GitHub gives a job's strategy, its matrix among it
# (https://docs.github.com/en/actions/reference/workflows-and-actions/contexts#context-availability).
# An Evaluator reading a strategy refuses a read of any other context, and reads one of these that
# MODELLED does not hold, or a repository variable, as a value only the run knows.
STRATEGY_CONTEXTS = ("github", "needs", "vars", "inputs")
# The one read of the labels a run selects with: the event step's output, which
# bazel/bazel-select.sh event-fields writes. held_back finds the slow suites' outputs by it.
LABELS_READ = "steps.event.outputs.labels"
# An `inputs.<name>` read, and a value naming the changes job: what makes a step's `if:` one --steps
# reads. GitHub reads
# context and property names in any case, so these do too: an `INPUTS.x` is the same read.
INPUT_REF = re.compile(r"\binputs\.([A-Za-z0-9_-]+)", re.I)
NAMES_CHANGES = re.compile(r"\bneeds\.changes\b", re.I)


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
    a row; a row an exclusion may remove is only possible. Include filters compare original-axis
    leaves with expression equality; extras from later includes replace earlier extras, never
    the original values. An include is also a row of its own unless it matches a row no
    exclusion may remove, since where every row it matches is gone, GitHub adds it alone.
    Keys match without regard to case; replacing an extra keeps its first spelling.
    """
    if not axes and includes is None and excludes is None:
        return [{}]
    axis_names = {str(key).lower() for key in axes}
    vectors = ([values] if isinstance(values, Unknown) else values for values in axes.values())
    originals = [dict(zip(axes, values)) for values in product(*vectors)] if axes else []
    # Each kept row as (its original values, the row with its extras, whether every run has it).
    rows = []
    for original in originals:
        exclusions = [None] if isinstance(excludes, Unknown) else [
            matrix_match(original, excluded) for excluded in excludes or []
            if all(str(key).lower() in axis_names for key in excluded)]
        if True not in exclusions:
            rows.append((original, dict(original), None not in exclusions))
    if isinstance(includes, Unknown):
        # It may enrich any product row or add a new row. Its unknown shape must not delete
        # finite axes, nor prove that an include-only matrix has no users.
        return [row for _, row, _ in rows] + [includes]
    added = []
    for index, included in enumerate(includes or []):
        matched = False
        filters = {key: value for key, value in included.items() if str(key).lower() in axis_names}
        extras = {key: value for key, value in included.items() if str(key).lower() not in axis_names}
        for original, row, certain in rows:
            match = matrix_match(original, filters)
            if match is True:
                matched = matched or certain
            elif match is False:
                continue
            row_names = {str(key).lower(): key for key in row}
            for key, value in extras.items():
                row[row_names.setdefault(str(key).lower(), key)] = (
                    value if match is True
                    else Unknown(f"matrix.include entry {index + 1} depends on runtime matrix values"))
        if not matched:
            added.append(dict(included))
    return [row for _, row, _ in rows] + added


def resolved_matrix(matrix, evaluator):
    """Resolve each matrix part independently, keeping runtime-only parts unknown.

    Each part is read over the evaluator's context as GitHub reads a job's strategy
    (STRATEGY_CONTEXTS): a read of a context GitHub gives no strategy is refused. A refused
    runtime lookup, a read of a strategy context this reader does not model or of a repository
    variable among them, is unknown in a part that is one whole expression, which keeps its
    native value; an evaluated value of the wrong type, invalid JSON or unsupported syntax is
    malformed and remains a refusal, in a part that reads a runtime value too. A part that writes
    text around or between expressions is a string, so it is refused as no array or object
    whatever the run writes into it. Callers choose which resulting properties their runner or
    cache contract needs; this reader selects no event or targets.
    """
    strategy = Evaluator(evaluator.context, strategy=True)
    unresolved = {}

    def value(raw, where):
        try:
            return interpolate(raw, strategy)
        except Unresolved as failure:
            if whole_expression(raw) is None:
                # A string whatever values the run writes into it: kept as its text, the checks
                # below refuse it, as no part of a matrix is a string.
                return raw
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


# Each function an expression may call, by its name in lower case, as the fewest and the most
# arguments it takes (None: no most). Evaluator.call checks a call's name and arguments here before
# it evaluates the call, so a call read for its form alone is checked as one it evaluates.
FUNCTIONS = {"always": (0, 0), "success": (0, 0), "failure": (0, 0), "cancelled": (0, 0),
             "contains": (2, 2), "tojson": (1, 1), "fromjson": (1, 1), "format": (1, None)}


class Evaluator:
    def __init__(self, context, strategy=False):
        self.context = context
        # Whether the expression is part of a job's strategy, read as STRATEGY_CONTEXTS says.
        self.strategy = strategy
        # Whether evaluate is reading a strategy expression again for its form alone. Only then
        # does a value only the run knows get past primary, and each operation on one is one too.
        self.shape = False

    def evaluate(self, text):
        self.items, self.shape = tokens(text), False
        try:
            return self.whole(text)
        except Unresolved:
            if not self.strategy:
                raise
            # A strategy expression that reads a value only the run knows is read again whole, each
            # such value passing as itself, so a malformation that does not depend on one (its
            # grammar, a function's name or arguments, literal JSON) is refused, not unknown. Where
            # that reading holds no such value, as `||` and `&&` give when their known left side
            # decides them, every run reads that value, so it is the expression's.
            self.shape = True
            value = self.whole(text)
            if unknown_in(value) is None:
                return value
            raise

    def whole(self, text):
        self.at = 0
        value = self.either()
        if self.at != len(self.items):
            raise Refused(f"unread {self.items[self.at][1]!r} in {text!r}")
        return value

    def settled(self, value):
        """value, refused (Unresolved) where it holds a value only the run knows; read for its form
        alone, such a value passes as itself."""
        return value if self.shape else known(value)

    def peek(self):
        return self.items[self.at][1] if self.at < len(self.items) else None

    def take(self, op=None):
        if self.at == len(self.items):
            raise Refused(f"expected {op!r}, read the end of the expression" if op is not None
                          else "expected a value or a property, read the end of the expression")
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
            left = first_unknown(left) or (right if truthy(left) else left)
        return left

    def compare(self):
        left = self.unary()
        while self.peek() in ("==", "!="):
            op = self.take()[1]
            right = self.unary()
            left = first_unknown(left, right) or (equal(left, right) if op == "==" else not equal(left, right))
        return left

    def unary(self):
        if self.peek() == "!":
            self.take()
            operand = self.unary()
            return first_unknown(operand) or not truthy(operand)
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
            else:
                result = self.read(value)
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
                        result = self.settled(result)
                        break
                    if isinstance(result, dict):
                        key = next((k for k in result if str(k).lower() == part.lower()), None)
                        result = result[key] if key is not None else None
                    else:
                        result = None
            else:
                self.take("[")
                idx = self.either()
                self.take("]")
                unknown = first_unknown(result, idx)
                if unknown is not None:
                    result = self.settled(unknown)
                    continue
                if isinstance(result, dict):
                    key = next((k for k in result if str(k).lower() == str(idx).lower()), None)
                    result = result[key] if key is not None else None
                # A NaN or infinite index names no element, so it reads as null as a missing one does.
                elif isinstance(result, list) and isinstance(idx, (int, float)) and math.isfinite(idx):
                    i = int(idx)
                    result = result[i] if 0 <= i < len(result) else None
                else:
                    result = None
        return self.settled(result)

    def read(self, path):
        """A context, read by name. In a job's strategy a context STRATEGY_CONTEXTS does not name is
        refused, and a read of one it names that MODELLED does not hold is a value only the run
        knows; read for its form alone, such a value passes as itself."""
        if self.strategy and path.split(".")[0].lower() not in STRATEGY_CONTEXTS:
            raise Refused(f"context {path} is not available in a job's strategy")
        try:
            if not MODELLED.fullmatch(path):
                refusal = Unresolved if self.strategy else Refused
                raise refusal(f"context {path} is outside the modelled contexts")
            return self.lookup(path)
        except Unresolved as failure:
            if not self.shape:
                raise
            return Unknown(str(failure))

    def call(self, function):
        self.take("(")
        args = []
        if self.peek() != ")":
            args.append(self.either())
            while self.peek() == ",":
                self.take()
                args.append(self.either())
        self.take(")")
        name = function.lower()
        fewest, most = FUNCTIONS.get(name, (None, None))
        if fewest is None or len(args) < fewest or most is not None and len(args) > most:
            raise Refused(f"function {function} with {len(args)} arguments is not modelled" if args
                          else f"function {function} with no argument is not modelled")
        unknown = first_unknown(*args)
        if unknown is not None:
            # Read for its form alone, a call on a value only the run knows is one too; a format's
            # template is still read against the values given it.
            if name == "format" and not isinstance(args[0], Unknown):
                formatted(args[0], args[1:])
            return unknown
        if not args:
            # The status functions, of a run where every step and job before succeeded, which is the
            # run --steps and --jobs read a called workflow for.
            return {"always": True, "success": True, "failure": False, "cancelled": False}[name]
        if name == "contains":
            search, item = args
            if isinstance(search, list):
                return any(equal(element, item) for element in search)
            return str(item).lower() in str(search).lower()
        if name == "tojson":
            return json.dumps(args[0], indent=2)
        if name == "fromjson":
            try:
                return json.loads(text_of(args[0]))
            except ValueError as error:
                raise Refused(f"fromJSON({args[0]!r}) is not JSON: {error}") from error
        return formatted(args[0], args[1:])

    def lookup(self, path):
        parts = path.split(".")
        # A repository variable reads as unset, as on a repository that sets none: GitHub reads an
        # unset one as empty. In a job's strategy one is a value only the run knows instead: read as
        # empty there, a matrix built from one would be refused or misread.
        if parts[0].lower() == "vars":
            if self.strategy:
                raise Unresolved(f"repository variable {path} is known only to the run")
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


def whole_expression(text):
    """The expression of a text that is one `${{ }}` alone, blanks around it aside, else None."""
    stripped = text.strip()
    if stripped.startswith("${{"):
        whole = next(embedded_expressions(stripped), None)
        if whole is not None and whole[3] == len(stripped):
            return stripped[whole[1]:whole[2]]
    return None


def interpolate(text, evaluator):
    """Keep literal and whole-expression values typed, and write embedded values as text. Every
    embedded expression is read, so a malformed one is refused even after one that reads a value
    only the run knows; the first such read is raised (Unresolved) once every one is read."""
    if not isinstance(text, str):
        return text
    expression = whole_expression(text)
    if expression is not None:
        return evaluator.evaluate(expression)
    unresolved = []

    def written(span):
        try:
            return text_of(evaluator.evaluate(text[span[1]:span[2]]))
        except Unresolved as failure:
            unresolved.append(failure)
            return text[span[0]:span[3]]

    out = substitute_embedded(text, written)
    if unresolved:
        raise unresolved[0]
    return out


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


# The root of this repository, where a `run:` step of the changes job runs, as the runner runs it
# from the checkout's root: the event step runs this repository's bazel/bazel-select.sh.
ROOT = Path(__file__).resolve().parent.parent.parent


def payload(context):
    """The event payload GitHub writes to GITHUB_EVENT_PATH for the run, in the fields a step of the
    changes job reads (bazel/bazel-select.sh event-fields): the pull request's number, draft, base
    and labels on pull_request and pull_request_review, the group's base and head on merge_group,
    and on workflow_dispatch the ref and every input this workflow declares, each as text, as
    GitHub writes them there."""
    github = context["github"]
    event = github["event_name"]
    pull_request = github["event"]["pull_request"]
    body = {}
    if event in ("pull_request", "pull_request_review"):
        body["pull_request"] = {"number": pull_request["number"], "draft": False,
                                "base": {"sha": pull_request["base"]["sha"]}, "labels": pull_request["labels"]}
    if event == "merge_group":
        body["merge_group"] = {"base_sha": github["event"]["merge_group"]["base_sha"], "head_sha": github["sha"]}
    if event == "workflow_dispatch":
        body["ref"] = github["ref"]
        body["inputs"] = {name: text_of(value) for name, value in context["inputs"].items()}
    return body


def run_step(step, env, context):
    """A `run:` step's outputs: the script run by bash -e from the repository's root, as the
    runner's default shell runs it, with `env`, its `env:` as evaluated when it started, the
    run's payload at GITHUB_EVENT_PATH and a RUNNER_TEMP of its own, and the `name=value` lines it
    wrote to GITHUB_OUTPUT."""
    github = context["github"]
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GITHUB_EVENT_NAME": github["event_name"],
           "GITHUB_REF": github["ref"], "GITHUB_SHA": github["sha"], **env}
    with tempfile.TemporaryDirectory() as scratch:
        env["GITHUB_OUTPUT"] = os.path.join(scratch, "output")
        open(env["GITHUB_OUTPUT"], "w").close()
        env["GITHUB_EVENT_PATH"] = os.path.join(scratch, "event.json")
        Path(env["GITHUB_EVENT_PATH"]).write_text(json.dumps(payload(context)))
        env["RUNNER_TEMP"] = os.path.join(scratch, "temp")
        os.mkdir(env["RUNNER_TEMP"])
        done = subprocess.run(["bash", "-e", "-c", str(step["run"])], env=env, cwd=ROOT, capture_output=True, text=True)
        if done.returncode != 0:
            raise Refused(f"step {step['id']} exited {done.returncode}: {done.stderr.strip()}")
        outputs = {}
        for line in open(env["GITHUB_OUTPUT"]).read().splitlines():
            name, equals, value = line.partition("=")
            if not equals:
                raise Refused(f"step {step['id']} wrote {line!r} to GITHUB_OUTPUT, which is no name=value line")
            outputs[name] = value
    return outputs


def evaluated_env(step, evaluator):
    return {str(name): text_of(interpolate(value, evaluator)) for name, value in (step.get("env") or {}).items()}


# The steps of the changes job this reader models rather than runs: each reads the repository,
# Bazel or the network. `select` writes the tool's answer (the --verdict values), `base` the --base
# given, and `plan` and the Bazel steps nothing that an output reads.
MODELLED_STEPS = ("select", "base", "plan", "setup", "affected")


def run_steps(job, context, answer, base, given):
    """Each step of the job in order, as the runner takes them, its outputs into
    context["steps"] under its `id`: a step given with --step-outputs has those outputs, the steps
    MODELLED_STEPS names are modelled as the docstring above says, and any other `run:` step runs.
    GitHub evaluates a step's `if:` and `env:` (and `with:`) when that step starts, over the outputs
    of the steps before it alone: a step that has not run yet reads as one that wrote nothing. So
    each step is read in the context as it stood when it started, and that context is returned for
    each step, in order, as (step, the context it started in, whether it ran), so a reader of a
    step's `env:` or `with:` reads them there and not after every step has run."""
    started = []
    for index, step in enumerate(job.get("steps") or []):
        at_start = dict(context, steps=dict(context["steps"]))
        evaluator = Evaluator(at_start)
        step_id = step.get("id")
        ran = runs(step, evaluator, f"step {step_id or index + 1} of the changes job")
        started.append((step, at_start, ran))
        if step_id is None:
            continue
        step_id = str(step_id)
        if not ran:
            outputs = Skipped()
        elif step_id in given:
            outputs = dict(given[step_id])
        elif step_id == "select":
            outputs = dict(answer)
        elif step_id == "base":
            outputs = {"sha": base}
        elif step_id in MODELLED_STEPS:
            outputs = {}
        elif "run" in step:
            outputs = run_step(step, evaluated_env(step, evaluator), context)
        else:
            raise Refused(f"step {step_id} uses {step.get('uses')}, whose outputs this reader does not model")
        context["steps"][step_id] = {"outputs": outputs, "outcome": "success" if ran else "skipped"}
    return started


def started_step(started, chosen, what):
    found = [entry for entry in started if chosen(entry[0])]
    if len(found) != 1:
        raise Refused(f"the changes job holds {len(found)} {what}, not one")
    return found[0]


def step_env(started, chosen, what):
    """The whole `env:` of the one step `chosen` picks, every value evaluated as the runner evaluates
    it when the step starts; a skipped step is refused, since it is handed no env."""
    step, at_start, ran = started_step(started, chosen, what)
    if not ran:
        raise Refused(f"the {what} is skipped, so it is handed no env")
    return evaluated_env(step, Evaluator(at_start))


def dispatch_inputs(document, event, given):
    triggers = document.get("on", document.get(True)) or {}
    declared = ((triggers.get("workflow_dispatch") if isinstance(triggers, dict) else None) or {}).get("inputs") or {}
    inputs = {}
    for name, spec in declared.items():
        spec = spec or {}
        boolean = spec.get("type") == "boolean"
        default = spec.get("default", False if boolean else "")
        inputs[name] = default if event == "workflow_dispatch" else None
    for pair in given:
        name, _, value = pair.partition("=")
        if name not in declared:
            raise Refused(f"--input {pair} names no workflow_dispatch input this workflow declares")
        if event == "workflow_dispatch":
            inputs[name] = value == "true" if (declared[name] or {}).get("type") == "boolean" else value
    return inputs


def called_of(workflow, document, job_id, outputs, context, result):
    """The workflow that job of <workflow> calls, its path, an evaluator over the inputs the job's
    `with:` hands it (evaluated over the changes job's outputs and result) and the defaults its
    `workflow_call` declares for the rest, and the inputs it fills from the changes job. Refused for
    a job that calls no workflow of this repository."""
    caller = (document.get("jobs") or {}).get(job_id)
    if not isinstance(caller, dict) or not str(caller.get("uses", "")).startswith("./"):
        raise Refused(f"job {job_id} of {workflow} calls no workflow of this repository")
    called_path = Path(workflow).resolve().parent.parent.parent / str(caller["uses"])[2:]
    called = yaml.safe_load(called_path.read_text())
    context = dict(context, needs=Succeeded(changes={"result": result, "outputs": outputs}))
    evaluator = Evaluator(context)
    triggers = called.get("on", called.get(True)) or {}
    declared = ((triggers.get("workflow_call") if isinstance(triggers, dict) else None) or {}).get("inputs") or {}
    passed = {str(name): (spec or {}).get("default", False if (spec or {}).get("type") == "boolean" else "")
              for name, spec in declared.items()}
    from_changes = set()
    for name, value in (caller.get("with") or {}).items():
        passed[str(name)] = interpolate(value, evaluator)
        if NAMES_CHANGES.search(str(value)):
            from_changes.add(str(name))
    # The called job's own steps, not the changes job's: each read as one that succeeded.
    return called_path, called, Evaluator(dict(context, inputs=passed, steps=Succeeded())), from_changes


def steps_of(workflow, document, job_id, outputs, context, result):
    called_path, called, evaluator, from_changes = called_of(workflow, document, job_id, outputs, context, result)
    out = []
    for called_id, job in (called.get("jobs") or {}).items():
        job = job or {}
        # A file two jobs of ci.yaml call holds one job per caller, each `if: inputs.job == '<id>'`
        # (.github/ci-notes/ci.md#two-jobs-that-call-one-file): a job this caller does not run
        # runs none of its steps.
        if not runs(job, evaluator, f"job {called_id} of {called_path.name}"):
            continue
        for index, step in enumerate(job.get("steps") or []):
            step = step or {}
            condition = str(step.get("if", ""))
            if not {name.lower() for name in INPUT_REF.findall(condition)} & {name.lower() for name in from_changes}:
                continue
            name = str(step.get("name") or step.get("id") or step.get("run") or step.get("uses") or "").strip()
            out.append((name, runs(step, evaluator, f"step {index + 1} of job {called_id} of {called_path.name}")))
    return out


def jobs_of(workflow, document, job_id, outputs, context, result):
    """Each job of the workflow that job of <workflow> calls, as (job, 'true' or 'false'), and for
    each that runs, each key of its matrix whose value is an expression, as
    ('<job>.matrix.<key>', the JSON of what it evaluates to)."""
    called_path, called, evaluator, _ = called_of(workflow, document, job_id, outputs, context, result)
    out = []
    for called_id, job in (called.get("jobs") or {}).items():
        job = job or {}
        running = runs(job, evaluator, f"job {called_id} of {called_path.name}")
        out.append((str(called_id), "true" if running else "false"))
        matrix = (job.get("strategy") or {}).get("matrix") or {}
        if not running or not isinstance(matrix, dict):
            continue
        for key, value in matrix.items():
            if isinstance(value, str) and next(embedded_expressions(value), None) is not None:
                out.append((f"{called_id}.matrix.{key}", json.dumps(interpolate(value, evaluator), separators=(",", ":"))))
    return out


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
    too, to give way to the full browser lane, but holds nothing back. --held-back prints them, and
    lane-verdicts.py reads them."""
    outputs = document["jobs"]["changes"]["outputs"]
    pr_only = {read["selected_by"][job] for job in read["pull_request_only"]}
    return [name for name, expression in outputs.items()
            if name not in pr_only and LABELS_READ in str(expression)]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("workflow")
    parser.add_argument("--event")
    parser.add_argument("--ref")
    parser.add_argument("--sha", default="1" * 40)
    parser.add_argument("--run-id", default="1" * 11)
    parser.add_argument("--run-attempt", default="1")
    parser.add_argument("--base", default="3" * 40)
    parser.add_argument("--pull-base")
    parser.add_argument("--group-base")
    parser.add_argument("--input", action="append", default=[])
    parser.add_argument("--held-back", action="store_true")
    parser.add_argument("--concurrency", action="store_true")
    parser.add_argument("--label", action="append", default=[])
    parser.add_argument("--verdict", action="append", default=[])
    parser.add_argument("--verdicts", default="true", choices=["true", "false"])
    parser.add_argument("--steps")
    parser.add_argument("--jobs")
    parser.add_argument("--ci-jobs", action="store_true")
    parser.add_argument("--changes-result", default="success")
    parser.add_argument("--step-outputs", action="append", default=[])
    parser.add_argument("--step-env")
    parser.add_argument("--verdict-event", action="store_true")
    parser.add_argument("--changes-outputs", default="{}")
    args = parser.parse_args()
    document = yaml.safe_load(Path(args.workflow).read_text())
    if args.verdict_event:
        if not args.event:
            parser.error("--event is required with --verdict-event")
        try:
            print(verdict_event(document, args.event, json.loads(args.changes_outputs)))
        except Refused as refusal:
            print(f"ci_router_outputs: --verdict-event: {refusal}", file=sys.stderr)
            return 2
        return 0
    outputs = document["jobs"]["changes"]["outputs"]
    if args.held_back:
        for name in held_back(document, classes(document)):
            print(name)
        return 0
    if not args.event:
        parser.error("--event is required unless --held-back is given")
    # The select step's answer: one value for each output of the changes job that reads
    # steps.select.outputs.<name>, bazel_units and selector_failed among them.
    answered = []
    for expression in outputs.values():
        for name in sorted(select_reads(str(expression))):
            if name not in answered:
                answered.append(name)
    machinery = {"bazel_units": "{}", "selector_failed": "false"}
    answer = {name: machinery.get(name, args.verdicts) for name in answered}
    for pair in args.verdict:
        name, _, value = pair.partition("=")
        if name not in answer:
            print(f"ci_router_outputs: --verdict {pair} names no output the changes job reads from its select step",
                  file=sys.stderr)
            return 2
        answer[name] = value
    changes = document["jobs"]["changes"]
    # Every step of the changes job that has an id, its outputs empty until a step writes one.
    ids = {str(step["id"]) for step in changes.get("steps") or [] if isinstance(step, dict) and step.get("id")}
    given = {}
    for pair in args.step_outputs:
        step_id, _, path = pair.partition("=")
        if step_id not in ids:
            print(f"ci_router_outputs: --step-outputs {pair} names no step of the changes job", file=sys.stderr)
            return 2
        given[step_id] = {}
        for line in Path(path).read_text().splitlines():
            name, equals, value = line.partition("=")
            if not equals or "<<" in name:
                print(f"ci_router_outputs: --step-outputs {pair}: {line!r} is no <name>=<value> line", file=sys.stderr)
                return 2
            given[step_id][name] = value
    # A review's event carries the pull request it reviews, and its run checks out that pull
    # request's merge ref, as a pull request's own run does.
    pull_request = args.event in ("pull_request", "pull_request_review")
    ref = args.ref or ("refs/pull/1/merge" if pull_request else
                       {"merge_group": f"refs/heads/gh-readonly-queue/main/pr-1-{args.sha}"}.get(args.event, "refs/heads/main"))
    try:
        context = {
            "runner": {"temp": "/home/runner/work/_temp"},
            "github": {"event_name": args.event, "ref": ref, "sha": args.sha, "run_id": args.run_id,
                       "run_attempt": args.run_attempt,
                       "event": {"pull_request": {"number": 1 if pull_request else None,
                                                  "draft": False if pull_request else None,
                                                  "labels": [{"name": label} for label in args.label],
                                                  "base": {"sha": (args.pull_base or args.base) if pull_request else None}},
                                 "merge_group": {"base_sha": (args.group_base or args.base) if args.event == "merge_group" else None}}},
            "inputs": dispatch_inputs(document, args.event, args.input),
            "steps": {step_id: {"outputs": {}, "outcome": None} for step_id in ids},
        }
        evaluator = Evaluator(context)
        if args.concurrency:
            concurrency = document.get("concurrency") or {}
            print(f"group={text_of(interpolate(concurrency.get('group', ''), evaluator))}")
            print(f"cancel-in-progress={text_of(truthy(interpolate(concurrency.get('cancel-in-progress', False), evaluator)))}")
            return 0
        started = run_steps(changes, context, answer, args.base, given)
        if args.step_env:
            print(json.dumps(step_env(started, lambda s: s.get("name") == args.step_env, f"step named {args.step_env!r}")))
            return 0
    except Refused as refusal:
        print(f"ci_router_outputs: {refusal}", file=sys.stderr)
        return 2
    values = {}
    for name, expression in outputs.items():
        text = expression_of(expression)
        if text is None:
            print(f"ci_router_outputs: output {name} is no expression: {str(expression).strip()}", file=sys.stderr)
            return 2
        try:
            values[name] = text_of(evaluator.evaluate(text))
        except Refused as refusal:
            print(f"ci_router_outputs: output {name}: {refusal}", file=sys.stderr)
            return 2
    if args.steps:
        try:
            for name, running in steps_of(args.workflow, document, args.steps, values, context, args.changes_result):
                print(f"{name}={'true' if running else 'false'}")
        except Refused as refusal:
            print(f"ci_router_outputs: --steps {args.steps}: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.jobs:
        try:
            for name, value in jobs_of(args.workflow, document, args.jobs, values, context, args.changes_result):
                print(f"{name}={value}")
        except Refused as refusal:
            print(f"ci_router_outputs: --jobs {args.jobs}: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.ci_jobs:
        # Each job of the workflow itself, its `if:` read over the changes job's outputs and
        # result, as the called jobs' are under --jobs.
        jobs_context = dict(context, needs=Succeeded(changes={"result": args.changes_result, "outputs": values}))
        try:
            for job_id, job in (document.get("jobs") or {}).items():
                running = runs(job or {}, Evaluator(jobs_context), f"job {job_id} of {args.workflow}")
                print(f"{job_id}={'true' if running else 'false'}")
        except Refused as refusal:
            print(f"ci_router_outputs: --ci-jobs: {refusal}", file=sys.stderr)
            return 2
        return 0
    for name, value in values.items():
        print(f"{name}={value}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
