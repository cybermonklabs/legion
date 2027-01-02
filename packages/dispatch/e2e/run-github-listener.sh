#!/usr/bin/env bash
set -euo pipefail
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
  ENVOY_MACHINE_ID="$machine_id" ENVOY_LISTEN_HOST=127.0.0.1 PORT=0 \
  ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true ENVOY_GITHUB_CI_COPIES=on ENVOY_GITHUB_REPOSITORY_CACHE=on
if [ -n "$bodies" ]; then export ENVOY_GITHUB_BODIES="$bodies"; fi
"$provisioner" -url "$nats_urls" -ci-evidence >&2
exec "$listener_bin"
