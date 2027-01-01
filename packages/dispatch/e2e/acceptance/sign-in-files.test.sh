#!/usr/bin/env bash
# shellcheck disable=SC2016 # the sed patterns and the calls hold the drivers' own variables
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/../../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/sign-in-watch.sh
. "$root/bazel/sh/sign-in-watch.sh"
test_dir=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/sign-in-files.XXXXXXXX")
trap 'rm -rf -- "$test_dir"' EXIT

prepare() {
  stand_in_curl
  local program
  for program in gh gcloud psql; do stand_in "$program" <<<'exit 1'; done
  stand_in bun <<<'echo "{\"key\": \"CORE-1\", \"said\": \"Created CORE-1: a title\"}"'
  export DISPATCH_TOKEN_FILE=$watch/given/token DISPATCH_URL=http://dispatch.example.test
  echo '{"items": [{"id": 1, "work": {"by_status": {"todo": 1}}}], "total": 1}' >"$watch/given/answer"
}

driver() {
  env -u DISPATCH_TOKEN PROJECT=CORE ISSUE=CORE-1 DEV_SIGNIN_LOGIN=alice DISPATCH_DEFAULT_ASSIGNEE=alice \
    MERGE_SHA=0123456789abcdef0123456789abcdef01234567 LOGGING_PROJECT=example-project READS_DIR="$watch/kept/work" \
    STORE_DSN=postgres://127.0.0.1:1/none DISPATCH_E2E_SERVER_BIN="$watch/bin/bun" bash "$here/$1.sh"
}

# verification.sh gives roles through the fake broker of the loopback harness, so it refuses any
# other server before its first request (require_role_holder_harness in lib.sh). Its run names
# that harness; the stand-in curl answers it all the same.
harness_driver() {
  export DISPATCH_E2E_PORT=1 FAKE_BROKER_PORT=2 DISPATCH_URL=http://127.0.0.1:1
  driver "$@"
}

lines_run() {
  local script=$1 calls=$2 lines
  shift 2
  lines=$(lines_of "$here/$script" "$@") || exit 1
  {
    printf 'set -u\nwatch=%q here=%q\n' "$watch" "$here"
    echo 'command_not_found_handle() { :; }'
    echo 'lacking() { :; }'
    echo 'pass() { :; }'
    echo 'fail() { echo "$*" >&2; exit 1; }'
    sed -n '/^cleanup() {$/,/^}$/p; /^trap .* \(EXIT\|TERM\)$/p' "$here/$script"
    printf '%s\n' "$lines" "$calls"
    [ -z "${term:-}" ] || end_by_term
  } >"$watch/lines.sh"
  bash "$watch/lines.sh"
}

shared_calls() {
  printf 'set -euo pipefail\nbase=%s token=%s\n. %q\n%s\n' "$DISPATCH_URL" "$(<"$DISPATCH_TOKEN_FILE")" "$here/lib.sh" \
    'work_dir; trap '\''rm -rf "$work"'\'' EXIT; max_time_s=5; request driver GET /api/v1/issues; [[ $status == 200 ]]; largest_priority' |
    bash
}
own_bearer='eval "$(sed -n "/^bearer() /p" "$here/lib.sh")"
  token=$(<"$DISPATCH_TOKEN_FILE") base=$DISPATCH_URL work=$(mktemp -d)'
