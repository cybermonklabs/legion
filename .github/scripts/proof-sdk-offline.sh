#!/usr/bin/env bash
# Prove the cold and warm frozen installs use the committed proof SDK tarball, with the native
# fault proxy, its refusal/pass probes and its log verdict. Never install over the checkout.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

work="$TEST_TMPDIR/proof-sdk-offline"
mkdir -p "$work/workspace"
cp -RL "$TEST_SRCDIR/_main/." "$work/workspace/"
cd "$work/workspace"
export BUN_INSTALL_CACHE_DIR
BUN_INSTALL_CACHE_DIR=$(mktemp -d "$work/cache.XXXXXXXX")
seed=$(mktemp -d "$work/seed.XXXXXXXX")
jq -e '{name:"role-skill-cache", private:true, dependencies:(.dependencies|{superpowers,"compound-engineering"})}
  | select((.dependencies.superpowers | startswith("github:obra/superpowers#"))
  and (.dependencies["compound-engineering"] | startswith("github:EveryInc/compound-engineering-plugin#")))' \
  packages/pi-legion/package.json > "$seed/package.json"
bun install --cwd "$seed" --ignore-scripts

fault_hosts=api.github.com,codeload.github.com,objects.githubusercontent.com
log="$work/proxy.log"
port_file="$work/proxy.port"
pid=
cleanup() {
  status=$?
  trap - EXIT
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  if [ -f "$log" ]; then
    cp "$log" "$TEST_UNDECLARED_OUTPUTS_DIR/ci-fault-proxy.log"
  fi
  exit "$status"
}
trap cleanup EXIT
python3 .github/scripts/ci-fault-proxy.py --mode fail --hosts "$fault_hosts" \
  --bind 127.0.0.1 --port 0 --port-file "$port_file" </dev/null >/dev/null 2>>"$log" &
pid=$!
for _ in $(seq 1 100); do
  if [ -s "$port_file" ]; then break; fi
  sleep 0.1
done
if [ ! -s "$port_file" ]; then
  { printf '%s' 'the fault proxy wrote no port file in 10 s, so it never listened; its log follows' | ci_log_command error || exit "$?"; }
  cat "$log"
  exit 1
fi
proxy="http://127.0.0.1:$(cat "$port_file")"
if http_proxy="$proxy" https_proxy="$proxy" curl -sS -o /dev/null --max-time 30 https://api.github.com/meta; then
  { printf '%s' 'the proxy answered api.github.com, so the installs are not behind it' | ci_log_command error || exit "$?"; }
  exit 1
fi
grep -F 'ci-fault-proxy: 504 CONNECT api.github.com:443' "$log"
if ! http_proxy="$proxy" https_proxy="$proxy" curl -sS -o /dev/null --max-time 60 https://registry.npmjs.org/; then
  { printf '%s' 'the proxy refused registry.npmjs.org, so it faults more than the old proof SDK route' | ci_log_command error || exit "$?"; }
  exit 1
fi
grep -F 'ci-fault-proxy: pass CONNECT registry.npmjs.org:443' "$log"
: > "$log"

status=0
http_proxy="$proxy" https_proxy="$proxy" bun install --frozen-lockfile --ignore-scripts || status=$?
if [ "$status" = 0 ]; then
  http_proxy="$proxy" https_proxy="$proxy" bun install --frozen-lockfile --ignore-scripts || status=$?
fi

seen=$(awk '$2 == "504" || $2 == "pass" {
  target = $4
  if ($3 != "CONNECT") { sub(/^[A-Za-z][A-Za-z0-9+.-]*:\/\//, "", target); sub(/\/.*$/, "", target) }
  sub(/:[0-9]*$/, "", target)
  print $2, target
}' "$log")
refused=$(printf '%s\n' "$seen" | grep -c '^504 ' || true)
passed=$(printf '%s\n' "$seen" | grep -c '^pass ' || true)
echo "requests the proxy refused: $refused, by host:"
printf '%s\n' "$seen" | sed -n 's/^504 //p' | sort | uniq -c | sed 's/^/  /'
echo "requests the proxy passed through: $passed, by host:"
printf '%s\n' "$seen" | sed -n 's/^pass //p' | sort | uniq -c | sed 's/^/  /'
kill "$pid" || echo "the proxy was no longer running when this step stopped it"
wait "$pid" 2>/dev/null || true
pid=
if [ "$refused" != 0 ]; then
  { printf '%s' "the frozen install reached the old proof-sdk route through the proxy $refused time(s)" | ci_log_command error || exit "$?"; }
  grep -E '^ci-fault-proxy: 504 ' "$log" | sed 's/^/  /'
  exit 1
fi
if [ "$status" != 0 ]; then
  echo "the install failed with status $status, so this tally is partial"
  exit "$status"
fi
if [ "$passed" = 0 ]; then
  { printf '%s' 'the proxy passed no request during the installs, so they did not exercise the fault' | ci_log_command error || exit "$?"; }
  exit 1
fi
echo "no request for $fault_hosts or any subdomain of one: every byte of the proof editor's upstream sources came out of the checkout"
