# Notes for the merge window and intake image jobs

The derivations of `.github/workflows/ci-job-merge-window-image.yaml`, which the `merge-window-image` and `intake-images` jobs of `.github/workflows/ci.yaml` call.
Each `# why:` line of that file names the section below that its step rests on.

## The intake receiver's image

The `intake_receiver_image` target builds `packages/envoy/docker/intake-receiver.Dockerfile`, the Dockerfile that `release-envoy-listener.yaml` publishes the receiver from, on a native runner of each architecture, so no build runs under emulation.
Its data declare each Dockerfile input and the command's non-test `go_srcs`, so a change to a test file of those packages reaches no image build.
It also builds `//packages/envoy/cmd/listener:listener` through Bazel's cache, for the control below; the listener is never executed.

After the normal image passes `check-intake-receiver-image.sh`, the target copies that listener executable into a disposable receiver container, commits it as a local image it never publishes, and requires the same checker to refuse it with exit 65.
That refusal is the image check's negative control: a checker that stopped reading the image's file list would pass both images.
A tool failure, a wrong entrypoint, a failed normal check or a refusal with another exit fails the target, and none counts as the control's refusal.
The target removes only its own containers, images and scratch directory, on success and on failure.

Each architecture is a unit of its own because bazel-test names one artifact per job, unit and leg, and two legs of one unit would upload under one name.
Each artifact (`bazel-bep-intake-images-amd64-1`, `bazel-bep-intake-images-arm64-1`) keeps the normal and control checkers' logs and exits, the control's file list, both image descriptions and the listener's target, path and SHA-256.

On a runner with Docker, `bazel test --config=ci --test_env=INTAKE_RECEIVER_IMAGE=legion-intake-receiver:local //packages/envoy:intake_receiver_image` runs it.
It needs Docker, so it does not run in an issue pod.

No p90 of the two jobs has been measured.
Each selected event starts two receiver runner jobs and two processor runner jobs; standard hosted runners on this public repository have a net GitHub bill of $0, which is not a gross resource cost of $0.

## The intake processor's image

The `intake-images` job also builds `packages/envoy/docker/intake-processor.Dockerfile` on native amd64 and arm64 standard runners.
Its `intake_processor_image` Bazel target declares each Dockerfile input and the command's transitive `go_srcs`.
It also builds `//packages/envoy/cmd/intake-receiver:intake-receiver` through Bazel's existing cache, for the control below; the receiver is never executed.
The router selects it through Bazel, with no second path selector.

The catalog `.github/ci/configurations.json` declares `intake-images/processor-amd64` and `intake-images/processor-arm64`, each with `//packages/envoy:intake_processor_image`, `//.github/ci/jobs:intake-images_steps` and `--test_env=INTAKE_PROCESSOR_IMAGE`.
Their executors are `intake-processor-amd64` on `ubuntu-24.04` and `intake-processor-arm64` on `ubuntu-24.04-arm`, each with a 20-minute deadline.
Each executor names its source in `CONFIGURED_GROUP` and passes `job: intake-images` with its own `unit: processor-amd64` or `unit: processor-arm64` to `bazel-test`.

The target's normal check exports and lists the normal image's files, requires `usr/local/bin/envoy-intake-processor` as its only Envoy binary and only file under `/usr/local/bin/`, checks its exact entrypoint, and verifies that `--help` prints `usage: envoy-intake-processor` without service configuration.
After the normal image passes, the target copies that actual receiver executable into `/usr/local/bin/envoy-intake-receiver` in a disposable processor container and commits it as a local image it never publishes.
It exports that image's real file list and compares its receiver bytes with the Bazel executable.
The same `check-intake-processor-image.sh IMAGE` command must refuse the changed image with exit 65 and its `processor-image-check: unexpected Envoy binaries` diagnostic.
A tool failure, a wrong entrypoint, a failed normal check or a refusal with another exit fails the target.
The target removes only its own containers, images and scratch directory, on success and on failure.

Each artifact (`bazel-bep-intake-images-processor-amd64-1`, `bazel-bep-intake-images-processor-arm64-1`) keeps separate `normal/checker.log` and `control/checker.log` files with their exact `checker.exit` values, `control/files.txt`, both image descriptions and the canonical receiver's target, path and SHA-256.

On a native runner with Docker, `bazel test --config=ci --test_env=INTAKE_PROCESSOR_IMAGE=legion-intake-processor:local //packages/envoy:intake_processor_image` runs it.
`INTAKE_PROCESSOR_IMAGE` supplies a tag prefix to the native test; the release workflow runs `check-intake-processor-image.sh IMAGE` directly on each native leg before exporting the OCI archive.
It needs Docker, so it does not run in an issue pod.
Its result is a dependency of `ci-ok`, and it pushes nothing.

