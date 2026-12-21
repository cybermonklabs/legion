# Notes for test-x86_64

The legs, as many as the selection needs and at most 15 ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run tests tagged `x86_64` without `browser`, using the [shared test-leg steps](ci-job-test-arm64.md).
The tag is for a machine requirement: a pinned tool or image with no arm64 build, the linux-x64 build of the pinned Oh My Pi release, or Playwright using the runner's libraries.
A source language alone is no reason to choose x86_64.
Playwright preparation is .github/scripts/dispatch-e2e-prepare.sh, which reads the leg's manifest facts and no label: `playwright` (a test reaches `//packages/dispatch:e2e_data`) builds the contracts bundle; `dispatch_host`, from the tag `leg-prepare:dispatch-host` on a Dispatch Playwright target that runs on the host, installs packages/dispatch's Chromium and pulls the pinned Postgres image; `docs_chromium`, from the tag `leg-prepare:docs-chromium` on `//docs/site:build`, installs docs/site's Chromium.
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
Of the two-build scenarios, only `dispatch_twobuild_newest_release_test` carries that tag: it builds the previous release from git history, the one the dispatch names or else the newest in the history, and runs uncached.
`dispatch_twobuild_previous_test` and `dispatch_twobuild_same_test` hold their earlier builds as Bazel outputs (the release `dispatch-build-pins.txt` pins, and this tree's own build), run in the sandbox with a Postgres server of their own, and Bazel reuses their result while their inputs do not change; the release workflow moves that pin ([release-pin](release-envoy-listener.md#why-release_publish-pushes-the-release-pin-branch)).
The newest-release scenario is also `merge-group-excluded`, so the scheduled run is where main is compared with the newest release every day.
A merge group, train or daily run, and a dispatch of `main` or of `test-x86_64`, runs the two-build work where the graph reaches it, except the newest-release scenario in a merge group or train; a pull request leaves it out, as each scenario's timeout is eternal ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)).
The [release workflow notes](release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed) explain why the explicit previous release is necessary.

## Why the legs restore go-envoy-test after go-daemon

Several x86_64 tests run the host go outside the sandbox, so that go reads the leg's restored caches: setup-bazel's `export-go-env` exports their paths, and the `test:ci` lines of `.bazelrc` pass `GOCACHE` and `GOMODCACHE` to the tests.
`forced_order_daemon_test` and `forced_order_intake_test` run `go test -C packages/daemon` (go-daemon).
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

`//packages/envoy/image:listener_contents_test` and `//packages/envoy/image:heldport_contents_test`
test the images on the closed test Docker.
They and the smoke, notices and Pulumi integration tests name the image they need in `images`:
`//packages/envoy/image:listener_built_load` or `//packages/envoy/image:heldport_built_load`.
The loader supplies the built image as a declared input, so Bazel can serve the test result from
the cache. When the test runs, `with-tools.sh` loads the image as `legion-built/packages/envoy/image:<name>`
before starting the test. These tests use the ordinary selection and packing rules.

## Other image builds

The worker image target builds where the graph reaches it in a merge group, train or daily run, and on a dispatch of `main` or of `test-x86_64` ([where CI builds it](ci-job-worker-image.md#where-ci-builds-the-worker-image)); a pull request leaves that target out, as it is `external` and its timeout is eternal.
CI builds and probes without publishing; the release workflows own publication and attestation.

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
