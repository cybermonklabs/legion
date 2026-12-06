# The ci_scope_test filter's gate: what job test reads.
GATE = harness("ci_scope_test", "Test the dispatch selector and the pull request's runs (a stand-in GitHub)",
               f"{SCRIPTS}/ci-scope.test.sh", [
    (f"{SCRIPTS}/ci-scope.sh", "the script under test, which every case runs in a fixture root as the scope step runs it"),
    (f"{SCRIPTS}/ci-job-graph.jq", "the job graph ci-scope.sh reads the flags, the step gates, a request's closure "
                                   "and its refusal from, whose functions the harness holds"),
    (f"{SCRIPTS}/gh-read.sh", "ci-scope.sh sources it for its reads of the pull requests"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "a negative copy of the selector reads the tested outputs through it, and the "
                                    "harness links it into each fixture root"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "ci-ok-classes.sh runs it"),
    (".github/wait-in-place-producers.yaml", "every case places it in its fixture root, and each closure the harness "
                                             "walks reads it"),
    (f"{SCRIPTS}/testdata/ci-scope/**", "the stand-in gh put first on PATH, the pulls API answers it serves and the "
                                        "fixture jobs the cases add to a copy of ci.yaml"),
    (f"{SCRIPTS}/ci-pull-request-runs.sh", "ci-scope.sh hands a pull request's run to its same-head mode, and the "
                                           "step's second harness tests both its modes"),
    (f"{SCRIPTS}/ci-pull-request-runs.test.sh", "the step's second harness, which sources test-lib.sh too"),
    (f"{SCRIPTS}/testdata/ci-pull-request-runs/**", "the event payloads and the runs, jobs, compare and cancel "
                                                    "answers both harnesses serve"),
    (f"{SCRIPTS}/testdata/ci-replacement/gh", "the stand-in gh the second harness puts first on PATH, which hands "
                                              "every other call to the first's"),
])
