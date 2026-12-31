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
  watch_sign_in "$test_dir/$1"
  stand_in_curl
  local program
  for program in gh gcloud psql; do stand_in "$program" <<<'exit 1'; done
  stand_in bun <<<'echo "{\"key\": \"CORE-1\", \"said\": \"Created CORE-1: a title\"}"'
  export DISPATCH_TOKEN_FILE=$watch/given/token DISPATCH_URL=http://dispatch.example.test
  echo '{"priorities": [{"id": 1, "work": {"by_status": {"todo": 1}}}]}' >"$watch/given/answer"
}

refused_driver() (
  prepare "$1-refused"
  echo 503 >"$watch/given/status"
  shift
  env -u DISPATCH_TOKEN PROJECT=CORE ISSUE=CORE-1 DEV_SIGNIN_LOGIN=alice DISPATCH_DEFAULT_ASSIGNEE=alice \
    MERGE_SHA=0123456789abcdef0123456789abcdef01234567 LOGGING_PROJECT=example-project READS_DIR="$watch/kept/work" \
    STORE_DSN=postgres://127.0.0.1:1/none DISPATCH_E2E_SERVER_BIN="$watch/bin/bun" "$@" >"$watch/output" 2>&1 && status=0 || status=$?
  FAIL=0
  check "$driver: a refused call ends it" "$([ "$status" -ne 0 ] && echo true || echo false)"
  want_no_sign_in_kept "$driver, refused" none
  [ "$FAIL" -eq 0 ] || sed 's/^/    /' "$watch/output"
  exit "$FAIL"
)

