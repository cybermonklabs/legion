#!/usr/bin/env bash
set -euo pipefail

entry=packages/daemon/internal/core/lean/entries/proofs/goose.json
label=$(jq -er '.target | strings | select(length > 0)' "$entry")
case ${1:?choose select or verify} in
  select)
    # Read the arm64 leg assigned by Bazel's affected graph. Full and group runs
    # owe the gate regardless of changes; named runs owe it only on arm64.
    dir=$2 route=$3 job=$4
    leg=$(jq -er --arg target "$label" '
      [.legs["test-arm64"] | to_entries[] | select(.value.labels | index($target) != null) | .key]
      | if length == 0 then "none" elif length == 1 then .[0] else error("Goose appears in more than one leg") end
    ' "$dir/selection.json")
    if [[ $leg == none ]]; then
      case "$route:$job" in
        group:* | full:* | named:test-arm64)
          echo "::error::$label is missing from the arm64 test selection" >&2
          exit 1 ;;
        pull_request:*)
          [[ -r "$dir/impacted.txt" ]] || { echo '::error::the affected graph is missing' >&2; exit 1; }
          if grep -Fxq -e "$label" -e "@@$label" -e "@$label" -e '//...' "$dir/impacted.txt"; then
            echo "::error::the affected graph reaches $label, but no arm64 leg runs it" >&2
            exit 1
          fi ;;
      esac
    fi
    printf 'goose-leg=%s\n' "$leg" ;;
  verify-run)
    case "${GOOSE_LEG:-}" in
      none) exit 0 ;;
      ''|*[!0-9]*) echo '::error::the targets job reported no valid Goose selection' >&2; exit 1 ;;
    esac
    case "${GOOSE_TEST_JOB_RESULT:-}" in
      success | failure) ;;
      *) echo "::error::the selected Goose gate's job ended ${GOOSE_TEST_JOB_RESULT:-missing}" >&2; exit 1 ;;
    esac
    source .github/scripts/gh-read.sh
    dir=$(mktemp -d "${RUNNER_TEMP:?}/ci-ok-goose.XXXXXX")
    trap 'rm -rf "$dir"' EXIT
    gh_read gh run download "$GITHUB_RUN_ID" --repo "$GITHUB_REPOSITORY" \
      --name "bazel-bep-test-arm64-$GOOSE_LEG" --dir "$dir"
    verdicts=("$dir/ordinary/verdict.json")
    if [[ "${CI_DAILY_PAIR:-}" == true ]]; then verdicts+=("$dir/fresh/verdict.json"); fi
    "$0" verify "${verdicts[@]}" ;;
  verify)
    # Judge the target, not just the leg result, which a merge group can admit
    # for an unrelated failed test. Missing evidence is not a skip or a pass.
    for verdict in "${@:2}"; do
      if ! jq -e --arg target "$label" '
        [.targets[] | select(.label == $target)]
        | length == 1 and .[0].outcome == "PASS" and .[0].complete == true
      ' "$verdict" > /dev/null; then
        echo "::error::no complete passing result for $label in $verdict" >&2
        exit 1
      fi
    done
    [[ $# -gt 1 ]] ;;
  *) exit 2 ;;
esac
