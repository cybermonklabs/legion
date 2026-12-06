# The ci_probe_end_runner_test filter's gate: what job test reads.
GATE = harness("ci_probe_end_runner_test", "Test the probe that ends its runner (fixture git repositories)",
        f"{SCRIPTS}/ci-probe-end-runner.test.sh", [
    (f"{SCRIPTS}/ci-probe-end-runner.sh", "the script under test"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh",
     "the script fetches the base through it so a whole clone stays whole"),
])
