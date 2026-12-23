#!/usr/bin/env bash
# Check workflow-file sizes and the workflow and action rules listed below.
#
# A workflow file above GitHub's cap of 500 KB starts no run at all, and it fails silently: the run
# appears with no jobs in it, no annotation and no error, so the change that crossed the cap reads
# as a change that had nothing to do. So the limit held here is 64,000 bytes, far below the cap: a
# workflow file is a list of jobs: filter data and inline shell belong in a file of their own that a
# job reads, and a comment stays short and beside its step.
#
# What it refuses, reporting every fault of every file in one run:
#
#   1. a file above 64,000 bytes;
#   2. a file above 500,000 bytes, GitHub's own cap, which is the same fault with the consequence
#      named, because such a file starts no run whatever this check says;
#   3. a file that is not valid YAML, which GitHub reads no further than either;
#   4. two scalar keys of one mapping whose raw key text is equal after upper-casing, and a mapping
#      key written as an alias, repeating a key or not. The check walks composed nodes and uses
#      KeyMarkLoader's per-position marks to report where each offending key is written.
#      Probes with @actions/workflow-parser 0.3.61 refused the env http_proxy/HTTP_PROXY pair.
#      Alias-key probes with that version, directly in env, at workflow level, at job level and
#      in a step's `with:`, each reported "Unexpected value 'undefined'" at the alias key.
#   5. a file calling more than 45 unique reusable workflows. GitHub allows 50 from a single
#      workflow file, counting every tree of nested calls. This check follows only the calls to
#      this repository's own workflows (`./.github/workflows/…`) and counts a call to another
#      repository's workflow as one call. That limit keeps five below GitHub's cap for a surprise;
#      a job split in two calls the file it was split from, and a new job calls the file of a job
#      like it;
#   6. a job whose `env:`, or one of whose steps' `env:`, sets JOB_TIMEOUT_MINUTES to anything but
#      the job's timeout-minutes (GitHub's default of 360 where the job sets none), and a step whose
#      `env:` sets STEP_TIMEOUT_MINUTES to anything but that step's own timeout-minutes.
#      .github/scripts/gh-read.sh waits for a spent API budget within those two numbers, measured
#      from the job's start and the step's, and GitHub cancels the job at its timeout-minutes, so a
#      larger number would let the wait outlive the job, and a smaller one would fail by name a wait
#      the job had time for. The values are compared as written, so an expression must be the same
#      expression. Three more ways to give the wait a wrong number are refused with it: either name
#      in the workflow's own `env:`, which stands for no one job's limit; STEP_TIMEOUT_MINUTES in a
#      job's `env:`, which stands for no one step's; and a step with a timeout-minutes of its own
#      that reaches gh-read.sh and sets no STEP_TIMEOUT_MINUTES, whose wait would see only the
#      job's limit. A step reaches gh-read.sh when its `run:` runs or sources it, or a script of
#      .github/scripts that does, followed through the scripts that run or source each other (test
#      files aside; COMMAND_PLACE below says what counts as a run), or when its `uses:` is an
#      action of .github/actions, at the checkout's root or under another checkout (`./base/`),
#      whose steps' `run:` does. A path named in a comment or echoed is no reach.
#   7. a Postgres service (a `services:` entry whose key, or whose `image:`, holds `postgres` or
#      `pgvector`) whose `command:` is not `.github/scripts/postgres-service-settings.sh --command`,
#      whose `env:` does not set `POSTGRES_INITDB_ARGS: --auth-host=scram-sha-256`,
#      whose job has no step running that script with the service's container id
#      (`${{ job.services.<service id>.id }}`) as its first argument, or whose read-back step does
#      not set WORKFLOW_REPOSITORY to `${{ job.workflow_repository }}` and WORKFLOW_SHA to
#      `${{ job.workflow_sha }}` in its own `env:`. The rule is
#      .github/scripts/postgres_service_steps.py, whose head says what each check is for and why
#      the revision is in the step's `env:`.
#   8. a job that calls a reusable workflow of this repository and grants less than it declares:
#      for each scope that workflow's own `permissions` or any of its jobs' `permissions` names,
#      the calling job's `permissions` (the caller workflow's where the job sets none) must grant
#      it at that level or above (`read` below `write`; `write-all` and `read-all` as GitHub reads
#      them). GitHub refuses a run whose calling job grants less than the called workflow's jobs
#      declare, whatever their `if:`, and refuses it at startup, with no job and no check run, so
#      a scope added to a called workflow alone stops every run of its caller with no signal on the
#      head. A caller with no `permissions` anywhere passes GitHub's
#      default, which this check cannot read, so it is refused too.
#      And such a job that passes that workflow less than it reads: each secret its jobs or its
#      `env:` read in an expression (`secrets.NAME` or `secrets['NAME']`, the context's name in
#      any casing; GITHUB_TOKEN aside, which every job gets) must be passed by `secrets: inherit`
#      or by name under the call's `secrets:`, names compared ignoring case, unless the called
#      workflow declares it under `on.workflow_call.secrets` without `required: true`, which says
#      the workflow runs without it. A secret the call does not pass resolves to an empty string
#      in the called workflow, with no error, also in a job that names the Environment holding it
#      (GitHub's reusable-workflow guide, "Using inputs and secrets in a reusable workflow"), so
#      the run goes on and fails, or does less, where the value is used. A read of the context in
#      a form that names no secret (`toJSON(secrets)`, `secrets[format(...)]`) is refused unless
#      the call passes `secrets: inherit`.
#   9. a job that a check main's ruleset requires is named for, read from its `name:` or, where it
#      has none, its job id, as GitHub names it: named so as a plain word while it carries an
#      `if:` (where the `if:` skips it, its check run, of that name, reads as a pass); named so by
#      a `<condition> && '<check>' || '<other>'` expression whose condition is not its own `if:`
#      word for word, or by a `<condition> && '<check>' || <second condition> && '<other>' || ...
#      || <last condition> && '<other>' || '<last>'` one, of any number of conditioned arms, whose
#      `if:` is not `(<condition>) || <second condition> || ... || <last condition>` word for word
#      (GitHub evaluates the name only where the job runs); named by an expression that can yield
#      the check's name in any other form (in an arm between the first and the last), which this
#      rule cannot read; and, in its
#      file, each job that waits for nothing whose `if:` is not that job's. A job is selected by
#      the name it can carry, not by its condition's text, so no drift of a condition, a name or
#      an `if:` takes it out of the rule; an expression that yields the check's name only where
#      its conditions fail (the `ci-ok (dispatch)` and `pr-title (schedule)` names of the main CI
#      workflow) is evaluated wherever its job runs, and
#      a skipped one posts the expression's text, so it is held to nothing here. A job named for a
#      check only on a merge group (workflow_paths.MERGE_GROUP_CHECK_IF, its first condition) is
#      held to its `if:` as any other is but sets no condition for the other jobs of its file,
#      since such a check holds no pull request out of the queue. A job that can carry such a
#      check's name, plainly or as a literal of its name expression, is refused unless it is that
#      check's job in the workflow workflow_paths.MERGE_GROUP_CHECKS maps it to (private-names.yaml
#      for private-names) or ci.yaml's job of that id, or its workflow runs only when another calls
#      it, whose check runs carry the caller job's name in front: any other job a pull request runs,
#      if: or none, would post a passing check of that name. A name built another way (a format()
#      call, a matrix value, `private-${{ 'names' }}`) is not read, and a pull request runs its own
#      copy of this rule, so the rule holds for a pull request that leaves it as main has it, and the
#      review of a pull request's workflow files holds back a hostile one.
#      And the workflow MERGE_GROUP_CHECKS maps a check to leaves out no base branch: such a file
#      that holds no workflow mapping this rule can read, no key written `on` (a loaded document
#      holds a `yes` or `true` key as that key too, so the trigger is read from the written key),
#      no `pull_request_target` trigger, a trigger that is neither empty nor a mapping, or a
#      trigger that carries a `branches` or `branches-ignore` filter, is refused. A filter can only
#      leave bases out, GitHub runs main's copy of the file whatever the base, and no other job
#      checks a pull request's head and text against the deployment's list, so a pull request into
#      a base left out would be checked against it nowhere.
#  10. in ci.yaml and every workflow of this repository it reaches through its calls (the run a
#      pull request and the merge queue get), a line of a step's `run:` that runs `bun test`, or
#      `bun run` of a script whose name starts with `test`, other than under
#      .github/scripts/bun_test_run.py, which keeps bun's JUnit report with a marker of the run's
#      start and bun's exit status beside it; a step that uses `harness-pool.sh start` to start
#      the wrapper with no later step that runs `harness-pool.sh wait`; a job with no step that
#      uses ./.github/actions/bun-test-reports-upload after its last bun test ends (after the
#      pool's next wait step for a run the pool starts); the first such upload step if its name
#      is not "Keep the bun test reports", its `if:` is not `always()`, or its `check-run-id` is
#      not `${{ job.check_run_id }}`; and, once such a job exists, that action's own
#      upload-artifact step when it does not upload `bun-test-reports/` as
#      `bun-test-reports-<check-run-id>` with its hidden files. A step's refusal names the file,
#      job, step number and name, and line. An action's refusal names its file and line, or only
#      its file if it cannot be read. The rule is
#      .github/scripts/bun_test_steps.py, whose head lists the forms it does not read; the names
#      it holds steps and the action to are bun_test_record.py's, which every reader of the
#      record imports, so they have one spelling.
#  11. in every action file of this repository (a file named action.yml or action.yaml at any depth
#      under .github/actions), a `${{` in any value outside the three fields that take an
#      expression: everything under `runs`, an input's `default` and an output's `value`. So the
#      action's `name` and `description`, and each input's and output's `description`, hold none.
#      The runner reads an action file against actions/runner's src/Runner.Worker/action_yaml.json,
#      which gives an expression context to those three fields alone, and it reads each `${{` of
#      any other value as an expression with no context: a function or a context the expression
#      names fails the load, and every job that uses the action fails at that step
#      (`action.yml (Line: 2, Col: 14): Unrecognized function: 'cancelled'`, then `Failed to load`
#      the file, for a description that named `if: ${{ !cancelled() }}`). actionlint 1.7.12 reads
#      a local action's file for the inputs a step passes it, and reports nothing of this. A
#      refusal names the file, the line of the `${{` and the field's keys.
#
# Rules 12 to 14 and 18 are .github/scripts/ci_workflow_rules.py's, whose functions say each
# in full, and whose harness is .github/scripts/ci-workflow-rules.test.sh. None reads which files a
# change touched. Rules 12 and 14 hold ci.yaml, where the tree holds one, and every workflow its
# jobs call; rule 13 holds a ci.yaml with the router job `targets`. The numbers 15 to 17 and 19
# are not used.
#  12. where ci.yaml has no push trigger, a job or step of ci.yaml, or of a workflow only ci.yaml
#      calls, gated on a push event, which then decides nothing;
#  13. a ci.yaml with no job of the id of a check another workflow posts on a pull request's head
#      (workflow_paths.MERGE_GROUP_CHECKS: private-names), which a merge group gets from no other
#      run, and such a job named other than merge_group_check_name gives, with another `if:` than
#      MERGE_GROUP_CHECK_JOB_IF, with needs, reading a secret, or not needed by ci-ok;
#  14. a cache family the fill workflow (ci-caches.yaml) saves under
#      another key or other paths than its restores name, one no workflow but a fill workflow
#      restores (a composite action's restore counts), a restore of a family no save writes, a
#      fill's own restore of the wrong shape, a path under runner.temp, github.workspace or ~ of a
#      family a bare job saves and a `container:` job restores, which the container sees
#      elsewhere, and an actions/cache step of any workflow or local action that saves, restores
#      or looks up the Bazel disk cache, by its key's family or its path, as written or as an
#      input's default or a call's inputs make them;
#  15 to 17 and 19. not used (19 held the CI-results workflows, which are gone);
#  18. a job that runs ./.github/actions/dispatch-results running go test other than as a line of
#      REPORT_FORMS.
#
# A file that is not valid YAML is still measured for its bytes, and cannot be read for the other
# faults; rules 12 to 14 and 18 pass over a tree that holds one.
#
# Scope: every file whose parent directory is .github/workflows and whose suffix is .yaml or .yml,
# and, for rule 11 alone, every action file under .github/actions; rule 14 reads the composite
# actions' cache steps too. Any other file of those
# directories is passed over. Files are discovered by listing the directories, not by asking git,
# so an unsnapshotted change cannot read green locally.
#
# Run from anywhere: .github/scripts/check-workflow-files.sh
# CI runs it as //.github/scripts:check_workflow_files and in .github/workflows/workflow-files.yaml.
set -euo pipefail

