#!/usr/bin/env python3
"""What each output of `.github/workflows/ci.yaml#changes` job evaluates to for one event, one
ref, one set of pull request labels, one set of workflow_dispatch inputs and one set of
paths-filter verdicts, read as GitHub Actions evaluates an expression. Its harness,
ci-router-outputs.test.sh, holds the outputs' hold terms to what they promise: no `lane:` label
and no `full-ci` label turns any held-back output on for a pull-request push
(.github/ci-notes/ci.md#requesting-a-held-back-slow-suite-on-a-pull-request);
it holds a dispatched run's selection and the workflow's cancel key to what they promise: a
dispatch of main selects every job, a dispatch off main names one job in `job` and starts that
job, its `needs:` and its wait-in-place producers (with `every-job` removed), a dispatch never
fails open, and a dispatch naming `job` runs in a concurrency group of its own run id
(.github/ci-notes/ci.md#what-a-dispatched-run-selects-one-job-off-main-and-the-mode-table);
it holds a scheduled run to selecting every job, in a group keyed on its own run id
(.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip);
it reads, with --steps, whether each step a called workflow gates on what the changes job
hands it runs: the harness holds each test-job step gated on the one list of matched filters to
running exactly when its own filter matched
(.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates), and also prints a
`job <id>=<true|false>` row for each job of the called workflow whose `if:` reads an input filled
from the changes job. With --jobs it evaluates every top-level job of the workflow in `needs:`
order and prints the id of each job that starts; with --run-name it evaluates the workflow's
`run-name`; and with --step-limits it prints the changes job's timeout, each of its steps that
runs with that step's own, and their sum
(.github/ci-notes/ci-job-changes.md#the-changes-jobs-timeout-below-the-sum-of-its-steps-own).
With --job-if it reads whether one job of the workflow runs: the harness holds the worker-image job
to running on a merge group's first attempt alone, whose paths reach its build, and ci-ok's verdict
on each run to that job's result.

It reads the expressions themselves rather than a copy of them, so a change to an output's text
is what the harness tests. It reads the `changes` job as ci.yaml reads it (workflow_paths.router):
the job of the workflow file `.github/workflows/ci.yaml#changes` calls for its steps, as GitHub runs a called job.
That job's own `if:` must hold under the call before a step runs, and is refused otherwise; its
`inputs` are the caller's `with:`, evaluated in ci.yaml's context; and `needs.changes.outputs` are
its outputs under the names the file's `workflow_call` outputs hand them on, which router holds to
exactly `${{ jobs.changes.outputs.<name> }}`. A call hands on every output it declares, one no step
wrote as empty, and keeps the outputs written before a step that failed or ran out of time, with
the plain job's result, as a probe that ran a call beside a plain job measured, so a fault of a step
reaches ci.yaml's jobs as it did when the steps stood in ci.yaml.
--jobs reads the caller's own if: in ci.yaml; a ci.yaml that holds the job's steps itself is read
as it stands. It runs the job's steps in order the way the runner would:
a step's `if:`, `env:` and `with:` are evaluated when it starts, over the outputs of the steps
before it alone, a step whose `if:` is false is skipped and its outputs read as null, a `run:`
step that carries an `id` runs in bash inside a run root built once per invocation (this script's
own `.github/scripts`, the workflow under test as `.github/workflows/ci.yaml` and the file its
changes job calls beside it, copied from beside the workflow under test, a producers file
at `.github/wait-in-place-producers.yaml`, a detached-HEAD `.git` at `--checkout-sha`, and a
stand-in `gh` first on `PATH`) with its `env:` and GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_REF_NAME,
GITHUB_SHA, GITHUB_REPOSITORY, GITHUB_REPOSITORY_OWNER, RUNNER_TEMP and GITHUB_OUTPUT set, and its
outputs are what it wrote there in either `name=value` or `name<<DELIM` form. Three steps it models
instead of running: the `filter` step's outputs are the verdicts given and the list below; the
`base` step's `sha` is the --base given, since that step fetches main's history to find it; and
the `generate` step writes nothing, as ci-filters-generate.sh writes to its outputs only when it
falls open (--step-outputs gives what it wrote then). One reader, runs(), decides whether each
job and step runs, here, under --jobs, under --steps, under --step-limits and under --job-if. It
evaluates the subset of GitHub's expression language those use:
string, boolean, number and null literals; the contexts `github.event_name`, `github.ref`,
`github.sha`, `github.run_id`, `github.run_attempt`, `github.token`, `github.repository`,
`github.repository_owner`, `github.event.pull_request.number`, `github.event.pull_request.draft`,
`github.event.pull_request.labels.*.name`, `github.event.pull_request.base.sha`,
`github.event.merge_group.base_sha`, `runner.temp` (the
runner's temporary directory, /home/runner/work/_temp, which the generation step's env names the
directory of its base's cached filters in), `inputs.<name>` (a
workflow_dispatch input this workflow declares, in the changes job's steps an input of the file it
calls, and under --steps an input of the called workflow), `steps.<id>.outputs.<name>`,
`steps.<id>.outputs` and `steps.<id>.outcome`, and under
--jobs, --steps and --job-if
`needs.<job>.result`, `needs.<job>.outputs.<name>` and `needs.<job>`; `!`, `==`, `!=`, `&&`,
`||` and parentheses; the functions `contains`, `toJSON` and `format`; and in job and step `if:`
conditions the status functions `always()`, `cancelled()`, `success()` and `failure()`, with
GitHub's implicit `success()` when an `if:` holds no status function. `&&` and `||` yield
an operand, as GitHub's do (a non-empty string such as 'false' is truthy), `==` and `!=` compare
strings without regard to case, `contains` of an array asks whether an element equals the item,
and `contains` of a string whether it holds the item, without regard to case. `format` is
GitHub's: in its first argument `{0}` is the argument after it written as text, `{1}` the one
after that and so on, `{{` and `}}` are a brace each, and any other brace, or a number past the
arguments given, is refused. The paths-filter
step's `changes` output is the JSON array, without spaces as JSON.stringify writes it, of every
filter whose verdict is 'true', in the filters file's order, while no filter is named `changes`.
An output a step of the changes job did not write, or a `needs.<job>.outputs.<name>` that job did
not publish, is empty, as GitHub reads one. Anything else, an unknown function or a context it does
not model, is refused by name with exit 2, never read as false.

Usage: ci_router_outputs.py <workflow> --filters <file> --event <name> [--ref <ref>] [--sha <sha>]
  [--checkout-sha <sha>] [--run-id <id>] [--run-attempt <n>] [--draft] [--base <sha>]
  [--pull-base <sha>] [--group-base <sha>] [--producers <file>] [--pulls <file>] [--pull <file>]
  [--pulls-fail] [--pull-fail] [--gh-log <file>] [--input <name>=<value>]... [--label <name>]...
  [--verdict <filter>=<value>]... [--verdicts <true|false>] [--step-outputs <id>=<file>]...
  [--fail-step <step> [--kept-outputs <names|none>]] [--no-outputs] [--changes-result <result>]
  [--filter-step | --generate-step | --concurrency | --run-name | --step-env <step name>
   | --steps <job> | --all-steps <job> | --jobs | --step-limits | --job-if <job>] [--job <id>]
       ci_router_outputs.py <workflow> --held-back
Prints `<output>=<value>` for each output of the `changes` job ci.yaml reads, in the order of the
job's own outputs. --filters is
the changes job's filters, which it computes when it runs (.github/scripts/ci-filters-generate.sh)
and no file of the repository holds; the filter names are its keys. --verdicts sets every filter's
verdict (default true); --verdict overrides one. --ref defaults to a pull request's merge ref (on
pull_request and pull_request_review, whose payload carries the pull request as well), the
queue's branch, or refs/heads/main for any other event; --sha to forty 1s; --run-id, the run's
`github.run_id`, to eleven 1s; --run-attempt, `github.run_attempt`, to 1; --draft sets
`github.event.pull_request.draft` to true (default false); --checkout-sha sets the run root's
detached `.git/HEAD` (default --sha). --producers names the file placed at
`.github/wait-in-place-producers.yaml` in the run root (default the file in the tree of <workflow>,
else this script's own repository's, else `{}`, as at f3f6e061, which has none). --pulls, --pull,
--pulls-fail, --pull-fail and --gh-log configure the stand-in `gh` (testdata/ci-scope/gh) first on
`PATH` for `run:` steps: --pulls answers the open-pulls list (default `[]`), --pull a direct read of
`pulls/<n>`, --pulls-fail and --pull-fail fail that read as gh does on a refused one (the captured
404), and --gh-log appends the arguments of each call, one call a line, to <file>; a CI_SCOPE_GH_*
variable in this process's environment reaches that gh as well (its header lists them), and a
refused read costs no wait (GH_RETRY_SECONDS is 0 in a step's environment). --base is the commit
the run is measured against, forty 3s by default: the commit the `base` step finds - the first
parent of a pull request's merge commit, the merge base with main on a merge group and on a
dispatch. --pull-base is the pull request event's own base.sha, --base by default, which is older
than the first parent whenever main has moved since the branch's base
(.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). --group-base is the merge group
event's own base_sha, --base by default: the head of the group ahead of it, for any group behind
the queue's front. --step-outputs gives the outputs of
the changes job's step <id> as that step wrote them, a GITHUB_OUTPUT file of `<name>=<value>`
or `<name><<DELIM` records, in place of running or modelling it (the generate step's, for one:
ci-filters-generate.sh writes every_filter=true there when it falls open). --fail-step <step> runs
(or models) that step (a step id, or `checkout` for the changes job's `actions/checkout` step),
keeps its complete outputs (all of them, or only the comma-separated names of --kept-outputs, or
none for `--kept-outputs none`), marks it failed, skips later steps unless their `if:` holds a
status function admitting a failed job, sets the changes job's result to `failure`, and still
evaluates the job's outputs; refused beside --changes-result, beside --no-outputs and when no step
or several steps carry the name; --kept-outputs is refused without --fail-step. --no-outputs leaves every
`needs.changes.outputs.<x>` empty, as a job that published no outputs (a lost runner or failed job
setup). --filter-step prints whether the filter step
runs and the `base`, `ref` and `filters` it is handed when it starts; --generate-step prints the
CI_FILTERS_BASE the filter generation step is handed when it starts, its whole `env:` evaluated
there; --step-env prints, as one JSON object, the whole `env:` of the changes job's step of that
name, evaluated when it starts, and refuses a step that is skipped; --concurrency prints the
workflow's concurrency `group` and `cancel-in-progress`, and with `--job <id>` also prints
`job.<called_id>.group` and `job.<called_id>.cancel-in-progress` for each job with a `concurrency:`
of its own in the workflow `<id>` calls; --run-name prints the workflow's `run-name` evaluated
(empty when it has none). --step-limits prints `job changes: timeout-minutes=<n>` with the job's
JOB_TIMEOUT_MINUTES beside it, both evaluated before any step starts; then
`step <label>: timeout-minutes=<n>` for each step of the changes job that runs, in order, with its
STEP_TIMEOUT_MINUTES beside it where it sets one, both evaluated when the step starts (its label is
its id, else its name, else the action it uses without its ref, else its `run:`'s first line);
then `sum=<n>`, those steps' timeout-minutes added up. A step its `if:` skips takes no time, so it
is neither printed nor counted. The job, or a step that runs, with no timeout-minutes, or one that
evaluates to no number, is refused, and so is --step-limits beside --no-outputs. --steps <job>
prints instead, for the workflow that job of <workflow>
calls, `job <id>=<true|false>` for each called job whose `if:` reads an input the caller fills from
the changes job and `<step>=<true|false>` for each step of a running called job whose `if:` reads
such an input, with that job's `with:` evaluated over those outputs and needs.changes.result
(default success). --all-steps <job> prints, for <job> and each job of the workflow it calls that
the caller runs, one row per step, literal matrix combination, course (passing, failed, cancelled)
and assignment of each free read (`steps.<id>.outcome`, `.conclusion` and `.outputs.<name>`,
`needs.<job>.result` and `.outputs.<name>`, `vars.<name>`, `job.<name>`), as
`<called job>[<matrix values>]/<step>[<assignment>]=true|false`, with the called job's own `if:`
among the rows (`<called job>/<job>[<assignment>]=true|false`). Literal matrix entries may hold
objects, whose fields a condition reads as `matrix.<dimension>.<field>`. An expression-driven
matrix is still refused: this reader does not run the step that writes it. --jobs evaluates every top-level
job of <workflow> in `needs:` order (with `failure()` read over the job's whole `needs:` closure)
and prints the id of each job that starts, one per line. --job-if <job> prints `runs=<true|false>`: whether that job of <workflow> runs, its `if:` read as
GitHub reads a job's, over the `github` context above, the workflow_dispatch inputs and
needs.changes, its outputs and needs.changes.result (default success). An `if:` that calls no
status function holds GitHub's implied success(), so the job runs only when every job it needs
succeeded; a job that needs any job but changes, whose result it does not hold, and an `if:` that
calls a status function, which it leaves to --jobs, are refused. --held-back prints, one per line, the
outputs a pull request holds back, the slow suites' and the two browser previews'. It finds each
by the bare `github.event_name != 'pull_request'` hold term in its expression's text, rather than
by evaluating it, so a broken term cannot drop one from that list.
Run from anywhere; ci.yaml's test job runs its harness."""
import argparse
from contextlib import ExitStack
import itertools
import json
import math
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import yaml
YAML_LOADER = getattr(yaml, "CSafeLoader", yaml.SafeLoader)


