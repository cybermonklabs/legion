#!/usr/bin/env bash
set -euo pipefail

checker=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/release-tree-check.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-tree-check.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
export FIXTURES="$work" GITHUB_REPOSITORY=example/widgets GITHUB_REF=refs/heads/main
export PATH="$work:$PATH" RELEASE_TREE_CHECK_GH="$work/gh"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file
export GIT_AUTHOR_NAME='Release fixture' GIT_AUTHOR_EMAIL=release@example.invalid
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"

cat > "$work/gh" <<'STUB'
#!/usr/bin/env bash
set -eu
if [[ ${1-} != api || ${2-} != --paginate || ${3-} != graphql ]]; then
  printf 'unexpected GitHub request: %s\n' "$*" >> "$FIXTURES/unexpected"
  exit 97
fi
cat "$FIXTURES/refs"
[[ ${FAIL_READ:-} != graphql ]]
STUB
cat > "$work/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
url=${!#}
for arg in "$@"; do
  if [[ $arg == --location || $arg == -L ]]; then
    echo 'unexpected redirect following' >> "$FIXTURES/unexpected"
    exit 97
  fi
done
prefix="${url%%/v1/*}/v1/$GITHUB_REPOSITORY/commits/"
case "$url" in
  https://receipts.example.invalid/*|https://replacement.example.invalid/*) ;;
  *) printf 'unexpected receipt origin: %s\n' "$url" >> "$FIXTURES/unexpected"; exit 97 ;;