# Rule 4 uses workflow_paths.KeyMarkLoader, key_mark and repeated_keys to inspect written keys.
# Imports come from beside this script's resolved path: a fixture links only this script in,
# and the link leads back to the modules CI runs. Rule 7 is postgres_service_steps.py, rule 10
# is bun_test_steps.py and rules 12 to 14 and 18 are ci_workflow_rules.py; rule 7 also reads the command
# line from postgres-service-settings.sh beside this file. Resolve before the cd, which would
# leave a relative $0 naming nothing.
# PYTHONDONTWRITEBYTECODE keeps the import from leaving a __pycache__ in the tree. The caller's
# PYTHONPATH stays after this directory: a Bazel target's declared PyYAML is there
# (bazel/tools/defs.bzl).
scripts=$(dirname "$(readlink -f "$0")")

cd "$(dirname "$0")/../.."

PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$scripts${PYTHONPATH:+:$PYTHONPATH}" WORKFLOW_CHECK_SCRIPTS="$scripts" python3 <<'PY'
import copy
import os
import re
import sys
from pathlib import Path

import yaml
import ci_workflow_rules
from bun_test_steps import Census, check_bun_test_steps, check_upload_action
from postgres_service_steps import SETTINGS, check_postgres_services, service_command
from workflow_expressions import embedded_expressions
from workflow_paths import (MERGE_GROUP_CHECK_IF, MERGE_GROUP_CHECKS, REQUIRED_CHECKS, KeyMarkLoader, events,
                            key_mark, mapping_get, one_line, repeated_keys, scalar)

