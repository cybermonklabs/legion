#!/usr/bin/env bash
# Run from packages/envoy/infra. Only the temporary module files may change.
set -euo pipefail

if [[ -z "${BROKER_TEST_DATABASE_URL:-}" ]]; then
  echo 'run_2153_race.sh: BROKER_TEST_DATABASE_URL is unset or empty; the hold tests require Postgres' >&2
  exit 1
fi

m=$(mktemp -d)
trap 'rm -rf -- "$m"' EXIT
cp go.mod go.sum "$m/"
GOWORK=off go get -modfile="$m/go.mod" github.com/nats-io/nats-server/v2@v2.15.3
GOWORK=off go mod edit -modfile="$m/go.mod" -replace=github.com/antithesishq/antithesis-sdk-go=github.com/antithesishq/antithesis-sdk-go@v0.9.0-default-no-op
linked=$(GOWORK=off go list -modfile="$m/go.mod" -m github.com/nats-io/nats-server/v2)
if [[ "$linked" != 'github.com/nats-io/nats-server/v2 v2.15.3' ]]; then
  printf 'run_2153_race.sh: unexpected nats-server module: %s\n' "$linked" >&2
  exit 1
fi

status=0
# -mod=mod beside -modfile, as forced-order.sh builds its copy: the replace above names a module
# version whose sum the temporary go.sum lacks, and go may add it only to the temporary file.
GOWORK=off GOFLAGS="-modfile=$m/go.mod -mod=mod" go test -race -count=1 -v -timeout 40m ./writerhold/ ./buckets/ 2>&1 | tee "$m/tests.log" || status=$?
if grep -q -- '--- SKIP:' "$m/tests.log"; then
  echo 'run_2153_race.sh: a test skipped; every writerhold and buckets test must run on 2.15.3' >&2
  exit 1
fi
exit "$status"
