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

# As bazel/sh/harness.sh does for harness parts, acknowledge Bazel's shard and assign each
# discovered top-level name to index modulo shard count. Names shared by the packages stay
# together, so the one -run pattern runs each (package, test) on exactly one shard.
[ -z "${TEST_SHARD_STATUS_FILE:-}" ] || touch "$TEST_SHARD_STATUS_FILE"
# -mod=mod beside -modfile, as forced-order.sh builds its copy: the replace above names a module
# version whose sum the temporary go.sum lacks, and go may add it only to the temporary file.
export GOWORK=off GOFLAGS="-modfile=$m/go.mod -mod=mod"
# 12 minutes stays under the writer-hold step's 900 s --test_timeout; the envoy-infra-build
# timeout comment derives the shard estimate. Listing and execution share the module, build and
# test settings.
test_flags=(-race -count=1 -v -timeout 12m)
# Bazel starts the four shards at once. The lock lets one of them compile the shared race build
# while the others wait, and then they reuse its cache.
flock "${BASH_SOURCE[0]}" go test "${test_flags[@]}" -list . \
  ./writerhold/ ./buckets/ ./internal/restoreverify/ > "$m/list.log" 2>&1 || {
  cat "$m/list.log" >&2
  exit 1
}
pattern=$(python3 - "$m/list.log" "${TEST_SHARD_INDEX:-0}" "${TEST_TOTAL_SHARDS:-1}" <<'PY'
import re
import sys
from pathlib import Path

# The same top-level test, fuzz and example names as .github/scripts/go_legs.py.
test_name = re.compile(r"^(?:Test|Fuzz|Example)[^\s.*+?()\[\]{}|^$\\]*$")
# Every shard must use the same order, independent of package-listing output order.
names = sorted({line for line in Path(sys.argv[1]).read_text().splitlines()
                if test_name.fullmatch(line)})
shard, shards = map(int, sys.argv[2:])
if not 0 <= shard < shards:
    sys.exit("run_2151_race.sh: TEST_SHARD_INDEX must be in [0, TEST_TOTAL_SHARDS)")
if not names:
    sys.exit("run_2151_race.sh: go test -list discovered no top-level test")
selected = [name for index, name in enumerate(names) if index % shards == shard]
print(f"run_2151_race.sh: shard {shard + 1} of {shards} runs {len(selected)} of {len(names)} top-level names",
      file=sys.stderr)
# ^$ matches no test when this shard is empty, rather than running every test.
print("^(" + "|".join(selected) + ")$" if selected else "^$")
PY
)
status=0
go test "${test_flags[@]}" -run="$pattern" \
  ./writerhold/ ./buckets/ ./internal/restoreverify/ 2>&1 | tee "$m/tests.log" || status=$?
# These two storage controls run in every shard, with their required-run checks below.
go test "${test_flags[@]}" \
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
