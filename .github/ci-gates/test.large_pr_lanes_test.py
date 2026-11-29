# The large_pr_lanes_test filter's gate: what job test reads.
GATE = harness("large_pr_lanes_test", "Test the large pull request's label and its approval-time ci-ok (a stand-in gh)",
        f"{SCRIPTS}/large-pr-lanes.test.sh", [
    (f"{SCRIPTS}/large-pr-lanes.sh", "the script under test"),
    *ci_retry("large-pr-lanes.sh sources it from its own directory for the retry its gh reads and writes go through"),
    (f"{SCRIPTS}/gh-read.sh", "large-pr-lanes.sh sources it from its own directory for the wait for a rate limit its "
                              "gh calls run through"),
    (".github/workflows/large-pr-lanes.yaml", "the harness drives the three modes this workflow's jobs run, "
                                              "with the job ids and the caller it passes them"),
    (".github/workflows/large-pr-label.yaml", "and the label job's, whose step runs `large-pr-lanes.sh label`"),
])
