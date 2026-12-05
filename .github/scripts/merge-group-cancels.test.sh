#!/usr/bin/env bash
# Tests for `merge-group-cancels.sh`, in both of its modes: which of ci.yaml's runs the cancel act
# of a run that has just started must cancel, which is every group of its own pull request the
# queue has replaced and each replacement of one; and which runs of a group the queue removed must
# be cancelled, which is each unfinished run of that group's branch that did not merge and whose
# head the branch no longer names.
#
# Every decision case is a case of .github/merge-group-cancels.cases.json, the one table of cases
# this decision is held to, and this file runs each of them and prints `case: <name>` for it. A
# case's inputs are the facts an act gives: the runs listed, and in the started mode the asking
# run, in the removal mode the removed group, the two `git ls-remote` reads and the heads its base
# contains. Its answer is the run ids to force-cancel, in the order to act on them, and in the
# removal mode whether a read listed no base branch (`unknown`, the decision's exit 3). The
# fixtures carry the real shapes: `gh-readonly-queue/main/pr-<n>-<parent sha>` branches, 40-hex
# heads, `<sha>\t<ref>` ref lines and gh's RFC3339 times. The table holds no reason a run is kept:
# the stderr lines this decision writes are its own, and `says` below holds the ones a case checks.
#
# The cases of the decision's environment stay here alone, each printed as `environment: <name>`:
# an input the decision refuses, a run without fields the table's runs always carry, and the
# `base` and `tip` queries. They run the decision through refuse_started, refuse_removed, decide
# and run_query, and the table's loop alone runs it through run_cancels and run_removed, which
# the first check below holds by reading this file.
#
# The script under test is the file CI runs, and every case runs it under `timeout`, so a decision
# that hung would fail its case instead of hanging the job.
#
# Run from anywhere: .github/scripts/merge-group-cancels.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
table="$script_dir/../merge-group-cancels.cases.json"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The inventory: every decision case is a case of the table. Each line of this file that calls one
# of the table's two helpers sits inside table_loop; a comment and the helper's own definition are
# no call. The pattern is spelled so that no line of this check calls either.
inventory_call='(^|[^[:alnum:]_])run_(cancels|removed)([^[:alnum:]_]|$)'
inventory_definition='^run_(cancels|removed)\(\) \{'
in_loop=false
loop_found=false
stray=()
line_number=0
while IFS= read -r line; do
  line_number=$((line_number + 1))
  case $line in
    'table_loop() {')
      in_loop=true
      loop_found=true
      continue
      ;;
    '}') in_loop=false ;;
  esac
  [[ $line =~ $inventory_call ]] || continue
  if [[ $line =~ ^[[:space:]]*# || $line =~ $inventory_definition ]]; then
    continue
  fi
  [ "$in_loop" = true ] || stray+=("line $line_number: $line")
done <"$script_dir/merge-group-cancels.test.sh"
check "this file has the table's loop, table_loop" "$(is "$loop_found" true)"
check "only the table's loop runs the table's two helpers" "$(is "${#stray[@]}" 0)"
for line in "${stray[@]}"; do
  echo "    outside the table's loop: $line"
done

# decide <query or ''> [<NAME=value>...]: merge-group-cancels.sh under `timeout`, with those
# inputs and no other input of the decision in its environment, so no variable of the shell that
# runs this file decides a case; its stdout in `out`, its stderr in `err`, its exit in `status`.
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

# The table's two helpers, which table_loop alone calls.
run_cancels() { decide '' RUN_ID="$1" HEAD_BRANCH="$2" RUNS="$3"; }
run_removed() { decide '' REMOVED_REF="$1" RUNS="$2" READ_FIRST="$3" READ_SECOND="$4" "${@:5}"; }

# The table's shape, which a case must have before it is run: a typo in a field name would
# otherwise read as an empty answer. Each case has a unique name that starts with its mode, and
# exactly the fields of its mode; each run has the fields gh gives, a workflow_dispatch run its
# title and actor too.
read -r -d '' table_shape <<'JQ' || true
def sha: type == "string" and test("^[0-9a-f]{40}$");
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

# says: for a case of the table, regexes each of which a line of the decision's stderr must
# match, one a line. They hold the decision's own reasons, which the table does not.
gh_main=gh-readonly-queue/main
declare -A says=(
  ["started: an older group of the same pull request is cancelled by the newer group's start"]="^run 41871000100 ($gh_main/pr-2700-7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c) is a group of pull request 2700 created at 2026-11-04T19:00:00Z, before this run's 2026-11-04T19:05:00Z, and is in_progress"
  ["started: the list does not hold the asking run yet"]="^the run list does not hold the asking run 41999999999 yet, so no group of pull request 2700 can be shown to be older than this one and none is cancelled: the next merge-group run of this pull request cancels them when it starts\$"
  ["started: a replacement of an older group is cancelled with it"]="^run 47540400200 ($gh_main/pr-6905-cd9f12a503ffb64f58df4d6d26c97621c92c7422), a replacement of run 47540400100, is a group of pull request 6905 created at 2026-12-05T17:33:00Z, before this run's 2026-12-05T17:35:00Z, and is in_progress"
  ["started: a dispatch on the older group's branch whose title names no run of it is kept"]="^run 47540600200 ($gh_main/pr-6907-cd9f12a503ffb64f58df4d6d26c97621c92c7422) is a workflow_dispatch run whose title names run 1, which is no merge-group run of the list on $gh_main/pr-6907-cd9f12a503ffb64f58df4d6d26c97621c92c7422 at 4dd842cd159b88ec4f556c2c9cb13bafc3d7e4e5: it is kept\$"
  ["started: a replacement title from another actor is kept"]="^run 47540700200 ($gh_main/pr-6908-cd9f12a503ffb64f58df4d6d26c97621c92c7422) is a workflow_dispatch run by octocat, not by github-actions.bot., so it is no replacement: it is kept\$"
  ["started: a replacement title whose head is not the run's head is kept"]="^run 47540800200 ($gh_main/pr-6909-cd9f12a503ffb64f58df4d6d26c97621c92c7422) is a workflow_dispatch run whose title names head bd1c1567cfdf14436b87a72683e7a8bedafd0e9e, not its own head 36225b59f9faafbad4eb2c9cd502ffb14ccfdfbb: it is kept\$"
  ["removal: branch gone in both reads, run in progress"]="^run 41880000100 ($gh_main/pr-2702-7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c) tested 5b0e6c1d2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c"
  ["removal: at the run's head at the first read, gone at the second"]="^run 41880000100 ($gh_main/pr-2702-7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c) tested 5b0e6c1d2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c, and a read names the branch at that head (first read: at 5b0e6c1d2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c, second: gone)"
  ["removal: merged head"]="^run 41880000100 ($gh_main/pr-2702-7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c) tested 5b0e6c1d2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c, which main contains: the group merged"
  ["removal: a read lists no base"]="^UNKNOWN: READ_SECOND listed no refs/heads/main"
  ["removal: reason merged cancels nothing"]="^REASON is merged: the group of $gh_main/pr-6920-5dd555e24c2140da83a43326739fb3ebde95372b landed, so its runs tested the tree that landed, no read is judged and nothing is cancelled\$"
  ["removal: an unknown reason is judged by the keep rules"]="^REASON is unknownword, none of merged, dequeued and invalidated"
  ["removal: a reused branch name whose run has another head is kept"]="^run 47541000500 ($gh_main/pr-6920-5dd555e24c2140da83a43326739fb3ebde95372b) tested 289d8df4a5c140d0f1e0d8828ab3e62031d13ba8, another head of the branch than the removed group's 372301db36ad2dd1fde0f6189ba0d5d0c710c812"
  ["removal: a replacement of the removed group is cancelled with its run"]="^run 47541000300 ($gh_main/pr-6920-5dd555e24c2140da83a43326739fb3ebde95372b), a replacement of run 47541000100, tested 372301db36ad2dd1fde0f6189ba0d5d0c710c812 and is in_progress, and neither read names the branch at that head"
  ["removal: a dispatch on the branch that is no replacement is kept"]="^run 47541000400 ($gh_main/pr-6920-5dd555e24c2140da83a43326739fb3ebde95372b) is a workflow_dispatch run whose title names run 47541000900, which is no merge-group run of the list on $gh_main/pr-6920-5dd555e24c2140da83a43326739fb3ebde95372b at 372301db36ad2dd1fde0f6189ba0d5d0c710c812: it is kept\$"
)
declare -A said=()

# judge <case JSON>: the decision's answer against the case's. Each case decides, with no
# `::error::` line: every removal case runs with REMOVED_REF alone, beside no RUN_ID.
judge() {
  local want_status want_out pattern
  want_status=$(jq -r 'if .unknown then 3 else 0 end' <<<"$1")
  want_out=$(jq -r '.cancels[] | "cancel \(.)"' <<<"$1")
  check "it decides, exit $want_status" "$(is "$status" "$want_status")"
  check "it cancels $(jq -r 'if .cancels == [] then "nothing" else .cancels | map(tostring) | join(", then ") end' <<<"$1")" \
    "$(is "$out" "$want_out")"
  check "it refuses no input" "$(is "$(contains "$err" '::error::')" false)"
  if [ -n "${says[$name]+set}" ]; then
    said[$name]=1
    while IFS= read -r pattern; do
      check "it says: $pattern" "$(contains "$err" "$pattern")"
    done <<<"${says[$name]}"
  fi
  if [ "$status" != "$want_status" ] || [ "$out" != "$want_out" ]; then
    printf '    stdout: %s\n' "$out"
    printf '    stderr: %s\n' "$err"
  fi
}

table_loop() {
  local count index case_json mode head reason
  local -a inputs
  count=$(jq '.cases | length' "$table")
  for ((index = 0; index < count; index++)); do
    case_json=$(jq -c ".cases[$index]" "$table")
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
  for name in "${!says[@]}"; do
    check "says names a case of the table: $name" "$(is "${said[$name]:-}" 1)"
  done
fi

# The environment's cases: inputs the decision refuses, each named, with nothing decided.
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

# refused <what> <the ::error:: line's text, a regex>: the decision refused its input.
refused() {
  check "$1 fails" "$(is "$status" 1)"
  check "it names it" "$(contains "$err" "^::error::$2")"
  check "it cancels nothing" "$(is "$out" "")"
}
# refuse_started <what> <error> <RUN_ID> <HEAD_BRANCH> <RUNS>
refuse_started() {
  decide '' RUN_ID="$3" HEAD_BRANCH="$4" RUNS="$5"
  refused "$1" "$2"
}
# refuse_removed <what> <error> <REMOVED_REF> <RUNS> <READ_FIRST> <READ_SECOND> [<NAME=value>...]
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

# A workflow_dispatch run without its head, title and actor is no replacement, and is kept rather
# than refused: the table's runs carry every field, so this case is the decision's alone.
echo "environment: a workflow_dispatch run without its head, title and actor is kept"
decide '' RUN_ID=41860898444 HEAD_BRANCH="$gh_main/pr-2589-$main_tip" RUNS="$(jq -c --arg asking "$gh_main/pr-2589-$main_tip" \
  '. + [(.[0] | .databaseId = 41860898444 | .headBranch = $asking | .createdAt = "2026-11-04T18:10:00Z"),
        (.[0] | .databaseId = 41860898500 | .event = "workflow_dispatch" | .createdAt = "2026-11-04T18:01:00Z")]' <<<"$started_runs")"
check "it decides" "$(is "$status" 0)"
check "it cancels the older group's run alone" "$(is "$out" 'cancel 41860898400')"
check "it says why the dispatch is kept" \
  "$(contains "$err" '^run 41860898500 (gh-readonly-queue/main/pr-2589-7f3b9c2d5e8a1b4c6d9e0f2a3b5c7d8e9f0a1b2c) is a workflow_dispatch run by no account, not by github-actions.bot., so it is no replacement: it is kept$')"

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

# The two facts the removal act needs before its decision, parsed here alone so the act and the
# decision cannot read a branch name or a ref line two ways: `base` and `tip`.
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
