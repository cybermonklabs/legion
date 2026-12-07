# Notes for the ci-images targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from ci-images.
A value's own arithmetic stays beside the value.

[Source context for “What the changes job copies, and why the order is the point” copied from ci.md](ci-job-changes.md#what-the-changes-job-copies-and-why-the-order-is-the-point)

## What the changes job copies, and why the order is the point

`check_ci_images_package` runs from the checkout in `arm64-base`, which passes `--test_env=CI_BASE_SHA` only to that check.
The immutable commit is part of this target's native key, not a global environment input for unrelated targets.
The script invokes `edited-migrations-base.sh` in keyed mode at that same working path.
It fetches the declared object when absent and exports it as `RECIPE_BASE`, without reading the event or choosing another base.
The [browser publication and pin procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image) defines rule 10's recipe comparison and retained-base-pin exception.
It also defines independent pinning and the stale-pin interval for requested package checks.
