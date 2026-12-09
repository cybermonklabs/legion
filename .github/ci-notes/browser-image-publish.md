# Notes for the browser image publisher

The derivations of `.github/workflows/browser-image-publish.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds what its key or its job rests on.
In the text here, "this workflow" refers to `.github/workflows/browser-image-publish.yaml`.

## Why only main publishes the browser image

Browser targets that can launch WebKit or Firefox use this image through `.github/scripts/dispatch-browser-target.sh`.
That script pins the digest of the `built:` row in `.github/ci-images.yaml`.
Pull requests and merge groups request the existing `//:browser_image` Bazel target.
It builds, labels and loads a local candidate, then runs `.github/scripts/browser-image.sh`'s shared probe.
The probe starts PostgreSQL as UID 1001, loads vector, stops PostgreSQL, runs `weed version` and checks browser directories.
It uses `--ipc=host --init` and does not launch Chromium, Firefox or WebKit.
Native input-keyed reuse decides whether the target executes.
No registry label skips a build.
Its data include the Docker context, build workflow, hash module, helper, pinned archives, PGDG key and input-staging command.
The recipe hash includes the helper, tools/go.mod and every non-test Go file of browser-inputs and its imported pins package.
It also includes the pgdg-key row of ci-tools.yaml, but no unrelated row or moving output pin from ci-images.yaml.
Adding or renaming a preparation Go source changes the hash as well as editing its bytes.
The native target and publisher read the same hash function and label the candidate with its result.
The main-only publisher uses the reusable `browser-image.yaml` build and the same loaded-image probe.
Only that publisher requests an OCI archive.
Candidates push nothing and export no large archive.
The reusable build and its caller grant only `contents: read`.
The workflow check enforces that ceiling on the build and every caller.
The separate push and attestation jobs hold publication rights and use `cache-mode: none`.

The original Debian archives are pinned by filename, size and SHA-256 in `.github/docker/browser-packages.lock.json`.
Bazel fetches them and the pinned PGDG key before the image target executes.
The native helper verifies and dereferences those runfiles into a real-file context.
The reusable workflow runs `browser-inputs prepare` before its timed Build step.
Four workers download the inputs, with at most three retries for transport errors, HTTP 429 and HTTP 5xx.
Requests have a 20-second limit, each file has a one-minute deadline and preparation has a 150-second overall deadline.
Size or digest mismatches permit neither retries nor URL fallback.
Both modes reject stale files in the output archive directory and write the manifest in lock order.
Both modes name archives in `debs/` and `build-debs/` as `<zero-based lock index>-<SHA-256>.deb`.
Apt's local file-URI decoding therefore cannot reinterpret URI escapes in a locked source filename.
The index keeps distinct lock entries separate even when they have identical archive bytes.
Staging writes directly to these names; the lock metadata, download URLs, Bazel source filenames and original archive bytes stay unchanged.
The package-lock test holds the recorded base image to the Dockerfile's final `FROM`.
Both builds pass the prepared directory as the named context `browser_inputs`.
The Dockerfile verifies the checksums and exact archive set before installing offline with maintainer scripts enabled and `--network=none`.
The `textsearch-build` stage also consumes `build_packages`, `server_dev_package` and `source_archives` from that lock.
Preparation stages compiler packages into `build-debs/` under the same Apt-safe naming rule.
It preserves locked filenames in `headers-deb/` and `sources/`, which `dpkg-deb` and tar read by plain path.
`build-manifest.sha256` records their checksums.
Both Docker installation stages run with `--network=none` and the same declared `browser_inputs` mount.
Only the build stage installs `build-debs/*.deb`.
It extracts the PostgreSQL 18 server-development archive with `dpkg-deb --extract`, never installs that archive, and builds the pinned pg_textsearch 1.5.1 source with `with_llvm=no` and the extracted server headers.
This avoids Clang and LLVM dependencies.
The final stage installs only `debs/*.deb`, copies the extension library, control and SQL files and license, and preloads pg_textsearch in every cluster's sample configuration.
Its boot probe checks version 1.5.1, the preload setting and `create extension pg_textsearch`.
Apt must execute its local `file:` acquisitions before dpkg receives the archive paths.
Do not add `--no-download`: Apt 2.8.3 discards those queued acquisitions and leaves relative cache filenames.
The empty source configuration, empty lists directory and `--network=none` prevent network fetches.
The Dockerfile uses the pinned BuildKit image's bundled frontend, without an external syntax image.
Non-amd64 Bazel hosts receive an empty archive repository instead of fetching the amd64 closure.
The native target keeps its 300-second limit; the reusable Build step keeps three minutes and its job keeps ten.
The setup and preparation steps have two- and three-minute caps.
Preparation's 150-second deadline leaves the rest of its step for Go compilation.
The ten-minute job cap includes those steps, checkout, Buildx, probe and artifact handover; step limits are failure bounds, not additive reservations.

The image-gate harness runs the real browser-inputs binary against one locally created archive and key, with Docker replaced by its lifecycle stand-in.
Its binary-only tool binding fetches none of the image's pinned archives or key.
Outside Bazel, set BROWSER_INPUTS to the absolute path of a compiled tools/bazelci/cmd/browser-inputs executable before running `bash .github/scripts/check-ci-images.test.sh`.

After a recipe change merges, this workflow builds that recipe on `main`, publishes the image and
attests it on `refs/heads/main`.
The pin moves in a later pull request:
`.github/scripts/mirror-ci-images.sh pin-built .github/docker/browser.Dockerfile` reads the image
this workflow pushed for the tree's recipe, refuses it unless its label carries that recipe and
GitHub verifies an attestation of this workflow on `refs/heads/main` for its digest, and then moves
the row and every matching pin under `.github`, including the shell-script consumer, onto it.

