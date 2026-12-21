// shfmt, the shell parser of scripts/e2e/lib/source-scan.ts: a test runs //bazel/tools:shfmt (the
// shfmt tool of bazel/tools/defs.bzl, SOURCE_SCAN_SHFMT), built from this module's pin with the
// modules bazel/go/module_proxy.bzl's tree of these two files holds (bazel/go/module_command.bzl),
// in place of the release the scan fetches outside Bazel, the shfmt rows of .github/ci-tools.yaml.
// The scan refuses a binary of another release than those rows pin, so raise the three together.
// Written by go get -tool and go mod tidy; raise the release with the same two commands.
module legion.invalid/shfmt-v3.14.1

go 1.27.3

tool mvdan.cc/sh/v3/cmd/shfmt

require (
	github.com/google/renameio/v2 v2.0.2 // indirect
	github.com/rogpeppe/go-internal v1.15.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/term v0.45.0 // indirect
	mvdan.cc/editorconfig v0.3.0 // indirect
	mvdan.cc/sh/v3 v3.14.1 // indirect
)
