# ci.yaml's dispatch-browser, dispatch-browser-pr and dispatch-references jobs and
# dispatch-browser-nightly.yaml's own job all call dispatch-browser.yaml, which holds the steps.
# ci.yaml's dispatch-browser and dispatch-browser-pr each keep a gate, whose filter its if: tests
# (dispatch-references' filter is EXCLUDED, so its steps are read under those two), and every step
# citation names the job of dispatch-browser.yaml that holds the step.
BROWSER_JOB = "dispatch-browser"
BROWSER_VISUAL = "visual"
# This suite has no tsc program of its own. It drives the SPA, which bundles the proof editor,
# and loads Playwright helpers compiled by the dashboard's e2e program. Its rows also spawn the
# dispatch command, whose bundle supplies the rest of the contracts modules it loads.
# Build contracts for dispatch e2e runs build:dispatch, whose entries are all compiled by the
# dashboard's programs (contracts-build-entries.test.ts holds the build to them). A change that
# breaks the full contracts build fails the contracts job instead.
LISTED = [
    ("dispatch_browser", "packages/contracts/src", ("dispatch_ui", "dispatch_two_builds_go"),
     "the browser suite runs the SPA built from packages/dispatch and the Playwright config and e2e helpers of "
     "packages/dispatch/e2e, which load the contracts modules dispatch_ui's programs compile, and its rows spawn "
     "the dispatch command (`packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry` runs `bun packages/envoy-client/bin/dispatch.ts`) "
     "whose bundle dispatch_two_builds_go's row builds; no step loads any other"),
]

# The gate of ci.yaml's dispatch-browser job, the full lane, one of the three callers of
# dispatch-browser.yaml (dispatch-browser-pr.py holds the second, and dispatch-references.py the
# third, kept by hand): browser_gate (ci_job_reads.py) says what it reads.
GATE = browser_gate("dispatch_browser", BROWSER_JOB)
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/cipher/store/**', "filter dispatch_browser held packages/envoy/internal/cipher/store/** by hand before the filters were computed, and the branch's edit kept it while it moved the gate read behind it: it selected 1 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
