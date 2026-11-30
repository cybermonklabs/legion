GATE = harness("shellcheck_changed_test", "Test the ShellCheck error gate (a stand-in docker)", f"{SCRIPTS}/shellcheck-changed.test.sh", [
    (f"{SCRIPTS}/shellcheck-changed.sh", "the script under test"),
])
