# ShellCheck

ShellCheck finds errors and style problems in shell scripts. The current error
gate takes version 0.11.0 from [`.github/ci-tools.yaml`](../../.github/ci-tools.yaml).

## When the Bazel list check is added

The check will run on each tracked path with `quality-class=shell` in
`.gitattributes`. It will follow sourced files and refuse errors even if they
appear in `baseline.json`. A script joins or leaves with the tracked file; do
not add a target for it. For a script with no extension, make sure its path
has the shell class.

Run `bazel run //lint/shellcheck:<name>.update`, using the `name` in
`targets.bzl`, to rewrite `baseline.json`. Review the diff after fixing a
finding or deleting a script.
