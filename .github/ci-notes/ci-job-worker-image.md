# Notes for the worker-image job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `worker-image` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## worker_image: Every file packages/daemon/docker/worker.Dockerfile builds

Every file packages/daemon/docker/worker.Dockerfile builds from, for the worker-image
job (.github/workflows/worker-image.yaml, which the build reads too): the root
manifest, lockfile, patches and every workspace manifest the plugin-deps stage's frozen
install copies; the packages it copies whole (the daemon with the Dockerfile, the two
plugins and the workspace packages they inline, the Claude Code plugin, whose source
the plugin stage builds into the image's dist/ and legion/ with the .bun-version that
build is pinned to, the skills and the prepack that stages them); the Go workspace; packages/envoy, copied whole for its agent-secrets
binary but for packages/envoy/infra, which the .dockerignore drops, so each of its
top-level directories but infra is named; the scripts that write the image's
third-party notices; the Oh My Pi pin; and the context's .dockerignore. Then a `!`
pattern for each .dockerignore line that drops part of those packages, of
packages/envoy or of skills/, which the step's some-with-excludes reads as an
exclusion, so a pull request touching only files the build does not read builds no
image.
.github/scripts/check-image-trigger-paths.sh fails the build when this list misses a
file the image build reads, including a new top-level directory of packages/envoy, or
matches a file it does not read other than the two workflow files; it reads this
filter only as a flat list, so the one anchor it names is ci_router, which stands
for a single glob and leaves the list flat.

## worker_image: Changelog fragments, which worker_image's package patterns match and

Changelog fragments, which worker_image's package patterns (`'packages/daemon/**'` and the rest) match and no build reads: .dockerignore
leaves them out of the context, so a pull request that only writes a changelog entry
builds no worker image, and a fragment stays where it was written, so no pattern
here matches nothing.

## Why the worker-image job grants every scope the called workflow declares

GitHub refuses a run whose calling job grants less than the called workflow's jobs declare,
whatever their `if:`
(.github/ci-notes/release.md#why-the-worker-image-call-declares-every-scope-worker-imageyaml-names
says the same): its workflow-level block
(the build's packages: write, and the actions: read and checks: write of its ci-ok-report
step) and its `attest` job's id-token and attestations: write. A pull request run still skips
`attest` (its `if:` requires `github.event_name != 'pull_request'`), and, passing no
`attest_digest`, leaves it empty, so the build job runs.

