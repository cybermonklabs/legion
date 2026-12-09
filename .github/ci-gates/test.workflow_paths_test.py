# The workflow_paths_test filter's gate: YAML uniqueness, not the CI path model.
GATE = harness("workflow_paths_test", "Test YAML key uniqueness and valid aliases",
        f"{SCRIPTS}/workflow_paths.test.sh", [
    (f"{SCRIPTS}/workflow_paths.py", "the real YAML loader symlinked into the harness's work directory"),
])
