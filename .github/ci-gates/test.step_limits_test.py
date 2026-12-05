# The step_limits_test filter's gate: what job test reads.
GATE = harness("step_limits_test", "Test the step limits inventory and reading", f"{SCRIPTS}/step-limits.test.sh", [
    (f"{SCRIPTS}/step-limits.py", "the script under test"),
    (f"{SCRIPTS}/workflow_paths.py", "step-limits.py imports the shared script-reach rule and YAML helpers from it"),
    (f"{SCRIPTS}/testdata/step-limits/**", "the harness's fixtures: the c49a397a copies and the reading's captured runs"),
    (".github/workflows/ci-job-dispatch-two-builds.yaml", "the pairs cases read its two checkouts, their guards and their second checkouts at the head"),
    (".github/workflows/dispatch-browser.yaml", "the pairs cases read its seven first reads, their guards and their second reads at the head, and change copies of it"),
    (".github/workflows/ci-job-tool-fallback.yaml", "the pairs cases list each of its installs with what reads its outcome"),
    (".github/workflows/ci-job-tool-fallback-arm.yaml", "the pairs cases list each of its installs with what reads its outcome"),
])
