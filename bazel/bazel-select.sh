#!/usr/bin/env bash
# The answer of ci.yaml's first job (`changes`): which jobs of .github/workflows/ci.yaml a run
# starts, which of each job's units run, and on which targets. Nothing here reads a path list of
# this repository's own: a job runs because the tool reached one of its targets, or because one of
# the cases below runs it whole.
#
# A job's units are written in the workflows, in the env: of the sub-job that runs each
# (.github/ci-notes/ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel): BAZEL_UNIT is
# `<ci.yaml job id>/<unit>[<legs>]` ([1] when it has no brackets) and BAZEL_TARGETS its Bazel
# target patterns, a leading - subtracting; BAZEL_UNIT_<n> and BAZEL_TARGETS_<n>, n from 2 to 9,
# are further units of the same sub-job. They are read at the head, from every workflow ci.yaml's
# jobs call (and the workflows those call) and from ci.yaml's own jobs.
#
# THE VERBS: the first job's in run order, then the verbs its consumers use.
#
#   event-fields
#       Prints, as one JSON object, the fields of the event this script and its harness read
#       (the artifact event-fields): event_name, ref and sha, the merge group's base_sha and
#       head_sha (a record: the plan measures a group from BASE, never from that base_sha), the
#       pull request's number, draft, base sha and label names, the
#       workflow_dispatch inputs, and selects_as_pull_request. That is true on a pull_request
#       event and on a dispatch that gives the as-pull-request-labels input a list of label names,
#       `[]` among them, and false on every other event: such a dispatch selects as a pull request
#       with those labels, none for `[]` (.github/ci-notes/ci.md#a-dispatch-that-selects-as-a-pull-request),
#       and its pull_request field holds them, with no number and no base. This verb is the one
#       reader of that input.
#       It refuses an input that is no JSON array of label names, and one given beside every-job,
#       two-builds-previous or formal-models-deep, on main, or on a ref that is no branch: each of
#       those selects every job, the two-build job alone or formal-models alone, which no pull
#       request does. Where $GITHUB_OUTPUT is
#       set it writes `pull_request` (true, or empty) and `labels` (the labels as JSON, [] on a run
#       that does not select as a pull request) there: the outputs that ci.yaml's label terms and
#       its pull-request gates read. bazel/event-outputs.jq writes them, for this verb and for the
#       effective verb alike.
#       It reads $GITHUB_EVENT_PATH, $GITHUB_EVENT_NAME, $GITHUB_REF and $GITHUB_SHA, as Actions
#       sets them; the first job uploads the object as event-fields.
#
#   event-fields --local
#       Prints the fixed event of a run outside CI (a check before a push), in the same fields:
#       event_name `local`, ref and sha empty, no merge group, no inputs, and a pull request with
#       no number, draft false, no base and no labels, so selects_as_pull_request is true. It
#       selects as a pull request with no labels, which is what CI runs after the push: each job
#       a lane label holds back on a pull request is held back here too. It reads no GITHUB_* or
#       CI variable, so a caller's cannot make the run another event, and it writes no step
#       output; the effective verb gives the event step's outputs for it, as event-outputs.jq
#       writes them.
#
#   plan
#       Decides, before any Bazel step, how the run answers, and writes `mode`, `query`, `base`
#       and `head` to $GITHUB_OUTPUT and plan.json to $BAZEL_SELECT_DIR. It first removes the
#       plan.json, answer.json and effective.json an earlier run left there, so a plan that fails
#       leaves none of them. The modes, in the order they are tested:
#         two-builds   TWO_BUILDS_ALONE is set (a workflow_dispatch naming two-builds-previous):
#                      the two-build job alone, whole, and no Bazel at all.
#         formal-models
#                      FORMAL_MODELS_ALONE is set (a workflow_dispatch of a branch or of main with
#                      formal-models-deep): the formal-models job alone, whole, and no Bazel at
#                      all (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth).
#         every-job    EVERY_JOB is set (schedule, a dispatch of main, every-job, a dispatch of a
#                      ref that is no branch): every job, whole, and no Bazel at all.
#         no-workspace the base holds no MODULE.bazel (a base older than the Bazel workspace):
#                      every job, whole, no query, and no selector_failed.
#         no-base      the local event (event-fields --local) with no BASE: every job, whole, no
#                      query, and no selector_failed. plan.json's base is null, and its base_fact
#                      is NO_BASE_REASON as the caller gives it, which the plan requires; no other
#                      commit stands in for the base. On every CI event a run with no base still
#                      fails the plan, and the answer fails open.
#         bazel-version
#                      the base's .bazelversion and the head's pin different Bazel versions: every
#                      job, whole, no query, and no selector_failed. bazel-diff would hash the base
#                      with the base's Bazel, which is not the one .github/actions/setup-bazel
#                      verified: setup-bazel holds bazelisk to the digest of the head's Bazel alone,
#                      so bazelisk's download of the base's fails, and with it the query.
#         workflow     a merge group that changes any file under .github/workflows/, in its own
#                      entry or in one ahead of it (the diff runs from BASE), or a pull request
#                      (and its pull_request_review run, and a dispatch of a branch) that
#                      changes .github/workflows/ci.yaml: every job, whole, no query.
#         query        bazel-diff between the base and the head (bazel/affected.sh).
#                      On a pull-request-like run, each job whose own workflow (the file it
#                      calls, or one that file calls) changed runs whole as well.
#       `query` is true in the query mode, the one mode that calls Bazel: the first job sets Bazel
#       up and runs bazel-diff only there, and the other modes answer from the workflows' units as
#       written. The graph checks (the Gazelle diff and bazel/test-inventory.sh) run in lint.
#       The workflow rule reads the change's file list under .github/workflows/ alone: a workflow
#       is no input of the targets that run the job it defines.
#       Env: EVENT_FIELDS (the file event-fields wrote), BASE, HEAD, EVERY_JOB,
#       TWO_BUILDS_ALONE, FORMAL_MODELS_ALONE, and NO_BASE_REASON for the no-base mode. BASE is
#       the commit ci.yaml's base step found: on a merge group main's commit under the group,
#       never the event's base_sha, the head of the group ahead, so a
#       group's change holds every entry ahead of it
#       (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). The base is fetched
#       where the checkout lacks it.
#
#   answer
#       Writes the outputs, and the files of the artifact bazel-reached under
#       $BAZEL_REACHED_DIR, which it empties first, and answer.json under $BAZEL_SELECT_DIR
#       (lane-verdicts.py reads it).
#       Outputs (to $GITHUB_OUTPUT): one `true`/`false` per output of ci.yaml's changes job that
#       reads steps.select.outputs.<name>: a job's own output, the one ci-ok reads the job as
#       selected by (`selected_by` of .github/scripts/ci-ok-classes.jq, read through
#       ci_ok_classes.py as lane-verdicts.py and ci_router_outputs.py read it), is true when any
#       unit of a job it selects is listed below, and a step gate's output (one that selects no
#       job, such as go_notices) is true when the unit named after it, its `_` as `-`, is listed;
#       `bazel_units`, `{"<job>": {"<unit>": [<leg>, ...]}}`, every unit that runs and the legs that
#       have targets; and `selector_failed`. The label terms stay in ci.yaml's expressions:
#       these values are the tool's answer before them.
#       In the query mode a unit runs on the tests bazel-diff reached among
#       `tests(<its patterns>)` (bazel query), and a unit of no test (a build unit) on the
#       targets it reached among the patterns themselves. A job whose step files,
#       //.github/ci/jobs:<job>_steps, are reached runs all its units whole, since its own steps
#       changed; a unit that names its own step target (`//.github/ci/jobs:<name>_steps`) and has it
#       reached runs that unit whole on all its legs while every other unit of the job is decided
#       as before. A unit's reached labels, sorted, are split across its legs in contiguous runs of
#       equal count (no label dropped); a whole unit's file is the line `whole` and then its
#       patterns, and each of its legs takes its share when it expands them (the `leg` verb).
#       Any failure (a step of the plan's that did not succeed, a query that failed, a unit that
#       cannot be read, ci-ok's classes that cannot be read off ci.yaml, a job an output selects
#       that names no unit) fails open: every job true, every unit whole, and selector_failed=true,
#       which ci-ok fails.
#       Env: OUTCOMES, the outcome of each step the plan ran, as `<step>=<outcome>` words (plan,
#       and in the query mode setup and affected); BAZEL_AFFECTED_DIR, where bazel/affected.sh
#       left reached.txt (its stdout) and bazel-diff.txt (the tool's raw answer).
#
#   leg <file> <legs> <leg> <command>
#       The targets one leg of a unit runs, one a line: the file's labels as the first job wrote
#       them, or, for a `whole` file, the leg's share of `tests(<patterns>)` (command test) or the
#       patterns themselves on leg 1 (command build). .github/actions/bazel-test runs it.
#
#   resolve-leg <reached dir> <job> <unit> <leg> <changes> <download outcome> <out dir> <list-only> [<always-whole>]
#       Which file one leg reads, as .github/actions/bazel-test decides it: the one place that rule
#       is written. <changes> is the step's `changes` input as given ("" where none was handed in),
#       <out dir> the leg's own directory and <list-only> the step's `list-only` input. A step that
#       is not list-only, where a list-only step of the leg read its targets into <out dir>, runs
#       those: its listed.txt, which the action copies as it stands. Otherwise, <always-whole>
#       true runs the unit whole with no warning reason, ignoring bazel-reached and its download;
#       it defaults to false. Otherwise the leg runs the unit whole, on the patterns and legs the
#       units verb reads, where changes ended other than
#       success, where none was handed in and the download of bazel-reached failed, or where
#       bazel-reached holds no file for the leg, and reads the whole.txt it writes into <out dir>:
#       the line `whole` and the unit's patterns, as the first job writes a whole unit's file; or
#       else it reads its file in bazel-reached. The action runs the leg verb on either. Prints one
#       JSON object: source (list-only, listed, whole for a file that reads `whole`, or
#       whole-unlisted for the unit whole), why (the reason it runs the unit whole, or null), legs
#       (the count the leg's share is taken over) and file (the file the leg reads). It refuses, as
#       the action's own ::error::, changes that hold no toJSON(needs.changes) with a result, before
#       anything else, a leg whose download failed while changes succeeded unless <always-whole>
#       is true (its share of the unit whole could leave out a target its file named), and a unit
#       no BAZEL_UNIT names; units it
#       cannot read it refuses as the units verb, the verb that reads them.
#
#   units
#       Prints, as one JSON object, the units as the answer reads them, each with where it runs:
#       `{"<job>": {"<unit>": {"legs": n, "patterns": [...], "runs": [...]}}}`, where each run is
#       a sub-job that writes the unit, with its workflow, its job id, its `runs-on`, whether it
#       sets Bazel up (.github/actions/setup-bazel), and each .github/actions/bazel-test step of
#       it that runs the unit, with its command and its flags as words (a step with `list-only`
#       only reads the leg's targets, and is not one). It is the one reader of
#       the units for the other readers too, each of which runs this verb:
#       .github/scripts/ci-bazel-jobs.test.sh holds the jobs to them,
#       .github/scripts/go_name_lists.py holds the race units' packages to a plain run of their
#       plain-only tests, bazel/coverage-list.py --from-graph reads the tag sets and race flag
#       each unit's steps give its targets, and bazel/cache-fill.sh builds each job's units where
#       they run.
#       Finite matrices produce one run per concrete runner shape, using ci_router_outputs'
#       expression evaluator. A bazel-test call's changes and leg select work at runtime, not
#       its runner/cache/configuration shape. Runtime-selected axes used only there stay in
#       unresolved_matrix; an unknown runner, cache key or configuration fails the inventory
#       instead of dropping a cache user.
#       Each run also reports its concrete matrix and setup_bazel_calls: each call's evaluated
#       job, raw restore_cache and raw restore_disk_cache flags. The run-level restore_cache
#       retains the cache fill's existing meaning (any call with restore-cache enabled).
#
#   invocation --workspace <root> [--go-cpu-dir <dir>] --bep-file <file>
#              --target-pattern-file <file> [--command <command>] [--startup-flags <flags>]
#              [--flags <flags>] [--go-cpu-exec <wrapper>]
#       Prints the complete argv after `bazel`, NUL-delimited, for one bazel-test step:
#       `<startup-flags> <command> --config=ci <flags>`, then --nozip_undeclared_test_outputs for a
#       test, the CPU wrapper's options where go-cpu-exec is set
#       (`--run_under=<root>/<go-cpu-exec> --bazel`, GO_CPU_DIR, GITHUB_JOB and GITHUB_ACTION as
#       test environments, and the CPU directory as a writable sandbox path), and the BEP and
#       target-pattern files. --command, --startup-flags, --flags and --go-cpu-exec are the step's
#       inputs, with the action's defaults where absent (test, and empty); the action passes each,
#       and a value that starts with - is given as --flags=<value>. The action runs this argv
#       without adding a word. Refuses, as an ::error:: line, a command other than test/build, an
#       unresolved ${{ expression in any option, or a go-cpu-exec without --go-cpu-dir. Startup
#       flags and flags are split as `read -r -a` splits a line: the first line alone, on spaces
#       and tabs, with no shell quoting or expansion.
#       Local callers may add only these host/evidence options: --output_base <dir> and
#       --batch before the command; --keep_going, --execution_log_compact_file <file> and
#       --profile <file> after it; and --quality, which adds --config=quality after the unit's
#       flags: .bazelrc's test:quality, which runs only the test targets tagged quality, so it is
#       refused beside any command but test (bazel/prepush.sh gives it on each test command). No
#       free-form extra Bazel arguments are accepted.
#
#   runtime-id <workflow file>
#       Prints LEGION_TEST_RUNTIME_ID, the test runtime identity .github/actions/bazel-test
#       exports to Bazel, which .bazelrc forwards to every test of the ci configuration: the
#       sha256 of `sha256sum`'s lines for the workflow file (the step's `workflow` input, the
#       caller's job.workflow_file_path) and .github/ci-images.yaml and .github/ci-tools.yaml,
#       each named as given, from the checkout's root
#       (.github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence). The action and
#       the effective verb take it from here alone. Refuses a workflow file that is missing or
#       empty, and a file it cannot read.
#
#   effective [--runner-temp <dir>]
#       Writes effective.json to $BAZEL_SELECT_DIR: what CI runs on this run's answer, as the
#       workflows define it, for a check outside CI that runs the same Bazel invocations. Run it
#       after plan and answer, with their inputs (EVENT_FIELDS, BASE, BAZEL_SELECT_DIR,
#       BAZEL_REACHED_DIR). --runner-temp supplies the directory owned exclusively by this run as
#       runner.temp; without it the runner context stays absent. It selects nothing.
#       The only Bazel it runs is the bazel query
#       `tests(<patterns>)` a leg asks of a whole file, once a text. One JSON object of
#       `schema` 1:
#         decision  plan.json (null where the plan failed) and answer.json as they stand, and what
#                   they decided: event, selects_as_pull_request, labels, base (null in the
#                   no-base mode), base_fact, head, mode, why, changed_workflows, whole_jobs,
#                   whole_units, selector_failed, select_outputs (the select step's outputs),
#                   event_outputs (the event step's) and changes_outputs, ci.yaml's changes
#                   outputs after its label terms (null, and changes_unresolved why, where one
#                   reads a fact the run does not give).
#         jobs      each job of ci.yaml: its ci-ok class (always_run, selected_by:<output>,
#                   unclassified or exempt), pull_request_only, merge_group_only, its if: and
#                   admitted.
#         pairs     each bazel-test step the units verb reads, on each leg its matrix gives it:
#                   job, unit, run (workflow, sub-job), step (index, id, name), leg; patterns, the
#                   unit's BAZEL_TARGETS as the units verb reads them; admitted, true or false
#                   where every gate on its path reads only the run's facts (the callers' if:,
#                   the sub-job's, the step's: admission, each with its if: and reason) and null
#                   otherwise; source, why and legs (the count its share is taken over) from
#                   resolve-leg, and labels, the leg verb's targets of the file it reads, for a
#                   pair not admitted false (source and legs null and why the reason where they
#                   cannot be known; a BAZEL_REACHED_DIR that holds no file is a failed download
#                   of bazel-reached, since CI uploads no artifact of an empty directory); inputs,
#                   the invocation verb's (command, startup-flags, flags, go-cpu-exec), which the
#                   consumer hands that verb; graph, null without graph-checker, else its checker
#                   name, one GRAPH_AUDIT_COMMANDS of the head's bazel/graph_records.bzl holds, and
#                   bound_seconds from the step's timeout-minutes or, when absent, the job's, in
#                   positive whole minutes, a part that does not resolve null and graph then
#                   unresolved; runtime_id, the runtime-id
#                   verb's of its workflow input; env, each env: of the workflow, sub-job and
#                   step, a value null where it reads a fact the run does not give; forwarded,
#                   for each bare --test_env=NAME of its flags, the value its env: gives,
#                   `inherited` from the environment Bazel starts in, or `unresolved`;
#                   unresolved, every field still unknown (an input, leg, changes, workflow, graph,
#                   env.<level>.<NAME>, labels); complete, admitted true with labels and nothing
#                   unresolved; cache_restore_paths, sorted resolved positive paths from admitted
#                   actions/cache/restore steps before this step; and matrix, unresolved_matrix,
#                   runs_on and setup_bazel_calls (with export_go_env) as the units verb reads them.
#         plain_checks
#                   the checks CI runs outside Bazel: each step that is no
#                   .github/actions/bazel-test step and whose env: marks it CHECK_CLASS: quality,
#                   a variable no step reads, which the workflows give each step that runs a
#                   quality check outside Bazel, whether or not a run outside CI can run it, and
#                   no step that only prepares one. Each job of ci.yaml
#                   that runs such a step, admitted or not, with its ci-ok class, if: and admitted
#                   as the jobs section reads them, and each sub-job of the workflows it runs that
#                   holds such a step: workflow, job, admission, admitted, env and each such step
#                   with its index, id, name, uses, with, run, env, its if: as a gate, admitted and
#                   unresolved (each of run, with.<NAME> and env.<NAME> that reads a fact the run
#                   does not give, which is then null).
#       Expressions are read with ci_router_outputs' evaluator over the run's facts alone: the
#       event fields (on the local event, event_name and run_attempt 1, no pull request number,
#       draft or base, and as the event step's outputs those event-fields writes for a pull request
#       with no labels), GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT on any other event where they are
#       set, ci.yaml's workflow_dispatch
#       inputs, needs.changes, its result success and its outputs the changes job's (its run:
#       steps run as ci_router_outputs runs them), and, in a bazel-test step's `workflow` input
#       alone, job.workflow_file_path, the file that defines the step's sub-job. No default stands
#       in for a fact the run does not give: a read of
#       steps.<id>.outputs, any other job context, secrets, env or a sibling job's needs leaves
#       its expression unresolved, as does runner without --runner-temp. The status functions read
#       as on a run where every job and step before succeeded. A pair that is not complete is not
#       claimed to run as CI runs it.
#
# BAZEL names the Bazel command (default: bazel). BAZEL_SELECT_DIR, BAZEL_REACHED_DIR and
# BAZEL_AFFECTED_DIR default to bazel-select, bazel-reached and bazel-affected under
# $RUNNER_TEMP (or $TMPDIR). Run from the root of the checkout at the head. Its harness is
# bazel/bazel-select.test.sh.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
temp=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
export BAZEL=${BAZEL:-bazel}
export BAZEL_SELECT_DIR=${BAZEL_SELECT_DIR:-$temp/bazel-select}
export BAZEL_REACHED_DIR=${BAZEL_REACHED_DIR:-$temp/bazel-reached}
export BAZEL_AFFECTED_DIR=${BAZEL_AFFECTED_DIR:-$temp/bazel-affected}
export FETCH_IF_SHALLOW="$script_dir/../.github/scripts/fetch-depth-if-shallow.sh"
export EVENT_OUTPUTS="$script_dir/event-outputs.jq"

