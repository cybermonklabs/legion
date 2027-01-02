#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$root/scenario-junit.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
seed=$work/seed origin=$work/origin.git run=$work/run
mkdir -p "$work/bin" "$seed/.github/scripts" "$seed/packages/envoy/infra/cmd/provider" "$seed/packages/envoy/infra/aws-provider"

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
[[ "$1 $2" == 'api graphql' && ${*: -1} == query=* ]] || { echo "not a release lookup: $*" >&2; exit 2; }
grep -oE 'r[0-9]+: release\(tagName: "[^"]+"\)' <<< "${*: -1}" | cut -d: -f1 |
  jq -Rn '{data: {repository: ([inputs | {key: ., value: {isDraft: false, isPrerelease: false, publishedAt: "2026-12-01T00:00:00Z"}}] | from_entries)}}'
SH
cat > "$work/bin/go" <<'SH'
#!/usr/bin/env bash
case "$*" in
  '-C packages/envoy/infra list -deps '*) echo "$PWD/packages/envoy/infra/cmd/provider" ;;
  '-C packages/envoy/infra list -m -f {{.GoMod}}') echo "$PWD/packages/envoy/infra/go.mod" ;;
  '-C packages/envoy/infra env GOWORK') echo "$PWD/go.work" ;;
  *) echo "unexpected go $*" >&2; exit 2 ;;
