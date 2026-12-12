# Notes for the test and tooling-checks steps

## Why test and tooling-checks share a workflow

Each caller in `.github/workflows/ci.yaml` passes its own `job` and `ci-ok-changes` to
`.github/workflows/ci-job-test.yaml`; only the matching job runs.
The callers retain their event, lane and failure-open decisions.
The shared file keeps ci.yaml within the reusable-workflow limit.

The test job retains main's complete native fallback.
Its shell harnesses run on every admitted call, with the harness pool's final wait reporting
failures rather than treating a queued command as a pass.
The native root Bun suites run after the existing pinned Go setup and `bun run contracts`,
because the root bunfig loads the freshness preload before a test module.
Installation itself generates nothing.
The daemon's Go tests and the database-backed session message-wait suite retain their separate
workflows.

The tooling-checks job uses main's reached Bazel targets for the plugin build, changelog fold,
guides, and script lint/typechecks.
Targets whose package scripts or ordered `before` hooks run generation declare
`//:contracts_generation_inputs` and use the host Go setup exported by setup-bazel.
Direct root Bun targets use the same preparation; they do not bypass the preload.
The source declarations, not a restored path-filter selector, determine reach.

Each job ends with ci-ok's report of its own result on a merge-group run.
