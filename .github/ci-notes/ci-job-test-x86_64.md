# Notes for test-x86_64

The legs, as many as the selection needs and at most 15 ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run tests tagged `x86_64` without `browser`, using the [shared test-leg steps](ci-job-test-arm64.md).
The tag is for a machine requirement: a pinned tool or image with no arm64 build, the pinned linux-x64 Oh My Pi release, or Playwright using the runner's libraries.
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
The two-build work keeps `merge-group-placement`, so it runs on a reached group selection, schedule or applicable dispatch, not a pull request.
The [release workflow notes](release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed) explain why the explicit previous release is necessary.

## Why the legs restore go-envoy-test after go-daemon

Several x86_64 tests run the host go outside the sandbox, so that go reads the leg's restored caches: setup-bazel's `export-go-env` exports their paths, and the `test:ci` lines of `bazel/rc/ci-test-env.bazelrc` pass `GOCACHE` and `GOMODCACHE` to the tests.
`forced_order_daemon_test` runs `go test -C packages/daemon` (go-daemon).
The two-build wrappers build earlier Dispatch releases with the host go (go-envoy-test).
pi-legion's lanes read none of these caches: `bun_test` and `bun_test_controller_p0` run the declared go, with a build cache of the test's own, and Bazel's builds of the Dispatch server and the rig's programs; `bun_test_replay` runs no go and reads Bazel's builds of the parsers; `bun_test_plugin`, `bun_test_score` and `bun_test_external` run no go.

Each push to main fills go-envoy-test on ubuntu-24.04, this job's runner ([what the fill builds](ci-caches.md#why-the-go-envoy-test-fill-starts-each-test-binary)); each leg whose part holds a label restores it (ci-leg.sh restores writes go-envoy-test=true).
The legs set their Go up from packages/envoy/go.mod, and the key carries that Go's version.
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

The x86_64 class, `test-x86_64`, holds the tests tagged x86_64 and not browser, among them the release route's release-comparison population and the eight Dispatch Playwright targets that run on the host (tagged leg-prepare:dispatch-host).
Its matrix is the legs `targets` says the selection needs (at most 15, at least one), and its tests pack onto them by their expected seconds alone.
A leg whose part is empty skips its setup, as on the arm64 legs.

The tests that run the listener image or the held-port image built on it are `requires-docker` tests on the test Docker.
Their `images` name the loaders `//packages/envoy/image:listener_built_load` and `:heldport_built_load`, which `built_image_loader` (bazel/images/defs.bzl) makes, and with-tools.sh loads each into the test Docker under its built tag, `legion-built/packages/envoy/image:<name>`, before the test runs.
So the image is an input of each such test's key, which Bazel builds or takes from the remote cache as it does any other input, a cached result is served as any other is, and no leg or job builds an image for a test.
No test inherits `ENVOY_SMOKE_IMAGE` or `ENVOY_SMOKE_HELD_PORT_IMAGE` and no target carries `ci-shared-image`; targets.py gives no variable a leg of its own, and ci-leg.sh prepare builds no image.

Before the images were Bazel targets, the job's last leg, the image leg, held every test that inherited one of those two variables, and its prepare step built `//packages/envoy:smoke_image` and the held-port image on it under `--nocache_test_results`, since a cached result loaded no image into the runner's Docker.
The tests read the image by a tag outside their keys, so none of their results could be cached.
A `smoke-image` job had built the image before that: after `targets`, and before any x86_64 or browser leg could start, 5.2 to 5.6 minutes in runs 49453248856 (cold) and 49459318325 (warm), both at c01806ec.

## Other image builds

The worker image target keeps `merge-group-placement`; the real-cluster sandbox rigs that need a head-built image also retain their group and daily placement.
It is not a pull-request image build.
Other image targets use their graph inputs and any separately recorded slow hold rather than inheriting the worker image's placement.
CI builds and probes without publishing; the release workflows own publication and attestation.