def load_yaml(path):
    return yaml.load(Path(path).read_text(), Loader=YAML_LOADER)

SCRIPT_DIR = Path(__file__).resolve().parent
sys.path.insert(0, str(SCRIPT_DIR))
from workflow_paths import RouterUnreadable, router  # noqa: E402

TOKEN = re.compile(r"""\s*(?:
    (?P<string>'(?:[^']|'')*')
  | (?P<number>-?\d+(?:\.\d+)?)
  | (?P<op>==|!=|&&|\|\||!|\(|\)|,)
  | (?P<name>[A-Za-z_][A-Za-z0-9_-]*(?:\.(?:\*|[A-Za-z_][A-Za-z0-9_-]*))*)
)""", re.X)


class Refused(Exception):
    pass


# The contexts an expression may read, whole: the event's name, the run's ref, commit and id, the
# run attempt, token, repository and repository owner, the pull request's number, draft flag, label
# names and base commit, the merge group's base commit, the runner's temporary directory, an input,
# and a step's outputs or one of them, or its outcome; and under --jobs and --steps a needed job's
# result and outputs, which only those modes' contexts hold. A read of anything else,
# `github.event.pull_request` or `github.event` as a whole among them, is refused.
MODELLED = re.compile(r"github\.event_name|github\.ref|github\.sha|github\.run_id"
                      r"|github\.run_attempt|github\.token|github\.repository|github\.repository_owner"
                      r"|github\.event\.pull_request\.number|github\.event\.pull_request\.labels\.\*\.name"
                      r"|github\.event\.pull_request\.draft"
                      r"|github\.event\.pull_request\.base\.sha|github\.event\.merge_group\.base_sha"
                      r"|runner\.temp|inputs\.[A-Za-z0-9_-]+"
                      r"|steps\.[A-Za-z0-9_-]+\.outputs(?:\.[A-Za-z0-9_-]+)?|steps\.[A-Za-z0-9_-]+\.outcome"
                      r"|needs\.[A-Za-z0-9_-]+(?:\.result|\.outputs(?:\.[A-Za-z0-9_-]+)?)?", re.I)
