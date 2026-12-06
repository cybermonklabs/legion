#!/usr/bin/env bash
# Produce merge-group-work through WK5's real writer/classifier, never by enriching a manifest.
# Usage: <record> [<selection base> <event base> <head>] [output=value ...]
# Lost-router modes: --loss=before-base|before-publication|captured|published-unack|recorded-capture
# --history=<local fixture repo> supplies actual base calculation; --ref=<queue ref> and --leaf
# select the derived current-graph envelope. Recorded-capture uses the unchanged published zip.
set -euo pipefail
wk_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=$1
shift
selection=${1:-3333333333333333333333333333333333333333}
event=${2:-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1}
head=${3:-6e0db2eea80679b38125c53b1e5b428a8f0ea3d9}
if [ "$#" -gt 0 ]; then shift 3; fi
loss='' history='' ref='' leaf=''
assignments=()
for argument in "$@"; do
  case $argument in
    --loss=*) loss=${argument#*=} ;;
    --history=*) history=${argument#*=} ;;
    --ref=*) ref=${argument#*=} ;;
    --leaf) leaf=yes ;;
    *) assignments+=("$argument") ;;
  esac
done
wk_root=$(mktemp -d)
trap 'rm -rf "$wk_root"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$wk_dir/test-lib.sh"
# shellcheck source=.github/scripts/ci-ok-replace-work-test-lib.sh
source "$wk_dir/ci-ok-replace-work-test-lib.sh"
wk_case "WK5: producing a real writer record (${loss:-successful outputs})" >&2
wk_changes_base=$selection wk_base_sha=$event wk_head_sha=$head
[ -z "$ref" ] || wk_head_ref=$ref
printf '%s\t%s\n' "$wk_head_sha" "$wk_head_ref" > "$wk_root/gh/refs"
if [ -z "$loss" ]; then
  wk_before small
  wk_serve "$wk_fa"
  wk_before_artifact "${assignments[@]}"
else
  wk_changes_lost
  if [ "$loss" = published-unack ]; then
    capture=$(yq '.jobs.changes.steps[] | select(.with.name == "changes-base") | .name' \
      "$(python3 "$wk_dir/workflow_paths.py" "$wk_checkout" | jq -r .path)")
    wk_changes_lost 'set("changes"; .steps |= map(if .number == 2 then .name = $capture else . end))' --arg capture "$capture"
  fi
  # A complete successful list without changes-base establishes absence. A local calculated file
  # is deliberately not added to this list in before-publication mode.
  jq -c .artifacts "$wk_fixtures/artifacts-47251097814-ci-filters.json" > "$wk_root/gh/artifacts/$wk_run_id.json"
  if [ "$loss" = recorded-capture ]; then
    cp "$wk_fixtures/base-capture-changes-base-47647512949.zip" "$wk_root/gh/zips/15987302529.zip"
    # Only the API envelope is normalized to this derived current-graph run; published bytes stay exact.
    jq --argjson run "$wk_run_id" --arg head "$head" --arg branch "${wk_head_ref#refs/heads/}" \
      'map(.workflow_run.id = $run | .workflow_run.head_sha = $head | .workflow_run.head_branch = $branch)' \
      "$wk_fixtures/base-capture-artifacts-47647512949.json" > "$wk_root/gh/artifacts/$wk_run_id.json"
  else
    [ -n "$history" ] || { echo 'lost-router replay requires --history' >&2; exit 2; }
    PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$wk_dir" python3 "$wk_dir/ci-replacement-capture.test-helper.py" \
      "$wk_checkout" "$history" "$head" "$event" "$loss" "$wk_root/calculated-base.txt" >&2
    case $loss in
      captured)
        wk_listed "$wk_run_id" 900201 changes-base 2026-12-01T22:04:08Z "$wk_root/calculated-base.txt" changes-base.txt ;;
      published-unack)
        wk_listed "$wk_run_id" 900201 changes-base 2026-12-01T22:04:12Z "$wk_root/calculated-base.txt" changes-base.txt ;;
      before-base|before-publication) ;;
      *) echo "unknown loss boundary: $loss" >&2; exit 2 ;;
    esac
  fi
fi
if [ -n "$leaf" ]; then
  jq 'map(if .name == "changes" then .name = "changes / changes" else . end)' "$wk_jobs" > "$wk_root/jobs.next"
  mv "$wk_root/jobs.next" "$wk_jobs"
fi
wk_verdict
if [ "$wk_status" -ne 0 ] || [ ! -f "$wk_root/state/merge-group-work/merge-group-work.json" ]; then
  printf '%s\n' "$wk_err" >&2
  echo 'WK5 produced no merge-group-work record' >&2
  exit 1
fi
mkdir -p "$(dirname "$out")"
cp "$wk_root/state/merge-group-work/merge-group-work.json" "$out"
cp "$wk_jobs" "$out.jobs.json"
jq --arg head "$head" --arg branch "${wk_head_ref#refs/heads/}" \
  '.head_sha = $head | .head_branch = $branch' "$wk_fixtures/run-47251097814.json" > "$out.run.json"
mkdir -p "$out.fixture"
cp -R "$wk_root/gh/." "$out.fixture/"
cp "$wk_root/bin/gh" "$out.fixture/gh"
if [ -z "$loss" ]; then
  jq -e --arg base "$selection" --arg event "$event" --arg head "$head" \
    '.base_source == "changes-outputs" and .base_sha == $base and .event_base_sha == $event and .head_sha == $head and .changes.outputs.base == $base' "$out" > /dev/null
fi
printf 'WK5: wrote unchanged real writer output %s: %s\n' "$out" "$(jq -c '{base_sha,base_source,event_base_sha,head_sha}' "$out")" >&2
