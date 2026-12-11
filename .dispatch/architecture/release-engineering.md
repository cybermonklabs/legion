---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/bazel-test, .github/actions/ci-unit-result, bazel, bazel/ci_tools.bzl, tools/bazelci/cmd/bazel-shards, tools/bazelci/configurations]
---

## Configured work and native evidence

`.github/ci/configurations.json` is the only target-membership catalog. Each row names the existing workflow, job, runner, literal matrix coordinates and deadline.
`bazel-shards plan` expands populations and freezes each source leg before graph reach or measured PR placement; withheld labels do not move into fast siblings.
The `configured-plan` artifact contains the immutable plan and digest-bound requested-label files. List-only and execution use the same plan digest.
Missing, malformed, wrong-head, wrong-run or missing-group manifests cannot become empty successful selections. Selected work requires its own terminal native evidence.
Merge groups, schedules and ordinary `workflow_dispatch` trains request the full eligible population. Comparison bases remain in plan metadata; native history readers retain their explicit base arguments.
The planner invokes the actual measured placement reader in `ci_ok_classes.pull_request_held_back`; it does not duplicate that policy.

A valid manifest and a passing planning verdict are different facts. A placement refusal publishes `selection_complete=true`, `placement_error` and `planner_failed=true`, with full/raw admission metadata and no fabricated held-work projection.
The `changes` job's `select` step uses `continue-on-error` to preserve work admission while retaining `steps.select.outcome == failure`; the unconditional `planner_failed` binding makes the current ci-ok fail even if every admitted job succeeds.
The native-ci-ok cutover must retain a required native planning failure, or equivalent native required failure, when it removes output-class accounting. A successful `changes` job under this arrangement is not a planning pass.
A query failure that prevents population enumeration publishes no complete manifest. Work actions never rebuild targets from workflow declarations.

## Browser selection and producers

`.github/workflows/ci.yaml` reads the configured planner's `dispatch_browser_pr` output to admit the pull-request browser lane.
Measured producer placement preserves fast siblings and the native ask-card execution.
Scheduled runs and ordinary dispatch trains retain their full eligible selection.

`.github/workflows/dispatch-browser.yaml` declares `dispatch-browser-pr/ask-card` against `//packages/dispatch:e2e_ask_card`.
The selected unit keeps its native `bun run e2e:ask-card:run` execution and failure artifacts.
The full lane's Chromium and iPhone shards cover those same four ask-card spec files instead of starting a second ask-card job.

The reusable workflow starts `binaries` for selected shard work, pull-request references, or full-lane alone work.
It starts `dashboard` for shard or embedder work, pull-request references or ask-card work, or full-lane alone, multiprocess, or visual work.
An empty `ci-ok-changes` input runs the producers and jobs required by the caller's lane, as the nightly workflow needs.

A references-only pull-request selection starts the shard job for its references step and starts `merge-references`.
It skips the normal shard browser step, normal shard artifacts, and normal report merge.
The normal `merge` job runs only for selected shard or full-lane alone work whose job was not skipped.
An ask-card, embedder, visual, or multiprocess failure still fails its caller even when normal report merging is skipped.

## CI image input closure

The router reads the configured planner's `browser_image` and `pgvector_textsearch_image` outputs before either caller starts `ci-image-build.yaml`'s native `prepare` job, keeping the two image closures isolated so an unrelated change starts neither build.
Both callers retain fail-open admission when `changes` fails and whole-job admission on every-job runs.
Direct dispatches of the reusable image workflow keep their existing build and publication rules.

Each image's targets are declared in `.github/ci/configurations.json`; `prepare.env` identifies their source groups without repeating target membership.
The image targets model the Dockerfile and its reads.
The step targets also hold the complete build contexts hashed by `.github/scripts/ci_images.py`: `//:github_docker` for the browser image and `//:github_pgvector_textsearch` for the pgvector-textsearch image.
A new or edited file anywhere inside one context therefore selects that image without selecting the other.
Both step targets include `.github/workflows/ci-image-build.yaml`, `.github/ci-images.yaml`, `.github/scripts/ci_images.py`, and the install-crane and ci-ok-report actions.
The shared setup files select both images, while each image's Dockerfile and context remain isolated from the other image.
Browser suites still use pinned image digests and do not wait for these image builds.

`ci-ok` accepts an unselected caller's skip.
A selected caller must succeed; a skipped, failed, cancelled, or absent selected job, or a failed selector, still fails the verdict.