esac
path=${url#"$prefix"}
if [[ $path == "$url" || ! $path =~ ^(main|groups)/([a-f0-9]{40})\.json$ ]]; then
  printf 'unexpected receipt request: %s\n' "$url" >> "$FIXTURES/unexpected"
  exit 97
fi
key=${BASH_REMATCH[1]}-${BASH_REMATCH[2]}
printf '%s\n' "$key" >> "$FIXTURES/reads"
[[ ${FAIL_READ:-} != "$key" ]] || exit 28
if [[ -f $FIXTURES/$key && ( ${REPLACEMENT_ONLY:-0} != 1 || $url == https://replacement.example.invalid/* ) ]]; then
  cat "$FIXTURES/$key"
  printf '\n%s' "${HTTP_CODE:-200}"
else
  printf '\n404'
fi
STUB
chmod +x "$work/gh" "$work/curl"

history="$work/history"
checkout="$work/checkout"
git init -q --object-format=sha1 -b main "$history"
git -C "$history" config uploadpack.allowFilter true
printf 'base\n' > "$history/service"
git -C "$history" add service
git -C "$history" commit -qm 'Base checkout'
base=$(git -C "$history" rev-parse HEAD)
git clone -q --depth=1 "file://$history" "$checkout"
mkdir "$checkout/.github"
origin_file="$checkout/.github/release-receipt-origin"
printf 'https://receipts.example.invalid\n' > "$origin_file"
train_ref=refs/heads/automation/merge-bot/group/1
git -C "$history" switch -qc "${train_ref#refs/heads/}"
printf 'new service\n' > "$history/service"
printf 'notes\n' > "$history/notes"
git -C "$history" add service notes
git -C "$history" commit -qm 'Tested group'
group=$(git -C "$history" rev-parse HEAD)
tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
git -C "$history" switch -q main
git -C "$history" checkout "$group" -- service
git -C "$history" commit -qm 'Untested prefix'
prefix_sha=$(git -C "$history" rev-parse HEAD)
git -C "$history" checkout "$group" -- notes
git -C "$history" commit -qm 'Land the exact tested tree'
main=$(git -C "$history" rev-parse HEAD)
[[ $main != "$group" && $(git -C "$history" rev-parse 'HEAD^{tree}') == "$tree" ]]

ref_page() {
  jq -nc --arg sha "$1" --arg tree "$2" --argjson more "${3:-false}" '
    {data: {repository: {refs: {nodes: [{target: {oid: $sha, tree: {oid: $tree}}}],
      pageInfo: {hasNextPage: $more, endCursor: "fixture"}}}}}'
}
base_tree=$(git -C "$history" rev-parse "$base^{tree}")
printf '%s\n' "$(ref_page "$base" "$base_tree" true)" "$(ref_page "$group" "$tree")" > "$work/refs"

receipt() {
  jq -nc --arg repo "$GITHUB_REPOSITORY" --arg ref "$1" --arg sha "$2" --arg tree "$tree" --arg base "$base" '
    {schema: "legion/full-suite-receipt/v1", repository: $repo, protected_ref: "refs/heads/main",
     tested_ref: $ref, tested_sha: $sha, tested_tree: $tree, base_sha: $base,
     source_event_at: "2026-01-01T00:00:00Z", verdict: "success",
     attempt: {number: 1, job_uid: "fixture-job", started_at: "2026-01-01T00:00:01Z", completed_at: "2026-01-01T00:00:02Z",
       invocations: {compiler: "compile-1", full_suite: "suite-1"},
       targets: {required: 4, passed: 4, failed: 0, missing: 0, uncached_local: 1, uncached_remote: 2}}}'
}

expect() (
  local label=$1 sha=$2 want=$3 out rc=0
  shift 3
  : > "$work/unexpected"
  : > "$work/reads"
  cd "$checkout"
  out=$(env GITHUB_SHA="$sha" "$@" bash "$checker") || rc=$?
  if [[ -s $work/unexpected ]]; then
    cat "$work/unexpected" >&2
    exit 1
  fi
  if [[ $want == error ]]; then
    [[ $rc != 0 && -z $out ]] || { printf '%s: unexpected verdict %q or exit %d\n' "$label" "$out" "$rc" >&2; exit 1; }
  elif [[ $rc != 0 || $out != "$want" ]]; then
    printf '%s: wanted %q, got %q with exit %d\n' "$label" "$want" "$out" "$rc" >&2
    exit 1
  fi
  printf '%s: matched expected verdict\n' "$label"
)

pin=$'tested=true\nrelease_sha='"$main"
printf '{"context":"legion/full-suite","state":"success","sender":{"id":1},"target_url":"https://unrelated.example.invalid/"}\n' > "$work/event.json"
expect 'same-App status alone cannot release' "$main" tested=false GITHUB_EVENT_NAME=status GITHUB_EVENT_PATH="$work/event.json"
expect 'off-main source cannot release' "$main" '' GITHUB_REF="$train_ref"
expect 'tested ref outside main history cannot be a receiving source' "$group" ''

good_group=$(receipt "$train_ref" "$group")
printf '%s\n' "$good_group" > "$work/groups-$group"
expect 'different tree cannot release the prefix' "$prefix_sha" tested=false
expect 'matching group receipt pins the receiving main SHA' "$main" "$pin"
expect 'a valid receipt at a replacement HTTPS origin cannot release' "$main" tested=false \
  LEGION_FULL_SUITE_RECEIPT_ORIGIN=https://replacement.example.invalid REPLACEMENT_ONLY=1
expect 'a repository variable cannot override the enrolled origin' "$main" "$pin" \
  LEGION_FULL_SUITE_RECEIPT_ORIGIN=https://replacement.example.invalid
: > "$origin_file"
expect 'an empty origin cannot release even with a matching receipt at a supplied variable' "$main" error \
  LEGION_FULL_SUITE_RECEIPT_ORIGIN=https://receipts.example.invalid
[[ ! -s "$work/reads" ]]
rm -- "$origin_file"
expect 'a missing origin cannot release even with a matching receipt at a supplied variable' "$main" error \
  LEGION_FULL_SUITE_RECEIPT_ORIGIN=https://receipts.example.invalid
[[ ! -s "$work/reads" ]]
printf 'https://receipts.example.invalid\n' > "$origin_file"
expect 'main receipt transport error does not fall back to group' "$main" error FAIL_READ="main-$main"
expect 'group receipt transport error cannot release' "$main" error FAIL_READ="groups-$group"
expect 'GraphQL transport error cannot release' "$main" error FAIL_READ=graphql
expect 'redirect at protected origin cannot release' "$main" error HTTP_CODE=302
cp "$work/refs" "$work/working-refs"
printf '{"errors":[{"message":"partial GraphQL failure"}]}\n' >> "$work/refs"
expect 'partial train ref response cannot authorize release' "$main" error
printf '\n' > "$work/refs"
expect 'empty train ref response is not an empty list' "$main" error
mv "$work/working-refs" "$work/refs"

for change in '.schema = "wrong"' '.repository = "other/repo"' '.protected_ref = "refs/heads/other"' \
  '.tested_ref = "refs/heads/main"' '.tested_sha = .base_sha' '.tested_tree = .base_sha' '.verdict = "failure"' \
  '.attempt.targets.required = 0' '.attempt.targets.passed = 3' '.attempt.targets.missing = 1' \
  '.attempt.targets.uncached_remote = 4' '.attempt.invocations.full_suite = ""' '.attempt.completed_at = .source_event_at'; do
  jq -c "$change" <<< "$good_group" > "$work/groups-$group"
  expect "invalid group receipt ($change) cannot release" "$main" error
done
printf '%s\n%s\n' "$good_group" "$good_group" > "$work/groups-$group"
expect 'two JSON documents do not prove one receipt' "$main" error
printf '\n' > "$work/groups-$group"
expect 'empty receipt cannot release' "$main" error
printf '%s\n' "$good_group" > "$work/groups-$group"
receipt refs/heads/main "$main" > "$work/main-$main"
expect 'exact main receipt does not need any group evidence' "$main" "$pin" FAIL_READ=graphql
[[ $(<"$work/reads") == "main-$main" && $(git -C "$checkout" rev-parse HEAD) == "$base" ]]
git -C "$checkout" remote set-url origin "file://$work/missing"
expect 'main history read failure is not a cached verdict' "$main" error
git -C "$checkout" remote set-url origin "file://$history"
git -C "$history" update-ref refs/heads/main "$prefix_sha" "$main"
expect 'a rollback invalidates the previous receiving commit despite its receipt' "$main" ''
