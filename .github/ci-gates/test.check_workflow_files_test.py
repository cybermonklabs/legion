# The check_workflow_files_test filter's gate: outside-system and credential/private-name boundaries.
GATE = harness("check_workflow_files_test", "Test GitHub workflow and credential/private-name boundaries",
        f"{SCRIPTS}/check-workflow-files.test.sh", [
    (f"{SCRIPTS}/check-workflow-files.sh", "the real checker symlinked into every fixture"),
    (f"{SCRIPTS}/workflow_paths.py", "the checker imports its YAML key marks, repeated-key and node readers, "
                                     "events and required-check names from beside its own file"),
    (f"{SCRIPTS}/postgres_service_steps.py", "the checker imports rule 7 before reading the fixtures"),
    (f"{SCRIPTS}/bun_test_steps.py", "the checker imports rule 10 before reading the fixtures"),
    (f"{SCRIPTS}/bun_test_record.py", "bun_test_steps.py imports the report names from it"),
    (f"{SCRIPTS}/postgres-service-settings.sh", "rule 7 reads its --command from beside the checker before any rule"),
])
