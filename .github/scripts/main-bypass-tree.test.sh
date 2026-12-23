#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bypass_workflow="$script_dir/../workflows/main-bypass-check.yaml"
train_limit=$(yq -r '.jobs[].steps[] | select(.env.HEAD_SHA != null) | .env.TRAIN_HISTORY_LIMIT' \
  "$script_dir/../workflows/main-bypass-check.yaml")
step_dir="$work/step"
mkdir -p "$step_dir/checkout/.github/scripts" "$step_dir/bin" "$step_dir/runner"
cp "$script_dir/main-bypass-check.sh" "$script_dir/gh-read.sh" "$script_dir/ci-route.sh" "$step_dir/checkout/.github/scripts/"
yq -r '.jobs[].steps[] | select(.env.HEAD_SHA != null) | .run' "$bypass_workflow" > "$step_dir/run.sh"
cat > "$step_dir/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
dir=$STAND_IN_DIR
printf '%s\n' "$*" >> "$dir/calls"
version='' filter='' words=()
while [ "$#" -gt 0 ]; do
  case $1 in
    -H) [[ $2 != X-GitHub-Api-Version:* ]] || version=${2#*: }; shift 2 ;;
    --jq) filter=$2; shift 2 ;;
    --paginate) shift ;;
    *) words+=("$1"); shift ;;
  esac
done
answer() { if [ -n "$filter" ]; then jq -cr "$filter" "$1"; else cat "$1"; fi; }
refuse() { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
repo=repos/cybermonklabs/legion
case "${words[*]}" in
  "run list "*) echo '[]' ;;
  "workflow run "*) printf '%s\n' "${words[*]}" >> "$dir/dispatched" ;;
  "api graphql "*) answer "$dir/prior-pulls.json" ;;
  "api $repo/actions/runs/50600000000") answer "$dir/prior-run.json" ;;
  "api $repo/commits/$(cat "$dir/prior-head" 2>/dev/null || true)/check-runs?check_name=ci-ok&filter=all&per_page=100") answer "$dir/train-ci-ok.json" ;;
  "api $repo/commits/$HEAD_SHA/check-runs?check_name=ci-ok&filter=all&per_page=100") answer "$dir/ci-ok.json" ;;
  "api $repo/actions/workflows/ci.yaml/runs?event=workflow_dispatch&status=success&created=>="*) answer "$dir/workflow-runs.json" ;;
  "api $repo/actions/workflows/ci.yaml/runs?branch=main&event=workflow_dispatch&actor=github-actions%5Bbot%5D&per_page=100&page=1")
    answer "$dir/main-dispatch-runs.json" ;;
  "api $repo/commits/$HEAD_SHA/pulls?per_page=100")
    [ ! -e "$dir/refuse-pulls" ] || refuse
    if [ "$version" = 2022-11-28 ]; then
      answer "$dir/pulls.json"
    else
      jq 'map(del(.merge_commit_sha))' "$dir/pulls.json" > "$dir/pulls-newest.json"
      answer "$dir/pulls-newest.json"
    fi ;;
  "api $repo/actions/runs/$(cat "$dir/train-run-id")") answer "$dir/train-run.json" ;;
  "api $repo/actions/runs/$(cat "$dir/train-run-id")/attempts/"*)
    [ ! -e "$dir/refuse-attempts" ] || refuse
    n=${words[1]##*/}
    line=$(sed -n "${n}p" "$dir/train-attempts")
    conclusion=success
    [[ $line != *" "* ]] || conclusion=${line#* }
    jq -n --argjson n "$n" --arg actor "${line%% *}" --arg conclusion "$conclusion" \
      '{run_attempt: $n, conclusion: $conclusion, triggering_actor: {login: $actor}}' > "$dir/attempt.json"
    answer "$dir/attempt.json" ;;
  "api $repo/actions/runs/$(cat "$dir/train-run-id")/jobs?filter=latest&per_page=100")
    [ ! -e "$dir/refuse-jobs" ] || refuse
    answer "$dir/train-jobs.json" ;;
  "api $repo/commits/$(cat "$dir/train-head")/check-runs?check_name="*"&filter=all&per_page=100")
    if [ -e "$dir/train-head-gone" ]; then
      echo "gh: No commit found for SHA: $(cat "$dir/train-head") (HTTP 422)" >&2
      exit 1
    fi
    answer "$dir/train-ci-ok.json" ;;
  "run download $(cat "$dir/train-run-id") --repo cybermonklabs/legion -n event-fields -D "*)
    if [ ! -e "$dir/train-event-fields.json" ]; then
      echo "no valid artifacts found to download" >&2
      exit 1
    fi
    mkdir -p "${words[-1]}"
    cp "$dir/train-event-fields.json" "${words[-1]}/event-fields.json" ;;
  *) echo "stand-in gh: no answer for: $*" >&2; exit 1 ;;
