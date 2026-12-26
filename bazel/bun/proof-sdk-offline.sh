#!/usr/bin/env bash
set -euo pipefail

proxy_script=${CI_FAULT_PROXY:-bazel/bun/ci-fault-proxy.py}
fault_hosts=api.github.com,codeload.github.com,objects.githubusercontent.com
pid=
diagnostics=
diagnostic_phase=
diagnostic_records=0

phase() {
  [ -n "$diagnostics" ] || return 0
  [ "$diagnostic_records" -lt 48 ] || return 0
  diagnostic_records=$((diagnostic_records + 1))
  { printf '%s %s %s %s\n' "${EPOCHREALTIME:-$SECONDS}" "$1" "$2" "${3:-}" >>"$diagnostics/phases"; } 2>/dev/null || true
}

begin_phase() {
  diagnostic_phase=$1
  phase enter "$1"
}

end_phase() {
  phase exit "$diagnostic_phase" "${1:-0}"
  diagnostic_phase=
}

start_proxy() {
  log="$1/proxy.log"
  local port_file="$1/proxy.port"
  python3 "$proxy_script" --mode fail --hosts "$fault_hosts" \
    --bind 127.0.0.1 --port 0 --port-file "$port_file" </dev/null >/dev/null 2>>"$log" &
  pid=$!
  for _ in $(seq 1 100); do
    if [ -s "$port_file" ]; then break; fi
    sleep 0.1
  done
  if [ ! -s "$port_file" ]; then
    echo "::error::the fault proxy wrote no port file in 10 s, so it never listened; its log follows"
    cat "$log"
    exit 1
  fi
  proxy="http://127.0.0.1:$(cat "$port_file")"
  if http_proxy="$proxy" https_proxy="$proxy" curl -sS -o /dev/null --max-time 30 https://api.github.com/meta; then
    echo "::error::the proxy answered api.github.com, so the installs are not behind it"
    exit 1
  fi
  grep -F 'ci-fault-proxy: 504 CONNECT api.github.com:443' "$log"
}

stop_proxy() {
  kill "$pid" || echo "the proxy was no longer running when this step stopped it"
  wait "$pid" 2>/dev/null || true
  pid=
}

cleanup() {
  status=$?
  trap - EXIT
  if [ -n "$diagnostic_phase" ]; then
    phase stopped "$diagnostic_phase" "$status"
  fi
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] && [ -f "${log:-}" ]; then
    cp "$log" "$TEST_UNDECLARED_OUTPUTS_DIR/ci-fault-proxy.log"
  fi
  exit "$status"
}
trap cleanup EXIT

