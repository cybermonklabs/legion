# The check_image_trigger_paths_test filter's gate: what job test reads.
GATE = harness("check_image_trigger_paths_test", "Test the image trigger path check",
        f"{SCRIPTS}/check-image-trigger-paths.test.sh", [
    (f"{SCRIPTS}/check-image-trigger-paths.sh", "the script under test"),
    (f"{SCRIPTS}/ci_filter_sources.py", "the owner metadata reader, symlinked beside the checker in each fixture"),
    (".github/ci-gates/*.py", "the checker loads its image-check collections from every gate file through "
                              "ci_filter_sources.py's load_gate_files, which the fixtures run over gate files of "
                              "their own"),
    (f"{SCRIPTS}/workflow_paths.py", "`.github/scripts/check-image-trigger-paths.test.sh#fixture` symlinks in the path model the script imports"),
    (f"{SCRIPTS}/ci_ok_classes.py", "the image check reads approved caller selections through this jq bridge"),
    (f"{SCRIPTS}/ci-job-graph.jq", "the closed caller-selection reader the image check and its fixtures run"),
])
