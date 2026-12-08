#!/usr/bin/env bash
# Harness for bazel/cache-fill.sh: the platforms and repository verbs over a fixture
# .github/ci/configurations.json and a stand-in Bazel. Verifies that the fill emits one shared
# repository cache per OS and architecture that a configuration or the changes job names, and that
# each platform's fill analyses every --config set its configurations give, and no other's.
#
# Run from anywhere: bash bazel/cache-fill.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# make_fixture <name> <configurations JSON> [changes runner]: a checkout with ci.yaml's changes
# job, the configurations, this cache-fill.sh and a stand-in Bazel that logs its arguments and the
# patterns of each --target_pattern_file.
make_fixture() {
  local name=$1 configurations=$2 changes_runner=${3:-ubuntu-24.04-arm}
  local root="$work/$name"
  mkdir -p "$root/.github/workflows" "$root/.github/ci" "$root/bazel"
  cat > "$root/.github/workflows/ci.yaml" <<YAML
name: CI
on: [pull_request]
jobs:
  changes:
    runs-on: $changes_runner
    steps:
      - run: echo ok
YAML
  printf '%s\n' "$configurations" > "$root/.github/ci/configurations.json"
  cp "$script_dir/cache-fill.sh" "$root/bazel/cache-fill.sh"
  chmod +x "$root/bazel/cache-fill.sh"

  cat > "$root/stub-bazel" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
{
  printf 'ARGS:'
  printf ' %s' "$@"
  printf '\n'
  for arg in "$@"; do
    case "$arg" in
      --target_pattern_file=*)
        f=${arg#--target_pattern_file=}
        printf 'PATTERNS: %s\n' "$(tr '\n' ' ' < "$f" | sed 's/ $//')"
        ;;
    esac
  done
} >> "$STUB_LOG"
if [ -n "${STUB_TOUCH_REPO:-}" ]; then
  mkdir -p "$(dirname "$STUB_TOUCH_REPO")"
  touch "$STUB_TOUCH_REPO"
fi
if [ -n "${STUB_TOUCH_CONTENTS:-}" ]; then
  touch "$STUB_TOUCH_CONTENTS"
fi
if [ "${STUB_FAIL:-0}" = 1 ]; then
  exit 1
fi
SH
  chmod +x "$root/stub-bazel"
  printf '%s' "$root"
}

FIXTURE_CONFIGURATIONS='{"configurations": [
  {"name": "x86-64", "architecture": "x86-64", "job": "shard", "command": "test", "flags": ["--test_env=HOME"],
   "pattern_sets": [
     {"from": "daemon-go/legs", "patterns": ["//packages/daemon/...", "-//packages/daemon/slow/..."]},
     {"from": "pi/legs", "patterns": ["//packages/pi/...", "-//packages/pi/slow/..."]},
     {"from": "tools/tools", "patterns": ["//tools/..."]}]},
  {"name": "x86-64-race", "architecture": "x86-64", "job": "shard", "command": "test", "flags": ["--config=race", "--test_timeout=900"],
   "pattern_sets": [{"from": "daemon-go/race", "patterns": ["//packages/daemon/internal/daemon/..."]}]},
  {"name": "visual", "architecture": "x86-64", "job": "browser", "browser_job": "visual", "command": "test", "flags": ["--config=smoke"],
   "pattern_sets": [{"from": "dispatch-browser/visual", "patterns": ["//packages/dispatch:e2e_visual"]}]},
  {"name": "arm64", "architecture": "arm64", "job": "shard", "command": "test", "flags": [],
   "pattern_sets": [{"from": "envoy-go/legs", "patterns": ["//packages/envoy/..."]}]},
  {"name": "arm64-natslive", "architecture": "arm64", "job": "shard", "command": "test", "flags": ["--config=natslive"],
   "pattern_sets": [{"from": "envoy-go/natslive", "patterns": ["//packages/envoy/live/..."]}]},
  {"name": "arm64-release-builds", "architecture": "arm64", "job": "shard", "entry": "arm64-release-builds", "command": "build", "flags": [],
   "pattern_sets": [
     {"from": "release/builds", "target_tag": "release-cross-build", "patterns": ["//packages/release/..."]}]},
  {"name": "arm64-release-notices", "architecture": "arm64", "job": "shard", "entry": "arm64-release-notices", "command": "build", "flags": [],
   "pattern_sets": [{"from": "release/notices", "patterns": ["//bazel/go:release_notices"]}]}
]}'

