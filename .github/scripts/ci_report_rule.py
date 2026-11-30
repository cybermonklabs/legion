"""Rule 26 of check-ci-filters.sh: a job of any workflow that runs the results action runs go test
only as one of the lines of REPORT_FORMS: its go test line, or the models command's line, which
runs go test itself. ci_filter_coverage.main() runs it over the workflows of the directory, as
ci_workflow_rules.directory_workflows read them once for every rule that walks it.
"""

import re

from ci_filter_coverage import error, step_label


# The action that reads a job's `go test -json` report and writes one result for each check whose
# test ran (packages/envoy/cmd/ci-report).
RESULTS_ACTION = "./.github/actions/dispatch-results"


def runs_results_action(steps) -> bool:
    """Whether one of a job's steps, each a mapping, runs RESULTS_ACTION."""
    return any(str(s.get("uses", "")).split("@")[0].rstrip("/") == RESULTS_ACTION for s in steps)


# The lines a job that runs RESULTS_ACTION may run go test with, each a whole line of a run:
# script, word for word: a go test line, and the models command's line, which runs go test itself.
# go test -json runs the test binary with -test.v=test2json, whose frame lines carry a mark. A -v
# or -test.v of any other value replaces it, so a test could print a line that reads as its own
# pass. No go test here passes one, and in the go test line each value bash fills in stands in
# double quotes after the flag that takes it (-C "$dir", -run "^($names)\$"), so it is never a
# flag. A job that needs another command adds its line here, with a row of its own in
# check-ci-filters.test.sh.
REPORT_FORMS = (
    'go -C "$dir" test -json -count=1 -run "^($names)\\$" . | tee -a "$RUNNER_TEMP/spec-report/report.jsonl" '
    '| jq -rj \'select(.Action=="output") | .Output\' || status=1',
    # The models command (tests/models/models.py) writes its --report file itself: first its own
    # results as go test -json events, each frame line of which it marks with OutputType frame,
    # then each line that reads as an event of every go test it ran for a Go check, as go printed
    # it. It runs each such go test as `go test -json -count=1 -run <pattern>`, a fuzz stage adding
    # -fuzz, -fuzztime and -timeout=0, with no -v or -test.v, and takes the pattern, the package
    # and the fuzz time from the model manifest, not from its own arguments. The formal_models gate
    # pins that argv line of the command, so check-ci-filters.sh fails when it changes.
    'python3 tests/models/models.py run "${args[@]}" --report "$RUNNER_TEMP/spec-report/report.jsonl" '
    '--summary "$RUNNER_TEMP/models-summary.md" || status=$?',
)
# A line that holds the word go and, after it, the word test is a go test this rule holds to
# REPORT_FORMS. The rule reads each line as text, not as bash: it keeps the reporting command on the
# list, and does not look for a go test that a script hides.
GO_TEST = re.compile(r"\bgo\b.*\btest\b")


def check_report_steps(workflows: dict, problems: list) -> list:
    """A job of any of workflows ({a repository-relative path: its parsed document}) that runs
    RESULTS_ACTION runs go test only as a line of REPORT_FORMS: each other line of its run: steps
    that GO_TEST matches, but a comment, is refused, and so is the job when no line of it is one of
    REPORT_FORMS. A job that does not run the action is not read. Returns its one report line,
    which says how many jobs and lines it read, so a run that read none says so."""
    forms = "; ".join(f"`{form}`" for form in REPORT_FORMS)
    jobs = listed = 0
    for path, document in workflows.items():
        for job_id, job in ((document or {}).get("jobs") or {}).items():
            steps = [s for s in (job or {}).get("steps") or [] if isinstance(s, dict)]
            if not runs_results_action(steps):
                continue
            jobs += 1
            found = False
            for step in steps:
                for line in str(step.get("run", "")).splitlines():
                    text = line.strip()
                    if text in REPORT_FORMS:
                        found = True
                        listed += 1
                    elif not text.startswith("#") and GO_TEST.search(text):
                        problems.append(error(path, f"{path} job {job_id} step \"{step_label(step)}\" runs `{text}`, "
                                                    f"which is not on the list of lines a job that runs "
                                                    f"{RESULTS_ACTION} may run go test with: {forms}"))
            if not found:
                problems.append(error(path, f"{path} job {job_id} runs {RESULTS_ACTION}, and no run: step of it "
                                            f"runs a line of the list a job that runs it may run go test with: "
                                            f"{forms}"))
    return [f"{RESULTS_ACTION}: run by {jobs} job(s), which run {listed} listed line(s)"]