MODELLED_ALL_STEPS = re.compile(
    MODELLED.pattern
    + r"|github\.event\.pull_request\.head\.repo\.full_name"
    + r"|steps\.[A-Za-z0-9_-]+\.conclusion"
    + r"|vars\.[A-Za-z0-9_-]+"
    + r"|job\.[A-Za-z0-9_-]+"
    + r"|matrix\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*",
    re.I,
)
FREE_READ = re.compile(
    r"^(?:steps\.[A-Za-z0-9_-]+\.(?:outcome|conclusion|outputs\.[A-Za-z0-9_-]+)"
    r"|needs\.[A-Za-z0-9_-]+\.(?:result|outputs\.[A-Za-z0-9_-]+)"
    r"|vars\.[A-Za-z0-9_-]+"
    r"|job\.[A-Za-z0-9_-]+)$",
    re.I,
)
# An `inputs.<name>` read, and a value naming the changes job: what makes a step's `if:` one --steps
# reads, as .github/scripts/ci_filter_coverage.py resolves a called file's gates. GitHub reads
# context and property names in any case, so these do too: an `INPUTS.x` is the same read.
INPUT_REF = re.compile(r"\binputs\.([A-Za-z0-9_-]+)", re.I)
NAMES_CHANGES = re.compile(r"\bneeds\.changes\b", re.I)
STATUS_FUNCTIONS = frozenset({"always", "cancelled", "success", "failure"})
# The status functions on a course on which everything before passed; read only, never changed.
PASSING = {"always": True, "cancelled": False, "success": True, "failure": False}
REPOSITORY = "cybermonklabs/legion"
REPOSITORY_OWNER = "cybermonklabs"


class Skipped(dict):
    """The outputs of a step its `if:` skipped: any one of them reads as null, and the whole as
    an empty object, as GitHub reads them."""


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


class Evaluator:
    def __init__(self, context, status=None, modelled=MODELLED):
        self.context = context
        self.status = status
        self.modelled = modelled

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
            inner = self.either()
            self.take(")")
            return inner
        if kind == "string":
            return value[1:-1].replace("''", "'")
        if kind == "number":
            return float(value)
        if kind == "name":
            if value in ("true", "false"):
                return value == "true"
            if value == "null":
                return None
            if self.peek() == "(":
                return self.call(value)
            if not self.modelled.fullmatch(value):
                raise Refused(f"context {value} is outside the modelled contexts")
            return self.lookup(value)
        raise Refused(f"cannot read {value!r} here")

    def call(self, function):
        self.take("(")
        args = []
        if self.peek() != ")":
            args.append(self.either())
            while self.peek() == ",":
                self.take()
                args.append(self.either())
        self.take(")")
        function = function.lower()
        if self.status is not None and function in self.status and len(args) == 0:
            return self.status[function]
        if function == "contains" and len(args) == 2:
            search, item = args
            if isinstance(search, list):
                return any(equal(element, item) for element in search)
            return text_of(item).lower() in text_of(search).lower()
        if function == "tojson" and len(args) == 1:
            return json.dumps(args[0], indent=2)
        if function == "format":
            return formatted(args[0], args[1:])
        raise Refused(f"function {function} with {len(args)} arguments is not modelled")

    def lookup(self, path):
        parts = path.split(".")
        value = self.context
        for at, part in enumerate(parts):
            if part == "*":
                if not isinstance(value, list):
                    raise Refused(f"{'.'.join(parts[:at])} is no array in {path}")
                rest = ".".join(parts[at + 1:])
                return [Evaluator(element, self.status, self.modelled).lookup(rest) if rest else element for element in value]
            if isinstance(value, Skipped):
                return None
            # A property is found in any case, as GitHub's context dictionaries find it.
            key = next((k for k in value if str(k).lower() == part.lower()), None) if isinstance(value, dict) else None
            if key is None:
                # An output a step never wrote, or a needed job never published, reads as empty, as
                # GitHub reads one.
                if at == 3 and len(parts) == 4 and parts[0].lower() in ("steps", "needs") and parts[2].lower() == "outputs":
                    return ""
                raise Refused(f"context {path} is outside the modelled contexts")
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


EMBEDDED = re.compile(r"\$\{\{(.*?)\}\}", re.S)


def interpolate(text, evaluator):
    text = str(text)
    whole = EMBEDDED.fullmatch(text.strip())
    if whole:
        return evaluator.evaluate(whole.group(1))
    return EMBEDDED.sub(lambda m: text_of(evaluator.evaluate(m.group(1))), text)


def expression_of(text):
    text = str(text).strip()
    return text[3:-2] if text.startswith("${{") and text.endswith("}}") else None


def has_status_function(expr):
    toks = tokens(expr)
    return any(
        kind == "name" and value.lower() in STATUS_FUNCTIONS
        and index + 1 < len(toks) and toks[index + 1] == ("op", "(")
        for index, (kind, value) in enumerate(toks)
    )


def runs(holder, evaluator, where):
    """Whether a job or a step runs: its `if:` as GitHub reads one, the whole text or the
    expression one `${{ }}` holds, and true (or implicit success() when the evaluator has a status)
    when it has none. When the evaluator has a status and the `if:` holds no status function call,
    GitHub's implicit `success()` is conjoined. The one reader of a condition here, for the changes
    job's steps, for top-level jobs under --jobs, and for a called workflow's jobs and steps alike.
    An `if:` with no text, or one that is not a string or a boolean, is refused, naming where it is."""
    need_success = evaluator.status is not None
    if "if" not in holder:
        return evaluator.status["success"] if need_success else True
    value = holder["if"]
    if isinstance(value, bool):
        return (evaluator.status["success"] and value) if need_success else value
    if not isinstance(value, str) or not value.strip():
        raise Refused(f"{where} has `if: {value!r}`, which holds no condition this reader can evaluate")
    text = value.strip()
    expression = expression_of(text)
    expr = expression if expression is not None else text
    if need_success and not has_status_function(expr) and not evaluator.status["success"]:
        return False
    return truthy(evaluator.evaluate(expr))


def ref_name_of(ref):
    for prefix in ("refs/heads/", "refs/tags/", "refs/pull/"):
        if ref.startswith(prefix):
            return ref[len(prefix):]
    return ref


def parse_github_output(text, where, allow_incomplete=False):
    """Decode a GITHUB_OUTPUT file as actions/runner's file command does: single-line `name=value`
    and multiline delimiter form `name<<DELIM`, value lines, then `DELIM` alone on a line. A
    delimiter-form record cut before its closing delimiter is dropped (no output). Bare CR inside a
    delimiter-form value is kept intact."""
    outputs = {}
    if not text:
        return outputs
    lines = text.split("\n")
    if lines and lines[-1] == "":
        lines.pop()
    i = 0
    while i < len(lines):
        line = lines[i]
        i += 1
        if not line:
            continue
        eq_pos = line.find("=")
        heredoc_pos = line.find("<<")
        if heredoc_pos != -1 and (eq_pos == -1 or heredoc_pos < eq_pos):
            name = line[:heredoc_pos]
            delim = line[heredoc_pos + 2:]
            if delim.endswith("\r"):
                delim = delim[:-1]
            if not name or not delim:
                if allow_incomplete:
                    break
                raise Refused(f"{where} wrote {line!r} to GITHUB_OUTPUT, which is no valid delimiter line")
            value_lines = []
            closed = False
            while i < len(lines):
                candidate = lines[i]
                i += 1
                if candidate == delim or candidate == delim + "\r":
                    closed = True
                    break
                value_lines.append(candidate)
            if closed:
                outputs[name] = "\n".join(value_lines)
            # A record cut before its delimiter is dropped (no output).
        elif eq_pos != -1:
            name = line[:eq_pos]
            value = line[eq_pos + 1:]
            if value.endswith("\r"):
                value = value[:-1]
            outputs[name] = value
        else:
            if allow_incomplete:
                break
            raise Refused(f"{where} wrote {line!r} to GITHUB_OUTPUT, which is no name=value line")
    return outputs


