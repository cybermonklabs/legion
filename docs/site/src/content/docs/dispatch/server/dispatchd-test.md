---
title: dispatchd-test
---
## dispatchd-test

`dispatchd-test` is the Dispatch server built with the Go tag `testhooks`: `go build -tags testhooks -o dispatchd-test ./cmd/dispatch`, run from `packages/envoy`.
Every launcher of the test hooks starts it:
the browser suite (`packages/dispatch/e2e/run-server.sh`), `scripts/e2e/verification-results.sh`, the process tests of `packages/envoy/cmd/dispatch` and the acceptance image, which the `dispatchd-test` stage of [`docker/Dockerfile`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/docker/Dockerfile) builds.
It serves what the production build serves, and beside it the test hooks and the end-to-end tests' own settings.
The production build, `go build ./cmd/dispatch` with no tag, compiles neither:
it mounts no hook, and it refuses to start when any of dispatchd-test's `DISPATCH_TEST_*` settings is set, naming it (`DISPATCH_TEST_SETTLE_DELAY is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it`).
A `DISPATCH_TEST_` variable that is no setting of either build, such as the tests' `DISPATCH_TEST_DATABASE_URL`, is never read.

`dispatchd-test settings` prints the table `envoy-dispatch settings` prints and then the end-to-end tests' settings, each with its default and its one line ([`settings_testhooks.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings_testhooks.go)).
The [configuration reference](/legion/dispatch/reference/configuration/) is generated from `envoy-dispatch settings`, so it lists the production build's settings alone.

`scripts/e2e/envoy-session-delivery.sh --serve` and the browser suite's `run-server.sh` pass `DISPATCH_TEST_RUM_INTAKE_ORIGIN`, the loopback origin of a test's RUM capture, to the `dispatchd-test` they start.

## The test hooks

A test hook answers at its `/api/v1` path and at `/api/v2/_test/` followed by that path without `/api/v1` and without its `/_test` segment.
The [test hooks' OpenAPI document](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-test-hooks) lists every hook.
The socket disconnect and rotation hooks, agent relay publishing and document quiescence act on every process serving the database, whichever one the call reached ([Running more than one process](/legion/dispatch/server/processes/#running-more-than-one-process)).
Each `dispatchd-test` process holds one more Postgres connection outside the shared pool, the one those hooks listen on.
A hook's `/api/v1` path stops answering once `/api/v1` ends (`DISPATCH_API_V1_END`); its `/api/v2/_test` path goes on.
`dispatchd-test openapi` writes the hooks' own OpenAPI document beside the two public ones.

A test hook, and each `…ForTest` seam of the server's packages, is in a file under `//go:build testhooks`, and where production code calls it, a `!testhooks` twin beside it does nothing or answers a zero value; a seam that is a plain field or method a test reads or sets, such as those of the API server (`internal/dispatch/api/server.go`) and the parse count of `refs.VersionTexts`, is in both builds.
The bucket wrappers of `internal/store` and `internal/session`, and the install and life-end hooks of `internal/bus`'s client, are testhooks-only; their production twins hold no state and pass the handle through or run nothing.
Pass `-tags testhooks` to the module's test and vet commands (the "Tests" section of [`packages/envoy/cmd/dispatch/README.md`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/README.md#tests)).
CI's production actions omit it: the untagged vet (`//packages/envoy:go_vet_linux`), the OpenAPI check of the untagged binary (`//packages/envoy/cmd/dispatch:openapi_check`), the production unit (`//packages/envoy:production_unit`) and the Darwin vet's tag set with no tag (`//packages/envoy:go_vet_darwin`).
The untagged vet fails if a file names a tag-only symbol without the tag, and `//packages/envoy:code_rules_vet` vets the tagged files on Linux, beside each other tag.

## Builds from before the tag

A build from before the `testhooks` tag, such as the previous release that the two-build test and the browser suite's cross-build run start (`packages/envoy/scripts/build-dispatch-build.sh`), mounts its hooks and takes the other `DISPATCH_TEST_*` settings only with `DISPATCH_TEST_HOOKS=1`.
Every launcher that can start such a build sets it.
`dispatchd-test` takes that setting and ignores it, and the production build refuses it as it refuses every other test setting.
When the last pin to a build from before the tag moves to a tagged build, remove the setting from the launchers and remove its row from `dispatchd-test`'s settings table.
