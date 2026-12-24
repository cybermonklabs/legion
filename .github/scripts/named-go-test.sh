#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

fail() { printf '::error::%s\n' "$*" >&2; exit 1; }

write_results() {
  local dir=$1 verdict=$2 go_exit=$3 reason=$4 tests=$5
  jq -n --arg verdict "$verdict" --argjson go_exit "$go_exit" --arg reason "$reason" --argjson tests "$tests" \
    '{verdict: $verdict, go_exit: $go_exit, reason: $reason, tests: $tests}' > "$dir/results.json"
  jq -r '.tests | to_entries[] | [.key, .value] | @tsv' "$dir/results.json" > "$dir/verdict.tsv"
}

error_rows() {
  jq -cn --arg names "$1" '$names / "," | map({key: ., value: "ERROR"}) | from_entries'
}

prepare() {
  local selection=${GO_TEST:-} segment='[A-Za-z0-9_][A-Za-z0-9_.-]*'
  local name='Test([A-Z0-9_][A-Za-z0-9_]*)?' module package tests root dir package_dir
  local path="${segment}(/${segment})*"
  local evidence="$RUNNER_TEMP/named-go-test"
  [[ -z ${SCRIPT:-} ]] || fail 'Give either script or the named Go test inputs, not both.'
  [[ $selection =~ ^(\.|$path):(\.|\./$path):($name(,$name)*)$ ]] ||
    fail 'Set go_test to module:./package:TestName[,OtherName]. Use exact top-level Go test names.'
  IFS=: read -r module package tests <<< "$selection"
  [[ $package != *...* ]] || fail 'Name one Go package; a package pattern is not allowed.'
  jq -en --arg tests "$tests" '$tests / "," | length == (unique | length)' >/dev/null ||
    fail 'Name each Go test once.'

  root=$(pwd -P)
  dir=$root
  [[ $module == . ]] || dir="$root/$module"
  package_dir=$dir
  [[ $package == . ]] || package_dir="$dir/${package#./}"
  [[ -f "$dir/go.mod" && $(realpath -e -- "$dir/go.mod") == "$dir/go.mod" ]] ||
    fail 'The module must contain a go.mod in the checkout, without symlinks.'
  [[ -d $package_dir && $(realpath -e -- "$package_dir") == "$package_dir" ]] ||
    fail 'The package must be a directory in the selected module, without symlinks.'

  mkdir -p "$evidence"
  jq -n --arg module "$module" --arg package "$package" --arg tests "$tests" \
    --argjson race "${RACE:-false}" --argjson services "${SERVICES:-false}" \
    '{module: $module, package: $package, tests: ($tests / ","), race: $race, services: $services}' \
    > "$evidence/selection.json"
  write_results "$evidence" ERROR null 'Go did not complete; see the setup and test step logs.' "$(error_rows "$tests")"
  printf 'module=%s\npackage=%s\ntests=%s\n' "$module" "$package" "$tests" >> "$GITHUB_OUTPUT"
}

