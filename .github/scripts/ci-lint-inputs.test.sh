#!/usr/bin/env bash
# Real shallow/partial Git checkouts prove preparation finishes before the collector command.
# A recording Bazel executable inspects stored objects without a build or a network service.
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e | grep -E '^(GIT_|JJ_|GH_|GITHUB_|LEGION_|OMP_SESSION_)')
unset SSH_AUTH_SOCK SSH_ASKPASS BUILD_WORKSPACE_DIRECTORY
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_ALLOW_PROTOCOL=file GIT_CEILING_DIRECTORIES="$work"
mkdir -p "$HOME" "$work/origin" "$work/bin"
origin="$work/origin"
git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }
git_fixture -C "$origin" init -q -b main
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
git_fixture -C "$origin" config uploadpack.allowFilter true

snapshot() {
  local tag=$1
  mkdir -p "$origin/.github" "$origin/nested" "$origin/packages/envoy/internal/dispatch/tables" "$origin/tools/moves/registry/example"
  printf '* quality-class=%s\n' "$tag" > "$origin/.gitattributes"
  printf '* quality-class=%s\n' "$tag-nested" > "$origin/nested/.gitattributes"
  printf 'pins: [%s]\n' "$tag" > "$origin/.github/ci-tools.yaml"
  printf '%s rules\n' "$tag" > "$origin/packages/envoy/.golangci-boundaries.yml"
  printf '%s packages\n' "$tag" > "$origin/packages/envoy/internal/dispatch/tables/lint-packages.txt"
  printf '{"id":"%s"}\n' "$tag" > "$origin/tools/moves/registry/example/manifest.json"
  git_fixture -C "$origin" add .
  git_fixture -C "$origin" commit -q -m "$tag"
}
snapshot root
root=$(git -C "$origin" rev-parse HEAD)
snapshot shell-base
shell=$(git -C "$origin" rev-parse HEAD)
snapshot parent
parent=$(git -C "$origin" rev-parse HEAD)
git_fixture -C "$origin" switch -q -c feature
snapshot head
head=$(git -C "$origin" rev-parse HEAD)
git_fixture -C "$origin" switch -q -c census-base "$root"
snapshot census-base
base=$(git -C "$origin" rev-parse HEAD)

cat > "$work/bin/bazel" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\0' "$@" > "$RECORD/args"
# Enumerating stored objects never lazy-fetches one that preparation forgot.
git cat-file --batch-all-objects --batch-check='%(objectname) %(objecttype)' > "$RECORD/objects"
while IFS= read -r object; do
  grep -qxF "$object" "$RECORD/objects" || { echo "object not prepared: $object" >&2; exit 19; }