WORKFLOWS = Path(".github/workflows")
SUFFIXES = {".yaml", ".yml"}
# The limit this check holds, and the cap GitHub holds. Every refusal names both: a reader who has
# only crossed the first needs to know what the second does to a run.
LIMIT = 64_000
GITHUB_CAP = 500_000
# Calls counted as fault 5 of the header says: a call to this repository's own workflow is
# followed, and a call to another repository's workflow counts as one.
CALL_LIMIT = 45
GITHUB_CALL_CAP = 50
# Where the rule the two size refusals enforce is written down: what a workflow file holds, and
# where the rest goes.
RULE = ".github/ci-notes/README.md"


targets = (
    sorted(path for path in WORKFLOWS.iterdir() if not path.is_dir() and path.suffix in SUFFIXES)
    if WORKFLOWS.is_dir()
    else []
)

problems: list[str] = []
nodes: dict[Path, tuple[object, object]] = {}
documents: dict[Path, object] = {}


def escape_message(value: str) -> str:
    """A workflow command's message, escaped: `%`, CR and LF, and the legacy `##[` command, which
    the runner recognises anywhere in a line. A message can hold YAML text (a repeated key, a
    `uses:` value), and the runner reads each line of a step's output as a command of its own, so
    a key holding a newline would start one. Rules 12 to 14 and 18's refusals are printed through
    it too."""
    return (
        value.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A").replace("##[", "%23%23%5B")
    )


def escape_property(value: str) -> str:
    """A property's value, escaped: the message escape above, then `:` and `,`, since the runner
    ends the properties at `::` and splits them on `,`."""
    return escape_message(value).replace(":", "%3A").replace(",", "%2C")


def problem(path: Path, message: str, line: int | None = None) -> None:
    where = escape_property(str(path)) + ("" if line is None else f",line={line}")
    problems.append(f"::error file={where}::{escape_message(message)}")


def limits(path: Path) -> str:
    """The two numbers a refusal for anything but the size names all the same, with the file's own
    bytes against them, so that every refusal says what the limit and the cap are."""
    try:
        size = f"{path.stat().st_size:,} bytes"
    except OSError:
        size = "of a size this check could not read"
    return (
        f" The file is {size}, against this check's limit of {LIMIT:,} bytes and GitHub's cap "
        f"of {GITHUB_CAP:,} bytes (500 KB), above which GitHub starts no run at all."
    )


def composed(path: Path) -> tuple[object, object]:
    """The file's YAML node tree, or the error that stopped it. Cached, since a callee is read once
    however many jobs call it."""
    if path not in nodes:
        try:
            nodes[path] = (yaml.compose(path.read_text(), Loader=KeyMarkLoader), None)
        except (OSError, UnicodeDecodeError, yaml.YAMLError) as error:
            nodes[path] = (None, error)
    return nodes[path]


def loaded(path: Path) -> object:
    """Construct with yaml.SafeLoader from a deep copy of composed()'s node tree, without parsing
    again. SafeLoader's flatten_mapping mutates mapping nodes during merge construction, so the
    copy preserves the composed tree for the other rules (PyYAML 6.0.2:
    https://github.com/yaml/pyyaml/blob/6.0.2/lib/yaml/constructor.py).
    Cache the result beside that tree, or None if there is no tree or construction raises a YAML error."""
    if path not in documents:
        node, _ = composed(path)
        try:
            documents[path] = None if node is None else yaml.SafeLoader("").construct_document(copy.deepcopy(node))
        except yaml.YAMLError:
            documents[path] = None
    return documents[path]


def check_folded_keys(path: Path, root: object) -> bool:
    """Rule 4: refuse scalar keys with repeated upper-cased raw text, and mapping keys written as
    aliases.
    Visit each reachable node once, including mappings in sequences, so an aliased mapping is
    reported once and recursive aliases terminate. Report each offending key once, at its own
    written line. Return whether any key was refused."""
    found = False
    stack = [root]
    seen: set[int] = set()
    while stack:
        node = stack.pop()
        if id(node) in seen:
            continue
        seen.add(id(node))
        if isinstance(node, yaml.MappingNode):
            first_of = {repeat: first for first, repeat in repeated_keys(node, lambda key: key.value.upper())}
            for position, (name, _) in enumerate(node.value):
                mark, alias = key_mark(node, position)
                first = first_of.get(position)
                if alias is None and first is None:
                    continue
                found = True
                said = f"the mapping key '{name.value}'" if isinstance(name, yaml.ScalarNode) else "a mapping key"
                reason = "GitHub's workflow parser "
                if alias is not None:
                    said += (
                        f", written as the alias *{alias}," if first is not None
                        else f" is written as the alias *{alias}"
                    )
                    reason += "refuses a mapping key written as an alias"
                    if first is not None:
                        reason += " and compares keys without regard to case"
                else:
                    reason += "compares keys without regard to case and refuses the file"
                if first is not None:
                    first_key = node.value[first][0].value
                    said += (
                        f" is the key '{first_key}' of line {key_mark(node, first)[0].line + 1} again "
                        "after upper-casing"
                    )
                line = mark.line + 1
                problem(path, f"{path}:{line}: {said}. {reason}." + limits(path), line=line)
            for name, value in node.value:
                if not isinstance(name, yaml.ScalarNode):
                    stack.append(name)
                stack.append(value)
        elif isinstance(node, yaml.SequenceNode):
            stack.extend(node.value)
    return found

def local_callee(uses: str) -> Path | None:
    """A call this repository holds the file for, which is followed; anything else (an
    owner/repo/.github/workflows/x.yml@ref) counts as one call and is not followed."""
    if not uses.startswith("./"):
        return None
    return Path(uses[2:])


# Rule 8. The scopes GitHub's `permissions` names, and their levels in order.
SCOPES = (
    "actions", "attestations", "checks", "contents", "deployments", "discussions", "id-token",
    "issues", "models", "packages", "pages", "pull-requests", "repository-projects",
    "security-events", "statuses",
)
LEVELS = {"none": 0, "read": 1, "write": 2}
LEVEL_NAMES = {level: name for name, level in LEVELS.items()}


