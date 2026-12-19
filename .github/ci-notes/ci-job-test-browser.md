# Notes for test-browser

The legs, as many as the selection needs and at most seven ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run the `browser` class in the pinned linux/amd64 browser container, using the [shared test-leg steps](ci-job-test-arm64.md).
That image contains WebKit, Firefox, Chromium and their host packages; Playwright consumers that run on the host instead belong to `test-x86_64`.
The selected shard, alone, layout and reference targets are not extra reusable-workflow jobs.
Their tags record `e2e-lane` and `e2e-shard`, or `e2e-project`, so the selection can describe the rows each target owes.
The job needs `targets` alone: no browser target reads the listener image, so its legs start with the other test jobs' and wait for no image build ([the listener image](ci-job-test-x86_64.md#the-listener-image)).

## Browser evidence and shared state

Each selected target keeps its own report and row record among its test outputs.
ci-ok matches the expected browser labels in `ci-targets` to records in the browser legs' BEP artifacts.
A missing or duplicate record, an unexpected label or a missing owed blob or row list fails accounting, even if a job result alone looks successful.
Reference rows are ordinary gating tests, not a nonblocking preview.
The [Dispatch suite notes](dispatch-browser.md#the-third-lane-references) describe their rows and independent store prefixes.

Preparation supplies the Playwright data and tools before ordinary execution.
Each browser shard starts and checks its own file store.
The repository-cache path stays `/tmp/legion-bazel`, which bare and container jobs see under the same spelling; build and test reuse uses the configured remote cache, not a Bazel disk cache.

## The browser runtime inputs

A Dispatch browser shard runs bytes that no target declares: the contracts bundle the leg's preparation builds, the generated API types and OpenAPI document, the leg's tools, the container's image and options, and the container's PostgreSQL server.
`runtime-inputs browser <lane>` (`tools/bazelci/cmd/runtime-inputs`) reads them into the identities `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` of the one service `dispatch-browser`, as main's dispatch-browser workflow did before each shard.
In a leg whose manifest entry says `playwright`, the service step (`ci-leg.sh service`) writes those two identities into the frozen `runtime.bazelrc` in place of `runtime-inputs services`' identities, so a change to any of those bytes reaches the shards' cache keys.
The lane is `pull-request` on the pull_request route and `full` on every other route.
The step builds the program and runs it from the checkout's root, which it reads; under `bazel run` its working directory would be its runfiles.
The job's `env` gives it the container's image and options, `BROWSER_IMAGE` and `BROWSER_CONTAINER_OPTIONS`, by YAML anchors on the `container:` keys, so the two cannot drift.
A leg with no Playwright target writes `runtime-inputs services`' identities of that one container (its image and options), since every test of the class runs in it; a test-browser leg without `BROWSER_IMAGE` fails by name.
The alone targets (`//packages/dispatch:e2e_chromium_alone`, `:e2e_chromium_bus`, `:e2e_firefox_alone` and `:e2e_webkit_alone`) declare what a shard takes from the leg: they run in the sandbox in a copy of their declared files, build the contracts and the API documents there, and start their stack's Postgres from the declared `//bazel/postgres` tree and their network namespace's links with the declared `ip` (`bazel/tools/defs.bzl`).
The browsers, their libraries, fonts, locale and zone data, and the `unshare` they run, are the image's, which those identities hold by its digest and options.
No leg passes a job service: a test that reads one is external.
A failed run, or output other than the two assignments, fails the leg by name.
