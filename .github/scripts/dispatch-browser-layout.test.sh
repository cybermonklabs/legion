#!/usr/bin/env bash
# The layout of the browser suite's legs and of its merged report, read off the files that hold
# it: the workflows of .github/workflows, among them ci.yaml, dispatch-browser-nightly.yaml and
# dispatch-browser.yaml, the report action (.github/actions/dispatch-browser-report/action.yml)
# and the artifact name packages/dispatch/e2e/tools/shard-weights.ts reads the merged report by.
# Each case is one claim:
#
#   L1  every job of .github/workflows that calls dispatch-browser.yaml has one report job beside
#       it, which needs it and holds three steps: the checkout, the read of the run's jobs for that
#       caller and the report action for it, and no Bun setup or install of its own, under
#       !cancelled() and not when the call was skipped; the report action's first two steps set
#       Bun up and install the workspace;
#   L2  no verdict waits for a report: each report job of ci.yaml is in CI_OK_EXEMPT, in the
#       needs: of no job ci-ok reaches, and posts no ci-ok check run of its own; and each carries
#       one comment line, a why: line to the one section of .github/ci-notes/ci.md that all of
#       them name, read off the file's text since YAML keeps no comment;
#   L3  no job a check of main's ruleset (ci-ok, pr-title, private-names) reaches, through needs:,
#       a workflow it calls or a composite action its steps use, joins blob reports;
#   L4  the merged report's artifact keeps the name shard-weights.ts asks for;
#   L5  each shard and alone leg ends with its uploads, its own check, the comparison of the shard
#       legs' row ids and the ci-ok report; the two checks run on every leg whose wait step
#       succeeded, whatever its matrix value, and no failure of the browser step or of the two
#       checks can leave the leg green;
#   L6  a refused jobs read skips no step of the merged report, Bun's setup and the install among
#       them;
#   L7  every job of dispatch-browser.yaml ends with the ci-ok report step;
#   L8  every browser leg fails on a failed row.
#
# The checks are one Python program, written out below, which reads the YAML with PyYAML rather
# than matching its text, but for L2's comment lines. Each case runs it over this tree, and then
# over copies of the tree's .github/workflows, .github/actions and shard-weights.ts, the files it
# reads, each with one change planted that the case must refuse, naming that change. A copy whose
# file lacks what a change
# edits, such as a report job the tree does not hold, says so on a note line and fails its case:
# every case runs, whatever the tree holds.
#
# Run from anywhere: .github/scripts/dispatch-browser-layout.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

python3 -c 'import yaml' || { echo "FAIL: this harness reads the workflows with PyYAML, which python3 cannot import"; exit 1; }

cat > "$work/layout.py" <<'PY'
"""The layout checks of dispatch-browser-layout.test.sh over a tree, and the changes its
negative cases plant in a copy of one.

  layout.py check <case> <root>    prints one fault a line and exits 1, or exits 0 with none
  layout.py plant <change> <root>  makes the change in the copy at <root>, or exits 3 naming what
                                   the copy lacks for it
"""
import glob
import json
import os
import re
import sys

import yaml

SUITE = "./.github/workflows/dispatch-browser.yaml"
SUITE_FILE = ".github/workflows/dispatch-browser.yaml"
CI_FILE = ".github/workflows/ci.yaml"
NIGHTLY_FILE = ".github/workflows/dispatch-browser-nightly.yaml"
LANES_FILE = ".github/workflows/large-pr-lanes.yaml"
REPORT_ACTION = "./.github/actions/dispatch-browser-report"
ACTION_FILE = ".github/actions/dispatch-browser-report/action.yml"
CI_OK_REPORT = "./.github/actions/ci-ok-report"
WEIGHTS_FILE = "packages/dispatch/e2e/tools/shard-weights.ts"
REPORT_NAME = "dispatch-browser-report-1"
REPORT_JOBS = ("dispatch-browser-report", "dispatch-browser-pr-report", "dispatch-references-report")
REQUIRED = ("ci-ok", "pr-title", "private-names")
BROWSER_LEGS = ["alone", "embedder", "multiprocess", "shard", "visual"]
BROWSER_RUN = re.compile(r"playwright test|bun run e2e:|dispatch-browser-[\w-]*-suite\.sh")
HIDDEN_STATUS = re.compile(r"\|\|\s*(?:true|:)(?![\w-])|;\s*true(?![\w-])|\bset\s+\+e\b")
READINGS = (
    "dispatch-browser-reading-rows.sh",
    "dispatch-browser-reading-flake-rate.sh",
    "dispatch-browser-reading-leg-exits.sh",
    "dispatch-browser-reading-row-durations.sh",
)
OWN_CHECK = ".github/scripts/dispatch-browser-leg-check.sh own"
COMPARISON = '.github/scripts/dispatch-browser-leg-check.sh rows "${{ inputs.job }}"'
ROWS_NAME = "${{ inputs.job }}-rows-shard-${{ matrix.shard }}-${{ github.run_attempt }}"
ROWS_PATH = "${{ runner.temp }}/leg-report/rows"
VOLUMES = ("/usr/bin/gh:/usr/local/bin/gh:ro", "/usr/bin/yq:/usr/local/bin/yq:ro")
REPORT_STEP_IF = "always() && inputs.ci-ok-changes != ''"
# The own check's and the comparison's if:, exactly: every leg whose wait step succeeded runs both,
# and a leg whose wait failed runs neither, so the wait is its one failed step.
LEG_CHECK_IF = "always() && steps.wait.outcome == 'success'"
REPORT_STEP_WITH = (
    ("job", "${{ inputs.job }}"),
    ("changes", "${{ inputs.ci-ok-changes }}"),
    ("job-status", "${{ job.status }}"),
)
JOB_INPUT = re.compile(r"\$\{\{\s*inputs\.job\s*\}\}")
RUN_ATTEMPT = re.compile(r"\$\{\{\s*github\.run_attempt\s*\}\}")
SETUP_BUN = "./.github/actions/setup-bun"
INSTALL = "bun install --frozen-lockfile"
WHY_FILE = ".github/ci-notes/ci.md"
WHY_LINE = re.compile("# why: " + re.escape(WHY_FILE) + "#" + r"([a-z0-9-]+)")