block_graph() {
  lines_run block-graph.sh "$own_bearer"'
     ask="" child="" key="" source_path=""
     send GET /api/v1/issues
     want_status 200 A1 "the issues"' \
    '/^request() {$/,/^}$/' '/^send() /' '/^body() /' '/^want_status() {$/,/^}$/'
}
replace_blocks() {
  echo '{"version": 3}' >"$watch/given/answer"
  lines_run replace-blocks.sh "$own_bearer"'
     issue_key=CORE-1
     version_of one "the version"
     [ "$version" = 3 ]' '/^version_of() {$/,/^}$/'
}
document_upload() {
  echo '{"token": "the token of the document"}' >"$watch/given/answer"
  : >"$watch/given/refuse-unsigned"
  lines_run premortem-risks.sh '. "$here/lib.sh"
     want_status() { [ "$status" = 200 ] || fail "$2" "$3" "HTTP $status"; }
     token=$(<"$DISPATCH_TOKEN_FILE") base=$DISPATCH_URL session=one key=CORE-1 keys=() max_time_s=5
     work_dir
     echo text >"$work/plan.md"
     upload A1 "a document" plan.md "$work/plan.md"' '/^upload() {$/,/^}$/'
}
graph_sizing() {
  local end='2026-01-02T00:00:00Z'
  [ "$1" = 200 ] || end='no day'
  jq -n --arg end "$end" '{timeSeries: [{points: [{interval: {endTime: $end}, value: {doubleValue: 1}}]}]}' >"$watch/given/signed-answer"
  jq -Rc '{access_token: .}' "$watch/given/token" >"$watch/given/answer"
  lines_run graph-sizing.sh 'key="" metadata_token_url=http://metadata.example.test production_metric=m production_database_id=d production_project=p
     production_start=s production_end=e
     google_identity a && read_production_series b' \
    '/^google=/' '/^work=/' '/^google_identity() {$/,/^}$/' '/^read_production_series() {$/,/^}$/'
}

outside_agent_tailnet() {
  export OUTSIDE_FULL_COOKIE_FILE=$watch/given/cookie OUTSIDE_SWEEP_FULL_TOKEN_FILE=$watch/given/token \
    OUTSIDE_TAILNET_DISPATCH_URL=http://dispatch.example.test OUTSIDE_PEER_AGENT_DIR=$watch/given
  sed 's/^/session=/' "$watch/given/token" >"$watch/given/cookie"
  cp "$watch/given/token" "$watch/given/models.yml"
  : >"$watch/given/refuse-unsigned"
  stand_in omp <<<'grep -qF -- "$sign_in" "$HOME/.omp/agent/models.yml" && echo signed >>"$watch/calls"'
  lines_run outside-agent-tailnet.sh '. "$here/outside-agent-grants.sh"
     . "$here/outside-agent-peer.sh"
     peer_problem=""
     token_setup
     whoami=$(browser GET /api/v1/whoami "$work/whoami.json")
     issues=$(full_token_get /api/v1/issues "$work/issues.json")
     peer_home_make
     HOME=$peer_home omp
     [ "$whoami$issues$peer_problem" = 200200 ]' \
    "/^background=''/,/^added_person=''/" '/^work_root=/' '/^secrets=$(/' '/^\[ -z "$secrets" \] || work=/' '/^browser_problem=/,/^}$/'
}
outside_agent_public() {
  stand_in dispatch <<<'cat "$watch/given/token" >"$HOME/.config/legion/login"; curl -H "@$HOME/.config/legion/login" -w "%{http_code}" http://dispatch.example.test | grep -q 200'
  lines_run outside-agent-public.sh 'HOME=$home dispatch' \
    "/^tmux_socket=''/,/^background=''/" '/^nonce=/' '/^secrets=$(/' '/^\[ -z "$secrets" \] || work=/' '/^home=/,/^fi$/'
}

for driver in block-coverage create-document file-views lens-invocation lens-trigger node-author \
  node-state-values node-visibility page-reads-replay premortem-conversion premortem-risks; do
  count watched_run "$driver" 503 none driver "$driver"
done
count watched_run verification 503 none harness_driver verification
for name in outside_agent_tailnet outside_agent_public; do
  for answer in 200 503 TERM; do count watched_run "$name" "$answer" folder "$name"; done
done
count watched_run graph_sizing 200 folder graph_sizing 200
count watched_run graph_sizing unusable folder graph_sizing unusable
count watched_run graph_sizing TERM folder graph_sizing 200
for answer in 200 503; do
  for name in shared_calls block_graph replace_blocks document_upload; do count watched_run "$name" "$answer" none "$name"; done
done
summary "no acceptance driver keeps a sign-in in a saved folder"
