# A copy of a Go test binary that a test stops with SIGTERM

A rules_go test binary that starts with a non-empty `TEST_TIMEOUT` ignores SIGTERM from before its `TestMain` runs; [What a test's deadline does when it passes](bazel-test-deadlines.md#what-a-tests-deadline-does-when-it-passes) describes that deadline handler.
A copy that inherits the variable acts on a SIGTERM only once it takes the signal itself (`signal.Notify` or `signal.Reset`).
Before then it runs on as if no SIGTERM came.
Where a test's result depends on stopping such a copy with SIGTERM, and the copy does not take the signal before anything can stop it, the copy starts without the variable: `unset TEST_TIMEOUT` in the script that execs it, or `TEST_TIMEOUT=` in its environment.
The copy gets a `-test.timeout` of its own when it starts: the whole seconds left until the end its test sets, at least 1 s.
Where the test has no deadline, the copy gets testwait's default span and margin, the finite bound the launcher's `reentry` gives its helpers.
