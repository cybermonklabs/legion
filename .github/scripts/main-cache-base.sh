#!/usr/bin/env bash
set -euo pipefail

if (( $# != 3 )); then
  echo 'usage: main-cache-base.sh BEFORE PASSED CARRIED' >&2
  exit 2
fi
before=$1 passed=$2 carried=$3
runs=repos/$GITHUB_REPOSITORY/actions
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
: > "$carried"

chain=$(git rev-list --first-parent "$before")
declare -A position=()
index=0
while read -r commit; do
  position[$commit]=$index
  index=$((index + 1))
done <<< "$chain"
if [[ -z ${position[$passed]:-} ]]; then
  printf '::error::%s is not a first-parent ancestor of %s.\n' "$passed" "$before" >&2
  exit 1
fi

finish() {
  printf '%s\n%s\n' "$1" "${2:-}"
  exit 0
}

newer_than() {
  [[ $1 =~ ^[a-f0-9]{40}$ && -n ${position[$1]:-} ]] && (( position[$1] < position[$2] ))
}

first_run() {
  local created
  created=$(gh api "$runs/workflows/main-cache.yaml/runs?branch=main&event=push&head_sha=$1&per_page=100" \
    --jq '[.workflow_runs[].created_at | fromdateiso8601] | min // empty') || return 1
  [[ $created =~ ^[0-9]+$ ]] || return 1
  printf '%s\n' "$((created - 600))"
}

pages() {
  local endpoint=$1 filter=$2 since=$3 into=$4 page answer listed recent created row
  local -a rows
  : > "$into"
  for page in 1 2 3 4 5 6 7 8 9 10; do
    answer=$(gh api "$endpoint&per_page=100&page=$page" --jq "$filter") || return 1
    { read -r listed; mapfile -t rows; } <<< "$answer"
    [[ $listed =~ ^[0-9]+$ ]] || return 1
    recent=0
    for row in "${rows[@]}"; do
      read -r created _ <<< "$row"
      [[ $created =~ ^[0-9]+$ ]] || return 1
      (( created < since )) || recent=1
      printf '%s\n' "$row" >> "$into"
    done
    (( listed == 100 && recent )) || return 0
  done
  return 2
}

since=$(first_run "$passed") || finish "$passed" "the first run of $passed could not be read"
pages "$runs/artifacts?name=selection" \
  '(.artifacts | length), (.artifacts[] | "\(.created_at | fromdateiso8601) \(.workflow_run.head_branch) \(.workflow_run.head_sha) \(.workflow_run.id) \(.id) \(.expired)")' \
  "$since" "$scratch/artifacts" || finish "$passed" "the published selections since $passed could not be read to their end"
: > "$scratch/candidates"
while read -r _ branch commit run id expired _; do
  if [[ $branch == main && $run =~ ^[0-9]+$ && $id =~ ^[0-9]+$ ]] && newer_than "$commit" "$passed"; then
    printf '%s %s %s %s %s\n' "${position[$commit]}" "$run" "$id" "$expired" "$commit" >> "$scratch/candidates"
  fi
done < "$scratch/artifacts"
sorted=$(LC_ALL=C sort -k1,1n -k2,2nr -k3,3nr "$scratch/candidates")

packages() {
  sed -nE 's#^(@@?)?//([^:]*):.+$#\2#p' | LC_ALL=C sort -u > "$scratch/labelled"
  git ls-tree -r -z --name-only HEAD | sed -znE 's#^((.*)/)?BUILD(\.bazel)?$#\2#p' | tr '\0' '\n' | LC_ALL=C sort -u > "$scratch/built"
  LC_ALL=C comm -12 "$scratch/labelled" "$scratch/built" | sed 's#.*#//&:all#'
}

start=$passed
if [[ -n $sorted ]]; then
  read -r _ run id expired commit <<< "${sorted%%$'\n'*}"
  state=$(gh api "$runs/runs/$run" --jq '"\(.path) \(.event) \(.status) \(.head_sha) \(.run_attempt)"') ||
    finish "$passed" "run $run could not be read"
  read -r path event status head run_attempt _ <<< "$state"
  if [[ $path != .github/workflows/main-cache.yaml || $event != push || $head != "$commit" || ! $run_attempt =~ ^[0-9]+$ ]]; then
    finish "$passed" "run $run, which published a selection for $commit, is not a push run of this workflow"
  fi
  [[ $status == completed ]] || finish "$passed" "run $run of $commit has not finished"
  [[ $expired == false ]] || finish "$passed" "the selection of run $run has expired"
  selection=$scratch/selection
  if ! { gh api "$runs/artifacts/$id/zip" > "$scratch/selection.zip" &&
         python3 -I -m zipfile -e "$scratch/selection.zip" "$selection" &&
         grep -qx "TESTED_SHA=$commit" "$selection/run.env" &&
         grep -qx "LEGION_SELECTION_COMPLETE=$commit" "$selection/run.env"; }; then
    finish "$passed" "the selection of run $run could not be read or is incomplete"
  fi
  selected_in=$(sed -n 's/^LEGION_SELECTION_ATTEMPT=//p' "$selection/run.env")
  listed=$(sed -n 's/^LEGION_PARTS=//p' "$selection/run.env" | jq -r '.[]' | LC_ALL=C sort) || listed=
  found=$(find "$selection/parts" -maxdepth 1 -type f -name '*.txt' -printf '%f\n' 2> /dev/null | sed 's/\.txt$//' | LC_ALL=C sort) || found=
  if [[ ! $selected_in =~ ^[0-9]+$ || -z $listed || $listed != "$found" ]]; then
    finish "$passed" "the selection of run $run does not name its attempt and the parts it holds"
  fi
  jobs=$(gh api "$runs/runs/$run/jobs?per_page=100" --jq '"\(.total_count)", (.jobs[] | "\(.run_attempt) \(.conclusion) \(.name)")') ||
    finish "$passed" "the jobs of run $run could not be read"
  total=${jobs%%$'\n'*}
  jobs=${jobs#"$total"}
  jobs=${jobs#$'\n'}
  if [[ ! $total =~ ^[0-9]+$ ]] || (( total > 100 )); then
    finish "$passed" "run $run has more jobs than one page lists"
  fi
  attempt=$(awk '$3 == "select" && NF == 3 { print $1 }' <<< "$jobs")
  latest=$(awk '$1 ~ /^[0-9]+$/ && $1 > latest { latest = $1 } END { print latest + 0 }' <<< "$jobs")
  if [[ $attempt != "$selected_in" || $latest != "$run_attempt" ]]; then
    finish "$passed" "the jobs of run $run are not those of attempt $run_attempt and of the select job that published its selection"
  fi
  while read -r _ _ name; do
    if [[ $name =~ ^main-cache\ \((.+)\)$ ]] && ! grep -qxF -- "${BASH_REMATCH[1]}" <<< "$listed"; then
      finish "$passed" "run $run has a job $name that its selection has no part for"
    fi
  done <<< "$jobs"
  : > "$scratch/unpassed"
  while read -r part; do
    if ! awk -v name="main-cache ($part)" -v since="$attempt" \
         '$2 == "success" && $1 >= since && substr($0, index($0, $3)) == name { found = 1 } END { exit !found }' <<< "$jobs"; then
      cat -- "$selection/parts/$part.txt" >> "$scratch/unpassed"
    fi
  done <<< "$listed"
  packages < "$scratch/unpassed" > "$scratch/carried"
  start=$commit
  printf 'The range starts at %s, where run %s divided its targets into parts; %s packages of its parts that did not pass run again.\n' \
    "$commit" "$run" "$(wc -l < "$scratch/carried")" >&2
fi

since=$(first_run "$start") || finish "$passed" "the first run of $start could not be read"
pages "$runs/workflows/main-cache.yaml/runs?branch=main&event=push" \
  '(.workflow_runs | length), (.workflow_runs[] | "\(.created_at | fromdateiso8601) \(.head_sha) \(.id)")' \
  "$since" "$scratch/runs" || finish "$passed" "the runs since $start could not be read to their end"
checked=0
while read -r _ commit run _; do
  if [[ ! $run =~ ^[0-9]+$ ]] || ! newer_than "$commit" "$start"; then
    continue
  fi
  (( checked < 100 )) || finish "$passed" "more than 100 runs since $start need a check that they published no selection"
  checked=$((checked + 1))
  published=$(gh api "$runs/runs/$run/jobs?filter=all&per_page=100" --jq '"\(.total_count) \([.jobs[]
      | select((.name | startswith("main-cache (")) and .conclusion != "skipped" or (.name == "select"
        and any(.steps[]?; .name == "Keep the selection for the parts" and .conclusion == "success")))] | length)"') ||
    finish "$passed" "the jobs of run $run could not be read"
  read -r total count _ <<< "$published"
  if [[ ! $total =~ ^[0-9]+$ || ! $count =~ ^[0-9]+$ ]] || (( total > 100 )); then
    finish "$passed" "the jobs of every attempt of run $run could not be read on one page"
  fi
  (( count == 0 )) || finish "$passed" "run $run of $commit published a selection that the artifact list does not show"
done < "$scratch/runs"
if [[ -f $scratch/carried ]]; then
  cp -- "$scratch/carried" "$carried"
fi
finish "$start"