class RunRoot:
    """Lazy per-invocation fixture root for `run:` steps of the changes job:
    `.github/scripts`, the workflow at `.github/workflows/ci.yaml`, beside it the file its changes
    job calls (`called`, under its own name, which the call names it by), the producers file at
    `.github/wait-in-place-producers.yaml`, a detached-HEAD `.git`, `_temp` for RUNNER_TEMP, and
    `_bin/gh` stand-in on PATH. Built at most once per invocation."""

    def __init__(self, workflow, producers, checkout_sha, gh_env, called=None):
        self.workflow = Path(workflow).resolve()
        self.called = Path(called).resolve() if called else None
        self.producers = Path(producers).resolve() if producers else None
        self.checkout_sha = checkout_sha
        self.gh_env = gh_env
        self._stack = ExitStack()
        self._root = None
        self._bin_dir = None
        self._temp_dir = None

    def ensure(self):
        if self._root is not None:
            return self._root, self._bin_dir, self._temp_dir
        root = Path(self._stack.enter_context(tempfile.TemporaryDirectory()))
        github_dir = root / ".github"
        workflows_dir = github_dir / "workflows"
        workflows_dir.mkdir(parents=True)
        shutil.copyfile(self.workflow, workflows_dir / "ci.yaml")
        if self.called is not None:
            shutil.copyfile(self.called, workflows_dir / self.called.name)
        os.symlink(SCRIPT_DIR, github_dir / "scripts")
        producers_dst = github_dir / "wait-in-place-producers.yaml"
        if self.producers is not None:
            shutil.copyfile(self.producers, producers_dst)
        else:
            workflow_producers = self.workflow.parent.parent / "wait-in-place-producers.yaml"
            repo_producers = SCRIPT_DIR.parent / "wait-in-place-producers.yaml"
            if workflow_producers.is_file():
                shutil.copyfile(workflow_producers, producers_dst)
            elif repo_producers.is_file():
                shutil.copyfile(repo_producers, producers_dst)
            else:
                producers_dst.write_text("{}\n", encoding="utf-8")
        git_dir = root / ".git"
        (git_dir / "objects").mkdir(parents=True)
        (git_dir / "refs").mkdir(parents=True)
        (git_dir / "HEAD").write_text(f"{self.checkout_sha}\n", encoding="utf-8")
        bin_dir = root / "_bin"
        bin_dir.mkdir()
        stand_in_gh = SCRIPT_DIR / "testdata" / "ci-scope" / "gh"
        if stand_in_gh.is_file():
            os.symlink(stand_in_gh, bin_dir / "gh")
        temp_dir = root / "_temp"
        temp_dir.mkdir()
        self._root, self._bin_dir, self._temp_dir = root, bin_dir, temp_dir
        return self._root, self._bin_dir, self._temp_dir

    def close(self):
        self._stack.close()


def run_step(step, env, context, run_root, allow_nonzero=False):
    """A `run:` step's outputs: the script run by bash -e, as the runner's default shell runs it,
    inside `run_root`, with `env`, its `env:` as evaluated when it started, and the records it
    wrote to GITHUB_OUTPUT (both `name=value` and delimiter form). When `allow_nonzero` is true
    (--fail-step), a non-zero exit keeps every complete record written before the exit."""
    github = context["github"]
    root, bin_dir, temp_dir = run_root.ensure()
    path = f"{bin_dir}:{os.environ.get('PATH', '/usr/bin:/bin')}"
    child_env = {
        "PATH": path,
        "GITHUB_EVENT_NAME": github["event_name"],
        "GITHUB_REF": github["ref"],
        "GITHUB_REF_NAME": ref_name_of(github["ref"]),
        "GITHUB_SHA": github["sha"],
        "GITHUB_REPOSITORY": github["repository"],
        "GITHUB_REPOSITORY_OWNER": github["repository_owner"],
        "RUNNER_TEMP": str(temp_dir),
        "TMPDIR": os.environ.get("TMPDIR", str(temp_dir)),
        "GH_RETRY_SECONDS": os.environ.get("GH_RETRY_SECONDS", "0"),
        **run_root.gh_env,
        **env,
    }
    with tempfile.TemporaryDirectory() as scratch:
        output_file = os.path.join(scratch, "output")
        child_env["GITHUB_OUTPUT"] = output_file
        open(output_file, "w").close()
        done = subprocess.run(["bash", "-e", "-c", str(step["run"])], cwd=str(root), env=child_env,
                              capture_output=True, text=True)
        if done.returncode != 0 and not allow_nonzero:
            raise Refused(f"step {step['id']} exited {done.returncode}: {done.stderr.strip()}")
        with open(output_file, "r", encoding="utf-8", newline="") as handle:
            raw = handle.read()
    return parse_github_output(raw, f"step {step['id']}", allow_incomplete=allow_nonzero)


def evaluated_env(step, evaluator):
    return {str(name): text_of(interpolate(value, evaluator)) for name, value in (step.get("env") or {}).items()}


def match_fail_step(steps, target):
    matches = []
    for index, step in enumerate(steps):
        if not isinstance(step, dict):
            continue
        step_id = step.get("id")
        if step_id is not None and str(step_id) == target:
            matches.append(index)
        elif target == "checkout" and step_id is None and str(step.get("uses", "")).startswith("actions/checkout"):
            matches.append(index)
    if len(matches) != 1:
        raise Refused(f"--fail-step {target} matches {len(matches)} steps of the changes job, not one")
    return matches[0]


def run_steps(job, context, filter_outputs, base, given, run_root, fail_step=None, kept_outputs=None):
    """Each step of the job in order, as the runner takes them, its outputs into
    context["steps"] under its `id`: a step given with --step-outputs has those outputs, the
    filter, base and generate steps are modelled as the docstring above says, and any other `run:`
    step runs. GitHub evaluates a step's `if:` and `env:` (and `with:`) when that step starts, over
    the outputs of the steps before it alone: a step that has not run yet reads as one that wrote
    nothing. So each step is read in the context as it stood when it started, and that context is
    returned for each step, in order, as (step, the context it started in, whether it ran), so a
    reader of a step's `env:` or `with:` reads them there and not after every step has run.
    When `fail_step` is named, that step runs (or is modelled), keeps its written outputs (filtered
    by `kept_outputs`), marks the job failed, and later steps are skipped unless their `if:` holds a
    status function admitting a failed job."""
    steps = job.get("steps") or []
    fail_index = match_fail_step(steps, fail_step) if fail_step is not None else None
    job_failed = False
    started = []
    for index, step in enumerate(steps):
        at_start = dict(context, steps=dict(context["steps"]))
        step_status = {"always": True, "cancelled": False, "success": not job_failed, "failure": job_failed}
        evaluator = Evaluator(at_start, step_status)
        step_id = step.get("id")
        ran = runs(step, evaluator, f"step {step_id or index + 1} of the changes job")
        started.append((step, at_start, ran))
        is_fail = index == fail_index
        if is_fail and not ran:
            raise Refused(f"--fail-step {fail_step} was skipped, so it could not fail")
        if step_id is None:
            if is_fail:
                job_failed = True
            continue
        step_id = str(step_id)
        if not ran:
            outputs = Skipped()
        else:
            if step_id in given:
                outputs = dict(given[step_id])
            elif step_id == "filter":
                outputs = dict(filter_outputs)
            elif step_id == "base":
                outputs = {"sha": base}
            elif step_id == "generate":
                outputs = {}
            elif "run" in step:
                outputs = run_step(step, evaluated_env(step, evaluator), context, run_root, allow_nonzero=is_fail)
            else:
                raise Refused(f"step {step_id} uses {step.get('uses')}, whose outputs this reader does not model")
            if is_fail:
                if kept_outputs is not None:
                    outputs = {name: value for name, value in outputs.items() if name in kept_outputs}
                job_failed = True
        # A step's outcome, as GitHub's steps context gives it: success, failure (the --fail-step
        # step) or skipped; a step that has not run yet reads as null.
        context["steps"][step_id] = {"outputs": outputs,
                                     "outcome": "failure" if ran and is_fail else "success" if ran else "skipped"}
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


