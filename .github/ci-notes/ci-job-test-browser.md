# Notes for test-browser

The legs, as many as the selection needs and at most seven ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run the `browser` class in the pinned linux/amd64 browser container, using the [shared test-leg steps](ci-job-test-arm64.md).
That image contains WebKit, Firefox, Chromium and their host packages; Playwright consumers that run on the host instead belong to `test-x86_64`.
The selected shard, alone and layout targets are not extra reusable-workflow jobs.
Their tags record `e2e-lane` and `e2e-shard`, or `e2e-project`, so the selection can describe the rows each target owes.
The design package's consumer page, `//packages/design:consumer_browser`, is one more such target: the lane `design-consumer` of its one shard, which runs on pull requests and in merge groups alike and writes the records ci-ok owes for `design-consumer-shard-1` (`packages/design/scripts/consumer-browser.sh`).
The job needs `targets` alone: no browser target reads the listener image, so its legs start with the other test jobs' and wait for no image build ([the listener image](ci-job-test-x86_64.md#the-listener-image)).

## Browser evidence and shared state

Each selected target keeps its own report and row record among its test outputs.
ci-ok matches the expected browser labels in `ci-targets` to records in the browser legs' BEP artifacts.
A missing or duplicate record, an unexpected label or a missing owed blob or row list fails accounting, even if a job result alone looks successful.

Preparation supplies the workspace's packages and the host's browser tools before ordinary execution; each Playwright target puts its own contracts in place.
Each browser shard starts and checks its own file store.
The repository-cache path stays `/tmp/legion-bazel`, which bare and container jobs see under the same spelling; build and test reuse uses the configured remote cache, not a Bazel disk cache.

## The browser runtime inputs

A Dispatch browser shard runs bytes that no target declares: the leg's tools, the container's image and options, and the container's PostgreSQL server.
`runtime-inputs browser` (`tools/bazelci/cmd/runtime-inputs`) reads those into the identities `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` of the one service `dispatch-browser`, as main's dispatch-browser workflow did before each shard.
The contracts bundle and the generated API types and OpenAPI document are no part of them: each Playwright target declares Bazel's builds of them (`//packages/contracts:dispatch_dist` and `:api_generated`) and puts them where the checkout resolves them before its command runs (`.github/scripts/dispatch-browser-contracts.sh`), so the leg builds neither.
In a leg whose manifest entry says `playwright`, the service step (`ci-leg.sh service`) writes those two identities into the frozen `runtime.bazelrc` in place of `runtime-inputs services`' identities, so a change to any of those bytes reaches the shards' cache keys.
The step builds the program and runs it as its own child, so it reads the leg's PATH, on which it finds the tools it hashes.
The job's `env` gives it the container's image and options, `BROWSER_IMAGE` and `BROWSER_CONTAINER_OPTIONS`, by YAML anchors on the `container:` keys, so the two cannot drift.
A leg with no Playwright target writes `runtime-inputs services`' identities of that one container (its image and options), since every test of the class runs in it; a test-browser leg without `BROWSER_IMAGE` fails by name.
No leg passes a job service: a test that reads one is `external`.
A failed run, or output other than the two assignments, fails the leg by name.
