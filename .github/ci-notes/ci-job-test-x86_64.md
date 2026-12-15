# Notes for test-x86_64

The 15 legs run tests tagged `x86_64` without `browser`, using the [shared test-leg steps](ci-job-test-arm64.md).
The tag is for a machine requirement: a pinned tool or image with no arm64 build, the pinned linux-x64 Oh My Pi release, or Playwright using the runner's libraries.
A source language alone is no reason to choose x86_64.
Playwright preparation and the post-run shared-store check use .github/scripts/dispatch-e2e-prepare.sh.

## Earlier Dispatch builds

Each leg fetches main's history and release tags without their files. A leg whose selected tests inherit `DISPATCH_BUILD_CACHE` then resolves the previous, first-rollout and base builds with packages/envoy/scripts/dispatch-build-prepare.sh.
It restores each build by its commit and the hash of packages/envoy/scripts/build-dispatch-build.sh.
ci-caches.yaml's dispatch-builds job fills them on main, including after a release is tagged; test legs save none.
Wrappers copy verified cache entries into private test directories rather than writing the shared restored directories.
Other legs do not resolve or restore those builds.

A release dispatch names `two-builds-previous` and starts `targets`, `smoke-image` and `test-x86_64`.
Only `release-comparison` targets run, with the input inherited as `TWO_BUILDS_PREVIOUS`.
The same-build scenario has no release-comparison tag and is not selected by this route.
The two-build work keeps `merge-group-placement`, so it runs on a reached group selection, schedule or applicable dispatch, not a pull request.
The [release workflow notes](release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed) explain why the explicit previous release is necessary.

## Why the legs restore go-envoy-test after go-daemon

Several x86_64 tests run the host go outside the sandbox, so that go reads the leg's restored caches: setup-bazel's `export-go-env` exports their paths, and the `test:ci` lines of `.bazelrc` pass `GOCACHE` and `GOMODCACHE` to the tests.
The pi-legion suite builds the Dispatch server of each of controller-start-omp.test.ts's four open-records cases with `go build ./cmd/dispatch`, as packages/envoy-client/test/dispatch-stack.ts runs it.
Its controller-p0-run.test.ts rig batches (rows T36 and T37) build rig.sh's listener, run `go run ./internal/dispatch/store/cmd/connections`, build the Dispatch server of packages/dispatch/e2e/run-server.sh and the loopback host of packages/envoy/scripts/lib/nats-host.sh.
Its skill scenarios build Dispatch's parser under `-trimpath` ([the go-envoy-test fill](ci-caches.md#why-the-go-envoy-test-fill-builds-the-parsers-closure-under--trimpath)).
The two-build wrappers build earlier Dispatch releases with the host go.

Restored with go-daemon alone, each of those compiled the envoy module's packages from nothing.
In the scheduled run of 2026-12-12 on main 72f8c297 (run 48952209070, job 150566875388), the first open-records case in file order took 232.9 s and the other three 76.6, 58.1 and 56.9 s; T36 took 233.6 s and T37, which runs the same builds after it in the same worker, 23.4 s.
That the difference is a cold compile of the envoy module is an inference from those times, not a timed breakdown.

Each push to main fills go-envoy-test on ubuntu-24.04, this job's runner, with the listener, natsd and the test binary of every package of the envoy module, built with cgo on and without `-trimpath`, and with the parser's closure under `-trimpath`.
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

## Image builds

The `smoke-image` job runs the listener image target once when selected tests need it and uploads the built image. Each consumer loads and verifies that artifact; the held-port image builds on the shared listener image.
The worker image target keeps `merge-group-placement`; the real-cluster sandbox rigs that need a head-built image also retain their group and daily placement.
It is not a pull-request image build.
Other image targets use their graph inputs and any separately recorded slow hold rather than inheriting the worker image's placement.
CI builds and probes without publishing; the release workflows own publication and attestation.