def granted(block: object) -> dict[str, int]:
    """A `permissions` value as {scope: level}: a mapping what it names, `read-all` and
    `write-all` every scope, and anything else, `{}` and a value GitHub would not take, nothing.
    A scope written at no level GitHub takes is left out, so a caller is refused for it and a
    callee declares it not: this check holds nothing to a level it cannot read."""
    if isinstance(block, str):
        level = {"read-all": LEVELS["read"], "write-all": LEVELS["write"]}.get(block)
        return {} if level is None else {scope: level for scope in SCOPES}
    if isinstance(block, dict):
        return {str(scope): LEVELS[level] for scope, level in block.items() if isinstance(level, str) and level in LEVELS}
    return {}


def check_call_permissions(path: Path, document: dict, jobs: dict) -> None:
    """Rule 8: each job of `path` that calls a workflow of this repository grants, scope by scope,
    at least what that workflow's `permissions` and its jobs' `permissions` declare."""
    for job_id, job in jobs.items():
        uses = job.get("uses") if isinstance(job, dict) else None
        callee = local_callee(uses.strip()) if isinstance(uses, str) else None
        if callee is None or not callee.is_file():
            continue
        # A callee that does not load is named by that file's own read. One that is no mapping (a
        # file of comments alone loads as None, a list as a list) declares no scope; rule 3 lets
        # such a file through, so it is read as declaring nothing.
        called = loaded(callee)
        if not isinstance(called, dict):
            continue
        need: dict[str, int] = {}
        blocks = [called.get("permissions")]
        called_jobs = called.get("jobs")
        bodies = called_jobs.values() if isinstance(called_jobs, dict) else ()
        blocks += [body.get("permissions") for body in bodies if isinstance(body, dict)]
        for block in blocks:
            for scope, level in granted(block).items():
                need[scope] = max(need.get(scope, 0), level)
        if not any(need.values()):
            continue
        declared = ", ".join(f"{s}: {LEVEL_NAMES[n]}" for s, n in sorted(need.items()) if n)
        block = job["permissions"] if "permissions" in job else document.get("permissions")
        if block is None:
            problem(path, f"{path}: job '{job_id}' calls {callee}, which declares {declared}, and "
                          f"names no `permissions`, nor does its workflow, so GitHub hands it the "
                          f"repository's default, which this check cannot read. Name the scopes "
                          f"on the job." + limits(path))
            continue
        have = granted(block)
        short = sorted(scope for scope, level in need.items() if have.get(scope, 0) < level)
        if short:
            lacking = ", ".join(f"{s}: {LEVEL_NAMES[need[s]]} (granted {LEVEL_NAMES[have.get(s, 0)]})" for s in short)
            problem(path, f"{path}: job '{job_id}' calls {callee}, and grants less than that "
                          f"workflow declares: {lacking}. GitHub refuses such a run at startup, "
                          f"with no job and no check run, so every run of this caller would stop "
                          f"with no signal on the head." + limits(path))


# Rule 8's secrets. One match of an expression's text: a quoted string, which is text and is passed
# over, or the secrets context, in any casing, with the name it reads (`.NAME` or `['NAME']`) where
# it reads one. A `secrets` after a `.`, with spaces between or none, is a property of another
# value (`fromJSON(inputs.payload). secrets.KEY`), not the context, and secrets_read passes it over.
SECRET_READ = re.compile(
    r"(?P<string>'(?:[^']|'')*')"
    r"|(?<![\w.-])secrets(?![\w-])"
    r"(?:\s*\.\s*(?P<dot>[A-Za-z_][A-Za-z0-9_-]*)|\s*\[\s*'(?P<index>(?:[^']|'')*)'\s*\])?",
    re.I,
)


def secrets_read(value: object) -> tuple[dict[str, str], bool]:
    """The secrets the expressions of `value`'s strings, at any depth, read, as {the name
    upper-cased: the name as first written}, GITHUB_TOKEN left out; and whether any of them reads
    the context in a form that names no secret."""
    names: dict[str, str] = {}
    unnamed = False
    stack = [value]
    while stack:
        item = stack.pop()
        if isinstance(item, dict):
            stack.extend(item.values())
        elif isinstance(item, list):
            stack.extend(item)
        elif isinstance(item, str):
            for _, start, end, _ in embedded_expressions(item):
                body = item[start:end]
                for match in SECRET_READ.finditer(body):
                    if match.group("string") is not None or body[:match.start()].rstrip().endswith("."):
                        continue
                    name = match.group("dot")
                    if name is None and match.group("index") is not None:
                        name = match.group("index").replace("''", "'")
                    if name is None:
                        unnamed = True
                    elif name.upper() != "GITHUB_TOKEN":
                        names.setdefault(name.upper(), name)
    return names, unnamed


def optional_secrets(document: dict) -> set[str]:
    """The secrets, upper-cased, a workflow declares under `on.workflow_call.secrets` without
    `required: true`. SafeLoader reads the key `on` as True."""
    on = document.get("on", document.get(True))
    call = on.get("workflow_call") if isinstance(on, dict) else None
    declared = call.get("secrets") if isinstance(call, dict) else None
    if not isinstance(declared, dict):
        return set()
    return {str(name).upper() for name, spec in declared.items()
            if not (isinstance(spec, dict) and spec.get("required") is True)}


def check_call_secrets(path: Path, jobs: dict) -> None:
    """Rule 8's secrets: each job of `path` that calls a workflow of this repository passes it, by
    `secrets: inherit` or by name, each secret that workflow's jobs and `env:` read and it does not
    declare optional."""
    for job_id, job in jobs.items():
        uses = job.get("uses") if isinstance(job, dict) else None
        callee = local_callee(uses.strip()) if isinstance(uses, str) else None
        if callee is None or not callee.is_file():
            continue
        called = loaded(callee)
        if not isinstance(called, dict):
            continue
        given = job.get("secrets")
        if given == "inherit":
            continue
        passed = {str(name).upper() for name in given} if isinstance(given, dict) else set()
        names, unnamed = secrets_read([called.get("jobs"), called.get("env")])
        optional = optional_secrets(called)
        missing = sorted(name for name in names if name not in passed and name not in optional)
        if missing:
            read = ", ".join(f"secrets.{names[name]}" for name in missing)
            problem(path, f"{path}: job '{job_id}' calls {callee}, which reads {read}, and passes "
                          f"{'it' if len(missing) == 1 else 'them'} neither by name nor by "
                          f"`secrets: inherit`. A secret a call does not pass resolves to an empty "
                          f"string in the called workflow, with no error, also in a job that names "
                          f"the Environment holding it. Pass each under the call's `secrets:` "
                          f"(`NAME: ${{{{ secrets.NAME }}}}`, declared under {callee}'s "
                          f"`on.workflow_call.secrets`), or, where that workflow runs without one "
                          f"on purpose, declare it there without `required: true`." + limits(path))
        if unnamed:
            problem(path, f"{path}: job '{job_id}' calls {callee}, which reads the secrets context "
                          f"in a form that names no secret (`toJSON(secrets)`, "
                          f"`secrets[format(...)]`), so this check cannot tell what the call must "
                          f"pass; only `secrets: inherit` passes whatever it reads." + limits(path))


