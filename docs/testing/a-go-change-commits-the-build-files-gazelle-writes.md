# A Go change commits the build files Gazelle writes

Install Bazelisk as `bazel` first, as [Development prerequisites](../../README.md#development) describes.
A pull request that adds, moves, deletes or edits a Go file runs `bazel run //:gazelle` from the repository root and commits the `BUILD.bazel` files it writes.
Gazelle writes each Go package's `BUILD.bazel` from that package's Go files and their imports, and Bazel reads the package's sources and dependencies from that file alone, so a `BUILD.bazel` that lags its Go files names other sources than the change holds.
The root `BUILD.bazel`'s `gazelle:exclude` paths and doublestar globs are outside this check, including every descendant of an excluded directory.
The `lint / lint` job runs `bazel run --config=ci //:gazelle -- -mode=diff` over the whole tree in each merge group and on the daily run.
`lint / lint-fast` runs the same diff on a pull request, but only when the change touches a Go, `.bzl` or `BUILD`/`BUILD.bazel` file, so a pull request that changes one is caught by its own run.
It fails on a generator error, a missing `BUILD.bazel`, or any difference from the files Gazelle writes, including in packages the change did not touch.
It prints the difference and the command that fixes it: `bazel run //:gazelle`.
Run Gazelle before you push so your pull request's own run passes.
`.github/ci-notes/ci-job-lint.md` describes the check.

Tests that read files from another package need explicit `data` dependencies.
For one file, use that package's `exports_files` with visibility limited to the test's package.
Use a kept `filegroup` for a set of files.
Mark manually declared labels and declarations with `# keep` so Gazelle preserves them.