`main` holds a recipe ahead of its pin until the independent pin update merges.
Rule 10 compares the current recipe with the recipe of the merge base of the run's base with `main`, under that commit's own hash rule.
The change that reaches `main` is the whole stack:
a pull request stacked on another's branch has that branch's head as its base, which already holds the stack's recipe edit, and that edit reaches `main` with the stack.
The run chooses `CI_BASE_SHA` once in `changes`, preserving main underneath the whole merge group.
Only the package check's `arm64-base` configuration forwards that SHA into its native key.
The check runs at the checkout and finds the merge base of that SHA with `main` with `.github/scripts/edited-migrations-base.sh --main-merge-base`, which fetches both histories as deep as that merge base needs; it passes that commit as `RECIPE_BASE`.
Where `CI_BASE_SHA` is a commit of `main`, as for a pull request into `main`, a merge group, a scheduled run or a dispatch with `migration-base`, that merge base is `CI_BASE_SHA` itself.
Main's queue squashes each pull request into a new commit, so each commit `main` gains is one no earlier base holds, and the key's SHA names one merge base however far `main` moves.
Its reads of the recipe and the pin use that commit, not a branch ref.
It extracts the base's context, workflow, hash module, helper and preparation paths when present.
Older rules run without a helper or preparation files.
A base rule that requires a missing input fails.
A current recipe label passes.
A stale label qualifies only when readable and nonempty, the recipe changes, and the row retains the single valid base digest.
Missing labels, unreadable bases or pins, unchanged recipes and replacement or rollback digests do not qualify.
Retaining a base pin proves no new publication.
Package mode does not verify provenance.
Every requested package check without a recipe delta refuses a stale pin until the trusted update merges.

The daily CI run requests this check without cache reuse.
If its commit and first parent hold the new recipe but the pin still names the old image, the check fails.
The daily run posts only its own `ci-ok` result.
Each requested pull-request or merge-group package check with an unchanged recipe can also fail until the pin update merges.
Merge the reviewed pin update to end this interval.

A pull request runs its own workflow files, so those files do not enforce this policy against an unreviewed change.

## Verify a browser pin before approving

Use a trusted checkout of `main`, not the pull request's checkout.
Set `head` to the full commit SHA under review.
Fetch that exact commit, then read its proposed row as data:

```sh
head='<full reviewed head SHA>'
git fetch --no-tags origin "$head"
git show "$head:.github/ci-images.yaml"
```

Set `digest` to the complete `sha256:…` value in the row for `.github/docker/browser.Dockerfile`.
Verify it from the same trusted checkout:

```sh
gh attestation verify "oci://ghcr.io/cybermonklabs/legion/ci@$digest" \
  --repo cybermonklabs/legion \
  --cert-identity 'https://github.com/cybermonklabs/legion/.github/workflows/browser-image-publish.yaml@refs/heads/main' \
  --source-ref refs/heads/main \
  --deny-self-hosted-runners
```

Approve the pin only if this command verifies the exact proposed digest.
Do not run scripts or import modules from the change under review to obtain this verdict.

The image gate's package mode checks the recipe label, not provenance.
The router's `changes` job also holds package write access to copy upstream images and tool assets.
The attestation distinguishes the browser image built on `main` from other images in the package.

## Why the build hands over an archive, and the push runs skopeo

The push job holds `packages: write` and runs no code of the pull request's or of a dependency's:
no checkout, no script, only the pinned actions that fetch the artifact and log in, and
[skopeo](https://github.com/containers/skopeo), which GitHub's ubuntu-24.04 runner image carries
(1.13.3 in its [image list](https://raw.githubusercontent.com/actions/runner-images/main/images/ubuntu/Ubuntu2404-Readme.md)).
crane would need `./.github/actions/install-crane`, which
`.github/scripts/check-release-credentials.sh` counts as dependency code.

The build exports the image as an OCI archive whose `index.json` names one manifest, the image's.
`skopeo copy --preserve-digests` pushes that manifest's bytes unchanged, so the digest the registry serves is the digest the build recorded;
the push reads the served manifest back and fails by name when its sha256 differs.
Measured with this repository's BuildKit copy and skopeo 1.13.3 against a local registry:
the digest `index.json` named and the digest the registry served were the same string.

The push writes two tags: the row tag `.github/scripts/ci_images.py#row_tag` gives that digest
(a tag keeps a manifest from being a package version nothing names, which a retention policy may
remove), and the tag `.github/scripts/ci_images.py#recipe_tag` gives the recipe, which names
main's image of one recipe so the pin tool finds it from the tree alone.

## Why each main commit publishes its own image

The concurrency group is keyed on the commit, with `cancel-in-progress: false`:
a run that publishes per commit on main is never cancelled, so every recipe main merges gets its image, and two pushes that change the recipe in quick succession each publish the image of their own recipe.
The default queue replaces a waiting run of the same group, and no other run shares a commit's group.

If a temporary mirror failure stops publication, recover the original publisher run after the mirror recovers.
While its one-day OCI artifact remains available, rerun only the failed jobs.
After that artifact expires, rerun **all jobs** of the original run to rebuild its original commit before push and attestation.
A push to `main` that does not match the publisher's path filter does not restart that run.

## Why the attestation is made here

The `attest` job is a job of this workflow, not of the build it calls:
the Sigstore certificate of an attestation names the workflow file whose job made it and the ref the run carried, so its identity is `https://github.com/<repository>/.github/workflows/browser-image-publish.yaml@refs/heads/main`.
That is the identity the pin tool asks `gh attestation verify` for, with `--source-ref
refs/heads/main` and `--deny-self-hosted-runners`.
The job holds `id-token: write` and `attestations: write`, runs only `actions/attest-build-provenance`, and attests the digest the build recorded and the push checked.