tally() {
  local seen
  seen=$(awk '$2 == "504" || $2 == "pass" {
    target = $4
    if ($3 != "CONNECT") { sub(/^[A-Za-z][A-Za-z0-9+.-]*:\/\//, "", target); sub(/\/.*$/, "", target) }
    sub(/:[0-9]*$/, "", target)
    print $2, target
  }' "$1")
  refused=$(printf '%s\n' "$seen" | grep -c '^504 ' || true)
  passed=$(printf '%s\n' "$seen" | grep -c '^pass ' || true)
  echo "requests the proxy refused: $refused, by host:"
  printf '%s\n' "$seen" | sed -n 's/^504 //p' | sort | uniq -c | sed 's/^/  /'
  echo "requests the proxy passed through: $passed, by host:"
  printf '%s\n' "$seen" | sed -n 's/^pass //p' | sort | uniq -c | sed 's/^/  /'
}

refusal_error() {
  echo "::error::the frozen install reached the old proof-sdk route through the proxy $refused time(s)"
  grep -E '^ci-fault-proxy: 504 ' "$1" | sed 's/^/  /'
  exit 1
}

fetch() {
  local cache out work seed seeded status=0
  cache=${1:?usage: proof-sdk-offline.sh fetch <out>}/cache
  out=$1/proxy.log
  diagnostics=${2:-}
  work=$(mktemp -d)
  mkdir -p "$cache"
  seed="$work/seed"
  mkdir -p "$seed"
  if [ -n "$diagnostics" ]; then
    { ln -s "$work/proxy.log" "$diagnostics/proxy.log"
      ln -s "$seed/package.json" "$diagnostics/seed-package.json"
      ln -s "$seed/bun.lock" "$diagnostics/seed-bun.lock"
    } 2>/dev/null || true
  fi
  begin_phase seed-manifest
  SEED_MANIFEST="$seed/package.json" bun -e '
    const deps = (await Bun.file("packages/pi-legion/package.json").json()).dependencies ?? {};
    const superpowers = deps.superpowers, compound = deps["compound-engineering"];
    if (!/^https:\/\/codeload\.github\.com\/obra\/superpowers\/legacy\.tar\.gz\/[0-9a-f]{40}$/.test(superpowers)
      || !/^https:\/\/codeload\.github\.com\/EveryInc\/compound-engineering-plugin\/legacy\.tar\.gz\/[0-9a-f]{40}$/.test(compound)) {
      console.error("::error file=packages/pi-legion/package.json::superpowers and compound-engineering must name the pinned codeload archives this proof seeds");
      process.exit(1);
    }
    await Bun.write(process.env.SEED_MANIFEST, JSON.stringify({
      name: "role-skill-cache", private: true,
      dependencies: { superpowers, "compound-engineering": compound },
    }));'
  end_phase
  begin_phase seed-install
  BUN_INSTALL_CACHE_DIR="$work/seed-cache" bun install --cwd "$seed" --ignore-scripts
  end_phase
  begin_phase seed-copy
  seeded=0
  for dir in "$work/seed-cache"/@T@sha512-*@@@1; do
    [ -d "$dir" ] || continue
    cp -R "$dir" "$cache/"
    seeded=$((seeded + 1))
  done
  if [ "$seeded" != 2 ]; then
    echo "::error::the seed left $seeded SHA-512 tarball directories (@T@sha512-*@@@1) in its cache, not the 2 it installs, so this script does not know where Bun keeps them"
    ls -la "$work/seed-cache" >&2
    exit 1
  fi
  export BUN_INSTALL_CACHE_DIR=$cache
  end_phase
  begin_phase proxy-probes
  start_proxy "$work"
  if ! http_proxy="$proxy" https_proxy="$proxy" curl -sS -o /dev/null --max-time 60 https://registry.npmjs.org/; then
    echo "::error::the proxy refused registry.npmjs.org, so it faults more than the old proof SDK route"
    exit 1
  fi
  grep -F 'ci-fault-proxy: pass CONNECT registry.npmjs.org:443' "$log"
  end_phase
  : > "$log"
  begin_phase frozen-install
  http_proxy="$proxy" https_proxy="$proxy" bun install --frozen-lockfile --ignore-scripts || status=$?
  end_phase "$status"
  begin_phase proxy-tally
  stop_proxy
  tally "$log"
  if [ "$status" != 0 ] && [ "$refused" = 0 ]; then
    echo "::error::the cold frozen install failed with status $status and the proxy refused nothing (its output above says why: the registry, the lockfile or a patch); no cache is kept"
    exit 1
  fi
  { printf '# proof-sdk-offline fetch: the cold frozen install exited %s\n' "$status"; cat "$log"; } > "$out"
  end_phase
  begin_phase prune
  if [ "$status" = 0 ] && [ "$refused" = 0 ]; then
    find "$cache" -type l -delete
    find "$cache" -mindepth 1 -type d -empty -delete
  else
    find "$cache" -mindepth 1 -delete
  fi
  end_phase
}

check() {
  local archive=${1:?usage: proof-sdk-offline.sh check <archive>} fetched fetch_log work status
  [[ "$archive" = /* ]] || archive="$TEST_SRCDIR/$archive"
  work="$TEST_TMPDIR/proof-sdk-offline"
  fetched="$work/fetched"
  mkdir -p "$fetched"
  tar -xf "$archive" -C "$fetched"
  fetch_log=$fetched/proxy.log
  echo "The cold install of the fetch, behind the proxy with the network:"
  tally "$fetch_log"
  if [ "$refused" != 0 ]; then
    refusal_error "$fetch_log"
  fi
  status=$(sed -n 's/^# proof-sdk-offline fetch: the cold frozen install exited \([0-9]*\)$/\1/p' "$fetch_log")
  if [ "$status" != 0 ]; then
    echo "::error::the fetch's log names no exit of 0 (${status:-none}), so its tally is partial"
    exit 1
  fi
  if [ "$passed" = 0 ]; then
    echo "::error::the proxy passed no request during the fetch's install, so it did not exercise the fault"
    exit 1
  fi

  export BUN_INSTALL_CACHE_DIR="$fetched/cache"
  chmod -R u+w "$BUN_INSTALL_CACHE_DIR"
  start_proxy "$work"
  : > "$log"
  status=0
  http_proxy="$proxy" https_proxy="$proxy" bun install --frozen-lockfile --ignore-scripts || status=$?
  if [ "$status" = 0 ]; then
    http_proxy="$proxy" https_proxy="$proxy" bun install --frozen-lockfile --ignore-scripts || status=$?
  fi
  stop_proxy
  echo "The cold and warm installs from the fetched cache, behind the proxy with no network:"
  tally "$log"
  if [ "$refused" != 0 ]; then
    refusal_error "$log"
  fi
  if [ "$status" != 0 ]; then
    echo "::error::an install from the fetched cache failed with status $status: with no network it needed a package the cache does not hold"
    exit "$status"
  fi
  echo "no request for $fault_hosts or any subdomain of one: every byte of the proof editor's upstream sources came out of the checkout"
}

case ${1:-} in
  fetch) shift; fetch "$@" ;;
  check) shift; check "$@" ;;
  *) echo "usage: proof-sdk-offline.sh fetch <out> | check <archive>" >&2; exit 2 ;;
esac
