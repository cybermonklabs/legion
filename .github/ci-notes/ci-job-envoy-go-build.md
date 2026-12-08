# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## Which steps run in the pool, and in what order

The job's tests, its service and helper builds and its vets are targets of four Bazel units (`envoy-go-build`, `services`, `vet-darwin` and `production-vet`), and each Bazel step runs its unit's reached targets beside each other.
Three commands are no Bazel target, and the job queues them through the harness pool, so that they run beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check and the pmdoc differential.
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command (.github/ci-notes/ci.md#the-harness-pool says why).
The pack and the format check are queued right after the go-envoy and go-envoy-darwin-vet cache restores, longest first: the pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry, and no pooled command may write a path a restore extracts into.
The pmdoc differential (`--minutes 3`) is queued right after the plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
Every step that runs bazel stays a plain step, the two OpenAPI checks, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
The wait comes before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.

## Which builds the checks compile

The test unit and `vet-darwin` select `--config=testhooks`.
The Darwin target still vets every tag set `go_build_tags.py` generates, including sets without `testhooks` that compile the `!testhooks` twins.
Its generated host-Go flags are the existing exception to the base-tag rule.
`services` builds the production commands untagged, and `production-vet` runs the untagged Linux vet of the module and its tests.
The first `openapi --check` builds `//packages/envoy/cmd/dispatch:dispatch` untagged and checks the two public documents.
The second builds that same target with `--config=testhooks` and checks those documents and `dispatch-openapi-test-hooks.json`.
The graph's workflow inventory in `.github/scripts/ci-bazel-jobs.test.sh` names the production units and the first OpenAPI step, and refuses a stale exemption or one selecting `testhooks`.
