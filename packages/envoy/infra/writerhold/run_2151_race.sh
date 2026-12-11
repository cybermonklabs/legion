#!/usr/bin/env bash
# Run from packages/envoy/infra. Only the temporary module files may change.
set -euo pipefail

if [[ -z "${BROKER_TEST_DATABASE_URL:-}" ]]; then
  echo 'run_2151_race.sh: BROKER_TEST_DATABASE_URL is unset or empty; the hold tests require Postgres' >&2
  exit 1
fi

m=$(mktemp -d)
trap 'rm -rf -- "$m"' EXIT
cp go.mod go.sum "$m/"
# Replace every required version, including the sibling envoy module's 2.15.3 requirement.
# A go-get downgrade alone can still select 2.15.3 through that transitive dependency.
GOWORK=off go mod edit -modfile="$m/go.mod" -replace=github.com/nats-io/nats-server/v2=github.com/nats-io/nats-server/v2@v2.15.1
GOWORK=off go mod edit -modfile="$m/go.mod" -replace=github.com/antithesishq/antithesis-sdk-go=github.com/antithesishq/antithesis-sdk-go@v0.9.0-default-no-op
# .Version is the requirement, not the source a replacement supplies. Refuse a missing or
# different replacement rather than silently testing the linked release.
replacement=$(GOWORK=off go list -mod=mod -modfile="$m/go.mod" -m \
  -f '{{with .Replace}}{{.Path}} {{.Version}}{{end}}' github.com/nats-io/nats-server/v2)
if [[ "$replacement" != 'github.com/nats-io/nats-server/v2 v2.15.1' ]]; then
  printf 'run_2151_race.sh: unexpected nats-server replacement: %s\n' "$replacement" >&2
  exit 1
fi

status=0
# -mod=mod beside -modfile, as forced-order.sh builds its copy: the replace above names a module
# version whose sum the temporary go.sum lacks, and go may add it only to the temporary file.
GOWORK=off GOFLAGS="-modfile=$m/go.mod -mod=mod" go test -race -count=1 -v -timeout 40m \
  ./writerhold/ ./buckets/ ./internal/restoreverify/ 2>&1 | tee "$m/tests.log" || status=$?
GOWORK=off GOFLAGS="-modfile=$m/go.mod -mod=mod" go test -race -count=1 -v -timeout 40m \
  -run '^(TestRestoreVerificationFailureKeepsWritersHeld|TestRestoreVerificationFailureCannotBeClearedByWaiting)$' \
  ./writerhold/heldstore/ 2>&1 | tee -a "$m/tests.log" || status=$?
if grep -q -- '--- SKIP:' "$m/tests.log"; then
  echo 'run_2151_race.sh: a test skipped; every writerhold, buckets, restoreverify and heldstore verification-failure test must run on 2.15.1' >&2
  exit 1
fi
for test_name in TestRestoreVerificationFailureKeepsWritersHeld TestRestoreVerificationFailureCannotBeClearedByWaiting; do
  if ! grep -q -- "^=== RUN   ${test_name}\$" "$m/tests.log"; then
    printf 'run_2151_race.sh: required heldstore test %s did not run on 2.15.1\n' "$test_name" >&2
    exit 1
  fi
done
exit "$status"