lines_run() {
  local script=$1 lines=$2 calls=$3
  {
    printf 'set -u\nwatch=%q here=%q\n' "$watch" "$here"
    echo 'command_not_found_handle() { :; }'
    echo 'lacking() { :; }'
    echo 'pass() { :; }'
    echo 'fail() { echo "$*" >&2; exit 1; }'
    sed -n "$lines"';/^cleanup() {$/,/^}$/p;/^trap .* \(EXIT\|TERM\)$/p' "$here/$script"
    printf '%s\n' "$calls"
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
  lines_run block-graph.sh \
    '/^request() {$/,/^}$/p; /^send() /p; /^body() /p; /^want_status() {$/,/^}$/p' \
    "$own_bearer"'
     ask="" child="" key="" source_path=""
     send GET /api/v1/issues
     want_status 200 A1 "the issues"'
}
replace_blocks() {
  echo '{"version": 3}' >"$watch/given/answer"
  lines_run replace-blocks.sh '/^version_of() {$/,/^}$/p' \
    "$own_bearer"'
     issue_key=CORE-1
     version_of one "the version"
     [ "$version" = 3 ]'
}
document_upload() {
  echo '{"token": "the token of the document"}' >"$watch/given/answer"
  : >"$watch/given/refuse-unsigned"
  lines_run premortem-risks.sh '/^upload() {$/,/^}$/p' \
    '. "$here/lib.sh"
     want_status() { [ "$status" = 200 ] || fail "$2" "$3" "HTTP $status"; }
     token=$(<"$DISPATCH_TOKEN_FILE") base=$DISPATCH_URL session=one key=CORE-1 keys=() max_time_s=5
     work_dir
     echo text >"$work/plan.md"
     upload A1 "a document" plan.md "$work/plan.md"'
}
graph_sizing() {
  if [ "$1" = 200 ]; then
    echo '{"timeSeries": [{"points": [{"interval": {"endTime": "2026-01-02T00:00:00Z"}, "value": {"doubleValue": 1}}]}]}'
  else
    echo '{"timeSeries": [{"points": [{"interval": {"endTime": "no day"}}]}]}'
  fi >"$watch/given/signed-answer"
  jq -Rc '{access_token: .}' "$watch/given/token" >"$watch/given/answer"
  echo 200 >"$watch/given/status"
  lines_run graph-sizing.sh '/^google=/p; /^work=/p; /^google_identity() {$/,/^}$/p; /^read_production_series() {$/,/^}$/p' \
    'key="" metadata_token_url=http://metadata.example.test production_metric=m production_database_id=d production_project=p
     production_start=s production_end=e
     google_identity a && read_production_series b'
}
outside_agent_tailnet() {
  export OUTSIDE_FULL_COOKIE_FILE=$watch/given/cookie OUTSIDE_SWEEP_FULL_TOKEN_FILE=$watch/given/token \
    OUTSIDE_TAILNET_DISPATCH_URL=http://dispatch.example.test OUTSIDE_PEER_AGENT_DIR=$watch/given
  sed 's/^/session=/' "$watch/given/token" >"$watch/given/cookie"
  cp "$watch/given/token" "$watch/given/models.yml"
  stand_in omp <<<'grep -qF -- "$sign_in" "$HOME/.omp/agent/models.yml" && echo signed >>"$watch/calls"'
  lines_run outside-agent-tailnet.sh \
    '/^work_root=/p; /^secrets=$(/p; /^\[ -z "$secrets" \] || work=/p; /^work=$(/p; /^browser_header=/p; /^browser_problem=/,/^}$/p; /^token_header=/p' \
    '. "$here/outside-agent-grants.sh"
     . "$here/outside-agent-peer.sh"
     background="" peer_tmux="" added_person="" left="" peer_problem=""
     token_setup
     whoami=$(browser GET /api/v1/whoami "$work/whoami.json")
     issues=$(full_token_get /api/v1/issues "$work/issues.json")
     peer_home_make
     HOME=$peer_home omp
     [ "$whoami$issues$peer_problem" = 200200 ]'
}
outside_agent_public() {
  stand_in dispatch <<<'cat "$watch/given/token" >"$HOME/.config/legion/login"; curl -H "@$HOME/.config/legion/login" -w "%{http_code}" http://dispatch.example.test | grep -q 200'
  lines_run outside-agent-public.sh \
    '/^work=.*$/p; /^secrets=/p; /^nonce=/p; /^\[ -z "$secrets" \] || work=/p; /^home=/,/^fi$/p' \
    'background="" tmux_socket=""
     mkdir -p "$home/.config/legion"
     HOME=$home dispatch'
}

tool() (
  local name=$1 code=$2 folders=$3 what="${1//_/-}, answered $2" status=0 want=0 term=''
  case $code in
    200) ;;
    TERM) code=200 want=143 term=1 what="${name//_/-}, ended by SIGTERM" ;;
    *) want=1 ;;
  esac
  prepare "$name-$2"
  echo "$code" >"$watch/given/status"
  "$name" "$code" >"$watch/output" 2>&1 || status=$?
  FAIL=0
  [ -n "$term" ] || status=$((status != 0))
  check "$what: it ended as the answer says" "$(is "$status" "$want")"
  [ -z "$term" ] || want_ended_by_term "$what"
  want_no_sign_in_kept "$what" "$folders"
  [ "$FAIL" -eq 0 ] || sed 's/^/    /' "$watch/output"
  exit "$FAIL"
)

count() { if "$@"; then PASS=$((PASS + 1)); else FAIL=$((FAIL + 1)); fi; }

for driver in block-coverage create-document file-views lens-invocation lens-trigger node-author \
  node-state-values node-visibility page-reads-replay premortem-conversion premortem-risks verification; do
  count refused_driver "$driver" bash "$here/$driver.sh"
done
for name in graph_sizing outside_agent_tailnet outside_agent_public; do
  for code in 200 503 TERM; do count tool "$name" "$code" folder; done
done
for code in 200 503; do
  for name in shared_calls block_graph replace_blocks document_upload; do count tool "$name" "$code" none; done
done
summary "no acceptance driver keeps a sign-in in a saved folder"
