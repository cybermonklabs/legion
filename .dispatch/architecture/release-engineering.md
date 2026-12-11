---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/dispatch-browser-builds, .github/actions/dispatch-browser-report, bazel/ci_tools.bzl]
---

The browser suite's `binaries` and `dashboard` jobs build the head server and dashboard once.
Its six consumer jobs start independently, complete their own setup, then run `wait-in-place.sh` on their own runners.
The wait fails on producer failure, cancellation or a needed skipped output, and selects only unexpired artifacts created at or after that producer's start.
All downloads use the selected artifact id, including a successful build carried from an earlier attempt.
The shared placement action supplies `connections.txt` and prints and exports the prebuilt server path.
The full multiprocess lane alone prepares the previous release's build.
The PR caller can borrow the full caller's builds if both ever run together; report artifacts and test identities stay separate.

Shard and alone legs decide their own required result.
After their uploads, each checks this attempt's blob and count, and shards also check their row-list artifact.
A shard leg runs those checks only when its caller selected shard work, not for a references-only selection.
Each available complete set of owed shard lists is compared for missing, repeated and unexpected row identities.
Every required subjob retains the caller's final ci-ok report step.
The three CI report jobs and the nightly report job merge and publish reports separately; CI's report jobs are exempt and outside `ci-ok.needs`.
Their shared action pre-reads `jobs.json`, which readings one and three share; readings two and four read the merged report.
Reference reports read the PR caller's jobs with a distinct artifact prefix.

## Browser selection and producers

`.github/workflows/ci.yaml` reads the existing Bazel selector's `dispatch_browser_pr` output to admit the pull-request browser lane.
The full `dispatch-browser` lane replaces it when that lane is selected on the same pull-request head.
Scheduled and explicit every-job runs retain their whole-job selection.

`.github/workflows/dispatch-browser.yaml` declares `dispatch-browser-pr/ask-card` against `//packages/dispatch:e2e_ask_card`.
The selected unit keeps its native `bun run e2e:ask-card:run` execution and failure artifacts.
The full lane's Chromium and iPhone shards cover those same four ask-card spec files instead of starting a second ask-card job.

Unless `build-job` names another caller's builds, the reusable workflow starts `binaries` and `dashboard` for the same selection, because every consumer job waits on both builds.
That selection is shard or embedder work, pull-request references or ask-card work, or full-lane alone, multiprocess, or visual work.
An empty `ci-ok-changes` input runs the producers and jobs required by the caller's lane, as the nightly workflow needs.

A references-only pull-request selection starts the shard job for its references step, and `dispatch-references-report` publishes that report.
It skips the normal shard browser step, the shard artifacts, the shard leg checks and `dispatch-browser-pr-report`.
`dispatch-browser-report` runs only for the full caller's selected shard or alone work, and `dispatch-browser-pr-report` only for the pull-request caller's selected shard work.
An ask-card, embedder, visual, or multiprocess failure still fails its caller even when no report job runs.

## CI image input closure

The router reads the existing selector's `browser_image` and `pgvector_textsearch_image` outputs before either caller starts `ci-image-build.yaml`'s `prepare` job.
Both callers retain fail-open admission when `changes` fails and whole-job admission on every-job runs.
Direct dispatches of the reusable image workflow keep their existing build and publication rules.

Each image declares its own image target and `//.github/ci/jobs:<job>_steps` target in `prepare.env`.
The image targets model the Dockerfile and its reads.
The step targets also hold the complete build contexts hashed by `.github/scripts/ci_images.py`: `//:github_docker` for the browser image and `//:github_pgvector_textsearch` for the pgvector-textsearch image.
A new or edited file anywhere inside one context therefore selects that image without selecting the other.
Both step targets include `.github/workflows/ci-image-build.yaml`, `.github/ci-images.yaml`, `.github/scripts/ci_images.py`, and the install-crane and ci-ok-report actions.
The shared setup files select both images, while each image's Dockerfile and context remain isolated from the other image.
Browser suites still use pinned image digests and do not wait for these image builds.

`ci-ok` accepts an unselected caller's skip.
A selected caller must succeed; a skipped, failed, cancelled, or absent selected job, or a failed selector, still fails the verdict.
