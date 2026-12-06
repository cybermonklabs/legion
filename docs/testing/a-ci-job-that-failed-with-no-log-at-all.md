# A CI job that failed with no log at all

A missing log alone does not establish runner loss.
Read the job record and the service's annotations before you infer the cause.

A runner can lose communication before GitHub receives its log.
The log endpoint can then answer `HTTP 404` with `<Code>BlobNotFound</Code>`.
The service's annotations can remain available without the log:

```sh
gh api repos/<owner>/<repo>/check-runs/<job id>/annotations
```

The lost-runner case has exactly one annotation at `annotation_level: failure`, in these words:
"The hosted runner lost communication with the server.
Anything in your workflow that terminates the runner process, starves it for CPU/Memory, or blocks its network access can cause this error."

Read the job record beside it (`gh api repos/<owner>/<repo>/actions/jobs/<job id>`).
A lost runner can leave one step `in_progress` with a null conclusion and every step after it `pending`, so the last line of the step record is the last second anything was reported.
The record can also list no steps at all, as job 140956701409 did when read on 2026-12-05.
Compare `created_at` with `completed_at` and with the job's own `timeout-minutes`:
a job its ceiling ended stops at the ceiling, and one that stopped before it was ended by something else.

The merge-group verdict reads this as lost-runner form 3: a job that concluded `failure`, no listed step that concluded `failure`, and the one failure annotation quoted above.
That form reads no log, so its 404 does not prevent the merge group from replacing the lost job.
Outside a merge group, no replacement is started: `ci-ok` fails a selected job that did not succeed, reads its runner loss as cancelled, and tells the author to re-run the job.

Those three causes are what GitHub can say, and none of them is a reading of your job.
A job that carries `.github/scripts/disk_watch.py` through its steps prints the free disk, the memory the kernel reports available and the one-minute load of every second it watched, which is what tells the second cause from the other two on the next run that does store a log.
`tool-fallback` and `tool-fallback-arm` carry it from before their first faulted install to after their last, and `envoy-smoke` carries it around its live-tests step alone.
It says nothing about the run that was lost: the series goes to the log, and that run has none (dispatch://INFRA-2605).
