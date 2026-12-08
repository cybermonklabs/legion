# The census_input_test filter's gate: what job test reads.
GATE = harness("census_input_test", "Test the census input collector",
        f"{SCRIPTS}/census-input.test.sh", [
    (f"{SCRIPTS}/census-input.sh", "the script under test"),
])
