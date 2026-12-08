# The gazelle_changed_packages_test filter's gate: what job test reads.
GATE = harness("gazelle_changed_packages_test", "Test the Gazelle check of a pull request's changed Go packages (fixture git remotes; a stand-in bazel)",
        f"{SCRIPTS}/gazelle-changed-packages.test.sh", [
    (f"{SCRIPTS}/gazelle-changed-packages.sh", "the script under test"),
])