esac
GH
chmod +x "$step_dir/bin/gh"
printf '%s\n' '{"total_count": 0, "check_runs": []}' > "$step_dir/ci-ok.json"
printf '%s\n' '{"total_count": 0, "workflow_runs": []}' > "$step_dir/workflow-runs.json"
printf '%s\n' '{"total_count": 0, "workflow_runs": []}' > "$step_dir/main-dispatch-runs.json"
: > "$step_dir/train-attempts"

step_run() {
  cp "$1" "$step_dir/pulls.json"
  rm -rf "$step_dir/calls" "$step_dir/dispatched" "$step_dir"/depth-* "$step_dir/runner"
  mkdir "$step_dir/runner"
  : > "$step_dir/summary"
  set +e
  (cd "$step_dir/checkout" && PATH="$step_dir/bin:$PATH" STAND_IN_DIR="$step_dir" GH_TOKEN=stand-in \
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_REF_NAME=main RUNNER_TEMP="$step_dir/runner" \
    GITHUB_STEP_SUMMARY="$step_dir/summary" JOB_TIMEOUT_MINUTES=10 HEAD_SHA=$step_sha \
    HEAD_MESSAGE=$step_message BASE_SHA=$step_before TRAIN_HISTORY_LIMIT="$train_limit" \
    timeout "${FIXTURE_TIMEOUT_SECONDS:-120}" bash --noprofile --norc -eo pipefail "$step_dir/run.sh") \
    > "$step_dir/out" 2> "$step_dir/err"
  status=$?
  set -e
  if (( status != 0 )); then cat "$step_dir/err" >&2; return "$status"; fi
  dispatched=$(cat "$step_dir/dispatched" 2> /dev/null || true)
}

printf '%s\n' 50600000001 > "$step_dir/train-run-id"
printf '\n' > "$step_dir/prior-head"
cat > "$step_dir/train-run.json" <<'JSON'
{"id":50600000001,"path":".github/workflows/ci.yaml","event":"push","head_branch":"automation/merge-bot/fixture/1","run_attempt":1,"check_suite_id":135070000001,"triggering_actor":{"login":"legion-implementer[bot]"}}
JSON
cat > "$step_dir/train-ci-ok.json" <<'JSON'
{"total_count":1,"check_runs":[{"name":"ci-ok","conclusion":"success","check_suite":{"id":135070000001}}]}
JSON

echo "case: nested bridges in a real staging graph preserve the staged member list"
real_repo="$step_dir/bridge-origin.git"
git init --bare -q "$real_repo"
git -C "$real_repo" config user.name Fixture
git -C "$real_repo" config user.email fixture@example.invalid
git -C "$real_repo" config uploadpack.allowFilter true
git -C "$real_repo" config uploadpack.allowAnySHA1InWant true
git init -q "$step_dir/checkout"
git -C "$step_dir/checkout" remote add origin "file://$real_repo"
fake_tree() {
  local blob
  blob=$(printf '%s\n' "$1" | git -C "$real_repo" hash-object -w --stdin)
  printf '100644 blob %s\tfixture\n' "$blob" | git -C "$real_repo" mktree
}
real_commit() { git -C "$real_repo" commit-tree "$@"; }
real_tree_base=$(fake_tree base)
real_tree_a=$(fake_tree a)
real_tree_b=$(fake_tree b)
real_tree_other=$(fake_tree other)
real_base=$(real_commit "$real_tree_base" -m base)
real_a=$(real_commit "$real_tree_a" -p "$real_base" -m 'member A')
real_b=$(real_commit "$real_tree_b" -p "$real_base" -m 'member B')
real_stage_a=$(real_commit "$real_tree_a" -p "$real_base" -p "$real_a" -m 'Merge #301 into the group')
real_inner=$(real_commit "$real_tree_a" -p "$real_base" -p "$real_stage_a" -m 'Bridge: inner stage')
real_stage_b=$(real_commit "$real_tree_b" -p "$real_inner" -p "$real_b" -m 'Merge #302 into the group')
real_head=$(real_commit "$real_tree_b" -p "$real_base" -p "$real_stage_b" -m 'Bridge: outer stage')
real_direct=$(real_commit "$real_tree_other" -p "$real_base" -m 'unrelated direct push')
real_msg_a=$(printf 'Member A\n\nTrain-Run: 50600000001\nTrain-Member: #301 %s' "$real_a")
real_msg_b=$(printf 'Member B\n\nTrain-Run: 50600000001\nTrain-Member: #302 %s' "$real_b")
printf '%s\n' "$real_head" > "$step_dir/train-head"
jq --arg head "$real_head" --arg tree "$real_tree_b" \
  '.head_sha = $head | .head_commit.tree_id = $tree | .conclusion = "success"' \
  "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"

