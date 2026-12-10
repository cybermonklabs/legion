#!/usr/bin/env bash
# packages/envoy/infra/scripts/streams-operator-made-check.sh [--verify envoy|infra|census <jsonl>]
#
# Runs the operator-made streams proof (c-streams-operator-made-ci) from the repository root and
# verifies each run's top-level `go test -json` events against the exact expected (package, test)
# pairs: 6 Envoy rows, 10 infra rows and 1 linked census-barrier row.
#
# Each `go test` and `forced-order.sh` invocation writes its output to a file before any JSON
# event is inspected, so a non-zero process exit fails the script immediately. Verification
# refuses any missing expected pair, duplicate pair, skipped row, failed row, or unexpected pair.
#
# With `--verify <envoy|infra|census> <jsonl>`, verifies a recorded `go test -json` event stream
# against that section's expected (package, test) set without running Go.
set -euo pipefail

ENVOY_EXPECTED=(
  $'github.com/sjawhar/envoy/natsgrant\tTestOnlyTheOperatorCreatesOrChangesAStream'
  $'github.com/sjawhar/envoy/internal/bus\tTestAStartStopsOnAMissingStream'
  $'github.com/sjawhar/envoy/internal/streamset\tTestEveryDeclaredStreamIsHeldToTheDeploymentsCopies'
  $'github.com/sjawhar/envoy/internal/cipher/natscallout\tTestAServiceAnswerIsItsScopedGrantLessStreamCalls'
  $'github.com/sjawhar/envoy/internal/cipher/natscallout\tTestNoNonOperatorGrantCanSourceTheNotificationStreamInProcess'
  $'github.com/sjawhar/envoy/internal/cipher/natscallout\tTestATokenClientKeepsItsStreamCallsUntilTheSettingIsOn'
)

INFRA_EXPECTED=(
  $'github.com/sjawhar/envoy/infra/core\tTestNoRenderedStaticUserCreatesOrChangesAStream'
  $'github.com/sjawhar/envoy/infra/core\tTestTheStaticGrantSetsAreUnchanged'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsCheckChangesNothing'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsCheckListsNoSubjects'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsCheckAsksNoInfoOfAMissingStream'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsUpdateMakesAndRaisesTheMeasureStream'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsUpdateChangesOnlyReplicas'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsUpdateMakesNoCopiedBucket'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsCensusRemovesWhatIsNotDeclared'
  $'github.com/sjawhar/envoy/infra/streams\tTestStreamsCensusReadsFreshNamesAfterItsBarrier'
)

CENSUS_EXPECTED=(
  $'github.com/sjawhar/envoy/infra/streams\tTestForcedOrderCensusBarrier'
)

