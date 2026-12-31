# A test that skips for what the machine lacks says so first

A test that cannot run because the machine lacks a program, an account or a right skips with a reason that starts with `the machine lacks <what>: `.
`<what>` names what is missing, such as `root`, `buildozer and buildifier` or `a second Unix account with the operator's sudo rule`, and holds no colon.
The words after the colon say what the test needs it for.
The weekly run of every test on `main` reads that start and counts such a skip as a gap of the run, not as a case with nothing to run.

In Go, `testmachine.Skip(t, what, why)` from `github.com/sjawhar/envoy/testmachine` words the reason, and a reason built by hand starts with `testmachine.Lacks`.
In `test.xml` Go puts the file and line before the reason (`gitcache_test.go:97: the machine lacks a lattice clone: ...`), so a reader looks for the words after that prefix.
In TypeScript and shell the same words start the reason wherever the runner keeps one, such as the second argument of Playwright's `test.skip`.
Bun's JUnit report keeps no reason for a skip.

A skip for anything else, such as a variable that only a run by hand sets or a case that another target runs, does not use these words.
A program that the repository builds or pins is a tool of the test's target (`TOOLS` in `bazel/tools/defs.bzl`), not a reason to skip.
