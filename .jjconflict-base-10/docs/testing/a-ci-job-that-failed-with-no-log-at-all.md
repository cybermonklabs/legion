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

The annotation does not identify a cause.
If another run records the available disk and memory, compare those readings with that run's workload.
They cannot establish what happened on the lost runner.
