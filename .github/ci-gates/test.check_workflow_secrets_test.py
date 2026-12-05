# The check_workflow_secrets_test filter's gate: what job test reads.
GATE = harness("check_workflow_secrets_test", "Test the workflow secret check", f"{SCRIPTS}/check-workflow-secrets.test.sh", [
    (f"{SCRIPTS}/check-workflow-secrets.py", "the script under test"),
    (f"{SCRIPTS}/workflow_paths.py", "check-workflow-secrets.py imports its events reader from beside its own file"),
    (".github/workflows/**", "`.github/scripts/check-workflow-secrets.test.sh#trusted_file` starts the trusted scanner's cases from "
                             "private-names.yaml, `.github/scripts/check-workflow-secrets.test.sh#handler_file` the completion "
                             "handler's from pr-title-repair.yaml, and the last case runs the check over every workflow of the "
                             "repository"),
])
