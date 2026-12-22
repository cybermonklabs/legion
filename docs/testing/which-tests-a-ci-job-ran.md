# Which tests a CI job ran

The `ci` job uploads a `bazel-bep` artifact with Bazel's Build Event Protocol records.
Each `testSummary` event names the target, its status and the number of cached attempts.
Each `testResult` event names the target, run, shard and attempt; `cachedLocally` and `executionInfo.cachedRemotely` distinguish cached results from tests that executed.

The job log prints output for failed tests.
For a local run, Bazel's `test.log` and `test.xml` are under the target's testlogs directory reported by `bazel info bazel-testlogs`.

To rerun particular tests on a GitHub runner, dispatch the workflow with space-separated Bazel labels:

```sh
gh workflow run ci.yaml --repo cybermonklabs/legion --ref <ref> \
  -f 'labels=//bazel:change_base_test //tools/tagged-tests:tagged-tests_test'
```

The job runs those tests at the specified ref without reusing test results.
Build inputs can still come from Bazel's cache.
Read this run's results from the same `bazel-bep` artifact.