echo "case: platforms emits one entry per architecture the configurations and the changes job name"
root=$(make_fixture configurations "$FIXTURE_CONFIGURATIONS")
plats=$(cd "$root" && bazel/cache-fill.sh platforms)
check "emits 2 platforms across all configurations and changes" "$(is "$(jq 'length' <<<"$plats")" 2)"
check "platforms are Linux/ARM64 on ubuntu-24.04-arm and Linux/X64 on ubuntu-24.04" \
  "$(is "$(jq -c '[.[] | [.os, .arch, .runner]]' <<<"$plats")" '[["Linux","ARM64","ubuntu-24.04-arm"],["Linux","X64","ubuntu-24.04"]]')"
x64_only=$(make_fixture x64-only '{"configurations": [{"name": "x86-64", "architecture": "x86-64", "job": "shard", "command": "test", "flags": [], "pattern_sets": [{"from": "a/a", "patterns": ["//a/..."]}]}]}')
check "the changes job's architecture is a platform even with no configuration of it" \
  "$(is "$(cd "$x64_only" && bazel/cache-fill.sh platforms | jq -c '[.[] | .arch]')" '["ARM64","X64"]')"

echo "case: repository fills one shared repository cache per platform across all its configurations"
repo_cache="$work/repo-cache-x64"
mkdir -p "$repo_cache/content_addressable/sha256/stale111" "$repo_cache/content_addressable/sha256/fresh222"
touch -t 202001010000 "$repo_cache/content_addressable/sha256/stale111/file"
touch -t 202001010000 "$repo_cache/content_addressable/sha256/fresh222/file"
# The repository contents cache's layout under Bazel 8.9.0: <hash>/<uuid> and its
# <uuid>.recorded_inputs, which a fetch that reads the entry touches.
contents="$work/repo-contents-x64"
mkdir -p "$contents/stalehash/stale-uuid" "$contents/freshhash/fresh-uuid"
touch -t 202001010000 "$contents/stalehash/stale-uuid.recorded_inputs" "$contents/freshhash/fresh-uuid.recorded_inputs"
log="$work/repo-x64.log"
: > "$log"
summary_file="$work/repo-summary.txt"
: > "$summary_file"
out=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" \
  STUB_TOUCH_REPO="$repo_cache/content_addressable/sha256/fresh222/file" \
  STUB_TOUCH_CONTENTS="$contents/freshhash/fresh-uuid.recorded_inputs" \
  REPOSITORY_CACHE="$repo_cache" REPO_CONTENTS_CACHE="$contents" GITHUB_STEP_SUMMARY="$summary_file" \
  bazel/cache-fill.sh repository Linux X64)
calls=$(cat "$log")
check "analyses //... with --nobuild" "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild //\.\.\.$')"
check "analyses the default X64 sets in one batch, the first set with a subtraction leading the others' patterns" \
  "$(contains "$calls" '^PATTERNS: //packages/daemon/\.\.\. -//packages/daemon/slow/\.\.\. //tools/\.\.\.$')"
check "analyses a second set with a subtraction alone, so its subtraction leaves the other sets whole" \
  "$(contains "$calls" '^PATTERNS: //packages/pi/\.\.\. -//packages/pi/slow/\.\.\.$')"
check "analyses --config=race on X64 with --nobuild" \
  "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --config=race --target_pattern_file=')"
