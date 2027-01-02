# A Go test that reads a file only Bazel builds

A Go test can read a file that only Bazel builds, such as a bun bundle that the test's target names in `env` as `$(rlocationpath <label>)`.
Resolve it with `testcheckout.BazelBuilt(t, name, rel)` (`//packages/envoy/testcheckout`), where `name` is the variable and `rel` is the file inside the runfiles entry that the variable names, or empty when the variable names the file itself.
Call it first in the test or subtest that reads the file, before it starts a server or waits for one.
Where only some subtests read the file, call it in those subtests, so that the others still run outside Bazel.

Outside Bazel, where `TEST_SRCDIR` is unset, the test skips.
The reason names the variable and says to run the target with `--bazel`: `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>`.
A test may instead take an absolute path that the variable names outside Bazel, as the listener's client transport and the PostgreSQL path readers do.

Under Bazel the test fails at once when the variable is unset, when its value is not a path inside `TEST_SRCDIR`, when `rel` is not a path inside that entry, or when the path is not a regular file.
A test that reaches the file only after its setup can instead wait for a program that never starts, until the test binary's deadline.
