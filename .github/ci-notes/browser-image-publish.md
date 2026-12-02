# Notes for the browser image publisher

The derivations of `.github/workflows/browser-image-publish.yaml`, which points into this file.
Each `# why:` line of that workflow names the section below that holds what its key or its job
rests on. In the text here, "this workflow" refers to `.github/workflows/browser-image-publish.yaml`.

## Why only main publishes the browser image

The browser image is the container every job of `.github/workflows/dispatch-browser.yaml` that can
launch WebKit or Firefox runs in, pinned by digest in a `built:` row of `.github/ci-images.yaml`.
Until this workflow, the pull request that changed the image's recipe pushed the image from its own
run, with a token that could write the package, and a later pull request pinned that digest. A pull
request runs its own head's copy of every workflow, so whatever it pushed was built by code no
reviewer had to approve first.

Now a pull request's run and a merge group's run build the image and probe it, and push nothing
(`.github/workflows/browser-image.yaml`). After the change merges, this workflow runs on the push to
main, builds the same recipe again with that same file, pushes the image and attests it as built
by this workflow on `refs/heads/main`. The pin moves in a later pull request:
`.github/scripts/mirror-ci-images.sh pin-built .github/docker/browser.Dockerfile` reads the image
this workflow pushed for the tree's recipe, refuses it unless its label carries that recipe and
GitHub verifies an attestation of this workflow on `refs/heads/main` for its digest, and then moves
the row and every `container:` pin onto it.

So `main` holds a recipe ahead of its pin from the merge that changes the recipe until the pull
request that pins it merges. Rule 10 of `.github/scripts/check-ci-images.sh` allows that only to the
change that edits the recipe, and refuses every other change the ci-images job reads meanwhile,
naming the pin tool. The ci-images job tells the two apart by hashing the recipe as the commit the
change lands onto holds it (`.github/scripts/edited-migrations-base.sh` picks that commit), with
that commit's own copy of the hash rule, and as the change's tree holds it: the change edits the
recipe only where the two hashes differ, so a change to the hash rule edits it too.

The daily CI run selects this check regardless of changed paths. If its commit and first
parent both hold the new recipe but the pin still names the old image, the check fails.
The daily run's own `ci-ok` fails on that main commit.
The merge group's own `ci-ok` job and pull requests' checks do not change.
Merge the reviewed pin update to end this interval.

Removing the write scope from the reviewed workflows stops an honest mistake, not a hostile pull
request: `pull_request` runs the pull request's own workflow files, and this repository takes no
fork pull requests, so a same-repository pull request can still grant its own run a package write.

What does not hold yet, and what to do meanwhile (dispatch://INFRA-6456 tracks both):

- No CI gate checks where a pinned image came from. The image gate's package mode reads only the
  image's label, which whoever built the image wrote. The attestation is checked only where a person
  runs `pin-built`, so a reviewer of a pull request that moves the browser image's pin runs
  `pin-built` again on a checkout of that pull request before approving, and approves only where it
  verifies the attestation and changes no file (it prints `the row already pins …`).
- Pull-request runs still write this same package: ci.yaml's ci-images job holds `packages: write`
  on every pull request, to copy third-party images and tool assets. So a pull request can still
  push an image there whose label carries the tree's recipe, and only the attestation tells it from
  main's.

## Why the build hands over an archive, and the push runs skopeo

The push job holds `packages: write` and runs no code of the pull request's or of a dependency's:
no checkout, no script, only the pinned actions that fetch the artifact and log in, and
[skopeo](https://github.com/containers/skopeo), which GitHub's ubuntu-24.04 runner image carries
(1.13.3 in its [image list](https://raw.githubusercontent.com/actions/runner-images/main/images/ubuntu/Ubuntu2404-Readme.md)).
crane would need `./.github/actions/install-crane`, which
`.github/scripts/check-release-credentials.sh` counts as dependency code.

The build exports the image as an OCI archive whose `index.json` names one manifest, the image's.
`skopeo copy --preserve-digests` pushes that manifest's bytes unchanged, so the digest the registry
serves is the digest the build recorded; the push reads the served manifest back and fails by name
when its sha256 differs. Measured with this repository's BuildKit copy and skopeo 1.13.3 against a
local registry: the digest `index.json` named and the digest the registry served were the same
string.

The push writes two tags: the row tag `.github/scripts/ci_images.py#row_tag` gives that digest
(a tag keeps a manifest from being a package version nothing names, which a retention policy may
remove), and the tag `.github/scripts/ci_images.py#recipe_tag` gives the recipe, which names
main's image of one recipe so the pin tool finds it from the tree alone.

## Why each main commit publishes its own image

The concurrency group is keyed on the commit, with `cancel-in-progress: false`: a run that publishes
per commit on main is never cancelled, so every recipe main merges gets its image, and two pushes
that change the recipe in quick succession each publish the image of their own recipe. The default
queue replaces a waiting run of the same group, and no other run shares a commit's group.

## Why the attestation is made here

The `attest` job is a job of this workflow, not of the build it calls: the Sigstore certificate of
an attestation names the workflow file whose job made it and the ref the run carried, so its
identity is `https://github.com/<repository>/.github/workflows/browser-image-publish.yaml@refs/heads/main`.
That is the identity the pin tool asks `gh attestation verify` for, with `--source-ref
refs/heads/main` and `--deny-self-hosted-runners`. The job holds `id-token: write` and
`attestations: write`, runs only `actions/attest-build-provenance`, and attests the digest the build
recorded and the push checked.
