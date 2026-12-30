# A Go change commits the build files Gazelle writes

Install Bazelisk as `bazel` first, as [Development prerequisites](../../README.md#development) describes.
A pull request that adds, moves, deletes or edits a Go file runs `bazel run //:gazelle` from the repository root and commits the `BUILD.bazel` files it writes.
Gazelle writes each Go package's `BUILD.bazel` from that package's Go files and their imports, and Bazel reads the package's sources and dependencies from that file alone, so a `BUILD.bazel` that lags its Go files names other sources than the change holds.
The paths and doublestar globs a `BUILD.bazel`'s `gazelle:exclude` lines name, relative to that file's directory, are outside this check, including every descendant of an excluded directory.
A directive that concerns one package goes in that package's `BUILD.bazel`, so the root `BUILD.bazel` holds only the repository-wide ones.
The Bazel test `//:gazelle_test` runs Gazelle in diff mode over the whole tree, which is its data.
It fails on a generator error, a missing `BUILD.bazel`, or any difference from the files Gazelle writes, including in packages the change did not touch.
It prints the difference and the command that fixes it: `bazel run //:gazelle`.
The pull request's required check selects the Gazelle test for changes to `BUILD` or `BUILD.bazel`, to Go sources outside a package's `testdata` directory, to C and proto sources, to `go.mod`, `go.sum`, `.bzl` and module files and Gazelle's patch, and for a file added to or deleted from a Go directory.

A package whose Go files need a build tag set declares that tag in its own `BUILD.bazel`, as `# gazelle:build_tags <tag>`.
A file needs a tag set when its `//go:build` line names the tag without `!`, other than a platform's and the tags Gazelle always ignores (`race`, `cgo`, `purego`, `msan`); a tag named only with `!` needs no line.
The lines form one block right after the `load` statements, one tag per line in sorted order, so two changes that each add a tag to a package touch different lines.
A tag declared in a package holds for every package below it too.
rules_go compiles a tagged file only where its tag is set: by `.bazelrc`'s `--config=<tag>` for each tag a bazel test runs under; `.bazelrc` names the tags a go vet target or the host go sets instead.
Without the line Gazelle leaves the file out of the `srcs` it writes, so Bazel compiles it nowhere; a `go_test` with `glob_test_srcs = True` (`bazel/go/defs.bzl`) takes every `*_test.go` file of its folder, and rules_go still compiles it only where its tag is set.
`//:gazelle_test` checks the Go `BUILD.bazel` files and `bazel/test-inventory.sh` checks that the graph covers the test sources.

The derived vets of a module read their build-tag sets off these declarations and the files' own build constraints (`bazel/go/vet_tags_repository.bzl`), so a new tag edits no list the module shares.
The module is vetted under every tag its packages declare, and under a further set for each file no earlier set builds, such as one built only while a tag is off (`//go:build !testhooks`) or one that needs one tag on while another is off.
A tag whose files no vet compiles, such as one whose file builds only against a patched dependency, is named in `bazel/go/go_build_tags.py`'s `NOT_TAGS` and takes no set.
The reading follows one rule: it decides the tags the build settles — a platform, `cgo`, a `go1.<n>` against the pinned release, an architecture feature such as `amd64.v1` — and refuses any constraint that names a built-in it cannot decide, such as a `goexperiment.<name>`, by the words of the constraint rather than by what an evaluation of it reaches, so the branch that adds such a file fails rather than a later merge; the constraint is read where go/build reads it, after a licence block or other comments and before the package clause, and the directive is the comment whose text is exactly `go:build` followed by a space or the line's end, so a `//go:buildable` line is an ordinary comment.
`//packages/envoy:go_vet_linux_tag_sets` and the `go_vet_darwin_tag_sets` of each module check those sets with `go list`: they fail naming a file no set builds, and a tag the sets name that no build constraint does.

Tests that read files from another package need explicit `data` dependencies.
For one file, use that package's `exports_files` with visibility limited to the test's package.
The root package is the exception: it exports every file of its own to every package, so a test names a root file in its own `data` and edits no other `BUILD.bazel`.
Use a kept `filegroup` for a set of files.
Mark manually declared labels and declarations with `# keep` so Gazelle preserves them.