check "includes a browser configuration's --config=smoke" \
  "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --config=smoke --target_pattern_file=')"
check "passes no flag but a --config= one" "$(is "$(contains "$calls" 'test_env\|test_timeout')" false)"
check "does not include ARM64-only --config=natslive on X64" \
  "$(is "$(contains "$calls" '--config=natslive')" false)"
check "prunes stale repository cache entry" "$(is "$(test -e "$repo_cache/content_addressable/sha256/stale111" && echo yes || echo no)" no)"
check "keeps repository cache entry touched by the fill" "$(is "$(test -e "$repo_cache/content_addressable/sha256/fresh222/file" && echo yes || echo no)" yes)"
check "writes step summary" "$(contains "$(cat "$summary_file")" 'cache-fill: repository on Linux/X64:')"
check "prunes the contents cache entry no fetch read, and its emptied directory" \
  "$(is "$(test -e "$contents/stalehash" && echo yes || echo no)" no)"
check "keeps the contents cache entry the fill read" \
  "$(is "$(test -d "$contents/freshhash/fresh-uuid" && test -e "$contents/freshhash/fresh-uuid.recorded_inputs" && echo yes || echo no)" yes)"
check "names both caches' sizes" "$(contains "$(cat "$summary_file")" "and .* in $contents after keeping")"
log="$work/repo-arm64.log"
: > "$log"
(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" REPOSITORY_CACHE="$work/repo-cache-arm64" \
  bazel/cache-fill.sh repository Linux ARM64 >/dev/null)
calls=$(cat "$log")
check "the ARM64 fill analyses its own --config=natslive" \
  "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --config=natslive --target_pattern_file=')"
check "  and no X64 configuration's --config=race" "$(is "$(contains "$calls" '--config=race')" false)"
check "the tagged binaries need no extra filtered analysis beyond the graph and default batches" \
  "$(is "$(contains "$calls" '--build_tag_filters=')" false)"
check "the default batch includes the release packages and manual notices aggregate together" \
  "$(contains "$calls" '^PATTERNS: //packages/envoy/\.\.\. //packages/release/\.\.\. //bazel/go:release_notices$')"

echo "case: repository fails on a platform with no jobs or when bazel fails"
status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" REPOSITORY_CACHE="$work/empty-repo" \
  bazel/cache-fill.sh repository Darwin ARM64 2>&1) || status=$?
check "unknown platform exits 1" "$(is "$status" 1)"
check "names the platform" "$(contains "$err" 'no job restores Bazel caches on Darwin/ARM64')"

status=0
(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" STUB_FAIL=1 REPOSITORY_CACHE="$work/fail-repo" \
  bazel/cache-fill.sh repository Linux X64 >/dev/null 2>&1) || status=$?
check "failing bazel exits 1" "$(is "$status" 1)"

echo "case: an architecture or a changes runner the fill does not know is refused"
bad_arch=$(make_fixture bad-arch '{"configurations": [{"name": "s390x", "architecture": "s390x", "job": "shard", "command": "test", "flags": [], "pattern_sets": [{"from": "a/a", "patterns": ["//a/..."]}]}]}')
status=0
err=$(cd "$bad_arch" && bazel/cache-fill.sh platforms 2>&1) || status=$?
check "platforms rejects the architecture s390x" "$(is "$status" 1)"
check "  naming the configuration and the architecture" "$(contains "$err" "the configuration s390x names the architecture 's390x'")"
bad_runner=$(make_fixture bad-runner "$FIXTURE_CONFIGURATIONS" macos-15)
status=0
err=$(cd "$bad_runner" && bazel/cache-fill.sh platforms 2>&1) || status=$?
check "platforms rejects a changes job on macos-15" "$(is "$status" 1)"
check "  naming the runner" "$(contains "$err" 'macos-15')"

summary "bazel/cache-fill.sh"