done < "$RECORD/expected-objects"
if [ -n "${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-}${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]; then
  echo 'OIDC request variables reached the collector command' >&2
  exit 20
fi
exit "${COLLECT_STATUS:-0}"
SH
chmod +x "$work/bin/bazel"
export PATH="$work/bin:$PATH"

checkout() {
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git clone -q --no-tags --single-branch --branch feature --depth=1 "file://$origin" "$dir"
  mkdir -p "$dir/.github/scripts" "$dir/runner/shard-plan" "$dir/record"
  cp "$script_dir/ci-lint-inputs.sh" "$script_dir/fetch-depth-if-shallow.sh" "$dir/.github/scripts/"
  printf 'before=kept\n' > "$dir/github-env"
  : > "$dir/record/expected-objects"
}
plan() { jq -n --arg base "$1" '{ci_base_sha: $base}' > "$dir/runner/shard-plan/shard-plan.json"; }
expect_commit() { printf '%s commit\n' "$1" >> "$dir/record/expected-objects"; }
expect_blob() {
  printf '%s blob\n' "$(git -C "$origin" rev-parse "$1:$2")" >> "$dir/record/expected-objects"
}
expect_comparisons() {
  local b=$1 s=$2 p=$3
  expect_commit "$head"
  expect_commit "$b"
  expect_blob "$b" .gitattributes
  if [ -n "$s" ]; then
    expect_commit "$s"
    expect_blob "$s" .gitattributes
    expect_blob "$s" nested/.gitattributes
    expect_blob "$s" .github/ci-tools.yaml
  fi
  if [ -n "$p" ]; then
    expect_commit "$p"
    expect_blob "$p" packages/envoy/.golangci-boundaries.yml
    expect_blob "$p" packages/envoy/internal/dispatch/tables/lint-packages.txt
    expect_blob "$p" tools/moves/registry/example/manifest.json
  fi
}
collect() {
  local event=$1 s=${2:-} collector_status=${3:-0}
  # Synthetic canaries: the recording bazel fails when either reaches the collector command.
  local oidc_request=canary-oidc-request oidc_url=canary-oidc-url
  status=0
  (cd "$dir" && RUNNER_TEMP="$dir/runner" GITHUB_WORKSPACE="$dir" GITHUB_ENV="$dir/github-env" \
    GITHUB_EVENT_NAME="$event" SHELLCHECK_BASE="$s" RECORD="$dir/record" COLLECT_STATUS="$collector_status" \
    ACTIONS_ID_TOKEN_REQUEST_TOKEN="$oidc_request" ACTIONS_ID_TOKEN_REQUEST_URL="$oidc_url" \
    .github/scripts/ci-lint-inputs.sh) > "$dir/out" 2> "$dir/err" || status=$?
}
expect_command() {
  local event=$1 b=$2 s=$3
  local -a args=(run --config=ci //tools/bazelci/cmd/lint-inputs -- collect --head "$head" --base "$b")
  if [ -n "$s" ]; then args+=(--shellcheck-base "$s"); fi
  args+=(--event "$event" --mode-helper "$dir/.github/scripts/dispatch-modules-mode.sh" --out "$dir/runner/lint-inputs")
  printf '%s\0' "${args[@]}" > "$dir/expected-args"
  check 'it requests the collector once with the exact H, B, S, event, helper and output' "$(cmp -s "$dir/expected-args" "$dir/record/args" && echo true || echo false)"
}
expect_export() {
  check 'it appends the facts directory only after successful collection' "$(is "$(cat "$dir/github-env")" "$(printf 'before=kept\nLEGION_LINT_INPUTS_DIR=%s/runner/lint-inputs' "$dir")")"
}
no_export() { check 'it exports no facts after failure' "$(is "$(cat "$dir/github-env")" before=kept)"; }

# B, S and P are deliberately different commits, with different required blob contents.
echo 'case: a pull request hydrates B, S and P after the existing blobless base fetch'
checkout
plan "$base"
(cd "$dir" && .github/scripts/fetch-depth-if-shallow.sh --depth=1 --filter=blob:none --no-tags origin "$base") > "$dir/history.log" 2>&1
objects=$(git -C "$dir" cat-file --batch-all-objects --batch-check='%(objectname) %(objecttype)')
base_blob=$(git -C "$origin" rev-parse "$base:.gitattributes")
check 'the history fetch alone lacks the base attributes' "$(is "$(contains "$objects" "^$base_blob blob$")" false)"
check 'the shallow checkout lacks S' "$(is "$(contains "$objects" "^$shell commit$")" false)"
check 'the shallow checkout lacks P' "$(is "$(contains "$objects" "^$parent commit$")" false)"
expect_comparisons "$base" "$shell" "$parent"
collect pull_request "$shell"
check 'preparation succeeds with every comparison object local at collector launch' "$(is "$status" 0)"
expect_command pull_request "$base" "$shell"
expect_export
check 'the existing shallow fetch depth is retained' "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

for event in merge_group workflow_dispatch schedule; do
  echo "case: $event preserves the shared base and its ShellCheck scope"
  checkout
  plan "$base"
  s=$base
  if [ "$event" = schedule ]; then s=''; fi
  expect_comparisons "$base" "$s" ''
  collect "$event"
  check 'preparation succeeds' "$(is "$status" 0)"
  expect_command "$event" "$base" "$s"
  expect_export
done

echo 'case: the approved called workflow keeps its S and non-PR boundary mode'
checkout
plan "$base"
expect_comparisons "$base" "$shell" ''
collect pull_request_review "$shell"
check 'preparation succeeds' "$(is "$status" 0)"
expect_command workflow_call "$base" "$shell"
expect_export

echo 'case: prepared objects need no network and a whole clone stays whole'
checkout
plan "$base"
git -C "$dir" fetch -q --unshallow origin feature census-base
# Explicitly bring S and B trees into the store before disconnecting the origin.
git -C "$dir" cat-file blob "$base:.gitattributes" > /dev/null
expect_comparisons "$base" "$shell" "$parent"
git -C "$dir" remote set-url origin "$work/no-origin"
collect pull_request "$shell"
check 'the already prepared clone succeeds with no origin' "$(is "$status" 0)"
check 'the whole clone stays whole' "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"
expect_export

echo 'case: a missing comparison commit refuses before the collector and export'
checkout
plan 1111111111111111111111111111111111111111
collect workflow_dispatch
check 'the fetch failure propagates' "$(is "$status" 128)"
check 'no collector command ran' "$(is "$(test -e "$dir/record/args" && echo true || echo false)" false)"
no_export

echo 'case: unavailable comparison blobs refuse before collection'
checkout
plan "$base"
(cd "$dir" && .github/scripts/fetch-depth-if-shallow.sh --depth=1 --filter=blob:none --no-tags origin "$base") > "$dir/history.log" 2>&1
git -C "$dir" remote set-url origin "$work/no-origin"
collect schedule
check 'the missing blob read fails' "$(is "$status" 128)"
check 'no collector command ran' "$(is "$(test -e "$dir/record/args" && echo true || echo false)" false)"
no_export

echo 'case: collector failure is not exported as usable facts'
checkout
plan "$head"
collect schedule '' 17
check 'the collector exit status propagates' "$(is "$status" 17)"
expect_command schedule "$head" ''
no_export

summary 'ci-lint-inputs CLI: event inputs, shallow comparison objects, collector command and failures'