def minutes(value, evaluator, where):
    """A `timeout-minutes` as GitHub reads one when its job or step starts: a number, or an
    expression that evaluates to one. None, or anything that is no finite number, is refused,
    naming where it is."""
    if value is None:
        raise Refused(f"{where} has no timeout-minutes, so the limits have no sum")
    text = text_of(interpolate(value, evaluator))
    try:
        number = float(text)
    except ValueError:
        number = math.nan
    if not math.isfinite(number):
        raise Refused(f"{where} has timeout-minutes {text!r}, which is no number of minutes")
    return number


def step_label(step):
    """A step as --step-limits names it: its id, else its name, else the action it uses without
    its ref, else its `run:`'s first line."""
    for key in ("id", "name"):
        if step.get(key) is not None:
            return str(step[key])
    if step.get("uses") is not None:
        return str(step["uses"]).split("@", 1)[0]
    return str(step.get("run", "")).strip().split("\n", 1)[0]


def step_limits(job, context, started):
    """The --step-limits lines: the job's timeout-minutes and JOB_TIMEOUT_MINUTES, which read no
    step; each step that ran, in order, with its timeout-minutes and STEP_TIMEOUT_MINUTES (where it
    sets one), each evaluated in the context the step started in; then the sum of those steps'
    timeout-minutes. A step its `if:` skipped takes no time, so it is neither printed nor counted."""
    before = Evaluator(dict(context, steps={}))
    line = f"job changes: timeout-minutes={text_of(minutes(job.get('timeout-minutes'), before, 'the changes job'))}"
    job_env = job.get("env") or {}
    if "JOB_TIMEOUT_MINUTES" in job_env:
        line += f" JOB_TIMEOUT_MINUTES={text_of(interpolate(job_env['JOB_TIMEOUT_MINUTES'], before))}"
    lines, total = [line], 0.0
    for step, at_start, ran in started:
        if not ran:
            continue
        label = step_label(step)
        evaluator = Evaluator(at_start)
        limit = minutes(step.get("timeout-minutes"), evaluator, f"step {label} of the changes job")
        total += limit
        line = f"step {label}: timeout-minutes={text_of(limit)}"
        own_env = step.get("env") or {}
        if "STEP_TIMEOUT_MINUTES" in own_env:
            line += f" STEP_TIMEOUT_MINUTES={text_of(interpolate(own_env['STEP_TIMEOUT_MINUTES'], evaluator))}"
        lines.append(line)
    lines.append(f"sum={text_of(total)}")
    return lines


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


def passed_inputs(caller, called, evaluator):
    """The inputs a call hands the workflow it calls: each input the called file's `workflow_call`
    declares, at its default, then each value of the caller's `with:`, evaluated by `evaluator`, in
    the caller's own context; and the names of those whose value names the changes job."""
    called_triggers = called.get("on", called.get(True)) or {}
    called_declared = ((called_triggers.get("workflow_call") if isinstance(called_triggers, dict) else None) or {}).get("inputs") or {}
    passed, from_changes = {}, set()
    for name, spec in called_declared.items():
        spec = spec or {}
        boolean = spec.get("type") == "boolean"
        default = spec.get("default", False if boolean else "")
        passed[str(name)] = default if boolean else text_of(default)
    for name, value in (caller.get("with") or {}).items():
        expression = expression_of(value)
        passed[str(name)] = text_of(evaluator.evaluate(expression)) if expression is not None else text_of(value)
        if NAMES_CHANGES.search(str(value)):
            from_changes.add(str(name))
    return passed, from_changes


def called_workflow_and_inputs(workflow, document, job_id, outputs, context, result):
    caller = (document.get("jobs") or {}).get(job_id)
    if not isinstance(caller, dict) or not str(caller.get("uses", "")).startswith("./"):
        raise Refused(f"job {job_id} of {workflow} calls no workflow of this repository")
    called_path = Path(workflow).resolve().parent.parent.parent / str(caller["uses"])[2:]
    called = load_yaml(called_path)
    passed, from_changes = passed_inputs(
        caller, called, Evaluator(dict(context, needs={"changes": {"result": result, "outputs": outputs}})))
    return called_path, called, passed, from_changes


def steps_of(workflow, document, job_id, outputs, context, result):
    called_path, called, passed, from_changes = called_workflow_and_inputs(
        workflow, document, job_id, outputs, context, result)
    evaluator = Evaluator(dict(context, inputs=passed), PASSING)
    from_changes_lower = {name.lower() for name in from_changes}
    out = []
    for called_id, job in (called.get("jobs") or {}).items():
        job = job or {}
        job_ran = runs(job, evaluator, f"job {called_id} of {called_path.name}")
        job_condition = str(job.get("if", ""))
        if {name.lower() for name in INPUT_REF.findall(job_condition)} & from_changes_lower:
            out.append((f"job {called_id}", job_ran))
        # A file two jobs of ci.yaml call holds one job per caller, each `if: inputs.job == '<id>'`
        # (.github/ci-notes/ci.md#two-jobs-that-call-one-file): a job this caller does not run
        # runs none of its steps.
        if not job_ran:
            continue
        for index, step in enumerate(job.get("steps") or []):
            step = step or {}
            condition = str(step.get("if", ""))
            if not {name.lower() for name in INPUT_REF.findall(condition)} & from_changes_lower:
                continue
            name = str(step.get("name") or step.get("id") or step.get("run", "")).strip()
            out.append((name, runs(step, evaluator, f"step {index + 1} of job {called_id} of {called_path.name}")))
    return out


def cancel_in_progress(concurrency, evaluator):
    """Read the boolean or expression without turning YAML false into a truthy string."""
    value = concurrency.get("cancel-in-progress", False)
    return truthy(interpolate(value, evaluator) if isinstance(value, str) else value)


def called_concurrencies(workflow, document, job_id, outputs, context, result):
    """Evaluate the job-level `concurrency:` of each job in the workflow that `job_id` calls."""
    _, called, passed, _ = called_workflow_and_inputs(workflow, document, job_id, outputs, context, result)
    evaluator = Evaluator(dict(context, inputs=passed))
    out = []
    for called_id, job in (called.get("jobs") or {}).items():
        job = job or {}
        conc = job.get("concurrency")
        if conc is None:
            continue
        if isinstance(conc, str):
            group = text_of(interpolate(conc, evaluator))
            cip = False
        elif isinstance(conc, dict):
            group = text_of(interpolate(conc.get("group", ""), evaluator))
            cip = cancel_in_progress(conc, evaluator)
        else:
            raise Refused(f"job {called_id} has concurrency: {conc!r}, which is neither a string nor a mapping")
        out.append((called_id, group, cip))
    return out


def print_concurrency(document, evaluator):
    """Print the workflow's own `concurrency:` group and cancel-in-progress, as the run evaluates them."""
    concurrency = document.get("concurrency") or {}
    print(f"group={text_of(interpolate(concurrency.get('group', ''), evaluator))}")
    print(f"cancel-in-progress={text_of(cancel_in_progress(concurrency, evaluator))}")


def has_embedded_expression(value):
    if isinstance(value, str):
        return "${{" in value
    if isinstance(value, list):
        return any(has_embedded_expression(item) for item in value)
    if isinstance(value, dict):
        return any(has_embedded_expression(k) or has_embedded_expression(v) for k, v in value.items())
    return False


def expand_matrix(strategy, where):
    """Expand a literal `strategy.matrix` (dimensions, exclude and include) as GitHub expands it;
    refuse any expression-driven matrix."""
    if not strategy or "matrix" not in strategy or strategy["matrix"] is None:
        return [{}]
    matrix = strategy["matrix"]
    if not isinstance(matrix, dict) or has_embedded_expression(matrix):
        raise Refused(f"{where} has a non-literal strategy.matrix, which --all-steps refuses")
    include = matrix.get("include")
    exclude = matrix.get("exclude")
    dim_keys = [k for k in matrix if k not in ("include", "exclude")]
    if dim_keys:
        dim_lists = []
        for key in dim_keys:
            vals = matrix[key]
            if not isinstance(vals, list) or not vals:
                raise Refused(f"{where} has non-list or empty matrix dimension {key!r}")
            dim_lists.append(vals)
        combos = [dict(zip(dim_keys, vals)) for vals in itertools.product(*dim_lists)]
    else:
        combos = []
    if exclude is not None:
        if not isinstance(exclude, list) or any(not isinstance(item, dict) for item in exclude):
            raise Refused(f"{where} has invalid matrix.exclude")
        combos = [c for c in combos if not any(all(c.get(k) == v for k, v in ex.items()) for ex in exclude)]
    if include is not None:
        if not isinstance(include, list) or any(not isinstance(item, dict) for item in include):
            raise Refused(f"{where} has invalid matrix.include")
        for inc in include:
            matched = False
            for combo in combos:
                if all(combo[k] == v for k, v in inc.items() if k in combo):
                    combo.update(inc)
                    matched = True
            if not matched:
                combos.append(dict(inc))
    return combos or [{}]


