#!/usr/bin/env bash
# proof-sdk-offline: no install of this repository fetches the proof editor's upstream sources over
# the network. packages/proof-editor/package.json installs proof-sdk-upstream from the tarball
# committed beside it, so a frozen install reads those bytes out of the tree and asks no host for
# them. This proof runs that install behind a proxy that answers HTTP 504 for the hosts of the old
# `github:sjawhar/proof-sdk` route, pinned to a commit - api.github.com, where Bun asks for a
# `github:` dependency's tarball, and codeload.github.com and objects.githubusercontent.com, which
# that request redirects to, and every subdomain of the three - and fails when the proxy's log holds
# a single refusal, on a cold install and on a warm one. It refuses the behaviour rather than the
# text: a gate on the string `github:sjawhar/proof-sdk` would pass the same dependency spelled
# another way, and this one asks what the install actually reaches. A reintroduced remote
# dependency moves bun.lock, an input of this target, so the target runs again, the install asks
# the proxy for one of those hosts, and the verdict below fails, printing every refused line.
#
# github.com itself is not faulted, and that is measured rather than assumed. A cold runner install
# that ran its dependencies' lifecycle scripts made one request to github.com and one to
# release-assets.githubusercontent.com, and none to any of the three hosts above (job
# 128647167946's own tally). That pair was better-sqlite3's install script fetching its prebuilt
# binary from a GitHub release; it is not this route, and faulting github.com turned the job red
# on it (job 128643900648). Both installs below run with --ignore-scripts, as every install of the
# workspace in CI does, so the pair is gone from the tally, and this proof still faults only the
# route's own hosts; the flag skips the root package.json's postinstall too, which writes the
# Dispatch API modules, and nothing here reads them. The host this route has to use is
# api.github.com, which the merge-base drive showed, failing on
# https://api.github.com/repos/sjawhar/proof-sdk/tarball/dc6a852 with six refusals on that host and
# none on the others. The verdict's tally of what the proxy passed through is where every other host
# the installs reach shows.
#
# It fetches every package from registry.npmjs.org on purpose: a member of R13's exception class,
# a test whose subject is a live fetch, listed so in bazel/fetch/targets.json.
#
# Run from the repository root: .github/ci/jobs/proof-sdk-offline.test.sh
# CI runs it as //.github/ci/jobs:proof_sdk_offline_test, in the pattern set of the arm64
# configuration (.github/ci/configurations.json) from proof-sdk-offline; harness.sh runs it from a
# copy of the target's files, so the installs write node_modules into that copy alone.
set -euo pipefail
shopt -s inherit_errexit

# The hosts of the old route, named once: the proxy is started with them, and the verdict quotes
# them. The proxy faults each of them and every subdomain of one, and refuses nothing else, so the
# verdict counts its refusals rather than matching this list again.
FAULT_HOSTS=api.github.com,codeload.github.com,objects.githubusercontent.com

work=$(mktemp -d)
log="$work/ci-fault-proxy.log"
port_file="$work/proxy.port"
pid=
trap '[ -z "$pid" ] || kill "$pid" 2>/dev/null || true; rm -rf "$work"' EXIT

# A cold install: an empty Bun install cache of this run's own, whatever cache the caller's
# environment names, and no node_modules in the tree.
export BUN_INSTALL_CACHE_DIR="$work/bun-cache"
if [ -e node_modules ]; then
  echo "proof-sdk-offline: node_modules is already in $(pwd -P), so the first install below would not be cold" >&2
  exit 1
fi

# .github/scripts/ci-fault-proxy.py is Python 3 and installs nothing. `--port 0` takes a free port
# from the kernel and `--port-file` is written, whole and by rename, once it is listening, so this
# waits for that file rather than for a fixed time and fails when it never appears. The proxy's
# stderr is the log every count here is read from, opened for appending so that the probes can
# empty it after printing their own two lines and the proxy's next write still lands at the start
# of the emptied file.
python3 .github/scripts/ci-fault-proxy.py --mode fail \
  --hosts "$FAULT_HOSTS" \
  --bind 127.0.0.1 --port 0 --port-file "$port_file" </dev/null >/dev/null 2>>"$log" &
