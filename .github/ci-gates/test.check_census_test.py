# The check_census_test filter's gate: what job test reads.
GATE = harness("check_census_test", "Test the census of file classes",
        f"{SCRIPTS}/check-census.test.sh", [
    (f"{SCRIPTS}/check-census.sh", "the script under test"),
])
