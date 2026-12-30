#!/usr/bin/env bash


set -euo pipefail

usage() {
  echo "dispatch-browser-built-inputs.sh: usage: --web-dist <runfile> --binaries <runfile> [--verified-github-binaries <runfile>] -- <command> [<argument>...]" >&2
  exit 2
}

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
[ -n "$runfiles" ] || { echo "dispatch-browser-built-inputs.sh: neither TEST_SRCDIR nor RUNFILES_DIR names the runfiles" >&2; exit 2; }
resolve() {
  [ -e "$runfiles/$1" ] || { echo "dispatch-browser-built-inputs.sh: no runfile $1 under $runfiles" >&2; exit 2; }
  printf '%s/%s' "$runfiles" "$1"
}

web_dist= binaries= verified=
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  [ "$#" -ge 2 ] || usage
  case $1 in
    --web-dist) web_dist=$(resolve "$2") ;;
    --binaries) binaries=$(resolve "$2") ;;
    --verified-github-binaries) verified=$(resolve "$2") ;;
    *) usage ;;
  esac
  shift 2
done
[ "${1:-}" = -- ] && [ "$#" -ge 2 ] && [ -n "$web_dist" ] && [ -n "$binaries" ] || usage
shift

if [ -n "${BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK:-}" ]; then
  DISPATCH_E2E_CHROMIUM_NETLINK=$(resolve "$BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK")
  export DISPATCH_E2E_CHROMIUM_NETLINK
  unset DISPATCH_E2E_CHROMIUM_NETLINK_OWNED
fi
if [ -n "${BUN_RUNNER_RUNFILE_ONLY_PG_STALL_LIBRARY:-}" ]; then
  DISPATCH_E2E_PG_STALL_LIBRARY=$(resolve "$BUN_RUNNER_RUNFILE_ONLY_PG_STALL_LIBRARY")
  export DISPATCH_E2E_PG_STALL_LIBRARY
fi
if [ -n "${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:-}" ]; then
  DISPATCH_E2E_PG_TEMPLATE=$(resolve "$BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE")
  DISPATCH_E2E_PG_TEMPLATE_BIN=${PGBIN:?the PostgreSQL template needs the declared binaries}
  DISPATCH_E2E_PG_TEMPLATE_LOCALE_PATH=$(realpath "$DISPATCH_E2E_PG_TEMPLATE_BIN/../share/locale")
  export DISPATCH_E2E_PG_TEMPLATE_SERVER_BIN=$binaries/dispatch
  export DISPATCH_E2E_PG_TEMPLATE_WEB_DIST=$web_dist
  export DISPATCH_E2E_PG_TEMPLATE DISPATCH_E2E_PG_TEMPLATE_BIN DISPATCH_E2E_PG_TEMPLATE_LOCALE_PATH
fi

connections=$("$binaries/connections")
[[ $connections =~ ^[1-9][0-9]*$ ]] || {
  echo "dispatch-browser-built-inputs.sh: $binaries/connections printed '$connections', not a positive whole number" >&2
  exit 1
}
export DISPATCH_E2E_WEB_DIST=$web_dist
export DISPATCH_E2E_SERVER_BIN=$binaries/dispatch
export DISPATCH_E2E_ISSUER_BIN=$binaries/dev-oidc-issuer
export DISPATCH_E2E_BROKER_BIN_DIR=$binaries
export DISPATCH_E2E_PG_CONNECTIONS=$connections
if [ -n "$verified" ]; then
  export DISPATCH_E2E_LISTENER_BIN=$verified/listener
  export DISPATCH_E2E_IAP_SERVER_BIN=$verified/dispatch-iap-e2e
fi
exec "$@"
