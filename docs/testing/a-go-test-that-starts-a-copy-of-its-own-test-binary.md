# A Go test that starts a copy of its own test binary

A copy of a Go test binary that a test starts with a marker, an environment variable or a first argument, gets its role from the package's `TestMain`, which runs that role and no test.
In a build of the tests without that `TestMain` (a build constraint that keeps its file out of one build, a split of the test files) the copy runs every test, and each test that starts a copy starts more:
on 2026-11-25 a copy of `packages/envoy/clitest`'s tests, split so that its `TestMain` was in an `integration` build alone, grew to 21,523 live copies and 505,340 threads, and stopped a 288-CPU host for 3.5 hours.

So before every start of such a copy, a test asks one function of its package that returns an error in a process that carries a copy's marker itself (`fakeCopyRefusal` in `packages/envoy/clitest`, `legionCopyRefusal` in the daemon's `cmd/legion`, `helperCopyRefusal` in its `internal/launcher`), and refuses to start the copy on that error.
A test that must set a copy's marker in its own process, because a copy started by code under test inherits it from there, starts every copy of its own before it sets it.

A copy started with `-test.run=^Name$`, whose named test reads its marker, is not of this kind: without `TestMain` it still runs that one test.

Under Bazel, rules_go's test main makes a process that has `TEST_TIMEOUT` ignore SIGTERM: before `TestMain` it sets `-test.timeout` from the variable and registers SIGTERM on a channel that nothing reads.
A copy that inherits the variable acts on a SIGTERM only once it takes the signal itself (`signal.Notify` or `signal.Reset`), and a SIGTERM that comes before then is lost: the copy runs on until something kills it.
So a copy that a test, or the code under test, stops with SIGTERM starts without `TEST_TIMEOUT` (`unset TEST_TIMEOUT` in the script that execs it, or `TEST_TIMEOUT=` in its environment) and with a `-test.timeout` of its own, unless it takes SIGTERM itself before anything in its test can stop it.
