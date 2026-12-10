# When each shell harness ran its cases

Each shell harness a CI job runs is a Bazel test target of a configuration of `.github/ci/configurations.json`, and a shard, browser or lint job of `ci.yaml` runs it through `bazel-shards run`.
No job runs a harness pool any more: the lint and envoy-go-build jobs that stamped each line of their pooled harnesses, and kept that record as the `harness-times-<job id>` artifact, are gone with the pool.

Bazel records each target's time in the build events.
Each `TestResult` event of an invocation's `bep.json` is one run, shard and attempt of a target, and holds that attempt's start (`testAttemptStart`) and duration (`testAttemptDuration`), which `tools/bazelci/bep/bep.go` reads into `TestResult.Start` and `TestResult.Duration`.
The job keeps `bep.json`, with each target's `test.log`, in its artifact `bazel-results-<job>-<attempt>` for 90 days, and [which tests a CI job ran](which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran) says how to download it and find each target's log.

A harness's `test.log` holds its lines as it wrote them, with no time on each line.
So the log says which cases a harness ran, in what order and with what result, and its attempt's start and duration say when the harness ran; no record gives the time of one case.
A result the remote cache served is no run of this job: its `test.log` is the log of the run that wrote the cache entry, and `bazel-cache ran` names each such target `served`.