def token_literal(tok):
    kind, value = tok
    if kind == "string":
        return value[1:-1].replace("''", "'")
    if kind == "number":
        num = float(value)
        return str(int(num)) if num.is_integer() else str(num)
    if kind == "name" and value in ("true", "false"):
        return value
    return None


def free_reads_and_values(expr):
    """Free reads in `expr` (reads neither the event nor the router decides) and the candidate
    values each takes: the empty string, every literal the condition compares it with, and one
    other non-empty value."""
    if not isinstance(expr, str):
        return []
    toks = tokens(expr)
    order = []
    compared = {}

    def note(read, literal):
        """The literal token `literal`, among the values the free read `read` is compared with."""
        lit = token_literal(literal)
        if lit is not None and lit not in compared[read[1].lower()]:
            compared[read[1].lower()].append(lit)

    for index, (kind, value) in enumerate(toks):
        if kind == "name" and FREE_READ.fullmatch(value):
            if index + 1 < len(toks) and toks[index + 1] == ("op", "("):
                continue
            key = value.lower()
            if key not in compared:
                order.append(key)
                compared[key] = []
    for index, (kind, value) in enumerate(toks):
        if kind == "op" and value in ("==", "!=") and 0 < index < len(toks) - 1:
            left, right = toks[index - 1], toks[index + 1]
            if left[0] == "name" and FREE_READ.fullmatch(left[1]):
                note(left, right)
            elif right[0] == "name" and FREE_READ.fullmatch(right[1]):
                note(right, left)
        elif (kind == "name" and value.lower() == "contains"
              and index + 5 < len(toks)
              and toks[index + 1] == ("op", "(")
              and toks[index + 3] == ("op", ",")
              and toks[index + 5] == ("op", ")")):
            arg1, arg2 = toks[index + 2], toks[index + 4]
            if arg1[0] == "name" and FREE_READ.fullmatch(arg1[1]):
                note(arg1, arg2)
            elif arg2[0] == "name" and FREE_READ.fullmatch(arg2[1]):
                note(arg2, arg1)
    specs = []
    for key in order:
        cands = [""]
        for lit in sorted(compared[key]):
            if lit != "" and lit not in cands:
                cands.append(lit)
        other = "__other__"
        n = 2
        while other in cands:
            other = f"__other_{n}__"
            n += 1
        cands.append(other)
        specs.append((key, cands))
    return specs


ALL_STEPS_COURSES = (
    ("pass", PASSING),
    ("fail", {"always": True, "cancelled": False, "success": False, "failure": True}),
    ("cancel", {"always": True, "cancelled": True, "success": False, "failure": False}),
)


def eval_all_courses(holder, base_ctx, matrix_dict, where):
    raw_if = holder.get("if")
    expr = None
    if isinstance(raw_if, str):
        stripped = raw_if.strip()
        extracted = expression_of(stripped)
        expr = extracted if extracted is not None else stripped
    specs = free_reads_and_values(expr)
    keys = [key for key, _ in specs]
    value_lists = [cands for _, cands in specs]
    combos = list(itertools.product(*value_lists)) if specs else [()]
    rows = []
    for course_name, course_status in ALL_STEPS_COURSES:
        for combo in combos:
            ctx = dict(base_ctx, matrix=dict(matrix_dict), steps={}, needs={}, vars={}, job={})
            parts_label = [course_name]
            for key, val in zip(keys, combo):
                parts_label.append(f"{key}={val}")
                segs = key.split(".")
                if segs[0] in ("steps", "needs"):
                    entry = ctx[segs[0]].setdefault(segs[1], {"outputs": {}})
                    if segs[2] == "outputs":
                        entry["outputs"][segs[3]] = val
                    else:
                        entry[segs[2]] = val
                elif segs[0] == "vars":
                    ctx["vars"][segs[1]] = val
                elif segs[0] == "job":
                    ctx["job"][segs[1]] = val
            ev = Evaluator(ctx, course_status, modelled=MODELLED_ALL_STEPS)
            ran = runs(holder, ev, where)
            rows.append((",".join(parts_label), ran))
    return rows


def all_steps_of(workflow, document, job_id, outputs, context, result):
    """Evaluate every step and called job of `job_id` over every literal matrix combination, every
    course (pass, fail, cancel) and every combination of free-read values."""
    caller = (document.get("jobs") or {}).get(job_id)
    if not isinstance(caller, dict):
        raise Refused(f"job {job_id} is no job of {workflow}")
    uses = caller.get("uses")
    if uses is not None:
        called_path, called, passed, _ = called_workflow_and_inputs(
            workflow, document, job_id, outputs, context, result)
        eval_context = dict(context, inputs=passed)
        targets = [(cid, cjob or {}, eval_context, called_path.name, False)
                   for cid, cjob in (called.get("jobs") or {}).items()]
    else:
        eval_context = dict(context)
        targets = [(job_id, caller, eval_context, Path(workflow).name, True)]
    out = []
    for target_id, target_job, base_ctx, where_file, is_inline in targets:
        if not is_inline:
            job_rows = eval_all_courses(target_job, base_ctx, {}, f"job {target_id} of {where_file}")
            for assign, ran in job_rows:
                out.append((f"{target_id}/<job>[{assign}]", ran))
            if not any(ran for _, ran in job_rows):
                continue
        matrix_combos = expand_matrix(target_job.get("strategy"), f"job {target_id} of {where_file}")
        for matrix_dict in matrix_combos:
            matrix_tag = ("[" + ",".join(f"{k}={text_of(v)}" for k, v in matrix_dict.items()) + "]"
                          if matrix_dict else "")
            for index, step in enumerate(target_job.get("steps") or []):
                step = step or {}
                if step.get("name"):
                    step_label = str(step["name"]).strip()
                else:
                    fallback = str(step.get("id") or step.get("uses") or step.get("run", "")).strip().splitlines()[0]
                    step_label = f"step {index + 1}: {fallback}"
                step_rows = eval_all_courses(
                    step, base_ctx, matrix_dict, f"step {index + 1} of job {target_id} of {where_file}")
                for assign, ran in step_rows:
                    out.append((f"{target_id}{matrix_tag}/{step_label}[{assign}]", ran))
    return out


def job_needs(job, job_id, all_jobs):
    raw = (job or {}).get("needs")
    if raw is None:
        return []
    if isinstance(raw, str):
        deps = [raw]
    elif isinstance(raw, list):
        deps = [str(item) for item in raw]
    else:
        raise Refused(f"job {job_id} has needs: {raw!r}, which is neither a string nor a list")
    for dep in deps:
        if dep not in all_jobs:
            raise Refused(f"job {job_id} needs unknown job {dep}")
    return deps


def jobs_in_order(jobs):
    """Topological order of `jobs` by `needs:`, breaking ties by document order."""
    deps = {job_id: job_needs(job, job_id, jobs) for job_id, job in jobs.items()}
    order, done, remaining = [], set(), list(jobs.keys())
    while remaining:
        progressed = False
        for job_id in list(remaining):
            if all(dep in done for dep in deps[job_id]):
                order.append(job_id)
                done.add(job_id)
                remaining.remove(job_id)
                progressed = True
                break
        if not progressed:
            raise Refused(f"jobs have a needs cycle involving {', '.join(remaining)}")
    return order, deps


