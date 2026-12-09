# A CI job that failed with no log at all

When a check run carries the lost-runner annotation below, GitHub reports that it lost communication with the runner.
A missing log alone does not establish that cause or rule out a hang.

GitHub stores a job's log when the runner finalises it.
A runner the service stops hearing from may leave no finalised log, and the logs endpoint can answer `HTTP 404` with `<Code>BlobNotFound</Code>`.
The check run's annotation is written by the service and not by the runner, so it can outlive the missing log:

```sh
gh api "repos/<owner>/<repo>/check-runs/<job id>/annotations"
```

When GitHub reports a lost runner, the response includes this annotation at `annotation_level: failure`:
"The hosted runner lost communication with the server.
Anything in your workflow that terminates the runner process, starves it for CPU/Memory, or blocks its network access can cause this error."

Read the job record beside it (`gh api repos/<owner>/<repo>/actions/jobs/<job id>`).
A lost runner can leave one step `in_progress` with a null conclusion and every step after it `pending`, so the last line of the step record is the last second anything was reported.
Compare `started_at` with `completed_at` and with the job's own `timeout-minutes`.
An earlier completion does not show why the job ended; the annotation identifies the reported loss of communication.

Those three causes are what GitHub can say, and none of them is a reading of your job.
A job that carries `.github/scripts/disk_watch.py` through its steps prints the free disk, the memory the kernel reports available and the one-minute load of every second it watched, which can show resource pressure on the next run that stores a log.
`tool-fallback` and `tool-fallback-arm` carried it from before their first faulted install to after their last, until their proofs became the targets `//.github/ci/jobs:tool_fallback_test` and `:tool_fallback_arm_test`, which carry no sampler, and `envoy-smoke` carries it around its live-tests step alone.
It says nothing about the run that was lost: the series goes to the log, and that run has none (dispatch://INFRA-2605).
