# The postgres_scram_one_iteration_test filter's gate: what job test reads.
GATE = harness("postgres_scram_one_iteration_test", "Test the one-iteration SCRAM password script",
               f"{SCRIPTS}/postgres-scram-one-iteration.test.sh", [
    (f"{SCRIPTS}/postgres-scram-one-iteration.sh", "the script under test"),
])
