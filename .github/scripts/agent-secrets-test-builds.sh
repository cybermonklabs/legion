#!/usr/bin/env bash
# Builds agent-secrets, packages/envoy's ./cmd/cipher, as cmd/cipher's tests build it through
# cmdtest, each binary to /dev/null with -buildvcs=false and CGO_ENABLED=0: for windows/amd64,
# freebsd/amd64 and linux/386 (TestTheAgentSecretsBinaryBuildsWithoutThePrompt), then for linux
# on the GOARCH of the caller's go, untagged and with the tag cipher_no_<id> of each store
# (TestABuildWithoutAStoreLinksNoneOfItsSDK), each id read off the //go:build !cipher_no_<id>
# line of each registry file of internal/cipher/secretstore/backends, so a store added later is
# built with no edit here. Each go build runs inside a block of ci-log-guard.sh, so no text of a
# module or of go becomes a workflow command; the first that fails ends the script with its exit
# status, as under bash -e. The builds go into the caller's GOCACHE.
#
# .github/workflows/ci-caches.yaml's envoy-test job runs it on its arm64 leg, so the go-envoy-test
# entry that leg saves holds these builds' objects.
#
# Run from anywhere: .github/scripts/agent-secrets-test-builds.sh (no arguments). It builds in
# packages/envoy whatever directory it starts in.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$script_dir/ci-log-guard.sh"
cd "$script_dir/../../packages/envoy"

CGO_ENABLED=0 GOOS=windows GOARCH=amd64 ci_log_guard go build -buildvcs=false -o /dev/null ./cmd/cipher
CGO_ENABLED=0 GOOS=freebsd GOARCH=amd64 ci_log_guard go build -buildvcs=false -o /dev/null ./cmd/cipher
CGO_ENABLED=0 GOOS=linux GOARCH=386 ci_log_guard go build -buildvcs=false -o /dev/null ./cmd/cipher
CGO_ENABLED=0 GOOS=linux ci_log_guard go build -buildvcs=false -o /dev/null ./cmd/cipher
# The assignment is a line of its own, so that under set -e a failed read ends the script.
stores=$(sed -n 's|^//go:build !cipher_no_\(.*\)$|\1|p' internal/cipher/secretstore/backends/*.go)
for store in $stores; do
  CGO_ENABLED=0 GOOS=linux ci_log_guard go build -buildvcs=false -tags="cipher_no_$store" -o /dev/null ./cmd/cipher
done
