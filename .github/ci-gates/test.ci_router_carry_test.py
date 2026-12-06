# The ci_router_carry_test filter's gate: what job test reads. The harness copies this tree's
# tracked files and runs check-ci-filters.sh over one copy; what that check reads beyond the CI
# machinery below is the ci-filters job's to run on, so this filter names the machinery the
# harness is about: the router, the classes ci-ok reads off it, the table and the gate files.
GATE = harness("ci_router_carry_test", "Test that two jobs added to the router merge cleanly, and the carry",
               f"{SCRIPTS}/ci-router-carry.test.sh", [
    (f"{SCRIPTS}/ci-router-carry", "the script under test"),
    (f"{SCRIPTS}/ci_table_merge.py", "the carry strips the old tables and merges each file through it"),
    (f"{SCRIPTS}/ci_router_outputs.py", "the carry reuses its expression tokens without rewriting quoted literals"),
    (f"{SCRIPTS}/workflow_paths.py", "ci_router_outputs.py, whose TOKEN the carry imports, imports router, "
                                     "RouterUnreadable and LOCAL_WORKFLOWS from it"),
    (f"{SCRIPTS}/ci-job-graph.jq", "the carry derives native wait producers through this shared reader"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "the harness reads each merged job's class through it"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "ci-ok-classes.sh runs it, and check-ci-filters.sh refuses what it leaves unclassified"),
    (f"{SCRIPTS}/ci_ok_classes.py", "check-ci-filters.sh's rule 7 reads the classes through it"),
    (CI, "the harness adds two jobs to a copy of it and merges them"),
    (".github/workflows/ci-job-ci-filters.yaml", "historical fixtures reconstruct both old changes-output copies here"),
    (f"{SCRIPTS}/ci_job_reads.py", "the harness carries a copy of it from the old layout, and the check loads it"),
    (f"{SCRIPTS}/ci_filter_sources.py", "the loader of the gate files and their TAG_RUNS the check runs"),
    (f"{SCRIPTS}/ci_filter_coverage.py", "the engine of the check the harness runs over the merged tree"),
    (f"{SCRIPTS}/check-ci-filters.sh", "the check the harness runs over the merged tree"),
    (".github/ci-gates/*.py", "the harness adds a gate file per job, and the carry writes a TAG_RUNS entry into one"),
])
