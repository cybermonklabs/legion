# Notes for test-x86_64

The legs, as many as the selection needs and at most 15 ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run tests tagged `x86_64` without `browser`, using the [shared test-leg steps](ci-job-test-arm64.md).
The tag is for a machine requirement: a pinned tool or image with no arm64 build, the pinned linux-x64 Oh My Pi release, or Playwright using the runner's libraries.
A source language alone is no reason to choose x86_64.
Playwright preparation is .github/scripts/dispatch-e2e-prepare.sh, which reads the leg's manifest facts and no label: `playwright` (a test reaches `//packages/dispatch:e2e_data`) builds the contracts bundle; `dispatch_host`, from the tag `leg-prepare:dispatch-host` on a Dispatch Playwright target that runs on the host, installs packages/dispatch's Chromium and pulls the pinned Postgres image; `docs_chromium`, from the tag `leg-prepare:docs-chromium` on `//docs/site:build`, installs docs/site's Chromium.
A new target gets a preparation by declaring its tag; no list of names in a script decides it.

## Earlier Dispatch builds

Each leg, as every leg of the three test jobs, fetches HEAD's and main's history and the release tags without their files right after its checkout ([the comparison base](ci-job-targets.md#the-comparison-base)).
A leg whose selected tests inherit `DISPATCH_BUILD_CACHE` then resolves the previous, first-rollout, base, retry-rollback and rank-first builds from that history with packages/envoy/scripts/dispatch-build-prepare.sh.
It restores each build by its commit and the hash of packages/envoy/scripts/build-dispatch-build.sh.
ci-caches.yaml's dispatch-builds job fills them on main, including after a release is tagged; test legs save none.
Wrappers copy verified cache entries into private test directories rather than writing the shared restored directories.
Other legs do not resolve or restore those builds.

A release dispatch names `two-builds-previous` and starts `targets` and `test-x86_64`.
Only `release-comparison` targets run, with the input inherited as `TWO_BUILDS_PREVIOUS`.
The same-build scenario has no release-comparison tag and is not selected by this route.
The two-build work keeps `merge-group-placement`, so it runs on a reached group selection, schedule or applicable dispatch, not a pull request.
The [release workflow notes](release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed) explain why the explicit previous release is necessary.

## Why the legs restore go-envoy-test after go-daemon

Several x86_64 tests run the host go outside the sandbox, so that go reads the leg's restored caches: setup-bazel's `export-go-env` exports their paths, and the `test:ci` lines of `.bazelrc` pass `GOCACHE` and `GOMODCACHE` to the tests.
`forced_order_daemon_test` and `forced_order_intake_test` run `go test -C packages/daemon` (go-daemon).
The two-build wrappers build earlier Dispatch releases with the host go (go-envoy-test).
pi-legion's lanes read none of these caches: `bun_test` and `bun_test_controller_p0` run the declared go, with a build cache of the test's own, and Bazel's builds of the Dispatch server and the rig's programs; `bun_test_replay` runs no go and reads Bazel's builds of the parsers; `bun_test_plugin`, `bun_test_score` and `bun_test_external` run no go.

Each push to main fills go-envoy-test on ubuntu-24.04, this job's runner ([what the fill builds](ci-caches.md#why-the-go-envoy-test-fill-starts-each-test-binary)).
The restore reads an entry that already exists: it adds no fill and no job.

go-envoy-test comes second, after the go-daemon restore.
Go leaves each module it extracts read-only, and the two entries can hold the same modules, so with nothing between the two restores the second one's tar would log `Cannot open: File exists` for each file of those modules, exit 2 and read as a miss.
The step between them makes the module cache writable; when the go-daemon restore missed, it does nothing.
The build cache needs no such step: it is writable, and a build cache output file is named by the hash of its content, so a file both entries hold is the same in each.
Each run's go-envoy-test restore log shows whether that held: no `Cannot open: File exists` line, and the key it restored.

## Ask-card placement

`//packages/dispatch:e2e_ask_card` is an x86_64 target with `merge-group-excluded`.
It runs when reached on a pull request, on scheduled full and on named `test-x86_64` dispatches.
It is excluded from merge groups and authorized trains, and from full runs started by a dispatch of main, including the bypass check's dispatch.
No new route or label override admits it there.

## The listener image

The x86_64 class, `test-x86_64`, holds the tests tagged x86_64 and not browser, among them the release route's release-comparison population and the six Dispatch Playwright targets that take their Chromium and Postgres from the leg (tagged leg-prepare:dispatch-host).
Its matrix is the legs `targets` says the selection needs (at most 15, at least one).
Where the selection holds a test that reads the listener image, its last leg, the image leg, holds every such test and builds that image for them in its prepare step, so no other leg, nor any job, waits for the build.
A leg whose part is empty skips its setup, as on the arm64 legs.

Where the selection holds a test that inherits `ENVOY_SMOKE_IMAGE` or `ENVOY_SMOKE_HELD_PORT_IMAGE`, every such test runs in the job's last leg, the image leg, and the other x86_64 tests pack into the legs before it (.github/scripts/ci-targets/targets.py), so the image leg exists on every selection that holds a reader.
The readers are the tests whose `env_inherit` names one of those variables, and `.github/ci/test-times.json` holds their times: one leg holds them.
The image leg's prepare step (.github/scripts/ci-leg.sh) builds the listener image with its image target, `//packages/envoy:smoke_image`, under `--nocache_test_results`, since a cached result loads no image into the runner's Docker, and then the held-port image on it with `//packages/envoy/infra/host/heldportwrapper:heldport_image` where a test reads that.
It then reads each image back with `docker image inspect` and fails the leg unless Docker holds it under its tag on linux/amd64.
Both image targets carry `ci-shared-image`, so no route selects either as a test: the held-port target inherits both image variables, and selected, it would be built in prepare for itself and again in the ordinary run. A part that holds either fails prepare by name. The readers hold the image targets in their data, so a change to an image's inputs reaches them.
No other leg builds the image, and no job waits for it. With no reader selected, the job has no image leg.
A reader outside the x86_64 class refuses the selection, as the image is linux/amd64.

A `smoke-image` job built the image before: after `targets`, and before any x86_64 or browser leg could start, since both jobs needed it for its artifact.
It took 5.2 to 5.6 minutes in runs 49453248856 (cold) and 49459318325 (warm), both at c01806ec, as its build never takes a cached result, so those legs started about six minutes after the arm64 legs.
No browser target reads the image.

## Other image builds

The worker image target keeps `merge-group-placement`; the real-cluster sandbox rigs that need a head-built image also retain their group and daily placement.
It is not a pull-request image build.
Other image targets use their graph inputs and any separately recorded slow hold rather than inheriting the worker image's placement.
CI builds and probes without publishing; the release workflows own publication and attestation.

## The intake receiver's and the merge window worker's images

`//packages/envoy:intake_receiver_image_amd64`, tagged `x86_64`, and `//packages/envoy:intake_receiver_image_arm64`, untagged and so of the arm64 class ([test-arm64](ci-job-test-arm64.md)), each build `packages/envoy/docker/intake-receiver.Dockerfile`, the Dockerfile `release-envoy-listener.yaml` publishes the receiver from, on a runner of its own architecture, so no build runs under emulation.
`//packages/envoy:merge_window_image`, tagged `x86_64`, builds `packages/envoy/docker/merge-window.Dockerfile`, which that workflow releases the merge window worker from.
All three are `requires-docker` tests (`bazel/sh/defs.bzl`): each builds in the leg's test Docker, which cannot pull and whose containers reach no network (`.github/actions/setup-bazel/test-docker.sh`), so a result depends on the target's inputs alone and Bazel caches it.
Their harnesses (`packages/envoy/intake-receiver-image.sh`, `packages/envoy/merge-window-image.sh`) build with `bazel/images/build-offline.sh`, which reads each `FROM` of the package by digest from the image the target loaded (its `images`, `bazel/images`) and each named context from the runfiles.
Nothing the build runs reads a network: each runtime stage starts from a base that already holds its Debian packages (`.github/debian-bookworm-certs`, `.github/debian-trixie-git`, `built:` rows of `.github/ci-images.yaml`), and with `GOPROXY=off` and `GOSUMDB=off` every Go module comes from a declared module tree (`@go_module_proxy`, `@go_module_proxy_go_licenses`), checked against `go.sum`.
Their data declare each Dockerfile input, the receiver's non-test `go_srcs` among them, so a change to a test file of those packages reaches no image build, and `.github/scripts/check-image-trigger-paths.sh` reads them as image targets.
The receiver targets' deps hold the checker, `.github/scripts/check-intake-receiver-image.sh`, and `//packages/envoy/cmd/listener:listener`, built through Bazel's cache for the control below and never executed: no build reads those files, so they stay out of the data.

After the normal image passes the checker, the receiver's harness copies that listener executable into a disposable receiver container, commits it as a local image it never publishes, and requires the same checker to refuse it with exit 65.
That refusal is the image check's negative control: a checker that stopped reading the image's file list would pass both images.
A tool failure, a wrong entrypoint, a failed normal check or a refusal with another exit fails the target, and none counts as the control's refusal.
Each harness tags its image under a name of its own, and removes only its own containers, images and scratch directory, on success and on failure.
Each receiver target's outputs, kept in its leg's artifact, hold the normal and control checkers' logs and exits, the control's file list, both image descriptions and the listener's path and SHA-256.

On a machine with Docker, `bazel test --config=ci //packages/envoy:intake_receiver_image_amd64` (or `_arm64` on arm64) or `//packages/envoy:merge_window_image` runs one; outside CI it builds in that machine's Docker, which can pull, so only CI's run shows that the build reads no network.
It needs Docker, so it does not run in an issue pod.
