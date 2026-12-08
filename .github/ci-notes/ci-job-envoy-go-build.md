# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## Which job runs which unit, and why the two run beside each other

`.github/workflows/ci.yaml#envoy-go-build` calls the file, and the file's two jobs run beside each other, each on an `ubuntu-24.04` runner and a Bazel server of its own.
The job envoy-go-build runs every step but two, with the units `envoy-go-build`, `services` and `vet-darwin`.
The job envoy-go-build-production-vet runs the other two: "Vet the production build untagged" (unit `production-vet`, `//packages/envoy:go_vet_production`) and "Check dispatchd-test's OpenAPI documents are generated from the route table" (`bazel build --config=ci --config=testhooks //packages/envoy/cmd/dispatch:dispatch`, then that binary's `openapi --check`).
One Bazel server runs one command at a time, so each step of a job that runs bazel waits for the one before it.
With all four units in envoy-go-build, that job took 1,448 s in run 47984429760 and 1,503 s in run 48001661794, every step passing, under a 25-minute bound that the build graph's 15 minutes replaces.
In the second (job 147264908552) the darwin vet took 671 s, and the untagged vet (262 s) and the OpenAPI check (75 s) ran after it.
In a job of their own those two run in their own Bazel server, beside the darwin vet: that run's steps less their 337 s come to about 1,166 s, and with the darwin vet held to each later set's packages (below) to about 733 s, within envoy-go-build's 15 minutes.
envoy-go-build-production-vet sets up what its two steps read and nothing else: setup-go and the go-envoy restore for the host `go vet ./...` the vet's target runs, and setup-bazel with envoy-go-build's disk cache, kept per ci.yaml job and runner, and with the host go's GOCACHE, GOMODCACHE and GOROOT exported for the vet.
Its 15 minutes is the two steps' 5.6 minutes twice over and nearly 4 more for that setup and for the first Bazel command's start of the server, which no run of the job has measured yet, and no more than the 15 minutes of envoy-go-build, the job its work came from.
Each of the two jobs ends with its own ci-ok report for envoy-go-build (.github/actions/ci-ok-report): the report posts the failing ci-ok of a merge-group run only for its own job's failure or cancellation, so a failure of envoy-go-build-production-vet reaches the queue at once only through a report of its own.

## Which steps run in the pool, and in what order

envoy-go-build's tests, its service and helper builds and its darwin vet are targets of three Bazel units (`envoy-go-build`, `services` and `vet-darwin`), and each Bazel step runs its unit's reached targets beside each other.
Three commands are no Bazel target, and the job queues them through the harness pool, so that they run beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check and the pmdoc differential.
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command (.github/ci-notes/ci.md#the-harness-pool says why).
The pack and the format check are queued right after the go-envoy and go-envoy-darwin-vet cache restores, longest first: the pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry, and no pooled command may write a path a restore extracts into.
The pmdoc differential (`--minutes 3`) is queued right after the plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
Every step that runs bazel stays a plain step, the public OpenAPI check, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
The wait comes before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.

## Which builds the checks compile

The test unit and `vet-darwin` select `--config=testhooks`.
The Darwin target vets under every tag set `go_build_tags.py` generates, including sets without `testhooks` that compile the `!testhooks` twins.
Its generated host-Go flags are the existing exception to the base-tag rule.
Under the first set, every tag, it vets the whole module (`./...`); under each later set it vets only the package directories that hold the files that set is the first to compile, which the script prints after the set's flag, so each file is vetted under the first set that compiles it.
A later set is added for one file the sets before it leave out, so it newly compiles little: of packages/envoy's nine sets, the first compiles 6,797 files, the second (no `testhooks`) newly compiles 31 files in 9 packages, each of the six that turn one `cipher_no_*` tag off 1 file in `internal/cipher/identity/boot` or `internal/cipher/secretstore/backends`, and the last (no `gcplive`) 2 files in `internal/cipher/secretstore/gcp`.
A build Job timed the vet from a Go cache warmed with `main`'s sets, as the job restores it: 761 s with the whole module under each set (the first set 173 s, the second 129 s, each of the other seven 57 to 74 s), and 270 s with each later set held to its packages (159 s, 52 s, and 7.5 to 8.7 s each).
On a cache that a vet of the same tree warmed, the two took 61 s and 11 s.
`services` builds the production commands untagged, and `production-vet`, in envoy-go-build-production-vet, runs the untagged Linux vet of the module and its tests.
The first `openapi --check`, in envoy-go-build, builds `//packages/envoy/cmd/dispatch:dispatch` untagged and checks the two public documents.
The second, in envoy-go-build-production-vet, builds that same target with `--config=testhooks` and checks those documents and `dispatch-openapi-test-hooks.json`.
The graph's workflow inventory in `.github/scripts/ci-bazel-jobs.test.sh` names the production units and the first OpenAPI step, and refuses a stale exemption or one selecting `testhooks`.
`.github/scripts/ci-bazel-jobs.test.sh#OPENAPI_BAZEL_STEPS` holds each OpenAPI step to its workflow, its job, its name, its directory and its whole script.
