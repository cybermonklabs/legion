# The private_names_sweep_test filter's gate: what job test reads.
GATE = harness("private_names_sweep_test", "Test the private-names sweep", f"{SCRIPTS}/private-names-sweep.test.sh", [
    (f"{SCRIPTS}/private-names-sweep.sh", "the script under test"),
])
