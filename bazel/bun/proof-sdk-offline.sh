#!/usr/bin/env bash
set -euo pipefail

fault_hosts=api.github.com,codeload.github.com,objects.githubusercontent.com
pids=()

wait_for() {
  local file=$1 log=$2
  for _ in $(seq 1 100); do
    [ ! -s "$file" ] || return 0
    sleep 0.1
  done
  echo "::error::nothing wrote $file within 10 s; the log follows"
  cat "$log"
  exit 1
}

cleanup() {
  status=$?
  trap - EXIT
  for pid in "${pids[@]}"; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
    cp "$work"/*.log "$TEST_UNDECLARED_OUTPUTS_DIR/"
  fi
  exit "$status"
}

archives=$TEST_SRCDIR/${1:?usage: proof-sdk-offline.sh <archives>}
work=$TEST_TMPDIR/proof-sdk-offline
mkdir -p "$work"
trap cleanup EXIT

bun bazel/bun/npm-archives.ts serve "$archives" "$work/registry" </dev/null >"$work/registry.log" 2>&1 &
pids+=("$!")
wait_for "$work/registry" "$work/registry.log"
registry=$(<"$work/registry")

python3 bazel/bun/ci-fault-proxy.py --mode fail --hosts "$fault_hosts" \
  --bind 127.0.0.1 --port 0 --port-file "$work/port" </dev/null >/dev/null 2>>"$work/proxy.log" &
pids+=("$!")
wait_for "$work/port" "$work/proxy.log"
proxy=http://127.0.0.1:$(<"$work/port")
export http_proxy=$proxy https_proxy=$proxy no_proxy='' NO_PROXY=''
if curl -sS -o /dev/null --max-time 30 https://api.github.com/meta; then
  echo "::error::the proxy answered api.github.com, so the installs are not behind it"
  exit 1
fi
grep -F 'ci-fault-proxy: 504 CONNECT api.github.com:443' "$work/proxy.log"
: >"$work/proxy.log"

# These two skill packages are the only ones the workspace takes from GitHub.
sed -i -E "s#https://codeload\.github\.com/((obra/superpowers|EveryInc/compound-engineering-plugin)/)#$registry\1#" \
  bun.lock packages/claude-envoy/package.json packages/pi-legion/package.json

export BUN_CONFIG_REGISTRY=$registry BUN_INSTALL_CACHE_DIR=$work/cache
status=0
for state in cold warm; do
  echo "The $state install:"
  bun install --frozen-lockfile --ignore-scripts || status=$?
  [ "$status" = 0 ] || break
done

passed=$(grep -c "^ci-fault-proxy: pass GET $registry" "$work/proxy.log" || true)
echo "requests the proxy passed to the registry of declared archives: $passed"
if grep -E '^ci-fault-proxy: (504|502|pass) ' "$work/proxy.log" | grep -vF " GET $registry"; then
  echo "::error::the frozen install asked for the packages above somewhere else than the npm registry"
  exit 1
fi
if grep -F 'no archive' "$work/registry.log"; then
  echo "::error::the frozen install asked the npm registry for the packages above, which bun.lock does not name for this platform"
  exit 1
fi
if [ "$status" != 0 ]; then
  echo "::error::the $state install failed with status $status"
  exit "$status"
fi
if [ "$passed" = 0 ]; then
  echo "::error::the proxy passed no request, so the installs did not exercise the fault"
  exit 1
fi
echo "no request for $fault_hosts or any subdomain of one: every byte of the proof editor's upstream sources came out of the checkout"