# Rule 9. A name that yields a check only where a condition holds, read arm by arm:
# `<condition> && '<check>' || '<other>'`, or `<condition> && '<check>' || <second condition> &&
# '<other>' || '<last>'`, the whole of it in one `${{ }}` or in none, a quote in a literal written
# twice. An arm ends at the first `&& '<name>' ||` after its start, so each name is read beside the
# condition that yields it, and a later arm's name is never taken for the first's.
NAME_OPEN = re.compile(r"\s*(?:\$\{\{)?\s*")
NAME_ARM = re.compile(r"(?P<condition>.*?)\s*&&\s*'(?P<name>(?:[^']|'')*)'\s*\|\|\s*", re.S)
NAME_LAST = re.compile(r"'(?P<name>(?:[^']|'')*)'\s*(?:\}\})?\s*")
QUOTED_LITERAL = re.compile(r"'((?:[^']|'')*)'")


def condition_text(value: object) -> str:
    """An `if:`, or the condition a name holds, as its words: GitHub reads the expression, so a
    line break or a run of spaces is no difference."""
    text = str(value).strip()
    if text.startswith("${{") and text.endswith("}}"):
        text = text[3:-2]
    return one_line(text)


def unquote(literal: str) -> str:
    return literal.replace("''", "'")


def job_name(job_id, job: dict) -> str:
    """The job's name as GitHub gives it: its `name:`, or its job id where it has none."""
    return str(job.get("name", job_id)).strip()


def carried_names(name: str) -> set[str]:
    """The names a job of that `name:` can carry, as this rule reads them: the plain name, or each
    quoted literal of a name expression. A name built another way (`private-${{ 'names' }}`, a
    `format()` call, a matrix value) is not read, so the rule holds only in a pull request that
    leaves it as main has it, beside the review of the pull request's workflow files."""
    if "${{" not in name:
        return {name}
    return {unquote(q) for q in QUOTED_LITERAL.findall(name)}


def name_arms(name: str) -> list[tuple[str, str]] | None:
    """A name's arms in rule 9's form, in order: each `<condition> && '<name>'` as its condition's
    words and its name, and the last, `'<name>'`, with no condition; None for any other form."""
    arms, at = [], NAME_OPEN.match(name).end()
    while (last := NAME_LAST.fullmatch(name, at)) is None:
        arm = NAME_ARM.match(name, at)
        if arm is None:
            return None
        arms.append((condition_text(arm.group("condition")), unquote(arm.group("name"))))
        at = arm.end()
    return arms + [("", unquote(last.group("name")))] if arms else None


def check_check_posters(path: Path, jobs: dict) -> None:
    """Rule 9's poster rule, which the header says: of the jobs that can carry a MERGE_GROUP_CHECKS
    name, only that check's job in the workflow MERGE_GROUP_CHECKS maps it to, and ci.yaml's job of
    the same id, may; any other job a pull request runs would post a passing check of that name. A
    workflow that runs only when another calls it is not read: its check runs carry the caller
    job's name in front."""
    for job_id, job in jobs.items():
        if not isinstance(job, dict):
            continue
        for check in sorted(carried_names(job_name(job_id, job)) & set(MERGE_GROUP_CHECKS)):
            posters = {(MERGE_GROUP_CHECKS[check], check), (str(WORKFLOWS / "ci.yaml"), check)}
            if (path.as_posix(), str(job_id)) not in posters:
                problem(path, f"{path}: job '{job_id}' can carry the name {check}, which only "
                              f"{MERGE_GROUP_CHECKS[check]}'s job {check} and .github/workflows/ci.yaml's job "
                              f"{check} may post: a job of any other workflow a pull request runs would post "
                              f"a passing check of that name, which main's ruleset requires." + limits(path))


def check_every_base(path: Path, node: yaml.MappingNode) -> None:
    """Rule 9's base rule, which the header says: the workflow MERGE_GROUP_CHECKS maps a check to
    leaves out no base branch, from a `pull_request_target` trigger under the key written `on` with
    no filter of the base branch. The trigger is constructed from that key's own node: the loaded
    document holds `on` as True, as it holds a `yes` or a `true` key, so it cannot tell them apart."""
    base_read.add(path.as_posix())
    written = mapping_get(node, "on")
    if written is None:
        problem(path, f"{path} has no key written `on`, the key GitHub's workflow syntax reads the triggers "
                      f"from, so the workflow runs on no pull request." + limits(path))
        return
    triggers = events({"on": yaml.SafeLoader("").construct_document(copy.deepcopy(written))})
    if "pull_request_target" not in triggers:
        problem(path, f"{path} has no pull_request_target trigger, so no pull request gets this workflow's run "
                      f"from main's copy of the file, and no other job checks a pull request's head and text "
                      f"against the deployment's list." + limits(path))
        return
    spec = triggers["pull_request_target"]
    if spec is not None and not isinstance(spec, dict):
        problem(path, f"{path}: on.pull_request_target is {one_line(spec)}, neither empty nor a mapping, the "
                      f"two forms GitHub's workflow syntax gives the event, so the workflow runs on no pull "
                      f"request." + limits(path))
        return
    for key in ("branches", "branches-ignore"):
        if spec is not None and key in spec:
            problem(path, f"{path}: on.pull_request_target sets {key} ({one_line(spec[key])}), but this "
                          f"workflow must leave out no base branch: no other job checks a pull request's head "
                          f"and text against the deployment's list, so a base the filter leaves out is "
                          f"checked nowhere. GitHub runs main's copy of this file, under main's ref, whatever "
                          f"the base, so the trigger needs no filter." + limits(path))


