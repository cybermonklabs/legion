# Notes for the text-checks job's steps

Derivations of `.github/workflows/ci-job-text-checks.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is `.github/ci-notes/ci.md#the-harness-pool`.

## Which steps run in the pool, and which stay plain steps

text-checks queues `ci:text-checks` as one mise group and the tools module's tests as a separate gotestsum call.
The Go setup, module downloads and mise install finish before the group is queued.
The tools tests are queued after the jj install, Bun's setup and the step that points origin/main at the commit TestRegistryMoves reads.
legion-carry's tests run jj checkouts, and its specifier pass runs TypeScript's parser in Bun (tools/moves/internal/tsbridge), so on GitHub Actions those tests fail rather than skip without either.
Those preparation steps stay plain steps: a pooled call takes their PATH, and the origin/main step is the job's one fetch with a depth.
The wait judges both entries before uploads.
The `mise-report-text-checks` artifact holds the moved checks' task verdicts, `ci-text-checks.commit` and the empty `ci-text-checks.base`.
It replaces `text-envoy.jsonl`, `text-infra.jsonl`, `text-daemon.jsonl`, `dispatch-api-source-guards.jsonl` and `supervise-table.jsonl`.
The tools tests keep `tools.jsonl` and the go-test-events upload.

## Why the moved checks are this job's group

The Dispatch API's source guards and the supervise table's two pure pins open no database and start no process.
So they run here rather than in the jobs that carry Postgres for their packages, envoy-go and daemon-go.
The five tasks are independent: each compiles its own test binary and reads its own files, and none writes what another reads.
So the group can run them beside each other.
