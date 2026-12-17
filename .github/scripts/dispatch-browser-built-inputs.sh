#!/usr/bin/env bash
# Run a Dispatch browser target's command with the builds Bazel made for it, from its runfiles.
#
#   .github/scripts/dispatch-browser-built-inputs.sh --web-dist <runfile> --binaries <runfile> \
#     [--legacy-web-build <runfile>] [--second-web-dist <runfile>] \
#     [--verified-github-binaries <runfile>] -- <command> [<argument>...]
#
# Each <runfile> is a path under the test's runfiles, as a BUILD file's $(rlocationpath) writes
# it: --web-dist //packages/dispatch:web_dist, this tree's web app; --binaries
# //packages/envoy:dispatch_e2e_binaries, the directory of the suite's Go programs; for a
# full-lane shard, --legacy-web-build //packages/dispatch:legacy_web_dist, the historical web
# app's `web/` with its `COMMIT` beside it; for the tab-updates row,
# --second-web-dist //packages/dispatch:web_dist_second, a second build of this tree's web app
# whose entry chunk differs; and, for the verified GitHub rows,
# --verified-github-binaries //packages/envoy:dispatch_e2e_verified_github_binaries, the webhook
# listener with its fixturebuckets and the signed-IAP server. The script exports what the harness
# reads in their place, each an absolute path:
#   DISPATCH_E2E_WEB_DIST         the web dist (packages/dispatch/e2e/harness-processes.ts)
#   DISPATCH_E2E_SERVER_BIN       the server (e2e/run-server.sh)
#   DISPATCH_E2E_ISSUER_BIN       the sign-in issuer (e2e/run-signin-issuer.sh)
#   DISPATCH_E2E_BROKER_BIN_DIR   the broker's commands and natsd (e2e/run-broker.sh, e2e/harness-bus.ts)
#   DISPATCH_E2E_PG_CONNECTIONS   what the binaries' `connections` prints (e2e/harness-postgres.ts)
#   DISPATCH_E2E_LEGACY_WEB_DIST  the historical web dist, with --legacy-web-build (e2e/legacy-web-dist.ts)
#   DISPATCH_E2E_SECOND_WEB_DIST  the second build of this tree's web dist, with --second-web-dist
#                                 (e2e/tab-updates.multiprocess.e2e.ts's target hands it to Dispatch B)
#   DISPATCH_E2E_LISTENER_BIN     the webhook listener, with --verified-github-binaries (e2e/run-github-listener.sh)
#   DISPATCH_E2E_IAP_SERVER_BIN   the signed-IAP server, with --verified-github-binaries (e2e/iap-pair.ts)
# Because the target declares each of them, its action key holds their bytes, and no job builds,
# uploads or downloads them outside Bazel.
set -euo pipefail

usage() {
  echo "dispatch-browser-built-inputs.sh: usage: --web-dist <runfile> --binaries <runfile> [--legacy-web-build <runfile>] [--second-web-dist <runfile>] [--verified-github-binaries <runfile>] -- <command> [<argument>...]" >&2
  exit 2
}

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
[ -n "$runfiles" ] || { echo "dispatch-browser-built-inputs.sh: neither TEST_SRCDIR nor RUNFILES_DIR names the runfiles" >&2; exit 2; }
resolve() {
  [ -e "$runfiles/$1" ] || { echo "dispatch-browser-built-inputs.sh: no runfile $1 under $runfiles" >&2; exit 2; }
  printf '%s/%s' "$runfiles" "$1"
}

web_dist= binaries= legacy= second= verified=
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  [ "$#" -ge 2 ] || usage
  case $1 in
    --web-dist) web_dist=$(resolve "$2") ;;
    --binaries) binaries=$(resolve "$2") ;;
    --legacy-web-build) legacy=$(resolve "$2") ;;
    --second-web-dist) second=$(resolve "$2") ;;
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
[ -z "$second" ] || export DISPATCH_E2E_SECOND_WEB_DIST=$second
if [ -n "$verified" ]; then
  export DISPATCH_E2E_LISTENER_BIN=$verified/listener
  export DISPATCH_E2E_IAP_SERVER_BIN=$verified/dispatch-iap-e2e
fi
exec "$@"
