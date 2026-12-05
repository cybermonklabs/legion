# Notes for the ci-ok job

This note holds the comments that stood on the `ci-ok` job of `.github/workflows/ci.yaml`, each in
its own words, in the order they stood there.

## The runner

arm64, as .github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64 says.

## The job's timeout

The verdict step's 10 and the hold step's 175 (the reconcile step's 10 runs only when the hold
does not), with four over for the checkout, the two refusals and the classes' read.
