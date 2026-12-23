// The modules a build of the stock nats-server v2.15.4 release needs, kept in
// bazel/go/module_proxy.bzl's tree for packages/envoy/scripts/forced-order.sh: its -server 2.15.4
// hooks that release, and forced-order.test.sh's fixture modules require it. The workspace's go.mod
// files replace nats-server with the nats-server fork, so the workspace's own download does not
// hold it. Written by go mod tidy over a scratch import of github.com/nats-io/nats-server/v2/server,
// not kept.
module legion.invalid/nats-server-v2.15.4

go 1.27.3

require github.com/nats-io/nats-server/v2 v2.15.4

require (
	github.com/antithesishq/antithesis-sdk-go v0.9.0-default-no-op // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/minio/highwayhash v1.0.4 // indirect
	github.com/nats-io/jwt/v2 v2.9.1 // indirect
	github.com/nats-io/nkeys v0.5.1 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)
