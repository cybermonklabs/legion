#!/usr/bin/env bash
# Prove the cold and warm frozen installs use the committed proof SDK tarball, with the native
# fault proxy, its refusal/pass probes and its log verdict. Never install over the checkout.
#
# Two halves, so the test reaches no network and Bazel keys its result on the install's inputs:
#
#   proof-sdk-offline.sh fetch <out>
#     The build action of @proof_sdk_offline_fetch (.github/scripts/proof_sdk_offline.bzl), with
#     the network, in a copy of the install's inputs (//:bun_install_inputs). It seeds the
#     community skill packages into a cache of its own and copies only those two GitHub packages
#     into an empty Bun cache, then runs the cold frozen install behind the fault proxy, which
#     refuses the proof SDK's old GitHub route and passes the package registry. It writes the
#     cache that install filled to <out>/cache, and the install's exit and the proxy's log to
#     <out>/proxy.log.
#     What pins the cache: every registry package is the version and sha512 bun.lock names, which
#     Bun checks as it downloads; each skill package is the commit its pi-legion tag resolves to
#     when the action runs, which no input pins, but Bun keeps it under that commit's name and the
#     frozen install takes it only where it is the commit bun.lock names. Where a tag has moved
#     upstream, the install asks GitHub for bun.lock's commit, the proxy refuses it, and that
#     refusal is the cached verdict until an input changes.
#     An install that fails while the proxy refused nothing (a registry that did not answer, a
#     stale lockfile, a failed patch) fails the action, so no partial cache is kept. Any refusal is
#     the verdict, which the test reads, and the action then keeps no cache.
#
#   proof-sdk-offline.sh check <fetched>
#     //.github/scripts:proof_sdk_offline, the test, in the sandbox with no network. It fails on
#     the fetch's refusals, exit and pass count as the one-step test failed on its own install,
#     then installs cold (no node_modules) and warm again from a copy of that cache behind the
#     same proxy: each must finish with no request refused. With no network, a package the cache
#     does not hold fails the install, so every byte came out of the cache (the registry's packages
#     and the seeded skills) or the checkout.
set -euo pipefail

proxy_script=${CI_FAULT_PROXY:-.github/scripts/ci-fault-proxy.py}
fault_hosts=api.github.com,codeload.github.com,objects.githubusercontent.com
pid=

# start_proxy <dir>: the fault proxy in fail mode for fault_hosts, logging to <dir>/proxy.log;
# sets proxy to its URL and pid to its process.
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
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  # The test keeps the proxy's log, also where a probe or an install stopped it early.
  if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] && [ -f "${log:-}" ]; then
    cp "$log" "$TEST_UNDECLARED_OUTPUTS_DIR/ci-fault-proxy.log"
  fi
  exit "$status"
}
trap cleanup EXIT

# tally <log>: refused and passed, the requests the proxy refused and passed, each printed by host.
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
  work=$(mktemp -d)
  mkdir -p "$cache"
  seed="$work/seed"
  mkdir -p "$seed"
  # The seed manifest: pi-legion's two community skill packages, each a github: dependency.
  SEED_MANIFEST="$seed/package.json" bun -e '
    const deps = (await Bun.file("packages/pi-legion/package.json").json()).dependencies ?? {};
    const superpowers = deps.superpowers, compound = deps["compound-engineering"];
    if (!String(superpowers).startsWith("github:obra/superpowers#")
      || !String(compound).startsWith("github:EveryInc/compound-engineering-plugin#")) {
      console.error("::error file=packages/pi-legion/package.json::superpowers and compound-engineering are not the github: dependencies this proof seeds");
      process.exit(1);
    }
    await Bun.write(process.env.SEED_MANIFEST, JSON.stringify({
      name: "role-skill-cache", private: true,
      dependencies: { superpowers, "compound-engineering": compound },
    }));'
  # The seed resolves its two tags with no lockfile, so it also writes registry manifests (which
  # change from one fetch to the next) and the registry dependencies at their newest versions,
  # neither of which bun.lock pins. So it installs into a cache of its own, and the GitHub packages
  # alone (Bun's @GH@<owner>-<repo>-<commit>@@@1 directories) go into the cache the frozen install
  # fills, which takes every other package at bun.lock's version and sha512.
  BUN_INSTALL_CACHE_DIR="$work/seed-cache" bun install --cwd "$seed" --ignore-scripts
  seeded=0
  for dir in "$work/seed-cache"/@GH@*@@@1; do
    [ -d "$dir" ] || continue
    cp -R "$dir" "$cache/"
    seeded=$((seeded + 1))
  done
  if [ "$seeded" != 2 ]; then
    echo "::error::the seed left $seeded GitHub package directories (@GH@*@@@1) in its cache, not the 2 it installs, so this script does not know where Bun keeps them"
    ls -la "$work/seed-cache" >&2
    exit 1
  fi
  export BUN_INSTALL_CACHE_DIR=$cache

  start_proxy "$work"
  if ! http_proxy="$proxy" https_proxy="$proxy" curl -sS -o /dev/null --max-time 60 https://registry.npmjs.org/; then
    echo "::error::the proxy refused registry.npmjs.org, so it faults more than the old proof SDK route"
    exit 1
  fi
  grep -F 'ci-fault-proxy: pass CONNECT registry.npmjs.org:443' "$log"
  : > "$log"
  http_proxy="$proxy" https_proxy="$proxy" bun install --frozen-lockfile --ignore-scripts || status=$?
  stop_proxy
  tally "$log"
  if [ "$status" != 0 ] && [ "$refused" = 0 ]; then
    echo "::error::the cold frozen install failed with status $status and the proxy refused nothing (its output above says why: the registry, the lockfile or a patch); no cache is kept"
    exit 1
  fi
  { printf '# proof-sdk-offline fetch: the cold frozen install exited %s\n' "$status"; cat "$log"; } > "$out"
  if [ "$status" = 0 ] && [ "$refused" = 0 ]; then
    # Beside each package's <name>@<version>@@@1 directory Bun writes a link to it by its absolute
    # path, which a build output cannot hold; Bun finds a package by its directory alone.
    find "$cache" -type l -delete
    find "$cache" -mindepth 1 -type d -empty -delete
  else
    # A refusal is the verdict, which the test reads from the log; the cache is not what a fetch
    # from the registry alone would fill, so none is kept.
    find "$cache" -mindepth 1 -delete
  fi
}

check() {
  local dir=${1:?usage: proof-sdk-offline.sh check <fetched>} fetched fetch_log work status
  # The fetch's output, a runfiles path ($(rlocationpath) in the target's args).
  [[ "$dir" = /* ]] || dir="$TEST_SRCDIR/$dir"
  fetched=$dir/cache
  fetch_log=$dir/proxy.log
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

  # This script runs in a copy of its runfiles' main tree (bazel/sh/harness.sh): the install's
  # inputs as the checkout holds them, with no node_modules, which the installs write here.
  work="$TEST_TMPDIR/proof-sdk-offline"
  mkdir -p "$work/cache"
  export BUN_INSTALL_CACHE_DIR="$work/cache"
  # Bun refuses a read-only cache and skips each link of a cache it copies a package from, and the
  # action's outputs are read-only links in the runfiles: a copy of real files, writable.
  cp -RL "$fetched/." "$BUN_INSTALL_CACHE_DIR/"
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
  *) echo "usage: proof-sdk-offline.sh fetch <out> | check <fetched>" >&2; exit 2 ;;
esac