## Candidate image source proof

The reusable workflow accepts optional string `nats-source-candidate`, defaulting to empty.
With an empty value, each existing configured-plan `bazel-test` action and `ci-ok` report keeps its normal path.
The existing Worker Image manual entry can supply the JSON only in its nonpublishing source-proof mode.
Its `job: intake-images` call runs the four existing native intake jobs; its separate `job: merge-window-image` call runs the existing merge-window job.
There is no new workflow, runner, selector or publishing route.

With candidate JSON, each job invokes `nonworker-image-source-ci.sh` with its named image profile instead of asking the immutable configured-plan action to accept arbitrary arguments.
The helper runs the existing image Bazel target with `--config=ci`, the image tag's `--test_env` and `--test_env=NATS_IMAGE_SOURCE_JSON=<the supplied JSON bytes>`.
The targets declare the source helper, root `go.work` and checksum file, and all three consuming modules' `go.mod` and `go.sum` pairs in data.
No permanent candidate pin is set.

The intake scripts stage a disposable complete candidate context through `nats-image-source.py stage`.
They build the unchanged standalone module-mode Dockerfile from that context and run the same inventory, entrypoint and `--help` checker.
The final `/usr/local/bin/envoy-intake-receiver` or `/usr/local/bin/envoy-intake-processor` must contain the candidate NATS dependency in its actual image BuildInfo.
The canonical Bazel listener/receiver wrong-binary image control still runs and must receive the existing inventory refusal with exit 65.

Each candidate intake target also builds its original, unreplaced Dockerfile from the original checkout into a separate disposable image.
The source inspector must extract that image's actual final binary, parse its BuildInfo and refuse its effective source with exit 65.
The retained report must identify `source-selection-refusal` and show exactly one original `github.com/nats-io/nats.go` dependency at `v1.55.0` with no replacement.
A Docker, extraction, Go or cleanup failure does not count as that refusal.
The assertion is written to `source/upstream-control/upstream-v1.55.0.json`; no fabricated image label, dependency list or build-stage executable is used.

The merge-window target uses its existing Dockerfile in the same disposable-context mode.
Its entire final product census is `/usr/local/bin/envoy-merge-window`.
The source inspector must parse that actual binary's BuildInfo and observe no NATS dependency.
This is an explicit absence assertion, not an inferred source adoption.

Each Bazel undeclared-output directory retains `source/stage`, `source/candidate` and, for intake, `source/upstream-control`, alongside all preexisting checker/control evidence.
Each inspection keeps `report.json`, image identity, extracted binary hashes and raw/parsed Go BuildInfo, plus `inspector.log` and `inspector.exit`.
The scripts write that evidence before removing their own staged context, temporary containers and intake images.
The CI helper copies complete testlogs beside each BEP file under `$RUNNER_TEMP/bazel-test/nats-source-${{ github.job }}`.
The workflow uploads `bazel-bep-nats-source-${{ github.job }}-1` even on failure.
Candidate mode emits no configured-plan `ci-ok` report and pushes no image.

On native CI runners with Docker, the smallest named invocations are:

```sh
NATS_IMAGE_SOURCE_JSON="$candidate_json" \
WORKFLOW_FILE=.github/workflows/ci-job-merge-window-image.yaml \
INTAKE_RECEIVER_IMAGE=legion-intake-receiver:source-proof \
bash .github/scripts/nonworker-image-source-ci.sh intake-receiver "$RUNNER_TEMP/bazel-test/nats-source-receiver"

NATS_IMAGE_SOURCE_JSON="$candidate_json" \
WORKFLOW_FILE=.github/workflows/ci-job-merge-window-image.yaml \
INTAKE_PROCESSOR_IMAGE=legion-intake-processor:source-proof \
bash .github/scripts/nonworker-image-source-ci.sh intake-processor "$RUNNER_TEMP/bazel-test/nats-source-processor"

NATS_IMAGE_SOURCE_JSON="$candidate_json" \
WORKFLOW_FILE=.github/workflows/ci-job-merge-window-image.yaml \
MERGE_WINDOW_IMAGE=legion-merge-window:source-proof \
bash .github/scripts/nonworker-image-source-ci.sh merge-window "$RUNNER_TEMP/bazel-test/nats-source-merge-window"
```

Run each intake profile on both existing native architectures.
The candidate paths have no measured p90 or duration; they retain the existing job deadlines and add work only when the manual caller supplies JSON.
They add no automatic event run.
The hosted-runner billing statement above applies to them too.
Docker verification runs in CI, never in an issue pod or public remote-test.
