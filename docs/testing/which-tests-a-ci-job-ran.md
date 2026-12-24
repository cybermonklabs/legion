# Which tests a CI job ran

On a GitHub pull request, `ci` builds affected targets and runs affected small tests.
The `bazel-bep` artifact contains `bep.json`, Bazel's Build Event Protocol (BEP) records.
Each `testSummary` event names the target and its overall status.
Each `testResult` event names the target, run, shard and attempt.
`cachedLocally` and `executionInfo.cachedRemotely` distinguish cached results from tests that executed.
Cached reports describe the earlier execution, not a test run on this pull request.

The artifact puts `test.log` and `test.xml` for failed attempts under `failed-tests/` and available XML reports for passing attempts under `test-reports/`.
For a local run, Bazel writes these files under the directory reported by `bazel info bazel-testlogs`.
For a benchmark part such as `pmdoc_bench_test`, `test.xml` can list benchmarks as errors with `failures="0"`; use Bazel's target status instead.

Declared test data affect Bazel's cache key.
For affected-target selection, changes to `.github/ci-tools.yaml` follow the declared dependencies in the Bazel graph.
When a test needs only a few rows of `.github/ci-tools.yaml`, it can declare a `ci_tools_excerpt` (`bazel/ci_tools_excerpt.bzl`) instead of the whole file.
Changing an unrelated row can still make bazel-diff select the test, but Bazel can reuse its result if the excerpt and other inputs are unchanged.
The fixed system path and `LEGION_PLATFORM` identify permitted host programs for cacheable host tests.
Declared tools enter the key through their runfiles.

To rerun particular targets from the checked-out commit without using cached test results:

```sh
events=$(mktemp)
bazel test --config=ci --nocache_test_results \
  --build_event_json_file="$events" \
  //bazel/go:go_name_lists_test //tools/tagged-tests:tagged-tests_test
```

Build inputs can still come from Bazel's cache.
The event file has the same records as `bep.json` in the pull-request artifact.
Separately, the merge bot runs `bazel test //...` and publishes `legion/full-suite` for the exact tree it tested.
