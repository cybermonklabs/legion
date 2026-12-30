#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

case "${1:-pass}" in
  pass|compaction|checkpoint|empty|staging-on|staging-project) control=none ;;
  delete_count_fence_off|capability_check_off|generation_check_off) control=$1 ;;
  *) printf 'Usage: %s [pass|delete_count_fence_off|capability_check_off|generation_check_off|compaction|checkpoint|empty|staging-on|staging-project]\n' "$0" >&2; exit 2 ;;
esac
case_name=${1:-pass}
flag=project:SDCHECK
if [[ $case_name == staging-on ]]; then flag=on; fi

cd -- "$(dirname -- "$0")/../.."
acceptance=e2e/acceptance
source "$acceptance/production-process-env.sh"
tools_env=()
base_process_env tools_env
if [[ ${DISPATCH_E2E_REUSE_SERVERS:-} != 1 ]]; then
  : "${DISPATCH_E2E_SERVER_BIN:?A prebuilt Dispatch test server is required}"
  : "${DISPATCH_E2E_WEB_DIST:?A prebuilt Dispatch web bundle is required}"
  if [[ $case_name == staging-* ]]; then
    : "${TEST_SRCDIR:?Run the staging smoke with Bazel}"
    : "${BUN_RUNNER_RUNFILE_ONLY_STAGING_BINARY:?The stamped fixture server is required}"
    staged="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_STAGING_BINARY/dispatch"
    [[ -x $staged ]]
    DISPATCH_CHECK_S1_DIGEST=$(sha256sum "$DISPATCH_E2E_SERVER_BIN")
    DISPATCH_CHECK_S2_DIGEST=$(sha256sum "$staged")
    export DISPATCH_CHECK_S1_DIGEST="sha256:${DISPATCH_CHECK_S1_DIGEST%% *}"
    export DISPATCH_CHECK_S2_DIGEST="sha256:${DISPATCH_CHECK_S2_DIGEST%% *}"
    export DISPATCH_E2E_SERVER_BIN="$staged"
  fi
  harness_env=()
  append_process_env harness_env TEST_SRCDIR TEST_UNDECLARED_OUTPUTS_DIR DISPATCH_CHECK_EVIDENCE_DIR \
    DISPATCH_CHECK_S1_DIGEST DISPATCH_CHECK_S2_DIGEST DISPATCH_CHECK_CHROMIUM_EXECUTABLE \
    DISPATCH_E2E_SERVER_BIN DISPATCH_E2E_WEB_DIST DISPATCH_E2E_PG_IMAGE DISPATCH_E2E_SUPERVISED_STACK \
    DISPATCH_E2E_PG_CONNECTIONS \
    PLAYWRIGHT_BROWSERS_PATH PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS DOCKER_HOST CI
  exec env -i "${tools_env[@]}" "${harness_env[@]}" \
    DISPATCH_E2E_REAL_BROKER=0 DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_SIGNIN= \
    DISPATCH_E2E_IDENTITY=cookie \
    DISPATCH_E2E_PG_BIN="${PGBIN:-${DISPATCH_E2E_PG_BIN:-}}" \
    DISPATCH_E2E_DOCUMENT_DELETE_MODE="$flag" \
    bash "$acceptance/with-harness.sh" bash "$acceptance/production-delete-test-stack.sh" "$case_name"
fi
if [[ -n ${DISPATCH_E2E_PG_BIN:-} ]]; then
  export PATH="$DISPATCH_E2E_PG_BIN:$PATH"
fi
tools_env=()
base_process_env tools_env

if [[ ! ${DISPATCH_E2E_PORT:-} =~ ^[1-9][0-9]{0,4}$ || ${DISPATCH_E2E_PROCESSES:-1} != 1 || ${DISPATCH_E2E_STACK_COUNT:-} != 1 ]]; then
  printf 'A private, single-process with-harness.sh stack is required.\n' >&2
  exit 2
fi
export DISPATCH_URL="http://127.0.0.1:$DISPATCH_E2E_PORT" DISPATCH_CHECK_MODE=test
export DISPATCH_CHECK_PROJECT=SDCHECK DISPATCH_CHECK_CONTROL="$control"
unset DISPATCH_CHECK_KUBE_CONTEXT DISPATCH_CHECK_BEARER DISPATCH_CHECK_DATABASE_URL
export DISPATCH_CHECK_TEST_COMPACTION=0
if [[ $case_name == compaction ]]; then DISPATCH_CHECK_TEST_COMPACTION=1; fi
unset DISPATCH_CHECK_BEARER
root=${DISPATCH_CHECK_EVIDENCE_DIR:-${TEST_UNDECLARED_OUTPUTS_DIR:-${TMPDIR:-/tmp}}}
root=$(cd -- "$root" && pwd)
export DISPATCH_CHECK_DIR
DISPATCH_CHECK_DIR=$(mktemp -d "$root/safe-delete-$case_name.XXXXXXXX")
printf 'Test stack evidence: %s\n' "$DISPATCH_CHECK_DIR"
scenario_env=()
append_process_env scenario_env DISPATCH_URL DISPATCH_CHECK_MODE DISPATCH_CHECK_DIR DISPATCH_CHECK_PROJECT \
  DISPATCH_CHECK_CONTROL DISPATCH_CHECK_TEST_COMPACTION DISPATCH_CHECK_CHROMIUM_EXECUTABLE \
  DISPATCH_E2E_PORT DISPATCH_E2E_REUSE_SERVERS DEV_SIGNIN_LOGIN \
  PLAYWRIGHT_BROWSERS_PATH PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS CI