def check_one_condition(path: Path, jobs: dict) -> None:
    """Rule 9, which the header says in full. Every job is read: its name is its `name:`, or its job
    id where it has none, as GitHub names it; a plain name that is a required check, or an
    expression any literal of which is one, selects the job. The first selected job's own `if:`
    is the condition every job of the file that waits for nothing must write, whether or not its
    name agrees with it, so a drift of the name is reported beside a drift of the others."""
    held = holder = None
    for job_id, job in jobs.items():
        if not isinstance(job, dict):
            continue
        own = condition_text(job.get("if", ""))
        name = job_name(job_id, job)
        given = "its `name:`" if "name" in job else "its job id, which GitHub names a job by when it has no `name:`"
        if "${{" not in name:
            if name in REQUIRED_CHECKS and own:
                problem(path, f"{path}: job '{job_id}' is named {name} by {given}, a check main's "
                              f"ruleset requires, as a plain word, and carries an `if:`, so where "
                              f"that `if:` skips the job its check run {name} reads as a pass. Write "
                              f"the `if:` into the name: `${{{{ <if> && '{name}' || '<another "
                              f"name>' }}}}`." + limits(path))
            continue
        yields = carried_names(name) & set(REQUIRED_CHECKS)
        if not yields:
            continue
        arms = name_arms(name)
        required = {i for i, (_, named) in enumerate(arms or []) if named in REQUIRED_CHECKS}
        if arms is None or required - {0, len(arms) - 1}:
            problem(path, f"{path}: job '{job_id}' carries `name: {name}`, which can evaluate to "
                          f"{', '.join(sorted(yields))}, a check main's ruleset requires, in a form "
                          f"this rule does not read. Write it as `${{{{ <if> && '<check>' || "
                          f"'<another name>' }}}}`, with the job's `if:` as its condition, or as "
                          f"`${{{{ <condition> && '<check>' || <second condition> && '<another name>' "
                          f"|| ... || '<another name>' }}}}` with `if: (<condition>) || <second condition> || ...`."
                          + limits(path))
            continue
        if 0 not in required:
            continue  # it yields the check only where its conditions fail (the header's rule 9)
        (wanted, check), others = arms[0], arms[1:-1]
        runs = " || ".join([f"({wanted})", *(condition for condition, _ in others)]) if others else wanted
        if runs != own:
            named_else = "".join(f", and {other} where `{condition}` holds" for condition, other in others)
            problem(path, f"{path}: job '{job_id}' is named {check}, a check main's ruleset "
                          f"requires, where `{wanted}` holds{named_else}, and runs where "
                          f"{f'`{own}` holds' if own else 'nothing skips it (it has no `if:`)'}. "
                          f"GitHub evaluates the name only where the job runs, so its `if:` must be "
                          f"`{runs}`, or the check is posted where it should not be, or "
                          f"missing where it should." + limits(path))
        # A check posted on a merge group alone (workflow_paths.MERGE_GROUP_CHECK_IF) holds no pull
        # request out of the queue, so it sets no condition for the other jobs of its file: the
        # merge group is held by every required check.
        if holder is None and wanted != condition_text(MERGE_GROUP_CHECK_IF):
            held, holder = own, str(job_id)
    if holder is None:
        return
    for job_id, job in jobs.items():
        if not isinstance(job, dict) or str(job_id) == holder or "needs" in job:
            continue
        own = condition_text(job.get("if", ""))
        if own != held:
            problem(path, f"{path}: job '{job_id}' waits for no job and writes "
                          f"`{own or 'no if:'}` where job '{holder}', which a required check is named "
                          f"for, writes `{held or 'no if:'}` in its `if:`. The jobs of this file that "
                          f"the event alone decides must write one condition, or one of them runs "
                          f"where the job named for the check does not." + limits(path))


def job_uses(node: object) -> list[str]:
    """A job-level `uses:` is a reusable-workflow call. A step-level `uses:` is an action, and
    GitHub counts no action against this limit."""
    found = []
    jobs = mapping_get(node, "jobs")
    if isinstance(jobs, yaml.MappingNode):
        for _, job in jobs.value:
            uses = mapping_get(job, "uses")
            if isinstance(uses, yaml.ScalarNode) and uses.value.strip():
                found.append(uses.value.strip())
    return found


def unique_callees(start: Path) -> list[str]:
    """Every reusable workflow the file reaches, each counted once however many jobs call it and
    however deep the tree that reaches it. The file itself is not one of them."""
    called: dict[str, None] = {}
    queue = [start]
    read = {start}
    while queue:
        node, error = composed(queue.pop(0))
        if error is not None:
            continue
        for uses in job_uses(node):
            callee = local_callee(uses)
            if callee == start:
                continue
            called[uses if callee is None else str(callee)] = None
            if callee is not None and callee not in read:
                read.add(callee)
                queue.append(callee)
    return list(called)


HELPER = "gh-read.sh"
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


def helper_reachers() -> tuple[set[str], set[str]]:
    """The basenames of the scripts of .github/scripts that reach HELPER, HELPER itself among
    them, and the names of the actions of .github/actions whose steps' `run:` reaches one: a
    script reaches it when a line of it runs or sources HELPER or a script that does
    (runs_any), followed until nothing more joins. Test files and their libraries run no step's
    API call and are left out."""
    texts: dict[str, str] = {}
    for script in Path(".github/scripts").glob("*.sh"):
        if script.name.endswith(".test.sh") or "test-lib" in script.name:
            continue
        try:
            texts[script.name] = script.read_text(errors="replace")
        except OSError:
            continue
    scripts = {HELPER}
    while True:
        joined = {name for name, text in texts.items() if name not in scripts and runs_any(text, scripts)}
        if not joined:
            break
        scripts |= joined
    actions: set[str] = set()
    for action in Path(".github/actions").glob("*/action.y*ml"):
        try:
            doc = yaml.safe_load(action.read_text(errors="replace"))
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


def check_timeout_variables(path: Path, root: object, reachers: tuple[set[str], set[str]]) -> None:
    """Rule 6 of the header: each JOB_TIMEOUT_MINUTES a job or its steps set is the job's
    timeout-minutes, each STEP_TIMEOUT_MINUTES a step sets is that step's, neither name stands in
    the workflow's env, STEP_TIMEOUT_MINUTES stands in no job's env, and a step with a limit of
    its own that reaches gh-read.sh passes that limit."""
    why = (
        " .github/scripts/gh-read.sh waits for a spent API budget within this number, measured from "
        "the job's start (STEP_TIMEOUT_MINUTES: the step's), and GitHub cancels the job at its "
        "timeout-minutes: a larger number lets the wait outlive the job, and a smaller one fails "
        "by name a wait the job had time for. Write the two as one number."
    )
    scripts, actions = reachers

    def refuse(where: object, who: str, name: str, value: str, limit: str) -> None:
        line = where.start_mark.line + 1
        problem(path, f"{path}:{line}: {who} sets {name} to {value}, but {limit}." + why, line=line)

    def misplaced(where: object, text: str) -> None:
        line = where.start_mark.line + 1
        problem(path, f"{path}:{line}: {text}", line=line)

    for name in ("JOB_TIMEOUT_MINUTES", "STEP_TIMEOUT_MINUTES"):
        value = mapping_get(mapping_get(root, "env"), name)
        if value is not None:
            misplaced(value, f"the workflow's env sets {name}, which stands for no one "
                             f"{'job' if name.startswith('JOB') else 'step'}'s timeout-minutes: set it "
                             f"in the env of each {'job' if name.startswith('JOB') else 'step'} it is "
                             f"that limit of, where this check holds it to that number.")
    jobs = mapping_get(root, "jobs")
    if not isinstance(jobs, yaml.MappingNode):
        return
    for job_name, job in jobs.value:
        if not isinstance(job, yaml.MappingNode):
            continue
        job_id = scalar(job_name)
        timeout = mapping_get(job, "timeout-minutes")
        if timeout is None:
            job_limit, job_said = "360", "its timeout-minutes is 360 (GitHub's default, as the job sets none)"
        else:
            job_limit = scalar(timeout)
            job_said = f"its timeout-minutes is {job_limit} (line {timeout.start_mark.line + 1})"
        value = mapping_get(mapping_get(job, "env"), "JOB_TIMEOUT_MINUTES")
        if value is not None and scalar(value) != job_limit:
            refuse(value, f"job {job_id}", "JOB_TIMEOUT_MINUTES", scalar(value), job_said)
        value = mapping_get(mapping_get(job, "env"), "STEP_TIMEOUT_MINUTES")
        if value is not None:
            misplaced(value, f"job {job_id}'s env sets STEP_TIMEOUT_MINUTES, which stands for no one "
                             f"step's timeout-minutes: set it in the env of the step it is that limit of.")
        steps = mapping_get(job, "steps")
        if not isinstance(steps, yaml.SequenceNode):
            continue
        for index, step in enumerate(steps.value, start=1):
            env = mapping_get(step, "env")
            own = mapping_get(step, "timeout-minutes")
            value = mapping_get(env, "JOB_TIMEOUT_MINUTES")
            if value is not None and scalar(value) != job_limit:
                refuse(value, f"job {job_id}", "JOB_TIMEOUT_MINUTES", scalar(value), job_said)
            value = mapping_get(env, "STEP_TIMEOUT_MINUTES")
            if value is None:
                if own is None:
                    continue
                run = scalar(mapping_get(step, "run")) or ""
                uses = scalar(mapping_get(step, "uses")) or ""
                via = runs_any(run, scripts)
                local = LOCAL_ACTION.match(uses)
                if local and local.group(1) in actions:
                    via.append(uses)
                if via:
                    misplaced(own, f"step {index} of job {job_id} sets timeout-minutes {scalar(own)} and "
                                   f"reaches gh-read.sh (through {', '.join(via)}), but sets no "
                                   f"STEP_TIMEOUT_MINUTES: its wait for a spent API budget would see only "
                                   f"the job's limit and could outlive the step's. Set STEP_TIMEOUT_MINUTES "
                                   f"to {scalar(own)} in the step's env.")
                continue
            if own is None:
                refuse(value, f"step {index} of job {job_id}", "STEP_TIMEOUT_MINUTES", scalar(value),
                       "the step sets no timeout-minutes")
            elif scalar(value) != scalar(own):
                refuse(value, f"step {index} of job {job_id}", "STEP_TIMEOUT_MINUTES", scalar(value),
                       f"its timeout-minutes is {scalar(own)} (line {own.start_mark.line + 1})")


