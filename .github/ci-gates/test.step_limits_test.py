# The step_limits_test filter's gate: what job test reads.
GATE = harness("step_limits_test", "Test the step limits inventory and reading", f"{SCRIPTS}/step-limits.test.sh", [
    (f"{SCRIPTS}/step-limits.py", "the script under test"),
    (f"{SCRIPTS}/workflow_paths.py", "step-limits.py imports the shared script-reach rule and YAML helpers from it"),
    (f"{SCRIPTS}/testdata/step-limits/**", "the harness's fixtures: the c49a397a copies and the reading's captured runs"),
])
