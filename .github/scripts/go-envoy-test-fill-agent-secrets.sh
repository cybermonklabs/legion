#!/usr/bin/env bash
# ci-caches.yaml's envoy-test fill, step "Build agent-secrets as cmd/cipher's tests build it", run from
# packages/envoy: the step's body, moved here unchanged. `set -e` is the shell GitHub ran it in.
set -e

CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -buildvcs=false -o /dev/null ./cmd/cipher
CGO_ENABLED=0 GOOS=freebsd GOARCH=amd64 go build -buildvcs=false -o /dev/null ./cmd/cipher
CGO_ENABLED=0 GOOS=linux GOARCH=386 go build -buildvcs=false -o /dev/null ./cmd/cipher
CGO_ENABLED=0 GOOS=linux go build -buildvcs=false -o /dev/null ./cmd/cipher
stores=$(sed -n 's|^//go:build !cipher_no_\(.*\)$|\1|p' internal/cipher/secretstore/backends/*.go)
for store in $stores; do
  CGO_ENABLED=0 GOOS=linux go build -buildvcs=false -tags="cipher_no_$store" -o /dev/null ./cmd/cipher
done