# Rule 11 of the header. The directory every action of this repository is under, the names the
# runner reads an action's metadata from, and the start of an expression.
ACTIONS = Path(".github/actions")
ACTION_NAMES = {"action.yml", "action.yaml"}
EXPRESSION = "${{"

actions = (
    sorted(path for path in ACTIONS.rglob("*") if path.name in ACTION_NAMES and path.is_file())
    if ACTIONS.is_dir()
    else []
)


def takes_expression(keys: tuple[str, ...]) -> bool:
    """Whether the value at `keys`, from the action file's root, is one actions/runner's
    action_yaml.json gives an expression context: everything under `runs`, an input's `default`
    (input-default-context) and an output's `value` (output-value)."""
    if keys[:1] == ("runs",):
        return True
    return len(keys) == 3 and (keys[0], keys[2]) in {("inputs", "default"), ("outputs", "value")}


def check_action_text(path: Path, root: object) -> None:
    """Rule 11: no scalar of the action file outside takes_expression holds `${{`. The line named
    is the line of the `${{` in the file's text, where the scalar's own text holds it (a block
    scalar starts lines above it), else the scalar's first line. A node is read once, and a field
    that takes an expression marks none read, so a node an alias also places in plain text is
    still held there."""
    text = path.read_text()
    stack: list[tuple[object, tuple[str, ...]]] = [(root, ())]
    seen: set[int] = set()
    while stack:
        node, keys = stack.pop()
        if takes_expression(keys) or id(node) in seen:
            continue
        seen.add(id(node))
        if isinstance(node, yaml.MappingNode):
            stack.extend((value, keys + (scalar(name) or "",)) for name, value in node.value)
        elif isinstance(node, yaml.SequenceNode):
            stack.extend((item, keys + (str(index),)) for index, item in enumerate(node.value))
        elif isinstance(node, yaml.ScalarNode) and EXPRESSION in node.value:
            written = text[node.start_mark.index:node.end_mark.index]
            at = written.find(EXPRESSION)
            line = node.start_mark.line + 1 + (written[:at].count("\n") if at >= 0 else 0)
            field = ".".join(keys) or "the document"
            problem(
                path,
                f"{path}:{line}: the action's `{field}` holds `{EXPRESSION}`, which the runner reads "
                f"as the start of an expression. An action file gives an expression a context only "
                f"under `runs`, in an input's `default` and in an output's `value` (actions/runner's "
                f"action_yaml.json); anywhere else a function or a context the expression names "
                f"fails the load of the action (`Unrecognized function`, `Unrecognized "
                f"named-value`, then `Failed to load` the file), and every job that uses it fails "
                f"at that step. Write the text without `{EXPRESSION}`: name the condition or the "
                f"value in words, or in code quotes with no braces, such as `!cancelled()`.",
                line=line,
            )


def check_action(path: Path) -> None:
    """Rule 11 for one action file, or the refusal that says it cannot be read for it: the runner
    loads such a file no further than this check does, so an unread file is no pass."""
    node, error = composed(path)
    if error is not None:
        why = "is not valid YAML" if isinstance(error, yaml.YAMLError) else "could not be read"
        problem(
            path,
            f"{path} {why}: {one_line(error)}. The runner loads it no further than this check "
            f"does, so every job that uses the action fails at that step, and rule 11 cannot read "
            f"its text for an expression.",
        )
    elif node is not None:
        check_action_text(path, node)



REACHERS = helper_reachers()
COMMAND = service_command(Path(os.environ["WORKFLOW_CHECK_SCRIPTS"]), problem)
# Rule 10 of the header (.github/scripts/bun_test_steps.py) reads ci.yaml and every workflow of
# this repository it reaches through its calls, or nothing when the directory holds no ci.yaml.
ROUTER = WORKFLOWS / "ci.yaml"
SCOPE = ({ROUTER} | {Path(called) for called in unique_callees(ROUTER) if Path(called).is_file()}
         if ROUTER.is_file() else set())
census = Census()

