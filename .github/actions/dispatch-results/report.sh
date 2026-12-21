#!/usr/bin/env bash
set -eo pipefail

work=$RUNNER_TEMP/dispatch-results

run_spec_until() {
  local percent=$1 reserve=$2 remaining
  shift 2
  if [ -s "$work/bazel-results" ]; then
    # Leave room for the kill grace and the clock's whole-second resolution.
    remaining=$(($(<"$work/started") + STEP_TIMEOUT_MINUTES * 60 * percent / 100 - reserve - $(date +%s) - 2))
    [ "$remaining" -gt 0 ] || return 124
    timeout --kill-after=1s "${remaining}s" "$@"
  else
    "$@"
  fi
}

if [ "${1:-}" = install ]; then
  install_status=0
  run_spec_until 50 0 bun install --frozen-lockfile --ignore-scripts || install_status=$?
  if [ "$install_status" -eq 124 ] || [ "$install_status" -eq 137 ]; then
    echo "::error title=Dispatch results not written::the workspace install exceeded its time budget or was killed"
  fi
  exit "$install_status"
fi

if [ "$TAILNET_OUTCOME" = failure ]; then
  echo "::notice title=Dispatch tailnet join failed::The Tailscale join failed; still reporting results to the configured url"
fi
project=$(jq -r '.project' <<<"$CONFIG")
audience=$(jq -r '.audience' <<<"$CONFIG")
DISPATCH_URL=$(jq -r '.url' <<<"$CONFIG")
export DISPATCH_URL
answer=$(curl --silent --show-error --fail-with-body --max-time 30 --retry 2 --header @- \
  --get --data-urlencode "audience=$audience" "$ACTIONS_ID_TOKEN_REQUEST_URL" \
  <<<"Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN") ||
  { echo "::error title=Dispatch results not written::GitHub's token endpoint refused the job's token for the writes"; exit 1; }
token=$(jq -r '.value // empty' <<<"$answer")
[ -n "$token" ] || { echo "::error title=Dispatch results not written::GitHub's token endpoint answered no token for the writes"; exit 1; }
echo "::add-mask::$token"
commit=$(cat "$work/commit")
status=0
if [ "$SPEC_FAILED" = true ]; then
  status=1
elif [ "$SPEC" = true ] && { { [ "$SETUP_BUN" = true ] && [ "$BUN_OUTCOME" != success ]; } || [ "$INSTALL_OUTCOME" != success ]; }; then
  printf '::error title=Dispatch results not written::%s\n' "no spec check result of this job is written: the dispatch command runs under Bun, and Bun's setup ended $BUN_OUTCOME and the workspace's install $INSTALL_OUTCOME"
  status=1
elif [ "$SPEC" = true ]; then
  given=()
  if [ -n "$OUTCOMES" ]; then
    printf '%s\n' "$OUTCOMES" > "$work/outcomes.txt"
    given=(--outcomes-file "$work/outcomes.txt")
  else
    mapfile -d '' -t reports < "$work/reports"
    for report in "${reports[@]}"; do
      given+=(--report "$report")
    done
  fi
  spec_status=0
  # At 80% of the step minus 15 s, hand the remaining fifth to Bazel.
  DISPATCH_RESULTS_TOKEN=$token DISPATCH_RESULTS_AUDIENCE=$audience \
    run_spec_until 80 15 "$work/bin/ci-report" --dir .dispatch/spec \
    --check-run-name "$(cat "$work/check-run-name")" --workflow "$work/workflow.yaml" --commit "$commit" \
    "${given[@]}" --project "$project" --dispatch-cli "bun packages/envoy-client/bin/dispatch.ts" \
    | tee "$RUNNER_TEMP/dispatch-results.jsonl" || spec_status=$?
  diagnosed=false
  if [ -s "$work/bazel-results" ] && { [ "$spec_status" -eq 124 ] || [ "$spec_status" -eq 137 ]; }; then
    # A killed reporter can leave the last log line unterminated. GitHub needs a fresh line.
    printf '\n::error title=Dispatch results not written::spec reporting exceeded its time budget or was killed\n'
    diagnosed=true
  fi
  json_status=0
  unstored=$(jq -Rr 'def text: gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A");
    fromjson | select(.stored == false) | "::error title=Dispatch write failed::check \(.check | text): \(.why | text)"' \
    "$RUNNER_TEMP/dispatch-results.jsonl" 2>/dev/null) || json_status=$?
  if [ "$json_status" -ne 0 ]; then
    printf '\n::error title=Dispatch results not written::ci-report wrote malformed spec results\n'
    [ "$spec_status" -ne 0 ] || spec_status=$json_status
    diagnosed=true
  fi
  if [ -n "$unstored" ]; then
    printf '%s\n' "$unstored"
  fi
  if [ "$spec_status" -ne 0 ]; then
    if [ -z "$unstored" ] && [ "$diagnosed" = false ]; then
      printf '::error title=Dispatch results not written::ci-report exited %s and no line says a call stored nothing; its lines above say why\n' "$spec_status"
    fi
    status=$spec_status
  fi
fi
given=()
if [ -n "$BAZEL_SELECTION" ]; then
  given=(--bazel-selection "$BAZEL_SELECTION")
elif [ -f "$work/bazel-results" ]; then
  mapfile -d '' -t directories < "$work/bazel-results"
  for directory in "${directories[@]}"; do
    given+=(--bazel-results "$directory")
  done
  [ "${#given[@]}" -eq 0 ] || given+=(--unit "$UNIT")
  if [ -s "$work/bazel-results-check-run-unit" ]; then
    check_run_name=$(<"$work/check-run-name")
    while IFS= read -r -d '' directory; do
      given+=(--bazel-results-unit "$directory=$check_run_name")
    done < "$work/bazel-results-check-run-unit"
  fi
fi
if [ "${#given[@]}" -gt 0 ]; then
  deadline=$(date -u -d "@$(($(cat "$work/started") + STEP_TIMEOUT_MINUTES * 60 - 15))" +%Y-%m-%dT%H:%M:%SZ)
  bazel_status=0
  DISPATCH_RESULTS_TOKEN=$token DISPATCH_RESULTS_AUDIENCE=$audience "$work/bin/ci-report" "${given[@]}" \
    --commit "$commit" --project "$project" --deadline "$deadline" | tee "$RUNNER_TEMP/dispatch-target-results.jsonl" || bazel_status=$?
  unstored=$(jq -r 'def text: gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A");
    select(.outcome == "failed" or .outcome == "unknown") |
    (if .outcome == "unknown" then "Dispatch target report UNKNOWN" else "Dispatch target report not stored" end) as $title |
    "::error title=\($title)::\(.check | text): \(.why | text)"' \
    "$RUNNER_TEMP/dispatch-target-results.jsonl")
  if [ -n "$unstored" ]; then
    printf '%s\n' "$unstored"
  fi
  if [ "$bazel_status" -ne 0 ]; then
    [ -n "$unstored" ] || printf '::error title=Dispatch target reports not written::ci-report exited %s and no line says a report was not stored; its lines above say why\n' "$bazel_status"
    [ "$bazel_status" -le "$status" ] || status=$bazel_status
  fi
fi
exit "$status"
