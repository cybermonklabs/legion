#!/usr/bin/env bash
set -euo pipefail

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
mkdir -p .github/workflows bazel/images bazel/tools
cp -- "$root/.github/ci-tools.yaml" .github/
cp -- "$root/.bun-version" "$root/.codex-pin" "$root/MODULE.bazel" .
tools=bazel/tools/tools.MODULE.bazel
cp -- "$root/$tools" "$tools"
cp -- "$root/.github/workflows/release.yaml" "$root/.github/workflows/release-ordered.yaml" .github/workflows/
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
write go.work $'go 1.27.3\nuse (\n  ./packages/daemon\n  ./packages/envoy/infra\n)'
write packages/envoy/infra/go.mod $'module example.org/infra\nrequire golang.org/x/sync v0.25.0'
mkdir -p .github/scripts
cp "$scripts/release-bump.sh" "$scripts/release-plan.sh" .github/scripts/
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
echo 'PASS: the cutover from the old workflow starts a new worker queue'
git tag legion-v2.0.0
printf '%s\n' legion-v2.0.0 > "$work/public"
cat > "$work/gh" <<'SH'
#!/usr/bin/env bash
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
  cp -- "$root/$tools" "$tools"
  commit 'restore a unique selected version'
done

legion_args=$(yq -er '.env.LEGION_VERSION_ARGS' .github/workflows/release-ordered.yaml)
read -ra args <<< "$legion_args"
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

change_tool_digest() {
  local digest other
  digest=$(TOOL="$1" yq -er '.tools[] | select(.name == strenv(TOOL)) | .digest' .github/ci-tools.yaml)
  other="0${digest:1}"
  if [[ $other == "$digest" ]]; then other="1${digest:1}"; fi
  TOOL="$1" DIGEST="$other" yq -i '(.tools[] | select(.name == strenv(TOOL)) | .digest) = strenv(DIGEST)' .github/ci-tools.yaml
  commit "change the $1 tool digest"
}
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

write README.md updated
commit 'unrelated successor'
expect false 'unrelated immediate successor' "$missed" HEAD
expect true 'role change survives an unpublished predecessor' "$published" HEAD
test "$(source_key HEAD)" = "$missed"
git remote add origin "$work/repo"
workflow="$root/.github/workflows/worker-image.yaml"
fence=$(yq -er '.jobs.freshness.steps[] | select(.id == "proof") | .run' "$workflow")
writer_check=$(yq -er '.jobs.publish.steps[] | select(.id == "source") | .run' "$workflow")
proof() {
  : > "$work/proof"
  env GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$1" GITHUB_WORKSPACE="$root" \
    GITHUB_OUTPUT="$work/proof" bash -eo pipefail -c "$fence" || return
  grep '^tip=' "$work/proof" | cut -d= -f2
}
current() {
  local tip=${2:-}
  if [[ $# == 1 ]]; then tip=$(proof "$1") || return; fi
  : > "$work/accepted"
  env GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$1" GITHUB_WORKSPACE="$root" \
    CHECKED_TIP="$tip" GITHUB_OUTPUT="$work/accepted" bash -eo pipefail -c "$writer_check" || return
  if grep -Fxq current=false "$work/accepted"; then
    test "$(wc -l < "$work/accepted")" -eq 1 || return 1
  else
    for package in pi_envoy pi_legion claude; do
      grep -Fxq "$package=true" "$work/accepted" || return 1
    done
  fi
  grep '^current=' "$work/accepted"
}
test "$(current "$missed")" = current=true
prior_proof=$(proof "$missed")
if current "$missed" "" >/dev/null; then echo "Absent writer proof was accepted" >&2; exit 1; fi
expect_plan version=2.0.1
git tag legion-v2.0.1 "$missed"
expect_plan version=2.0.2
printf '%s\n' legion-v2.0.1 >> "$work/public"
expect_plan skip=true
echo 'PASS: an unrelated push shares the build queue and admits a delayed publisher'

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

before_claude=$(git rev-parse HEAD)
replace .github/workflows/release-ordered.yaml '--npm @sjawhar/codex-envoy' \
  '--npm @sjawhar/codex-envoy --patch-path packages/claude-envoy/'
commit 'change only the shared Claude and Codex release policy'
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
write .github/scripts/ci-tools.sh 'ci_tools_field() { return 1; }'
commit 'change the CI tool fetcher'
policy_only 'the tool fetcher'
write .github/actions/setup-bun/action.yml 'runs: {using: composite, steps: []}'
commit 'change the plugin installer'
policy_only 'the plugin installer'
replace .github/workflows/release-ordered.yaml 'run: .github/scripts/release-pi-legion-version.sh' \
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
write packages/claude-envoy/src/plugin.ts changed
commit 'fix: change a jointly released package outside the worker'
test "$(source_key HEAD)" = "$(git rev-parse HEAD)"
echo 'PASS: package version inputs separate queues but an excluded test does not'

write docs/site/package.json '{"fixture": true}'
commit 'change the re-included workspace manifest'
expect true 'negated ignore rule restores the site manifest' HEAD^ HEAD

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

replace .github/workflows/release-ordered.yaml dev.legion.omp-version= dev.legion.omp-version-test=
commit 'change a worker image label'
expect true 'the worker recipe changes the image config' HEAD^ HEAD

replace bazel/images/worker_notice_sources.bzl 3fd592a70bd1c1a83efd3f9191945e57243f26b34a241fe8d4182b5c04258a1b 7fd592a70bd1c1a83efd3f9191945e57243f26b34a241fe8d4182b5c04258a1b
commit 'change the source checksum for the bundled notices'
expect true 'changed worker notice source outside the Docker context' HEAD^ HEAD

replace bazel/images/images.MODULE.bazel dockerfile\ =\ \"//packages/daemon:docker/worker.Dockerfile\" dockerfile\ =\ \"//packages/daemon:docker/worker-trial.Dockerfile\"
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
printf '%s\n' 'RUN --mount=type=bind,source=$DYNAMIC_PATH,target=/mnt cat /mnt' >> "$dockerfile"
commit 'introduce a dynamic source'
expect unknown 'unsupported dynamic bind source' HEAD HEAD
