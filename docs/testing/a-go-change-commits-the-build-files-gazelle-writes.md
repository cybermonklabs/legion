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

A `BUILD.bazel` that Gazelle writes can name an external Go repository that the root `MODULE.bazel` does not expose.
Run `bazel mod tidy` from the repository root to expose it.
Commit the `MODULE.bazel` and any `MODULE.bazel.lock` changes it writes.
This also applies to dependencies already declared in `go.mod`.
The `go_deps` extension reads the Go workspace's dependencies, but the root module can use each external repository only after `use_repo` exposes it.
`bazel mod tidy` changes which repositories Bazel exposes, not the dependency version declared in `go.mod`.

After Gazelle adds, moves or removes a Bazel package, run `bazel/tree-aggregates.sh` from the repository root.
Commit the `BUILD.bazel` files the writer changes.
A Bazel glob stops at each subpackage, so a new package boundary removes its files from ancestor globs until the aggregate lists include that package.
The writer updates the `tree`, `context_tree`, `go_tree` and `go_tree_srcs` lists.
`bazel/tree-aggregates.sh --check` checks those lists and writes no file.
Commit the complete output of `bazel run //:gazelle`, `bazel mod tidy` and `bazel/tree-aggregates.sh`.
Do not keep only the `BUILD.bazel` files of changed Go packages.

Files a test reads outside its package come from its `data`, through the owning package's exports or an existing filegroup.
Gazelle can reach a fixed point without those runtime inputs.
A Bazel test executes with its declared runfiles, unlike a plain `go test` that reads the checkout.
