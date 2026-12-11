---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/pgvector-textsearch-image, bazel/ci_tools.bzl, BUILD.bazel]
---

## Registered CI image producers

`ci_images.py` registers each built Dockerfile's build workflow, helper, entry workflow, signer, recipe label and native platforms.
The browser uses `browser-image.yaml` for an uncredentialed build and probe.
Only `browser-image-publish.yaml`, on a push to main, publishes its exported OCI archive and attests its manifest digest.
The PostgreSQL main-only entry is `pgvector-textsearch-image-publish.yaml`.
It calls the PostgreSQL-only `ci-image-build.yaml`, which builds native amd64 and arm64 manifests, assembles their index, and attests that index.
The inline `ci.yaml#pgvector-textsearch-image` native matrix job uses `.github/actions/pgvector-textsearch-image` to build and probe without login, push or signing rights.
The action checks out the built head and always restores the run revision's `.github` for the job's final top-level ci-ok report.
`ci.yaml` runs only candidate routes for these images.
Its worker-image call and remote-cache OIDC grants remain separate and unchanged.

## Recipe inputs and signer identities

`recipe_inputs(dockerfile)` enumerates the context files, registered build workflow and helper.
`recipe_sha256` also hashes the Dockerfile's path and native platform list.
It does not hash the publisher entry or `ci_images.py` bytes.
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

## Publication and pin sequence

Merge the producer recipe change without changing existing pins.
Wait for both main-only publishers to succeed at the merge.
Run `mirror-ci-images.sh pin-built <registered-Dockerfile>` for each image from a main checkout with the published recipes.
The command verifies every native label and the immutable subject's exact registered main-only attestation before writing any file.
It updates only the selected manifest row and tracked regular UTF-8 consumers of that row's complete old digest.
Merge ONE combined pin-only pull request for both images.
Consumer package-attestation enforcement follows as a separate change, after that pin-only pull request merges.
`.github/ci-notes/ci.md` documents the commands and trust boundary.
