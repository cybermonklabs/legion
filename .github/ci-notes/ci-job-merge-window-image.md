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
