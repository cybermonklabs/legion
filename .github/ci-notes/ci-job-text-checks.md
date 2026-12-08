# Notes for the text-checks targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from text-checks.
A value's own arithmetic stays beside the value.

[Source context for “What the changes job does: the image copy and the shard plan” copied from ci.md](ci-job-envoy-go-build.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan)
[Source context for “What the changes job does: the image copy and the shard plan” copied from ci.md](ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan)
[Source context for “The commit a change is measured against” copied from ci.md](ci.md#the-commit-a-change-is-measured-against)
[Source context for “The quality report in the lint job” copied from ci.md](ci.md#the-quality-report-in-the-lint-job)
[Source context for “The checks whose subject is text: each module's internal/textcheck package, the Dispatch” copied from ci.md](ci.md#the-checks-whose-subject-is-text-each-modules-internaltextcheck-package-the-dispatch)
[Source context for “The shard, browser and lint jobs run the plan's entries” copied from ci.md](ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries)

## text-checks/capture-build

### What the changes job does: the image copy and the shard plan

The `x86-64-build` configuration compiles `//tools/bazelci/cmd/bazel-capture`, whose package has no
tests; the existing `//tools/...` test patterns hold the uploader, sweep, replay and recorder tests.
The capture workspaces under tools/bazelci/testdata stay fixtures, excluded from outer Bazel
traversal by `.bazelignore` and from Gazelle by the root BUILD file.

## text-checks/registry

### The shard, browser and lint jobs run the plan's entries

The move registry's test (`arm64-registry`) also fetches the commits from the base to the checked-out commit itself, with `.github/scripts/edited-migrations-base.sh --require-ancestor`, so a base that is no ancestor of that commit fails that test alone.

### The commit a change is measured against

The registry check alone also receives REGISTRY_MODE, computed before Bazel: `merged-range` for a
merge group and for a dispatch of main, `head` for every other run. Its Head and MergedRange operations stay unchanged.
Only that configuration also declares REGISTRY_HEAD_SHA, the plan's immutable Head. MergedRange
reads that commit, and Head mode must report that same head: two histories with the same final
tree can have different committed-move results, so the tree and base alone cannot key the check.

## text-checks/text-checks

### The quality report in the lint job

The tools module's unit tests run in the text-checks job and block like any test; the ones that
need a real linter skip there (no step sets QUALITY_REQUIRE_TOOLS), since the report's own run on
every pull request reads the real tools.

### The checks whose subject is text: each module's internal/textcheck package, the Dispatch

The checks whose subject is text: each module's `internal/textcheck` package, the Dispatch API's
static source checks, which read the module's own source, and the two pure pins of
`packages/daemon`'s supervise table. The pattern set also holds each test whose data is the whole
tree (`//:tree`) and that lint does not run itself, in a target apart from its package's other
tests, so a change anywhere runs those tests and not the rest of their package.

None of them opens
a database, starts a container or needs `bun install`; they run in the pattern set from
text-checks (configuration arm64-timeout-900), so in an arm64 shard entry, which starts the
Postgres and NATS services as every shard entry does. Those targets depend on the
trees they walk, so a change to a checked text reaches them, and every change reaches the
whole-tree tests.
