# Notes for the ci-images targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from ci-images.
A value's own arithmetic stays beside the value.

[Source context for “What the changes job copies, and why the order is the point” copied from ci.md](ci-job-changes.md#what-the-changes-job-copies-and-why-the-order-is-the-point)
[Source context for “Why only main publishes the browser image” copied from browser-image-publish.md](browser-image-publish.md#why-only-main-publishes-the-browser-image)

## What the changes job copies, and why the order is the point

`check_ci_images_package` runs from the checkout in `arm64-base`, which passes `--test_env=CI_BASE_SHA` only to that check.
The immutable commit is part of this target's native key, not a global environment input for unrelated targets.
The script invokes `edited-migrations-base.sh` in keyed mode with `--main-merge-base` at that same working path.
It fetches the declared commit and main as deep as their merge base needs and exports that merge base as `RECIPE_BASE`, without reading the event: the commit of main under a stacked pull request's branch, and the declared commit itself wherever that is a commit of main.
The [browser publication and pin procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image) defines rule 10's recipe comparison and retained-base-pin exception.
It also defines independent pinning and the stale-pin interval for requested package checks.

## Why only main publishes the browser image

Only the package check's `arm64-base` configuration forwards that SHA into its native key.
The check runs at the checkout and finds the merge base of that SHA with `main` with `.github/scripts/edited-migrations-base.sh --main-merge-base`, which fetches both histories as deep as that merge base needs; it passes that commit as `RECIPE_BASE`.
Where `CI_BASE_SHA` is a commit of `main`, as for a pull request into `main`, a merge group, a scheduled run or a dispatch with `migration-base`, that merge base is `CI_BASE_SHA` itself.
Main's queue squashes each pull request into a new commit, so each commit `main` gains is one no earlier base holds, and the key's SHA names one merge base however far `main` moves.
Its reads of the recipe and the pin use that commit, not a branch ref.