class Unreadable(Exception):
    """A file a check or a change reads that is missing, or holds no YAML mapping."""


class Missing(Exception):
    """What a change edits that the copy does not hold."""


def read_yaml(root, path):
    try:
        with open(os.path.join(root, path)) as handle:
            doc = yaml.safe_load(handle)
    except OSError as error:
        raise Unreadable(f"{path} cannot be read: {error.strerror}") from None
    except yaml.YAMLError as error:
        raise Unreadable(f"{path} is no YAML: {error}") from None
    if not isinstance(doc, dict):
        raise Unreadable(f"{path} holds no mapping")
    return doc


def write_yaml(root, path, doc):
    with open(os.path.join(root, path), "w") as handle:
        yaml.safe_dump(doc, handle, sort_keys=False, width=4096, allow_unicode=True)


def workflow_files(root):
    found = []
    for pattern in ("*.yaml", "*.yml"):
        found += glob.glob(os.path.join(root, ".github", "workflows", pattern))
    return sorted(os.path.relpath(path, root) for path in found)


def jobs_of(doc):
    jobs = (doc or {}).get("jobs")
    if not isinstance(jobs, dict):
        return {}
    return {str(job_id): job for job_id, job in jobs.items() if isinstance(job, dict)}


def steps_of(entry):
    steps = (entry or {}).get("steps")
    return [step for step in steps if isinstance(step, dict)] if isinstance(steps, list) else []


def action_steps(doc):
    runs = (doc or {}).get("runs")
    return steps_of(runs) if isinstance(runs, dict) else []


def needs_of(job):
    needs = job.get("needs")
    if needs is None:
        return []
    return [str(need) for need in needs] if isinstance(needs, list) else [str(needs)]


def squash(value):
    return "" if value is None else " ".join(str(value).split())


def condition(entry):
    """An if: with its spaces squashed and a ${{ }} around the whole of it taken off."""
    text = squash(entry.get("if"))
    whole = re.fullmatch(r"\$\{\{\s*(.*?)\s*\}\}", text)
    return whole.group(1) if whole else text


def shown_if(entry):
    return f"the if: {condition(entry)}" if entry.get("if") is not None else "no if:"


def uses(entry):
    return squash(entry.get("uses")).rstrip("/")


def action_of(step):
    """The action a step uses less its version, as actions/checkout for actions/checkout@v7."""
    return uses(step).split("@")[0]


def given(step, key):
    inputs = step.get("with")
    return squash(inputs.get(key)) if isinstance(inputs, dict) else ""


def commands(step):
    """The run: of a step with each shell comment taken out, so that a comment that names a
    command, as one inside setup-bun's run: names merge-reports, runs nothing here either."""
    kept = []
    for line in str(step.get("run") or "").splitlines():
        out, quote = [], None
        for index, char in enumerate(line):
            if quote:
                if char == quote:
                    quote = None
            elif char in "'\"":
                quote = char
            elif char == "#" and (index == 0 or line[index - 1].isspace()):
                break
            out.append(char)
        kept.append("".join(out).rstrip())
    return "\n".join(kept)


def command_lines(text):
    """The commands of a run: text, a backslash at a line's end joining it to the next."""
    return [line.strip() for line in text.replace("\\\n", " ").splitlines() if line.strip()]


def label(step, index):
    if step.get("name"):
        return squash(step["name"])
    if step.get("uses"):
        return squash(step["uses"])
    first = command_lines(commands(step))
    return first[0] if first else f"step {index + 1}"


def continue_on_error(entry):
    """The continue-on-error that stands on a job or a step, or None where it is absent or false."""
    value = entry.get("continue-on-error")
    if value is None or value is False or squash(value).lower() == "false":
        return None
    return "true" if value is True else squash(value)


def report_steps(job):
    return [step for step in steps_of(job) if uses(step) == REPORT_ACTION]


def find(steps, holds, start=0):
    return next((index for index in range(start, len(steps)) if holds(steps[index])), None)


def uploads_named(part):
    return lambda step: action_of(step) == "actions/upload-artifact" and part in given(step, "name")


def is_comparison(step):
    return COMPARISON in squash(commands(step))


def is_own_check(step):
    return OWN_CHECK in squash(commands(step))


def is_browser_step(step):
    return BROWSER_RUN.search(commands(step)) is not None


def is_setup_bun(step):
    return uses(step) == SETUP_BUN


def is_install(step):
    return INSTALL in squash(commands(step))


def reached(jobs, start):
    """The jobs of start and every job they reach through needs:, within one file."""
    seen, queue = set(), list(start)
    while queue:
        job_id = queue.pop()
        if job_id in seen or job_id not in jobs:
            continue
        seen.add(job_id)
        queue += needs_of(jobs[job_id])
    return seen


def case_l1(root):
    faults, callers, docs = [], [], {}
    for path in workflow_files(root):
        name = os.path.basename(path)
        try:
            docs[name] = read_yaml(root, path)
        except Unreadable as error:
            faults.append(str(error))
            continue
        callers += [(name, job_id) for job_id, job in jobs_of(docs[name]).items() if uses(job) == SUITE]
    if not callers:
        faults.append(f"no job of .github/workflows calls {SUITE}")
    for name, caller in callers:
        jobs = jobs_of(docs[name])
        reports = [job_id for job_id, job in jobs.items() if caller in needs_of(job) and report_steps(job)]
        if len(reports) != 1:
            faults.append(
                f"{name}: job {caller} calls the browser suite, and {len(reports)} jobs that need it run "
                f"the report action ({', '.join(reports) or 'none'}), where one must"
            )
            continue
        report = reports[0]
        at = f"{name}: {report}, the report job of {caller},"
        terms = ["!cancelled()", f"needs.{caller}.result != 'skipped'"]
        if name == "ci.yaml":
            terms.append("(github.event_name != 'merge_group' || github.run_attempt == '1')")
        for term in terms:
            if term not in condition(jobs[report]):
                faults.append(f"{at} has {shown_if(jobs[report])}, which lacks {term}")
        read = re.compile(
            re.escape(f'.github/scripts/dispatch-browser-run-reads.sh jobs "$RUNNER_TEMP/jobs.json" {caller}')
            + r"(?![\w-])"
        )
        steps = steps_of(jobs[report])
        for what, holds in ((SETUP_BUN, is_setup_bun), (INSTALL, is_install)):
            for index, step in enumerate(steps):
                if holds(step):
                    faults.append(
                        f"{at} runs {what} in a step of its own ({label(step, index)}), which the report action "
                        "runs before its download"
                    )
        order = (
            ("actions/checkout", lambda step: action_of(step) == "actions/checkout"),
            (f"the read of this run's jobs for {caller}", lambda step: read.search(squash(commands(step)))),
            (f"{REPORT_ACTION} with job {caller}", lambda step: uses(step) == REPORT_ACTION and given(step, "job") == caller),
        )
        after, previous = -1, "the start of the job"
        for what, holds in order:
            found = find(steps, holds, after + 1)
            if found is None:
                faults.append(f"{at} runs no step {what} after {previous}")
            else:
                after, previous = found, what
        if len(steps) != len(order):
            faults.append(
                f"{at} has {len(steps)} steps, where it has {len(order)}: " + ", then ".join(what for what, _ in order)
            )
    if callers:
        faults += action_setup(root)
    return faults