real_merge_records() {
  jq -n --arg a "$1" --arg b "$2" --arg member_a "$real_a" --arg member_b "$real_b" '
    {data:{repository:{
      p301:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$a},headRefOid:$member_a},
      p302:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$b},headRefOid:$member_b}
    }}}' > "$step_dir/prior-pulls.json"
  git -C "$real_repo" update-ref refs/heads/main "$2"
}
real_step() {
  step_sha=$1 step_before=$2 step_message=$3
  jq -n --arg sha "$step_sha" --arg head "$4" --argjson pr "$5" '
    [{number:$pr, merged_at:"fixture", merge_commit_sha:$sha, head:{sha:$head}}]
  ' > "$step_dir/real-pulls.json"
  step_run "$step_dir/real-pulls.json"
}
real_interrupted_a=$(real_commit "$real_tree_other" -p "$real_direct" -m "$real_msg_a")
real_interrupted_b=$(real_commit "$real_tree_other" -p "$real_interrupted_a" -m "$real_msg_b")
real_merge_records "$real_interrupted_a" "$real_interrupted_b"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "the actual nested bridge defers an interrupted intermediate" "$(is "$dispatched" "")"
check "the actual bridge identified an outstanding member" \
  "$(contains "$(cat "$step_dir/summary")" 'still has members to land')"
real_step "$real_interrupted_b" "$real_interrupted_a" "$real_msg_b" "$real_b" 302
check "the actual nested bridge dispatches for its interrupted final member" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_interrupted_a")"

echo "case: a closed or off-main roster member cannot defer a changed landing"
jq '.data.repository.p302 = {state:"CLOSED", baseRefName:"main", mergedAt:null}' \
  "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "a closed unmerged member does not defer CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"
real_off_main=$(real_commit "$real_tree_b" -p "$real_base" -m 'merge on a different branch')
real_merge_records "$real_interrupted_a" "$real_off_main"
jq '.data.repository.p302.baseRefName = "other-branch"' "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
git -C "$real_repo" update-ref refs/heads/main "$real_interrupted_a"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "an off-main merge does not defer CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"
jq '.data.repository.p302.baseRefName = "main"' "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "a main-target merge missing from both first-parent histories does not defer CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"

echo "case: a contradictory pending row does not defer CI"
jq '.data.repository.p302.state = "OPEN"' "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
check "an open row with merge evidence cannot authorize deferral" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"

real_contiguous_a=$(real_commit "$real_tree_a" -p "$real_base" -m "$real_msg_a")
real_contiguous_b=$(real_commit "$real_tree_other" -p "$real_contiguous_a" -m "$real_msg_b")
real_merge_records "$real_contiguous_a" "$real_contiguous_b"
real_step "$real_contiguous_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
check "the actual nested bridge rejects a continuous final tree mismatch" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_contiguous_a")"
real_equal_b=$(real_commit "$real_tree_b" -p "$real_contiguous_a" -m "$real_msg_b")
real_merge_records "$real_contiguous_a" "$real_equal_b"
real_step "$real_equal_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
check "the actual nested bridge reuses CI on the equal final tree" "$(is "$dispatched" "")"

echo "case: a missing, null or malformed tested tree cannot suppress CI"
cp "$step_dir/train-run.json" "$step_dir/valid-tree-receipt"
for untested_tree_receipt in 'del(.head_commit.tree_id)' '.head_commit.tree_id = null' '.head_commit.tree_id = ""' '.head_commit.tree_id = []'; do
  jq "$untested_tree_receipt" "$step_dir/valid-tree-receipt" > "$step_dir/train-run.json"
  real_step "$real_contiguous_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
  check "a bad tested tree dispatches: $untested_tree_receipt" "$(is "$dispatched" \
    "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_contiguous_a")"
done
mv "$step_dir/valid-tree-receipt" "$step_dir/train-run.json"

