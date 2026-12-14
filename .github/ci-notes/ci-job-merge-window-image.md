# Notes for the merge window and intake image jobs

The derivations of `.github/workflows/ci-job-merge-window-image.yaml`, which the `merge-window-image` and `intake-images` jobs of `.github/workflows/ci.yaml` call.
Each `# why:` line of that file names the section below that its step rests on.

## The intake receiver's image

The `intake_receiver_image` target builds `packages/envoy/docker/intake-receiver.Dockerfile`, the Dockerfile `release-envoy-listener.yaml` publishes the receiver from, on a native runner of each architecture, so no build runs under emulation.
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
Each selected event starts two runner jobs; standard hosted runners on this public repository have a net GitHub bill of $0, which is not a gross resource cost of $0.
