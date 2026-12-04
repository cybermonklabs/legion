# The dispatch_browser_pr filter's gate: what job dispatch-browser-pr reads, browser_gate
# (ci_job_reads.py) as the full lane's gate is.
GATE = browser_gate("dispatch_browser_pr", BROWSER_PR_JOB)
GATE = with_reads(GATE, [
    Read(EDITED_MIGRATIONS_BASE, f"{at_browser(BROWSER_MERGE_STEP, BROWSER_MERGE)} finds the base for the report gate's only-shrink check"),
    Read(".github/scripts/fetch-depth-if-shallow.sh", f"{at_browser(BROWSER_MERGE_STEP, BROWSER_MERGE)}: edited-migrations-base.sh fetches the base through it"),
])
