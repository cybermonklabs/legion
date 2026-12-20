// go-licenses, with which scripts/go-third-party-notices.sh writes the Go programs' third-party
// notices: a test runs //bazel/tools:go-licenses (the go_licenses tool of bazel/tools/defs.bzl,
// GO_LICENSES), built from this module's pin with the modules bazel/go/module_proxy.bzl's tree of
// these two files holds (bazel/go/module_command.bzl), in place of the script's own
// `go install github.com/google/go-licenses/v2@<GO_LICENSES_VERSION>`. The script refuses a
// binary of another release than its GO_LICENSES_VERSION, so raise the two together. Written by
// go get -tool and go mod tidy; raise the release with the same two commands.
module legion.invalid/go-licenses-v2.0.1

go 1.27.3

tool github.com/google/go-licenses/v2

require (
	github.com/davecgh/go-spew v1.1.1 // indirect
	github.com/go-logr/logr v1.2.0 // indirect
	github.com/golang/groupcache v0.0.0-20210331224755-41bb18bfe9da // indirect
	github.com/google/go-licenses/v2 v2.0.1 // indirect
	github.com/google/licenseclassifier/v2 v2.0.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/otiai10/copy v1.10.0 // indirect
	github.com/sergi/go-diff v1.2.0 // indirect
	github.com/spf13/cobra v1.7.0 // indirect
	github.com/spf13/pflag v1.0.5 // indirect
	go.opencensus.io v0.24.0 // indirect
	golang.org/x/mod v0.27.0 // indirect
	golang.org/x/net v0.43.0 // indirect
	golang.org/x/sync v0.16.0 // indirect
	golang.org/x/sys v0.35.0 // indirect
	golang.org/x/text v0.28.0 // indirect
	golang.org/x/tools v0.36.0 // indirect
	k8s.io/klog/v2 v2.90.1 // indirect
)
