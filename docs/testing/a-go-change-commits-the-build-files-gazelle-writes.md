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

A package whose Go files need a build tag set declares that tag in its own `BUILD.bazel`, as `# gazelle:build_tags <tag>`.
A file needs a tag set when its `//go:build` line names the tag without `!`, other than a platform's and the tags Gazelle always ignores (`race`, `cgo`, `purego`, `msan`); a tag named only with `!` needs no line.
The lines form one block right after the `load` statements, one tag per line in sorted order, so two changes that each add a tag to a package touch different lines.
A tag declared in a package holds for every package below it too.
rules_go compiles a tagged file only where its tag is set: by `.bazelrc`'s `--config=<tag>` for each tag a bazel test runs under; `.bazelrc` names the tags a go vet target or the host go sets instead.
Without the line Gazelle leaves the file out of every target's `srcs`, and which check notices depends on the file: for a file a `BUILD.bazel` already lists, `//:gazelle_test` fails; for a new `_test.go`, `bazel/test-inventory.sh` fails, since no test target holds it; for a new file that is not a test, no check fails, and Bazel compiles it nowhere.
Three tags stay undeclared on purpose: `capture` (`bazel/test-inventory.sh` says why), and `cipher_test_backoff` and `cipher_test_time_unit` (`packages/envoy/cmd/cipher/BUILD.bazel`).

Tests that read files from another package need explicit `data` dependencies.
For one file, use that package's `exports_files` with visibility limited to the test's package.
Use a kept `filegroup` for a set of files.
Mark manually declared labels and declarations with `# keep` so Gazelle preserves them.