verb=${1:-}
case "$verb" in
  event-fields)
    if [ "${2:-}" = --local ]; then
      # The fixed local event, for a run outside CI: it selects as a pull request with no labels,
      # with no number and no base of its own. No GITHUB_* or CI variable is read, so the caller's
      # cannot make it another event, and no step output is written.
      if [ "$#" -ne 2 ]; then
        echo "usage: bazel/bazel-select.sh event-fields [--local]" >&2
        exit 2
      fi
      jq -cn '{event_name: "local", ref: "", sha: "", merge_group: null,
        pull_request: {number: null, draft: false, base_sha: null, labels: []},
        selects_as_pull_request: true, inputs: null}'
      exit 0
    fi
    : "${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH names the event payload}"
    if ! fields=$(jq -c --arg event "${GITHUB_EVENT_NAME:?}" --arg ref "${GITHUB_REF:-}" --arg sha "${GITHUB_SHA:-}" '
      def refused($why): error("as-pull-request-labels \($why)");
      (.inputs // {}) as $inputs
      | ($inputs["as-pull-request-labels"] // "" | tostring) as $given
      | (if $event != "workflow_dispatch" or ($given | test("^\\s*$")) then null
         # Collect the parse result before binding it: jq 1.6 otherwise catches downstream
         # refusal errors here as if fromjson had failed.
         else ($given | [try fromjson catch null][0]) as $labels
         | if ($labels | type) != "array" or any($labels[]; type != "string") then
             refused("is \($given | tojson), which is no JSON array of label names")
           elif ($inputs["every-job"] | tostring) == "true" then
             refused("and every-job are given together: a pull request never selects every job")
           elif ($inputs["two-builds-previous"] // "" | tostring) != "" then
             refused("and two-builds-previous are given together: a pull request never runs the two-build job alone")
           elif ($inputs["formal-models-deep"] | tostring) == "true" then
             refused("and formal-models-deep are given together: a pull request never runs formal-models alone")
           elif $ref == "refs/heads/main" then
             refused("is given on a dispatch of main, which selects every job: dispatch a branch")
           elif ($ref | startswith("refs/heads/") | not) then
             refused("is given on \($ref), which is no branch and so selects every job: dispatch a branch")
           else $labels end
         end) as $dispatched
      | {
          event_name: $event,
          ref: $ref,
          sha: $sha,
          merge_group: (if .merge_group then {base_sha: .merge_group.base_sha, head_sha: .merge_group.head_sha} else null end),
          pull_request: (if .pull_request then {number: .pull_request.number, draft: .pull_request.draft,
              base_sha: .pull_request.base.sha, labels: [.pull_request.labels[]?.name]}
            elif $dispatched then {number: null, draft: false, base_sha: null, labels: $dispatched}
            else null end),
          selects_as_pull_request: ($event == "pull_request" or $dispatched != null),
          inputs: (.inputs // null)
        }' "$GITHUB_EVENT_PATH" 2>&1); then
      echo "::error::bazel/bazel-select.sh event-fields: $(sed -E 's/^jq: error \(at [^)]*\): //' <<<"$fields")" >&2
      exit 1
    fi
    printf '%s\n' "$fields"
    if [ -n "${GITHUB_OUTPUT:-}" ]; then
      jq -r -f "$EVENT_OUTPUTS" <<<"$fields" >> "$GITHUB_OUTPUT"
    fi
    exit 0
    ;;
  plan | answer | leg | resolve-leg | units | effective | invocation | runtime-id) ;;
  *)
    echo "usage: bazel/bazel-select.sh event-fields [--local] | plan | answer | leg <file> <legs> <leg> <command> | resolve-leg <reached dir> <job> <unit> <leg> <changes> <download outcome> <out dir> <list-only> [<always-whole>] | units | effective | invocation <path/options> | runtime-id <workflow file>" >&2
    exit 2
    ;;
esac

# The patterns' reader and `bazel query` are bazel_patterns.py's, beside this script; ci-ok's classes
# of ci.yaml's jobs, which say the job each output selects, are .github/scripts/ci_ok_classes.py's.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir:$script_dir/../.github/scripts${PYTHONPATH:+:$PYTHONPATH}" exec python3 - "$@" <<'PY'
import argparse
import ast
import functools
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

# yaml and bazel_patterns are imported where they are used, so the runtime-id and invocation verbs,
# which parse no YAML and ask Bazel nothing, import neither.

SELECT_DIR = Path(os.environ["BAZEL_SELECT_DIR"])
REACHED_DIR = Path(os.environ["BAZEL_REACHED_DIR"])
AFFECTED_DIR = Path(os.environ["BAZEL_AFFECTED_DIR"])
CI = Path(".github/workflows/ci.yaml")
WORKFLOWS = ".github/workflows/"
BAZEL_VERSION = ".bazelversion"
UNIT = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)(?:\[([1-9][0-9]*)\])?")
UNIT_KEY = re.compile(r"BAZEL_UNIT(_[2-9])?")
MACHINERY = {"bazel_units", "selector_failed"}
STEPS_PREFIX = "//.github/ci/jobs:"
STEPS_SUFFIX = "_steps"
RUN_SHAPE_FIELDS = {
    "setup-bazel": {"job": "", "restore-cache": "true", "restore-disk-cache": "true"},
    "bazel-test": {"job": None, "unit": "", "list-only": "false", "command": "test", "flags": ""},
}
BARE_FLAG_EXPRESSION = re.compile(r"(?<!\S)\$\{\{")
# The bazel-test inputs the invocation verb takes as options of their own names, with the action's
# defaults (its inputs: section): the units verb reads command and flags alone, as the run shape,
# and the effective verb reads all four for each pair.
INVOCATION_FIELDS = {"command": RUN_SHAPE_FIELDS["bazel-test"]["command"], "startup-flags": "",
                     "flags": RUN_SHAPE_FIELDS["bazel-test"]["flags"], "go-cpu-exec": ""}
# The bazel-test inputs that choose a run's work, not its shape, with the action's defaults: read
# only for the effective verb, so a runtime-selected leg never has to resolve for the units verb.
WORK_FIELDS = {"leg": "1", "changes": "", "always-whole": "false"}
# The files the test runtime identity hashes beside the calling workflow: the service images'
# digests and the runtime tools' versions.
RUNTIME_PINS = (".github/ci-images.yaml", ".github/ci-tools.yaml")
EFFECTIVE_SCHEMA = 1
# The annotation of a refusal that is .github/actions/bazel-test's own: resolve-leg speaks for the
# step that runs it.
ACTION_ERROR = "::error::bazel-test:"


def is_steps_target(label):
    return label.startswith(STEPS_PREFIX) and label.endswith(STEPS_SUFFIX)


def uses_action(step, name):
    """Whether a step runs the action <name>, one of .github/actions."""
    return str(step.get("uses", "")).endswith(f"/actions/{name}")


class Failed(Exception):
    """The first job cannot answer, so the selector fails open. <prefix>, where given, starts the
    refusal's ::error:: line in place of the verb's own `::error::bazel-select <verb>:`."""

    def __init__(self, message, prefix=None):
        super().__init__(message)
        self.prefix = prefix


class FailingParser(argparse.ArgumentParser):
    """A verb's argument parser: a refusal fails the verb (Failed) rather than exiting."""

    def error(self, message):
        raise Failed(message)


def unit_command(command):
    """<command> where it is one a unit is run with, test or build; Failed otherwise."""
    if command not in ("test", "build"):
        raise Failed(f"command is {command}, and a unit is run with test or build")
    return command


def flag_words(text):
    """The words of text as `read -r -a` splits a line: the first line alone, split on spaces and
    tabs, no word empty; complete Actions expression spans from the shared scanner stay intact
    inside their word."""
    line = text.split("\n", 1)[0]
    if "${{" not in line:
        return [word for word in re.split(r"[ \t]+", line) if word]
    from ci_router_outputs import substitute_embedded

    # Equal-length masks hide expression whitespace and preserve offsets into the original line.
    masked = substitute_embedded(line, lambda span: "_" * (span[3] - span[0]))
    return [line[word.start():word.end()] for word in re.finditer(r"[^ \t]+", masked)]


def output(pairs):
    """name=value lines to $GITHUB_OUTPUT, or to stdout where it is unset."""
    lines = "".join(f"{name}={value}\n" for name, value in pairs)
    target = os.environ.get("GITHUB_OUTPUT")
    if target:
        with open(target, "a") as handle:
            handle.write(lines)
    else:
        sys.stdout.write(lines)


def git(*args, check=True):
    done = subprocess.run(["git", *args], capture_output=True, text=True)
    if check and done.returncode != 0:
        raise Failed(f"git {' '.join(args)} exited {done.returncode}: {done.stderr.strip()}")
    return done


def pinned_bazel(commit):
    """The Bazel version the commit's .bazelversion pins (its text, less the white space around it),
    or None where the commit holds no .bazelversion."""
    done = git("show", f"{commit}:{BAZEL_VERSION}", check=False)
    return done.stdout.strip() if done.returncode == 0 else None


def load(path):
    """A YAML file's document, parsed once a process: no caller changes what it reads."""
    return parsed(str(path))


@functools.cache
def parsed(path):
    import yaml

    try:
        return yaml.safe_load(Path(path).read_text()) or {}
    except (OSError, yaml.YAMLError) as error:
        raise Failed(f"{path} cannot be read: {error}") from error


def called(path, seen=None):
    """The workflow files a job that calls <path> runs: <path> and every file it calls in turn."""
    seen = set() if seen is None else seen
    if path in seen:
        return seen
    seen.add(path)
    for job in (load(path).get("jobs") or {}).values():
        uses = str((job or {}).get("uses", ""))
        if uses.startswith("./" + WORKFLOWS):
            called(uses[2:], seen)
    return seen


def jobs_of_ci():
    return load(CI).get("jobs") or {}


def job_workflows():
    """Each job of ci.yaml and the workflow files it runs: ci.yaml for an inline job, else the
    file it calls and the files that one calls."""
    found = {}
    for job_id, job in jobs_of_ci().items():
        uses = str((job or {}).get("uses", ""))
        found[job_id] = called(uses[2:]) if uses.startswith("./" + WORKFLOWS) else {str(CI)}
    return found


def level_context(decision, inputs, top):
    """What a job's if:, with:, env: and steps read at one level of the call tree: its workflow's
    inputs and, with a decision context (the effective verb's), the run's github and, for a job of
    ci.yaml itself, needs.changes where the decision holds it."""
    context = {"inputs": inputs}
    if decision is not None:
        context["github"] = decision["github"]
        if "runner" in decision:
            context["runner"] = decision["runner"]
        if top and "needs" in decision:
            context["needs"] = decision["needs"]
    return context


def caller_inputs(path, owner, decision=None):
    """Workflow-call inputs on each path from this CI job to the unit's workflow, each with the
    callers on that path: each calling job's id, the job, the file it is in and the context its
    if: and with: read there (level_context).

    Runtime inputs are absent from the static context, not expression strings masquerading as
    values. Reading one refuses evaluation; only runner/cache/configuration reads must resolve.
    """
    from ci_router_outputs import workflow_inputs

    top_inputs = decision["inputs"] if decision is not None else {}
    if str(path) == str(CI):
        return [(top_inputs, [])]
    found = []

    def visit(caller_id, caller, where, inputs, seen, callers):
        uses = str(caller.get("uses", ""))
        if not uses.startswith("./" + WORKFLOWS) or uses[2:] in seen:
            return
        context = level_context(decision, inputs, where == str(CI))
        callers = callers + [(caller_id, caller, where, context)]
        destination = uses[2:]
        document = load(destination)
        passed = workflow_inputs(document, caller.get("with") or {}, context)
        if destination == str(path):
            found.append((passed, callers))
        else:
            for child_id, child in (document.get("jobs") or {}).items():
                visit(child_id, child or {}, destination, passed, seen | {destination}, callers)

    visit(owner, jobs_of_ci()[owner], str(CI), top_inputs, set(), [])
    if not found:
        raise Failed(f"{owner}: no workflow_call path reaches {path}")
    return found


def run_contexts(path, sub, owner, decision=None):
    """Finite matrix shapes, keeping irrelevant runtime-selected leg axes symbolic, each with the
    callers of its call path. With a decision context, an axis that reads a runtime input resolves
    from the run's facts, and one the run shape does not read that resolves to no array (a unit
    the answer did not list) stays symbolic as well, since its job is then one its gates do not
    admit."""
    from ci_router_outputs import Evaluator, Refused, Unknown, interpolate, resolved_matrix

    # Track only the inputs run_of reads. In particular, bazel-test's changes and leg choose
    # work on this run; they cannot change its runner, cache ownership or build configuration.
    shape = [sub.get("runs-on", "")]
    for step in sub.get("steps") or []:
        if not isinstance(step, dict):
            continue
        for action, fields in RUN_SHAPE_FIELDS.items():
            if uses_action(step, action):
                shape.extend((step.get("with") or {}).get(field, "") for field in fields)
                break
    needed = set(re.findall(r"\bmatrix\.([A-Za-z0-9_-]+)", json.dumps(shape), re.I))
    for inputs, callers in caller_inputs(path, owner, decision):
        context = level_context(decision, inputs, str(path) == str(CI))
        matrix, held = (sub.get("strategy") or {}).get("matrix", {}), {}
        if decision is not None and not needed and isinstance(matrix, str):
            try:
                whole = interpolate(matrix, Evaluator(context))
            except Refused:
                whole = {}
            if not isinstance(whole, dict):
                matrix, held = {}, {"matrix": matrix}
        if decision is not None and isinstance(matrix, dict):
            matrix = dict(matrix)
            for key, written in list(matrix.items()):
                if key in needed or key in ("include", "exclude"):
                    continue
                try:
                    resolved = interpolate(written, Evaluator(context))
                except Refused:
                    continue
                if not isinstance(resolved, list):
                    held[key] = matrix.pop(key)
        try:
            variants, unresolved = resolved_matrix(matrix, Evaluator(context))
        except Refused as error:
            raise Failed(f"{path}: cannot resolve a run-shape matrix: {error}") from error
        unresolved = {**held, **unresolved}
        for key in needed:
            if key in unresolved:
                raise Failed(f"{path}: matrix.{key} affects the run shape but cannot be resolved: {unresolved[key]!r}")
        for row in variants:
            runtime = dict(unresolved)
            if isinstance(row, Unknown):
                runtime["matrix"] = row.description
            else:
                runtime.update({key: value.description for key, value in row.items()
                                if isinstance(value, Unknown) and key not in runtime})
            yield {**context, "matrix": row}, runtime, callers


def read_units(runs=None, decision=None):
    """{job: {unit: {"legs": n, "patterns": [...]}}} from every BAZEL_UNIT the workflows of
    ci.yaml's jobs write (the header says how), each checked: the job it names is a job of ci.yaml that
    runs that workflow, its targets are not empty, and one unit is written one way. Where runs is
    a dict, it gets {job: {unit: [(run, read), ...]}}: each sub-job that writes the unit and what
    it read there (run_of), with the callers of its call path in the read; and each bazel-test
    step is checked to run a unit its sub-job's BAZEL_UNIT names. A decision context (the
    effective verb's) is the one each run's inputs and matrix are read in (run_contexts); the units
    verb gives none."""
    workflows = job_workflows()
    units, problems = {}, []
    for path in sorted(set().union(*workflows.values())):
        for sub_id, sub in (load(path).get("jobs") or {}).items():
            env = (sub or {}).get("env") or {}
            declared = set()
            for key, value in env.items():
                own = UNIT_KEY.fullmatch(str(key))
                if not own:
                    continue
                where = f"{path} job {sub_id} {key}"
                match = UNIT.fullmatch(str(value).strip())
                if not match:
                    problems.append(f"{where} is {value!r}, which is no <ci.yaml job>/<unit>[<legs>]")
                    continue
                job, unit, legs = match.group(1), match.group(2), int(match.group(3) or 1)
                declared.add(unit)
                patterns = str(env.get("BAZEL_TARGETS" + (own.group(1) or ""), "")).split()
                if job not in workflows or path not in workflows[job]:
                    problems.append(f"{where} names {job}, which is no job of {CI} that runs {path}")
                    continue
                if not patterns or all(p.startswith("-") for p in patterns):
                    problems.append(f"{where}: its BAZEL_TARGETS names no target")
                    continue
                entry = {"legs": legs, "patterns": patterns}
                earlier = units.setdefault(job, {}).get(unit)
                if earlier is not None and earlier != entry:
                    problems.append(f"{where} writes {job}/{unit} again, and otherwise than before")
                    continue
                units[job][unit] = entry
                if runs is not None:
                    unit_runs = runs.setdefault(job, {}).setdefault(unit, [])
                    for context, unresolved, callers in run_contexts(path, sub, job, decision):
                        run, read = run_of(path, sub_id, sub, unit, job, context, unresolved)
                        unit_runs.append((run, {**read, "callers": callers}))
            if runs is not None:
                # A bazel-test step must run a unit that a BAZEL_UNIT of its own sub-job names:
                # if the step's if: reads the unit in bazel_units, the step never runs; if it has
                # no if:, it finds no leg file and no unit to run whole, and fails.
                for step in (sub or {}).get("steps") or []:
                    if not isinstance(step, dict) or not uses_action(step, "bazel-test"):
                        continue
                    unit = str((step.get("with") or {}).get("unit", ""))
                    if unit not in declared:
                        problems.append(f"{path} job {sub_id} runs .github/actions/bazel-test for unit {unit!r}, "
                                        "which no BAZEL_UNIT of the job names")
    if problems:
        raise Failed("the units cannot be read: " + "; ".join(problems))
    return units


def run_of(path, sub_id, sub, unit, owner, context, unresolved):
    """One concrete runner/cache/configuration shape of a sub-job's unit, and what it read there:
    the sub-job and the context, its setup-bazel steps and, for each bazel-test step that runs the
    unit, the step's index, the step and its flags as the context resolves them, each list in the
    order of the run's. The effective verb's run_detail reads the rest of each step from those."""
    from ci_router_outputs import Evaluator, Refused, Unknown, input_enabled, interpolate

    def value(text, strict=True):
        try:
            return str(interpolate(text, Evaluator(context)))
        except Refused as error:
            if strict:
                raise Failed(f"{path} job {sub_id}: cannot resolve run shape {text!r}: {error}") from error
            return str(text)

    def fields_of(step, action):
        given = step.get("with") or {}
        return {name: given.get(name, owner if default is None else default)
                for name, default in RUN_SHAPE_FIELDS[action].items()}

    steps = [(index, step) for index, step in enumerate(sub.get("steps") or [], 1) if isinstance(step, dict)]
    setup_steps = [step for _, step in steps if uses_action(step, "setup-bazel")]
    setup_calls = []
    for step in setup_steps:
        given = fields_of(step, "setup-bazel")
        setup_calls.append({"job": value(given["job"]),
                            "restore_cache": input_enabled(value(given["restore-cache"])),
                            "restore_disk_cache": input_enabled(value(given["restore-disk-cache"]))})
    runs_unit, read_steps = [], []
    for index, step in steps:
        if not uses_action(step, "bazel-test"):
            continue
        given = fields_of(step, "bazel-test")
        if (value(given["unit"]) == unit
                and value(given["job"]) == owner
                and value(given["list-only"]).strip().lower() != "true"):
            flags = str(given["flags"] or "")
            # Runtime test filters do not change cache-fill's build configuration. A dynamic
            # configuration, matrix value or whole flags token can, and must resolve.
            strict = ("matrix." in flags or bool(re.search(r"--config=\S*\$\{\{", flags))
                      or bool(BARE_FLAG_EXPRESSION.search(flags)))
            flags = value(flags, strict=strict)
            if BARE_FLAG_EXPRESSION.search(flags):
                raise Failed(f"{path} job {sub_id}: flags still contain an unresolved expression: {flags!r}")
            runs_unit.append({"command": value(given["command"] or RUN_SHAPE_FIELDS["bazel-test"]["command"]),
                              "flags": flags.split()})
            read_steps.append((index, step, flags))
    matrix = context["matrix"]
    concrete = {key: value for key, value in matrix.items() if not isinstance(value, Unknown)} if isinstance(matrix, dict) else {}
    run = {"workflow": str(path), "job": sub_id, "runs_on": value(sub.get("runs-on", "")),
           "matrix": concrete, "unresolved_matrix": unresolved,
           "setup_bazel": bool(setup_steps), "restore_cache": any(call["restore_cache"] for call in setup_calls),
           "setup_bazel_calls": setup_calls, "steps": runs_unit}
    restore_steps = [(index, step) for index, step in steps
                     if (uses := str(step.get("uses", "")).strip()) == "actions/cache/restore"
                     or uses.startswith("actions/cache/restore@")]
    return run, {"sub": sub, "context": context, "setup_steps": setup_steps, "steps": read_steps,
                 "cache_restore_steps": restore_steps}


def answered_outputs():
    """The outputs of the changes job this script answers, in the file's order."""
    from ci_ok_classes import select_reads

    changes = (jobs_of_ci().get("changes") or {}).get("outputs") or {}
    answered = []
    for value in changes.values():
        for read in sorted(select_reads(str(value))):
            if read not in answered and read not in MACHINERY:
                answered.append(read)
    return answered


def selections(answered):
    """{output: [job, ...]}: the jobs each answered output selects, as ci-ok reads them
    (`selected_by` of .github/scripts/ci-ok-classes.jq, through ci_ok_classes.py), so this answer
    and ci-ok's verdict never read a job's output two ways. An answered output that selects no job
    is a step gate."""
    # Imported here and not above: the answer and the effective verb alone read the classes, and
    # the verbs .github/actions/bazel-test runs in every job (runtime-id, resolve-leg, leg and
    # invocation) do not import them.
    from ci_ok_classes import Unreadable, classes

    try:
        selected_by = classes(load(CI))["selected_by"]
    except Unreadable as error:
        raise Failed(f"ci-ok's classes cannot be read off {CI}: {error}") from error
    selects = {}
    for job_id, output in selected_by.items():
        output = output.lower()
        if output in answered:
            selects.setdefault(output, []).append(job_id)
    return selects


def query(text):
    """The labels bazel query prints for text, sorted and each once; Failed where it fails."""
    import bazel_patterns

    try:
        return sorted(set(bazel_patterns.query(text)))
    except bazel_patterns.QueryFailed as error:
        raise Failed(str(error)) from error


def share(labels, legs, leg):
    """Leg <leg> (from 1) of <legs> contiguous runs of equal count, the first ones one longer."""
    used = min(legs, len(labels))
    if leg > used:
        return []
    base, extra = divmod(len(labels), used)
    start = (leg - 1) * base + min(leg - 1, extra)
    return labels[start:start + base + (1 if leg <= extra else 0)]


def whole_body(patterns):
    """The leg file of a unit run whole, as the first job writes it: the line `whole` and the
    unit's patterns, one a line."""
    return "whole\n" + "".join(f"{pattern}\n" for pattern in patterns)


def labels_in(path):
    try:
        text = Path(path).read_text()
    except OSError as error:
        raise Failed(f"{path} cannot be read: {error}") from error
    return {line.strip() for line in text.splitlines() if line.strip() and not line.startswith("#")}


# ------------------------------------------------------------------ plan
def plan():
    # A plan that fails leaves no record, and no answer or export of an earlier run stands beside it.
    for name in ("plan.json", "answer.json", "effective.json"):
        (SELECT_DIR / name).unlink(missing_ok=True)
    fields = json.loads(Path(os.environ["EVENT_FIELDS"]).read_text())
    event = fields.get("event_name") or ""
    two_builds = bool(os.environ.get("TWO_BUILDS_ALONE"))
    formal_models = bool(os.environ.get("FORMAL_MODELS_ALONE"))
    every_job = bool(os.environ.get("EVERY_JOB"))
    base = os.environ.get("BASE", "")
    head = os.environ.get("HEAD", "")
    record = {"event": event, "base": base, "head": head, "whole_jobs": {}, "changed_workflows": []}
    if two_builds:
        record.update(mode="two-builds", why="two-builds-previous runs the two-build job alone")
    elif formal_models:
        record.update(mode="formal-models", why="formal-models-deep runs the formal-models job alone")
    elif every_job:
        record.update(mode="every-job", why="this run selects every job")
    elif event == "local" and not base and head:
        # A run outside CI with no base names why in NO_BASE_REASON; the plan keeps that reason as
        # it is given and takes no other commit for the base.
        reason = os.environ.get("NO_BASE_REASON", "")
        if not reason:
            raise Failed("this local run names no base, and NO_BASE_REASON does not say why")
        record["head"] = git("rev-parse", f"{head}^{{commit}}").stdout.strip()
        record.update(base=None, base_fact=reason, mode="no-base",
                      why=f"this local run has no base to compare the head with: {reason}")
    else:
        if not base or not head:
            raise Failed(f"this {event} run names no base or no head (base {base!r}, head {head!r})")
        if git("cat-file", "-e", f"{base}^{{commit}}", check=False).returncode != 0:
            fetched = subprocess.run([os.environ["FETCH_IF_SHALLOW"], "--depth=1", "--no-tags", "origin", base],
                                     capture_output=True, text=True)
            if fetched.returncode != 0:
                raise Failed(f"the base {base} is not in the checkout and cannot be fetched: {fetched.stderr.strip()}")
        base = record["base"] = git("rev-parse", f"{base}^{{commit}}").stdout.strip()
        head = record["head"] = git("rev-parse", f"{head}^{{commit}}").stdout.strip()
        changed = [line for line in git("diff", "--name-only", base, head, "--", WORKFLOWS).stdout.splitlines() if line]
        record["changed_workflows"] = changed
        # The local event selects as a pull request, so it takes a pull request's rules here too.
        pull_request_like = event != "merge_group"
        base_bazel, head_bazel = pinned_bazel(base), pinned_bazel(head)
        if git("cat-file", "-e", f"{base}:MODULE.bazel", check=False).returncode != 0:
            record.update(mode="no-workspace",
                          why=f"the base {base[:12]} holds no MODULE.bazel, so there is no graph to compare the head with")
        elif base_bazel != head_bazel:
            record.update(mode="bazel-version",
                          why=f"{BAZEL_VERSION} pins Bazel {base_bazel or 'in no file'} at the base and "
                              f"{head_bazel or 'in no file'} at the head, and bazel-diff would hash the base with "
                              "the base's Bazel, which is not the one setup-bazel verified")
        elif event == "merge_group" and changed:
            record.update(mode="workflow", why=f"this merge group changes {', '.join(changed)} under {WORKFLOWS}")
        elif pull_request_like and str(CI) in changed:
            record.update(mode="workflow", why=f"this change edits {CI}")
        else:
            record.update(mode="query", why="bazel-diff between the base and the head")
            if pull_request_like:
                for job_id, files in job_workflows().items():
                    hit = sorted(set(changed) & (files - {str(CI)}))
                    if hit:
                        record["whole_jobs"][job_id] = f"{', '.join(hit)}, which runs this job, changed"
    SELECT_DIR.mkdir(parents=True, exist_ok=True)
    (SELECT_DIR / "plan.json").write_text(json.dumps(record, indent=2) + "\n")
    mode = record["mode"]
    print(f"bazel-select plan: {mode}: {record['why']}")
    for job_id, why in record["whole_jobs"].items():
        print(f"bazel-select plan: {job_id} runs whole: {why}")
    output([("mode", mode), ("query", "true" if mode == "query" else ""),
            ("base", record["base"] or ""), ("head", record["head"])])


# ------------------------------------------------------------------ answer
# The modes that run one job alone, whole, each with the output that selects that job: the
# two-build job for two-builds-previous, and formal-models for formal-models-deep.
ALONE = {"two-builds": "dispatch_two_builds", "formal-models": "formal_models"}


def outcomes():
    found = {}
    for word in os.environ.get("OUTCOMES", "").split():
        step, _, outcome = word.partition("=")
        found[step] = outcome
    return found


def machinery_outputs(listed, mode):
    """The select step's bazel_units and selector_failed, from the units listed and the mode."""
    return {"bazel_units": json.dumps(listed, separators=(",", ":"), sort_keys=True),
            "selector_failed": "true" if mode == "failed" else "false"}


def answer():
    from bazel_patterns import Graph, expression

    answered = answered_outputs()
    failure = None
    try:
        units = read_units()
    except Failed as error:
        units, failure = {}, str(error)
    selects = {}
    if failure is None:
        try:
            selects = selections(answered)
        except Failed as error:
            failure = str(error)
    jobs_by_output = {name: selects.get(name, []) for name in answered}
    gates = [name for name in answered if not jobs_by_output[name]]
    record = None
    if failure is None:
        try:
            record = json.loads((SELECT_DIR / "plan.json").read_text())
        except (OSError, ValueError) as error:
            failure = f"the plan step left no plan ({error})"
    if failure is None and outcomes().get("plan", "success") != "success":
        failure = f"the plan step ended {outcomes()['plan']}"
    mode = record["mode"] if record else "failed"
    if failure is None:
        if mode in ALONE:
            wanted = set(jobs_by_output.get(ALONE[mode], []))
            missing = sorted(wanted - set(units))
        else:
            missing = sorted({job for jobs in jobs_by_output.values() for job in jobs} - set(units))
        gate_units = {unit.replace("-", "_") for job in units.values() for unit in job}
        missing_gates = [name for name in gates if name not in gate_units]
        if missing or missing_gates:
            failure = ("no BAZEL_UNIT names " + ", ".join(
                [f"the job {job}, which an output of changes selects" for job in missing]
                + [f"the unit {name.replace('_', '-')}, which answers the step gate {name}" for name in missing_gates]))
    whole, whole_units, ran = {}, {}, {}
    # The steps the plan ran must each have succeeded: the Bazel setup and the query, which run in
    # the query mode alone.
    if failure is None and mode == "query":
        steps = outcomes()
        for step in ("setup", "affected"):
            if steps.get(step) != "success":
                failure = f"the {step} step ended {steps.get(step) or 'without running'}"
                break
        if failure is None:
            try:
                reached = labels_in(AFFECTED_DIR / "reached.txt")
                raw = labels_in(AFFECTED_DIR / "bazel-diff.txt")
                todo = []
                for job, job_units in units.items():
                    steps_target = f"{STEPS_PREFIX}{job}{STEPS_SUFFIX}"
                    if job in record["whole_jobs"]:
                        whole[job] = record["whole_jobs"][job]
                    elif steps_target in reached:
                        whole[job] = f"{steps_target}, this job's own step files, is reached"
                    if job in whole or not (reached or raw):
                        continue
                    todo.append((job, job_units))
                if todo:
                    # One whole-graph query for every test unit; a second (//...) only if the first
                    # gives some unit no tests (a build unit, or a unit with a pattern the first
                    # cannot read); per-unit query only as a fallback for patterns Graph.names
                    # cannot read or that match nothing in the whole-graph sets.
                    every_test = Graph(query('tests("//...")'))
                    every_rule = None
                    for job, job_units in todo:
                        for unit, entry in job_units.items():
                            is_test_unit = True
                            tests = every_test.evaluate(entry["patterns"], every_positive_names=True)
                            if tests:
                                hit = sorted(tests & reached)
                            else:
                                if every_rule is None:
                                    every_rule = Graph(query('"//..."'))
                                rules = every_rule.evaluate(entry["patterns"], every_positive_names=True)
                                if rules is not None and not (rules & every_test.labels):
                                    is_test_unit = False
                                    hit = sorted(rules & raw)
                                else:
                                    fallback = query(f"tests({expression(entry['patterns'])})")
                                    if fallback:
                                        hit = sorted(set(fallback) & reached)
                                    else:
                                        is_test_unit = False
                                        hit = sorted(set(query(expression(entry["patterns"]))) & raw)
                            reached_steps = [label for label in hit if is_steps_target(label)] if is_test_unit else []
                            if reached_steps:
                                be = "is" if len(reached_steps) == 1 else "are"
                                whole_units.setdefault(job, {})[unit] = (
                                    f"{', '.join(reached_steps)}, this unit's own step files, {be} reached"
                                )
                            elif hit:
                                ran.setdefault(job, {})[unit] = hit
            except Failed as error:
                failure = str(error)
    elif failure is None and mode in ALONE:
        for job in jobs_by_output.get(ALONE[mode], []):
            whole[job] = record["why"]
    elif failure is None:
        whole = {job: record["why"] for job in units}
    if failure is not None:
        mode = "failed"
        ran = {}
        whole_units = {}
        whole = {job: f"the first job could not answer, so every job runs whole: {failure}" for job in units}
        print(f"::error::bazel-select: {failure}; every job runs whole, and selector_failed=true fails ci-ok")

    # The files of bazel-reached and the leg lists, in a directory that holds no earlier answer's.
    if REACHED_DIR.exists():
        shutil.rmtree(REACHED_DIR)
    listed = {}
    for job, job_units in sorted(units.items()):
        for unit, entry in sorted(job_units.items()):
            folder = REACHED_DIR / job
            if job in whole or unit in whole_units.get(job, {}):
                legs = list(range(1, entry["legs"] + 1))
                body = whole_body(entry["patterns"])
                folder.mkdir(parents=True, exist_ok=True)
                for leg in legs:
                    (folder / f"{unit}.{leg}.txt").write_text(body)
            elif unit in ran.get(job, {}):
                labels = ran[job][unit]
                legs = list(range(1, min(entry["legs"], len(labels)) + 1))
                folder.mkdir(parents=True, exist_ok=True)
                for leg in legs:
                    (folder / f"{unit}.{leg}.txt").write_text("".join(f"{label}\n" for label in share(labels, entry["legs"], leg)))
            else:
                continue
            listed.setdefault(job, {})[unit] = legs
    REACHED_DIR.mkdir(parents=True, exist_ok=True)

    # On a run that cannot answer, every output is true, a job with no unit listed among
    # them, so every job starts and ci-ok reads selector_failed.
    values = []
    listed_units = {unit.replace("-", "_") for job in listed.values() for unit in job}
    for name in answered:
        if mode == "failed":
            values.append((name, "true"))
        elif jobs_by_output[name]:
            values.append((name, "true" if any(job in listed for job in jobs_by_output[name]) else "false"))
        else:
            values.append((name, "true" if name in listed_units else "false"))
    values.extend(machinery_outputs(listed, mode).items())
    output(values)

    SELECT_DIR.mkdir(parents=True, exist_ok=True)
    summary = {"mode": mode, "why": failure if mode == "failed" else (record or {}).get("why", ""),
               "whole": whole, "whole_units": whole_units,
               "reached": {job: {u: len(l) for u, l in us.items()} for job, us in ran.items()},
               "units": listed, "outputs": dict(values[:-2])}
    (SELECT_DIR / "answer.json").write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
    print(f"bazel-select answer: {mode}; {len(listed)} job(s) with units to run")
    for job in sorted(listed):
        how = f"whole ({whole[job]})" if job in whole else "reached"
        parts = []
        for u, legs in sorted(listed[job].items()):
            why = whole_units.get(job, {}).get(u)
            parts.append(f"{u} {legs} (whole: {why})" if why else f"{u} {legs}")
        print(f"bazel-select answer: {job}: {how}: " + ", ".join(parts))


# ------------------------------------------------------------------ leg
def leg_lines(path):
    return [line.strip() for line in Path(path).read_text().splitlines() if line.strip()]


def leg_labels(lines, legs, number, command, ask=query):
    """The targets leg <number> of <legs> runs of a leg file's lines, as the leg verb prints them:
    the lines as they stand, or, for a file that reads `whole` and then patterns, the leg's share of
    tests(<patterns>) (command test) or the patterns themselves on leg 1 (command build). A file of
    no label, and leg 1 of a built whole file of no pattern, give one empty line, which the verb
    prints and Bazel is handed as the leg's pattern file. `ask` is the query it asks."""
    if lines[:1] != ["whole"]:
        return lines or [""]
    patterns = lines[1:]
    if command == "build":
        return (patterns or [""]) if number == 1 else []
    from bazel_patterns import expression

    return share(ask(f"tests({expression(patterns)})"), legs, number)


def leg(path, legs, number, command):
    labels = leg_labels(leg_lines(path), int(legs), int(number), command)
    if labels:
        print("\n".join(labels))


# ------------------------------------------------------------------ resolve-leg
def changes_result(changes):
    """changes' result from the bazel-test step's `changes` input: "" where none was handed in,
    else the `result` of the toJSON(needs.changes) it holds; Failed where it holds none."""
    if not changes:
        return ""
    try:
        handed = json.loads(changes)
    except ValueError:
        handed = None
    result = handed.get("result") if isinstance(handed, dict) else None
    if not isinstance(result, str):
        raise Failed("the input changes holds no toJSON(needs.changes) with a result, so this leg cannot tell "
                     "whether the first job succeeded", ACTION_ERROR)
    return result


def _whole_leg(units, job, unit, out, source, why, refusal_prefix):
    """Write one leg's whole-unit patterns, retaining its source and refusal context."""
    try:
        known = read_units({}) if units is None else units
    except Failed as error:
        raise Failed(str(error), "::error::bazel-select units:") from error
    entry = known.get(job, {}).get(unit)
    if entry is None:
        raise Failed(f"{refusal_prefix}no BAZEL_UNIT of the workflows names {job}/{unit}, so this leg has no "
                     "patterns to run whole", ACTION_ERROR)
    file = Path(out) / "whole.txt"
    file.write_text(whole_body(entry["patterns"]))
    return {"source": source, "why": why, "legs": entry["legs"], "file": str(file)}


def resolve_leg(reached, job, unit, leg, changes, download, out, list_only="false", always_whole="false", units=None):
    """Which file leg <leg> of <job>/<unit> reads, as .github/actions/bazel-test decides it before
    it runs the leg verb on that file: the one place that rule is written, which the action runs as
    the resolve-leg verb and the effective verb calls. <changes> is the step's `changes` input
    ("" where none was handed in), <download> the outcome of the leg's download of bazel-reached
    into <reached>, <out> the leg's own directory and <list-only> the step's `list-only` input.

    A step that is not list-only, in a leg whose list-only step already read its targets into
    <out>, runs those (source list-only, legs as that step wrote them). Otherwise <always_whole>
    true runs the unit whole (source whole, why None), ignoring the artifact and download outcome.
    Otherwise the leg runs its share of the unit whole, on the unit's patterns and legs as the
    workflows write them (source
    whole-unlisted, why the reason), where changes ended other than success, where no changes was
    handed in and the download failed, or where bazel-reached holds no file for the leg: it reads
    the whole.txt this writes into <out>. Otherwise it reads its file (source listed, or whole for
    a file that reads `whole`), whose legs are the unit's files in bazel-reached. Failed, as the
    action's own refusal, where changes holds no result (before anything else, the list-only rerun
    included), where changes succeeded and the download did not unless <always_whole> is true
    (the other legs run their own files, and this leg's share of the unit whole could leave out a
    target its file named),
    and where no BAZEL_UNIT names the unit; Failed as the units verb where the units cannot be
    read."""
    result = changes_result(changes)
    listed = Path(out) / "listed.txt"
    if list_only != "true" and listed.is_file():
        legs = int((Path(out) / "listed-legs.txt").read_text())
        return {"source": "list-only", "why": None, "legs": legs, "file": str(listed)}
    if always_whole == "true":
        return _whole_leg(units, job, unit, out, source="whole", why=None, refusal_prefix="")
    folder = Path(reached) / job
    file = folder / f"{unit}.{leg}.txt"
    whole = None
    if result and result != "success":
        whole = f"ci.yaml's first job (changes) ended {result}"
    elif download != "success" and result:
        raise Failed(f"the download of the artifact bazel-reached ended {download or 'unknown'} while ci.yaml's "
                     f"first job succeeded, so this leg cannot read its targets, and its share of {job}/{unit} "
                     "whole could leave out a target another leg does not run", ACTION_ERROR)
    elif download != "success":
        whole = "no changes was handed in and the artifact bazel-reached did not download"
    elif not file.is_file():
        whole = f"the artifact bazel-reached holds no {job}/{unit}.{leg}.txt"
    if whole is None:
        # Every leg of the unit has a file, so the files say how many legs the unit spreads over.
        # The leg is a number, so the files of a unit named this one's name, a dot and more
        # (foo.bar beside foo) are not counted.
        own = re.compile(re.escape(unit) + r"\.[0-9]+\.txt")
        legs = sum(1 for name in os.listdir(folder) if own.fullmatch(name))
        source = "whole" if leg_lines(file)[:1] == ["whole"] else "listed"
        return {"source": source, "why": None, "legs": legs, "file": str(file)}
    return _whole_leg(units, job, unit, out, source="whole-unlisted", why=whole, refusal_prefix=f"{whole}, and ")


# ------------------------------------------------------------------ runtime-id
def runtime_id(workflow):
    """LEGION_TEST_RUNTIME_ID for a bazel-test step whose workflow input is <workflow>: the sha256
    of the lines `sha256sum -- <workflow> .github/ci-images.yaml .github/ci-tools.yaml` prints, each
    `<sha256>  <name>` with the name as given, read from the checkout's root."""
    path = Path(workflow)
    if not workflow or not path.is_file() or path.stat().st_size == 0:
        raise Failed(f"workflow must name a non-empty file: {workflow}")
    lines = []
    for name in (workflow, *RUNTIME_PINS):
        # sha256sum escapes a name that holds a backslash or a newline; no workflow path does.
        if "\\" in name or "\n" in name:
            raise Failed(f"{name!r} holds a backslash or a newline, which sha256sum writes escaped")
        try:
            digest = hashlib.sha256(Path(name).read_bytes()).hexdigest()
        except OSError as error:
            raise Failed(f"{name} cannot be read: {error}") from error
        lines.append(f"{digest}  {name}\n")
    return hashlib.sha256("".join(lines).encode()).hexdigest()


# ------------------------------------------------------------------ effective
# A bare --test_env=NAME, which forwards NAME from the environment Bazel is started in.
TEST_ENV_FORWARD = re.compile(r"--test_env=([A-Za-z_][A-Za-z0-9_]*)")


def gate(holder, context, where):
    """One if: as a record: true or false where it reads only facts the context holds, as
    ci_router_outputs.runs reads it; null, with the refusal, where it reads one the context lacks."""
    from ci_router_outputs import Evaluator, Refused, runs

    try:
        admitted, why = runs(holder, Evaluator(context), where), None
    except Refused as error:
        admitted, why = None, str(error)
    return {"where": where, "if": holder.get("if"), "admitted": admitted, "unresolved": why}


def admitted_of(admission):
    """Whether every gate on a path admits it: false where one gate is false, else null where one
    cannot be read, else true."""
    marks = [record["admitted"] for record in admission]
    return False if False in marks else None if None in marks else True


def env_values(block, context):
    """An env: (or with:) block's values over the context: each as text, or None where it reads a
    fact the context does not hold."""
    from ci_router_outputs import Evaluator, Refused, interpolate, text_of

    values = {}
    for name, written in (block or {}).items():
        try:
            values[str(name)] = text_of(interpolate(written, Evaluator(context)))
        except Refused:
            values[str(name)] = None
    return values


def sub_job_admission(gates, sub_id, sub, path, context):
    """The gates on a sub-job's call path, then its own if: as a gate."""
    return [*gates, gate(sub, context, f"job {sub_id} of {path}")]


def sub_job_env(path, sub, context):
    """The env: of a sub-job's workflow and of the sub-job itself, each over the context."""
    return {"workflow": env_values(load(path).get("env"), context), "job": env_values(sub.get("env"), context)}


def event_outputs(fields):
    """The outputs event-fields writes to $GITHUB_OUTPUT for these fields, as bazel/event-outputs.jq
    writes them for both verbs: pull_request (true, or empty) and labels (the labels as JSON, [] on
    a run that does not select as a pull request). The effective verb gives them as the event
    step's for the local event, whose fields event-fields --local prints and whose step output it
    writes nowhere."""
    program = os.environ["EVENT_OUTPUTS"]
    done = subprocess.run(["jq", "-r", "-f", program], input=json.dumps(fields), capture_output=True, text=True)
    if done.returncode != 0:
        raise Failed(f"{program} cannot be run over the event fields: {done.stderr.strip() or f'exit {done.returncode}'}")
    return dict(line.partition("=")[::2] for line in done.stdout.splitlines())


def decision_context(fields, answer_record, document, written, runner=None, base=""):
    """The facts CI's own expressions read on this run, as the header's effective verb says, and
    ci.yaml's changes outputs over them: (decision context, the select step's outputs, the event
    step's outputs, the changes outputs, and why they could not be read). Where the changes job's
    steps or outputs read a fact the run does not give, the event step's and the changes outputs
    are None and the reason is given; otherwise the reason is None. <written> is event_outputs'
    reading of the fields."""
    from ci_router_outputs import Refused, changes_context, github_context, output_values, run_steps, text_of

    event = fields.get("event_name") or ""
    if event == "local":
        facts = {"run_attempt": "1"}
    else:
        facts = {key: value for key, value in (("ref", fields.get("ref")), ("sha", fields.get("sha")),
                                               ("run_id", os.environ.get("GITHUB_RUN_ID")),
                                               ("run_attempt", os.environ.get("GITHUB_RUN_ATTEMPT"))) if value}
    pull_request = fields.get("pull_request") or {}
    github = github_context(event, facts, pull_request, pull_request.get("labels") or [],
                            (fields.get("merge_group") or {}).get("base_sha"))
    given = ([f"{name}={text_of(value)}" for name, value in (fields.get("inputs") or {}).items()]
             if event == "workflow_dispatch" else [])
    # The select step's outputs as the answer wrote them.
    select = {**answer_record["outputs"], **machinery_outputs(answer_record["units"], answer_record["mode"])}
    # The local event has no payload to run the event or base step over, so their outputs are the
    # ones event-fields and plan wrote; every other event runs the steps as ci_router_outputs does.
    steps = {"event": written} if event == "local" else {}
    decision = {"github": github, "inputs": {}}
    if runner is not None:
        decision["runner"] = runner
    try:
        context = changes_context(document, github, given, runner=runner)
        decision["inputs"] = context["inputs"]
        run_steps(document["jobs"]["changes"], context, select, base, steps)
        if event == "local":
            context["steps"]["base"] = {"outputs": {"sha": base}, "outcome": "success"}
        events = dict(context["steps"].get("event", {}).get("outputs") or {})
        values = output_values(document, context)
    except Refused as error:
        return decision, select, None, None, str(error)
    decision["needs"] = {"changes": {"result": "success", "outputs": values}}
    return decision, select, events, values, None


def ci_ok_class(classified, job_id):
    """A job's class as ci-ok reads it off its if: (ci_ok_classes.py), or None where it cannot."""
    if classified is None:
        return None
    if job_id in classified["selected_by"]:
        return f"selected_by:{classified['selected_by'][job_id]}"
    if job_id in classified["always_run"]:
        return "always_run"
    return "unclassified" if job_id in classified["unclassified"] else "exempt"


def call_gates(callers):
    """The if: of each job on a call path (caller_inputs' callers) as a gate, from ci.yaml's down."""
    return [gate(caller, context, f"job {caller_id} of {where}") for caller_id, caller, where, context in callers]


def run_detail(run, read):
    """A run of the units reader (run_of) as effective.json reads it, from what the run read: its
    `detail`, the gates of its call path and of its own if: and the env: of its workflow and
    sub-job; each setup call's export_go_env; and each step's flags as flag_words splits them, its
    startup-flags and go-cpu-exec, every invocation field still unresolved, and a `detail` of where
    it is, its if: as a gate, its env:, its workflow input (read with job.workflow_file_path, the
    file that defines the sub-job) and its work inputs (WORK_FIELDS), each the text it
    evaluates to or the written text where it cannot."""
    from ci_router_outputs import Evaluator, Refused, interpolate, text_of

    path, sub_id, sub, context = run["workflow"], run["job"], read["sub"], read["context"]

    def loose(text, extra=None):
        try:
            return text_of(interpolate(text_of(text), Evaluator({**context, **(extra or {})})))
        except Refused:
            return text_of(text)

    calls = []
    for call, step in zip(run["setup_bazel_calls"], read["setup_steps"], strict=True):
        # The action exports the Go environment only for the exact text true.
        export = loose((step.get("with") or {}).get("export-go-env", "false"))
        calls.append({**call, "export_go_env": None if "${{" in export else export == "true"})
    # Each admitted actions/cache/restore step with its resolved positive paths, each written line
    # resolved once, so one unknown path cannot hide the others. A step reads those restored before it.
    restored = []
    for restore_index, restore_step in read["cache_restore_steps"]:
        if gate(restore_step, context, f"step {restore_index} of job {sub_id} of {path}")["admitted"] is not True:
            continue
        resolved_paths = set()
        for line in text_of((restore_step.get("with") or {}).get("path", "")).splitlines():
            for resolved in loose(line).splitlines():
                resolved = resolved.strip()
                if resolved and not resolved.startswith("!") and "${{" not in resolved:
                    resolved_paths.add(resolved)
        restored.append((restore_index, resolved_paths))
    steps = []
    for entry, (index, step, flags) in zip(run["steps"], read["steps"], strict=True):
        written = step.get("with") or {}
        texts = {"command": entry["command"], "flags": flags,
                 **{name: loose(written.get(name, INVOCATION_FIELDS[name])) for name in ("startup-flags", "go-cpu-exec")}}
        steps.append({**entry, "flags": flag_words(flags), "startup-flags": flag_words(texts["startup-flags"]),
                      "go-cpu-exec": texts["go-cpu-exec"],
                      "cache_restore_paths": sorted(set().union(*(paths for restore_index, paths in restored
                                                                   if restore_index < index))),
                      "unresolved": [name for name, text in texts.items() if "${{" in text],
                      "detail": {"index": index, "id": step.get("id"), "name": step.get("name"),
                                 "gate": gate(step, context, f"step {index} of job {sub_id} of {path}"),
                                 "env": env_values(step.get("env"), context),
                                 "workflow": loose(written.get("workflow", ""), {"job": {"workflow_file_path": str(path)}}),
                                 "graph-checker": loose(written.get("graph-checker", "")),
                                 "graph-bound": loose(step.get("timeout-minutes", sub.get("timeout-minutes", ""))),
                                 **{name: loose(written.get(name, default)) for name, default in WORK_FIELDS.items()}}})
    return {**run, "setup_bazel_calls": calls, "steps": steps,
            "detail": {"gates": sub_job_admission(call_gates(read["callers"]), sub_id, sub, path, context),
                       "env": sub_job_env(path, sub, context)}}


@functools.cache
def graph_checkers():
    """The preparation names, from the same literal definition graph-records.sh reads."""
    module = ast.parse(Path("bazel/graph_records.bzl").read_text())
    return next(ast.literal_eval(node.value) for node in module.body
                if isinstance(node, ast.Assign)
                and any(isinstance(target, ast.Name) and target.id == "GRAPH_AUDIT_COMMANDS"
                        for target in node.targets))


def pair_of(job, unit, run, step, units, answer_record, download, scratch, ask):
    """One bazel-test step that runs a unit, on the leg its matrix gives it, as effective.json
    writes it (the header says each field), from its run as run_detail reads it. <download> is the
    outcome its download of bazel-reached has on this run's answer, and <scratch> a directory for
    the whole.txt resolve-leg writes."""
    detail = step["detail"]
    admission = [*run["detail"]["gates"], detail["gate"]]
    admitted = admitted_of(admission)
    unresolved = list(step["unresolved"])
    leg = int(detail["leg"]) if detail["leg"].isdigit() else None
    if leg is None:
        unresolved.append("leg")
    if "${{" in detail["changes"]:
        unresolved.append("changes")
    if "${{" in detail["always-whole"]:
        unresolved.append("always-whole")
    graph = None
    checker, bound = detail["graph-checker"], detail["graph-bound"]
    if checker:
        try:
            known = "${{" not in checker and checker in graph_checkers()
        except (OSError, ValueError, SyntaxError, StopIteration):
            known = False
        minutes = int(bound) if re.fullmatch(r"[0-9]+", bound) else 0
        graph = {"checker": checker if known else None, "bound_seconds": minutes * 60 or None}
        if graph["checker"] is None or graph["bound_seconds"] is None:
            unresolved.append("graph")
    runtime = None
    if "${{" in detail["workflow"]:
        unresolved.append("workflow")
    else:
        try:
            runtime = runtime_id(detail["workflow"])
        except Failed:
            unresolved.append("workflow")
    env = {**run["detail"]["env"], "step": detail["env"]}
    unresolved += [f"env.{level}.{name}" for level, block in env.items() for name, value in block.items() if value is None]
    started = {**env["workflow"], **env["job"], **env["step"]}
    forwarded = {}
    for word in step["flags"]:
        match = TEST_ENV_FORWARD.fullmatch(word)
        if match:
            name = match.group(1)
            forwarded[name] = ("inherited" if name not in started
                               else "unresolved" if started[name] is None else started[name])
    labels, source, why, legs = [], None, None, None
    if admitted is not False and not {"leg", "changes", "command", "always-whole"} & set(unresolved):
        try:
            command = unit_command(step["command"])
            resolved = resolve_leg(REACHED_DIR, job, unit, str(leg), detail["changes"], download, scratch,
                                   always_whole=detail["always-whole"], units=units)
            labels = leg_labels(leg_lines(resolved["file"]), resolved["legs"], leg, command, ask)
            source, why, legs = resolved["source"], resolved["why"], resolved["legs"]
            if why is None and source == "whole":
                why = answer_record["whole"].get(job) or answer_record["whole_units"].get(job, {}).get(unit)
        except Failed as error:
            why = str(error)
            unresolved.append("labels")
    return {"job": job, "unit": unit, "run": {"workflow": run["workflow"], "job": run["job"]},
            "step": {key: detail[key] for key in ("index", "id", "name")},
            "leg": leg, "patterns": units[job][unit]["patterns"], "admitted": admitted, "admission": admission,
            "source": source, "why": why, "legs": legs, "labels": labels,
            "inputs": {name: step[name] for name in INVOCATION_FIELDS}, "graph": graph,
            "runtime_id": runtime, "env": env, "forwarded": forwarded, "unresolved": unresolved,
            "cache_restore_paths": step["cache_restore_paths"],
            "complete": (admitted is True and source is not None and not unresolved
                         and "unresolved" not in forwarded.values()),
            "matrix": run["matrix"], "unresolved_matrix": run["unresolved_matrix"], "runs_on": run["runs_on"],
            "setup_bazel_calls": run["setup_bazel_calls"]}


def is_plain_check(step):
    """Whether a step is a check CI runs outside Bazel: no .github/actions/bazel-test step, and its
    env: holds CHECK_CLASS: quality as written, a mark no step reads (the header's plain_checks)."""
    env = step.get("env") if isinstance(step, dict) else None
    return (isinstance(env, dict) and str(env.get("CHECK_CLASS", "")) == "quality"
            and not uses_action(step, "bazel-test"))


def plain_checks(decision, jobs):
    """The plain_checks section of effective.json (the header says each field): each job of ci.yaml
    that runs a step is_plain_check holds, its class, if: and admitted as <jobs>, the jobs section,
    read them, and each sub-job of the workflows it runs that holds such a step, with those steps,
    read over the run's facts."""
    from ci_router_outputs import Evaluator, Refused, interpolate, text_of

    workflows = job_workflows()
    found = {}
    for job_id, job in jobs_of_ci().items():
        runs = []
        for path in sorted(workflows[job_id]):
            subs = [(job_id, job)] if path == str(CI) else list((load(path).get("jobs") or {}).items())
            # A call of another workflow holds no step of its own: that workflow's turn reads its
            # sub-jobs.
            marked = [(sub_id, sub) for sub_id, sub in subs if isinstance(sub, dict) and "uses" not in sub
                      and any(is_plain_check(step) for step in sub.get("steps") or [])]
            if not marked:
                continue
            for inputs, callers in caller_inputs(path, job_id, decision):
                context = level_context(decision, inputs, path == str(CI))
                for sub_id, sub in marked:
                    admission = sub_job_admission(call_gates(callers), sub_id, sub, path, context)
                    steps = []
                    for index, step in enumerate(sub.get("steps") or [], 1):
                        if not is_plain_check(step):
                            continue
                        step_gate = gate(step, context, f"step {index} of job {sub_id} of {path}")
                        given, env, run = env_values(step.get("with"), context), env_values(step.get("env"), context), None
                        unresolved = [f"with.{name}" for name, value in given.items() if value is None]
                        unresolved += [f"env.{name}" for name, value in env.items() if value is None]
                        if "run" in step:
                            try:
                                run = text_of(interpolate(str(step["run"]), Evaluator(context)))
                            except Refused:
                                unresolved.append("run")
                        steps.append({"index": index, "id": step.get("id"), "name": step.get("name"),
                                      "uses": step.get("uses"), "with": given, "run": run, "env": env,
                                      "gate": step_gate, "admitted": admitted_of([*admission, step_gate]),
                                      "unresolved": unresolved})
                    runs.append({"workflow": path, "job": sub_id, "admission": admission,
                                 "admitted": admitted_of(admission), "env": sub_job_env(path, sub, context),
                                 "steps": steps})
        if runs:
            found[job_id] = {"class": jobs[job_id]["class"], "if": jobs[job_id]["if"],
                             "admitted": jobs[job_id]["admitted"], "runs": runs}
    return found


def effective(arguments):
    from ci_ok_classes import Unreadable, classes

    parser = FailingParser(add_help=False, allow_abbrev=False)
    parser.add_argument("--runner-temp")
    options = parser.parse_args(arguments)
    if options.runner_temp is not None and (not options.runner_temp or "${{" in options.runner_temp):
        raise Failed("--runner-temp requires a nonempty directory with no unresolved expression")
    runner = None if options.runner_temp is None else {"temp": options.runner_temp}

    try:
        fields = json.loads(Path(os.environ["EVENT_FIELDS"]).read_text())
        answer_record = json.loads((SELECT_DIR / "answer.json").read_text())
    except (KeyError, OSError, ValueError) as error:
        raise Failed(f"runs after event-fields, plan and answer, and cannot read what they wrote: {error}") from error
    try:
        plan_record = json.loads((SELECT_DIR / "plan.json").read_text())
    except FileNotFoundError:
        plan_record = None
    except (OSError, ValueError) as error:
        raise Failed(f"plan.json cannot be read: {error}") from error
    document = load(CI)
    written = event_outputs(fields)
    base_sha = (plan_record or {}).get("base") or os.environ.get("BASE", "")
    decision, select, events, values, unread = decision_context(
        fields, answer_record, document, written, runner=runner, base=base_sha)
    runs = {}
    units = read_units(runs, decision)
    ask = functools.cache(query)
    # CI uploads no artifact of a directory that holds no file, so there a leg's download fails.
    download = "success" if REACHED_DIR.is_dir() and any(path.is_file() for path in REACHED_DIR.rglob("*")) else "failure"
    with tempfile.TemporaryDirectory() as scratch:
        pairs = [pair_of(job, unit, detailed, step, units, answer_record, download, scratch, ask)
                 for job, job_units in sorted(units.items()) for unit in sorted(job_units)
                 for detailed in (run_detail(run, read) for run, read in runs[job][unit])
                 for step in detailed["steps"]]
    try:
        classified = classes(document)
    except Unreadable:
        classified = None
    top = level_context(decision, decision["inputs"], True)
    jobs = {}
    for job_id, job in jobs_of_ci().items():
        record = gate(job or {}, top, f"job {job_id} of {CI}")
        jobs[job_id] = {"class": ci_ok_class(classified, job_id),
                        "pull_request_only": None if classified is None else job_id in classified["pull_request_only"],
                        "merge_group_only": None if classified is None else job_id in classified["merge_group_only"],
                        "if": record["if"], "admitted": record["admitted"], "unresolved": record["unresolved"]}
    planned = plan_record or {}
    labels = json.loads(written["labels"])
    record = {
        "schema": EFFECTIVE_SCHEMA,
        "decision": {"event": fields.get("event_name"), "selects_as_pull_request": bool(fields.get("selects_as_pull_request")),
                     "labels": labels, "base": planned.get("base") or None, "base_fact": planned.get("base_fact"),
                     "head": planned.get("head") or None, "mode": answer_record["mode"], "why": answer_record["why"],
                     "changed_workflows": planned.get("changed_workflows", []),
                     "whole_jobs": answer_record["whole"], "whole_units": answer_record["whole_units"],
                     "selector_failed": answer_record["mode"] == "failed", "select_outputs": select,
                     "event_outputs": events, "changes_outputs": values, "changes_unresolved": unread,
                     "plan": plan_record, "answer": answer_record},
        "jobs": jobs,
        "pairs": pairs,
        "plain_checks": plain_checks(decision, jobs),
    }
    if runner is not None:
        record["decision"]["runner"] = runner
    SELECT_DIR.mkdir(parents=True, exist_ok=True)
    (SELECT_DIR / "effective.json").write_text(json.dumps(record, indent=2, sort_keys=True) + "\n")
    checks = record["plain_checks"]
    print(f"bazel-select effective: {len(pairs)} bazel-test step(s) on their legs, "
          f"{sum(pair['admitted'] is True for pair in pairs)} admitted, "
          f"{sum(pair['complete'] for pair in pairs)} complete; "
          f"{sum(len(run['steps']) for job in checks.values() for run in job['runs'])} plain check step(s); "
          f"{SELECT_DIR / 'effective.json'}")


# ------------------------------------------------------------------ invocation
def invocation(arguments):
    parser = FailingParser(add_help=False, allow_abbrev=False)
    parser.add_argument("--workspace", required=True)
    parser.add_argument("--go-cpu-dir")
    parser.add_argument("--bep-file", required=True)
    parser.add_argument("--target-pattern-file", required=True)
    # The step's inputs, with the action's defaults where absent.
    for name, default in INVOCATION_FIELDS.items():
        parser.add_argument(f"--{name}", default=default)
    parser.add_argument("--output_base")
    parser.add_argument("--batch", action="store_true")
    parser.add_argument("--keep_going", action="store_true")
    parser.add_argument("--execution_log_compact_file")
    parser.add_argument("--profile")
    parser.add_argument("--quality", action="store_true")
    options = parser.parse_args(arguments)
    for name, text in vars(options).items():
        if isinstance(text, str) and "${{" in text:
            raise Failed(f"{name} contains an unresolved expression")
    command = unit_command(options.command)
    if options.go_cpu_exec and not options.go_cpu_dir:
        raise Failed("--go-cpu-exec requires --go-cpu-dir")
    if options.quality and command != "test":
        raise Failed(f"--quality runs .bazelrc's test:quality, a configuration of test alone, and the command is {command}")

    # Startup flags, the command, --config=ci, the unit's flags and the quality configuration, then
    # the test outputs, the CPU wrapper, the BEP file and the targets: the local options sit in the
    # startup and command parts.
    argv = flag_words(options.startup_flags)
    if options.output_base is not None:
        argv.append(f"--output_base={options.output_base}")
    if options.batch:
        argv.append("--batch")
    argv.extend([command, "--config=ci", *flag_words(options.flags)])
    if options.quality:
        argv.append("--config=quality")
    if command == "test":
        argv.append("--nozip_undeclared_test_outputs")
    if options.go_cpu_exec:
        argv.extend([f"--run_under={options.workspace}/{options.go_cpu_exec} --bazel",
                     f"--test_env=GO_CPU_DIR={options.go_cpu_dir}", "--test_env=GITHUB_JOB",
                     "--test_env=GITHUB_ACTION", f"--sandbox_writable_path={options.go_cpu_dir}"])
    if options.keep_going:
        argv.append("--keep_going")
    if options.execution_log_compact_file is not None:
        argv.append(f"--execution_log_compact_file={options.execution_log_compact_file}")
    if options.profile is not None:
        argv.append(f"--profile={options.profile}")
    argv.extend([f"--build_event_json_file={options.bep_file}",
                 f"--target_pattern_file={options.target_pattern_file}"])
    sys.stdout.buffer.write(b"\0".join(os.fsencode(word) for word in argv) + b"\0")


verb = sys.argv[1]
try:
    if verb == "plan":
        plan()
    elif verb == "answer":
        answer()
    elif verb == "units":
        where = {}
        found = read_units(where)
        print(json.dumps({job: {unit: {**entry, "runs": [run for run, _ in where[job][unit]]}
                                for unit, entry in sorted(units.items())}
                          for job, units in sorted(found.items())}, sort_keys=True))
    elif verb == "effective":
        effective(sys.argv[2:])
    elif verb == "invocation":
        invocation(sys.argv[2:])
    elif verb == "resolve-leg":
        if len(sys.argv) not in (10, 11):
            raise SystemExit("usage: bazel/bazel-select.sh resolve-leg <reached dir> <job> <unit> <leg> "
                             "<changes> <download outcome> <out dir> <list-only> [<always-whole>]")
        print(json.dumps(resolve_leg(*sys.argv[2:]), separators=(",", ":")))
    elif verb == "runtime-id":
        if len(sys.argv) != 3:
            raise SystemExit("usage: bazel/bazel-select.sh runtime-id <workflow file>")
        print(runtime_id(sys.argv[2]))
    else:
        if len(sys.argv) != 6:
            raise SystemExit("usage: bazel/bazel-select.sh leg <file> <legs> <leg> <command>")
        leg(*sys.argv[2:])
except Failed as error:
    # invocation's messages quote option text the caller gave, which may hold a newline, and its
    # refusal must stay one ::error:: line.
    message = str(error).replace("\n", " ") if verb == "invocation" else str(error)
    print(f"{error.prefix or f'::error::bazel-select {verb}:'} {message}", file=sys.stderr)
    raise SystemExit(1)
PY
