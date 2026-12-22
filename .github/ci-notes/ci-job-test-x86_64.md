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
`forced_order_daemon_test` runs `go test -C packages/daemon` (go-daemon).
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

The x86_64 class, `test-x86_64`, holds the tests tagged x86_64 and not browser, among them the release route's release-comparison population and the Dispatch Playwright targets that take their Chromium and Postgres from the leg (tagged leg-prepare:dispatch-host).
Its matrix is the legs `targets` says the selection needs (at most 15, at least one).
Where the selection holds a test that reads the listener image, its last leg, the image leg, holds every such test and builds that image for them in its prepare step, so no other leg, nor any job, waits for the build.
A leg whose part is empty skips its setup, as on the arm64 legs.

Where the selection holds a test that inherits `ENVOY_SMOKE_IMAGE` or `ENVOY_SMOKE_HELD_PORT_IMAGE`, every such test runs in the job's last leg, the image leg, and the other x86_64 tests pack into the legs before it (.github/scripts/ci-targets/targets.py), so the image leg exists on every selection that holds a reader.
The readers are the tests whose `env_inherit` names one of those variables, and `.github/ci/test-times.json` holds their times: one leg holds them.
The image leg's prepare step (.github/scripts/ci-leg.sh) builds the listener image with its image target, `//packages/envoy:smoke_image`, under `--nocache_test_results`, since a cached result loads no image into the runner's Docker, and then the held-port image on it with `//packages/envoy/infra/host/heldportwrapper:heldport_image` where a test reads that.
It then reads each image back with `docker image inspect` and fails the leg unless Docker holds it under its tag on linux/amd64.
Both image targets carry `ci-shared-image`, so no route selects either as a test: the held-port target inherits both image variables, and selected, it would be built in prepare for itself and again in the ordinary run. A part that holds either fails prepare by name. The readers hold the image targets in their data, so a change to an image's inputs reaches them.
No other leg builds the image, and no job waits for it. With no reader selected, the job has no image leg.
A pull request leaves every reader out ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)), so its run has no image leg.
A reader outside the x86_64 class refuses the selection, as the image is linux/amd64.

A `smoke-image` job built the image before: after `targets`, and before any x86_64 or browser leg could start, since both jobs needed it for its artifact.
It took 5.2 to 5.6 minutes in runs 49453248856 (cold) and 49459318325 (warm), both at c01806ec, as its build never takes a cached result, so those legs started about six minutes after the arm64 legs.
No browser target reads the image.

## Other image builds

The worker image target builds where the graph reaches it in a merge group, train or daily run, and on a dispatch of `main` or of `test-x86_64` ([where CI builds it](ci-job-worker-image.md#where-ci-builds-the-worker-image)); a pull request leaves it out, as it is `external` and its timeout is eternal, so a pull request's run builds no image.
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

## The Claude Code coverage run

The Claude Code bridge replays a hand-over after a crash only into a Claude Code release whose every model call its capture is known to see.
Those releases are listed, each with its count of direct client-factory calls, in `packages/daemon/internal/claudebridge/coverage-versions.json`.
The bridge's `coverage.go` embeds that list.
A release joins the list only once both coverage tests have passed against it.
`TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed` in `packages/daemon/internal/claudebridge/capture_coverage_test.go` reads capture coverage.
It checks the binary's count of direct client-factory calls against the list.
It then drives each known model caller through the bridge's capture, with real Claude Code and a stand-in provider.
Its cases are listed in `packages/daemon/internal/claudebridge/testdata/README.md`, under "The coverage test".
`TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks`, beside it, resumes transcripts through the same launch and capture and compares the next request's conversation.
It reads the native loader's missing-parent window and leaf selection, including Legion's gap and leaf rows.

`//.github/scripts:capture_coverage_run` runs both tests in CI.
Its data holds the coverage list and the Go sources of the test (`//packages/daemon/internal/claudebridge:claudebridge_test_go_srcs`), so the graph selects it on a pull request whose change reaches the list or the test, and on every merge group and scheduled run.
It is tagged `requires-network`, so it is `external` and never answered from the test cache: each selected run reads the list again.

The target runs `.github/scripts/capture-coverage-run.sh` through `.github/scripts/with-legion-base.sh`, which sets `BASE` from the run's `LEGION_BASE_SHA`.
The script reads the list at the head and at that base.
For each release on the head's list and not on the base's, it installs `@anthropic-ai/claude-code` at that release with bun.
It then runs both tests against the platform package's own `claude`, the binary a pod runs.
A release passes only on each test's own top-level `pass` event.
A skip, which is what the tests do without a binary, or an absent event fails the target like a failure.
A change that adds no release runs nothing and passes.
`.github/scripts/capture-coverage-run.test.sh` (`//.github/scripts:capture_coverage_run_test`) holds the controls: the run fails when either test fails or skips, when the loader result is absent despite a capture pass, when `go test` fails after passes, and when no base is set.

The target is tagged `x86_64`: it installs linux-x64, the platform the worker image installs.
The scan does not depend on the platform: the linux-arm64 binaries of 2.1.310 and 2.1.311 have one factory each and 11 direct calls, as the linux-x64 ones do.
Its deadline, 3,600 s, which sets its leg's limit with the leg's setup, is an estimate, not yet a measurement.
Per added release it allows about 1 minute of install, 3 of build and 9 of run, the 300-second non-streaming fallback case among them, twice that for two releases, plus setup.

`.github/scripts/check-claude-code-pin.sh` (`//.github/scripts:check_claude_code_pin`, a test-arm64 tree check) refuses a change to `.claude-code-pin` or to the worker image's `packages/daemon/docker/claude-code/package-lock.json` that pins a release the list lacks.
So a pin moves only in a change that adds its release to the list, and that change runs the coverage run for it.
