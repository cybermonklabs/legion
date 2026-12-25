#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

case "${1:-pass}" in
  pass|compaction|checkpoint|empty) control=none ;;
  delete_count_fence_off|capability_check_off|generation_check_off) control=$1 ;;
  *) printf 'Usage: %s [pass|delete_count_fence_off|capability_check_off|generation_check_off|compaction|checkpoint|empty]\n' "$0" >&2; exit 2 ;;
esac
case_name=${1:-pass}

cd -- "$(dirname -- "$0")/../.."
acceptance=e2e/acceptance
if [[ ${DISPATCH_E2E_REUSE_SERVERS:-} != 1 ]]; then
  : "${DISPATCH_E2E_SERVER_BIN:?A prebuilt Dispatch test server is required}"
  : "${DISPATCH_E2E_WEB_DIST:?A prebuilt Dispatch web bundle is required}"
  unset DATABASE_URL DISPATCH_E2E_PORT DISPATCH_E2E_NATS_URLS
  exec env DISPATCH_E2E_REAL_BROKER=0 DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_SIGNIN= \
    DISPATCH_E2E_IDENTITY=cookie \
    DISPATCH_TEST_SETTLE_DELAY=5s \
    DISPATCH_E2E_PG_BIN="${PGBIN:-${DISPATCH_E2E_PG_BIN:-}}" \
    DISPATCH_E2E_DOCUMENT_DELETE_MODE="project:SDCHECK" \
    bash "$acceptance/with-harness.sh" bash "$acceptance/production-delete-test-stack.sh" "$case_name"
fi
if [[ -n ${DISPATCH_E2E_PG_BIN:-} ]]; then
  export PATH="$DISPATCH_E2E_PG_BIN:$PATH"
fi

if [[ ! ${DISPATCH_E2E_PORT:-} =~ ^[1-9][0-9]{0,4}$ || ${DISPATCH_E2E_PROCESSES:-1} != 1 || ${DISPATCH_E2E_STACK_COUNT:-} != 1 ]]; then
  printf 'A private, single-process with-harness.sh stack is required.\n' >&2
  exit 2
fi
: "${DATABASE_URL:?with-harness.sh must supply a disposable database}"
export DISPATCH_URL="http://127.0.0.1:$DISPATCH_E2E_PORT" DISPATCH_CHECK_MODE=test
export DISPATCH_CHECK_PROJECT=SDCHECK DISPATCH_CHECK_CONTROL="$control" DISPATCH_CHECK_DATABASE_URL="$DATABASE_URL"
unset DISPATCH_CHECK_BEARER
root=${DISPATCH_CHECK_EVIDENCE_DIR:-${TEST_UNDECLARED_OUTPUTS_DIR:-${TMPDIR:-/tmp}}}
root=$(cd -- "$root" && pwd)
export DISPATCH_CHECK_DIR
DISPATCH_CHECK_DIR=$(mktemp -d "$root/safe-delete-$case_name.XXXXXXXX")
printf 'Test stack evidence: %s\n' "$DISPATCH_CHECK_DIR"