# Reuse the worker's per-test reduction; the Actions lane additionally requires an intact event
# stream for this exact package before it may interpret a missing event as a missing test.
report() {
  local evidence=$1 package=$2 test_csv=$3 go_exit=$4 module_dir=$5 state rows verdict reason=''
  local log="$evidence/go.jsonl"
  if ! state=$(jq -Rn --arg package "$package" --arg names "$test_csv" '
    ($names / ",") as $selected |
    reduce (inputs | fromjson) as $event ({starts: 0, ends: [], build_failed: false, open: {}};
      if ($event | type) != "object" then error("expected a Go event")
      elif $event.Action == "build-output" or $event.Action == "build-fail" then
        if ($event.ImportPath | type) != "string" then error("expected a build import path")
        else .build_failed = (.build_failed or $event.Action == "build-fail") end
      elif $event.Package != $package then error("event does not name the selected package")
      elif ($event.Test | type) == "string" and $event.Test != "" then
        if $event.Action == "run" then .open[$event.Test] = true
        elif $event.Action == "pass" or $event.Action == "skip" or $event.Action == "fail" then
          if .open[$event.Test] or (($selected | index($event.Test)) == null) then del(.open[$event.Test])
          else error("selected test has a terminal event without a preceding run") end
        elif ["output", "pause", "cont", "bench", "attr", "artifacts"] | index($event.Action) then .
        else error("unrecognized test event") end
      elif $event | has("Test") then error("invalid test name in Go event")
      elif $event.Action == "start" then .starts += 1
      elif $event.Action == "pass" or $event.Action == "skip" or $event.Action == "fail" then .ends += [$event.Action]
      elif ["output", "attr", "artifacts"] | index($event.Action) then .
      else error("unrecognized package event") end)
  ' "$log"); then
    rows=$(error_rows "$test_csv")
    verdict=ERROR
    reason='Unreadable Go event stream.'
  else
    # shellcheck source=scripts/e2e/lib/daemon-go-job-run.sh
    source "$here/../../scripts/e2e/lib/daemon-go-job-run.sh"
    local names
    names=$(jq -cn --arg tests "$test_csv" '$tests / ","')
    rows=$(daemon_go_results "$log" "$names" "$package" "" false | jq -Rn '
      [inputs | split("\t") | {key: .[0], value: .[1]}] | from_entries')
    if [[ $go_exit == 0 ]] && jq -e '
      .starts == 1 and (.ends == ["pass"] or .ends == ["skip"]) and
      (.build_failed | not) and (.open == {})' <<< "$state" >/dev/null &&
      ! jq -e 'any(.[]; . == "FAIL")' <<< "$rows" >/dev/null; then
      if jq -e 'any(.[]; . == "MISSING")' <<< "$rows" >/dev/null; then verdict=MISSING
      else
        if [[ $module_dir == packages/envoy ]]; then
          local policy_report="$evidence/envoy-skip-check.json" policy_stderr="$evidence/envoy-skip-check.stderr.log"
          local projected
          if ! python3 "$here/../../scripts/e2e/lib/daemon-go-job-envoy.py" "$log" github.com/sjawhar/envoy named \
            <<<"$names" >"$policy_report" 2>"$policy_stderr"; then
            verdict=ERROR
            rows=$(error_rows "$test_csv")
          elif ! projected=$(jq -cen -L "$here/../../scripts/e2e/lib" --slurpfile report "$policy_report" --argjson whole false \
            -f "$here/../../scripts/e2e/lib/daemon-go-skip-report.jq" "$log" 2>>"$policy_stderr"); then
            rows=$(error_rows "$test_csv")
            verdict=ERROR
          elif ! rows=$(jq -ce --slurpfile report <(printf '%s' "$projected") '
            $report[0] as $check |
            if $check.status != 0 then error("Envoy skip check failed") else
              with_entries(.key as $name |
                if .value == "NOT_RUN" then .
                elif any($check.tests[]; .blocking and (.test | split("/")[0]) == $name)
                  then .value = "SKIP"
                elif .value == "SKIP" and any($check.tests[]; .test == $name and .disposition == "allowed")
                  then .value = "PASS"
                else . end)
            end' <<<"$rows"); then
            rows=$(error_rows "$test_csv")
            verdict=ERROR
          else
            jq -r '.tests[].message' <<<"$projected"
          fi
          if [[ ${verdict:-} == ERROR ]]; then
            reason='The Envoy database skip check did not complete.'
            cat "$policy_stderr" >&2
          fi
        fi
        if [[ ${verdict:-} != ERROR ]]; then
          if jq -e 'any(.[]; . == "SKIP" or . == "NOT_RUN")' <<< "$rows" >/dev/null; then verdict=SKIP
          else verdict=PASS; fi
        fi
      fi
    else
      verdict=ERROR
      reason='Go did not finish the selected package successfully.'
      if [[ $go_exit == 1 ]] && jq -e '
        .starts == 1 and .ends == ["fail"] and (.build_failed | not) and (.open == {})' <<< "$state" >/dev/null &&
        jq -e 'any(.[]; . == "FAIL")' <<< "$rows" >/dev/null; then
        verdict=FAIL
        reason='A selected Go test failed.'
      fi
      rows=$(jq -c 'map_values(if . == "MISSING" then "ERROR" else . end)' <<< "$rows")
    fi
  fi
  local not_run
  not_run=$(jq -r '[to_entries[] | select(.value == "NOT_RUN") | .key] | join(", ")' <<< "$rows")
  if [[ -n $not_run ]]; then
    reason="${reason:+$reason }Not run here: $not_run (image helper required)."
    printf '%s\n' "Not run here: $not_run (image helper required)."
  fi
  write_results "$evidence" "$verdict" "$go_exit" "$reason" "$rows"
  printf 'VERDICT %s\n' "${verdict,,}"
  cat "$evidence/verdict.tsv"
  if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
    {
      printf '### Named Go tests: %s\n\n%s\n\n' "$verdict" "$reason"
      printf '| Test | Result |\n| --- | --- |\n'
      while IFS=$'\t' read -r test result; do printf '| %s | %s |\n' "$test" "$result"; done < "$evidence/verdict.tsv"
    } >> "$GITHUB_STEP_SUMMARY"
  fi
  case $verdict in
    PASS) return 0 ;;
    SKIP) return 4 ;;
    *) return 1 ;;
  esac
}

run() {
  local evidence="$RUNNER_TEMP/named-go-test" package pattern status=0
  local -a race=() module_tags=(-tags testhooks)
  [[ ${RACE:-false} != true ]] || race=(-race)
  [[ $GO_MODULE_DIR == packages/envoy ]] || module_tags=()
  package=$(go -C "$GO_MODULE_DIR" mod edit -json | jq -er '.Module.Path | select(length > 0)')
  [[ $GO_PACKAGE_ARG == . ]] || package="$package/${GO_PACKAGE_ARG#./}"
  pattern=${GO_TEST_NAMES//,/|}
  export CGO_ENABLED=1 LEGION_GO_JOB_ARTIFACTS="$evidence/artifacts"
  mkdir "$LEGION_GO_JOB_ARTIFACTS"
  LEGION_TEST_IMAGE_HELPER_ABSENT=not-run \
    go -C "$GO_MODULE_DIR" test -json -count=1 -timeout 60m "${module_tags[@]}" "${race[@]}" -run "^($pattern)\$" "$GO_PACKAGE_ARG" \
    > "$evidence/go.jsonl" 2> "$evidence/go.stderr.log" || status=$?
  report "$evidence" "$package" "$GO_TEST_NAMES" "$status" "$GO_MODULE_DIR"
}

case ${1:-} in
  prepare) prepare ;;
  run) run ;;
  report) report "$2" "$3" "$4" "$5" "$6" ;;
  *) fail 'Usage: named-go-test.sh prepare|run|report' ;;
esac
