# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## Which steps run in the pool, and in what order

The job's tests, its service and helper builds and its darwin vet are the targets of its three Bazel units (`envoy-go-build`, `services` and `vet-darwin`), and each Bazel step runs its unit's reached targets beside each other.
Three commands are no Bazel target, and the job queues them through the harness pool, so that they run beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check and the pmdoc differential.
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command (.github/ci-notes/ci.md#the-harness-pool says why).
The pack and the format check are queued right after the go-envoy and go-envoy-darwin-vet cache restores, longest first: the pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry, and no pooled command may write a path a restore extracts into.
The pmdoc differential (`--minutes 3`) is queued right after the plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
Every step that runs bazel stays a plain step, the OpenAPI check, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
The wait comes before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.

## The landed-migration check

The step builds and runs the edited-migrations command with Bazel, then compares the real checkout with the base that `.github/scripts/edited-migrations-base.sh` fetched.
Dispatch uses the statement rule: a landed statement's tokens and its `-- pgmigrate:` directive lines cannot change, even with a `-- replaces:` line.
The broker keeps the replaces rule.
The job's existing step-input target declares the command's Go sources, both stores' migrations and the root Go workspace, so Bazel reaches this step when any of those inputs changes.
