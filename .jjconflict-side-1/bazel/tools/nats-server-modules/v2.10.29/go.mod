// The modules a build of nats-server v2.10.29 needs, kept in bazel/go/module_proxy.bzl's tree for
// packages/envoy/scripts/forced-order.sh, which builds a hooked copy of that release. Written by
// go mod tidy over a scratch import of github.com/nats-io/nats-server/v2/server, not kept.
module legion.invalid/nats-server-v2.10.29

go 1.27.3

require github.com/nats-io/nats-server/v2 v2.10.29

require (
	github.com/klauspost/compress v1.18.0 // indirect
	github.com/minio/highwayhash v1.0.3 // indirect
	github.com/nats-io/jwt/v2 v2.7.4 // indirect
	github.com/nats-io/nkeys v0.4.11 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	golang.org/x/crypto v0.37.0 // indirect
	golang.org/x/sys v0.32.0 // indirect
	golang.org/x/time v0.10.0 // indirect
)
