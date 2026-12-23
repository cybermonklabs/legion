# Notes for test-x86_64

The legs, as many as the selection needs and at most 15 ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run tests tagged `x86_64` without `browser`, using the [shared test-leg steps](ci-job-test-arm64.md).
The tag is for a machine requirement: a pinned tool or image with no arm64 build, the linux-x64 build of the pinned Oh My Pi release, or Playwright using the runner's libraries.
A source language alone is no reason to choose x86_64.
`dispatch-e2e-prepare.sh` reads the leg's manifest facts, not the labels. When a test reaches `//packages/dispatch:e2e_data`, the `playwright` fact tells the script to build the contracts bundle. The `dispatch_host` fact comes from `leg-prepare:dispatch-host`. For that fact, the script also installs Dispatch's Chromium and pulls the pinned PostgreSQL image.
A new target gets a preparation by declaring its tag; no list of names in a script decides it.

## Earlier Dispatch builds

Each leg, as every leg of the three test jobs, fetches HEAD's and main's history and the release tags without their files right after its checkout ([the comparison base](ci-job-targets.md#the-comparison-base)).
A leg whose selected tests inherit `DISPATCH_BUILD_CACHE` then resolves the previous and first-rollout builds from that history with packages/envoy/scripts/dispatch-build-prepare.sh.
It restores each build by its commit and the hash of packages/envoy/scripts/build-dispatch-build.sh.
ci-caches.yaml's dispatch-builds job fills them on main, including after a release is tagged; test legs save none.
Wrappers copy verified cache entries into private test directories rather than writing the shared restored directories.
Other legs do not resolve or restore those builds.

A release dispatch names `two-builds-previous` and starts `targets` and `test-x86_64`.
Only `release-comparison` targets run, with the input inherited as `TWO_BUILDS_PREVIOUS`.
`dispatch_twobuild_previous_test` reads the earlier release named by `TWO_BUILDS_PREVIOUS` on that route and the checked-in pin otherwise.
Both it and `dispatch_twobuild_same_test` read their builds as Bazel outputs and run with their own PostgreSQL servers inside the sandbox.
Bazel can reuse their test results while their inputs do not change.
The browser comparison `e2e_cross_build_previous` uses the same declared earlier release.
It checks the build's `COMMIT` before starting either process.
The [release workflow notes](release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed) explain why the explicit previous release is necessary.

## Why the legs restore go-envoy-test after go-daemon

Several x86_64 tests run the host go outside the sandbox, so that go reads the leg's restored caches: setup-bazel's `export-go-env` exports their paths, and the `test:ci` lines of `.bazelrc` pass `GOCACHE` and `GOMODCACHE` to the tests.
`legion_test` runs the host go in packages/daemon: `TestTheReleaseListNamesWhatLegionIsBuiltFrom` runs `go list -deps` of `./cmd/legion` for each release target over the leg's module cache (go-daemon).
`forced_order_intake_test` uses the declared Go tool and caches of its own.
The two-build wrappers build earlier Dispatch releases with the host go (go-envoy-test).
pi-legion's lanes read none of these caches: `bun_test` and `bun_test_controller_p0` run the declared go, with a build cache of the test's own, and Bazel's builds of the Dispatch server and the rig's programs; `bun_test_replay` runs no go and reads Bazel's builds of the parsers; `bun_test_plugin`, `bun_test_score` and `bun_test_judge_docker` run no go.

Each push to main fills go-envoy-test on ubuntu-24.04, this job's runner ([what the fill builds](ci-caches.md#why-the-go-envoy-test-fill-starts-each-test-binary)).
The restore reads an entry that already exists: it adds no fill and no job.

go-envoy-test comes second, after the go-daemon restore.
Go leaves each module it extracts read-only, and the two entries can hold the same modules, so with nothing between the two restores the second one's tar would log `Cannot open: File exists` for each file of those modules, exit 2 and read as a miss.
The step between them makes the module cache writable; when the go-daemon restore missed, it does nothing.
The build cache needs no such step: it is writable, and a build cache output file is named by the hash of its content, so a file both entries hold is the same in each.
Each run's go-envoy-test restore log shows whether that held: no `Cannot open: File exists` line, and the key it restored.

## The listener image

The x86_64 class, `test-x86_64`, holds tests tagged `x86_64` without `browser`, including the release comparisons and the Dispatch browser tests that declare their own Chromium and PostgreSQL.
Its matrix is the legs `targets` says the selection needs (at most 15, at least one).
Where the selection holds a test that reads the listener image, its last leg, the image leg, holds every such test, so no other leg, nor any job, waits for the image build.
A leg whose part is empty skips its setup, as on the arm64 legs.

Where the selection holds a test that declares `ENVOY_SMOKE_IMAGE` or `ENVOY_SMOKE_HELD_PORT_IMAGE` in `env` or `env_inherit`, every such test runs in the job's last leg, the image leg, and the other x86_64 tests pack into the legs before it (.github/scripts/ci-targets/targets.py).
The image leg therefore exists on every selection that holds a reader, and `.github/ci/test-times.json` holds the readers' times.
A reader with a fixed `env` value declares its image loaders as inputs.
Its test wrapper loads those images before running the test.
Fixed-only readers remain in the daily uncached comparison because that run builds their declared inputs too.
Readers that inherit a prepared image variable keep the existing daily withholding, since prepare builds their image through the cache.
For an inherited image variable, the image leg's prepare step (.github/scripts/ci-leg.sh) builds the listener image with `//packages/envoy:smoke_image` under `--nocache_test_results`, since a cached result loads no image into the runner's Docker.
It then builds the held-port image on it with `//packages/envoy/infra/host/heldportwrapper:heldport_image` where a test inherits that variable.
The prepare step reads each image it builds back with `docker image inspect` and fails the leg unless Docker holds it under its tag on linux/amd64.
Both preparation targets carry `ci-shared-image`, so no route selects either as a test: selected, each would be built in prepare for itself and again in the ordinary run.
A part that holds either fails prepare by name.
The readers declare their image inputs, so a change to an image's inputs reaches them.
No other leg builds the image, and no job waits for it.
With no reader selected, the job has no image leg.
A pull request leaves every reader out ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)), so its run has no image leg.
A reader outside the x86_64 class refuses the selection, as the image is linux/amd64.