def action_setup(root):
    """The report action's first two steps, Bun's setup and the frozen install, which its merge and
    readings one and three need and which no report job runs itself."""
    try:
        steps = action_steps(read_yaml(root, ACTION_FILE))
    except Unreadable as error:
        return [str(error)]
    faults = []
    for index, (what, holds) in enumerate(((f"uses: {SETUP_BUN}", is_setup_bun), (f"run: {INSTALL}", is_install))):
        if index >= len(steps) or not holds(steps[index]):
            shown = label(steps[index], index) if index < len(steps) else "missing"
            faults.append(f"the report action's step {index + 1} is {shown}, not {what}")
    return faults


def case_l2(root):
    ci = read_yaml(root, CI_FILE)
    jobs = jobs_of(ci)
    reports = [job_id for job_id, job in jobs.items() if job_id in REPORT_JOBS or report_steps(job)]
    if not reports:
        return [
            f"ci.yaml has no report job: none of its jobs runs {REPORT_ACTION} or is named "
            + ", ".join(REPORT_JOBS)
        ]
    faults = []
    try:
        exempt = json.loads(str((ci.get("env") or {}).get("CI_OK_EXEMPT")))
    except ValueError:
        exempt = None
    if not isinstance(exempt, list):
        faults.append("the env of ci.yaml holds no CI_OK_EXEMPT that is a JSON list")
        exempt = []
    if "ci-ok" not in jobs:
        faults.append("ci.yaml has no job ci-ok")
    judged = reached(jobs, ["ci-ok"])
    for report in reports:
        if report not in exempt:
            faults.append(f"ci.yaml: {report} is not in CI_OK_EXEMPT, so ci-ok counts it among the jobs it judges")
        for job_id in sorted(judged):
            if report in needs_of(jobs[job_id]):
                through = "" if job_id == "ci-ok" else ", which ci-ok reaches through needs:"
                faults.append(f"ci.yaml: {report} is in the needs: of {job_id}{through}, so the verdict waits for a report")
        if any(uses(step) == CI_OK_REPORT for step in steps_of(jobs[report])):
            faults.append(f"ci.yaml: {report} holds a {CI_OK_REPORT} step, so it posts a ci-ok check run of its own")
    try:
        with open(os.path.join(root, CI_FILE)) as handle:
            text = handle.read()
    except OSError as error:
        return faults + [f"{CI_FILE} cannot be read: {error.strerror}"]
    anchors = {}
    for report in reports:
        comments = comment_lines(text, report)
        if comments is None:
            faults.append(f"ci.yaml's text holds no key {report}: under jobs:")
            continue
        why = [found.group(1) for found in map(WHY_LINE.fullmatch, comments) if found]
        if len(comments) != 1 or len(why) != 1:
            faults.append(
                f"ci.yaml: {report} carries {len(comments)} comment lines ({'; '.join(comments) or 'none'}), where it "
                f"carries one, a why: line to a section of {WHY_FILE}"
            )
        if why:
            anchors[report] = why[0]
    if len(set(anchors.values())) > 1:
        faults.append(
            f"ci.yaml: the report jobs' why: lines point to {len(set(anchors.values()))} sections of {WHY_FILE} ("
            + ", ".join(f"{report} to {anchor}" for report, anchor in anchors.items())
            + "), where all of them point to one"
        )
    return faults


def comment_lines(text, job_id):
    """The comment lines of job job_id in a workflow's text: those right above its key at the key's
    indent, and every line from its key to the next key at that indent whose text starts with #,
    but those right above that next key, which are its. None where jobs: holds no such key."""
    lines = text.splitlines()
    top = next((index for index, line in enumerate(lines) if re.fullmatch(r"jobs:\s*(#.*)?", line)), None)
    if top is None:
        return None
    key = re.compile(r"  " + re.escape(job_id) + r":\s*(#.*)?")
    start = next((index for index in range(top + 1, len(lines)) if key.fullmatch(lines[index])), None)
    if start is None:
        return None

    def indent(line):
        return len(line) - len(line.lstrip(" "))

    def comment(line):
        return line.lstrip().startswith("#")

    first = start
    while first > top + 1 and comment(lines[first - 1]) and indent(lines[first - 1]) == 2:
        first -= 1
    end = start + 1
    while end < len(lines) and (not lines[end].strip() or comment(lines[end]) or indent(lines[end]) > 2):
        end += 1
    while end > start + 1 and (not lines[end - 1].strip() or comment(lines[end - 1]) and indent(lines[end - 1]) <= 2):
        end -= 1
    return [line.strip() for line in lines[first:end] if comment(line)]


def literals(name):
    text = squash(name)
    return set(re.findall(r"'([^']*)'", text)) if "${{" in text else {text}