def jobs_started(document, context, changes_ran, changes_result, changes_outputs):
    """Evaluate every top-level job in `needs:` order and return the ids of the jobs that start."""
    jobs = document.get("jobs") or {}
    order, deps = jobs_in_order(jobs)
    closures = {}
    for job_id in order:
        closure = set(deps[job_id])
        for dep in deps[job_id]:
            closure.update(closures[dep])
        closures[job_id] = closure
    results = {}
    started = []
    for job_id in order:
        job = jobs[job_id] or {}
        if job_id == "changes":
            if changes_ran:
                results["changes"] = changes_result
                started.append("changes")
            else:
                results["changes"] = "skipped"
            continue
        need_ids = deps[job_id]
        needs_ctx = {}
        for dep in need_ids:
            needs_ctx[dep] = {
                "result": results[dep],
                "outputs": changes_outputs if (dep == "changes" and changes_ran) else {},
            }
        need_results = [results[dep] for dep in need_ids]
        job_status = {
            "always": True,
            "cancelled": False,
            "success": all(r == "success" for r in need_results),
            "failure": any(results[anc] == "failure" for anc in closures[job_id]),
        }
        evaluator = Evaluator(dict(context, needs=needs_ctx), job_status)
        if runs(job, evaluator, f"job {job_id}"):
            results[job_id] = "success"
            started.append(job_id)
        else:
            results[job_id] = "skipped"
    return started


# The status functions GitHub reads in a job's `if:`: one that calls none of them holds an implied
# success(), and this reader models none of them.
STATUS_FUNCTION = re.compile(r"\b(?:success|always|failure|cancelled)\s*\(", re.I)


def job_runs(document, job_id, outputs, context, result):
    """Whether a top-level job of the workflow runs (--job-if): its `if:` read by runs() over the
    contexts GitHub hands a job's `if:` - the `github` context, the workflow_dispatch inputs and
    needs.changes, its `outputs` and its `result` - and GitHub's implied success(), which a job's
    `if:` that calls no status function holds: the job runs only when every job it needs succeeded.
    The one result this reader holds is the changes job's, so a job that needs another is refused,
    and so is an `if:` that calls a status function."""
    job = (document.get("jobs") or {}).get(job_id)
    if not isinstance(job, dict):
        raise Refused(f"the workflow has no job {job_id}")
    needs = job.get("needs") or []
    needs = [str(need) for need in ([needs] if isinstance(needs, str) else needs)]
    others = [need for need in needs if need != "changes"]
    if others:
        raise Refused(f"it needs {', '.join(others)}, whose results this reader does not hold")
    status = STATUS_FUNCTION.search(str(job.get("if", "")))
    if status:
        raise Refused(f"its if: calls {status.group(0).rstrip('( ')}(), a status function this reader does not model")
    needed = {"changes": {"result": result, "outputs": outputs}} if needs else {}
    evaluator = Evaluator({"github": context["github"], "inputs": context["inputs"], "needs": needed})
    return runs(job, evaluator, f"job {job_id}") and (not needs or result == "success")


