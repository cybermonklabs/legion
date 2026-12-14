# Notes for the claude-envoy workflow's steps

Derivations for `.github/workflows/ci-job-claude-envoy.yaml`.
Each `# why:` line in that workflow, and in `.github/workflows/ci.yaml`, names the section below that its job rests on.

## capture-coverage

The Claude Code bridge replays a hand-over after a crash only into a Claude Code release whose every model call its capture is known to see.
Those releases are listed, each with its count of direct client-factory calls, in `packages/daemon/internal/claudebridge/coverage-versions.json`.
The bridge's `coverage.go` embeds that list.
A release joins the list only once the coverage test has passed against it.
That test is `TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed` in `packages/daemon/internal/claudebridge/capture_coverage_test.go`.
It checks the binary's count of direct client-factory calls against the list.
It then drives each known model caller through the bridge's capture, with real Claude Code and a stand-in provider.
Its cases are listed in `packages/daemon/internal/claudebridge/testdata/README.md`, under "The coverage test".

ci.yaml's `capture-coverage` job runs that test in CI.
It calls this workflow with `job: capture-coverage`, and so runs on this workflow's runner setup rather than taking one more of the reusable workflows ci.yaml may call: `check-workflow-files.sh` allows 46, and ci.yaml already calls 45.
`.github/ci/configurations.json` selects it through the `capture-coverage` population.
That population's test target is `//.github/scripts:capture_coverage_run_test`, which reads `coverage-versions.json`.
So bazel-diff reaches the job when the list or the job's run changes.
The planner also requests the whole population when ci.yaml, this workflow or the job's step files change.
Its output, `capture_coverage`, is the `if:` of the job.
So ci-ok classes the job as selected by that output (`ci-ok-classes.sh`).
When the job is selected and fails, ci-ok fails, as it does for every selected job that does not succeed (`ci-ok.sh`).
The job's last step is the ci-ok report.

The job's run is `.github/scripts/capture-coverage-run.sh`.
It reads the list at the head and at the merge base (`changes.outputs.base`, fetched first).
For each release on the head's list and not on the base's, it installs `@anthropic-ai/claude-code` at that release with bun.
It then runs the test against the platform package's own `claude`, the binary a pod runs.
A release passes only on the test's own `pass` event.
A skip, which is what the test does without a binary, fails the job like a failure.
A change that adds no release, such as an edit of this workflow, runs nothing and passes.
`.github/scripts/capture-coverage-run.test.sh` holds the controls: the job fails when an added release's test fails, when it is skipped, and when `go test` fails after a pass.

The job runs on `ubuntu-24.04`, linux-x64, the platform the worker image installs.
The scan does not depend on the platform: the linux-arm64 binaries of 2.1.310 and 2.1.311 have one factory each and 11 direct calls, as the linux-x64 ones do.
The job's 60-minute limit is an estimate, not yet a measurement.
Per added release it allows about 1 minute of install, 3 of build and 9 of run, the 300-second non-streaming fallback case among them, twice that for two releases, plus setup.

`.github/scripts/check-claude-code-pin.sh`, in the lint job, refuses a change to `.claude-code-pin` or to the worker image's `packages/daemon/docker/claude-code/package-lock.json` that pins a release the list lacks.
So a pin moves only in a change that adds its release to the list, and that change runs this job.