def joins(root, step, where, how, actions):
    """What step does to join blob reports, each a fault naming where it stands, and the same of
    each step of the local composite action it uses, followed through the actions those use."""
    faults = []
    if uses(step) == REPORT_ACTION:
        faults.append(f"{where} uses {REPORT_ACTION} ({how})")
    if action_of(step) == "actions/download-artifact":
        for key in ("pattern", "name"):
            if "-blob-" in given(step, key):
                faults.append(f"{where} downloads {given(step, key)} ({how})")
    if "merge-reports" in commands(step):
        faults.append(f"{where} runs merge-reports ({how})")
    action = uses(step)
    if action.startswith("./.github/actions/") and action not in actions:
        actions.add(action)
        for file in ("action.yml", "action.yaml"):
            try:
                doc = read_yaml(root, os.path.join(action[2:], file))
            except Unreadable:
                continue
            for index, inner in enumerate(action_steps(doc)):
                faults += joins(root, inner, where, f"step {label(inner, index)} of {action}, {how}", actions)
            break
    return faults


def case_l3(root):
    faults, docs = [], {}
    for path in workflow_files(root):
        try:
            docs[os.path.basename(path)] = read_yaml(root, path)
        except Unreadable as error:
            faults.append(str(error))
    queue = []
    for check in REQUIRED:
        found = [
            (name, job_id)
            for name, doc in docs.items()
            for job_id, job in jobs_of(doc).items()
            if check == job_id or check in literals(job.get("name"))
        ]
        if not found:
            faults.append(f"no job of .github/workflows is the required check {check}: none has that id, or that quoted literal in its name:")
        queue += [(name, job_id, check) for name, job_id in found]
    seen, actions = set(), set()
    while queue:
        name, job_id, check = queue.pop(0)
        job = jobs_of(docs.get(name)).get(job_id)
        if (name, job_id) in seen or job is None:
            continue
        seen.add((name, job_id))
        queue += [(name, need, check) for need in needs_of(job)]
        if uses(job).startswith("./.github/workflows/"):
            called = os.path.basename(uses(job))
            queue += [(called, called_id, check) for called_id in jobs_of(docs.get(called))]
        for index, step in enumerate(steps_of(job)):
            how = f"step {label(step, index)}, which the required check {check} reaches"
            faults += joins(root, step, f"{name} job {job_id}", how, actions)
    if "merge" in jobs_of(docs.get("dispatch-browser.yaml")):
        faults.append("dispatch-browser.yaml has a job named merge")
    return faults


def case_l4(root):
    faults = []
    try:
        with open(os.path.join(root, WEIGHTS_FILE)) as handle:
            named = re.search(r'\bconst artifactName = "([^"]*)"', handle.read())
        if named is None:
            faults.append(f"{WEIGHTS_FILE} declares no artifactName")
    except OSError as error:
        named = None
        faults.append(f"{WEIGHTS_FILE} cannot be read: {error.strerror}")
    wanted = named.group(1) if named else REPORT_NAME
    if wanted != REPORT_NAME:
        faults.append(f"the artifact name shard-weights.ts reads is {wanted}, not {REPORT_NAME}")
    try:
        steps = action_steps(read_yaml(root, ACTION_FILE))
    except Unreadable as error:
        return faults + [str(error)]
    uploads = [step for step in steps if action_of(step) == "actions/upload-artifact"]
    if len(uploads) != 1:
        return faults + [f"{ACTION_FILE} has {len(uploads)} upload steps, where it has one"]
    raw = given(uploads[0], "name")
    name = RUN_ATTEMPT.sub("1", JOB_INPUT.sub("dispatch-browser", raw))
    if name != wanted:
        faults.append(
            f"the upload is named {raw}, which reads {name} for the job dispatch-browser at attempt 1, "
            f"where the artifact name shard-weights.ts reads is {wanted}"
        )
    inputs = uploads[0].get("with") if isinstance(uploads[0].get("with"), dict) else {}
    paths = [line.strip().rstrip("/") for line in str(inputs.get("path") or "").splitlines() if line.strip()]
    for want in ("report-html", "report.json"):
        if not any(path.split("/")[-1] == want for path in paths):
            faults.append(f"the upload's path: holds no {want}")
    return faults


def case_l5(root):
    faults = []
    jobs = jobs_of(read_yaml(root, SUITE_FILE))
    for leg in ("shard", "alone"):
        job = jobs.get(leg)
        if job is None:
            faults.append(f"dispatch-browser.yaml has no job {leg}")
            continue
        steps = steps_of(job)
        browser = find(steps, lambda step: f"dispatch-browser-{leg}-suite.sh" in commands(step))
        if browser is None:
            faults.append(f"{leg}: no step runs dispatch-browser-{leg}-suite.sh")
            continue
        after = browser + 1
        uploads = {}
        for part in ("blob", "rows", "record", "test-results") if leg == "shard" else ("blob", "record", "test-results"):
            found = find(steps, uploads_named(f"-{part}-{leg}-"), after)
            if found is None:
                faults.append(f"{leg}: no step after the browser step uploads its {part} artifact")
            else:
                uploads[part] = found
        own = find(steps, is_own_check, after)
        comparison = find(steps, is_comparison, after)
        report = find(steps, lambda step: uses(step) == CI_OK_REPORT, after)
        for what, found in (
            (f"the own check ({OWN_CHECK})", own),
            (f"the comparison step ({COMPARISON})", comparison),
            (f"the report step ({CI_OK_REPORT})", report),
        ):
            if found is None:
                faults.append(f"{leg}: no step after the browser step is {what}")
        if "rows" in uploads and "blob" in uploads and uploads["rows"] < uploads["blob"]:
            faults.append(f"{leg}: the rows upload comes before the blob upload")
        for what, found in (("own check", own), ("comparison step", comparison), ("report step", report)):
            for part, upload in uploads.items():
                if found is not None and found < upload:
                    faults.append(f"{leg}: the {what} comes before the {part} upload")
        if own is not None and comparison is not None and comparison < own:
            faults.append(f"{leg}: the comparison step comes before the own check")
        for what, found in (("own check", own), ("comparison step", comparison)):
            if found is not None and report is not None and report < found:
                faults.append(f"{leg}: the report step comes before the {what}")
        if report is not None and report != len(steps) - 1:
            faults.append(f"{leg}: the report step is not the job's last step")
        for part, upload in uploads.items():
            if not condition(steps[upload]).startswith("always()"):
                faults.append(f"{leg}: the {part} upload has {shown_if(steps[upload])}, which does not start with always()")
        for what, found in (("own check", own), ("comparison step", comparison)):
            if found is not None and condition(steps[found]) != LEG_CHECK_IF:
                faults.append(f"{leg}: the {what}'s if: is {condition(steps[found]) or 'absent'}, not exactly {LEG_CHECK_IF}")
        if report is not None and not condition(steps[report]).startswith("always()"):
            faults.append(f"{leg}: the report step has {shown_if(steps[report])}, which does not start with always()")
        if "rows" in uploads:
            rows = steps[uploads["rows"]]
            if given(rows, "name") != ROWS_NAME:
                faults.append(f"{leg}: the rows upload is named {given(rows, 'name')}, not {ROWS_NAME}")
            path = str((rows.get("with") or {}).get("path") or "").strip()
            if path != ROWS_PATH:
                faults.append(f"{leg}: the rows upload's path: is {path!r}, not the one line {ROWS_PATH}")
        for what, entry in (
            ("the job", job),
            ("the browser step", steps[browser]),
            ("the own check", steps[own] if own is not None else {}),
            ("the comparison step", steps[comparison] if comparison is not None else {}),
        ):
            if continue_on_error(entry):
                faults.append(f"{leg}: continue-on-error is {continue_on_error(entry)} on {what}")
        container = job.get("container") if isinstance(job.get("container"), dict) else {}
        volumes = [squash(volume) for volume in container.get("volumes") or []]
        for volume in VOLUMES:
            if volume not in volumes:
                faults.append(f"{leg}: its container does not mount {volume}")
    return faults


