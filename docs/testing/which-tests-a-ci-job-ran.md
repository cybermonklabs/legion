# Which tests a CI job ran

The `ci` job uploads a `bazel-bep` artifact with Bazel's Build Event Protocol records.
Each `testSummary` event names the target, its status and the number of cached attempts.
Each `testResult` event names the target, run, shard and attempt; `cachedLocally` and `executionInfo.cachedRemotely` distinguish cached results from tests that executed.
For a benchmark part such as `pmdoc_bench_test`, `test.xml` lists each benchmark and sub-benchmark as an error with `failures="0"`.
Use Bazel's `PASSED` status for the part, not those counts.

The job log prints output for failed tests.
For a local run, Bazel's `test.log` and `test.xml` are under the target's testlogs directory reported by `bazel info bazel-testlogs`.

Declared test data affect Bazel's cache key.
When a test needs only a few rows of `.github/ci-tools.yaml`, it can declare a `ci_tools_excerpt` (`bazel/ci_tools_excerpt.bzl`) instead of the whole file.
Changing an unrelated row can still make bazel-diff select the test, but Bazel can reuse its result if the excerpt and other inputs are unchanged.

To rerun particular tests on a GitHub runner, dispatch the workflow with space-separated Bazel labels:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <ref> \
  -f 'labels=//bazel:change_base_test //tools/tagged-tests:tagged-tests_test'
```

The job runs those tests at the specified ref without reusing test results.
Build inputs can still come from Bazel's cache.
Read this run's results from the same `bazel-bep` artifact.
