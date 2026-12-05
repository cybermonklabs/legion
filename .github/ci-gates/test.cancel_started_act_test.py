# The cancel_started_act_test filter's gate: what job test reads.
GATE = harness("cancel_started_act_test", "Test the merge queue's cancel acts and their report (a stand-in gh)",
        f"{SCRIPTS}/cancel-started-act.test.sh", [
    (f"{SCRIPTS}/cancel-started-act.sh", "the script under test: the started act, the removal act and the report"),
    (f"{SCRIPTS}/gh-read.sh", "the script sources it: gh_read's ladder is the retry the harness tests"),
    (f"{SCRIPTS}/merge-group-cancels.sh", "the act runs it for the decision it acts on"),
    (".github/merge-group-cancels.cases.json", "the table of cases the decision the act runs is held to: the act reads "
     "nothing of it, but a changed case is a changed rule of the decision whose lines the act acts on"),
    (CI, "the harness's workflow: row runs the step of it that runs the started act, as GitHub's runner runs it"),
    (".github/workflows/merge-group-removed.yaml", "the harness's workflow: row runs the step of it that runs the "
     "removal act, as GitHub's runner runs it"),
])