def case_l6(root):
    faults = []
    for path in (CI_FILE, NIGHTLY_FILE):
        name = os.path.basename(path)
        try:
            jobs = jobs_of(read_yaml(root, path))
        except Unreadable as error:
            faults.append(str(error))
            continue
        reports = {job_id: report_steps(job) for job_id, job in jobs.items() if report_steps(job)}
        if not reports:
            faults.append(f"{name} has no job that runs {REPORT_ACTION}")
        for job_id, steps in reports.items():
            for step in steps:
                if "!cancelled()" not in condition(step):
                    faults.append(
                        f"{name}: {job_id} runs the report action in a step with {shown_if(step)}, without "
                        "!cancelled(), so a refused jobs read before it skips the merged report"
                    )
    try:
        steps = action_steps(read_yaml(root, ACTION_FILE))
    except Unreadable as error:
        return faults + [str(error)]
    download = [
        step for step in steps
        if action_of(step) == "actions/download-artifact" and "-blob-" in given(step, "pattern") + given(step, "name")
    ]
    selection = [step for step in steps if "dispatch-browser-latest-blobs.sh" in commands(step)]
    merge = [step for step in steps if "dispatch-browser-merge-reports.sh" in commands(step)]
    upload = [step for step in steps if action_of(step) == "actions/upload-artifact"]
    for what, found in (("download of the blob reports", download), ("selection", selection), ("merge", merge), ("upload", upload)):
        if len(found) != 1:
            faults.append(f"the action has {len(found)} steps that are the {what}, where it has one")
    if len(download) == 1 and "!cancelled()" not in condition(download[0]):
        faults.append(f"the download step has {shown_if(download[0])}, without !cancelled()")
    for what, step, before in (
        ("selection", selection, download),
        ("merge", merge, selection),
    ):
        if len(step) != 1 or len(before) != 1:
            continue
        if step[0].get("if") is None:
            faults.append(f"the {what} step has no if:, so it runs on success() alone")
            continue
        if "!cancelled()" not in condition(step[0]):
            faults.append(f"the {what} step has {shown_if(step[0])}, without !cancelled()")
        named = before[0].get("id")
        if not named:
            faults.append(f"the step before the {what} has no id:, so the {what} cannot name its conclusion")
        elif f"steps.{named}.conclusion" not in condition(step[0]):
            faults.append(f"the {what} step has {shown_if(step[0])}, which does not name steps.{named}.conclusion")
    for script in READINGS:
        found = [step for step in steps if script in commands(step)]
        if len(found) != 1:
            faults.append(f"the action has {len(found)} steps that run {script}, where it has one")
        upload += found
    for step in upload:
        if "always()" not in condition(step):
            faults.append(f"the step {label(step, steps.index(step))} has {shown_if(step)}, without always()")
    for what, holds in (("Bun's setup", is_setup_bun), ("frozen install", is_install)):
        found = [step for step in steps if holds(step)]
        if len(found) != 1:
            faults.append(f"the action has {len(found)} steps that are its {what}, where it has one")
        elif "!cancelled()" not in condition(found[0]):
            faults.append(
                f"the action's {what} step has {shown_if(found[0])}, without !cancelled(), so a refused jobs read "
                "before the action skips it and the merge and readings that need it"
            )
    return faults


def case_l7(root):
    faults, named = [], []
    jobs = jobs_of(read_yaml(root, SUITE_FILE))
    if not jobs:
        return ["dispatch-browser.yaml has no jobs"]
    for job_id, job in jobs.items():
        steps = steps_of(job)
        last = steps[-1] if steps else None
        if last is None or uses(last) != CI_OK_REPORT:
            shown = label(last, len(steps) - 1) if last is not None else "missing, as it has no steps"
            faults.append(f"dispatch-browser.yaml job {job_id}: its last step is {shown}, not {CI_OK_REPORT}")
            named.append(job_id)
            continue
        differs = []
        if condition(last) != REPORT_STEP_IF:
            differs.append(f"if: {condition(last) or 'absent'} where it must be {REPORT_STEP_IF}")
        for key, want in REPORT_STEP_WITH:
            if given(last, key) != want:
                differs.append(f"with.{key} {given(last, key) or 'absent'} where it must be {want}")
        if differs:
            faults.append(f"dispatch-browser.yaml job {job_id}: its last step runs the report with " + "; ".join(differs))
            named.append(job_id)
    if named:
        faults.append("the jobs whose last step is not the report step: " + ", ".join(named))
    return faults


