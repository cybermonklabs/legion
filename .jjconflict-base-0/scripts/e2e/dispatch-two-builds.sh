#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"

base_port=${TWO_BUILDS_BASE_PORT:-}
head_port=${TWO_BUILDS_HEAD_PORT:-}
envoy_port=${TWO_BUILDS_ENVOY_PORT:-}
two_builds_setup 'dispatch two builds e2e' "$@"

references_hold() {
  local target=$1
  shift
  local wanted found answer
  wanted=$(printf '%s\n' "$@" | sort -u)
  answer=$(call GET "/api/v1/references?to=$target") || return 2
  found=$(printf '%s' "$answer" |
    bun -e 'let data = ""; process.stdin.on("data", (chunk) => { data += chunk; }); process.stdin.on("end", () => { for (const edge of JSON.parse(data).edges ?? []) console.log((edge.node?.ref ?? "").replace(/#b-.*$/, "")); });' |
    sort -u) || return 2
  references_found=$found
  [ "$found" = "$wanted" ]
}

reconcile_seconds=''
read_reconcile_interval() {
  local block_index=$root/packages/envoy/internal/dispatch/docs/block_index.go
  reconcile_seconds=$(sed -n \
    's/^[[:space:]]*BlockIndexReconcileInterval = \([0-9]\{1,\}\) \* time\.Second$/\1/p' "$block_index")
  [[ "$reconcile_seconds" =~ ^[1-9][0-9]*$ ]] ||
    fail "could not read BlockIndexReconcileInterval from $block_index"
  note "block-index reconciliation every ${reconcile_seconds}s"
}

begin prerequisites
two_builds_prerequisites \
  "--base-commit is required: it names the commit the base build is built from (the merge base with the default branch)" \
  read_reconcile_interval
pass

begin build
two_builds_build dispatch-two-builds
pass

begin reset-database
two_builds_reset_database
pass

begin fake-envoy
two_builds_fake_envoy
pass

begin identity
two_builds_identity
pass

begin base-build
start_server base "$work/bin/dispatch-base" "$base_port"
await_start base "$base_pid" 120 "the base build to answer /healthz" \
  curl -fsS --max-time 2 "$base_url/healthz"
note "the base build serves $base_url on the schema it migrated"
pass

begin seed
target_url=$base_url
actor='"actor":{"kind":"session","id":"two-builds"}'
core_owner=core-owner@example.com
sign_in "$core_owner" || fail "the base build did not sign $core_owner in"
call_person POST /api/v1/projects '{"key":"CORE","name":"Core"}' >/dev/null ||
  fail "the base build refused the project"
note "the base build made CORE as $core_owner, signed in at its dev sign-in"
target_key=$(call POST /api/v1/issues "{\"project\":\"CORE\",\"title\":\"Warm the cache\",$actor}" | json_field key) ||
  fail "the base build refused the target issue"
host_key=$(call POST /api/v1/issues "{\"project\":\"CORE\",\"title\":\"Reference host\",$actor}" | json_field key) ||
  fail "the base build refused the host issue"
[ "$target_key" = "CORE-1" ] || fail "the first issue is $target_key, not CORE-1"
note "the base build made $target_key and $host_key"
written=$(call POST "/api/v1/issues/$host_key/comments" "{\"body\":\"Blocked on $target_key today.\",$actor}" | json_field id) ||
  fail "the base build refused the comment"
spec_edge="dispatch://$target_key/spec"
note "the base build wrote the comment $written"
pass

begin base-alone
waited=0
while [ "$waited" -lt 45 ]; do
  held=0
  references_hold "dispatch://$target_key" "$spec_edge" || held=$?
  case "$held" in
    0) ;;
    1) fail "the base build indexed the bare key it cannot read: after ${waited}s $target_key is referenced by $(echo "$references_found" | tr '\n' ' ')" ;;
    *) fail "the base build's read of $target_key's references failed after ${waited}s" ;;
  esac
  sleep 5
  waited=$((waited + 5))
done
note "after ${waited}s under the base build alone, $target_key is referenced by nothing"
pass

begin head-build
start_server head "$work/bin/dispatch-head" "$head_port"
await_start head "$head_pid" 120 "this build to answer /healthz" \
  curl -fsS --max-time 2 "$head_url/healthz"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited when this build migrated the schema"
note "this build serves $head_url on the schema it migrated forward, beside the base build"
pass

begin overlap
target_url=$base_url
second=$(call POST "/api/v1/issues/$host_key/comments" "{\"body\":\"Also blocked on $target_key.\",$actor}" | json_field id) ||
  fail "the base build refused the second comment"
kill -0 "$base_pid" 2>/dev/null || fail "the base build exited while it was writing"
note "the base build wrote $second while this build was serving"
pass

report_drain() {
  note "the last read of $target_key's references: $(printf '%s' "${references_found:-}" | tr '\n' ' ')"
  note "rows still owed this build's grammar: $(psql_env database_url -X -tAc \
    'select count(*) from refs_grammar_owed' 2>&1 | tr -d '\n')"
}

begin drained
stop_pid "$base_pid"
kill -0 "$base_pid" 2>/dev/null && fail "the base build is still running after it was stopped"
base_pid=''
target_url=$head_url
timeout_hook=report_drain
until_true $((reconcile_seconds * 2)) "$target_key to be referenced by both comments the base build wrote" \
  references_hold "dispatch://$target_key" "$spec_edge" \
  "dispatch://$host_key/comment/$written" "dispatch://$host_key/comment/$second"
timeout_hook=''
note "$target_key is referenced by $written and $second, with no command run"
pass
run_end