if [[ $case_name == staging-* ]]; then
  export DISPATCH_CHECK_KUBE_CONTEXT=none DISPATCH_CHECK_OTHER_PROJECT=OTHER
  export DISPATCH_CHECK_S1_TAG=fixture-s1 DISPATCH_CHECK_S2_TAG=fixture-s2
  export DISPATCH_CHECK_S2_COMMIT=c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1
  staging_env=()
  append_process_env staging_env DISPATCH_CHECK_KUBE_CONTEXT DISPATCH_CHECK_OTHER_PROJECT \
    DISPATCH_CHECK_S1_TAG DISPATCH_CHECK_S1_DIGEST DISPATCH_CHECK_S2_TAG DISPATCH_CHECK_S2_DIGEST DISPATCH_CHECK_S2_COMMIT
  env -i "${tools_env[@]}" "${scenario_env[@]}" "${staging_env[@]}" bash "$acceptance/production-delete-check.sh"
  smoke=$DISPATCH_CHECK_DIR/staging-smoke.json
  jq -e --arg mode "${flag%%:*}" --arg commit "$DISPATCH_CHECK_S2_COMMIT" '
    .mode == "staging" and .verdict == "PASS" and .reasons == [] and
    .otherProject == "OTHER" and .smokeProject.issueKey != null and
    (.smokeProject.issueKey | startswith("OTHER-")) and
    .deployment.kubernetes == {context: "none", skipped: true} and
    .deployment.health.document_delete == $mode and .deployment.health.commit == $commit and
    .deployment.health.fleet_commit == $commit and
    (.deployment.health.fleet_pods | length == 1 and all(.[]; .commit == $commit and .document_delete == $mode)) and
    ([.documents[].path] == ["page", "cli"]) and all(.documents[]; .storage == "NOT_RUN")
  ' "$smoke" >/dev/null
  for unexpected in scenario.json read-request.json doc-updates-read.sql final.json; do
    [[ ! -e $DISPATCH_CHECK_DIR/$unexpected ]]
  done
  record=$(jq -c . "$smoke")
  if [[ $record =~ dsp_[a-zA-Z0-9_-]{43} ]]; then
    printf 'Test evidence contains a credential-shaped value and cannot be printed.\n' >&2
    exit 1
  fi
  printf 'staging-smoke.json %s\n' "$record"
  exit 0
fi

: "${DATABASE_URL:?with-harness.sh must supply a disposable database}"
export DISPATCH_CHECK_DATABASE_URL="$DATABASE_URL"
database_env=("DISPATCH_CHECK_DATABASE_URL=$DATABASE_URL" "DATABASE_URL=$DATABASE_URL")

call_hook() {
  local method=$1 path=$2 body=$3 observed
  observed=$(env -i "${tools_env[@]}" DISPATCH_URL="$DISPATCH_URL" bun --no-env-file -e '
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
unread_control() {
  if [[ $control != none ]]; then
    printf 'NORESULT: %s\n' "$1" >&2
    exit 5
  fi
  printf 'UNKNOWN: %s\n' "$1" >&2
  exit 3
}
call_hook PUT /api/v1/artifacts/_test/safe-delete "$switches" ||
  unread_control "The test stack did not enable the requested control."
step4=0
if [[ $case_name == pass ]]; then
  (
    cd -- ../..
    env -i "${tools_env[@]}" "${scenario_env[@]}" "${database_env[@]}" \
      packages/dispatch/e2e/acceptance/production-delete-check.sh; test $? -eq 4 &&
      env -i "${tools_env[@]}" "${scenario_env[@]}" packages/dispatch/e2e/acceptance/production-read-request.sh &&
      env -i "${tools_env[@]}" "${scenario_env[@]}" "${database_env[@]}" \
        packages/dispatch/e2e/acceptance/production-read-wait.sh &&
      env -i "${tools_env[@]}" "${scenario_env[@]}" bun --no-env-file packages/dispatch/e2e/acceptance/decode-updates.ts --from-artifact
  ) || step4=$?
else
  step1=0
  env -i "${tools_env[@]}" "${scenario_env[@]}" "${database_env[@]}" bash "$acceptance/production-delete-check.sh" || step1=$?
  if [[ $step1 != 4 ]]; then
    unread_control "Command 1 exited $step1 instead of 4 (read pending)."
  fi
  case "$case_name" in
    checkpoint|empty)
      page=$(jq -er '.documents[0].artifactId' "$DISPATCH_CHECK_DIR/scenario.json")
      env -i "${tools_env[@]}" "${scenario_env[@]}" "${database_env[@]}" \
        bun --no-env-file "$acceptance/production-stack-read-control.ts" "$case_name" "$page"
      ;;
  esac
  env -i "${tools_env[@]}" "${scenario_env[@]}" bash "$acceptance/production-read-request.sh" ||
    unread_control "Command 2 failed."
  env -i "${tools_env[@]}" "${scenario_env[@]}" "${database_env[@]}" bash "$acceptance/production-read-wait.sh" ||
    unread_control "Command 3 did not finish the database read."
  env -i "${tools_env[@]}" "${scenario_env[@]}" bun --no-env-file "$acceptance/decode-updates.ts" --from-artifact || step4=$?
fi
scenario=$DISPATCH_CHECK_DIR/scenario.json
ids=$(jq -er '[.documents[].artifactId] | select(length == 2 and (unique | length == 2)) | select(all(test("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"))) | .[]' "$scenario")
mapfile -t documents <<< "$ids"
final=$DISPATCH_CHECK_DIR/final.json
slug=$(jq -er '.evidence.outputRef | select(test("^safe-delete-[0-9a-f-]+-[1-4]-doc-updates-output-json$"))' "$final") ||
  unread_control "No finished decoder record names the requested output."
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
