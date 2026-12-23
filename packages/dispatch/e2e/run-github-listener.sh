#!/usr/bin/env bash
set -euo pipefail
# The real GitHub webhook listener of a DISPATCH_E2E_GITHUB_EVENTS=1 run
# (e2e/harness-github-events.ts): the envoy-listener DISPATCH_E2E_LISTENER_BIN names, built from
# this head's packages/envoy/cmd/listener, on a loopback port the OS chooses, publishing what it
# verifies to the stack's own bus, the one both Dispatch processes read
# (DISPATCH_E2E_NATS_URLS, e2e/harness-bus.ts). Once it serves it logs
#   {"time":…,"level":"INFO","msg":"envoy-listener listening","addr":"127.0.0.1:<port>"}
# on stderr, the line e2e/harness-start.ts reads its port from; its webhook route is
# /webhook/github on that port. e2e/acceptance/ci-check.sh starts it the same way, on the bus of
# the server it drives.
#
# Every variable of the shell that started Playwright is swept first, so no ENVOY_*, NATS_*,
# GITHUB_* or DISPATCH_* variable, nor a home directory's envoy.json, reaches it: NATS_URLS is the
# stack's bus, one replica, GitHub webhooks alone, the throwaway webhook secret the pool made for
# the stack (DISPATCH_E2E_GITHUB_WEBHOOK_SECRET), verdict App 1, a machine id of this run's own, a
# throwaway API token as the process fixture gives one, and a loopback listen host. The two
# secrets reach it through its environment alone, never an argument a process list shows. It
# publishes the copy of each CI delivery on GitHub's CI lane (ENVOY_GITHUB_CI_COPIES=on), which
# Dispatch's CI intake applies to Dispatch's CI record, the one source the results read takes CI
# from.
#
# No listener creates a key-value bucket it copies: one that finds a bucket missing names it on
# /healthz as degraded, never healthy, and refuses each write that needs it. So before it starts
# the listener, in that same swept environment, the script provisions the stack's bus with
# fixturebuckets, which must stand beside the listener
# (//packages/envoy:dispatch_e2e_verified_github_binaries holds both in one directory, and
# scripts/e2e/dispatch-github-verified.sh builds both into one for a run outside Bazel).
#
# DISPATCH_E2E_GITHUB_BODIES=1 (e2e/harness-github-events.ts) is read before the sweep and set
# again after it as ENVOY_GITHUB_BODIES=on, so the listener carries GitHub's body on each non-CI
# envelope (e2e/github-bodies.multiprocess.e2e.ts); unset or empty, it carries none.
: "${DISPATCH_E2E_LISTENER_BIN:?DISPATCH_E2E_LISTENER_BIN must name the envoy-listener built from this head}"
: "${DISPATCH_E2E_NATS_URLS:?DISPATCH_E2E_NATS_URLS must name the stack bus (e2e/harness-bus.ts) the listener publishes to}"
: "${DISPATCH_E2E_GITHUB_WEBHOOK_SECRET:?DISPATCH_E2E_GITHUB_WEBHOOK_SECRET must give the throwaway webhook secret of this stack}"
if [ -n "${DISPATCH_E2E_GITHUB_LISTENER_PORT:-}" ]; then
  echo "run-github-listener.sh: the listener serves on a port the OS chooses; unset DISPATCH_E2E_GITHUB_LISTENER_PORT" >&2
  exit 2
fi
listener_bin="$DISPATCH_E2E_LISTENER_BIN"
[[ "$listener_bin" == /* ]] || listener_bin="$PWD/$listener_bin"
if [ ! -x "$listener_bin" ]; then
  echo "run-github-listener.sh: DISPATCH_E2E_LISTENER_BIN=$DISPATCH_E2E_LISTENER_BIN is not an executable file" >&2
  exit 2
fi
provisioner="${listener_bin%/*}/fixturebuckets"
if [ ! -x "$provisioner" ]; then
  echo "run-github-listener.sh: no executable fixturebuckets beside the listener at $provisioner; build ./internal/testnats/cmd/fixturebuckets from packages/envoy into the listener's directory" >&2
  exit 2
fi
nats_urls="$DISPATCH_E2E_NATS_URLS"
# The stack's bus claims a loopback address of its own on Linux (e2e/harness-bus.ts), so the host
# is any 127.0.0.0/8 address, never a name or another network's: the rule start_nats in
# acceptance/lib-processes.sh holds the same bus to.
if ! [[ "$nats_urls" =~ ^nats://127(\.[0-9]+){3}:[0-9]+$ ]]; then
  echo "run-github-listener.sh: DISPATCH_E2E_NATS_URLS must be the stack's loopback bus, nats://127.<n>.<n>.<n>:<port>" >&2
  exit 2
fi
webhook_secret="$DISPATCH_E2E_GITHUB_WEBHOOK_SECRET"
case "${DISPATCH_E2E_GITHUB_BODIES:-}" in
"") bodies="" ;;
1) bodies=on ;;
*)
  echo "run-github-listener.sh: DISPATCH_E2E_GITHUB_BODIES must be 1 or unset, not ${DISPATCH_E2E_GITHUB_BODIES}" >&2
  exit 2
  ;;
esac
api_token="$(openssl rand -hex 32)"
machine_id="dispatch-e2e-github-$$"
path="$PATH"
tmp="${TMPDIR:-/tmp}"
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  unset "$name" 2>/dev/null || true
done
export PATH="$path" TMPDIR="$tmp" HOME=/nonexistent XDG_CACHE_HOME=/nonexistent \
  XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent \
  NATS_URLS="$nats_urls" ENVOY_NATS_REPLICAS=1 ENVOY_WEBHOOKS=github ENVOY_VERDICT_APP_ID=1 \
  ENVOY_GITHUB_WEBHOOK_SECRET="$webhook_secret" ENVOY_API_TOKEN="$api_token" \
  ENVOY_MACHINE_ID="$machine_id" ENVOY_LISTEN_HOST=127.0.0.1 PORT=0 ENVOY_GITHUB_CI_COPIES=on
if [ -n "$bodies" ]; then export ENVOY_GITHUB_BODIES="$bodies"; fi
"$provisioner" -url "$nats_urls" >&2
exec "$listener_bin"