A `smoke-image` job built the image before: after `targets`, and before any x86_64 or browser leg could start, since both jobs needed it for its artifact.
It took 5.2 to 5.6 minutes in runs 49453248856 (cold) and 49459318325 (warm), both at c01806ec, as its build never takes a cached result, so those legs started about six minutes after the arm64 legs.
No browser target reads the image.

## The intake receiver's image

`//packages/envoy:intake_receiver_image_amd64`, tagged `x86_64`, and `//packages/envoy:intake_receiver_image_arm64`, untagged and so of the arm64 class ([test-arm64](ci-job-test-arm64.md)), each build `packages/envoy/docker/intake-receiver.Dockerfile`, the Dockerfile `release-envoy-listener.yaml` publishes the receiver from, on a runner of its own architecture, so no build runs under emulation.
Their data declare each Dockerfile input, the command's non-test `go_srcs` among them, so a change to a test file of those packages reaches no image build, and `.github/scripts/check-image-trigger-paths.sh` reads them as image targets.
Their deps hold the wrapper, `.github/scripts/test-intake-receiver-image.sh`, the checker, `.github/scripts/check-intake-receiver-image.sh`, and `//packages/envoy/cmd/listener:listener`, built through Bazel's cache for the control below and never executed: no build reads those files, so they stay out of the data.

After the normal image passes the checker, the wrapper copies that listener executable into a disposable receiver container, commits it as a local image it never publishes, and requires the same checker to refuse it with exit 65.
That refusal is the image check's negative control: a checker that stopped reading the image's file list would pass both images.
A tool failure, a wrong entrypoint, a failed normal check or a refusal with another exit fails the target, and none counts as the control's refusal.
The wrapper tags its image under a name of its own, and removes only its own containers, images and scratch directory, on success and on failure.
Each target's outputs, kept in its leg's artifact, hold the normal and control checkers' logs and exits, the control's file list, both image descriptions and the listener's path and SHA-256.

On a runner with Docker, `bazel test --config=ci //packages/envoy:intake_receiver_image_amd64` (or `_arm64` on arm64) runs it.
It needs Docker, so it does not run in an issue pod.
