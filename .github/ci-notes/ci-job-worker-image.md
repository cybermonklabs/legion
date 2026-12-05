# Notes for the worker-image job

This note holds the comment that stood on the `worker-image` job of `.github/workflows/ci.yaml`,
in its own words.

## What it builds

The worker image's pull-request build: worker-image.yaml builds the head and publishes its sha-
tag only. Main's image builds are release.yaml's call of the same workflow.
