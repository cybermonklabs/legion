# The merge_group_cancels_test filter's gate: what job test reads.
GATE = harness("merge_group_cancels_test", "Test the merge-group cancel decision", f"{SCRIPTS}/merge-group-cancels.test.sh", [
    (f"{SCRIPTS}/merge-group-cancels.sh", "the script under test"),
    (f"{SCRIPTS}/testdata/ci-ok-replace/dispatch-runs.json", "F-j's real dispatch run, whose actor and triggering_actor the removal cases use under their stated mutations"),
])