def case_l8(root):
    faults, legs = [], {}
    jobs = jobs_of(read_yaml(root, SUITE_FILE))
    for job_id, job in jobs.items():
        found = [index for index, step in enumerate(steps_of(job)) if is_browser_step(step)]
        if found:
            legs[job_id] = found
    if sorted(legs) != BROWSER_LEGS:
        faults.append(f"the jobs that run browser rows are {', '.join(sorted(legs)) or 'none'}, not {', '.join(BROWSER_LEGS)}")
    for job_id, found in legs.items():
        job = jobs[job_id]
        steps = steps_of(job)
        if continue_on_error(job):
            faults.append(f"job {job_id}: continue-on-error is {continue_on_error(job)} on the job, so a failed row leaves it green")
        for index in found:
            step = steps[index]
            where = label(step, index)
            if continue_on_error(step):
                faults.append(f"job {job_id}: continue-on-error is {continue_on_error(step)} on its browser step ({where})")
            text = commands(step)
            for hidden in HIDDEN_STATUS.finditer(text):
                faults.append(f"job {job_id}: a browser step holds {hidden.group(0)}, which hides the command's status ({where})")
            lines = command_lines(text)
            if not lines or not BROWSER_RUN.search(lines[-1]):
                faults.append(f"job {job_id}: a browser step ends in {lines[-1] if lines else 'nothing'}, not in the browser command ({where})")
    return faults


CASES = {
    "L1": case_l1,
    "L2": case_l2,
    "L3": case_l3,
    "L4": case_l4,
    "L5": case_l5,
    "L6": case_l6,
    "L7": case_l7,
    "L8": case_l8,
}


def job_in(doc, job_id):
    jobs = doc.get("jobs")
    job = jobs.get(job_id) if isinstance(jobs, dict) else None
    if not isinstance(job, dict):
        raise Missing(f"the copy holds no job {job_id} to change")
    return job


def step_list(entry, where):
    steps = entry.get("steps")
    if not isinstance(steps, list):
        raise Missing(f"the copy's {where} has no steps to change")
    return steps


def step_at(steps, holds, what):
    for index, step in enumerate(steps):
        if isinstance(step, dict) and holds(step):
            return index
    raise Missing(f"the copy holds no {what} to change")


def action_step_list(doc):
    runs = doc.get("runs")
    return step_list(runs if isinstance(runs, dict) else {}, "report action")


def drop_pr_report(doc):
    (doc.get("jobs") or {}).pop("dispatch-browser-pr-report", None)


def report_in_judged_needs(doc):
    job_in(doc, "dispatch-browser-report")
    judged = job_in(doc, "priority-conflicts")
    judged["needs"] = needs_of(judged) + ["dispatch-browser-report"]


def ci_ok_report_on_report(doc):
    step_list(job_in(doc, "dispatch-browser-report"), "dispatch-browser-report").append(
        {"if": "always()", "uses": CI_OK_REPORT, "with": {"changes": "${{ toJSON(needs.changes) }}", "job-status": "${{ job.status }}"}}
    )


def blob_download_on_shard(doc):
    step_list(job_in(doc, "shard"), "shard").append(
        {
            "name": "Download every leg's blob report",
            "uses": "actions/download-artifact@v8",
            "with": {"pattern": "${{ inputs.job }}-blob-*", "path": "${{ runner.temp }}/blobs"},
        }
    )


def report_action_on(job_id):
    def change(doc):
        step_list(job_in(doc, job_id), job_id).append({"uses": REPORT_ACTION, "with": {"job": "dispatch-browser"}})
    return change


def upload_renamed(doc):
    steps = action_step_list(doc)
    upload = steps[step_at(steps, lambda step: action_of(step) == "actions/upload-artifact", "upload step")]
    upload.setdefault("with", {})["name"] = "${{ inputs.job }}-merged-report-${{ github.run_attempt }}"


def shard_steps(doc):
    return step_list(job_in(doc, "shard"), "shard")


def comparison_before_rows(doc):
    steps = shard_steps(doc)
    step_at(steps, uploads_named("-rows-shard-"), "rows upload")
    moved = steps.pop(step_at(steps, is_comparison, "comparison step"))
    steps.insert(step_at(steps, uploads_named("-rows-shard-"), "rows upload"), moved)


def comparison_on_leg_six(doc):
    steps = shard_steps(doc)
    steps[step_at(steps, is_comparison, "comparison step")]["if"] = "always() && matrix.shard == 6"


def comparison_continues(doc):
    steps = shard_steps(doc)
    steps[step_at(steps, is_comparison, "comparison step")]["continue-on-error"] = True


def own_check_continues(doc):
    steps = shard_steps(doc)
    steps[step_at(steps, is_own_check, "own check")]["continue-on-error"] = True


def own_check_without_wait_guard(doc):
    steps = shard_steps(doc)
    steps[step_at(steps, is_own_check, "own check")]["if"] = "always()"


def report_step_without_if(doc):
    steps = step_list(job_in(doc, "dispatch-browser-report"), "dispatch-browser-report")
    steps[step_at(steps, lambda step: uses(step) == REPORT_ACTION, "step that runs the report action")].pop("if", None)


def setup_bun_in_report_job(doc):
    steps = step_list(job_in(doc, "dispatch-browser-report"), "dispatch-browser-report")
    steps.insert(step_at(steps, lambda step: action_of(step) == "actions/checkout", "checkout") + 1, {"uses": SETUP_BUN})


def install_after_download(doc):
    steps = action_step_list(doc)
    moved = steps.pop(step_at(steps, is_install, "install step"))
    download = step_at(
        steps, lambda step: action_of(step) == "actions/download-artifact" and "-blob-" in given(step, "pattern"), "download"
    )
    steps.insert(download + 1, moved)


def install_without_if(doc):
    steps = action_step_list(doc)
    steps[step_at(steps, is_install, "install step")].pop("if", None)


def report_job_second_comment(text):
    """A comment line under dispatch-browser-report's key, beside its why: line above the key."""
    lines = text.split("\n")
    if "  dispatch-browser-report:" not in lines:
        raise Missing("the copy holds no job dispatch-browser-report to change")
    at = lines.index("  dispatch-browser-report:")
    return "\n".join(lines[: at + 1] + ["    # The report merges the legs' blob reports."] + lines[at + 1 :])


