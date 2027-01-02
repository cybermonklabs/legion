---
title: dispatchd-test
---
## dispatchd-test

`dispatchd-test` is the Dispatch server built with the Go tag `testhooks`: `go build -tags testhooks -o dispatchd-test ./cmd/dispatch`, run from `packages/envoy`.
Every launcher of the test hooks starts it:
the browser suite (`packages/dispatch/e2e/run-server.sh`), `scripts/e2e/verification-results.sh`, the process tests of `packages/envoy/cmd/dispatch` and the acceptance image, which the `dispatchd-test` stage of [`docker/Dockerfile`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/docker/Dockerfile) builds.
It serves what the production build serves, and beside it the test hooks and the end-to-end tests' own settings.
The production build, `go build ./cmd/dispatch` with no tag, takes neither:
it mounts no hook, and it refuses to start when any of dispatchd-test's `DISPATCH_TEST_*` settings is set to a value, naming it (`DISPATCH_TEST_SETTLE_DELAY is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it`).
It ignores one that is set but empty.
A `DISPATCH_TEST_` variable that is no setting of either build, such as the tests' `DISPATCH_TEST_DATABASE_URL`, is never read.
The production build also refuses `DISPATCH_RERANKER=reverse`, the test reranker that reverses a full search's first 50 results without a model call; only `dispatchd-test` takes it.

`dispatchd-test settings` prints the table `envoy-dispatch settings` prints and then the end-to-end tests' settings, each with its default and its one line ([`settings_testhooks.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings_testhooks.go)).
The [configuration reference](/legion/dispatch/reference/configuration/) is generated from `envoy-dispatch settings`, so it lists the production build's settings alone.

`scripts/e2e/envoy-session-delivery.sh --serve` and the browser suite's `run-server.sh` pass `DISPATCH_TEST_RUM_INTAKE_ORIGIN`, the loopback origin of a test's RUM capture, to the `dispatchd-test` they start.

## The test hooks

A test hook answers at its `/api/v1` path and at `/api/v2/_test/` followed by that path without `/api/v1` and without its `/_test` segment.
The socket disconnect and rotation hooks, agent relay publishing and document quiescence act on every process serving the database, whichever one the call reached ([Running more than one process](/legion/dispatch/server/processes/#running-more-than-one-process)).
Each `dispatchd-test` process holds one more Postgres connection outside the shared pool, the one those hooks listen on.

Pass `-tags testhooks` to the module's test and vet commands (the "Tests" section of [`packages/envoy/cmd/dispatch/README.md`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/README.md#tests)).
CI's production actions omit it: the untagged vet (`//packages/envoy:go_vet_linux`), the OpenAPI check of the untagged binary (`//packages/envoy/cmd/dispatch:openapi_check`), the tests that it refuses each test setting and serves no hook (`//packages/envoy/cmd/dispatch:dispatch_production_build_test`) and the Darwin vet's tag set with no tag (`//packages/envoy:go_vet_darwin`).
The untagged vet fails if a file names a tag-only symbol without the tag, and the same target vets the files of each Linux tag, `testhooks` among them.
An in-process test that builds the OIDC readers from a `bootConfig` calls `giveUpOIDCAt` instead of naming `DISPATCH_TEST_OIDC_GIVE_UP`, as `iapBoot` does: only a file with the `testhooks` tag can name the field `OIDCGiveUp`.
In a build without the tag `giveUpOIDCAt` does nothing, so a test file without the tag compiles in both builds.

## Older builds

An older build needs `DISPATCH_TEST_HOOKS=1`, also where it has the `testhooks` tag: without it, the build mounts no hook and takes none of the other `DISPATCH_TEST_*` settings but `DISPATCH_TEST_RUM_INTAKE_ORIGIN`.
The two-build test and the browser suite's cross-build run start such a build, the previous release (`packages/envoy/scripts/build-dispatch-build.sh`).
Every launcher that can start one sets it.
`dispatchd-test` takes that setting and ignores it, and the production build refuses it as it refuses every other test setting.
When no pin names a build that needs the setting, remove it from the launchers and remove its row from `dispatchd-test`'s settings table.

## Published builds

The release pairs runner, [`packages/envoy/scripts/release-pairs-bundle.sh`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/scripts/release-pairs-bundle.sh), starts both builds of a pair from published images.
`DISPATCH_CANDIDATE_BUILD` and `DISPATCH_PREVIOUS_BUILD` then name the directories its `prepare` wrote, and the two-build test builds neither side from source.
It starts each with none of the `DISPATCH_TEST_*` settings and no test hook, as production runs it.
A case that sets one fails and names it, and the runner names that case for its manifest's `source-only` list.
Each row of that manifest, `packages/envoy/scripts/release-pairs-bundle-cases.tsv`, names the directions its case tests, `forward`, `rollback` or both.
A run of one direction starts only the cases of that direction, and it fails when it would start none or would not start a case that its caller expects.

The workflow `.github/workflows/release-pairs-runner.yaml` checks the runner on a pull request that changes it, with `packages/envoy/scripts/release-pairs-fixture-control.sh`.
That script builds two fixture images, one of the tested commit and one of a commit that adds a migration the previous release cannot read, and it records their digests as it builds them.
The runner takes each image by digest beside a published release: the first image passes both directions, and the second fails at the older build's read.
