#!/usr/bin/env bash
set -euo pipefail

mode=${1:-all}
case "$mode" in
  all|selection|planning|image|notices) ;;
  *) printf 'Usage: %s [selection|planning|image|notices]\n' "$0" >&2; exit 2 ;;
esac

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$scripts/../.." && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/worker-inputs.XXXXXX")
if [[ -z ${TEST_TMPDIR:-} ]]; then
  trap 'rm -rf -- "$work"' EXIT
fi
mkdir -- "$work/repo"
cd -- "$work/repo"
git init -q -b main

dockerfile=packages/daemon/docker/worker.Dockerfile
mkdir -p -- "${dockerfile%/*}"
cp -- "$root/$dockerfile" "$dockerfile"
cp -- "$root/.dockerignore" .dockerignore
worker_ignore=.dockerignore
if [[ -f $root/$dockerfile.dockerignore ]]; then
  worker_ignore=$dockerfile.dockerignore
  cp -- "$root/$worker_ignore" "$worker_ignore"
fi
mkdir -p .github/workflows bazel/images bazel/tools
release_profiles=.github/release-version-args.json
cp -- "$root/$release_profiles" "$release_profiles"
cp -- "$root/.github/ci-tools.yaml" .github/
mkdir -p .github/actions/setup-bazel .github/actions/worker-notice-sources
cp "$root/.github/actions/setup-bazel/action.yml" .github/actions/setup-bazel/
cp "$root/.github/actions/worker-notice-sources/action.yml" .github/actions/worker-notice-sources/
cp -- "$root/.bazelversion" "$root/.bun-version" "$root/.codex-pin" "$root/MODULE.bazel" .
tools=bazel/tools/tools.MODULE.bazel
cp -- "$root/$tools" "$tools"
mkdir -p tools/worker-release
cp -- "$root/tools/worker-release/"release-{args.jq,workflow.jq,workflow.yq} tools/worker-release/
cp -- "$root/.github/workflows/release.yaml" "$root/.github/workflows/dispatch-grant-backfill.yaml" .github/workflows/
cp -- "$root/bazel/images/images.MODULE.bazel" "$root/bazel/images/worker_notice_sources.bzl" bazel/images/

write() {
  mkdir -p -- "$(dirname -- "$1")"
  printf '%s\n' "$2" > "$1"
}

commit() {
  git add -Af
  git -c user.name='Worker fixture' -c user.email=worker-fixture@example.invalid \
    -c commit.gpgSign=false -c core.hooksPath=/dev/null commit -qm "$1"
}

expect() {
  local wanted=$1 description=$2 output status=0
  output=$(worker-release changed "$3" "$4" 2>"$work/diagnostic") || status=$?
  if [[ $wanted == unknown ]]; then
    if [[ $status == 1 && -z $output ]]; then
      printf 'ok - %s\n' "$description"
      return
    fi
  elif [[ $status == 0 && $output == "changed=$wanted" ]]; then
    printf 'ok - %s\n' "$description"
    return
  fi
  printf 'FAIL - %s: wanted %s, got status %s and stdout %q\n' "$description" "$wanted" "$status" "$output" >&2
  cat "$work/diagnostic" >&2
  exit 1
}

role=packages/daemon/internal/prompts/roles/tester.md
plugin=packages/pi-legion/src/tools.ts
tool=packages/daemon/docker/webkit-launch.mjs
write "$role" base
write "$plugin" base
write "$tool" base
write docs/site/package.json '{}'
write packages/proof-editor/proof-sdk-fixture.tgz base
if [[ $mode == image || $mode == all ]]; then
  cp -- "$root/package.json" "$root/bun.lock" .
  mkdir -p plugins/host-abi
  cp -- "$root/plugins/host-abi/package.json" plugins/host-abi/
