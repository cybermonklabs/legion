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
from the changes job; for a job that calls no workflow, --steps reads the job's own `if:` and each
of its steps. With --jobs it evaluates every top-level job of the workflow in `needs:`
order and prints the id of each job that starts; with --job-if whether one job of the workflow
runs: the harness holds the worker-image job to running on a merge group's first attempt, and on
the queue's replacement of one, alone, whose paths reach its build, and ci-ok's verdict on each
run to that job's result; with --run-name it evaluates the workflow's
`run-name`; with --concurrency the top-level group of any workflow file, `tests-closed.yaml`'s
among them; with --caller <job> and --step-env or --step-if one step of the workflow that job calls;
and with --step-limits it prints the changes job's timeout, each of its steps that runs with that
step's own, and their sum
(.github/ci-notes/ci-job-changes.md#the-changes-jobs-timeout-below-the-sum-of-its-steps-own).

It reads the expressions themselves rather than a copy of them, so a change to an output's text
is what the harness tests. It reads the `changes` job as ci.yaml reads it (workflow_paths.router):
the job of the workflow file that ci.yaml's changes job calls for its steps, as GitHub runs a
called job.
That job's own `if:` must hold under the call before a step runs, and is refused otherwise; its
`inputs` are the caller's `with:`, evaluated in ci.yaml's context; and `needs.changes.outputs` are
its outputs under the names the file's `workflow_call` outputs hand them on, which router holds to
exactly `${{ jobs.changes.outputs.<name> }}`. A call hands on every output it declares, one no step
wrote as empty, and keeps the outputs written before a step that failed or ran out of time, with
the plain job's result, as a probe that ran a call beside a plain job measured, so a fault of a step
reaches ci.yaml's jobs as it did when the steps stood in ci.yaml.
--jobs reads the caller's own `if:` as ci.yaml holds it; a ci.yaml that holds the job's steps
itself is read as it stands. It runs the job's steps in order the way the runner would:
a step's `if:`, `env:` and `with:` are evaluated when it starts, over the outputs of the steps
before it alone, a step whose `if:` is false is skipped and its outputs read as null, a `run:`
step that carries an `id` runs in bash inside a run root built once per invocation (this script's
own `.github/scripts`, the workflow under test as `.github/workflows/ci.yaml`, a producers file
at `.github/wait-in-place-producers.yaml`, a detached-HEAD `.git` at `--checkout-sha`, the event's
payload at `_event.json`, and the stand-in `gh` testdata/ci-replacement/gh first on `PATH`, which
hands every call it does not answer to testdata/ci-scope/gh) with its `env:` and GITHUB_EVENT_NAME,
GITHUB_EVENT_PATH, GITHUB_REF, GITHUB_REF_NAME, GITHUB_SHA, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT,
GITHUB_ACTOR, GITHUB_TRIGGERING_ACTOR, GITHUB_REPOSITORY, GITHUB_REPOSITORY_OWNER, RUNNER_TEMP and
GITHUB_OUTPUT set, and its outputs are what it wrote there in either `name=value` or `name<<DELIM`
form. The payload holds what the expressions read of the event: on a workflow_dispatch `inputs`
(every declared input, as `github.event.inputs` gives it) and `ref`, on a pull request `number`
and `pull_request`, on a merge group `merge_group` (`base_sha`, `head_sha`, `head_ref`), and
`repository` on every event. Three steps it models
instead of running: the `filter` step's outputs are the verdicts given and the list below, or
under --history the verdicts the Git history gives; the
`base` step's `sha` is the --base given, since that step fetches main's history to find it; and
the `generate` step writes nothing, as ci-filters-generate.sh writes to its outputs only when it
falls open (--step-outputs gives what it wrote then). One reader, runs(), decides whether each
job and step runs, here, under --jobs, under --job-if, under --steps, under --step-if and under
--step-limits. It evaluates the subset of GitHub's expression language those use:
string, boolean, number and null literals; the contexts `github.event_name`, `github.ref`,
`github.sha`, `github.run_id`, `github.run_attempt`, `github.token`, `github.repository`,
`github.repository_owner`, `github.event.pull_request.number`, `github.event.pull_request.draft`,
`github.event.pull_request.labels.*.name`, `github.event.pull_request.base.sha`,
`github.event.pull_request.head.sha` (--pull-head), `github.event.merge_group.base_sha` (--base),
`github.event.merge_group.head_sha` (--sha) and `github.event.merge_group.head_ref` (the ref), each
null on any other event, `github.event.inputs.<name>` (a declared workflow_dispatch input as text,
a boolean as 'true' or 'false'; null on any other event), `runner.temp` (the
runner's temporary directory, /home/runner/work/_temp, which the generation step's env names the
directory of its base's cached filters in), `inputs.<name>` (a
workflow_dispatch input this workflow declares, in the changes job's steps an input of the file it
calls, and under --steps an input of the called workflow), `steps.<id>.outputs.<name>`,
`steps.<id>.outputs` and `steps.<id>.outcome`, and under
--jobs and --steps
`needs.<job>.result`, `needs.<job>.outputs.<name>` and `needs.<job>`, and under --job-if
`needs.changes.result`, `needs.changes.outputs.<name>` and `needs.changes`; a property read as
`a.b['c']` is the read `a.b.c`, and a property of a value a call or parentheses gave
(`fromJSON(x).name`, `fromJSON(x)[0]`) is found as GitHub finds one, null where the value holds
none; `!`, `==`, `!=`, `&&`,
`||` and parentheses; the functions `contains`, `toJSON`, `fromJSON` and `format`; and in job and
step `if:`
conditions the status functions `always()`, `cancelled()`, `success()` and `failure()`, with
GitHub's implicit `success()` when an `if:` holds no status function. `&&` and `||` yield
an operand, as GitHub's do (a non-empty string such as 'false' is truthy), `==` and `!=` compare
strings without regard to case, `contains` of an array asks whether an element equals the item,
and `contains` of a string whether it holds the item, without regard to case. `fromJSON` reads its
text as JSON and refuses text that is none, as GitHub fails the expression. `format` is
GitHub's: in its first argument `{0}` is the argument after it written as text, `{1}` the one
after that and so on, `{{` and `}}` are a brace each, and any other brace, or a number past the
arguments given, is refused.
`fromJSON` reads JSON back into an expression value, whose object properties may be read by a dot
or a literal string index. The whole `github.event.inputs` object is modelled for that round trip:
it preserves payload values while letting a workflow read an input it does not declare.
The paths-filter step's `changes` output is the JSON array, without spaces as JSON.stringify writes it, of every
filter whose verdict is 'true', in the filters file's order, while no filter is named `changes`.
An output a step of the changes job did not write, or a `needs.<job>.outputs.<name>` that job did
not publish, is empty, as GitHub reads one. Anything else, an unknown function or a context it does
not model, is refused by name with exit 2, never read as false.

Usage: ci_router_outputs.py <workflow> --filters <file> --event <name> [--ref <ref>] [--sha <sha>]
  [--checkout-sha <sha>] [--run-id <id>] [--run-attempt <n>] [--actor <login>]
  [--triggering-actor <login>] [--draft] [--base <sha>] [--pull-base <sha>] [--pull-head <sha>]
  [--producers <file>] [--pulls <file>] [--pull <file>] [--pulls-fail] [--pull-fail]
  [--replaced-run <file>] [--replaced-run-fail] [--replaced-jobs <file>] [--replaced-jobs-fail]
  [--work-record <file>] [--work-record-fail] [--pull-request-runs <dir>] [--classifier <file>]
  [--gh-log <file>] [--input <name>=<value>]... [--label <name>]...
  [--verdict <filter>=<value>]... [--verdicts <true|false>] [--history <repository>]
  [--step-outputs <id>=<file>]...
  [--fail-step <step> [--kept-outputs <names|none>]] [--no-outputs] [--changes-result <result>]
  [--filter-step | --generate-step | --concurrency | --run-name | --step-env <step name>
   | --step-if <step name> | --steps <job> | --all-steps <job> | --jobs | --job-if <job>
   | --step-limits] [--job <id>]
  [--caller <job>]
       ci_router_outputs.py <workflow> --held-back
Prints `<output>=<value>` for each output of the `changes` job ci.yaml reads, in the order of the
job's own outputs. --filters is
the changes job's filters, which it computes when it runs (.github/scripts/ci-filters-generate.sh)
and no file of the repository holds; the filter names are its keys. --verdicts sets every filter's
verdict (default true); --verdict overrides one. --history <repository> computes the verdicts
instead, refusing --verdict and --verdicts beside it: when the filter step starts, its `with:` is
evaluated, and the files `git diff --no-renames --name-only <base> <ref>` names in that
repository are matched against each filter's patterns of --filters by ci_filter_coverage.py's
PathsFilter under the step's predicate-quantifier, as dorny/paths-filter v4.0.3 finds them with
no API: on a merge group an empty `base` and `ref` are the event's base_sha and head_sha, an empty
`ref` is otherwise github.ref and an empty `base` main, each loses refs/heads/ or refs/tags/, and a
`base` that is no 40-character SHA is diffed from its merge base with the ref (`<base>...<ref>`);
a base of HEAD or equal to the ref, a pull-request event (where the action lists the pull
request's files through the API) and a filter that is no list of patterns are refused (the
History class says what it reads). --ref defaults to a pull request's merge ref (on
pull_request and pull_request_review, whose payload carries the pull request as well), the
queue's branch, or refs/heads/main for any other event; --sha to forty 1s; --run-id, the run's
`github.run_id`, to eleven 1s; --run-attempt, `github.run_attempt`, to 1; --actor sets a `run:`
step's GITHUB_ACTOR (default `stand-in-actor`, no actor any check accepts) and
--triggering-actor its GITHUB_TRIGGERING_ACTOR (default the actor, as on a run's first attempt);
neither is a context an expression may read; --draft sets
`github.event.pull_request.draft` to true (default false); --pull-head sets
`github.event.pull_request.head.sha` on a pull request (default forty 2s); --checkout-sha sets the
run root's detached `.git/HEAD` (default --sha). --producers names the file placed at
`.github/wait-in-place-producers.yaml` in the run root (default the file in the tree of <workflow>,
else this script's own repository's, else `{}`, as at f3f6e061, which has none). --pulls, --pull,
--pulls-fail, --pull-fail and --gh-log configure testdata/ci-scope/gh, behind the stand-in gh,
for `run:` steps: --pulls answers the open-pulls list (default `[]`), --pull a direct read of
`pulls/<n>`, --pulls-fail and --pull-fail fail that read as gh does on a refused one (the captured
404), and --gh-log appends the arguments of each call, one call a line, to <file>; a CI_SCOPE_GH_*
variable in this process's environment reaches that gh as well (its header lists them), and a
refused read costs no wait (GH_RETRY_SECONDS is 0 in a step's environment). The flags below
configure testdata/ci-replacement/gh itself (its header gives each route and how it answers),
each naming a file or directory whose path it resolves:
  --replaced-run <file>       a run object (`gh api repos/<o>/<r>/actions/runs/<id>`), answering
                              the read of the run whose id is its own `id`; another id reads 404
  --replaced-jobs <file>      a jobs file, one JSON array of job objects, answering every
                              `repos/<o>/<r>/actions/runs/<id>/jobs` read
  --work-record <file>        an artifacts list (`repos/<o>/<r>/actions/runs/<id>/artifacts`),
                              answered through the query's `name=`; the zip an artifact's
                              archive_download_url reads holds every file of the directory
                              `zip-<artifact id>` beside the list, and reads 404 without one
  --pull-request-runs <dir>   a case's answers about a pull request and its runs:
                              `pull-<k>.json` the k-th answered read of `pulls/<n>`;
                              `snapshot-<k>/<status>.json` the k-th answered runs list of a live
                              status (requested, queued, pending, waiting, in_progress);
                              `completed.json` the runs list of status completed; `head.json` a
                              runs list with no status (the runs at a head); `run-<id>.json`;
                              `jobs-<id>.json` (a jobs file); `cancel-<id>.http` the HTTP answer of
                              each force-cancel of run <id> (a force-cancel with no file exits 2);
                              `compare-<base>...<head>.json`; and beside any of them a `.refused`
                              file in place of the `.json` for a read refused at every attempt.
                              A refused read is not counted, so it stays refused; the counters live
                              in the run root's `_gh_state` (CI_RUNS_GH_STATE), fresh each call
  --replaced-run-fail, --replaced-jobs-fail, --work-record-fail
                              refuse every read of that kind as gh does on a refused one (the
                              captured 404), as --pulls-fail does
--classifier <file> makes the run root's `.github/scripts` a directory of links to this script's
own, where `ci-ok-replace.sh` is the stand-in classifier testdata/ci-replacement/ci-ok-replace.sh,
which answers `classify <jobs file> <job name>` from <file>, one JSON object of job name to class,
and exits 1 for a name it does not hold; CI_REPLACEMENT_CLASSIFY_LOG in this process's environment
reaches it. --base is the commit
the run is measured against, forty 3s by default: a merge group's base, or the commit the `base`
step finds - the first parent of a pull request's merge commit, the merge base with main on a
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
name, evaluated when it starts, and refuses a step that is skipped; --step-if prints `true` or
`false`, whether the changes job's step of that name runs. --caller <job>, a job of <workflow> that
calls a workflow of this repository, makes --step-env and --step-if read instead the step of that
name of the job of the called file that this caller runs, with the caller's `with:` evaluated over
the changes job's outputs as its inputs, as --steps reads that file; that job's earlier steps are
read as walk_steps says (each that runs passed and wrote no output), the caller's own `if:` is not
read (--jobs says whether it starts), and --caller is refused without one of the two, as is a step
no job of the file holds or two jobs the caller runs both hold. --concurrency prints the
workflow's concurrency `group` and `cancel-in-progress`, and `queue` where the workflow sets one,
for any workflow file (one with no changes job needs no --filters); with `--job <id>` it also
prints `job.<called_id>.group`, `job.<called_id>.cancel-in-progress` and, where set,
`job.<called_id>.queue` for each job with a `concurrency:` of its own in the workflow `<id>` calls;
a `concurrency:` that is a string is a group that never cancels. --run-name prints the workflow's
`run-name` evaluated (empty when it has none). --step-limits prints
`job changes: timeout-minutes=<n>` with the job's JOB_TIMEOUT_MINUTES beside it, both evaluated
before any step starts; then `step <label>: timeout-minutes=<n>` for each step of the changes job
that runs, in order, with its STEP_TIMEOUT_MINUTES beside it where it sets one, both evaluated when
the step starts (its label is its id, else its name, else the action it uses without its ref, else
its `run:`'s first line); then `sum=<n>`, those steps' timeout-minutes added up. A step its `if:`
skips takes no time, so it is neither printed nor counted. The job, or a step that runs, with no
timeout-minutes, or one that evaluates to no number, is refused, and so is --step-limits beside
--no-outputs. --steps <job> prints instead, for the workflow that
job of <workflow> calls, `job <id>=<true|false>` for each called job whose `if:` reads an input the
caller fills from the changes job and `<step>=<true|false>` for each step of a running called job
whose `if:` reads such an input, with that job's `with:` evaluated over those outputs and
needs.changes.result (default success). For a <job> that calls no workflow, --steps prints
`job <job>=<true|false>`, its own `if:` read as --jobs reads it (each needed job's result as --jobs
gives it, success where it starts and skipped where it does not), then every step of it in order
as `<step>=<true|false>`, each named as --all-steps names it: the steps of changes as this script
ran them, any other job's on the course on which each step before it that ran passed and wrote no
output, and none in a job that does not run. --all-steps <job> prints, for <job> and each job of
the workflow it calls that the caller runs, one row per step, literal matrix combination, course
(passing, failed, cancelled) and assignment of each free read (`steps.<id>.outcome`,
`.conclusion` and `.outputs.<name>`, `needs.<job>.result` and `.outputs.<name>`, `vars.<name>`,
`job.<name>`), as `<called job>[<matrix values>]/<step>[<assignment>]=true|false`, with each
job's own `if:` among the rows (`<called job>/<job>[<assignment>]=true|false`), an inline job's
as well, read with each needed job's result and outputs as --jobs gives them rather than as free
reads, and no step of a job whose `if:` is false in every row. --jobs evaluates every top-level
job of <workflow> in `needs:` order (with `failure()` read over the job's whole `needs:` closure)
and prints the id of each job that starts, one per line. --job-if <job> prints instead
`runs=<true|false>`: whether that job of <workflow> runs, its `if:` read as GitHub reads a job's,
over the `github` context above, the workflow_dispatch inputs and needs.changes, its outputs and
needs.changes.result (default success). An `if:` that calls no status function holds GitHub's
implied success(), so the job runs only when every job it needs succeeded; a job that needs any
job but changes, whose result this reader does not hold, and an `if:` that calls a status
function, which it does not model, are refused. --held-back prints, one per line, the
outputs a pull request holds back, the slow suites' and the two browser subsets', which start only
on a request naming them (eighteen). It finds each by the bare
`github.event_name != 'pull_request'` hold term in its expression's text, rather than by evaluating
it, so a broken term cannot drop one from that list.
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
from ci_ok_classes import classes  # noqa: E402
from workflow_paths import RouterUnreadable, router  # noqa: E402

# The stand-in gh and the stand-in classifier the run root puts in place of GitHub and of
# INFRA-7845's ci-ok-replace.sh (testdata/ci-replacement/README.md says what each answers).
STAND_INS = SCRIPT_DIR / "testdata" / "ci-replacement"

TOKEN = re.compile(r"""\s*(?:
    (?P<string>'(?:[^']|'')*')
  | (?P<number>-?\d+(?:\.\d+)?)
  | (?P<op>==|!=|&&|\|\||!|\(|\)|,)
  | (?P<index>\[\s*(?:'(?:[^']|'')*'|\d+|\*)\s*\])
  | (?P<prop>\.(?:\*|[A-Za-z_][A-Za-z0-9_-]*))
  | (?P<name>[A-Za-z_][A-Za-z0-9_-]*(?:\.(?:\*|[A-Za-z_][A-Za-z0-9_-]*))*)
)""", re.X)
# An index of a context by a quoted name, which reads as the property of that name, and the one
# context an index may read here: an input of a workflow_dispatch event's payload.
INDEX = re.compile(r"\['([^']*)'\]")
PAYLOAD_INPUT = re.compile(r"github\.event\.inputs\.[A-Za-z0-9_-]+", re.I)
# What `github.token` reads as: no evaluation here holds a token, and a reader of a step's env
# compares this text, never a secret.
TOKEN_PLACEHOLDER = "<github.token>"
# A JSON number, which a string must spell whole to equal a number (or null, or a boolean).
JSON_NUMBER = re.compile(r"-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?")


class Refused(Exception):
    pass


# The contexts an expression may read, whole: the event's name, the run's ref, commit and id, the
# run attempt, token, repository and repository owner, the pull request's number, draft flag, label
# names, base commit and head commit, the merge group's base commit, head commit and head ref, a
# workflow_dispatch input as the event carries it (`github.event.inputs.<name>`, or
# `github.event.inputs['<name>']`, which reads the same), the runner's temporary directory, an
# input, and a step's outputs or one of them, or its outcome; and under --jobs, --job-if and
# --steps a needed job's result and outputs, which only those modes' contexts hold. A read of
# anything else, `github.event.pull_request` or `github.event` as a whole among them, is refused.
MODELLED = re.compile(r"github\.event_name|github\.ref|github\.sha|github\.run_id"
                      r"|github\.run_attempt|github\.token|github\.repository|github\.repository_owner"
                      r"|github\.event\.pull_request\.number|github\.event\.pull_request\.labels\.\*\.name"
                      r"|github\.event\.pull_request\.draft|github\.event\.pull_request\.head\.sha"
                      r"|github\.event\.pull_request\.base\.sha|github\.event\.merge_group\.base_sha"
                      r"|github\.event\.merge_group\.head_sha|github\.event\.merge_group\.head_ref"
                      r"|github\.event\.inputs(?:\.[A-Za-z0-9_-]+)?"
                      r"|runner\.temp|inputs\.[A-Za-z0-9_-]+|job\.check_run_id|matrix\.[A-Za-z0-9_-]+"
                      r"|steps\.[A-Za-z0-9_-]+\.outputs(?:\.[A-Za-z0-9_-]+)?|steps\.[A-Za-z0-9_-]+\.outcome"
                      r"|needs\.[A-Za-z0-9_-]+(?:\.result|\.outputs(?:\.[A-Za-z0-9_-]+)?)?", re.I)
MODELLED_ALL_STEPS = re.compile(
    MODELLED.pattern
    + r"|github\.event\.pull_request\.head\.repo\.full_name"
    + r"|steps\.[A-Za-z0-9_-]+\.conclusion"
    + r"|vars\.[A-Za-z0-9_-]+"
    + r"|job\.[A-Za-z0-9_-]+"
    + r"|matrix\.[A-Za-z0-9_-]+",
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


def type_of(value):
    """The type of an expression's value, as GitHub names its types."""
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "boolean"
    if isinstance(value, (int, float)):
        return "number"
    if isinstance(value, str):
        return "string"
    return "array" if isinstance(value, list) else "object"


def number(value):
    """A value as GitHub coerces it to a number to compare it with a value of another type: null
    0, a boolean 1 or 0, a string its JSON number (an empty one 0, any other NaN), and an array or
    an object NaN."""
    what = type_of(value)
    if what in ("null", "boolean", "number"):
        return float(value or 0)
    if what == "string":
        text = value.strip()
        if not text:
            return 0.0
        return float(text) if JSON_NUMBER.fullmatch(text) else math.nan
    return math.nan


def equal(a, b):
    """`==` as GitHub's expressions read it: two strings without regard to case, two values of
    one other type as they are (an array or an object only as the same one), and two values of
    different types as numbers, so null equals '' and false, and NaN equals nothing."""
    a_kind, b_kind = type_of(a), type_of(b)
    if a_kind == b_kind == "string":
        return a.lower() == b.lower()
    if a_kind == b_kind:
        return a is b if a_kind in ("array", "object") else a == b
    return number(a) == number(b)


def property_key(value, part):
    """The key of the dictionary `value` that names the property `part`, found in any case as
    GitHub's context dictionaries find one, or None."""
    return next((key for key in value if str(key).lower() == part.lower()), None)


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
            return self.property_of(inner)
        if kind == "string":
            return value[1:-1].replace("''", "'")
        if kind == "number":
            return float(value)
        if kind == "name":
            if value in ("true", "false"):
                return value == "true"
            if value == "null":
                return None
            if "[" in value:
                # `github.event.inputs['replaces-run']` is `github.event.inputs.replaces-run`; an
                # input's name holds no dot, so the read keeps one path.
                indexed, value = value, INDEX.sub(lambda m: "." + m.group(1), value)
                if not PAYLOAD_INPUT.fullmatch(value):
                    raise Refused(f"{indexed} indexes a context, which only github.event.inputs['<name>'] does here")
            if self.peek() == "(":
                return self.property_of(self.call(value))
            # `a.b['c']` and `a.b.c` are one read, checked and looked up as `a.b.c`.
            parts = value.split(".") + self.postfix()
            path = ".".join(parts)
            if not self.modelled.fullmatch(path):
                raise Refused(f"context {path} is outside the modelled contexts")
            return self.lookup_parts(parts, path)
        raise Refused(f"cannot read {value!r} here")

    def postfix(self):
        """The property names of the `.name` and `['name']` (or `[0]`) accesses that follow."""
        parts = []
        while self.at < len(self.items) and self.items[self.at][0] in ("prop", "index"):
            kind, value = self.take()
            if kind == "prop":
                parts.append(value[1:])
            else:
                inner = value[1:-1].strip()
                parts.append(inner[1:-1].replace("''", "'") if inner.startswith("'") else inner)
        return parts

    def property_of(self, value):
        """A value a call or parentheses gave, with the property accesses after it applied as GitHub
        applies them: a property is found in any case, an element by its index, and a property of
        null, or one an object does not hold, is null."""
        for part in self.postfix():
            if part == "*":
                raise Refused("a `*` filter after a call or parentheses is not modelled")
            if isinstance(value, dict):
                value = next((v for k, v in value.items() if str(k).lower() == part.lower()), None)
            elif isinstance(value, list) and part.isdigit():
                value = value[int(part)] if int(part) < len(value) else None
            else:
                value = None
        return value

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
        if function == "fromjson" and len(args) == 1:
            # GitHub fails the expression on text that is no JSON, so this refuses it.
            try:
                return json.loads(text_of(args[0]))
            except json.JSONDecodeError as error:
                raise Refused(f"fromJSON of {text_of(args[0])!r} is no JSON: {error}") from None
        if function == "format":
            return formatted(args[0], args[1:])
        if function == "startswith" and len(args) == 2:
            # Each argument written as text, as GitHub casts them, and compared without regard to case.
            if any(type_of(arg) in ("array", "object") for arg in args):
                raise Refused(f"startsWith of an {' and an '.join(type_of(arg) for arg in args)} is not modelled")
            return text_of(args[0]).lower().startswith(text_of(args[1]).lower())
        raise Refused(f"function {function} with {len(args)} arguments is not modelled")

    def lookup(self, path):
        return self.lookup_parts(path.split("."), path)

    def lookup_parts(self, parts, path):
        value = self.context
        for at, part in enumerate(parts):
            if part == "*":
                if not isinstance(value, list):
                    raise Refused(f"{'.'.join(parts[:at])} is no array in {path}")
                rest = parts[at + 1:]
                return [Evaluator(element, self.status, self.modelled).lookup_parts(rest, path) if rest else element
                        for element in value]
            # A property of null is null, as GitHub reads one: `github.event.inputs.<name>` on any
            # event but workflow_dispatch, whose payload carries no inputs.
            if isinstance(value, Skipped) or value is None:
                return None
            # A property is found in any case, as GitHub's context dictionaries find it.
            key = property_key(value, part) if isinstance(value, dict) else None
            if key is None:
                # An output a step never wrote, or a needed job never published, reads as empty, as
                # GitHub reads one.
                if at == 3 and len(parts) == 4 and parts[0].lower() in ("steps", "needs") and parts[2].lower() == "outputs":
                    return ""
                # An input the event's payload does not carry reads as null, as GitHub reads a
                # property an object does not hold: every input on an event that is no dispatch.
                if at == 3 and len(parts) == 4 and [part.lower() for part in parts[:3]] == ["github", "event", "inputs"]:
                    return None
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
    `.github/scripts`, the workflow at `.github/workflows/ci.yaml`, the producers file at
    `.github/wait-in-place-producers.yaml`, a detached-HEAD `.git`, `_temp` for RUNNER_TEMP, the
    event's payload at `_event.json` for GITHUB_EVENT_PATH, an empty `_gh_state` for the stand-in
    gh's read counters (CI_RUNS_GH_STATE), and the stand-in `_bin/gh`
    (testdata/ci-replacement/gh, which hands what it does not answer to testdata/ci-scope/gh) first
    on PATH. With `classifier`, `.github/scripts` is a directory of links to each entry of this
    script's own directory, but `ci-ok-replace.sh`, which links to the stand-in classifier
    testdata/ci-replacement/ci-ok-replace.sh. Built at most once per invocation."""

    def __init__(self, workflow, producers, checkout_sha, gh_env, runner_env, event_payload, classifier=False, called=None):
        self.workflow = Path(workflow).resolve()
        self.called = Path(called).resolve() if called else None
        self.producers = Path(producers).resolve() if producers else None
        self.checkout_sha = checkout_sha
        self.gh_env = gh_env
        self.runner_env = runner_env
        self.event_payload = event_payload
        self.classifier = classifier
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
        if self.classifier:
            scripts_dir = github_dir / "scripts"
            scripts_dir.mkdir()
            for entry in SCRIPT_DIR.iterdir():
                if entry.name != "ci-ok-replace.sh":
                    os.symlink(entry, scripts_dir / entry.name)
            os.symlink(STAND_INS / "ci-ok-replace.sh", scripts_dir / "ci-ok-replace.sh")
        else:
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
        (root / "_event.json").write_text(json.dumps(self.event_payload, indent=2) + "\n", encoding="utf-8")
        (root / "_gh_state").mkdir()
        bin_dir = root / "_bin"
        bin_dir.mkdir()
        stand_in_gh = STAND_INS / "gh"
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
        "GITHUB_EVENT_PATH": str(root / "_event.json"),
        "GITHUB_REF": github["ref"],
        "GITHUB_REF_NAME": ref_name_of(github["ref"]),
        "GITHUB_SHA": github["sha"],
        "GITHUB_RUN_ID": github["run_id"],
        "GITHUB_RUN_ATTEMPT": github["run_attempt"],
        "GITHUB_REPOSITORY": github["repository"],
        "GITHUB_REPOSITORY_OWNER": github["repository_owner"],
        "RUNNER_TEMP": str(temp_dir),
        "TMPDIR": os.environ.get("TMPDIR", str(temp_dir)),
        "GH_RETRY_SECONDS": os.environ.get("GH_RETRY_SECONDS", "0"),
        "CI_RUNS_GH_STATE": str(root / "_gh_state"),
        **run_root.runner_env,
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


def filter_outputs_of(verdicts):
    """The paths-filter step's outputs for these verdicts: each filter's verdict, and the action's own
    list of the filters that matched, which it writes only while no filter has its name;
    JSON.stringify writes it without spaces."""
    outputs = dict(verdicts)
    if "changes" not in verdicts:
        outputs["changes"] = json.dumps([name for name, value in verdicts.items() if value == "true"],
                                        separators=(",", ":"))
    return outputs


# dorny/paths-filter's git.isGitSha, and the events on which it reads a pull request's files through
# the API (src/main.ts, getChangedFiles, at the pinned ceb8a2b8).
GIT_SHA = re.compile(r"[a-z0-9]{40}")
PULL_REQUEST_EVENTS = ("pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_target")


def short_name(ref):
    """dorny/paths-filter's git.getShortName: a ref with refs/heads/ or refs/tags/ taken off."""
    for prefix in ("refs/heads/", "refs/tags/"):
        if ref.startswith(prefix):
            return ref[len(prefix):]
    return ref


class History:
    """--history <repository>: the paths-filter step's verdicts from the files `git diff` names in
    that repository, as dorny/paths-filter v4.0.3 (ceb8a2b8, src/main.ts getChangedFiles and
    getChangedFilesFromGit, src/git.ts getChanges) finds them with no API, matched against each
    filter of --filters by ci_filter_coverage.py's PathsFilter under the step's
    predicate-quantifier (`some` when it names none). The step's `with:` is evaluated when it
    starts. On a merge group an empty `base` is the event's base_sha and an empty `ref` its
    head_sha; on any event an empty `ref` is github.ref and an empty `base` is main. Each ref loses
    refs/heads/ or refs/tags/. A `base` of 40 hexadecimal characters is diffed as
    `git diff --no-renames --name-only <base> <ref>`; any other `base` from its merge base with the
    ref, `<base>...<ref>`. Refused: a `base` of HEAD (uncommitted changes), a pull-request event
    (the action lists such a pull request's files through the API), a `base` equal to the ref
    (the action reads a push's `before` there), and a filter that is no list of patterns."""

    def __init__(self, repository, filters):
        from ci_filter_coverage import PathsFilter
        self.repository = repository
        self.filters = filters
        self.matcher = PathsFilter
        for name, patterns in filters.items():
            if not isinstance(patterns, list) or not all(isinstance(p, str) for p in patterns):
                raise Refused(f"--history: filter {name} is no list of patterns")

    def outputs(self, step, evaluator):
        github = evaluator.context["github"]
        with_ = {str(key): text_of(interpolate(value, evaluator)) for key, value in (step.get("with") or {}).items()}
        base, ref = with_.get("base", ""), with_.get("ref", "")
        if base == "HEAD":
            raise Refused("--history: the filter step's base is HEAD, the working tree's changes, which no history holds")
        if github["event_name"] in PULL_REQUEST_EVENTS:
            raise Refused(f"--history: on a {github['event_name']} event the filter step lists the pull request's "
                          "files through the API, not through git")
        if github["event_name"] == "merge_group":
            base = base or text_of(github["event"]["merge_group"]["base_sha"])
            ref = ref or text_of(github["event"]["merge_group"]["head_sha"])
        head = short_name(ref or github["ref"])
        base = short_name(base or "main")
        if GIT_SHA.fullmatch(base):
            spec = [base, head]
        elif base == head:
            raise Refused(f"--history: the filter step's base {base} is its ref, where it reads a push's before")
        else:
            spec = [f"{base}...{head}"]
        done = subprocess.run(["git", "-C", self.repository, "diff", "--no-renames", "--name-only", *spec],
                              capture_output=True, text=True, check=False)
        if done.returncode != 0:
            raise Refused(f"--history: git diff {' '.join(spec)} in {self.repository} failed: {done.stderr.strip()}")
        files = [line for line in done.stdout.splitlines() if line]
        quantifier = with_.get("predicate-quantifier") or "some"
        verdicts = {}
        for name, patterns in self.filters.items():
            matcher = self.matcher(patterns, quantifier)
            verdicts[str(name)] = "true" if any(matcher.covers(file) for file in files) else "false"
        return filter_outputs_of(verdicts)


def run_steps(job, context, filter_outputs, base, given, run_root, fail_step=None, kept_outputs=None, history=None):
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
    status function admitting a failed job. With `history`, the filter step's outputs are the
    verdicts History computes when it starts, in place of `filter_outputs`."""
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
                outputs = history.outputs(step, evaluator) if history is not None else dict(filter_outputs)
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


def limit_label(step):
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
        label = limit_label(step)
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


def print_step(step, evaluator, ran, step_if, what):
    """--step-if's answer, whether the step runs, or else --step-env's, the step's whole `env:`
    evaluated by `evaluator`, its context when the step starts; a skipped step is refused, since it
    is handed no env."""
    if step_if:
        print(text_of(ran))
    elif not ran:
        raise Refused(f"{what} is skipped, so it is handed no env")
    else:
        print(json.dumps(evaluated_env(step, evaluator)))


def dispatch_inputs(document, event, given):
    """The `inputs` context of a run: each declared workflow_dispatch input, its default overlaid
    by `given`, the --input (name, value) pairs, a bare name giving an empty value."""
    triggers = document.get("on", document.get(True)) or {}
    declared = ((triggers.get("workflow_dispatch") if isinstance(triggers, dict) else None) or {}).get("inputs") or {}
    inputs = {}
    for name, spec in declared.items():
        spec = spec or {}
        boolean = spec.get("type") == "boolean"
        default = spec.get("default", False if boolean else "")
        inputs[name] = default if event == "workflow_dispatch" else None
    for name, value in given:
        if name not in declared:
            raise Refused(f"--input {name}={value} names no workflow_dispatch input this workflow declares")
        if event == "workflow_dispatch":
            inputs[name] = value == "true" if (declared[name] or {}).get("type") == "boolean" else value
    return inputs


def event_inputs(inputs, event):
    """`github.event.inputs`: on a workflow_dispatch each declared input as the event carries it,
    as text (a boolean as 'true' or 'false'), and null on any other event."""
    return {name: text_of(value) for name, value in inputs.items()} if event == "workflow_dispatch" else None


def event_payload(context):
    """The event payload for the real selector scripts."""
    github = context["github"]
    payload = {"repository": {"full_name": github["repository"], "default_branch": "main"}}
    if github["event"]["inputs"] is not None:
        payload.update(inputs=github["event"]["inputs"], ref=github["ref"])
    if github["event"]["pull_request"]["number"] is not None:
        payload.update(number=github["event"]["pull_request"]["number"], pull_request=github["event"]["pull_request"])
    if github["event"]["merge_group"]["base_sha"] is not None:
        payload["merge_group"] = github["event"]["merge_group"]
    return payload


def passed_inputs(caller, called, evaluator):
    """The inputs a call hands the workflow it calls: declared defaults followed by evaluated
    caller values, and the names of those whose value names the changes job."""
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


def step_label(step, index):
    """A step as --all-steps and --steps of an inline job name it: its name, else its position and
    its id, its `uses:` or the first line of its `run:`."""
    if step.get("name"):
        return str(step["name"]).strip()
    fallback = str(step.get("id") or step.get("uses") or step.get("run", "")).strip()
    return f"step {index + 1}: {(fallback.splitlines() or [''])[0]}"


def walk_steps(job, context, job_ran, where, stop=None):
    """Each step of a job this script does not run (an inline job of the workflow other than
    changes, or a job of a called workflow) in order, as (step, the context it starts in, whether it
    runs), on the course on which every step before it passed: a step that ran reads as outcome
    success, having written no output (any of its outputs reads empty), a skipped one as skipped,
    and one that has not started as outcome null. Each `if:` is read by runs() with GitHub's
    implicit success(). No step runs in a job that does not. Stops after the step `stop` picks."""
    steps_context = {str(step["id"]): {"outputs": {}, "outcome": None}
                     for step in job.get("steps") or [] if isinstance(step, dict) and step.get("id") is not None}
    out = []
    for index, step in enumerate(job.get("steps") or []):
        step = step or {}
        at_start = dict(context, steps=dict(steps_context))
        ran = job_ran and runs(step, Evaluator(at_start, PASSING), f"step {index + 1} of {where}")
        out.append((step, at_start, ran))
        if step.get("id") is not None:
            steps_context[str(step["id"])] = {"outputs": {} if ran else Skipped(), "outcome": "success" if ran else "skipped"}
        if stop is not None and stop(step):
            break
    return out


def caller_step(workflow, document, caller_id, outputs, context, result, name, called_job=None, matrix=None):
    """--caller <job id> with --step-env or --step-if <name>: the step called <name> of the job of
    the workflow `caller_id` calls that this caller runs, with the caller's `with:` as its inputs, as
    steps_of reads that file: (the step, the context it starts in, whether it runs). A file two jobs
    of the workflow call holds one job per caller, so the step of a job the caller does not run is
    taken only when no job it runs holds one. The caller's own `if:` is not read (--jobs says whether
    it starts). --called-job and --matrix select one concrete wait when names repeat; matrix
    values must identify one of expand_matrix's real combinations. None, or two matching jobs, is refused."""
    called_path, called, passed, _ = called_workflow_and_inputs(workflow, document, caller_id, outputs, context, result)
    base = dict(context, inputs=passed, job={"check_run_id": "1"})

    def named(step):
        return matches_step(step or {}, name)

    found = []
    for called_id, job in (called.get("jobs") or {}).items():
        if called_job is not None and called_id != called_job:
            continue
        job = job or {}
        if not any(named(step) for step in job.get("steps") or []):
            continue
        where = f"job {called_id} of {called_path.name}"
        combinations = expand_matrix(job.get("strategy"), where)
        wanted = matrix or {}
        chosen = [combo for combo in combinations if all(text_of(combo.get(key)) == value for key, value in wanted.items())]
        if len(chosen) != 1:
            raise Refused(f"{where}: --matrix {wanted!r} selects {len(chosen)} combinations, not one")
        base = dict(base, matrix=chosen[0])
        job_ran = runs(job, Evaluator(base, PASSING), where)
        step, at_start, ran = walk_steps(job, base, job_ran, where, stop=named)[-1]
        found.append((job_ran, called_id, step, at_start, ran))
    if not found:
        raise Refused(f"no job of {called_path.name}, which job {caller_id} calls, holds a step named {name!r}")
    running = [entry for entry in found if entry[0]]
    if len(running) > 1:
        raise Refused(f"jobs {', '.join(entry[1] for entry in running)} of {called_path.name} each hold a step named "
                      f"{name!r} and job {caller_id} runs each")
    _, _, step, at_start, ran = (running or found)[0]
    return step, at_start, ran


def inline_needs(document, job_id, context, changes_ran, changes_result, values):
    """The `needs` context of a job of the workflow as --jobs reads its `if:`, and whether it starts:
    each needed job's result is the one --jobs gives it, success for a job that starts and skipped
    for one that does not, and only changes publishes outputs."""
    started_jobs, results, deps, _ = evaluate_jobs(document, context, changes_ran, changes_result, values)
    needs = {dep: {"result": results[dep], "outputs": values if dep == "changes" and changes_ran else {}}
             for dep in deps[job_id]}
    return needs, job_id in started_jobs


def inline_steps(document, job_id, context, changes_ran, changes_result, values, started):
    """--steps <job> for a job of the workflow that calls no workflow: `job <id>=<true|false>`, its
    own `if:` read as --jobs reads it (inline_needs), then each of its steps, in order, by
    step_label. The steps of changes are the ones this script ran (run_steps); any other job's are
    read by walk_steps."""
    job = (document.get("jobs") or {})[job_id] or {}
    if job_id == "changes":
        ran_of = [entry[2] for entry in started] if started else [False] * len(job.get("steps") or [])
        return [(f"job {job_id}", changes_ran)] + [
            (step_label(step or {}, index), ran) for index, (step, ran) in enumerate(zip(job.get("steps") or [], ran_of))]
    needs, job_ran = inline_needs(document, job_id, context, changes_ran, changes_result, values)
    walked = walk_steps(job, dict(context, needs=needs), job_ran, f"job {job_id}")
    return [(f"job {job_id}", job_ran)] + [(step_label(step, index), ran) for index, (step, _, ran) in enumerate(walked)]


def concurrency_of(concurrency, evaluator, where):
    """A `concurrency:` evaluated: (group, cancel-in-progress, queue), queue None where it holds
    none. A string is a group alone, which never cancels."""
    if concurrency is None:
        return "", False, None
    if isinstance(concurrency, str):
        return text_of(interpolate(concurrency, evaluator)), False, None
    if not isinstance(concurrency, dict):
        raise Refused(f"{where} has concurrency: {concurrency!r}, which is neither a string nor a mapping")
    queue = text_of(interpolate(concurrency["queue"], evaluator)) if "queue" in concurrency else None
    return (text_of(interpolate(concurrency.get("group", ""), evaluator)),
            truthy(interpolate(concurrency.get("cancel-in-progress", False), evaluator)), queue)


def called_concurrencies(workflow, document, job_id, outputs, context, result):
    """Evaluate the job-level `concurrency:` of each job in the workflow that `job_id` calls."""
    _, called, passed, _ = called_workflow_and_inputs(workflow, document, job_id, outputs, context, result)
    evaluator = Evaluator(dict(context, inputs=passed))
    out = []
    for called_id, job in (called.get("jobs") or {}).items():
        job = job or {}
        if job.get("concurrency") is None:
            continue
        out.append((called_id, *concurrency_of(job["concurrency"], evaluator, f"job {called_id}")))
    return out


def print_concurrency(document, evaluator):
    """Print the workflow's own `concurrency:` group, cancel-in-progress and, where it has one, its
    queue, as the run evaluates them."""
    group, cancel, queue = concurrency_of(document.get("concurrency"), evaluator, "the workflow")
    print(f"group={group}")
    print(f"cancel-in-progress={text_of(cancel)}")
    if queue is not None:
        print(f"queue={queue}")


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


def eval_all_courses(holder, base_ctx, matrix_dict, where, needs=None):
    """The rows of one `if:`, every course by every assignment of its free reads. With `needs`,
    the `needs` context is that one, and no `needs.<job>` read is a free read."""
    raw_if = holder.get("if")
    expr = None
    if isinstance(raw_if, str):
        stripped = raw_if.strip()
        extracted = expression_of(stripped)
        expr = extracted if extracted is not None else stripped
    specs = [(key, cands) for key, cands in free_reads_and_values(expr)
             if needs is None or not key.startswith("needs.")]
    keys = [key for key, _ in specs]
    value_lists = [cands for _, cands in specs]
    combos = list(itertools.product(*value_lists)) if specs else [()]
    rows = []
    for course_name, course_status in ALL_STEPS_COURSES:
        for combo in combos:
            ctx = dict(base_ctx, matrix=dict(matrix_dict), steps={}, needs=dict(needs or {}), vars={}, job={})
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


def all_steps_of(workflow, document, job_id, outputs, context, result, changes_ran=True):
    """Evaluate every step and called job of `job_id` over every literal matrix combination, every
    course (pass, fail, cancel) and every combination of free-read values. An inline job (one that
    calls no workflow) has its own `if:` among the rows, as a called job has, read with each needed
    job's result and outputs as --jobs gives them (inline_needs), so only its course and its other
    free reads vary."""
    caller = (document.get("jobs") or {}).get(job_id)
    if not isinstance(caller, dict):
        raise Refused(f"job {job_id} is no job of {workflow}")
    uses = caller.get("uses")
    if uses is not None:
        called_path, called, passed, _ = called_workflow_and_inputs(
            workflow, document, job_id, outputs, context, result)
        eval_context = dict(context, inputs=passed)
        targets = [(cid, cjob or {}, eval_context, called_path.name, None)
                   for cid, cjob in (called.get("jobs") or {}).items()]
    else:
        needs, _ = inline_needs(document, job_id, context, changes_ran, result, outputs)
        targets = [(job_id, caller, dict(context), Path(workflow).name, needs)]
    out = []
    for target_id, target_job, base_ctx, where_file, job_needs_context in targets:
        job_rows = eval_all_courses(target_job, base_ctx, {}, f"job {target_id} of {where_file}", job_needs_context)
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
                step_rows = eval_all_courses(
                    step, base_ctx, matrix_dict, f"step {index + 1} of job {target_id} of {where_file}")
                for assign, ran in step_rows:
                    out.append((f"{target_id}{matrix_tag}/{step_label(step, index)}[{assign}]", ran))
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


def evaluate_jobs(document, context, changes_ran, changes_result, changes_outputs):
    """Evaluate every top-level job in `needs:` order: (the ids of the jobs that start, each job's
    result, success for one that starts and skipped for one that does not, each job's `needs:`, and
    each job's whole `needs:` closure)."""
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
    return started, results, deps, closures


def jobs_started(document, context, changes_ran, changes_result, changes_outputs):
    """Evaluate every top-level job in `needs:` order and return the ids of the jobs that start."""
    return evaluate_jobs(document, context, changes_ran, changes_result, changes_outputs)[0]


def job_runs(document, job_id, outputs, context, result):
    """Whether a top-level job of the workflow runs (--job-if): its `if:` read by runs() over the
    contexts GitHub hands a job's `if:` - the `github` context, the workflow_dispatch inputs and
    needs.changes, its `outputs` and its `result` - and GitHub's implied success(), which a job's
    `if:` that calls no status function holds: the job runs only when every job it needs succeeded.
    The one result this reader holds is the changes job's, so a job that needs another is refused,
    and so is an `if:` that calls a status function (has_status_function), which --jobs reads."""
    job = (document.get("jobs") or {}).get(job_id)
    if not isinstance(job, dict):
        raise Refused(f"the workflow has no job {job_id}")
    needs = job.get("needs") or []
    needs = [str(need) for need in ([needs] if isinstance(needs, str) else needs)]
    others = [need for need in needs if need != "changes"]
    if others:
        raise Refused(f"it needs {', '.join(others)}, whose results this reader does not hold")
    condition = str(job.get("if", "")).strip()
    if has_status_function(expression_of(condition) or condition):
        raise Refused("its if: calls a status function, which this reader does not model")
    needed = {"changes": {"result": result, "outputs": outputs}} if needs else {}
    evaluator = Evaluator({"github": context["github"], "inputs": context["inputs"], "needs": needed})
    return runs(job, evaluator, f"job {job_id}") and (not needs or result == "success")


def matches_step(step, name):
    return str(step.get("name", "")).strip() == name or step.get("uses") == name


def held_back(outputs, read):
    """The outputs of the changes job that a pull request holds back: the slow suites'. `outputs`
    are the job's outputs as ci.yaml reads them (workflow_paths.router's), in the file its changes
    job calls. Each carries the bare `github.event_name != 'pull_request'` hold term, found in its
    text rather than by evaluating it, so a broken term elsewhere in the expression cannot drop it
    from the list. The output of a job ci-ok reads as pull request only (`read`, the caller's
    reading of ci-ok's classes through ci_ok_classes.py, off each job's own `if:` as ci.yaml holds
    it) is left out. --held-back prints them, and lane-verdicts.py reads them."""
    pr_only = {read["selected_by"][job] for job in read["pull_request_only"]}
    return [name for name, expression in outputs.items()
            if name not in pr_only and "github.event_name != 'pull_request'" in str(expression)]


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
    parser.add_argument("--actor", default="stand-in-actor")
    parser.add_argument("--triggering-actor")
    parser.add_argument("--draft", action="store_true")
    parser.add_argument("--base", default="3" * 40)
    parser.add_argument("--pull-base")
    parser.add_argument("--pull-head", default="2" * 40)
    parser.add_argument("--group-base")
    parser.add_argument("--producers")
    parser.add_argument("--pulls")
    parser.add_argument("--pull")
    parser.add_argument("--pulls-fail", action="store_true")
    parser.add_argument("--pull-fail", action="store_true")
    parser.add_argument("--replaced-run")
    parser.add_argument("--replaced-run-fail", action="store_true")
    parser.add_argument("--replaced-jobs")
    parser.add_argument("--replaced-jobs-fail", action="store_true")
    parser.add_argument("--work-record")
    parser.add_argument("--work-record-fail", action="store_true")
    parser.add_argument("--pull-request-runs")
    parser.add_argument("--classifier")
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
    parser.add_argument("--verdicts", choices=["true", "false"])
    parser.add_argument("--history")
    parser.add_argument("--steps")
    parser.add_argument("--all-steps")
    parser.add_argument("--job-if")
    parser.add_argument("--changes-result", default=None)
    parser.add_argument("--step-outputs", action="append", default=[])
    parser.add_argument("--step-env")
    parser.add_argument("--step-if")
    parser.add_argument("--caller")
    parser.add_argument("--called-job")
    parser.add_argument("--matrix", action="append", default=[])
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
    jobs = document.get("jobs") or {}
    caller = jobs.get("changes") or {}
    called = changes.path != Path(args.workflow)
    outputs = changes.outputs
    job = changes.job
    if args.held_back:
        for name in held_back(outputs, classes(document)):
            print(name)
        return 0
    if args.job and not args.concurrency:
        print("ci_router_outputs: --job requires --concurrency", file=sys.stderr)
        return 2
    if args.caller and not (args.step_env or args.step_if):
        print("ci_router_outputs: --caller requires --step-env or --step-if", file=sys.stderr)
        return 2
    if args.step_env and args.step_if:
        print("ci_router_outputs: --step-env and --step-if each read one step; give one", file=sys.stderr)
        return 2
    if args.history and (args.verdict or args.verdicts):
        print("ci_router_outputs: --history computes every verdict, so --verdict and --verdicts are refused beside it",
              file=sys.stderr)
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
    if needs_filters and changes is None:
        print(f"ci_router_outputs: {args.workflow} has no changes job; only --concurrency without --job and "
              "--run-name read such a workflow", file=sys.stderr)
        return 2
    if args.steps is not None and args.steps not in jobs:
        print(f"ci_router_outputs: --steps {args.steps}: job {args.steps} is no job of {args.workflow}", file=sys.stderr)
        return 2
    steps_inline = args.steps is not None and "uses" not in (jobs[args.steps] or {})
    all_steps_inline = isinstance(jobs.get(args.all_steps), dict) and "uses" not in jobs[args.all_steps]
    outputs = changes.outputs
    filter_outputs = {}
    history = None
    if args.filters:
        filters = load_yaml(args.filters)
        verdicts = {name: args.verdicts or "true" for name in filters}
        for pair in args.verdict:
            name, _, value = pair.partition("=")
            if name not in verdicts:
                print(f"ci_router_outputs: --verdict {pair} names no filter of {args.filters}", file=sys.stderr)
                return 2
            verdicts[name] = value
        filter_outputs = filter_outputs_of(verdicts)
        if args.history:
            try:
                history = History(args.history, filters)
            except Refused as refusal:
                print(f"ci_router_outputs: {refusal}", file=sys.stderr)
                return 2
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
    # too, CI_SCOPE_GH_EXPECT_HEAD among them, and so does the stand-in classifier's log; the flags
    # below set or override the rest.
    gh_env = {name: value for name, value in os.environ.items()
              if name.startswith("CI_SCOPE_GH_") or name == "CI_REPLACEMENT_CLASSIFY_LOG"}
    for flag, name in ((args.pulls, "CI_SCOPE_GH_PULLS"), (args.pull, "CI_SCOPE_GH_PULL"),
                       (args.gh_log, "CI_SCOPE_GH_LOG"), (args.replaced_run, "CI_RUNS_GH_REPLACED_RUN"),
                       (args.replaced_jobs, "CI_RUNS_GH_REPLACED_JOBS"), (args.work_record, "CI_RUNS_GH_WORK_RECORD"),
                       (args.pull_request_runs, "CI_RUNS_GH_PULL_REQUEST_RUNS"),
                       (args.classifier, "CI_REPLACEMENT_CLASSES")):
        if flag:
            gh_env[name] = str(Path(flag).resolve())
    for flag, name in ((args.pulls_fail, "CI_SCOPE_GH_PULLS_FAIL"), (args.pull_fail, "CI_SCOPE_GH_PULL_FAIL"),
                       (args.replaced_run_fail, "CI_RUNS_GH_REPLACED_RUN_FAIL"),
                       (args.replaced_jobs_fail, "CI_RUNS_GH_REPLACED_JOBS_FAIL"),
                       (args.work_record_fail, "CI_RUNS_GH_WORK_RECORD_FAIL")):
        if flag:
            gh_env[name] = "1"
    runner_env = {"GITHUB_ACTOR": args.actor, "GITHUB_TRIGGERING_ACTOR": args.triggering_actor or args.actor}
    # A review's event carries the pull request it reviews, and its run checks out that pull
    # request's merge ref, as a pull request's own run does.
    pull_request = args.event in ("pull_request", "pull_request_review")
    merge_group = args.event == "merge_group"
    ref = args.ref or ("refs/pull/1/merge" if pull_request else
                       {"merge_group": f"refs/heads/gh-readonly-queue/main/pr-1-{args.sha}"}.get(args.event, "refs/heads/main"))
    run_root = None
    try:
        # Each --input as `<name>=<value>` or a bare `<name>` with an empty value; a later --input
        # of a name overrides an earlier one.
        input_pairs = [pair.partition("=")[::2] for pair in args.input]
        inputs = dispatch_inputs(document, args.event, input_pairs)
        # The payload holds each declared input as text, as GitHub writes one there, and each other
        # name given as it was given.
        payload = None
        if args.event == "workflow_dispatch":
            payload = dict(input_pairs)
            payload.update((name, text_of(value)) for name, value in inputs.items())
        context = {
            "runner": {"temp": "/home/runner/work/_temp"},
            "github": {"event_name": args.event, "ref": ref, "sha": args.sha, "run_id": args.run_id,
                       "run_attempt": str(args.run_attempt), "token": TOKEN_PLACEHOLDER,
                       "repository": REPOSITORY, "repository_owner": REPOSITORY_OWNER,
                       "event": {"pull_request": {"number": 1 if pull_request else None,
                                                  "draft": args.draft if pull_request else None,
                                                  "labels": [{"name": label} for label in args.label],
                                                  "base": {"sha": (args.pull_base or args.base) if pull_request else None},
                                                  "head": {"sha": args.pull_head if pull_request else None,
                                                           "repo": {"full_name": REPOSITORY if pull_request else ""}}},
                                 "merge_group": {"base_sha": (args.group_base or args.base) if merge_group else None,
                                                 "head_sha": args.sha if merge_group else None,
                                                 "head_ref": ref if merge_group else None},
                                 "inputs": payload}},
            "inputs": inputs,
            "steps": {step_id: {"outputs": {}, "outcome": None} for step_id in ids},
        }
        run_root = RunRoot(args.workflow, args.producers, args.checkout_sha or args.sha, gh_env, runner_env,
                           event_payload(context), classifier=bool(args.classifier), called=changes.path if called else None)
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
        changes_ran = (runs(caller, Evaluator(context, PASSING), "job changes")
                       if args.jobs or steps_inline or all_steps_inline else True)
        if called and changes_ran and not runs(job, Evaluator(job_context, PASSING),
                                               f"job changes of {changes.path.name}"):
            raise Refused(f"job changes of {changes.path.name} is skipped under ci.yaml's call of it, its if: "
                          f"false with the inputs the call hands it, so no step of it runs, which this reader "
                          f"does not model")
        if args.no_outputs or not changes_ran:
            started = []
        else:
            started = run_steps(job, job_context, filter_outputs, args.base, given, run_root,
                                fail_step=args.fail_step, kept_outputs=kept_outputs, history=history)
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
        if (args.step_env or args.step_if) and not args.caller:
            name = args.step_env or args.step_if
            what = f"step named or using {name!r}"
            step, at_start, ran = started_step(started, lambda step: matches_step(step, name), what)
            print_step(step, Evaluator(at_start), ran, args.step_if, f"the {what}")
            return 0
        if args.step_limits:
            for line in step_limits(job, job_context, started):
                print(line)
            return 0
    except Refused as refusal:
        print(f"ci_router_outputs: {refusal}", file=sys.stderr)
        return 2
    finally:
        if run_root is not None:
            run_root.close()
    values = {}
    if not args.no_outputs and changes_ran:
        for name, expression in outputs.items():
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
            for called_id, group, cip, queue in called_concurrencies(
                    args.workflow, document, args.job, values, context, changes_result):
                print(f"job.{called_id}.group={group}")
                print(f"job.{called_id}.cancel-in-progress={text_of(cip)}")
                if queue is not None:
                    print(f"job.{called_id}.queue={queue}")
        except Refused as refusal:
            print(f"ci_router_outputs: --concurrency --job {args.job}: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.caller:
        name = args.step_env or args.step_if
        try:
            step, at_start, ran = caller_step(args.workflow, document, args.caller, values, context, changes_result, name,
                                             args.called_job, dict(pair.split("=", 1) for pair in args.matrix))
            if args.step_if:
                print(text_of(ran))
            elif not ran:
                raise Refused(f"the step named {name!r} is skipped, so it is handed no env")
            else:
                print(json.dumps(evaluated_env(step, Evaluator(at_start))))
        except Refused as refusal:
            print(f"ci_router_outputs: --caller {args.caller}: {refusal}", file=sys.stderr)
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
            rows = (inline_steps(document, args.steps, context, changes_ran, changes_result, values, started)
                    if steps_inline else steps_of(args.workflow, document, args.steps, values, context, changes_result))
            for name, ran in rows:
                print(f"{name}={'true' if ran else 'false'}")
        except Refused as refusal:
            print(f"ci_router_outputs: --steps {args.steps}: {refusal}", file=sys.stderr)
            return 2
        return 0
    if args.all_steps:
        try:
            for name, ran in all_steps_of(args.workflow, document, args.all_steps, values, context, changes_result,
                                          changes_ran):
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
