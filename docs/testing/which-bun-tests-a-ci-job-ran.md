# Which Bun tests a CI job ran

Find the Bazel suite's label, such as `//packages/pi-shared:bun_test`, in the run's `bazel-bep` artifact.
Each `testResult` event identifies the target, shard and attempt.
It says whether that attempt passed or failed, and whether the result came from the cache.

The Bun runner writes its JUnit report to Bazel's `XML_OUTPUT_FILE`.
For failed attempts, read `test.xml` beside `test.log` under `failed-tests/` in the artifact.
For cached attempts, the Build Event Protocol records identify the stored outputs by digest.
If you need the individual names from a passing attempt, run the target locally and read its `test.xml`.

A result without a test entry is not evidence that the test ran.
A test can fail to load before Bun writes any individual verdict.
Read `test.log` when the target failed but no failing entry is in the XML.

See [Which tests a CI job ran](which-tests-a-ci-job-ran.md) for the artifact and local log paths.