def held_back(outputs):
    """The outputs of the changes job that a pull request holds back: the slow suites' and the two
    browser previews'. `outputs` are the job's outputs as ci.yaml reads them
    (workflow_paths.router's), in the file its changes job calls. Each carries the bare
    `github.event_name != 'pull_request'` hold term, found in its text rather than by evaluating it,
    so a broken term elsewhere in the expression cannot drop it from the list. --held-back prints
    them, and lane-verdicts.py reads them."""
    return [name for name, expression in outputs.items()
            if "github.event_name != 'pull_request'" in str(expression)]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("workflow")
    parser.add_argument("--event")
    parser.add_argument("--filters")
    parser.add_argument("--ref")
    parser.add_argument("--sha", default="1" * 40)
    parser.add_argument("--checkout-sha")
    parser.add_argument("--run-id", default="1" * 11)
    parser.add_argument("--run-attempt", default="1")
    parser.add_argument("--draft", action="store_true")
    parser.add_argument("--base", default="3" * 40)
    parser.add_argument("--pull-base")
    parser.add_argument("--group-base")
    parser.add_argument("--producers")
    parser.add_argument("--pulls")
    parser.add_argument("--pull")
    parser.add_argument("--pulls-fail", action="store_true")
    parser.add_argument("--pull-fail", action="store_true")
    parser.add_argument("--gh-log")
    parser.add_argument("--input", action="append", default=[])
    parser.add_argument("--held-back", action="store_true")
    parser.add_argument("--filter-step", action="store_true")
    parser.add_argument("--generate-step", action="store_true")
    parser.add_argument("--concurrency", action="store_true")
    parser.add_argument("--job")
    parser.add_argument("--run-name", action="store_true")
    parser.add_argument("--jobs", action="store_true")
    parser.add_argument("--label", action="append", default=[])
    parser.add_argument("--verdict", action="append", default=[])
    parser.add_argument("--verdicts", default="true", choices=["true", "false"])
    parser.add_argument("--steps")
    parser.add_argument("--all-steps")
    parser.add_argument("--changes-result", default=None)
    parser.add_argument("--job-if")
    parser.add_argument("--step-outputs", action="append", default=[])
    parser.add_argument("--step-env")
    parser.add_argument("--step-limits", action="store_true")
    parser.add_argument("--fail-step")
    parser.add_argument("--kept-outputs")
    parser.add_argument("--no-outputs", action="store_true")
    args = parser.parse_args()
    document = load_yaml(args.workflow)
    # The changes job as ci.yaml reads it: the job of the file its caller calls, with that file's
    # path, or the job itself where ci.yaml holds its steps.
    try:
        changes = router(args.workflow, load=load_yaml)
    except RouterUnreadable as refusal:
        print(f"ci_router_outputs: {refusal}", file=sys.stderr)
        return 2
    caller = (document.get("jobs") or {}).get("changes") or {}
    called = changes.path != Path(args.workflow)
    outputs = changes.outputs
    if args.held_back:
        for name in held_back(outputs):
            print(name)
        return 0
    if args.job and not args.concurrency:
        print("ci_router_outputs: --job requires --concurrency", file=sys.stderr)
        return 2
    if args.fail_step and args.changes_result is not None:
        print("ci_router_outputs: --fail-step cannot be used beside --changes-result", file=sys.stderr)
        return 2
    if args.kept_outputs is not None and not args.fail_step:
        print("ci_router_outputs: --kept-outputs requires --fail-step", file=sys.stderr)
        return 2
    if args.no_outputs and args.fail_step:
        print("ci_router_outputs: --no-outputs cannot be used beside --fail-step", file=sys.stderr)
        return 2
    if args.no_outputs and args.step_limits:
        print("ci_router_outputs: --step-limits cannot be used beside --no-outputs", file=sys.stderr)
        return 2
    kept_outputs = None
    if args.kept_outputs is not None:
        if args.kept_outputs == "none":
            kept_outputs = set()
        else:
            parts = [part.strip() for part in args.kept_outputs.split(",")]
            if not parts or any(not part for part in parts):
                print(f"ci_router_outputs: --kept-outputs {args.kept_outputs!r} is no comma-separated list of names or 'none'", file=sys.stderr)
                return 2
            kept_outputs = set(parts)
    changes_result = "failure" if args.fail_step else (args.changes_result or "success")
    needs_filters = not ((args.concurrency and not args.job) or args.run_name)
    if not args.event or (needs_filters and not args.filters):
        parser.error("--event is required, and --filters too unless --held-back, --run-name or --concurrency "
                     "without --job is given")
    filter_outputs = {}
    if args.filters:
        filters = load_yaml(args.filters)
        verdicts = {name: args.verdicts for name in filters}
        for pair in args.verdict:
            name, _, value = pair.partition("=")
            if name not in verdicts:
                print(f"ci_router_outputs: --verdict {pair} names no filter of {args.filters}", file=sys.stderr)
                return 2
            verdicts[name] = value
        # The action's own list of the filters that matched, which it writes only while no filter has
        # its name; JSON.stringify writes it without spaces.
        filter_outputs = dict(verdicts)
        if "changes" not in filters:
            filter_outputs["changes"] = json.dumps([name for name, value in verdicts.items() if value == "true"],
                                                   separators=(",", ":"))
    job = changes.job
    # Every step of the changes job that has an id, its outputs empty until a step writes one.
    ids = {str(step["id"]) for step in job.get("steps") or [] if isinstance(step, dict) and step.get("id")}
    given = {}
    for pair in args.step_outputs:
        step_id, _, path = pair.partition("=")
        if step_id not in ids:
            print(f"ci_router_outputs: --step-outputs {pair} names no step of the changes job", file=sys.stderr)
            return 2
        with open(path, "r", encoding="utf-8", newline="") as handle:
            raw_given = handle.read()
        try:
            given[step_id] = parse_github_output(raw_given, f"--step-outputs {pair}")
        except Refused as refusal:
            print(f"ci_router_outputs: {refusal}", file=sys.stderr)
            return 2
    # The stand-in gh's own variables (testdata/ci-scope/gh) in this process's environment reach it
    # too, CI_SCOPE_GH_EXPECT_HEAD among them; the flags below set or override the rest.
    gh_env = {name: value for name, value in os.environ.items() if name.startswith("CI_SCOPE_GH_")}
    if args.pulls:
        gh_env["CI_SCOPE_GH_PULLS"] = str(Path(args.pulls).resolve())
    if args.pull:
        gh_env["CI_SCOPE_GH_PULL"] = str(Path(args.pull).resolve())
    if args.pulls_fail:
        gh_env["CI_SCOPE_GH_PULLS_FAIL"] = "1"
    if args.pull_fail:
        gh_env["CI_SCOPE_GH_PULL_FAIL"] = "1"
    if args.gh_log:
        gh_env["CI_SCOPE_GH_LOG"] = str(Path(args.gh_log).resolve())
    run_root = RunRoot(args.workflow, args.producers, args.checkout_sha or args.sha, gh_env,
                       called=changes.path if called else None)
    # A review's event carries the pull request it reviews, and its run checks out that pull
    # request's merge ref, as a pull request's own run does.
    pull_request = args.event in ("pull_request", "pull_request_review")
    ref = args.ref or ("refs/pull/1/merge" if pull_request else
                       {"merge_group": f"refs/heads/gh-readonly-queue/main/pr-1-{args.sha}"}.get(args.event, "refs/heads/main"))
    try:
        context = {
            "runner": {"temp": "/home/runner/work/_temp"},
            "github": {"event_name": args.event, "ref": ref, "sha": args.sha, "run_id": args.run_id,
                       "run_attempt": str(args.run_attempt), "token": "stand-in-token",
                       "repository": REPOSITORY, "repository_owner": REPOSITORY_OWNER,
                       "event": {"pull_request": {"number": 1 if pull_request else None,
                                                  "draft": args.draft if pull_request else None,
                                                  "labels": [{"name": label} for label in args.label],
                                                 "base": {"sha": (args.pull_base or args.base) if pull_request else None},
                                                 "head": {"repo": {"full_name": REPOSITORY if pull_request else ""}}},
                                 "merge_group": {"base_sha": (args.group_base or args.base) if args.event == "merge_group" else None}}},
            "inputs": dispatch_inputs(document, args.event, args.input),
            "steps": {step_id: {"outputs": {}, "outcome": None} for step_id in ids},
        }
        evaluator = Evaluator(context)
        if args.concurrency and not args.job:
            print_concurrency(document, evaluator)
            return 0
        if args.run_name:
            run_name = document.get("run-name")
            print(text_of(interpolate(run_name, evaluator)) if run_name is not None else "")
            return 0
        # The context the changes job's steps run in: under a call, the inputs of the file it calls,
        # the caller's `with:` evaluated in ci.yaml's own context (where no step has run), and
        # ci.yaml's context otherwise. A called job runs only where its own `if:` holds.
        job_context = context
        if called:
            passed, _ = passed_inputs(caller, load_yaml(changes.path), Evaluator(dict(context, steps={})))
            job_context = dict(context, inputs=passed)
        changes_ran = runs(caller, Evaluator(context, PASSING), "job changes") if args.jobs else True
        if called and changes_ran and not runs(job, Evaluator(job_context, PASSING),
                                               f"job changes of {changes.path.name}"):
            raise Refused(f"job changes of {changes.path.name} is skipped under ci.yaml's call of it, its if: "
                          f"false with the inputs the call hands it, so no step of it runs, which this reader "
                          f"does not model")
        if args.no_outputs or not changes_ran:
            started = []
        else:
            started = run_steps(job, job_context, filter_outputs, args.base, given, run_root,
                                fail_step=args.fail_step, kept_outputs=kept_outputs)
        if args.filter_step:
            step, at_start, ran = started_step(started, lambda s: s.get("id") == "filter", "step of id filter")
            with_ = step.get("with") or {}
            print(f"runs={text_of(ran)}")
            for key in ("base", "ref", "filters"):
                print(f"{key}={text_of(interpolate(with_.get(key, ''), Evaluator(at_start)))}")
            return 0
        if args.generate_step:
            env = step_env(started, lambda s: "ci-filters-generate.sh" in str(s.get("run", "")),
                           "step that runs ci-filters-generate.sh")
            print(f"filters-base={env.get('CI_FILTERS_BASE', '')}")
            return 0
        if args.step_env:
            print(json.dumps(step_env(started, lambda s: s.get("name") == args.step_env, f"step named {args.step_env!r}")))
            return 0
        if args.step_limits:
            for line in step_limits(job, job_context, started):
                print(line)
            return 0
    except Refused as refusal:
        print(f"ci_router_outputs: {refusal}", file=sys.stderr)
        return 2
    finally:
        run_root.close()
    # needs.changes.outputs: each output ci.yaml reads, evaluated where the job's steps ran, over
    # what they wrote. A call hands on each output its file declares, one no step wrote as empty.
    values = {}
    if not args.no_outputs and changes_ran:
        for name, expression in (outputs or {}).items():
            text = expression_of(expression)
            if text is None:
                print(f"ci_router_outputs: output {name} is no expression: {str(expression).strip()}", file=sys.stderr)
                return 2
            try:
                values[name] = text_of(Evaluator(job_context).evaluate(text))
            except Refused as refusal:
                print(f"ci_router_outputs: output {name}: {refusal}", file=sys.stderr)
                return 2
    if args.concurrency and args.job:
        try:
            print_concurrency(document, evaluator)
            for called_id, group, cip in called_concurrencies(
                    args.workflow, document, args.job, values, context, changes_result):
                print(f"job.{called_id}.group={group}")
                print(f"job.{called_id}.cancel-in-progress={text_of(cip)}")
        except Refused as refusal:
            print(f"ci_router_outputs: --concurrency --job {args.job}: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.jobs:
        try:
            for job_id in jobs_started(document, context, changes_ran, changes_result, values):
                print(job_id)
        except Refused as refusal:
            print(f"ci_router_outputs: --jobs: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.steps:
        try:
            for name, ran in steps_of(args.workflow, document, args.steps, values, context, changes_result):
                print(f"{name}={'true' if ran else 'false'}")
        except Refused as refusal:
            print(f"ci_router_outputs: --steps {args.steps}: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.all_steps:
        try:
            for name, ran in all_steps_of(args.workflow, document, args.all_steps, values, context, changes_result):
                print(f"{name}={'true' if ran else 'false'}")
        except Refused as refusal:
            print(f"ci_router_outputs: --all-steps {args.all_steps}: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.job_if:
        try:
            print(f"runs={text_of(job_runs(document, args.job_if, values, context, changes_result))}")
        except Refused as refusal:
            print(f"ci_router_outputs: --job-if {args.job_if}: {refusal}", file=sys.stderr)
            return 2
        return 0
    for name, value in values.items():
        print(f"{name}={value}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
