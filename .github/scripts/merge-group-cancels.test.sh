#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
table="$script_dir/../merge-group-cancels.cases.json"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

decide() {
  local query=$1
  shift
  set +e
  out=$(env -u RUN_ID -u HEAD_BRANCH -u RUNS -u REMOVED_REF -u READ_FIRST -u READ_SECOND \
    -u MERGED -u REMOVED_HEAD -u REASON "$@" \
    timeout 60 "$script_dir/merge-group-cancels.sh" ${query:+"$query"} 2>"$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

run_cancels() { decide '' RUN_ID="$1" HEAD_BRANCH="$2" RUNS="$3"; }
run_removed() { decide '' REMOVED_REF="$1" RUNS="$2" READ_FIRST="$3" READ_SECOND="$4" "${@:5}"; }

read -r -d '' table_shape <<'JQ' || true
def sha: type == "string" and test("^([0-9a-f]{40}|[0-9a-f]{64})$");
def fields($names): (keys | sort) == ($names | sort);
def run:
  type == "object"
  and ((.event == "merge_group"
        and fields(["databaseId", "event", "headBranch", "headSha", "status", "createdAt"]))
    or (.event == "workflow_dispatch"
        and fields(["databaseId", "event", "headBranch", "headSha", "status", "createdAt", "displayTitle", "actor"])
        and (.displayTitle | type) == "string" and (.actor | type) == "string"))
  and (.databaseId | type) == "number" and (.headBranch | type) == "string" and (.headSha | sha)
  and (.status | type) == "string"
  and (.createdAt | type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"));
def started:
  fields(["name", "mode", "asking", "runs", "cancels"])
  and (.asking | type == "object" and fields(["id", "headBranch", "headSha"])
       and (.id | type) == "number" and (.headBranch | type) == "string" and (.headSha | sha));
def removal:
  fields(["name", "mode", "removed", "runs", "reads", "merged", "unknown", "cancels"])
  and (.removed | type == "object" and fields(["ref", "headSha", "reason"])
       and (.ref | type) == "string" and (.headSha == null or (.headSha | sha))
       and (.reason == null or (.reason | type) == "string"))
  and (.reads | type == "array" and length == 2 and all(.[]; type == "string"))
  and (.merged | type == "array" and all(.[]; sha))
  and (.unknown | type) == "boolean"
  and ((.unknown | not) or .cancels == []);
def valid:
  type == "object" and (.name | type) == "string" and (.mode | type) == "string"
  and (.mode as $mode | .name | startswith("\($mode): "))
  and (.runs | type == "array" and all(.[]; run))
  and (.cancels | type == "array" and all(.[]; type == "number"))
  and ((.mode == "started" and started) or (.mode == "removal" and removal));
if (.cases | type) != "array" or (.cases | length) == 0 then "the table holds no cases"
else
  ([.cases[] | select(valid | not) | "a case without the fields of its mode: \(.name // .)"]
   + [.cases | group_by(.name)[] | select(length > 1) | "two cases of one name: \(.[0].name)"]
   + [("started", "removal") as $mode | select(all(.cases[]; .mode != $mode)) | "no case of the \($mode) mode"])
  | .[]
end
JQ
shape=$(jq -r "$table_shape" "$table")
check "the table has the shape this file reads" "$(is "$shape" "")"
if [ -n "$shape" ]; then
  mapfile -t problems <<<"$shape"
  printf '    %s\n' "${problems[@]}"
fi

judge() {
  local want_status want_out
  want_status=$(jq -r 'if .unknown then 3 else 0 end' <<<"$1")
  want_out=$(jq -r '.cancels[] | "cancel \(.)"' <<<"$1")
  check "it decides, exit $want_status" "$(is "$status" "$want_status")"
  check "it cancels $(jq -r 'if .cancels == [] then "nothing" else .cancels | map(tostring) | join(", then ") end' <<<"$1")" \
    "$(is "$out" "$want_out")"
  check "it refuses no input" "$(is "$(contains "$err" '::error::')" false)"
  if [ "$status" != "$want_status" ] || [ "$out" != "$want_out" ]; then
    printf '    stdout: %s\n' "$out"
    printf '    stderr: %s\n' "$err"
  fi
}

table_loop() {
  local case_json name mode head reason
  local -a cases inputs
  mapfile -t cases < <(jq -c '.cases[]' "$table")
  for case_json in "${cases[@]}"; do
    name=$(jq -r .name <<<"$case_json")
    mode=$(jq -r .mode <<<"$case_json")
    echo "case: $name"
    if [ "$mode" = started ]; then
      run_cancels "$(jq -r .asking.id <<<"$case_json")" "$(jq -r .asking.headBranch <<<"$case_json")" \
        "$(jq -c .runs <<<"$case_json")"
    else
      inputs=(MERGED="$(jq -r '.merged | join(" ")' <<<"$case_json")")
      head=$(jq -r '.removed.headSha // ""' <<<"$case_json")
      [ -z "$head" ] || inputs+=(REMOVED_HEAD="$head")
      reason=$(jq -r '.removed.reason // ""' <<<"$case_json")
      [ -z "$reason" ] || inputs+=(REASON="$reason")
      run_removed "$(jq -r .removed.ref <<<"$case_json")" "$(jq -c .runs <<<"$case_json")" \
        "$(jq -r '.reads[0]' <<<"$case_json")" "$(jq -r '.reads[1]' <<<"$case_json")" "${inputs[@]}"
    fi
    judge "$case_json"
  done
}

if [ -z "$shape" ]; then
  table_loop
fi

gh_main=gh-readonly-queue/main
main_tip=04cec161128c5a1cdada47ba40626f02b1fdbe38
main_older=7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c
group_head=5b0e6c1d2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c
removed_ref=$gh_main/pr-2702-$main_older
gone=$(printf '%s\trefs/heads/main' "$main_tip")
at_head=$(printf '%s\trefs/heads/%s\n%s\trefs/heads/main' "$group_head" "$removed_ref" "$main_tip")
started_runs=$(jq -nc --arg branch "$gh_main/pr-2589-$main_older" \
  '[{databaseId: 41860898400, headBranch: $branch, status: "in_progress", createdAt: "2026-11-04T18:00:00Z"}]')
removed_runs=$(jq -nc --arg branch "$removed_ref" --arg head "$group_head" \
  '[{databaseId: 41880000100, headBranch: $branch, headSha: $head, status: "in_progress", createdAt: "2026-11-28T10:00:00Z"}]')

refused() {
  check "$1 fails" "$(is "$status" 1)"
  check "it names it" "$(contains "$err" "^::error::$2")"
  check "it cancels nothing" "$(is "$out" "")"
}
refuse_started() {
  decide '' RUN_ID="$3" HEAD_BRANCH="$4" RUNS="$5"
  refused "$1" "$2"
}
refuse_removed() {
  local what=$1 error=$2
  shift 2
  decide '' REMOVED_REF="$1" RUNS="$2" READ_FIRST="$3" READ_SECOND="$4" "${@:5}"
  refused "$what" "$error"
}

echo "environment: a head branch that is no queue branch"
refuse_started "a head branch that is no queue branch" \
  'HEAD_BRANCH is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: refs/heads/main$' \
  41860898444 refs/heads/main "$started_runs"

echo "environment: a RUNS entry without the fields gh gives"
refuse_started "a RUNS entry without the fields gh gives" \
  'RUNS is not a JSON array of runs with databaseId' \
  41860898444 "$gh_main/pr-2589-$main_tip" '[{"databaseId": 1}]'

echo "environment: a run whose event is no string"
refuse_started "a run whose event is no string" \
  'RUNS holds a run whose event is no string: 41860898500$' \
  41860898444 "$gh_main/pr-2589-$main_tip" \
  "$(jq -c '. + [.[0] | .databaseId = 41860898500 | .event = 1]' <<<"$started_runs")"

echo "environment: a workflow_dispatch run without its head, title and actor is kept"
decide '' RUN_ID=41860898444 HEAD_BRANCH="$gh_main/pr-2589-$main_tip" RUNS="$(jq -c --arg asking "$gh_main/pr-2589-$main_tip" \
  '. + [(.[0] | .databaseId = 41860898444 | .headBranch = $asking | .createdAt = "2026-11-04T18:10:00Z"),
        (.[0] | .databaseId = 41860898500 | .event = "workflow_dispatch" | .createdAt = "2026-11-04T18:01:00Z")]' <<<"$started_runs")"
check "it decides" "$(is "$status" 0)"
check "it cancels the older group's run alone" "$(is "$out" 'cancel 41860898400')"

echo "environment: REMOVED_REF beside RUN_ID"
refuse_removed "REMOVED_REF beside RUN_ID" 'REMOVED_REF and RUN_ID' \
  "$removed_ref" "$removed_runs" "$gone" "$gone" RUN_ID=41880000100

echo "environment: REMOVED_REF that is no queue branch"
refuse_removed "REMOVED_REF that is no queue branch" \
  "REMOVED_REF is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: refs/heads/$removed_ref\$" \
  "refs/heads/$removed_ref" "$removed_runs" "$gone" "$gone"

echo "environment: a RUNS entry without headSha"
refuse_removed "a RUNS entry without headSha" \
  'RUNS is not a JSON array of runs with databaseId, headBranch, headSha' \
  "$removed_ref" "$(jq -c 'map(del(.headSha))' <<<"$removed_runs")" "$gone" "$gone"

echo "environment: REMOVED_HEAD that is no commit sha"
refuse_removed "REMOVED_HEAD that is no commit sha" 'REMOVED_HEAD is not a commit sha: 5b0e6c1$' \
  "$removed_ref" "$removed_runs" "$gone" "$gone" REMOVED_HEAD=5b0e6c1

run_query() { decide "$@"; }

echo "environment: base: the removed branch's base"
run_query base REMOVED_REF="$removed_ref"
check "it prints main" "$(is "$status/$out" 0/main)"

echo "environment: base: a name that is no queue branch"
run_query base REMOVED_REF=feature/not-a-queue-branch
check "it refuses" "$(is "$status" 1)"
check "it names it" "$(contains "$err" '^::error::REMOVED_REF is not a gh-readonly-queue/<base>/pr-<n>-<parent sha> branch: feature/not-a-queue-branch$')"
check "it prints no base" "$(is "$out" "")"

echo "environment: tip: the base tip of the second read"
run_query tip REMOVED_REF="$removed_ref" READ_SECOND="$at_head"
check "it prints main's tip" "$(is "$status/$out" "0/$main_tip")"

echo "environment: tip: a second read that lists no base"
run_query tip REMOVED_REF="$removed_ref" READ_SECOND="$(printf '%s\trefs/heads/%s' "$group_head" "$removed_ref")"
check "it prints nothing and does not fail" "$(is "$status/$out" 0/)"

summary "the merge-group cancel decision"
