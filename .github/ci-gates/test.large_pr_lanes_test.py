# The large_pr_lanes_test filter's gate: what job test reads.
GATE = harness("large_pr_lanes_test", "Test the large pull request's label and its approval-time ci-ok (a stand-in gh)",
        f"{SCRIPTS}/large-pr-lanes.test.sh", [
    (f"{SCRIPTS}/large-pr-lanes.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "large-pr-lanes.sh sources it for its bounded gh reads and writes"),
    (".github/workflows/large-pr-lanes.yaml", "the harness drives the three modes this workflow's jobs run, "
                                              "with the job ids and the caller it passes them"),
    (".github/workflows/large-pr-label.yaml", "and the label job's, whose step runs `large-pr-lanes.sh label`"),
    (CI, "the hold reads CI_OK_EXEMPT off it, the jobs it does not count as open, and the hold's cases run "
         "with this tree's copy"),
    (f"{SCRIPTS}/testdata/large-pr-lanes/jobs-filter-latest-47333519318.json",
     "the captured jobs answer of a re-run approval-time run that the hold's cases read"),
])
