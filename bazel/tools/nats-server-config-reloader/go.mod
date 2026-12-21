// The NATS chart 2.15.1's config reloader (reloader.image.tag 0.24.0), which gcp:ClusteredNatsHub's
// live tests run: nats-io/nack publishes no binary of it, only its image, so
// //bazel/tools:nats_server_config_reloader builds it from this module's pin, with the modules
// bazel/go/module_proxy.bzl's tree of these two files holds (bazel/go/module_command.bzl). Written
// by go get -tool and go mod tidy; raise the release with the same two commands.
module legion.invalid/nats-server-config-reloader-v0.24.0

go 1.27.3

tool github.com/nats-io/nack/cmd/nats-server-config-reloader

require (
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/nats-io/nack v0.24.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
)