verify_section() {
  local section="$1"
  local events_file="$2"
  local expected_count
  local expected_json

  if [ ! -f "$events_file" ]; then
    echo "streams-operator-made-check.sh: $section: events file not found: $events_file" >&2
    return 1
  fi

  case "$section" in
    envoy)
      expected_count=6
      expected_json="$(printf '%s\n' "${ENVOY_EXPECTED[@]}" | jq -Rsc 'split("\n")[:-1]')"
      ;;
    infra)
      expected_count=10
      expected_json="$(printf '%s\n' "${INFRA_EXPECTED[@]}" | jq -Rsc 'split("\n")[:-1]')"
      ;;
    census)
      expected_count=1
      expected_json="$(printf '%s\n' "${CENSUS_EXPECTED[@]}" | jq -Rsc 'split("\n")[:-1]')"
      ;;
    *)
      echo "streams-operator-made-check.sh: unknown section $section (want envoy, infra or census)" >&2
      return 2
      ;;
  esac

  jq -n -R \
    --arg section "$section" \
    --argjson expected "$expected_json" \
    --argjson expected_count "$expected_count" '
    [inputs | select(length > 0)] as $lines |
    if ($lines | length) == 0 then
      error("\($section): event stream is empty")
    else
      ($lines | map(fromjson)) as $events |
      if ($expected | length) != $expected_count then
        error("\($section): internal expected list count \($expected | length) != \($expected_count)")
      else
        [
          $events[] |
          select((.Test // "") != "" and ((.Test | contains("/")) | not)) |
          {
            key: "\(.Package // "")\t\(.Test)",
            action: (.Action // "")
          }
        ] as $top |
        ($top | map(select(.action == "pass") | .key)) as $passes |
        ($top | map(select(.action == "skip") | .key) | unique) as $skips |
        ($top | map(select(.action == "fail") | .key) | unique) as $fails |
        (reduce $passes[] as $k ({}; .[$k] = ((.[$k] // 0) + 1))) as $counts |
        ($expected | map(select(($counts[.] // 0) == 0))) as $missing |
        ($counts | to_entries | map(select(.value > 1) | "\(.key) (x\(.value))")) as $duplicates |
        ($passes | unique | map(select(. as $k | ($expected | index($k)) == null))) as $unexpected |
        [
          (if ($skips | length) > 0 then "skipped: \($skips | join(", "))" else empty end),
          (if ($fails | length) > 0 then "failed: \($fails | join(", "))" else empty end),
          (if ($missing | length) > 0 then "missing: \($missing | join(", "))" else empty end),
          (if ($duplicates | length) > 0 then "duplicate: \($duplicates | join(", "))" else empty end),
          (if ($unexpected | length) > 0 then "unexpected: \($unexpected | join(", "))" else empty end),
          (if ($passes | length) != $expected_count then "pass count \($passes | length) != \($expected_count)" else empty end)
        ] as $errors |
        if ($errors | length) > 0 then
          error("\($section): \($errors | join("; "))")
        else
          "\($section): verified \($passes | length)/\($expected_count) exact (package, test) passes"
        end
      end
    end
  ' <"$events_file"
}

if [ $# -gt 0 ]; then
  if [ "$1" = "--verify" ] && [ $# -eq 3 ]; then
    verify_section "$2" "$3"
    exit $?
  fi
  echo "usage: $0 [--verify envoy|infra|census <jsonl>]" >&2
  exit 2
fi

command -v jq >/dev/null || {
  echo "streams-operator-made-check.sh: jq is not on PATH" >&2
  exit 1
}

outer_runner_temp="${RUNNER_TEMP:-}"
d="$(mktemp -d)"
cleanup() {
  for f in "$d/envoy.jsonl" "$d/infra.jsonl"; do
    if [ -f "$f" ]; then
      echo "::group::$(basename "$f")"
      jq -rj '.Output // empty' "$f" 2>/dev/null || cat -- "$f"
      echo "::endgroup::"
    fi
  done
  if [ -f "$d/census.log" ]; then
    echo "::group::census.log"
    cat -- "$d/census.log"
    echo "::endgroup::"
  fi
  rm -rf -- "$d"
}
trap cleanup EXIT

go test -C packages/envoy -json -count=1 \
  ./natsgrant/ ./internal/bus/ ./internal/streamset/ ./internal/cipher/natscallout/ \
  -run '^(TestOnlyTheOperatorCreatesOrChangesAStream|TestAStartStopsOnAMissingStream|TestEveryDeclaredStreamIsHeldToTheDeploymentsCopies|TestAServiceAnswerIsItsScopedGrantLessStreamCalls|TestNoNonOperatorGrantCanSourceTheNotificationStreamInProcess|TestATokenClientKeepsItsStreamCallsUntilTheSettingIsOn)$' \
  >"$d/envoy.jsonl"
if [ -n "$outer_runner_temp" ]; then
  mkdir -p "$outer_runner_temp/go-test-events"
  cp "$d/envoy.jsonl" "$outer_runner_temp/go-test-events/streams-operator-made-envoy.jsonl"
fi
verify_section envoy "$d/envoy.jsonl"

go test -C packages/envoy/infra -json -count=1 \
  ./core/ ./streams/ \
  -run '^(TestNoRenderedStaticUserCreatesOrChangesAStream|TestTheStaticGrantSetsAreUnchanged|TestStreamsCheckChangesNothing|TestStreamsCheckListsNoSubjects|TestStreamsCheckAsksNoInfoOfAMissingStream|TestStreamsUpdateMakesAndRaisesTheMeasureStream|TestStreamsUpdateChangesOnlyReplicas|TestStreamsUpdateMakesNoCopiedBucket|TestStreamsCensusRemovesWhatIsNotDeclared|TestStreamsCensusReadsFreshNamesAfterItsBarrier)$' \
  >"$d/infra.jsonl"
if [ -n "$outer_runner_temp" ]; then
  cp "$d/infra.jsonl" "$outer_runner_temp/go-test-events/streams-operator-made-infra.jsonl"
fi
verify_section infra "$d/infra.jsonl"

mkdir -p "$d/census"
RUNNER_TEMP="$d/census" bash packages/envoy/scripts/forced-order.sh -C packages/envoy/infra ./streams/ >"$d/census.log"
census_files=("$d/census/go-test-events"/forced-order-*.jsonl)
if [ "${#census_files[@]}" -ne 1 ] || [ ! -f "${census_files[0]}" ]; then
  echo "streams-operator-made-check.sh: census: expected 1 forced-order jsonl file, found ${#census_files[@]}" >&2
  exit 1
fi
if [ -n "$outer_runner_temp" ]; then
  cp "${census_files[0]}" "$outer_runner_temp/go-test-events/streams-operator-made-census.jsonl"
fi
verify_section census "${census_files[0]}"