echo "case: stale or malformed GraphQL cannot hide a valid current REST merge record"
real_merge_records "$real_interrupted_a" "$real_interrupted_b"
cp "$step_dir/prior-pulls.json" "$step_dir/valid-graphql"
for bad_current in 'del(.data.repository.p302)' \
  '.data.repository.p302 = {state:"OPEN",baseRefName:"main",mergedAt:null}' \
  '.data.repository.p302.state = "MERGED" | .data.repository.p302.mergeCommit = null'; do
  jq "$bad_current" "$step_dir/valid-graphql" > "$step_dir/prior-pulls.json"
  real_step "$real_interrupted_b" "$real_interrupted_a" "$real_msg_b" "$real_b" 302
  check "bad current GraphQL evidence dispatches: $bad_current" "$(is "$dispatched" \
    "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_interrupted_a")"
done
mv "$step_dir/valid-graphql" "$step_dir/prior-pulls.json"

echo "case: a new group outside the stopped group's tested ancestry dispatches"
jq '.id = 50600000000' "$step_dir/train-run.json" > "$step_dir/prior-run.json"
printf '%s\n' "$real_head" > "$step_dir/prior-head"
real_prefix=$(real_commit "$real_tree_other" -p "$real_direct" \
  -m "$(printf 'Member A\n\nTrain-Run: 50600000000\nTrain-Member: #301 %s' "$real_a")")
real_c=$(real_commit "$real_tree_a" -p "$real_base" -m 'member C')
real_d=$(real_commit "$real_tree_b" -p "$real_base" -m 'member D')
real_stage_c=$(real_commit "$real_tree_a" -p "$real_base" -p "$real_c" -m 'Merge #303 into the group')
real_other_head=$(real_commit "$real_tree_b" -p "$real_stage_c" -p "$real_d" -m 'Merge #304 into the group')
real_msg_c=$(printf 'Member C\n\nTrain-Run: 50600000001\nTrain-Member: #303 %s' "$real_c")
real_successor=$(real_commit "$real_tree_other" -p "$real_prefix" -m "$real_msg_c")
printf '%s\n' "$real_other_head" > "$step_dir/train-head"
jq --arg head "$real_other_head" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
jq -n --arg a "$real_prefix" --arg c "$real_successor" --arg a_head "$real_a" --arg c_head "$real_c" \
  --arg b_head "$real_b" --arg d_head "$real_d" '
  {data:{repository:{
    p301:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$a},headRefOid:$a_head},
    p302:{state:"OPEN",baseRefName:"main",mergedAt:null,headRefOid:$b_head},
    p303:{state:"MERGED",baseRefName:"main",mergedAt:"fixture",mergeCommit:{oid:$c},headRefOid:$c_head},
    p304:{state:"OPEN",baseRefName:"main",mergedAt:null,headRefOid:$d_head}
  }}}' > "$step_dir/prior-pulls.json"
real_step "$real_successor" "$real_prefix" "$real_msg_c" "$real_c" 303
check "the successor over the stopped prefix starts main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_prefix")"
check "the successor identifies the stopped run" "$(contains "$(cat "$step_dir/summary")" 'the preceding run stopped before')"


echo "case: a predecessor merged below the initial history counts as landed"
real_older_base=$real_contiguous_a
for ((older_index=0; older_index<105; older_index++)); do
  real_older_base=$(real_commit "$real_tree_a" -p "$real_older_base" -m "direct main history $older_index")
done
real_old_stage_a=$(real_commit "$real_tree_a" -p "$real_older_base" -p "$real_a" -m 'Merge #301 into the group')
real_old_stage_b=$(real_commit "$real_tree_b" -p "$real_old_stage_a" -p "$real_b" -m 'Merge #302 into the group')
real_below_window=$(real_commit "$real_tree_other" -p "$real_older_base" -m "$real_msg_b")
printf '%s\n' "$real_old_stage_b" > "$step_dir/train-head"
jq --arg head "$real_old_stage_b" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
real_merge_records "$real_contiguous_a" "$real_below_window"
real_step "$real_below_window" "$real_older_base" "$real_msg_b" "$real_b" 302
check "the older predecessor is absent from the initial history" \
  "$(is "$(jq -r --arg old "$real_contiguous_a" 'any(.[]; .sha == $old)' "$step_dir/runner/main-bypass-head-history.json")" false)"
check "the older predecessor is proved on main by the extended first-parent read" \
  "$(is "$(jq -r --arg old "$real_contiguous_a" 'IN($old; .older[])' "$step_dir/runner/bypass-future-main.json")" true)"
check "completing despite the shallow history dispatches CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_older_base")"

