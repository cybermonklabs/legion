# The check_test_reach_test filter's gate: what job test reads.
GATE = harness("check_test_reach_test", "Test the test-reach search", f"{SCRIPTS}/check-test-reach.test.sh", [
    (f"{SCRIPTS}/check-test-reach.sh", "the script under test"),
    (f"{SCRIPTS}/go_test_steps.py", "the step reader the search imports, linked into each fixture"),
    (f"{SCRIPTS}/audited_scripts.py", "the readings of the scripts a step runs, which the step reader imports, linked into each fixture"),
    (f"{SCRIPTS}/go_build_tags.py", "the tag reader the search imports, linked into each fixture"),
    (f"{SCRIPTS}/workflow_paths.py", "the reader of a workflow's events the search imports, linked into each fixture"),
    (f"{SCRIPTS}/bun_test_record.py", "the module the search imports the Bun test wrapper's path from, linked into each fixture"),
])
