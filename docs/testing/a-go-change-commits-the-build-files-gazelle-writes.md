# A Go change commits the build files Gazelle writes

Install Bazelisk as `bazel` first, as [Development prerequisites](../../README.md#development) describes.
A pull request that adds, moves, deletes or edits a Go file runs `bazel run //:gazelle` from the repository root and commits the `BUILD.bazel` files it writes.
Gazelle writes each Go package's `BUILD.bazel` from that package's Go files and their imports, and Bazel reads the package's sources and dependencies from that file alone, so a `BUILD.bazel` that lags its Go files names other sources than the change holds.
The root `BUILD.bazel`'s `gazelle:exclude` paths and doublestar globs are outside this check, including every descendant of an excluded directory.
An excluded-only Go change runs no Bazel; a mixed change or a move across the exclusion boundary checks only the covered packages.
The `lint` job refuses a pull request whose changed Go packages lack that output: on a pull request it runs Gazelle over the merge commit and fails when the `BUILD.bazel` of a package that holds a Go file the pull request adds, moves, deletes or edits is not the one Gazelle writes, or is missing.
It prints the difference and the command that fixes it.
It reads no other package's `BUILD.bazel`, so a package the pull request leaves alone fails nothing, however stale it is.
`.github/ci-notes/ci-job-lint.md` says how the check reads the change, under "The Gazelle check of a pull request's Go packages".

Tests that read files from another package need explicit `data` dependencies.
For one file, use that package's `exports_files` with visibility limited to the test's package.
Use a kept `filegroup` for a set of files.
Mark manually declared labels and declarations with `# keep` so Gazelle preserves them.
