# The cancel_started_act_test filter's gate: what job test reads.
GATE = harness("cancel_started_act_test", "Test the merge queue's cancel acts and their report (a stand-in gh)",
        f"{SCRIPTS}/cancel-started-act.test.sh", [
    (f"{SCRIPTS}/cancel-started-act.sh", "the script under test: the started, replacement and removal acts, and the report"),
    (f"{SCRIPTS}/gh-read.sh", "the script sources it: gh_read's ladder is the retry the harness tests"),
    (f"{SCRIPTS}/merge-group-cancels.sh", "the act runs it for the decision it acts on"),
    (".github/workflows/ci.yaml", "the rows read the cancel step and the jobs off it"),
    (f"{SCRIPTS}/testdata/ci-ok-replace/dispatch-runs.json", "F-j's real dispatch run, whose actor and triggering_actor the stand-in gh serves under the cases' stated mutations"),
    (f"{SCRIPTS}/testdata/ci-ok-replace/run-47251097814.json", "F-i's real merge-group run, which the stand-in gh serves as the replacement title's named run"),
])