def report_why_elsewhere(text):
    """dispatch-browser-pr-report's why: line pointing to another section of ci.md than the others."""
    lines = text.split("\n")
    if "  dispatch-browser-pr-report:" not in lines:
        raise Missing("the copy holds no job dispatch-browser-pr-report to change")
    at = lines.index("  dispatch-browser-pr-report:")
    if at == 0 or not WHY_LINE.fullmatch(lines[at - 1].strip()):
        raise Missing("the copy's dispatch-browser-pr-report has no why: line right above its key to change")
    lines[at - 1] = "  # why: " + WHY_FILE + "#" + "how-a-slow-suite-is-held-back-on-a-pull-request"
    return "\n".join(lines)


def selection_without_if(doc):
    steps = action_step_list(doc)
    steps[step_at(steps, lambda step: "dispatch-browser-latest-blobs.sh" in commands(step), "selection step")].pop("if", None)


def embedder_last_step_off(doc):
    steps = step_list(job_in(doc, "embedder"), "embedder")
    if not steps:
        raise Missing("the copy's embedder has no step to take off")
    steps.pop()


def visual_browser_continues(doc):
    steps = step_list(job_in(doc, "visual"), "visual")
    steps[step_at(steps, is_browser_step, "browser step of visual")]["continue-on-error"] = True


def embedder_or_true(doc):
    steps = step_list(job_in(doc, "embedder"), "embedder")
    step = steps[step_at(steps, is_browser_step, "browser step of embedder")]
    step["run"] = str(step["run"]).rstrip("\n") + " || true\n"


def multiprocess_continues(doc):
    job_in(doc, "multiprocess")["continue-on-error"] = True


EXTRA_WORKFLOW = {
    "name": "Extra browser lane",
    "on": "workflow_dispatch",
    "jobs": {"browser": {"uses": SUITE, "with": {"lane": "full", "job": "browser"}}},
}

CHANGES = {
    "drop-pr-report": (CI_FILE, drop_pr_report),
    "extra-workflow": (".github/workflows/extra-browser.yaml", None),
    "report-in-judged-needs": (CI_FILE, report_in_judged_needs),
    "ci-ok-report-on-report": (CI_FILE, ci_ok_report_on_report),
    "blob-download-on-shard": (SUITE_FILE, blob_download_on_shard),
    "report-action-on-priority-conflicts": (CI_FILE, report_action_on("priority-conflicts")),
    "report-action-on-pr-title": (CI_FILE, report_action_on("pr-title")),
    "report-action-on-lanes-ci-ok": (LANES_FILE, report_action_on("ci-ok")),
    "upload-renamed": (ACTION_FILE, upload_renamed),
    "comparison-before-rows": (SUITE_FILE, comparison_before_rows),
    "comparison-on-leg-six": (SUITE_FILE, comparison_on_leg_six),
    "comparison-continues": (SUITE_FILE, comparison_continues),
    "own-check-continues": (SUITE_FILE, own_check_continues),
    "own-check-without-wait-guard": (SUITE_FILE, own_check_without_wait_guard),
    "report-step-without-if": (CI_FILE, report_step_without_if),
    "selection-without-if": (ACTION_FILE, selection_without_if),
    "setup-bun-in-report-job": (CI_FILE, setup_bun_in_report_job),
    "install-after-download": (ACTION_FILE, install_after_download),
    "install-without-if": (ACTION_FILE, install_without_if),
    "embedder-last-step-off": (SUITE_FILE, embedder_last_step_off),
    "visual-browser-continues": (SUITE_FILE, visual_browser_continues),
    "embedder-or-true": (SUITE_FILE, embedder_or_true),
    "multiprocess-continues": (SUITE_FILE, multiprocess_continues),
}

# The changes made to a file's text, since YAML keeps no comment.
TEXT_CHANGES = {
    "report-job-second-comment": (CI_FILE, report_job_second_comment),
    "report-why-elsewhere": (CI_FILE, report_why_elsewhere),
}


def main():
    mode, what, root = sys.argv[1:4]
    if mode == "check":
        try:
            faults = CASES[what](root)
        except Unreadable as error:
            faults = [str(error)]
        for fault in faults:
            print(fault)
        sys.exit(1 if faults else 0)
    if what in TEXT_CHANGES:
        path, change = TEXT_CHANGES[what]
        try:
            with open(os.path.join(root, path)) as handle:
                text = change(handle.read())
        except (OSError, Missing) as error:
            print(f"{what} changes nothing: {error}")
            sys.exit(3)
        with open(os.path.join(root, path), "w") as handle:
            handle.write(text)
        return
    path, change = CHANGES[what]
    if change is None:
        write_yaml(root, path, EXTRA_WORKFLOW)
        return
    try:
        doc = read_yaml(root, path)
        change(doc)
    except (Unreadable, Missing) as error:
        print(f"{what} changes nothing: {error}")
        sys.exit(3)
    write_yaml(root, path, doc)


main()
PY

# layout <case> <root>: the checker's case over the tree at <root>, setting `out` to what it
# printed and `status` to its exit code. Not a subshell, so both survive the call.
layout() {
  set +e
  out=$(python3 -B "$work/layout.py" check "$1" "$2" 2>&1)
  status=$?
  set -e
}

# holds <text> <string>: true/false for check, reading <string> as it is written and not as a
# pattern, since the faults the checker names hold the ${{ }}, || and () of the workflows.
holds() { grep -qF -- "$2" <<<"$1" && echo true || echo false; }

# shown: what the checker printed, under the check that failed.
shown() { sed 's/^/      /' <<<"$out"; }

# on_tree <case> <what>: the case over this tree, which must pass; each fault it names is printed
# when it does not.
on_tree() {
  layout "$1" "$repo"
  check "$2" "$(is "$status" 0)"
  [ "$status" -eq 0 ] || shown
}

# refused <case> <change> <fault> <what>: <change>, planted in a copy of the files the checker
# reads, which the case must refuse, naming <fault>. A change whose target the copy lacks says so
# on a note line, and the copy is checked unchanged; the checker's own lines are printed under a
# failed check only for a change that was planted.
copies=0
refused() {
  local root note
  copies=$((copies + 1))
  root="$work/copy-$copies"
  mkdir -p "$root/.github" "$root/packages/dispatch/e2e/tools"
  cp -R "$repo/.github/workflows" "$repo/.github/actions" "$root/.github/"
  cp "$repo/packages/dispatch/e2e/tools/shard-weights.ts" "$root/packages/dispatch/e2e/tools/"
  if ! note=$(python3 -B "$work/layout.py" plant "$2" "$root" 2>&1); then
    echo "  note: $note"
  fi
  layout "$1" "$root"
  check "$4: refused" "$(is "$status" 1)"
  check "$4: names $3" "$(holds "$out" "$3")"
  [ -n "$note" ] || [ "$(holds "$out" "$3")" = true ] || shown
  rm -rf "$root"
}

