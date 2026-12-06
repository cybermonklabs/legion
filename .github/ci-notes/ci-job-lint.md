# Notes for the lint job

This note holds the comment that stood on the `lint` job of `.github/workflows/ci.yaml`, in its
own words.

## When it runs

Reads the whole tree, so it runs on every non-draft run, also when `changes` failed; on a
dispatch only after `changes` succeeded, and on a request only when it names lint.