call_hook() {
  local method=$1 path=$2 body=$3 observed
  observed=$(bun -e '
    const [method, path, body] = process.argv.slice(1);
    const response = await fetch(new URL(path, process.env.DISPATCH_URL), {
      method, body, redirect: "error", signal: AbortSignal.timeout(30_000),
      headers: { Authorization: "Bearer e2e-token", "Content-Type": "application/json" },
    });
    console.log(response.status);
  ' -- "$method" "$path" "$body")
  printf '%s %s -> %s\n' "$method" "$path" "$observed"
  [[ $observed == 204 ]]
}

switches='{}'
if [[ $control != none ]]; then
  switches=$(jq -cn --arg name "$control" '{($name):true}')
fi
call_hook PUT /api/v1/artifacts/_test/safe-delete "$switches"
step1=0
bash "$acceptance/production-delete-check.sh" || step1=$?
if [[ $step1 != 4 ]]; then
  printf 'NORESULT: Command 1 exited %s instead of 4 (read pending).\n' "$step1" >&2
  exit 1
fi

scenario=$DISPATCH_CHECK_DIR/scenario.json
ids=$(jq -er '[.documents[].artifactId] | select(length == 2 and (unique | length == 2)) | select(all(test("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"))) | .[]' "$scenario")
mapfile -t documents <<< "$ids"
case "$case_name" in
  compaction)
    for id in "${documents[@]}"; do
      bun "$acceptance/production-stack-read-control.ts" "$case_name" "$id"
      if ! call_hook POST "/api/v1/artifacts/$id/_test/compact" '{}'; then
        printf 'UNKNOWN: The compaction hook did not confirm one row for %s.\n' "$id" >&2
        exit 3
      fi
    done
    ;;
  checkpoint|empty)
    bun "$acceptance/production-stack-read-control.ts" "$case_name" "${documents[0]}"
    ;;
esac

slug=$(bash "$acceptance/production-read-request.sh" "$scenario")
if [[ -z $slug ]]; then
  printf 'NORESULT: Command 2 did not produce an output slug.\n' >&2
  exit 1
fi
bash "$acceptance/production-read-wait.sh" "$slug"
step4=0
bun "$acceptance/decode-updates.ts" --from-artifact "$slug" || step4=$?
final=$DISPATCH_CHECK_DIR/final.json
for file in "$scenario" "$final"; do
  [[ -r $file ]] || continue
  record=$(jq -c . "$file")
  if [[ $record =~ dsp_[a-zA-Z0-9_-]{43} ]]; then
    printf 'Test evidence contains a credential-shaped value and cannot be printed.\n' >&2
    exit 1
  fi
  printf '%s %s\n' "${file##*/}" "$record"
done
for file in "$DISPATCH_CHECK_DIR/doc-updates-read.sql" "$DISPATCH_CHECK_DIR/$slug.stdout"; do
  printf '%s base64 %s\n' "${file##*/}" "$(jq -Rrs @base64 "$file")"
done

assert_documents() {
  jq -e --arg page "${documents[0]}" --argjson ids "$(jq -c '[.documents[].artifactId] | sort' "$scenario")" \
    "([.documents[].artifactId] | sort) == \$ids and ($1)" "$final" >/dev/null
}

assert_read_control() {
  assert_documents "all(.documents[]; if .artifactId == \$page then ($1) else
    .rows > 0 and .checkpoint == false and .texts.A == true and .texts.C == true end)"
}

expect_status() {
  if [[ $step4 != "$1" ]]; then
    printf 'FAIL: %s produced decoder exit %s, expected %s.\n' "$case_name" "$step4" "$1" >&2
    exit 1
  fi
}
marker=
case "$case_name" in
  pass)
    expect_status 0
    assert_documents 'all(.documents[]; .rows > 0 and .checkpoint == false)'
    ;;
  compaction)
    expect_status 0
    assert_documents 'all(.documents[]; .rows == 1 and .checkpoint == false)'
    ;;
  checkpoint)
    expect_status 3
    assert_read_control '.checkpoint == true and .rows > 0'
    ;;
  empty)
    expect_status 3
    assert_read_control '.rows == 0 and .checkpoint == false'
    ;;
  delete_count_fence_off) marker=B ;;
  capability_check_off) marker=D ;;
  generation_check_off) marker=E ;;
esac

if [[ -n $marker ]]; then
  if [[ $step4 == 5 ]]; then exit 5; fi
  expect_status 1
  if [[ $marker == D ]]; then
    jq -e 'all(.documents[]; .rawSocket.status == 101 and
      .rawSocket.scope == "read-write" and .rawSocket.sent == true)' "$scenario" >/dev/null
  fi
  assert_documents "all(.documents[]; .texts.$marker == true)"
fi
printf 'PASS: %s produced the expected decoder exit %s.\n' "$case_name" "$step4"
