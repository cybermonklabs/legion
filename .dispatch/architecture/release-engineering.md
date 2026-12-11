---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, bazel/ci_tools.bzl, BUILD.bazel]
---

## Registered CI image producers

`ci_images.py` registers each built Dockerfile's build workflow, helper, entry workflow, signer, recipe label and native platforms.
Both image candidates use `browser-image.yaml`, with literal Dockerfile, context, native-platform JSON and caller job ID inputs.
Literal platform lists let the selector resolve native runner shapes statically.
The prepare row process requires the selected image's registered list before exposing metadata.
Only `browser-image-publish.yaml`, on a push to main, publishes its exported OCI archive and attests its manifest digest.
The PostgreSQL main-only entry is `pgvector-textsearch-image-publish.yaml`.
It calls the PostgreSQL-only `ci-image-build.yaml`, which builds native amd64 and arm64 manifests, assembles their index, and attests that index.
Each candidate invocation builds and probes only the selected image without login, push or signing rights.
The shared workflow runs the browser on native amd64 and PostgreSQL on native amd64 and arm64.
Its prepare job and every build leg restore the run revision's `.github` before reporting ci-ok under the caller's job ID, including after failure.
Only the browser invocation accepts OCI export for its main-only publisher.
`ci.yaml` runs only candidate routes for these images.
Its worker-image call and remote-cache OIDC grants remain separate and unchanged.

## Recipe inputs and signer identities

`recipe_inputs(dockerfile)` enumerates the context files, registered build workflow and helper.
`recipe_sha256` also hashes the Dockerfile's path and native platform list.
It does not hash the publisher entry or `ci_images.py` bytes.
The shared candidate workflow remains a registered browser recipe input.
An edit to its PostgreSQL candidate code therefore changes the browser recipe hash too, without adding the PostgreSQL context or probe to the browser recipe.
The PostgreSQL registration still hashes `ci-image-build.yaml` and its probe, not the shared candidate workflow.
`publisher_identity` fixes the registered signer's certificate identity at `refs/heads/main`.
`attestation_verify_args` binds verification to that identity, repository, source ref and a GitHub-hosted runner.
Neither a candidate label nor a mutable recipe tag chooses the trusted signer.

## Recipe changes and immutable base pins

Rule 10 reads every native platform's own recipe label.
A recipe-changing head may retain only its immutable base's pinned digest while it waits for main publication.
Every native platform must then carry exactly the base recipe hash, computed by the base's own implementation over its own files.
An unedited recipe, substituted digest, stale label or unreadable child cannot use this exception.
The ci-images job selects and fetches the base with `edited-migrations-base.sh`.
It passes the same resolved SHA as `CI_BASE_SHA` and `RECIPE_BASE` through Bazel's `--test_env=CI_BASE_SHA` and `--test_env=RECIPE_BASE`.
Bazel keys both values, and rule 10 reads `RECIPE_BASE`.
The package check runs in the checkout outside the sandbox so it can read the base Git objects.

## Publication and pins

`pin-built` verifies every native label and the immutable subject's exact registered main-only attestation before writing any file.
It updates only the selected manifest row and tracked regular UTF-8 consumers of that row's complete old digest.
`.github/ci-notes/ci.md`, "Publishing and pinning registered CI images", is the canonical procedure for first publication and existing-row moves.
It covers per-image publication and attestation, the combined pin-only pull request when both recipes change, and the separate later consumer package-attestation enforcement.

## Browser selection and producers

`.github/workflows/ci.yaml` reads the existing Bazel selector's `dispatch_browser_pr` output to admit the pull-request browser lane.
The full `dispatch-browser` lane replaces it when that lane is selected on the same pull-request head.
Scheduled and explicit every-job runs retain their whole-job selection.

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

The router's `browser_image` and `pgvector_textsearch_image` outputs read the existing Bazel selector's corresponding outputs, with `steps.scope.outputs.every_job` selecting both whole jobs.
Both callers start `browser-image.yaml` with their own literal image paths and job IDs.
Both callers retain fail-open admission when `changes` fails and whole-job admission on every-job runs.
CI candidates do not publish; only the registered per-image main-only entries start publication.

Each image has its own image target and `//.github/ci/jobs:<job>_steps` target.
The shared native build job declares the static `browser-image/browser-image` and `pgvector-textsearch-image/pgvector-textsearch-image` Bazel units against those targets.
The image targets name their Dockerfiles.
The step targets also hold the complete build contexts hashed by `.github/scripts/ci_images.py`: `//:github_docker` for the browser image and `//:github_pgvector_textsearch` for the pgvector-textsearch image.
A new or edited file anywhere inside one context changes that image's Bazel input closure without adding files from the other context.
The browser step target includes its registered `browser-image.yaml` recipe workflow, `browser-image-publish.yaml` entry and `browser-image.sh` helper.
The PostgreSQL step target includes the shared `browser-image.yaml` candidate workflow, its own probe, registered `ci-image-build.yaml` recipe workflow and `pgvector-textsearch-image-publish.yaml` entry.
Both step targets include `.github/ci-images.yaml`, `.github/scripts/ci_images.py` and the ci-ok-report action.
These shared files are inputs to both images' step targets, while each image's context remains separate.
The step-file reader restricts each literal caller to its own Dockerfile registration and skips only an exact caller-input comparison that is provably false.
Known string comparisons are case-insensitive.
Unresolved inputs and unknown or compound conditions retain every applicable file, and required-file coverage remains strict.
Browser suites still use pinned image digests and do not wait for these image builds.

`ci-ok` accepts an unselected caller's skip.
A selected caller must succeed; a skipped, failed, cancelled, or absent selected job, or a failed selector, still fails the verdict.
