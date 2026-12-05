# Notes for the test-fixtures job

This note holds the comment that stood on the `test-fixtures` job of `.github/workflows/ci.yaml`,
in its own words.

## No build

The shared test fixtures package has no build: nothing imports it at run time, and its consumers
read its sources through the workspace.