bad_workflow_yaml = False
# The workflow files rules 3 and 4 refuse, as ci_workflow_rules.check() reads their paths.
refused_workflows = set()
# The MERGE_GROUP_CHECKS workflows whose `on:` rule 9's base rule read.
base_read: set[str] = set()
for path in targets:
    size = path.stat().st_size
    if size > GITHUB_CAP:
        problem(
            path,
            f"{path} is {size:,} bytes, above GitHub's own cap of {GITHUB_CAP:,} bytes (500 KB): "
            f"GitHub starts no run at all for a workflow file this size, and signals it only as a "
            f"run with no jobs in it. It is above this check's limit of {LIMIT:,} bytes as well. "
            f"Move each longer shell body into a script under .github/scripts/ and each derivation "
            f"into the workflow's notes file, as {RULE} says.",
        )
    elif size > LIMIT:
        problem(
            path,
            f"{path} is {size:,} bytes, above this check's limit of {LIMIT:,} bytes. GitHub starts "
            f"no run at all for a workflow file above its own cap of {GITHUB_CAP:,} bytes (500 "
            f"KB), and signals it only as a run with no jobs in it, so this limit keeps every file "
            f"far enough below the cap that no edit crosses it unseen. Move each longer shell body "
            f"into a script under .github/scripts/ and each derivation into the workflow's notes "
            f"file, as {RULE} says.",
        )

    node, error = composed(path)
    if error is not None:
        bad_workflow_yaml = True
        refused_workflows.add(path.as_posix())
        if isinstance(error, yaml.YAMLError):
            problem(
                path,
                f"{path} is not valid YAML: {one_line(error)}. GitHub reads it no further than "
                f"this check does, and neither can read the file's keys or its "
                f"reusable-workflow calls until the syntax is fixed." + limits(path),
            )
        else:
            problem(path, f"{path} could not be read: {one_line(error)}." + limits(path))
        continue
    if node is None:
        continue

    if check_folded_keys(path, node):
        bad_workflow_yaml = True
        refused_workflows.add(path.as_posix())
    check_timeout_variables(path, node, REACHERS)
    check_postgres_services(path, node, COMMAND, problem, runs_any)
    if path in SCOPE:
        check_bun_test_steps(path, node, problem, census)

    called = unique_callees(path)
    if len(called) > CALL_LIMIT:
        problem(
            path,
            f"{path} calls {len(called)} unique reusable workflows, above this check's limit of "
            f"{CALL_LIMIT}: {', '.join(sorted(called))}. GitHub allows {GITHUB_CALL_CAP} from a "
            f"single workflow file, counting every tree of nested calls, and a file over that cap "
            f"starts no run." + limits(path),
        )
    # Rules 8 and 9 read the file's jobs as values, loaded once; the file composed above, so a
    # load that still fails (a tag no constructor takes) leaves them nothing to read.
    document = loaded(path)
    if document is None:
        bad_workflow_yaml = True
    jobs = document.get("jobs") if isinstance(document, dict) else None
    if isinstance(jobs, dict):
        check_call_permissions(path, document, jobs)
        check_call_secrets(path, jobs)
        check_one_condition(path, jobs)
        if set(map(str, events(document))) != {"workflow_call"}:
            check_check_posters(path, jobs)
    # The document loads as a mapping, so its composed root is one, and the rule reads that.
    if isinstance(document, dict) and path.as_posix() in MERGE_GROUP_CHECKS.values():
        check_every_base(path, node)

# A MERGE_GROUP_CHECKS workflow the base rule read no mapping of (an empty file, a document that is
# no mapping, one no constructor loads) runs on no pull request, as one with no trigger does. A file
# rules 3 and 4 refused already has its refusal.
for workflow in sorted(set(MERGE_GROUP_CHECKS.values())):
    if Path(workflow) in targets and workflow not in base_read and workflow not in refused_workflows:
        problem(Path(workflow), f"{workflow} holds no workflow mapping rule 9 can read, so it runs on no pull "
                                f"request, and no other job checks a pull request's head and text against the "
                                f"deployment's list." + limits(Path(workflow)))

for path in actions:
    check_action(path)

# Rule 10's last refusal, once: the action every such job keeps its reports with.
if census.jobs:
    check_upload_action(problem)

# Rules 12 to 14 and 18, ci_workflow_rules.py's, over the tree at the working directory: each refusal
# names the file it is about, as every refusal above does. Reuse the already-parsed workflow
# documents only when every workflow parsed and constructed cleanly, with no refused keys.
# check() also gets the workflow files rules 3 and 4 refused and the action files rule 11
# refused: where its read of one of them fails, it adds no second refusal, and a failed read of
# any other file adds its own.
preloaded = (
    {path.as_posix(): documents.get(path) for path in targets}
    if not bad_workflow_yaml
    and WORKFLOWS.is_dir()
    and not any(p.is_dir() and p.suffix in SUFFIXES for p in WORKFLOWS.iterdir())
    else None
)
rule_problems, rule_report = ci_workflow_rules.check(
    documents=preloaded,
    reported_inputs={path.as_posix() for path in actions if nodes[path][1] is not None},
    refused_workflows=refused_workflows,
)
for annotation in rule_problems:
    location = f" file={escape_property(annotation.file)}" if annotation.file else ""
    problems.append(f"::{annotation.severity}{location}::{escape_message(annotation.message)}")

if problems:
    for annotation in problems:
        print(annotation)
    # Keep the stderr summary out of buffered stdout annotation lines.
    sys.stdout.flush()
    print(
        f"{len(problems)} problem(s) across the {len(targets)} workflow file(s) under {WORKFLOWS}"
        + (f" and the {len(actions)} action file(s) under {ACTIONS}" if actions else ""),
        file=sys.stderr,
    )
    sys.exit(1)

kept = (
    f"run each of {census.commands} bun test command(s) in {census.steps} step(s) of {census.jobs} "
    f"job(s) of ci.yaml's run under bun_test_run.py, each job keeping its reports" if SCOPE else
    f"keep bun test reports UNKNOWN: there is no {ROUTER}, so rule 10 read no step"
)
print(
    f"all {len(targets)} workflow files under {WORKFLOWS} are within {LIMIT:,} bytes and GitHub's "
    f"{GITHUB_CAP:,}-byte cap, parse as YAML, repeat no mapping key after upper-casing, write no "
    f"mapping key as an alias, call at most {CALL_LIMIT} unique reusable workflows, set "
    f"JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES to the timeout-minutes they stand for, start "
    f"every Postgres service with TCP password authentication and on {SETTINGS}'s command line "
    f"with a step that reads it back, grant each workflow they call "
    f"every scope it declares, pass it every secret it reads (GITHUB_TOKEN and secrets it declares optional aside), write one condition in a job's name and in every `if:` beside it, "
    f"and {kept}"
)
print(
    f"all {len(actions)} action files under {ACTIONS} hold no `{EXPRESSION}` outside `runs`, an "
    f"input's `default` and an output's `value`" if actions else
    f"action files UNKNOWN: there is no file named action.yml or action.yaml under {ACTIONS}, so "
    f"rule 11 read none"
)
for workflow in sorted(set(MERGE_GROUP_CHECKS.values())):
    print(
        f"{workflow}'s pull_request_target trigger, under the key written `on`, has no base-branch filter"
        if workflow in base_read else
        f"the base branches {workflow} runs on UNKNOWN: there is no such file, so rule 9 read no "
        f"trigger of it"
    )
print(
    f"{ROUTER} and the workflows it calls gate no job or step on a push, keep a merge-group job for "
    f"each check another workflow posts on a pull request, and restore only what a "
    f"fill saves under the same key and paths; ci-caches.yaml fills only what a workflow restores; "
    + "; ".join(rule_report)
)
PY
