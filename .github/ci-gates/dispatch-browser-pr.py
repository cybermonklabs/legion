BROWSER_PR_JOB = "dispatch-browser-pr"
# The pull-request lane runs the same suite as dispatch-browser, so it takes the same union.
LISTED = [
    ("dispatch_browser_pr", "packages/contracts/src", ("dispatch_ui", "dispatch_two_builds_go"),
     "the browser suite's pull-request lane runs the SPA built from packages/dispatch and the Playwright config "
     "and e2e helpers of packages/dispatch/e2e, which load the contracts modules dispatch_ui's programs compile, "
     "and its rows spawn the dispatch command (`packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry` runs "
     "`bun packages/envoy-client/bin/dispatch.ts`) whose bundle dispatch_two_builds_go's row builds; no step loads "
     "any other"),
]

# The dispatch_browser_pr filter's gate: what job dispatch-browser-pr reads, browser_gate
# (ci_job_reads.py) as the full lane's gate is.
GATE = browser_gate("dispatch_browser_pr", BROWSER_PR_JOB)
