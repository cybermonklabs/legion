# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Which steps run in the pool, and in what order

envoy-go-build queues its check tasks as one mise group, after the Go and Bun setup, frozen Bun install, cache restores, module download and migration-base preparation.
The group reads the migration-base step's output as `MISE_AFFECTED_BASE`.
The architecture-note and spec-file tasks run their Go commands directly, in place of this job's composite-action calls and count-output steps.
The actions remain available to other callers.
The builds and remaining tests keep their separate pool entries.
The services build is queued right before the listenerwire tests, whose clients test reads its export data from the shared Go build cache.
The setup, cache-restore and base steps stay plain steps: each pooled command takes their PATH and caches, and the base step is the job's one fetch with a depth and writes `GITHUB_OUTPUT`.
The pmdoc differential keeps its three-minute pool bound and reads the same base output.
The wait judges every entry before the binaries and report uploads.
The `mise-report-envoy-go-build` artifact holds the task report, `ci-envoy-go-build.commit` and `ci-envoy-go-build.base`.
It replaces `web-display-fixture.jsonl`; the remaining gotestsum calls keep their event files and upload.