echo "case: L1 each caller of the browser suite has its report job"
on_tree L1 "every job of .github/workflows that calls dispatch-browser.yaml has one report job, of the report's shape"
refused L1 drop-pr-report 'ci.yaml: job dispatch-browser-pr calls the browser suite' \
  "a copy without dispatch-browser-pr-report"
refused L1 extra-workflow 'extra-browser.yaml: job browser calls the browser suite' \
  "a copy with a third workflow whose job calls the suite and has no report job"
refused L1 setup-bun-in-report-job \
  'ci.yaml: dispatch-browser-report, the report job of dispatch-browser, runs ./.github/actions/setup-bun in a step of its own' \
  "a copy whose dispatch-browser-report sets Bun up in a step of its own"
refused L1 install-after-download "the report action's step 2 is Download every leg's blob report, not run: bun install" \
  "a copy whose report action installs the workspace after its download"

echo "case: L2 no verdict waits for a report"
on_tree L2 "ci.yaml has report jobs, each exempt from ci-ok, needed by no job ci-ok judges, posting no ci-ok, and carrying one why: line to one section"
refused L2 report-in-judged-needs 'ci.yaml: dispatch-browser-report is in the needs: of priority-conflicts' \
  "a copy whose priority-conflicts, a job ci-ok judges, needs dispatch-browser-report"
refused L2 ci-ok-report-on-report 'ci.yaml: dispatch-browser-report holds a ./.github/actions/ci-ok-report step' \
  "a copy whose dispatch-browser-report runs ci-ok-report"
refused L2 report-job-second-comment 'ci.yaml: dispatch-browser-report carries 2 comment lines' \
  "a copy whose dispatch-browser-report carries a comment line beside its why: line"
refused L2 report-why-elsewhere "ci.yaml: the report jobs' why: lines point to 2 sections" \
  "a copy whose dispatch-browser-pr-report's why: line points to another section"

echo "case: L3 no required job joins blob reports"
on_tree L3 "no job that ci-ok, pr-title or private-names reaches joins blob reports, and dispatch-browser.yaml has no merge job"
refused L3 blob-download-on-shard 'dispatch-browser.yaml job shard downloads ${{ inputs.job }}-blob-*' \
  "a copy whose dispatch-browser.yaml downloads the legs' blob reports again"
refused L3 report-action-on-priority-conflicts 'ci.yaml job priority-conflicts uses ./.github/actions/dispatch-browser-report' \
  "a copy whose priority-conflicts, which ci-ok needs, runs the report action with every needs: as it was"
refused L3 report-action-on-pr-title 'ci.yaml job pr-title uses ./.github/actions/dispatch-browser-report' \
  "a copy whose pr-title, which ci-ok does not need, runs the report action"
refused L3 report-action-on-lanes-ci-ok 'large-pr-lanes.yaml job ci-ok uses ./.github/actions/dispatch-browser-report' \
  "a copy whose large-pr-lanes.yaml ci-ok runs the report action"

echo "case: L4 the merged report keeps the name its reader asks for"
on_tree L4 "the report action uploads dispatch-browser-report-1 for the job dispatch-browser at attempt 1, as shard-weights.ts reads it, with report-html and report.json"
refused L4 upload-renamed 'the upload is named ${{ inputs.job }}-merged-report-${{ github.run_attempt }}' \
  "a copy whose report action uploads under another name"

echo "case: L5 the legs' last steps"
on_tree L5 "each shard and alone leg uploads, checks its own report, compares the shard legs' rows and reports ci-ok last, both checks on every leg whose wait succeeded, none of it left green by a failure"
refused L5 comparison-before-rows 'shard: the comparison step comes before the rows upload' \
  "a copy whose shard leg compares before it uploads its rows"
refused L5 comparison-on-leg-six "shard: the comparison step's if: is always() && matrix.shard == 6" \
  "a copy whose shard legs compare in shard (6) alone"
refused L5 comparison-continues 'shard: continue-on-error is true on the comparison step' \
  "a copy whose comparison step continues on error"
refused L5 own-check-continues 'shard: continue-on-error is true on the own check' \
  "a copy whose own check continues on error"
refused L5 own-check-without-wait-guard "shard: the own check's if: is always(), not exactly always() && steps.wait.outcome == 'success'" \
  "a copy whose own check runs on a leg whose wait failed"

echo "case: L6 a refused jobs read does not stop the merged report"
on_tree L6 "the step that runs the report action, and each step inside it, runs after a refused jobs read"
refused L6 report-step-without-if 'ci.yaml: dispatch-browser-report runs the report action in a step with no if:' \
  "a copy whose dispatch-browser-report runs the action without an if"
refused L6 selection-without-if 'the selection step has no if:' \
  "a copy whose report action selects the blobs without an if"
refused L6 install-without-if "the action's frozen install step has no if:, without !cancelled()" \
  "a copy whose report action installs the workspace without an if"

echo "case: L7 each job of the browser suite ends with the report step"
on_tree L7 "every job of dispatch-browser.yaml ends with the ci-ok report step"
refused L7 embedder-last-step-off 'dispatch-browser.yaml job embedder: its last step is' \
  "a copy whose embedder lacks its last step"

echo "case: L8 every browser leg fails on a failed row"
on_tree L8 "shard, alone, multiprocess, embedder and visual run browser rows, and a failed row fails each"
refused L8 visual-browser-continues 'job visual: continue-on-error is true on its browser step' \
  "a copy whose visual browser step continues on error"
refused L8 embedder-or-true 'job embedder: a browser step holds || true' \
  "a copy whose embedder command ends in || true"
refused L8 multiprocess-continues 'job multiprocess: continue-on-error is true on the job' \
  "a copy whose multiprocess job continues on error"

summary "the browser suite's legs and merged report are laid out as their readers and ci-ok need"
