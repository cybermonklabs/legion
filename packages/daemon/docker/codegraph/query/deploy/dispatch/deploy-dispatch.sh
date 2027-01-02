#!/usr/bin/env bash
# Makes the hosted CodeGraph query service (INFRA-6812) answer in cluster dispatch, where Legion issue
# pods run, at the URL it has in theorem-us-central1: http://codegraph-query.engineering.svc.cluster.local:8080.
# Applies central-ilb.yaml (an internal load balancer with global access) to theorem-us-central1/engineering,
# waits for its address, and applies forwarder.yaml with that address to dispatch/engineering.
# deploy.sh runs it after each deploy (and with --dry-run on a dry run).
#
#   deploy-dispatch.sh [--dry-run]
#
# CODEGRAPH_QUERY_CONTEXT names the server's cluster (default theorem-us-central1) and
# CODEGRAPH_QUERY_DISPATCH_CONTEXT the forwarder's (default dispatch; empty: do nothing).
set -euo pipefail

CENTRAL=${CODEGRAPH_QUERY_CONTEXT:-theorem-us-central1}
DISPATCH=${CODEGRAPH_QUERY_DISPATCH_CONTEXT-dispatch}
NAMESPACE=engineering
FIELD_MANAGER=codegraph-query-deploy
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
dry_run=0

die() { echo "deploy-dispatch.sh: $*" >&2; exit 1; }

case "${1:-}" in
  '') ;;
  --dry-run) dry_run=1 ;;
  -h | --help) sed -n '2,12p' "$0"; exit 0 ;;
  *) die "unknown argument $1" ;;
esac
[ -n "$DISPATCH" ] || { echo "deploy-dispatch.sh: CODEGRAPH_QUERY_DISPATCH_CONTEXT is empty; nothing to do" >&2; exit 0; }
[ "$DISPATCH" != "$CENTRAL" ] || { echo "deploy-dispatch.sh: the server runs in $CENTRAL itself; its own Service serves there; nothing to do" >&2; exit 0; }

# Succeeds for an RFC 1918 IPv4 address alone: an internal load balancer has no other kind, so any other
# address means the load balancer is not internal. test/deploy-dispatch.test.mjs runs these one-line functions.
lb_address_ok() { local a=$1 IFS=.; local -a o; [[ $a =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]] || return 1; read -ra o <<< "$a"; for x in "${o[@]}"; do [ "$((10#$x))" -le 255 ] || return 1; done; [ "${o[0]}" = 10 ] || { [ "${o[0]}" = 172 ] && [ "$((10#${o[1]}))" -ge 16 ] && [ "$((10#${o[1]}))" -le 31 ]; } || { [ "${o[0]}" = 192 ] && [ "${o[1]}" = 168 ]; }; }
render_forwarder() { local s; s=$(sed -e "s|@UPSTREAM@|$2|g" "$1" | sha256sum | cut -d' ' -f1); sed -e "s|@UPSTREAM@|$2|g" -e "s|@FORWARDER_SHA256@|$s|g" "$1"; }

in_ctx() { local ctx=$1; shift; kubectl --context "$ctx" --namespace "$NAMESPACE" "$@"; }
apply_in() { local ctx=$1; shift; in_ctx "$ctx" apply --server-side --force-conflicts --field-manager="$FIELD_MANAGER" "$@"; }
lb_address() { in_ctx "$CENTRAL" get service codegraph-query-ilb --ignore-not-found -o jsonpath='{.status.loadBalancer.ingress[*].ip}'; }

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

if [ "$dry_run" = 1 ]; then
  apply_in "$CENTRAL" --dry-run=server -f "$here/central-ilb.yaml"
  address=$(lb_address)
  # Before the first deploy there is no address yet; check the forwarder with a stand-in one.
  [ -n "$address" ] || address=10.0.0.1
  render_forwarder "$here/forwarder.yaml" "${address%% *}:8080" > "$work/forwarder.yaml"
  apply_in "$DISPATCH" --dry-run=server -f "$work/forwarder.yaml"
  exit 0
fi

apply_in "$CENTRAL" -f "$here/central-ilb.yaml"
deadline=$(( $(date +%s) + 600 ))
until address=$(lb_address) && [ -n "$address" ]; do
  [ "$(date +%s)" -lt "$deadline" ] || die "Service codegraph-query-ilb in $CENTRAL got no address within 10 minutes"
  sleep 10
done
for a in $address; do lb_address_ok "$a" || die "Service codegraph-query-ilb in $CENTRAL has the address $a, which is not internal; stopping"; done
address=${address%% *}
echo "deploy-dispatch.sh: internal load balancer $address:8080 in $CENTRAL" >&2

render_forwarder "$here/forwarder.yaml" "$address:8080" > "$work/forwarder.yaml"
! grep -n '@[A-Z_0-9]*@' "$work/forwarder.yaml" || die "forwarder.yaml has a field deploy-dispatch.sh does not fill"
apply_in "$DISPATCH" -f "$work/forwarder.yaml"
in_ctx "$DISPATCH" rollout status deployment/codegraph-query-forwarder --timeout=10m
echo "deploy-dispatch.sh: $DISPATCH serves http://codegraph-query.$NAMESPACE.svc.cluster.local:8080 through $address:8080" >&2
