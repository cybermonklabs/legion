"""Rule 10 of .github/scripts/check-workflow-files.sh: every bun test of ci.yaml's run runs under
.github/scripts/bun_test_run.py, and every job that runs one keeps its reports.

In ci.yaml and every workflow of this repository it reaches through its calls (the run a pull
request and the merge queue get), it refuses:

  - a line of a step's `run:` that runs `bun test`, or `bun run` of a script whose name starts with
    `test` (`test`, `test:web`, `test:e2e-lib`), other than as the command the wrapper runs: the
    wrapper's path (`.github/scripts/bun_test_run.py`, from any directory), a report name the
    wrapper takes (NAME, bun_test_record.py's), then that bun command. Such a run leaves no record
    bun_test_record.py's rule can read, so a run that wrote no report, or left a file out, is seen
    by nothing;
  - a step that uses `harness-pool.sh start` to start the wrapper, with no later step that
    runs `harness-pool.sh wait`;
  - a job holding a step that runs bun test, under the wrapper or not, with no step that uses
    UPLOAD_ACTION after the last such step. For a run the pool starts, the upload comes after
    the next step that runs `harness-pool.sh wait`, since the run writes its report when it ends
    in the pool;
  - the first step that uses UPLOAD_ACTION after those runs end, if its name is not UPLOAD_STEP,
    its `if:` is not `always()`, or its `check-run-id` is not `${{ job.check_run_id }}`. The
    reader finds a job's bun tests by that step's name, and the artifact by that id. The `if:`
    may instead be `always() && matrix.<key> == '<value>'`, in that spelling (GATED_UPLOAD), for
    a matrix job whose other legs run no bun test: the upload action fails a job whose steps
    wrote no report (`if-no-files-found: error`), so an upload under `always()` alone fails each
    such leg. That form passes only where every step of the job that runs bun test, starts it in
    the pool or waits on the pool has an `if:` that holds the same `matrix.<key> == '<value>'`
    as a term joined by `&&` alone, so each leg that runs a bun test keeps its reports;
  - when a job runs bun test, an upload-artifact step of UPLOAD_ACTION's own action.yml whose
    `name` is not PREFIX followed by `${{ inputs.check-run-id }}`, whose `path` is not
    `${{ runner.temp }}/` followed by REPORTS_DIR and `/`, or that does not set
    `include-hidden-files: true`; or an action.yml with no such step, or none at all. The
    reader finds the artifact by PREFIX, and the wrapper writes under REPORTS_DIR, so the action's
    copy of the two is held to the record's.

A step's refusal names the file, job, step number and name, and line. An action's refusal names
its file and line, or only its file if it cannot be read. A line whose first non-space character
is `#` is a comment unless it follows a continuation. Other lines continued with `\\` are joined.
The wrapper behind quotes (`"$GITHUB_WORKSPACE/.github/scripts/bun_test_run.py"`) is not read as
the wrapper, so its bun test is refused as a bare one. These forms are not read, and pass unread:
bun's own options before `test` (`bun --cwd x test`); a bun given by its path
(`/usr/local/bin/bun test`, `$HOME/.bun/bin/bun test`); an option between `run` and the script
(`bun run --silent test`, `bun run --cwd x test`); a quoted script name (`bun run 'test'`);
`bun <script>` with no `run`; `bunx`; a script whose name does not start with `test`; bun words
from a variable or an array
(dispatch-ui's `bun run "${web[@]}"`, which runs under the wrapper); a bun test that a script or a
local action the step runs starts (bun_test_reports.test.sh's runs of its scratch files are its
own fixtures); and every workflow ci.yaml does not reach (dispatch-unit-repeat.yaml's leg). The
names it holds steps to are bun_test_record.py's. Its tests are in bun_test_steps.test.sh.
"""
import re
from dataclasses import dataclass
from pathlib import Path

import yaml
from bun_test_record import NAME, PREFIX, REPORTS_DIR, UPLOAD_ACTION, UPLOAD_ACTION_DIR, UPLOAD_STEP, WRAPPER
from workflow_paths import mapping_get, one_line, scalar

BUN_TEST = re.compile(r"(?<![\w./$-])bun\s+(?:test(?![\w:.-])|run\s+test[\w:.-]*)")
UNDER_WRAPPER = re.compile(re.escape(WRAPPER) + r"\s+" + NAME.pattern + r"\s+$")
WRAPPED = re.compile(r"(?:^|[\s;&|(])\S*" + re.escape(WRAPPER) + r"\s")
POOL_START = re.compile(r"harness-pool\.sh\s+start\s.*" + re.escape(WRAPPER))
POOL_WAIT = re.compile(r"harness-pool\.sh\s+wait\b")
CHECK_RUN_ID = "${{ job.check_run_id }}"
ACTION_FILE = Path(UPLOAD_ACTION_DIR) / "action.yml"
ACTION_WITH = {
    "name": PREFIX + "${{ inputs.check-run-id }}",
    "path": "${{ runner.temp }}/" + REPORTS_DIR + "/",
    "include-hidden-files": "true",
}

