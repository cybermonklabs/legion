#!/usr/bin/env bash
# Produce merge-group-work records through the real writer, for the selector and replacement-caller
# harnesses. Reuse the canonical work rig and INFRA-7845's producer rows; never edit a writer's output.
#
# Usage:
#   ci-replacement-record.test-helper.sh <record> [<selection base> <event base> <head>] \
#     [--ref=<queue ref>] [--selector-input=<dir>] [<output>=<value>...]
#       WK5's successful-changes path: the real changes-outputs writer and the real verdict write
#       <record> (base_source changes-outputs). With --selector-input, <dir> also gets the run's
#       jobs (jobs.json), its run object (run.json), the work rig's GitHub files (gh/) and its gh
#       stand-in (gh-stand-in), which a selector case serves to the real classifier.
#   ci-replacement-record.test-helper.sh --capture-rows=<dir>
#       Runs INFRA-7845's ci-ok-replace-capture-cases.sh unchanged, with its own checks, and keeps
#       the record each producer row's real writer wrote, unchanged, with that row's selector input:
#         <dir>/base-running       changes lost while its base step ran: none
#         <dir>/capture-running    lost while the capture upload ran, before publication: none
#         <dir>/before-reader      lost after the capture, before any other base reader: changes-base
#         <dir>/after-reader       lost after the first other base reader ran: changes-base
#         <dir>/recorded           recorded run 47647512949's published changes-base: changes-base
#         <dir>/published-unack    the capture published, its step listed cancelled: changes-base
#       and <dir>/origin.git, the rows' fixture repository. Each row directory holds
#       zip-15805860071/merge-group-work.json, artifacts.json (artifacts-one.json, the transport of
#       ../testdata/ci-replacement), jobs.json, run.json, gh/, gh-stand-in and identity (head sha,
#       queue ref and event base, one a line). The recorded run was cancelled whole, so its row's
#       jobs are F-i with changes lost (wk_changes_lost, F-b as changes), a stated pairing.
#       published-unack is before-reader's real producer with one stated mutation of its jobs:
#       F-a's one cancelled step (74) carries the capture step's name.
set -euo pipefail
shopt -s inherit_errexit
wk_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wk_root=$(mktemp -d)
trap 'rm -rf "$wk_root"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$wk_dir/test-lib.sh"
# shellcheck source=.github/scripts/ci-ok-replace-work-test-lib.sh
source "$wk_dir/ci-ok-replace-work-test-lib.sh"

# selector_input <dir>: the case's jobs, its run object at the case's head and branch, the work
# rig's GitHub files and its gh stand-in, for a selector case's real classifier.
selector_input() {
  mkdir -p "$1"
  cp "$wk_jobs" "$1/jobs.json"
  jq --arg head "$wk_head_sha" --arg branch "${wk_head_ref#refs/heads/}" \
    '.head_sha = $head | .head_branch = $branch' "$wk_dir/testdata/ci-replacement/run-47251097814.json" > "$1/run.json"
  cp -R "$wk_root/gh" "$1/gh"
  cp "$wk_root/bin/gh" "$1/gh-stand-in"
  printf '%s\n' "$wk_head_sha" "$wk_head_ref" "$wk_base_sha" > "$1/identity"
}

# keep_record <dir>: the record the real writer wrote, unchanged, in the selector's transport layout.
keep_record() {
  mkdir -p "$1/zip-15805860071"
  cp "$wk_root/state/merge-group-work/merge-group-work.json" "$1/zip-15805860071/merge-group-work.json"
  cp "$wk_dir/testdata/ci-replacement/artifacts-one.json" "$1/artifacts.json"
}

capture_out=''
args=()
for argument in "$@"; do
  case $argument in
    --capture-rows=*) capture_out=${argument#*=} ;;
    *) args+=("$argument") ;;
  esac
done

