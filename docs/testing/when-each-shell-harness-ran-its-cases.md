# Which shell harness cases ran

The `ci` job runs shell harnesses as Bazel test targets.
Find a label such as `//bazel/go:go_name_lists_names_test` in the run's `bazel-bep` artifact.
A `test_suite`, such as `//bazel/go:go_name_lists_test`, has no result there: each test it names has its own.
Its test results give each attempt's start and duration, one result per shard.

A harness prints `PASS:` and `FAIL:` for its cases.
Those lines give case verdicts, not case durations.
A missing result is not evidence that a case ran or passed.

See [Which tests a CI job ran](which-tests-a-ci-job-ran.md) for the artifact and local logs.
Run the label locally if you need the complete log of a passing harness.
