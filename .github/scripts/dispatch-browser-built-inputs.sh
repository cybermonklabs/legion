#!/usr/bin/env bash
# Run a Dispatch browser target's command with the builds Bazel made for it, from its runfiles.
# Because the target declares each of them, its action key holds their bytes, and no job builds,
# uploads or downloads them outside Bazel.
set -euo pipefail

usage() {
  echo "dispatch-browser-built-inputs.sh: usage: --web-dist <runfile> --binaries <runfile> [--legacy-web-build <runfile>] [--verified-github-binaries <runfile>] -- <command> [<argument>...]" >&2
  exit 2
}

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
[ -n "$runfiles" ] || { echo "dispatch-browser-built-inputs.sh: neither TEST_SRCDIR nor RUNFILES_DIR names the runfiles" >&2; exit 2; }
resolve() {
  [ -e "$runfiles/$1" ] || { echo "dispatch-browser-built-inputs.sh: no runfile $1 under $runfiles" >&2; exit 2; }
  printf '%s/%s' "$runfiles" "$1"
}

web_dist= binaries= legacy= verified=
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  [ "$#" -ge 2 ] || usage
  case $1 in
    --web-dist) web_dist=$(resolve "$2") ;;
    --binaries) binaries=$(resolve "$2") ;;
    --legacy-web-build) legacy=$(resolve "$2") ;;
    --verified-github-binaries) verified=$(resolve "$2") ;;
    *) usage ;;
  esac
  shift 2
done
[ "${1:-}" = -- ] && [ "$#" -ge 2 ] && [ -n "$web_dist" ] && [ -n "$binaries" ] || usage
shift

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
[ -z "$legacy" ] || export DISPATCH_E2E_LEGACY_WEB_DIST=$legacy/web
if [ -n "$verified" ]; then
  export DISPATCH_E2E_LISTENER_BIN=$verified/listener
  export DISPATCH_E2E_IAP_SERVER_BIN=$verified/dispatch-iap-e2e
fi
exec "$@"
