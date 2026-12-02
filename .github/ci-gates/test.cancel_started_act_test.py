# The cancel_started_act_test filter's gate: what job test reads.
GATE = harness("cancel_started_act_test", "Test the merge queue's cancel acts and their report (a stand-in gh)",
        f"{SCRIPTS}/cancel-started-act.test.sh", [
    (f"{SCRIPTS}/cancel-started-act.sh", "the script under test: the started act, the removal act and the report"),
    (f"{SCRIPTS}/gh-read.sh", "the script sources it: gh_read's ladder is the retry the harness tests"),
    (f"{SCRIPTS}/merge-group-cancels.sh", "the act runs it for the decision it acts on"),
])