echo "case: an older merge beyond the secondary window remains unproved"
saved_train_limit=$train_limit
train_limit=100
real_step "$real_below_window" "$real_older_base" "$real_msg_b" "$real_b" 302
check "the secondary proof does not exceed its history bound" \
  "$(is "$(jq -r '((.older | length) + (.later | length)) <= 100' "$step_dir/runner/bypass-future-main.json")" true)"
check "a merge beyond the secondary window remains unknown" \
  "$(is "$(jq -r --arg old "$real_contiguous_a" 'IN($old; .older[])' "$step_dir/runner/bypass-future-main.json")" false)"
check "unproved older history cannot defer main CI" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_older_base")"
check "the secondary lookup does not unshallow the staging checkout" \
  "$(is "$(git -C "$step_dir/checkout" rev-parse --is-shallow-repository)" true)"
train_limit=$saved_train_limit

echo "case: a closed staged PR does not block a group's last merge"
stage_with_dropped=$(real_commit "$real_tree_b" -p "$real_stage_b" -p "$real_c" -m 'Merge #303 into the group')
printf '%s\n' "$stage_with_dropped" > "$step_dir/train-head"
jq --arg head "$stage_with_dropped" --arg tree "$real_tree_b" '.head_sha = $head | .head_commit.tree_id = $tree' \
  "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
real_merge_records "$real_contiguous_a" "$real_contiguous_b"
jq '.data.repository.p303 = {state:"CLOSED",baseRefName:"main",mergedAt:null,mergeCommit:null}' \
  "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_contiguous_a" "$real_base" "$real_msg_a" "$real_a" 301
check "a closed member does not make a continuous intermediate unverified" "$(is "$dispatched" "")"
real_step "$real_contiguous_b" "$real_contiguous_a" "$real_msg_b" "$real_b" 302
check "the last remaining member dispatches on a different tree" "$(is "$dispatched" \
  "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_contiguous_a")"

echo "case: the octopus roster preserves each exact numbered parent"
octopus_subject=$(printf 'train(cutover): 3 approved pull requests in one merge\n\n- #301 at %.12s: member A\n- #302 at %.12s: member B\n- #303 at %.12s: member C' \
  "$real_a" "$real_b" "$real_c")
octopus_head=$(real_commit "$real_tree_b" -p "$real_base" -p "$real_a" -p "$real_b" -p "$real_c" -m "$octopus_subject")
printf '%s\n' "$octopus_head" > "$step_dir/train-head"
jq --arg head "$octopus_head" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
jq --arg head "$real_c" '.data.repository.p303 = {state:"OPEN",baseRefName:"main",mergedAt:null,mergeCommit:null,headRefOid:$head}' \
  "$step_dir/prior-pulls.json" > "$step_dir/prior-pulls.next"
mv "$step_dir/prior-pulls.next" "$step_dir/prior-pulls.json"
real_step "$real_contiguous_a" "$real_base" "$real_msg_a" "$real_a" 301
check "all cutover parents reach the production roster reader" "$(is "$(jq -r --arg a "$real_a" --arg b "$real_b" --arg c "$real_c" '
  sort_by(.number | tonumber) | map([.number,.head]) == [["301",$a],["302",$b],["303",$c]]
' "$step_dir/runner/staged-members.json")" true)"

echo "case: an open member can defer CI only while its head is the staged head"
printf '%s\n' "$real_head" > "$step_dir/train-head"
jq --arg head "$real_head" '.head_sha = $head' "$step_dir/train-run.json" > "$step_dir/train-run.next"
mv "$step_dir/train-run.next" "$step_dir/train-run.json"
real_merge_records "$real_interrupted_a" "$real_interrupted_b"
cp "$step_dir/prior-pulls.json" "$step_dir/open-member-template"
for head in "$real_b" "$real_c" null; do
  jq --arg head "$head" '.data.repository.p302 = {state:"OPEN",baseRefName:"main",mergedAt:null,
    headRefOid:(if $head == "null" then null else $head end)}' \
    "$step_dir/open-member-template" > "$step_dir/prior-pulls.json"
  real_step "$real_interrupted_a" "$real_direct" "$real_msg_a" "$real_a" 301
  if [[ "$head" == "$real_b" ]]; then
    check "the same open staged head still defers CI" "$(is "$dispatched" "")"
  else
    check "a moved or missing pending head requests CI" "$(is "$dispatched" \
      "workflow run ci.yaml --repo cybermonklabs/legion --ref main -f migration-base=$real_direct")"
  fi
done

summary "the main bypass check’s tested tree"
