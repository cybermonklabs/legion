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
# A replace, not a go get: the envoy module, which this module takes from ../, requires the newer
# release, so go get cannot lower the requirement, and the replace builds 2.15.3 in its place.
GOWORK=off go mod edit -modfile="$m/go.mod" -replace=github.com/nats-io/nats-server/v2=github.com/nats-io/nats-server/v2@v2.15.3
linked=$(GOWORK=off go list -mod=mod -modfile="$m/go.mod" -m -f '{{with .Replace}}{{.Path}} {{.Version}}{{end}}' github.com/nats-io/nats-server/v2)
if [[ "$linked" != 'github.com/nats-io/nats-server/v2 v2.15.3' ]]; then
  printf 'run_2153_race.sh: unexpected nats-server module replacement: %s\n' "$linked" >&2
  exit 1
fi

# As bazel/sh/harness.sh does for harness parts, acknowledge Bazel's shard and assign each
# discovered top-level name to index modulo shard count. Names shared by both packages stay
# together, so the one -run pattern runs each (package, test) on exactly one shard.
[ -z "${TEST_SHARD_STATUS_FILE:-}" ] || touch "$TEST_SHARD_STATUS_FILE"
# -mod=mod beside -modfile, as forced-order.sh builds its copy: the replace above names a module
# version whose sum the temporary go.sum lacks, and go may add it only to the temporary file.
export GOWORK=off GOFLAGS="-modfile=$m/go.mod -mod=mod"
# 12 minutes stays under the target's 900 s long test timeout and above this shard's
# estimate: unsharded, this target took 1507.8 s, and a quarter of that plus its longest
# top-level test, 109.36 s, is 486.31 s. Listing and execution share the module, build and test
# settings.
test_flags=(-race -count=1 -v -timeout 12m)
# Bazel starts the four shards at once. The lock lets one of them compile the shared race build
# while the others wait, and then they reuse its cache.
flock "${BASH_SOURCE[0]}" go test "${test_flags[@]}" -list . ./writerhold/ ./buckets/ > "$m/list.log" 2>&1 || {
  cat "$m/list.log" >&2
  exit 1
}
pattern=$(python3 - "$m/list.log" "${TEST_SHARD_INDEX:-0}" "${TEST_TOTAL_SHARDS:-1}" <<'PY'
import re
import sys
from pathlib import Path

# The top-level test, fuzz and example names among the lines go test -list prints.
test_name = re.compile(r"^(?:Test|Fuzz|Example)[^\s.*+?()\[\]{}|^$\\]*$")
# Every shard must use the same order, independent of package-listing output order.
names = sorted({line for line in Path(sys.argv[1]).read_text().splitlines()
                if test_name.fullmatch(line)})
shard, shards = map(int, sys.argv[2:])
if not 0 <= shard < shards:
    sys.exit("run_2153_race.sh: TEST_SHARD_INDEX must be in [0, TEST_TOTAL_SHARDS)")
if not names:
    sys.exit("run_2153_race.sh: go test -list discovered no top-level test")
selected = [name for index, name in enumerate(names) if index % shards == shard]
print(f"run_2153_race.sh: shard {shard + 1} of {shards} runs {len(selected)} of {len(names)} top-level names",
      file=sys.stderr)
# ^$ matches no test when this shard is empty, rather than running every test.
print("^(" + "|".join(selected) + ")$" if selected else "^$")
PY
)
status=0
go test "${test_flags[@]}" -run="$pattern" ./writerhold/ ./buckets/ 2>&1 | tee "$m/tests.log" || status=$?
if grep -q -- '--- SKIP:' "$m/tests.log"; then
  echo 'run_2153_race.sh: a test skipped; every writerhold and buckets test must run on 2.15.3' >&2
  exit 1
fi
exit "$status"
