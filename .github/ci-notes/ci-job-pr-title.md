# Notes for the pr-title job

This note holds the comments that stood on the `pr-title` job of `.github/workflows/ci.yaml`, each
in its own words.

## The runner

arm64, as .github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64 says.

## The check step

pr-title-check.sh checks the text of every pull request the run lands: on a merge group the
entries ahead of the group's own among them, which merge-group-entries.sh lists with the
base script's fetch bounded by `.github/scripts/merge-group-entries.sh#base_seconds`, as the
changes job's base step is bounded. The step fails when any fails.
