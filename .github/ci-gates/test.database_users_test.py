# The database_users_test filter's gate: what job test reads. The harness runs the real go list
# over small fixture modules of its own that require nothing outside their tree, under
# GOPROXY=off, and in U7 over this repository's four modules, against the inventory of 6fe28d84.
# U7's go list reads each module's Go files, test files among them, its go.mod and go.sum, and the
# go.work that go finds from the module's directory with its go.work.sum, so a change to any of
# them can change the list U7 holds to the inventory.
GATE = harness("database_users_test", "Test the database user list", f"{SCRIPTS}/database-users.test.sh", [
    (f"{SCRIPTS}/database-users.sh", "the script under test, which the harness links into each fixture tree and runs over this repository in U7"),
    (f"{SCRIPTS}/testdata/database-users/**", "the inventory of 6fe28d84 that U7 holds the script's output on this repository to"),
    (f"{DAEMON}/go.mod", "the test job's setup-go installs its Go from it, and the harness runs that go's go list in every case; U7's go list reads it as the daemon module's requirements"),
    (f"{DAEMON}/go.sum", "U7's go list checks the daemon module's requirements against it"),
    (f"{DAEMON}/**/*.go", "U7's go list reads each Go file of the daemon module: its imports and build constraints give each test binary's dependencies (the deps rule), and its test files' text gives the name rule"),
    ("go.work", "the workspace go finds from packages/daemon, whose use list U7's go list resolves the daemon module's imports through"),
    ("go.work.sum", "that workspace's hashes, which U7's go list checks the workspace's requirements against"),
    (f"{ENVOY}/go.mod", "U7's go list reads it as the envoy module's requirements"),
    (f"{ENVOY}/go.sum", "U7's go list checks the envoy module's requirements against it"),
    (f"{ENVOY}/**/*.go", "U7's go list reads each Go file of the envoy module and of packages/envoy/infra, the module under it, for both rules"),
    (f"{ENVOY}/go.work", "the envoy module's own workspace, which go finds from packages/envoy"),
    (f"{ENVOY}/go.work.sum", "that workspace's hashes"),
    (f"{INFRA}/go.mod", "U7's go list reads it as the infra module's requirements"),
    (f"{INFRA}/go.sum", "U7's go list checks the infra module's requirements against it"),
    (f"{INFRA}/go.work", "the infra module's own workspace, which go finds from packages/envoy/infra and whose use list binds packages/envoy beside it"),
    (f"{INFRA}/go.work.sum", "that workspace's hashes"),
    ("tools/go.mod", "U7's go list reads it as the tools module's requirements"),
    ("tools/go.sum", "U7's go list checks the tools module's requirements against it"),
    ("tools/**/*.go", "U7's go list reads each Go file of the tools module, for both rules"),
    ("tools/go.work", "the tools module's own workspace, which go finds from tools"),
])