# The one condition but `always()` that a job's upload may carry: `always()` and one matrix value,
# for a matrix job whose other legs run no bun test, since the upload action fails a job whose
# steps wrote no report (`if-no-files-found: error`). check_bun_test_steps holds each of the job's
# bun test runs and pool waits to the same term.
GATED_UPLOAD = re.compile(r"always\(\) && (matrix\.[A-Za-z_][A-Za-z0-9_-]* == '[^'\s]+')")


def holds_term(condition, term: str) -> bool:
    """Whether a step's `if:` holds `term` as one of the terms it joins with `&&` alone, the
    expression's `${{ }}` aside: an `||` anywhere could run the step without it."""
    if condition is None:
        return False
    text = condition.strip()
    if text.startswith("${{") and text.endswith("}}"):
        text = text[3:-2]
    return "||" not in text and term in (part.strip() for part in text.split("&&"))


@dataclass
class Census:
    commands: int = 0
    steps: int = 0
    jobs: int = 0


def logical_lines(text: str, first: int):
    held, start = "", None
    for offset, line in enumerate(text.split("\n")):
        if start is None:
            if line.lstrip().startswith("#"):
                continue
            start = first + offset
        if line.endswith("\\"):
            held += line[:-1] + " "
            continue
        line, held = held + line, ""
        if line.strip() and not line.lstrip().startswith("#"):
            yield start, line
        start = None
    if held.strip() and not held.lstrip().startswith("#"):
        yield start, held


def first_line(node: yaml.ScalarNode) -> int:
    """The file's line of a `run:` scalar's first line of text: a block scalar's text starts on
    the line after its `|`."""
    return node.start_mark.line + (2 if node.style in ("|", ">") else 1)