esac
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
[[ $# -eq 5 && "$1 $2 $3 $5" == 'view --json --prefer-online versions' ]] || { echo "unexpected npm $*" >&2; exit 2; }
echo '["1.0.0"]'
SH
chmod +x "$work/bin/gh" "$work/bin/go" "$work/bin/npm"

declare -A prefix=(
  [legion]=legion-v [legion_envoy]=legion-envoy-v [pi_envoy]=pi-envoy-v [pi_legion]=pi-legion-v
  [pi_dispatch]=pi-dispatch-v [claude_envoy]=claude-envoy-v [codex_envoy]=codex-envoy-v
  [pi_cipher]=pi-cipher-v [claude_code_cipher]=claude-code-cipher-v [codex_cipher]=codex-cipher-v
  [claude_code_dispatch]=claude-code-dispatch-v [codex_dispatch]=codex-dispatch-v
)
declare -A package=(
  [legion]=packages/daemon [legion_envoy]=packages/envoy [pi_envoy]=packages/pi-envoy
  [pi_legion]=packages/pi-legion [pi_dispatch]=plugins/pi-dispatch [claude_envoy]=packages/claude-envoy
  [codex_envoy]=packages/claude-envoy/codex [pi_cipher]=plugins/pi-cipher
  [claude_code_cipher]=plugins/claude-code-cipher [codex_cipher]=plugins/codex-cipher
  [claude_code_dispatch]=packages/claude-code-dispatch [codex_dispatch]=plugins/codex-dispatch
)
version_args=$root/../release-version-args.json
raw=$(jq -er 'keys[]' "$version_args")
mapfile -t families <<< "$raw"
declare -A args_of=()
path_families=()
for family in "${families[@]}"; do
  args_of[$family]=$(jq -er --arg family "$family" -f "$root/release-version-args.jq" "$version_args")
  grep -qxF -e -- <<< "${args_of[$family]}" || continue
  [ -n "${package[$family]:-}" ] || { echo "FAIL: this test names no package for the release family $family" >&2; exit 1; }
  path_families+=("$family")
done

for script in release-plan-envoy-infra.sh release-plan.sh release-bump.sh release-push.sh; do
  cp "$root/$script" "$seed/.github/scripts/"
done
cp "$root/../envoy-infra-targets.json" "$seed/.github/"
for family in "${path_families[@]}"; do
  mkdir -p "$seed/${package[$family]}/.changes/unreleased"
  touch "$seed/${package[$family]}/.changes/unreleased/.gitkeep"
  cat > "$seed/${package[$family]}/.changie.yaml" <<'YAML'
changesDir: .changes
unreleasedDir: unreleased
changelogPath: CHANGELOG.md
versionExt: md
changeFormat: '- {{.Body}}'
kinds:
  - label: Added
    auto: minor
  - label: Fixed
    auto: patch
YAML
done
echo 'module example.com/infra' > "$seed/packages/envoy/infra/go.mod"
echo 'package main' > "$seed/packages/envoy/infra/cmd/provider/main.go"
echo '{"version": "7.50.0"}' > "$seed/packages/envoy/infra/aws-provider/pins.json"
echo 'go 1.26' > "$seed/go.work"

git init -q --bare -b main "$origin"
git init -q -b main "$seed"
git -C "$seed" config user.name Release
git -C "$seed" config user.email release@example.invalid
git -C "$seed" config commit.gpgsign false
commit() {
  git -C "$seed" add -A
  git -C "$seed" commit -qm "$1"
  git -C "$seed" rev-parse HEAD
}
initial=$(commit 'chore: initial')
echo 'package main // fixed' > "$seed/packages/envoy/infra/cmd/provider/main.go"
commit 'fix(envoy-infra): the provider fix already on the base' > /dev/null
for family in "${path_families[@]}"; do
  printf 'kind: Fixed\nbody: the %s fix already on the base\n' "$family" > "$seed/${package[$family]}/.changes/unreleased/base-Fixed.yaml"
done
base=$(commit 'fix: the fixes already on the base')
echo '{"version": "7.51.0"}' > "$seed/packages/envoy/infra/aws-provider/pins.json"
change=$(commit 'chore(envoy-infra): pin the AWS provider plugin that the provider runs')
printf 'kind: Fixed\nbody: the restored parent fragment\n' > "$seed/packages/envoy/.changes/unreleased/change-Fixed.yaml"
restored=$(commit 'chore(envoy-infra): restore the parent fragment')
git -C "$seed" remote add origin "$origin"
git -C "$seed" push -q origin main
git clone -q "$origin" "$run"

release() {
  local family updates="create refs/tags/envoy-infra-v$1 $2"
  for family in "${path_families[@]}"; do
    updates+=$'\n'"create refs/tags/${prefix[$family]}$1 $2"
  done
  git -C "$origin" for-each-ref --format='delete %(refname)' refs/tags | git -C "$origin" update-ref --stdin
  git -C "$origin" update-ref --stdin <<< "$updates"
}

status=0 result='' scenario=''
provider_plan() {
  git -C "$run" checkout -q --detach "$1"
  status=0
  result=$(cd "$run" && env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RUNNER_TEMP="$work" \
    bash .github/scripts/release-plan-envoy-infra.sh 2> "$work/error") || status=$?
}
family_plan() {
  local family=$1 args
  mapfile -t args <<< "${args_of[$family]}"
  git -C "$run" checkout -q --detach "$2"
  rm -f -- "$work/notes.md"
  status=0
  result=$(cd "$run" && env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project \
    bash .github/scripts/release-plan.sh "${prefix[$family]}" "${package[$family]}" "$work/notes.md" "${args[@]}" 2> "$work/error") || status=$?
}

fail() {
  local line
  printf -v line 'FAIL: %s: %s' "$scenario" "$1"
  printf '%s\nexit status %s, plan:\n%s\n' "$line" "$status" "$result" >&2
  scenario_junit_fail "$scenario" "$line" "exit status $status, plan: ${result%%$'\n'*}"
  cat "$work/error" >&2
  exit 1
}
expect_plan() {
  local what=$1
  shift
  [ "$status" -eq 0 ] && [ "$(sort <<< "$result")" = "$(printf '%s\n' "$@" | sort)" ] || fail "$what: expected the plan $*"
}
expect_notes() {
  local what=$1 notes=''
  shift
  [ ! -e "$work/notes.md" ] || notes=$(sed -n 's/^- //p' "$work/notes.md" | sort)
  [ "$notes" = "$(printf '%s\n' "$@" | sort)" ] || fail "$what: expected exactly these changes in the notes: $*"
}

only_the_provider_gets_the_runtime_version_request_of_the_change() {
  release 1.0.0 "$initial"
  provider_plan "$base"
  expect_plan 'the provider on the base' skip=false superseded=false version=1.0.1 previous=1.0.0 tag=envoy-infra-v1.0.1 notes=false
  provider_plan "$change"
  expect_plan 'the provider with the change, whose version the base already requests' \
    skip=false superseded=false version=1.0.1 previous=1.0.0 tag=envoy-infra-v1.0.1 notes=false
  release 1.0.1 "$base"
  provider_plan "$change"
  expect_plan "the change's own request for the provider, past the base's request, is its runtime version request" \
    skip=false superseded=false version=1.0.2 previous=1.0.1 tag=envoy-infra-v1.0.2 notes=false
}

every_other_release_family_keeps_its_base_plan() {
  local family at args i
  release 1.0.0 "$initial"
  for family in "${path_families[@]}"; do
    for at in base change; do
      family_plan "$family" "${!at}"
      expect_plan "$family at the $at has its base plan" \
        skip=false superseded=false version=1.0.1 previous=1.0.0 "tag=${prefix[$family]}1.0.1" notes=true
      expect_notes "$family at the $at has its base notes" "the $family fix already on the base"
    done
  done
  release 1.0.1 "$base"
  for family in "${path_families[@]}"; do
    family_plan "$family" "$change"
    expect_plan "the change's own request for $family, past the base's request, is none" \
      skip=true superseded=false version= previous=1.0.1 notes=false
    expect_notes "the change's own request for $family writes no notes"
  done
  for family in "${families[@]}"; do
    grep -qxF -e -- <<< "${args_of[$family]}" && continue
    mapfile -t args <<< "${args_of[$family]}"
    status=0 result=${args_of[$family]}
    (( ${#args[@]} % 2 == 0 )) || fail "$family takes no paths, so its arguments must be --npm and --pre-build pairs alone"
    for ((i = 0; i < ${#args[@]}; i += 2)); do
      [[ ${args[i]} == --npm || ${args[i]} == --pre-build ]] ||
        fail "$family takes no paths, so its arguments must be --npm and --pre-build pairs alone"
    done
  done
}

a_restored_parent_fragment_is_seen_though_the_base_requests_its_version() {
  release 1.0.0 "$initial"
  family_plan legion_envoy "$restored"
  expect_plan 'the parent package with the restored fragment, whose version the base already requests' \
    skip=false superseded=false version=1.0.1 previous=1.0.0 tag=legion-envoy-v1.0.1 notes=true
  expect_notes 'the parent package with the restored fragment' 'the legion_envoy fix already on the base' 'the restored parent fragment'
  release 1.0.1 "$base"
  family_plan legion_envoy "$restored"
  expect_plan "the restored fragment's own request for the parent package, past the base's request" \
    skip=false superseded=false version=1.0.2 previous=1.0.1 tag=legion-envoy-v1.0.2 notes=true
  expect_notes "the restored fragment's own notes" 'the restored parent fragment'
  provider_plan "$restored"
  expect_plan "the provider's request with the restored fragment is the change's runtime version request alone" \
    skip=false superseded=false version=1.0.2 previous=1.0.1 tag=envoy-infra-v1.0.2 notes=false
}

scenarios=("$@")
if [ "$#" -eq 0 ]; then
  scenarios=(
    only_the_provider_gets_the_runtime_version_request_of_the_change
    every_other_release_family_keeps_its_base_plan
    a_restored_parent_fragment_is_seen_though_the_base_requests_its_version
  )
fi
for scenario in "${scenarios[@]}"; do
  "$scenario"
  printf 'PASS: %s\n' "$scenario"
  scenario_junit_pass "$scenario"
done
