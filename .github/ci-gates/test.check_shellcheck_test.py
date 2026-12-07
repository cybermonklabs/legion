# The check_shellcheck_test filter's gate: what job test reads.
GATE = harness("check_shellcheck_test", "Test the ShellCheck runner",
        f"{SCRIPTS}/check-shellcheck.test.sh", [
    (f"{SCRIPTS}/check-shellcheck.sh", "the script under test"),
])
