#!/usr/bin/env bash
# Run from anywhere; //:release_tree_check_test supplies the checker and its tools.
set -euo pipefail

checker=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/release-tree-check.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-tree-check.XXXXXXXX")
if [[ ${RELEASE_TREE_CHECK_KEEP_FIXTURES:-} == 1 ]]; then
  printf 'Release tree check fixtures: %s\n' "$work"
else
  trap 'rm -rf -- "$work"' EXIT
fi

cat > "$work/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
unexpected_request() {
  printf 'unexpected API request: %q\n' "$*" > "$FIXTURES/unexpected-gh"
  exit 2
}

[[ ${FAIL_READ:-} != all && $# -ge 3 && $1 == api && $2 == --paginate ]] ||
  unexpected_request "$@"
case "$3" in
  "repos/$GITHUB_REPOSITORY/commits/"*'/statuses?per_page=100')
    [[ $# == 3 ]] || unexpected_request "$@"
    sha=${3#*/commits/}
    sha=${sha%/statuses\?per_page=100}
    [[ $sha =~ ^[0-9a-f]{40}$ ]] || unexpected_request "$@"
    if [[ -f $FIXTURES/statuses-$sha ]]; then
      cat "$FIXTURES/statuses-$sha"
    else
      printf '[]\n'
    fi
    [[ ${FAIL_READ:-} != "$sha" ]]
    ;;
  graphql)
    [[ $# == 9 && $4 == -f && $5 == "owner=${GITHUB_REPOSITORY%%/*}" &&
        $6 == -f && $7 == "name=${GITHUB_REPOSITORY#*/}" &&
        $8 == -f && $9 == query=*'"refs/heads/automation/merge-bot/"'* ]] ||
      unexpected_request "$@"
    cat "$FIXTURES/train-refs"
    [[ ${FAIL_READ:-} != graphql ]]
    ;;
  *) unexpected_request "$@" ;;
esac
STUB
chmod +x "$work/gh"
export RELEASE_TREE_CHECK_GH="$work/gh" FIXTURES="$work" GITHUB_REPOSITORY=example/widgets
actor_id=900001
other_actor_id=900002
export LEGION_FULL_SUITE_STATUS_ACTOR_ID="$actor_id"
train_branch=automation/merge-bot/group/1

status_page() {
  jq -nc --argjson actor "$1" --arg state "${2:-success}" \
    --arg url "${3-https://ci.example.invalid/builds/1}" --arg context "${4:-legion/full-suite}" '
    [{state: $state, context: $context, creator: {id: $actor}, target_url: $url}]'
}

train_page() {
  jq -nc --arg sha "$1" --arg tree "$2" --argjson more "${3:-false}" '
    {data: {repository: {refs: {
      nodes: [{target: {oid: $sha, tree: {oid: $tree}}}],
      pageInfo: {hasNextPage: $more, endCursor: "fixture-\($sha)"}
    }}}}'
}

expect() {
  local label=$1 want=$2 out status=0
  shift 2
  : > "$work/unexpected-gh"
  out=$(env "$@" bash "$checker") || status=$?
  if [[ -s $work/unexpected-gh ]]; then
    printf '%s: %s\n' "$label" "$(<"$work/unexpected-gh")" >&2
    exit 1
  fi
  if [[ $want == error ]]; then
    if [[ $status != 0 && -z $out ]]; then
      printf '%s: error without a verdict\n' "$label"
      return
    fi
  elif [[ $status == 0 && $out == "$want" ]]; then
    printf '%s: matched expected verdict\n' "$label"
    return
  fi
  printf '%s: wanted %q, got exit %s and stdout %q\n' "$label" "$want" "$status" "$out" >&2
  exit 1
}

# A real shallow checkout, with an independent staging commit and a moving origin/main.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file
export GIT_AUTHOR_NAME='Release fixture' GIT_AUTHOR_EMAIL=release-test@example.invalid
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
history="$work/history"
checkout="$work/checkout"
git init -q --object-format=sha1 -b main "$history"
git -C "$history" config uploadpack.allowFilter true
printf 'base\n' > "$history/service"
git -C "$history" add service
git -C "$history" commit -qm 'Base checkout'
checkout_sha=$(git -C "$history" rev-parse HEAD)
base_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
git -C "$history" branch automation/merge-bot/group/0 "$checkout_sha"
git clone -q --depth=1 "file://$history" "$checkout"

git -C "$history" switch -qc "$train_branch"
printf 'new service version\n' > "$history/service"
git -C "$history" commit -qam 'Stage the service change'
printf 'new service notes\n' > "$history/notes"
git -C "$history" add notes
git -C "$history" commit -qm 'Stage the docs change'
stage_sha=$(git -C "$history" rev-parse HEAD)
stage_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
git -C "$checkout" fetch -q origin "refs/heads/$train_branch"

git -C "$history" switch -q main
git -C "$history" checkout "$stage_sha" -- service
git -C "$history" commit -qm 'First squash on main'
prefix_sha=$(git -C "$history" rev-parse HEAD)
[[ $(git -C "$history" rev-parse 'HEAD^{tree}') != "$stage_tree" ]]
stage_status="$work/statuses-$stage_sha"
stage_page=$(train_page "$stage_sha" "$stage_tree")
passing_status=$(status_page "$actor_id")
failed_status=$(status_page "$actor_id" failure)
printf '%s\n' "$stage_page" > "$work/train-refs"
printf '%s\n' "$passing_status" > "$stage_status"

expect_source() (
  local label=$1 source=$2 want=$3
  shift 3
  cd "$checkout"
  expect "$label" "$want" GITHUB_REF=refs/heads/main GITHUB_SHA="$source" "$@"
)

expect_source 'trusted train status for a different tree cannot release the prefix' "$prefix_sha" tested=false

git -C "$history" checkout "$stage_sha" -- notes
git -C "$history" commit -qm 'Final docs-only squash on main'
final_sha=$(git -C "$history" rev-parse HEAD)
[[ $(git -C "$history" rev-parse 'HEAD^{tree}') == "$stage_tree" ]]
[[ $(git -C "$history" diff --name-only "$prefix_sha" "$final_sha") == notes ]]
[[ $final_sha != "$stage_sha" && $final_sha != "$checkout_sha" ]]
pin_final=$'tested=true\nrelease_sha='"$final_sha"

jq -c --arg sha "$stage_sha" '.[0] | . + {sha: $sha, sender: .creator}' <<< "$passing_status" > "$work/status-event.json"
printf '%s\n' "$(status_page "$other_actor_id")" > "$stage_status"
expect_source 'success from the wrong poster cannot release the matching tree' "$final_sha" tested=false \
  GITHUB_EVENT_NAME=status GITHUB_EVENT_PATH="$work/status-event.json"
status_page "$actor_id" success 'https://ci.example.invalid/builds/1' legion/pull-request > "$stage_status"
expect_source 'success for a different status context cannot release' "$final_sha" tested=false
printf '[]\n' > "$stage_status"
expect_source 'no full-suite status cannot release' "$final_sha" tested=false

for url in '' 'http://ci.example.invalid/builds/1'; do
  status_page "$actor_id" success "$url" > "$stage_status"
  expect_source "success with an unusable target URL ($url) cannot release" "$final_sha" tested=false
done
status_page "$actor_id" success 'https://' > "$stage_status"
expect_source 'bare HTTPS scheme cannot release' "$final_sha" tested=false
jq -c '.[0].creator.id |= tostring' <<< "$passing_status" > "$stage_status"
expect_source 'string creator ID cannot release' "$final_sha" tested=false

printf '%s\n' "$(train_page "$checkout_sha" "$base_tree" true)" "$stage_page" > "$work/train-refs"
printf '%s\n' "$passing_status" > "$stage_status"
expect_source 'same tree on a later merge-bot ref page pins the docs-only receiving squash' "$final_sha" "$pin_final" \
  GITHUB_EVENT_NAME=push
expect_source 'a status cue cannot substitute its head for the receiving SHA' "$final_sha" "$pin_final" \
  GITHUB_EVENT_NAME=status GITHUB_EVENT_PATH="$work/status-event.json"

printf '%s\n' "$failed_status" "$passing_status" > "$stage_status"
expect_source 'newer trusted failure overrides an earlier success on a later status page' "$final_sha" tested=false
printf '%s\n' "$passing_status" "$failed_status" > "$stage_status"
expect_source 'newer trusted success overrides an earlier failure' "$final_sha" "$pin_final"
printf '%s\n' "$(status_page "$other_actor_id" failure)" "$passing_status" > "$stage_status"
expect_source 'newer failure from the wrong poster does not override a trusted success' "$final_sha" "$pin_final"
printf '%s\n' "$passing_status" > "$stage_status"

for state in failure error pending; do
  status_page "$actor_id" "$state" > "$work/statuses-$final_sha"
  expect_source "exact receiving status ($state) cannot fall back to a passing train" \
    "$final_sha" tested=false FAIL_READ=graphql
done
printf '[]\n' > "$work/statuses-$final_sha"

expect_source 'receiving status request failure cannot fall back to a passing train' "$final_sha" error FAIL_READ="$final_sha"
expect_source 'train status request failure discards a status already received' "$final_sha" error FAIL_READ="$stage_sha"
expect_source 'GraphQL transport failure discards refs already received' "$final_sha" error FAIL_READ=graphql
printf '%s\n' "$passing_status" 'not JSON' > "$stage_status"
expect_source 'an invalid status page cannot preserve an earlier pass' "$final_sha" error
printf '%s\n' '{"message":"Not Found"}' > "$stage_status"
expect_source 'a status response must be an array' "$final_sha" error
: > "$stage_status"
expect_source 'missing status response is not equivalent to an empty status list' "$final_sha" error
printf '%s\n' "$passing_status" > "$stage_status"
jq -c '.errors = [{message: "cannot read refs"}]' <<< "$stage_page" > "$work/train-refs"
expect_source 'GraphQL errors invalidate a partial response with a matching ref' "$final_sha" error
printf '%s\n' "$stage_page" '{"data":{"repository":{"refs":{"nodes":null}}}}' > "$work/train-refs"
expect_source 'a malformed GraphQL page invalidates the matching ref on another page' "$final_sha" error
: > "$work/train-refs"
expect_source 'missing GraphQL response cannot release' "$final_sha" error
printf '%s\n' "$stage_page" > "$work/train-refs"

(
  unset LEGION_FULL_SUITE_STATUS_ACTOR_ID
  expect_source 'missing status actor cannot release' "$final_sha" error FAIL_READ=all
)
expect_source 'invalid status actor cannot release' "$final_sha" error \
  LEGION_FULL_SUITE_STATUS_ACTOR_ID=not-a-user-id FAIL_READ=all

printf '%s\n' "$passing_status" > "$work/statuses-$final_sha"
expect_source 'stale untested receiving SHA cannot borrow a tested tip' "$prefix_sha" tested=false
printf '[]\n' > "$work/statuses-$final_sha"
expect_source 'tested staging SHA is outside main history' "$stage_sha" '' FAIL_READ=all
expect_source 'off-main receiving ref cannot pin a tested tree' "$final_sha" '' \
  GITHUB_REF="refs/heads/$train_branch" GITHUB_EVENT_NAME=workflow_dispatch FAIL_READ=all
expect_source 'case-different receiving ref gets no production pin' "$final_sha" '' \
  GITHUB_REF=refs/heads/Main FAIL_READ=all
expect_source 'invalid receiving SHA gets no production pin' invalid error FAIL_READ=all
[[ $(git -C "$checkout" rev-parse HEAD) == "$checkout_sha" ]]

printf 'emergency fix\n' > "$history/service"
git -C "$history" commit -qam 'Emergency main push'
emergency_sha=$(git -C "$history" rev-parse HEAD)
expect_source 'main push without a full-suite pass cannot release' "$emergency_sha" tested=false GITHUB_EVENT_NAME=push
expect_source 'retry pins the tested arrival after main advances' "$final_sha" "$pin_final" GITHUB_EVENT_NAME=push

emergency_status="$work/statuses-$emergency_sha"
for state in failure error pending; do
  printf '%s\n' "$(status_page "$actor_id" "$state")" "$passing_status" | jq -cs add > "$emergency_status"
  expect_source "latest exact-SHA status ($state) cannot borrow an earlier pass" "$emergency_sha" tested=false
done
printf '%s\n' "$passing_status" > "$emergency_status"
expect_source 'trusted exact-SHA success pins the emergency main SHA without reading train refs' "$emergency_sha" \
  $'tested=true\nrelease_sha='"$emergency_sha" FAIL_READ=graphql

git -C "$checkout" remote set-url origin "file://$work/missing-origin"
expect_source 'failed main fetch cannot use the cached tested tip' "$emergency_sha" error
git -C "$checkout" remote set-url origin "file://$history"
git -C "$history" update-ref refs/heads/main "$prefix_sha" "$emergency_sha"
expect_source 'an origin rollback removes a previously tested source from main' "$emergency_sha" '' FAIL_READ=all
