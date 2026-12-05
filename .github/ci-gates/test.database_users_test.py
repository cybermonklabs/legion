# The database_users_test filter's gate: what job test reads. The harness runs the real go list
# over small fixture modules of its own that require nothing outside their tree, under
# GOPROXY=off, and in U7 over this repository's four modules, against the inventory of 6fe28d84.
GATE = harness("database_users_test", "Test the database user list", f"{SCRIPTS}/database-users.test.sh", [
    (f"{SCRIPTS}/database-users.sh", "the script under test, which the harness links into each fixture tree and runs over this repository in U7"),
    (f"{SCRIPTS}/testdata/database-users/**", "the inventory of 6fe28d84 that U7 holds the script's output on this repository to"),
    (f"{DAEMON}/go.mod", "the test job's setup-go installs its Go from it, and the harness runs that go's go list in every case"),
])
