# A Go change commits the build files Gazelle writes

Install Bazelisk as `bazel` first, as [Development prerequisites](../../README.md#development) describes.
A pull request that adds, moves, deletes or edits a Go file runs `bazel run //:gazelle` from the repository root and commits the `BUILD.bazel` files it writes.
Gazelle writes each Go package's `BUILD.bazel` from that package's Go files and their imports, and Bazel reads the package's sources and dependencies from that file alone, so a `BUILD.bazel` that lags its Go files names other sources than the change holds.
The root `BUILD.bazel`'s `gazelle:exclude` paths and doublestar globs are outside this check, including every descendant of an excluded directory.
The Bazel test `//:gazelle_test` runs Gazelle in diff mode over the whole tree, which is its data, so a test leg of CI runs it on every pull request and merge group.
It fails on a generator error, a missing `BUILD.bazel`, or any difference from the files Gazelle writes, including in packages the change did not touch.
It prints the difference and the command that fixes it: `bazel run //:gazelle`.
Run Gazelle before you push so your pull request's own run passes.
`.github/ci-notes/ci-job-lint.md`, "The full-tree Gazelle check", describes the check.

A package whose Go files carry a build tag other than a platform's declares that tag in its own `BUILD.bazel`, as `# gazelle:build_tags <tag>`, one line per tag above the rules.
Without it Gazelle leaves each file of that tag out of its target's `srcs`, and `//:gazelle_test` fails.

Tests that read files from another package need explicit `data` dependencies.
For one file, use that package's `exports_files` with visibility limited to the test's package.
Use a kept `filegroup` for a set of files.
Mark manually declared labels and declarations with `# keep` so Gazelle preserves them.