pid=$!
for _ in $(seq 1 100); do
  [ -s "$port_file" ] && break
  sleep 0.1
done
if [ ! -s "$port_file" ]; then
  echo "proof-sdk-offline: the fault proxy wrote no port file in 10 s, so it never listened; its log follows" >&2
  cat "$log" >&2
  exit 1
fi
proxy=http://127.0.0.1:$(cat "$port_file")
cat "$log"

# behind <command...>: the command behind the proxy, through the lowercase pair both readers here
# honour (curl reads `http_proxy` only in lowercase, and Bun reads either spelling).
behind() { http_proxy=$proxy https_proxy=$proxy HTTP_PROXY= HTTPS_PROXY= no_proxy= NO_PROXY= "$@"; }

# The pair that proves the proxy is in the path and that what it passes is what the install needs:
# api.github.com, a host of the old route, must be refused, and registry.npmjs.org, the host a
# frozen install of this repository still fetches every package from, must be answered. A proxy
# that refused everything would make the installs' silence about GitHub mean nothing. Each prints
# the proxy's own log line for it, and the log is emptied after, so the counts the verdict reads are
# the installs' alone.
if behind curl -sS -o /dev/null --max-time 30 https://api.github.com/meta; then
  echo "proof-sdk-offline: the proxy answered https://api.github.com/meta, so the installs below are not behind it and this proof would prove nothing" >&2
  exit 1
fi
grep -F 'ci-fault-proxy: 504 CONNECT api.github.com:443' "$log"
if ! behind curl -sS -o /dev/null --max-time 60 https://registry.npmjs.org/; then
  echo "proof-sdk-offline: the proxy refused https://registry.npmjs.org/, the registry the frozen install reads, so it faults more than the hosts of the old route" >&2
  exit 1
fi
grep -F 'ci-fault-proxy: pass CONNECT registry.npmjs.org:443' "$log"
: > "$log"

# The cold install, then the same install again over the cache and the node_modules the first
# left: the requirement is that no install reaches those hosts, warm or cold. The warm one is
# skipped when the cold one failed.
cold=failure warm=skipped
if behind bun install --frozen-lockfile --ignore-scripts; then
  cold=success
  if behind bun install --frozen-lockfile --ignore-scripts; then warm=success; else warm=failure; fi
fi

# The verdict, read off the proxy's log: every refusal it wrote while the two installs ran. In
# `--mode fail` the proxy refuses a faulted host and every subdomain of one and passes everything
# else, so each `504` line is a request for the old route whatever host it names, and the count is
# of the lines rather than of a match against FAULT_HOSTS, which would pass over a subdomain the
# proxy refused. Zero of them is the proof. It prints the refused lines when there are any, and a
# tally of every host it passed through whatever the verdict, so the log says what the installs
# talked to rather than only what they did not. One `<verdict> <host>` line per request the proxy
# logged, from both line shapes it writes: `504|pass CONNECT host:port` for a tunnel, and
# `504|pass METHOD url` for a plain-HTTP request.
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
if [ "$refused" != 0 ]; then
  echo "proof-sdk-offline: the frozen install reached the old proof-sdk route through the proxy $refused time(s); a dependency of this repository is fetched from GitHub again, which the tarball committed in packages/proof-editor exists to prevent" >&2
  grep -E '^ci-fault-proxy: 504 ' "$log" | sed 's/^/  /' >&2
  exit 1
fi
if [ "$cold" != success ] || [ "$warm" != success ]; then
  echo "proof-sdk-offline: the cold install's outcome is $cold and the warm install's $warm, so this tally is partial: it reached none of $FAULT_HOSTS up to the point the install stopped, and says nothing about what the rest of it would have asked for" >&2
  exit 1
fi
if [ "$passed" = 0 ]; then
  echo "proof-sdk-offline: the proxy passed no request through while the two installs ran; the cold install fetches every package from registry.npmjs.org, so a zero here means the installs did not reach the proxy at all and their silence about the three hosts proves nothing" >&2
  exit 1
fi
echo "proof-sdk-offline: no request for $FAULT_HOSTS or any subdomain of one: every byte of the proof editor's upstream sources came out of the tree"