def check_bun_test_steps(path: Path, root: object, problem, census: Census) -> None:
    jobs = mapping_get(root, "jobs")
    if not isinstance(jobs, yaml.MappingNode):
        return
    for job_name, job in jobs.value:
        steps = mapping_get(job, "steps")
        if not isinstance(steps, yaml.SequenceNode):
            continue
        job_id = scalar(job_name)
        anchors = []
        for index, step in enumerate(steps.value):
            run = mapping_get(step, "run")
            if not isinstance(run, yaml.ScalarNode):
                continue
            label = f"step {index + 1} ('{scalar(mapping_get(step, 'name')) or '(no name)'}')"
            where = f"{label} of job {job_id}"
            run_line = run.start_mark.line + 1
            found = pooled = False
            for line_number, line in logical_lines(run.value, first_line(run)):
                wrapped = len(WRAPPED.findall(line))
                census.commands += wrapped
                found = found or wrapped > 0
                pooled = pooled or bool(POOL_START.search(line))
                for match in BUN_TEST.finditer(line):
                    found = True
                    if UNDER_WRAPPER.search(line[:match.start()]):
                        continue
                    problem(
                        path,
                        f"{path}:{line_number}: {where} runs `{match.group(0)}` other than under {WRAPPER}, so "
                        f"its report, if it writes one, has no marker or exit status beside it, and a run that "
                        f"wrote none or left a file out reads as complete. Run it as `{WRAPPER} <report name> "
                        f"{match.group(0)} …`, the path from the step's working directory (`../../` from a "
                        f"package's).",
                        line=line_number,
                    )
            if not found:
                continue
            census.steps += 1
            if not pooled:
                anchors.append((index, index, label, run_line))
                continue
            wait = next((later for later in range(index + 1, len(steps.value))
                         if POOL_WAIT.search(scalar(mapping_get(steps.value[later], "run")) or "")), None)
            if wait is None:
                problem(
                    path,
                    f"{path}:{run_line}: {where} starts its bun test in harness-pool.sh, and no later step of "
                    f"the job runs `harness-pool.sh wait`, so nothing waits for its report to be written before "
                    f"the job's upload.",
                    line=run_line,
                )
                wait = index
            anchors.append((wait, index, label, run_line))
        if not anchors:
            continue
        census.jobs += 1
        last, run_index, label, line = max(anchors)
        uploads = [(index, step) for index, step in enumerate(steps.value)
                   if scalar(mapping_get(step, "uses")) == UPLOAD_ACTION]
        after = [(index, step) for index, step in uploads if index > last]
        line_of_job = job_name.start_mark.line + 1
        if not after:
            last_run = f"{label}, line {line}"
            upload_after = "it"
            if last != run_index:
                wait_name = scalar(mapping_get(steps.value[last], "name")) or "(no name)"
                upload_after = f"step {last + 1}"
                wait_label = f"{upload_after} ('{wait_name}')"
                last_run += f" — harness-pool.sh starts it, and it ends at {wait_label}"
            problem(
                path,
                f"{path}:{line_of_job}: job {job_id} runs bun test (its last such run is {last_run}) "
                f"and has no step after {upload_after} that uses {UPLOAD_ACTION}"
                + (f" (its step {uploads[-1][0] + 1} does, before that run ends)" if uploads else "")
                + f", so the reports its runs write are not kept. Add, after {upload_after}, "
                f"`- name: {UPLOAD_STEP}`, "
                f"`if: always()`, `uses: {UPLOAD_ACTION}`, `with: check-run-id: {CHECK_RUN_ID}`.",
                line=line_of_job,
            )
            continue
        index, step = after[0]
        step_line = step.start_mark.line + 1
        wrong = []
        name, condition = scalar(mapping_get(step, "name")), scalar(mapping_get(step, "if"))
        check_run_id = scalar(mapping_get(mapping_get(step, "with"), "check-run-id"))
        if name != UPLOAD_STEP:
            wrong.append(f"is not named {UPLOAD_STEP!r}, the name .github/scripts/bun_test_reports.py "
                         "finds the job's records by")
        if condition != "always()":
            gated = GATED_UPLOAD.fullmatch(condition or "")
            if gated is None:
                wrong.append(("has no `if:`" if condition is None else f"runs if {condition!r}") + ", not `if: always()`, "
                             "so a job whose test failed, or that was cancelled, would keep none of its reports; "
                             "a matrix job whose other legs run no bun test writes `if: always() && "
                             "matrix.<key> == '<value>'`, in that spelling, with that term on each of its bun test runs")
            else:
                term = gated.group(1)
                for at_step in sorted({i for wait, run_index, _, _ in anchors for i in (run_index, wait)}):
                    held = scalar(mapping_get(steps.value[at_step], "if"))
                    if not holds_term(held, term):
                        held_name = scalar(mapping_get(steps.value[at_step], "name")) or "(no name)"
                        wrong.append(f"runs if {condition!r}, and step {at_step + 1} ('{held_name}'), which runs bun "
                                     "test, starts it in the pool or waits on the pool, "
                                     + ("has no `if:`" if held is None else f"runs if {held!r}")
                                     + f", which does not hold `{term}` as a term of its own, so a leg that "
                                     "skips the upload could run that bun test and keep none of its reports")
        if check_run_id != CHECK_RUN_ID:
            wrong.append(f"gives check-run-id {check_run_id!r}, not `{CHECK_RUN_ID}`, the job id the artifact is "
                         "named for")
        label = f"step {index + 1} ({name or '(no name)'!r})"
        for fault in wrong:
            problem(path, f"{path}:{step_line}: {label} of job {job_id}, its upload of the bun test "
                          f"reports, {fault}.", line=step_line)


def check_upload_action(problem) -> None:
    try:
        root = yaml.compose(ACTION_FILE.read_text())
    except (OSError, UnicodeError) as error:
        problem(ACTION_FILE, f"{ACTION_FILE} could not be read ({one_line(error)}), and every job that "
                             "runs bun test uses it to keep its reports")
        return
    except yaml.YAMLError as error:
        mark = getattr(error, "problem_mark", None)
        line = mark.line + 1 if mark is not None else 1
        problem(ACTION_FILE, f"{ACTION_FILE}:{line}: its YAML does not parse ({one_line(error)}), "
                             "and every job that runs bun test uses it to keep its reports", line=line)
        return
    runs = mapping_get(root, "runs")
    steps = mapping_get(runs, "steps")
    uploads = [step for step in (steps.value if isinstance(steps, yaml.SequenceNode) else [])
               if (scalar(mapping_get(step, "uses")) or "").startswith("actions/upload-artifact@")]
    if not uploads:
        node = steps or runs
        line = node.start_mark.line + 1 if node is not None else 1
        problem(ACTION_FILE, f"{ACTION_FILE}:{line}: it has no step that uses actions/upload-artifact, "
                             "so no job keeps its bun test reports", line=line)
        return
    for step in uploads:
        given = mapping_get(step, "with")
        for key, want in ACTION_WITH.items():
            node = mapping_get(given, key)
            got = scalar(node)
            if got != want:
                line = (node or step).start_mark.line + 1
                problem(ACTION_FILE, f"{ACTION_FILE}:{line}: its upload-artifact step gives {key} {got!r}, not "
                                     f"{want!r}, which bun_test_record.py's PREFIX and REPORTS_DIR make: the reader "
                                     f"finds the artifact by PREFIX, and the wrapper writes under REPORTS_DIR",
                        line=line)
