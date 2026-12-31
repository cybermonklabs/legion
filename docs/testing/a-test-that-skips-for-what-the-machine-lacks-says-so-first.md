# A test that skips for what the machine lacks says so first

When you add or change a skip because the machine lacks a program or a right, start its reason with `the machine lacks <what>: `.
`<what>` names what is missing, such as `root` or `curl`, and holds no colon.
The words after the colon say what the test needs it for.
The weekly run on `main` records the reason of each case that no target ran, so a reader can find these skips by their first words.

In `test.xml` Go puts the file and line before the reason (`gh_relay_cache_test.go:397: the machine lacks root: ...`), so look for the words after that prefix.
In TypeScript and shell the same words start the reason wherever the runner keeps one, such as the second argument of Playwright's `test.skip`.
Bun's JUnit report keeps no reason for a skip.

A skip for anything else, such as a variable that only a run by hand sets or a case that another target runs, does not use these words.
A program that the repository builds or pins is a tool of the test's target (`TOOLS` in `bazel/tools/defs.bzl`), not a reason to skip.