if [ -n "$capture_out" ]; then
  mkdir -p "$capture_out"
  # Keep each producer row's record as the next case starts, before wk_case clears the state.
  eval "wk_case_lib() $(declare -f wk_case | tail -n +2)"
  capture_row=''
  wk_case() {
    if [ -n "$capture_row" ] && [ -f "$wk_root/state/merge-group-work/merge-group-work.json" ]; then
      keep_record "$capture_out/$capture_row"
      [ "$capture_row" = recorded ] || selector_input "$capture_out/$capture_row"
    fi
    case $1 in
      'capture: changes stopped at '*) capture_row=${1#capture: changes stopped at } ;;
      'capture: the recorded cancelled changes leaves the base named in its log') capture_row=recorded ;;
      *) capture_row='' ;;
    esac
    wk_case_lib "$@"
  }
  # shellcheck source=.github/scripts/ci-ok-replace-capture-cases.sh
  source "$wk_dir/ci-ok-replace-capture-cases.sh"
  wk_case 'selector input of the recorded row: F-i with changes lost (F-b), a stated pairing'
  wk_changes_lost
  selector_input "$capture_out/recorded"
  wk_case 'capture: publication without acknowledgement: the capture step listed cancelled'
  wkb_lost
  rm -rf "$wk_root/capture-before-reader"
  wkb_steps before-reader
  check "the producer stopped after the capture, before another base reader" "$(is "$(cat "$wkb_run/stop")" before-reader)"
  capture=$(jq -r '.[] | select(.kind == "capture") | .name' "$wkb_run/steps.json")
  jq --arg capture "$capture" 'map(if .name == "changes"
      then .steps |= map(if .number == 74 then .name = $capture else . end) else . end)' "$wk_jobs" > "$wk_root/jobs.next"
  mv "$wk_root/jobs.next" "$wk_jobs"
  echo '[]' > "$wk_root/gh/artifacts/$wk_run_id.json"
  while IFS=$'\t' read -r name file member; do
    wk_listed "$wk_run_id" 900301 "$name" 2026-12-04T02:55:40Z "$file" "$member"
  done < <(jq -r '.[] | [.name, .file, .member] | @tsv' "$wkb_run/artifacts.json")
  wk_verdict
  check "the capture step is listed cancelled, changes is CL7, and the record upload is requested" \
    "$(is "$wk_status|$(jq -r --arg c "$capture" '.[] | select(.name == "changes") | .steps[] | select(.name == $c) | .conclusion' "$wk_jobs")|$(wk_is_class changes CL7)|$(wk_lines upload)" \
      "0|cancelled|true|$(wk_owed_all)")"
  keep_record "$capture_out/published-unack"
  selector_input "$capture_out/published-unack"
  rm -rf "$capture_out/origin.git"
  cp -R "$wkb_origin/origin.git" "$capture_out/origin.git"
  for row in base-running capture-running before-reader after-reader recorded published-unack; do
    check "kept the $row row's unchanged record and selector input" \
      "$(is "$([ -f "$capture_out/$row/zip-15805860071/merge-group-work.json" ] && [ -f "$capture_out/$row/jobs.json" ] && echo kept)" kept)"
  done
  echo "capture rows: $PASS passed, $FAIL failed" >&2
  [ "$FAIL" -eq 0 ] || exit 1
  exit 0
fi

out=${args[0]}
selection=${args[1]:-3333333333333333333333333333333333333333}
event=${args[2]:-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1}
head=${args[3]:-6e0db2eea80679b38125c53b1e5b428a8f0ea3d9}
ref='' input_dir=''
assignments=()
for argument in "${args[@]:4}"; do
  case $argument in
    --ref=*) ref=${argument#*=} ;;
    --selector-input=*) input_dir=${argument#*=} ;;
    *) assignments+=("$argument") ;;
  esac
done
wk_case 'WK5: producing the selector record with distinct recorded bases' >&2
wk_changes_base=$selection wk_base_sha=$event wk_head_sha=$head
[ -z "$ref" ] || wk_head_ref=$ref
printf '%s\t%s\n' "$wk_head_sha" "$wk_head_ref" > "$wk_root/gh/refs"
wk_before small
wk_serve "$wk_fa"
wk_before_artifact "${assignments[@]}"
wk_verdict
if [ "$wk_status" -ne 0 ] || [ ! -f "$wk_root/state/merge-group-work/merge-group-work.json" ]; then
  printf '%s\n' "$wk_err" >&2
  echo 'WK5 produced no merge-group-work record' >&2
  exit 1
fi
mkdir -p "$(dirname "$out")"
cp "$wk_root/state/merge-group-work/merge-group-work.json" "$out"
[ -z "$input_dir" ] || selector_input "$input_dir"
jq -e --arg base "$selection" --arg event "$event" --arg head "$head" \
  '.base_source == "changes-outputs" and .base_sha == $base and .event_base_sha == $event and .head_sha == $head
    and .changes.outputs.base == $base' "$out" > /dev/null
printf 'WK5: wrote %s (base_sha=%s event_base_sha=%s head_sha=%s)\n' "$out" "$selection" "$event" "$head" >&2