fi
write go.work $'go 1.27.3\nuse (\n  ./packages/daemon\n  ./packages/envoy/infra\n)'
write packages/envoy/infra/go.mod $'module example.org/infra\nrequire golang.org/x/sync v0.25.0'
mkdir -p .github/scripts
cp "$scripts/release-bump.sh" "$scripts/release-plan.sh" .github/scripts/
cp "$scripts/release-worker-notices.sh" .github/scripts/
cp "$scripts/ci-tools.sh" "$scripts/release-push.sh" .github/scripts/
cp "$scripts/release-pi-envoy-extensions.sh" .github/scripts/
write packages/daemon/.changie.yaml $'changesDir: .changes\nunreleasedDir: unreleased\nchangelogPath: CHANGELOG.md\nversionExt: md\nchangeFormat: "- {{.Body}}"\nkinds:\n  - label: Change\n    auto: patch'
write .github/workflows/release.yaml $'jobs:\n  legacy:\n    runs-on: ubuntu-24.04'
commit 'old release layout'
cp "$root/.github/workflows/release.yaml" .github/workflows/
commit 'published worker'
published=$(git rev-parse HEAD)
source_key() {
  worker-release source "$1"
}
test "$(source_key HEAD)" = "$published"
echo 'PASS: the cutover from the old workflow changes the worker source key'
git tag legion-v2.0.0
git remote add origin "$work/repo"
printf '%s\n' legion-v2.0.0 > "$work/public"
cat > "$work/gh" <<'SH'
#!/usr/bin/env bash
if [[ $1 == api && $2 == graphql ]]; then
  [[ $# == 8 && "$3 $4 $5 $6 $7" == '-f owner=example -f name=project -f' ]] || exit 2
  prefix='query=query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {'
  [[ $8 == "$prefix"* ]] || exit 2
  rest=${8#"$prefix"}
  field='^ (r[0-9]+): release\(tagName: "(legion-v[0-9]+\.[0-9]+\.[0-9]+)"\) \{ isDraft isPrerelease \}(.*)$'
  result='{}'
  while [[ $rest =~ $field ]]; do
    alias=${BASH_REMATCH[1]} tag=${BASH_REMATCH[2]} rest=${BASH_REMATCH[3]}
    state=null
    if grep -Fxq "$tag" "$PUBLIC"; then state='{"isDraft":false,"isPrerelease":false}'; fi
    result=$(jq -ce --arg key "$alias" --argjson value "$state" 'select(has($key) | not) | .[$key]=$value' <<< "$result") || exit 2
  done
  [[ $rest == ' } }' && $result != '{}' ]] || exit 2
  jq -c '{data:{repository:.}}' <<< "$result"
  exit
fi
[[ $1 == api && $2 == repos/example/project/releases/tags/* && $3 == --jq ]] || exit 2
if grep -Fxq "${2##*/}" "$PUBLIC"; then
  echo public
else
  echo 'gh: Not Found (HTTP 404)' >&2
  exit 1
fi
SH
chmod +x "$work/gh"
expect_plan() {
  local result
  result=$(env PATH="$work:$PATH" PUBLIC="$work/public" GITHUB_REPOSITORY=example/project \
    bash "$scripts/release-plan.sh" legion-v packages/daemon "$work/notes" --worker-inputs --)
  grep -qxF "$1" <<< "$result"
}
expect_plan skip=true

replace() {
  local text rest
  text=$(<"$1")
  rest=${text#*"$2"}
  [[ $rest != "$text" && $rest != *"$2"* ]] || { echo "Expected one occurrence of $2 in $1" >&2; exit 1; }
  printf '%s%s%s\n' "${text%%"$2"*}" "$3" "$rest" > "$1"
}

change_tool_digest() {
  local digest other
  digest=$(TOOL="$1" yq -er '.tools[] | select(.name == strenv(TOOL)) | .digest' .github/ci-tools.yaml)
  other="0${digest:1}"
  if [[ $other == "$digest" ]]; then other="1${digest:1}"; fi
  TOOL="$1" DIGEST="$other" yq -i '(.tools[] | select(.name == strenv(TOOL)) | .digest) = strenv(DIGEST)' .github/ci-tools.yaml
  commit "change the $1 tool digest"
}

workflow="$root/.github/workflows/worker-image.yaml"
fence=$(yq -er '.jobs.freshness.steps[] | select(.id == "proof") | .run' "$workflow")
writer_check=$(yq -er '.jobs.publish.steps[] | select(.id == "source") | .run' "$workflow")
required_publication=$(yq -er '.jobs.publish.env.PACKAGE_PUBLICATION' "$workflow")
test "$required_publication" = required
proof() {
  : > "$work/proof"
  env GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$1" GITHUB_WORKSPACE="$root" \
    GITHUB_OUTPUT="$work/proof" bash -eo pipefail -c "$fence" || return
  grep '^tip=' "$work/proof" | cut -d= -f2
}
source_check() {
  local source=$1 tip=$2
  shift 2
  : > "$work/accepted"
  local plan='{"legion":{"state":"skipped"},"pi_envoy":{"state":"skipped"},"pi_legion":{"state":"skipped"},"pi_dispatch":{"state":"skipped"},"claude_envoy":{"state":"skipped"},"codex_envoy":{"state":"skipped"},"pi_cipher":{"state":"skipped"},"claude_code_cipher":{"state":"skipped"},"codex_cipher":{"state":"skipped"},"claude_code_dispatch":{"state":"skipped"},"codex_dispatch":{"state":"skipped"}}'
  env -u PACKAGE_PUBLICATION GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$source" GITHUB_WORKSPACE="$root" \
    FRESHNESS_RESULT=success CHECKED_TIP="$tip" WORKER_RELEASE_KEY="$source" \
    GITHUB_OUTPUT="$work/accepted" PLAN="$plan" "$@" bash -eo pipefail -c "$writer_check"
}
current() {
  local tip=${2:-} package
  if [[ $# == 1 ]]; then tip=$(proof "$1") || return; fi
  source_check "$1" "$tip" "PACKAGE_PUBLICATION=$required_publication" || return
  for package in pi_envoy pi_legion pi_dispatch claude codex pi_cipher claude_code_cipher codex_cipher claude_code_dispatch codex_dispatch; do
    grep -Fxq "$package=true" "$work/accepted" || return 1
  done
  grep '^current=' "$work/accepted"
}

for invalid_publication in missing test; do
  publication_env=()
  if [[ $invalid_publication == test ]]; then publication_env=(PACKAGE_PUBLICATION=test); fi
  status=0
  source_check "$published" "$published" "${publication_env[@]}" || status=$?
  test "$status" = 1
  test "$(<"$work/accepted")" = current=true
  printf 'ok - %s package publication mode refuses all package approval outputs\n' "$invalid_publication"
done
test "$(current "$published")" = current=true

profile_change() {
  jq "$1" "$root/$release_profiles" > "$release_profiles"
  commit "$2"
}

worker_change() {
  expect true "$1" HEAD^ HEAD
  expect_plan version=2.0.2
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  test "$(current "$(git rev-parse HEAD^)")" = current=false
}

test_selection() {
  replace "$tools" 'row = "shellcheck-darwin-arm64"' 'row = "shellcheck-darwin-amd64"'
  commit 'change only the macOS ShellCheck row'
  expect false 'non-worker tool in the mounted Bazel manifest' HEAD^ HEAD
  expect_plan skip=true
  test "$(source_key HEAD)" = "$published"
  cp -- "$root/$tools" "$tools"
  commit 'restore the unrelated row'

  version=$(cut -d ' ' -f 1 .codex-pin)
  integrity=$(awk -F '"' -v version="$version" '$2 == "codex_linux_amd64" { active=1 }
    active && $2 == version { print $4; exit }' "$tools")
  [[ $integrity == sha512-* ]]
  entry="\"$version\": \"$integrity\""
  replace "$tools" "$entry}," "$entry},  # pinned Codex archive"
  commit 'annotate the pinned Codex archive'
  test "$(source_key HEAD)" = "$published"
  expect false 'the installer ignores an integrity map comment' HEAD^ HEAD
  expect_plan skip=true
  replace "$tools" "$entry" "\"0.0.0\": \"$integrity\", $entry"
  commit 'add a different Codex version to the same integrity map'
  expect false 'unused version in the native Codex row' HEAD^ HEAD
  expect_plan skip=true
  other="sha512-A${integrity:8}"
  if [[ $other == "$integrity" ]]; then other="sha512-B${integrity:8}"; fi
  replace "$tools" "$entry" "\"$version\": \"$other\""
  commit 'change only the selected Linux Codex integrity'
  expect true 'active Linux Codex digest' HEAD^ HEAD
  expect_plan version=2.0.1
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  cp -- "$root/$tools" "$tools"
  commit 'restore the selected integrity'
  expect_plan skip=true
  for selection in "missing" "ambiguous"; do
    if [[ $selection == missing ]]; then
      replace "$tools" "$entry" "\"0.0.0\": \"$integrity\""
    else
      replace "$tools" "$entry" "$entry, $entry"
    fi
    commit "$selection Codex selection"
    expect unknown "$selection Codex integrity cannot prove unchanged" HEAD^ HEAD
    expect_plan skip=false
    for candidate in HEAD HEAD^; do
      test "$(worker-release proof "$candidate" 2> "$work/diagnostic")" = tip=unavailable
      grep -Fq "$selection Codex integrity" "$work/diagnostic"
    done
    cp -- "$root/$tools" "$tools"
    commit 'restore a unique selected version'
  done

  raw=$(jq -ser --arg family legion -f "$root/tools/worker-release/release-args.jq" "$release_profiles")
  mapfile -t args <<< "$raw"
  read -r version arm64 < .codex-pin
  other="sha512-A${arm64:8}"
  if [[ $other == "$arm64" ]]; then other="sha512-B${arm64:8}"; fi
  write .codex-pin "$version $other"
  commit 'docs: refresh only the ARM64 integrity'
  test "$("$scripts/release-bump.sh" 2.0.0 HEAD^..HEAD "${args[@]}")" = 2.0.1
  result=$(env PATH="$work:$PATH" PUBLIC="$work/public" GITHUB_REPOSITORY=example/project \
    bash "$scripts/release-plan.sh" legion-v packages/daemon "$work/notes" --worker-inputs "${args[@]}")
  grep -qxF version=2.0.1 <<< "$result"
  echo 'PASS: the ARM64-only pin edit retains the mandatory Legion release bump'
  cp -- "$root/.codex-pin" .
  commit 'restore the release pin'

  change_tool_digest bun-linux-x64-baseline
  expect false 'a Bun variant not used for the worker notice install' HEAD^ HEAD
  expect_plan skip=true
  fallback=$(git rev-parse HEAD)
  test "$(source_key HEAD)" = "$fallback"
  change_tool_digest shellcheck
  expect false 'unrelated lint tool digest' HEAD^ HEAD
  expect_plan skip=true
  test "$(source_key HEAD)" = "$fallback"
  change_tool_digest bun-linux-x64
  expect true 'Bun toolchain digest alone selects the worker' HEAD^ HEAD
  expect_plan version=2.0.1
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  change_tool_digest bazel
  expect true 'Bazel digest used by the notice action' HEAD^ HEAD
  change_tool_digest bazelisk
  expect true 'Bazelisk digest used by the notice action' HEAD^ HEAD
  cp -- "$root/.github/ci-tools.yaml" .github/
  commit 'restore the tool manifest'
  expect_plan skip=true
  write .bun-version 0.0.0
  commit 'change the Bun version pin'
  expect true 'Bun version file selects the worker' HEAD^ HEAD
  expect_plan version=2.0.1
  cp -- "$root/.bun-version" .
  commit 'restore the Bun version pin'
  expect_plan skip=true

  expect false 'same commit' "$published" "$published"
  write "$role" updated
  expect false 'worktree edit outside both revisions' "$published" HEAD
  commit 'change a role prompt'
  missed=$(git rev-parse HEAD)
  expect true 'role prompt' "$published" "$missed"
  test "$(source_key HEAD)" = "$missed"
  expect_plan version=2.0.1
  git -c user.name='Worker fixture' -c user.email=worker-fixture@example.invalid \
    -c commit.gpgSign=false -c core.hooksPath=/dev/null commit --allow-empty -qm 'advance without changing the tracked tree'
  test "$(current "$missed")" = current=true


  write README.md updated
  commit 'unrelated successor'
  expect false 'unrelated immediate successor' "$missed" HEAD
  expect true 'role change survives an unpublished predecessor' "$published" HEAD
  test "$(source_key HEAD)" = "$missed"
  test "$(current "$missed")" = current=false
  test "$(current "$(git rev-parse HEAD)")" = current=true
  test "$(current "$missed" "")" = current=false
  grep -Fxq 'proof_failed=true' "$work/accepted"
  expect_plan version=2.0.1
  git tag legion-v2.0.1 "$missed"
  expect_plan version=2.0.2
  printf '%s\n' legion-v2.0.1 >> "$work/public"
  expect_plan skip=true
  echo 'PASS: equal tracked trees preserve pending publication and a fresh plan covers a coalesced source'
}

prepare_planning_fixture() {
  write "$role" updated
  commit 'change a role prompt'
  missed=$(git rev-parse HEAD)
  prior_proof=$(proof "$missed")
  test "$prior_proof" = "$missed"
  write README.md updated
  commit 'unrelated successor'
  git tag legion-v2.0.1 "$missed"
  printf '%s\n' legion-v2.0.1 >> "$work/public"
}

test_planning() {
  replace packages/envoy/infra/go.mod 'v0.25.0' 'v0.26.0'
  commit 'change only the workspace module excluded from Docker'
  expect true 'the archive still builds with the infra module graph' HEAD^ HEAD
  expect_plan version=2.0.2
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  test "$(current "$missed")" = current=false
  replace packages/envoy/infra/go.mod 'v0.26.0' 'v0.25.0'
  commit 'restore the workspace graph'
  expect_plan skip=true
  write packages/envoy/infra/other.go 'package infra'
  commit 'edit unrelated implementation in the same module'
  expect false 'unlinked infrastructure source is still excluded' HEAD^ HEAD
  test "$(source_key HEAD)" = "$(git rev-parse HEAD^)"
  expect_plan skip=true


  profile_change '.legion_envoy.paths += ["docs/consumer-only/"]' 'only the Listener changes its version policy'
  expect false 'Listener version policy' HEAD^ HEAD
  expect_plan skip=true
  test "$(source_key HEAD)" = "$(source_key HEAD^)"
  test "$(current "$(git rev-parse HEAD^)")" = current=false
  test "$(current "$(git rev-parse HEAD)")" = current=true
  for family in legion pi_legion pi_envoy pi_dispatch; do
    profile_change ".$family.paths += [\"docs/baked-package/\"]" "change the $family release profile"
    worker_change "$family version inputs"
    cp "$root/$release_profiles" "$release_profiles"
    commit "restore $family profile"
  done

  profile_change '.pi_envoy.paths += ["doc fixtures/*.txt", ":(exclude)doc fixtures/skip.txt"] | .pi_envoy.patch_paths = ["doc fixtures/*.txt"]' 'use a package pathspec'
  policy=$(git rev-parse HEAD)
  write 'doc fixtures/skip.txt' excluded
  commit 'change only an excluded package path'
  test "$(source_key HEAD)" = "$policy"
  write 'doc fixtures/ship.txt' included
  commit 'change an included package path'
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  cp "$root/$release_profiles" "$release_profiles"
  commit 'restore package pathspecs'

  before_claude=$(git rev-parse HEAD)
  profile_change '.claude_envoy.patch_paths += ["packages/claude-envoy/"]' 'change only the Claude release policy'
  expect false 'package-only planning does not rebuild the worker' HEAD^ HEAD
  expect_plan skip=true
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  test "$(current "$before_claude")" = current=false
  test "$(current "$(git rev-parse HEAD)")" = current=true
  echo 'PASS: changed Claude/Codex arguments fence the older package writer independently'

  plan_version() {
    local result
    result=$(env PATH="$work:$PATH" PUBLIC="$work/public" GITHUB_REPOSITORY=example/project \
      bash .github/scripts/release-plan.sh legion-v packages/daemon "$work/notes" --worker-inputs -- packages/daemon/)
    grep -qxF "version=$1" <<< "$result"
  }
  write "$role" revised
  commit 'fix: update the role before a version policy change'
  role_source=$(git rev-parse HEAD)
  plan_version 2.0.2
  replace .github/scripts/release-bump.sh 'patch=$((patch + 1))' 'patch=$((patch + 2))'
  commit 'change the version policy, not the role'
  plan_version 2.0.3
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  test "$(current "$role_source")" = current=false
  policy_source=$(git rev-parse HEAD)
  replace .github/scripts/release-plan.sh '    conventional=$base' '    version=2.0.4
      conventional=$base'
  commit 'apply a new minimum version for this release'
  plan_version 2.0.4
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  test "$(current "$policy_source")" = current=false
  test "$(current "$(git rev-parse HEAD)")" = current=true
  echo 'PASS: both planner helpers fence the old writer and the next run uses the new version'
  cp "$scripts/release-bump.sh" "$scripts/release-plan.sh" .github/scripts/
  write "$role" updated
  commit 'restore original policy and published role'
  expect_plan skip=true

  policy_only() {
    expect false "$1 only changes release policy" HEAD^ HEAD
    expect_plan skip=true
    test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
    test "$(current "$(git rev-parse HEAD^)")" = current=false
  }
  change_tool_digest changie-aarch64
  expect false 'Changie on an unused platform' HEAD^ HEAD
  test "$(source_key HEAD)" = "$(git rev-parse HEAD^)"
  change_tool_digest bun-linux-x64-baseline
  policy_only 'non-AVX2 or unreadable CPU information on a package builder'
  test "$(current "$(git rev-parse HEAD)")" = current=true
  change_tool_digest changie
  policy_only 'the active Changie digest'
  write .github/actions/install-changie/action.yml 'runs: {using: composite, steps: []}'
  commit 'change the Changie installer'
  policy_only 'the Changie installer'
  replace .github/actions/setup-bazel/action.yml $'            bazel_row=bazel\n' $'            bazel_row=bazel-other\n'
  commit 'change the worker notice setup row'
  worker_change 'notice tool setup'
  cp "$root/.github/actions/setup-bazel/action.yml" .github/actions/setup-bazel/
  commit 'restore the Bazel setup action'
  replace .github/scripts/ci-tools.sh 'ci_tools_field() {' 'ci_tools_field() { return 1;'
  commit 'change the reader used by notice setup'
  worker_change 'notice manifest reader'
  cp "$scripts/ci-tools.sh" .github/scripts/
  commit 'restore the notice manifest reader'
  write .github/scripts/check-loadtest-image.sh 'exit 1'
  commit 'change the loadtest helper only'
  expect false 'unrelated loadtest helper' HEAD^ HEAD
  expect_plan skip=true
  test "$(source_key HEAD)" = "$(source_key HEAD^)"
  test "$(current "$(git rev-parse HEAD^)")" = current=false
  test "$(current "$(git rev-parse HEAD)")" = current=true
  write .github/actions/setup-bun/action.yml 'runs: {using: composite, steps: []}'
  commit 'change the plugin installer'
  policy_only 'the plugin installer'
  replace .github/workflows/release.yaml 'run: .github/scripts/release-pi-legion-version.sh' \
    'run: bash .github/scripts/release-pi-legion-version.sh'
  commit 'change only the plugin packaging job'
  policy_only 'the plugin build job'
  manifest=packages/pi-envoy/package.json
  write "$manifest" '{"omp":{}}'
  bash .github/scripts/release-pi-envoy-extensions.sh
  grep -q 'dist/envoy.js' "$manifest"
  rm "$manifest"
  replace .github/scripts/release-pi-envoy-extensions.sh 'jq '\''.omp.extensions = ["dist/envoy.js"]' \
    'jq '\''.omp.extensions = ["dist/other.js"]'
  write "$manifest" '{"omp":{}}'
  bash .github/scripts/release-pi-envoy-extensions.sh
  grep -q 'dist/other.js' "$manifest"
  rm "$manifest"
  commit 'change only the packed plugin entry point'
  policy_only 'the plugin manifest helper'
  write packages/daemon/.changes/unreleased/policy.yaml $'kind: Change\nbody: pending input'
  commit 'add a pending fragment'
  plan_version 2.0.2
  pending=$(git rev-parse HEAD)
  change_tool_digest changie
  test "$(current "$pending")" = current=false
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  pending=$(git rev-parse HEAD)
  replace packages/daemon/.changie.yaml 'auto: patch' 'auto: minor'
  commit 'change the version rule used by the pending fragment'
  plan_version 2.1.0
  test "$(current "$pending")" = current=false
  test "$(current "$(git rev-parse HEAD)")" = current=true
  echo 'PASS: the pending fragment is replanned with the current Changie configuration'
  rm packages/daemon/.changes/unreleased/policy.yaml
  replace packages/daemon/.changie.yaml 'auto: minor' 'auto: patch'
  commit 'restore the package config and remove the pending fragment'
  expect_plan skip=true

  write "$plugin" updated
  commit 'change an embedded plugin'
  test "$(current "$missed" "$prior_proof")" = current=false
  echo 'PASS: a new main input between preflight and signing invalidates the old proof'
  expect true 'embedded Pi Legion plugin' HEAD^ HEAD
  plugin_source=$(git rev-parse HEAD)
  test "$(source_key HEAD)" = "$plugin_source"
  test "$(current "$missed")" = current=false
  test "$(current "$plugin_source")" = current=true
  expect_plan version=2.0.2
  git tag legion-v2.0.2 "$plugin_source"
  expect_plan version=2.0.2
  test "$(current "$missed")" = current=false
  test "$(current "$plugin_source")" = current=true
  printf '%s\n' legion-v2.0.2 >> "$work/public"
  expect_plan skip=true
  write "$plugin" base
  commit 'revert the plugin after publication'
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  test "$(current "$missed")" = current=false
  echo 'PASS: a newer worker can finish first; neither a retry nor a revert revives the old publisher'

  backfill=.github/workflows/dispatch-grant-backfill.yaml
  published_source=$(source_key HEAD)
  yq -i '.jobs.upload."timeout-minutes" = 11' "$backfill"
  commit 'change only the direct backfill upload'
  expect false 'direct backfill does not change worker build inputs' HEAD^ HEAD
  test "$(source_key HEAD)" = "$published_source"
  yq -i '.jobs.plan_releases."timeout-minutes" = 16' "$backfill"
  commit 'change the shared workflow production plan'
  expect false 'production planning changes do not change worker build inputs' HEAD^ HEAD
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
}

test_image() {
  write packages/pi-legion/.changes/unreleased/new-version.yaml 'kind: Fixed'
  commit 'change the planned version of the embedded plugin'
  expect true 'embedded plugin version inputs outside the Docker context' HEAD^ HEAD

  chmod +x "$tool"
  git update-index --chmod=+x "$tool"
  commit 'change only the tool file mode'
  expect true 'worker tool executable bit' HEAD^ HEAD

  write .codex-pin 1.2.3
  commit 'change the native Codex pin'
  expect true 'native Codex version selects the worker' HEAD^ HEAD
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  write packages/daemon/docker/install-codex.sh changed
  commit 'change the native Codex installer'
  expect true 'native Codex installer selects the worker' HEAD^ HEAD

  write packages/daemon/.changes/unreleased/fixture.yaml ignored
  write packages/daemon/internal/api/testdata/fixture.txt ignored
  write packages/daemon/internal/api/fixture_test.go ignored
  write docs/worker-notes.md ignored
  commit 'touch excluded leaves in copied directories'
  expect false 'changelog, test data, Go test and docs' HEAD^ HEAD
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  write packages/daemon/internal/api/fixture_test.go updated
  commit 'fix: update a daemon test alone'
  test "$(source_key HEAD)" = "$(git rev-parse HEAD^)"
  write packages/claude-envoy/scripts/build.ts changed
  commit 'fix: change the builder copied into the worker plugin stage'
  expect true 'Claude and Codex bundle builder inside the Docker context' HEAD^ HEAD
  test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  echo 'PASS: the installed bundle input changes the worker source key and an excluded daemon test does not'

  write docs/site/package.json '{"fixture": true}'
  commit 'change the re-included workspace manifest'
  expect true 'negated ignore rule restores the site manifest' HEAD^ HEAD

  for dependency in package.json bun.lock plugins/host-abi/package.json; do
    printf '\n' >> "$dependency"
    commit "change the worker workspace input $dependency"
    expect true "workspace input $dependency selects the worker" HEAD^ HEAD
    test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
  done
  cp -- "$worker_ignore" "$work/pre-host-abi-ignore"
  printf '\nplugins/host-abi/package.json\n' >> "$worker_ignore"
  commit 'exclude the host-abi workspace manifest'
  expect true 'active worker context ignore changes select the worker' HEAD^ HEAD
  printf '\n' >> plugins/host-abi/package.json
  commit 'change the excluded host-abi manifest'
  expect false 'excluded host-abi manifest does not select the worker' HEAD^ HEAD
  cp -- "$work/pre-host-abi-ignore" "$worker_ignore"
  commit 'restore the host-abi workspace manifest to the context'
  expect true 'restoring the workspace manifest selects the worker' HEAD^ HEAD
  printf '\n' >> plugins/host-abi/package.json
  commit 'change the restored host-abi workspace manifest'
  expect true 'restored host-abi manifests select the worker again' HEAD^ HEAD

  write packages/proof-editor/proof-sdk-fixture.tgz updated
  commit 'change a wildcard source'
  expect true 'wildcard COPY' HEAD^ HEAD

  replace MODULE.bazel 'version_file = "//:.bun-version"' 'version_file = "//:.trial-version"'
  commit 'change the Bun toolchain input binding'
  expect true 'worker notice toolchain declaration' HEAD^ HEAD
  write bazel/bun/finalize-cyclic-bins.mjs changed
  commit 'change the installer used to produce the CLI notice inputs'
  expect true 'Bun install finalizer' HEAD^ HEAD
  write packages/daemon/docker/codegraph/patches/cli.patch changed
  commit 'patch the installed CLI used for the notices'
  expect true 'CLI install patch outside the Docker context' HEAD^ HEAD

  replace .github/workflows/release.yaml packages/envoy/docker/loadtest.Dockerfile packages/envoy/docker/loadtest-trial.Dockerfile
  commit 'change the Loadtest build recipe'
  expect false 'unrelated release workflow job' HEAD^ HEAD
  test "$(source_key HEAD)" = "$(git rev-parse HEAD^)"

  old_workflow=$(git rev-parse HEAD^:.github/workflows/release.yaml)
  git config uploadpack.allowFilter true
  git clone -q --filter=blob:none "file://$work/repo" "$work/partial"
  if GIT_NO_LAZY_FETCH=1 git -C "$work/partial" cat-file -e "$old_workflow" 2>/dev/null; then
    echo 'Partial clone fixture unexpectedly fetched the predecessor workflow' >&2
    exit 1
  fi
  (cd "$work/partial" && expect false 'unrelated workflow job in a partial checkout' HEAD^ HEAD)

  replace .github/workflows/release.yaml dev.legion.omp-version= dev.legion.omp-version-test=
  commit 'change a worker image label'
  expect true 'the worker recipe changes the image config' HEAD^ HEAD

  replace bazel/images/worker_notice_sources.bzl 3fd592a70bd1c1a83efd3f9191945e57243f26b34a241fe8d4182b5c04258a1b 7fd592a70bd1c1a83efd3f9191945e57243f26b34a241fe8d4182b5c04258a1b
  commit 'change the source checksum for the bundled notices'
  expect true 'changed worker notice source outside the Docker context' HEAD^ HEAD

  replace bazel/images/images.MODULE.bazel 'omp_pin = "//:.omp-pin"' 'omp_pin = "//:.omp-trial-pin"'
  commit 'change the worker notice source definition'
  expect true 'changed notice repository input' HEAD^ HEAD

  write MODULE.bazel.lock '{"fixture":"cached testing dependency"}'
  commit 'change shared Bazel test metadata'
  expect false 'unrelated Bazel setup state' HEAD^ HEAD

  write .github/go-release-targets.json '{"legion":["linux/amd64"],"envoy":["amd64"]}'
  commit 'record release archive platforms'
  expect true 'new Legion archive manifest' HEAD^ HEAD
  test ! -s "$work/diagnostic"
  write .github/go-release-targets.json '{"legion":["linux/amd64"],"envoy":["amd64","arm64"]}'
  commit 'add an Envoy archive platform'
  expect false 'Envoy-only archive platform change' HEAD^ HEAD
  write .github/go-release-targets.json '{"legion":["linux/amd64","linux/arm64"],"envoy":["amd64","arm64"]}'
  commit 'add a Legion archive platform'
  expect true 'changed platform of a required Legion release archive' HEAD^ HEAD
  test "$(bash .github/scripts/release-push.sh legion-targets)" = $'linux/amd64\nlinux/arm64'
  replace .github/scripts/release-push.sh '    targets+=("${BASH_REMATCH[1]}")' '    [[ ${BASH_REMATCH[1]} == linux/arm64 ]] || targets+=("${BASH_REMATCH[1]}")'
  commit 'change only the archive target reader'
  test "$(bash .github/scripts/release-push.sh legion-targets)" = linux/amd64
  expect true 'consumed archive target list' HEAD^ HEAD
  test "$(current "$(git rev-parse HEAD^)")" = current=false

  cat >> "$dockerfile" <<'DOCKERFILE'
COPY fixture/new-copy.txt /tmp/
ADD ["fixture/new-add.txt", "/tmp/"]
COPY --from=plugin-deps /opt/omp-plugins/package.json /tmp/stage-package.json
RUN --network=none \
    --mount=src=fixture/new-mount.txt,dst=/mnt/mounted \
    cat /mnt/mounted
DOCKERFILE
  for source in new-copy new-add new-mount; do
    write "fixture/$source.txt" base
  done
  commit 'introduce new explicit and mounted sources'
  expect true 'Dockerfile change' HEAD^ HEAD

  for source in new-copy new-add new-mount; do
    write "fixture/$source.txt" updated
    commit "change $source alone"
    expect true "new Dockerfile source $source" HEAD^ HEAD
  done

  write opt/omp-plugins/package.json updated
  commit 'add a repository path used only by another Docker build stage'
  expect false 'build stage COPY does not read the repository path' HEAD^ HEAD

  cp -- "$root/.codex-pin" .
  printf 'COPY %s /tmp/extra-tools\n' "$tools" >> "$dockerfile"
  commit 'also copy the entire tool manifest'
  replace "$tools" 'row = "shellcheck-darwin-arm64"' 'row = "shellcheck-darwin-amd64"'
  commit 'change an independently copied tool input'
  expect true 'a separate COPY must still track the full manifest' HEAD^ HEAD

  printf '%s\n' 'packages/daemon/internal/api/fixture*' '!packages/daemon/internal/api/fixture_test.go' > "$dockerfile.dockerignore"
  commit 'add a Dockerfile-specific ignore file'
  expect true 'Dockerfile-specific ignore change' HEAD^ HEAD
  write packages/daemon/internal/api/fixture-notes.md ignored
  commit 'change a file ignored only by the Dockerfile-specific ignore file'
  expect false 'Dockerfile-specific ignore excludes a copied descendant' HEAD^ HEAD
  write packages/daemon/internal/api/fixture_test.go included
  commit 'change an input restored by the Dockerfile-specific ignore file'
  expect true 'Dockerfile-specific ignore replaces the root rules' HEAD^ HEAD

  git rm -q -- fixture/new-copy.txt
  commit 'delete a Dockerfile input'
  expect true 'deleted Dockerfile input' HEAD^ HEAD

  expect unknown 'missing commit' no-such-ref HEAD
  local valid_worker_key
  valid_worker_key=$(source_key HEAD)
  profile_change '.legion_envoy.npm = [""]' 'invalidate the current shared Listener profile'
  if proof HEAD > "$work/rejected" 2> "$work/diagnostic"; then
    echo 'A malformed current Listener profile must fail shared validation.' >&2
    exit 1
  fi
  test ! -s "$work/rejected"
  grep -Fq "$release_profiles" "$work/diagnostic"
  cp "$root/$release_profiles" "$release_profiles"
  commit 'restore the current Listener profile'
  expect false 'the historical malformed Listener profile is outside the worker projection' HEAD^ HEAD
  test "$(source_key HEAD)" = "$valid_worker_key"
  test "$(proof HEAD)" = "$(git rev-parse HEAD)"

  printf '%s\n' 'RUN --mount=type=bind,source=$DYNAMIC_PATH,target=/mnt cat /mnt' >> "$dockerfile"
  commit 'introduce a dynamic source'
  expect unknown 'unsupported dynamic bind source' HEAD HEAD
  test "$(proof HEAD 2> "$work/diagnostic")" = unavailable
  grep -q 'unresolved mount source' "$work/diagnostic"
  test "$(current HEAD unavailable)" = current=false
  for invalid in \
    'del(.legion.npm)' '.pi_envoy.patch_paths = null' '.pi_legion.path = .pi_legion.paths | del(.pi_legion.paths)' \
    '.pi_envoy.npm = [""]' '.pi_envoy.npm += [""]' '.legion.paths += ["line\nbreak"]' '.claude_envoy.npm += [null]' \
    '.pi_legion.NPM = .pi_legion.npm | del(.pi_legion.npm)' '.Legion = .legion | del(.legion)' \
    '.pi_envoy.paths = []' '.pi_legion.patch_paths = ["not-in-paths/"]' \
    '.claude_envoy.paths += ["--"] | .claude_envoy.patch_paths = ["--"]'; do
    profile_change "$invalid" 'invalidate a shared profile alongside the unsupported worker input'
    if proof HEAD > "$work/rejected" 2> "$work/diagnostic"; then
      echo 'Malformed shared policy was hidden by a worker-only refusal.' >&2
      exit 1
    fi
    test ! -s "$work/rejected"
    grep -Fq "$release_profiles" "$work/diagnostic"
    cp "$root/$release_profiles" "$release_profiles"
    commit 'restore the shared policy before the next control'
  done
  git rm -q -- "$release_profiles"
  commit 'remove the shared version profiles'
  if proof HEAD > "$work/rejected" 2> "$work/diagnostic"; then
    echo 'Missing shared policy was hidden by a worker-only refusal.' >&2
    exit 1
  fi
  test ! -s "$work/rejected"
  grep -Fq "$release_profiles" "$work/diagnostic"
  git remote set-url origin "$work/absent"
  if proof HEAD; then echo 'An unreadable main was treated as a worker-only refusal.' >&2; exit 1; fi
}

test_notices() {
  local helper="$scripts/release-worker-notices.sh" plan baseline included same different code=0
  plan_for_notice() {
    env PATH="$work:$PATH" PUBLIC="$work/public" GITHUB_REPOSITORY=example/project \
      bash "$scripts/release-plan.sh" legion-v packages/daemon "$work/notes" --worker-inputs "$@"
  }
  mkdir "$work/old-context" "$work/new-context"
  write "$work/old-context/NOTICE" original
  write "$work/new-context/NOTICE" original
  same=$("$helper" digest "$work/old-context")
  write "$work/new-context/NOTICE" Original
  different=$("$helper" digest "$work/new-context")
  write "$work/new-context/NOTICE" original
  baseline=$(plan_for_notice --notice-baseline)
  test "$baseline" = "baseline=$published"
  write docs/worker-setup.md documentation
  commit 'only documentation'
  "$helper" same-workspace "$published" "$published"
  "$helper" same-workspace "$published" HEAD || code=$?
  test "$code" = 1
  plan=$(plan_for_notice --notice-evidence "$(git rev-parse HEAD):$published:same")
  grep -Fxq notice_ready=false <<< "$plan"
  plan=$(plan_for_notice --notice-evidence "$(git rev-parse HEAD):$published:same" --notice-context "$same")
  grep -Fxq skip=true <<< "$plan"
  grep -Fxq "notice_baseline=$published" <<< "$plan"
  grep -Fxq "notice_context=$same" <<< "$plan"

  write bazel/images/worker-sources.patch first
  printf '\n%s\n' 'single_version_override(module_name = "rules_pkg", patches = ["//bazel/images:worker-sources.patch"])' >> bazel/images/images.MODULE.bazel
  commit 'import a patched notice packager'
  included=$(git rev-parse HEAD)
  write docs/worker-setup.md 'new documentation'
  commit 'coalesce the change with a docs push'
  code=0
  "$helper" same-workspace "$published" HEAD || code=$?
  test "$code" = 1
  if "$helper" same-workspace "$included" HEAD; then
    echo 'A new tracked document was omitted from notice comparison.' >&2
    exit 1
  fi
  plan=$(plan_for_notice --notice-evidence "$(git rev-parse HEAD):$published:different" --notice-context "$different")
  grep -Fxq tag=legion-v2.0.1 <<< "$plan"
  grep -Fxq "notice_baseline=$published" <<< "$plan"
  plan=$(plan_for_notice --notice-evidence "$(git rev-parse HEAD):$published:same" --notice-context "$same")
  grep -Fxq skip=true <<< "$plan"
  source_guard() {
    local head
    head=$(git rev-parse HEAD)
    env PATH="$work:$PATH" PUBLIC="$work/public" GITHUB_REPOSITORY=example/project \
      GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$head" \
      bash "$scripts/release-current-source.sh" legion-v --tag legion-v2.0.2 \
        --worker-release-key "$head" "$@"
  }
  git tag legion-v2.0.2
  test "$(source_guard --worker-notice-baseline 2.0.0 "$published")" = current=true
  git tag legion-v2.0.1 "$published"
  printf '%s\n' legion-v2.0.1 >> "$work/public"
  test "$(source_guard --worker-notice-baseline 2.0.0 "$published")" = current=true
  git tag -d legion-v2.0.1 >/dev/null
  git tag legion-v2.0.1 "$included"
  printf '%s\n' legion-v2.0.1 >> "$work/public"
  test "$(source_guard)" = current=true
  test "$(source_guard --worker-notice-baseline 2.0.0 "$published")" = current=false
  plan=$(plan_for_notice --notice-evidence "$(git rev-parse HEAD):$published:different" --notice-context "$different")
  grep -Fxq notice_ready=false <<< "$plan"
  plan=$(plan_for_notice --notice-evidence "$(git rev-parse HEAD):$included:same" --notice-context "$same")
  grep -Fxq skip=true <<< "$plan"
  grep -Fxq "notice_baseline=$included" <<< "$plan"

  write .gitattributes "$role quality-class=test-data"
  commit 'change only checkout-neutral classification'
  test "$(worker-release changed HEAD^ HEAD --compared-notices)" = changed=false
  write .gitattributes 'docs/worker-setup.md text eol=crlf'
  commit 'change checkout attributes on a document excluded from worker and archive inputs'
  test "$(worker-release changed HEAD^ HEAD --compared-notices)" = changed=false
  write .gitattributes 'packages/envoy/infra/go.mod text eol=crlf'
  commit 'change checkout bytes for the archive workspace'
  test "$(worker-release changed HEAD^ HEAD --compared-notices)" = changed=true
  write .gitattributes "$role text eol=crlf"
  commit 'change checkout bytes through attributes'
  test "$(worker-release changed HEAD^ HEAD --compared-notices)" = changed=true

  touch -d @10 "$work/new-context/NOTICE"
  test "$("$helper" digest "$work/old-context")" = "$("$helper" digest "$work/new-context")"
  write "$work/new-context/NOTICE" Original
  test "$("$helper" digest "$work/old-context")" != "$("$helper" digest "$work/new-context")"
  write "$work/new-context/NOTICE" original
  chmod +x "$work/new-context/NOTICE"
  test "$("$helper" digest "$work/old-context")" != "$("$helper" digest "$work/new-context")"
  chmod -x "$work/new-context/NOTICE"
  mv "$work/new-context/NOTICE" "$work/new-context/OTHER"
  test "$("$helper" digest "$work/old-context")" != "$("$helper" digest "$work/new-context")"
  test "$(proof "$published")" = superseded
  echo 'PASS: the notice context, coalesced baseline, and moved source all bind by exact input'
}

case "$mode" in
  all)
    test_selection
    test_planning
    test_image
    git reset --hard -q "$published"
    git tag -d legion-v2.0.1 legion-v2.0.2 >/dev/null
    printf '%s\n' legion-v2.0.0 > "$work/public"
    git remote set-url origin "$work/repo"
    test_notices
    ;;
  selection) test_selection ;;
  planning)
    prepare_planning_fixture
    test_planning
    ;;
  image) test_image ;;
  notices) test_notices ;;
esac
