#!/usr/bin/env bash
# Harness for bazel/cache-fill.sh: platforms and repository verbs over fixture units and a stand-in
# Bazel. Verifies that the fill emits one shared repository cache per OS and architecture (no job
# in the platform list), empties the repo contents cache before its first Bazel command and keeps
# what that command writes there, and prunes only the repository cache's downloads.
#
# Run from anywhere: bash bazel/cache-fill.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

make_fixture() {
  local name=$1 units_json=$2 changes_runner=${3:-ubuntu-24.04-arm}
  local root="$work/$name"
  mkdir -p "$root/.github/workflows" "$root/bazel"
  cat > "$root/.github/workflows/ci.yaml" <<YAML
name: CI
on: [pull_request]
jobs:
  changes:
    runs-on: $changes_runner
    steps:
      - run: echo ok
YAML
  cp "$script_dir/cache-fill.sh" "$root/bazel/cache-fill.sh"
  chmod +x "$root/bazel/cache-fill.sh"
  cat > "$root/bazel/units.json" <<JSON
$units_json
JSON
  cat > "$root/bazel/bazel_patterns.py" <<'PY'
import json
from pathlib import Path
import sys
if sys.argv[1:] != ["inventory"]:
    raise SystemExit("unexpected catalog inventory arguments")
print((Path(__file__).parent / "units.json").read_text())
PY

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
if [ "$1" = mod ]; then
  [ "${STUB_MOD_FAIL:-0}" = 1 ] && exit 37
  exit 0
fi
if [ -n "${STUB_TOUCH_REPO:-}" ]; then
  mkdir -p "$(dirname "$STUB_TOUCH_REPO")"
  touch "$STUB_TOUCH_REPO"
fi
# The repo contents cache as Bazel sees it: whether a restored entry is still there when Bazel
# starts, and an entry this Bazel writes.
if [ -n "${REPO_CONTENTS_CACHE:-}" ]; then
  if [ -e "$REPO_CONTENTS_CACHE/restored/repo" ]; then
    echo "CONTENTS: restored entry present" >> "$STUB_LOG"
  fi
  mkdir -p "$REPO_CONTENTS_CACHE/fetched"
  touch "$REPO_CONTENTS_CACHE/fetched/repo"
fi
if [ "${STUB_FAIL:-0}" = 1 ]; then
  exit 1
fi
SH
  chmod +x "$root/stub-bazel"
  printf '%s' "$root"
}

FIXTURE_UNITS='{
  "daemon-go": {
    "legs": {
      "legs": 2,
      "patterns": ["//packages/daemon/...", "-//packages/daemon/slow/..."],
      "runs": [{"workflow": "ci-job-daemon-go.yaml", "job": "legs", "runs_on": "ubuntu-24.04", "setup_bazel": true, "restore_cache": true, "steps": [{"command": "test", "flags": []}]}]
    },
    "race": {
      "legs": 1,
      "patterns": ["//packages/daemon/internal/daemon/..."],
      "runs": [{"workflow": "ci-job-daemon-go.yaml", "job": "race", "runs_on": "ubuntu-24.04", "setup_bazel": true, "restore_cache": true, "repo_contents": true, "steps": [{"command": "test", "flags": ["--config=race"]}]}]
    }
  },
  "envoy-smoke": {
    "smoke": {
      "legs": 1,
      "patterns": ["//packages/envoy/internal/smoke/..."],
      "runs": [{"workflow": "ci-job-envoy-smoke.yaml", "job": "smoke", "runs_on": "ubuntu-22.04", "setup_bazel": true, "restore_cache": true, "steps": [{"command": "test", "flags": ["--config=smoke"]}]}]
    }
  },
  "envoy-go": {
    "legs": {
      "legs": 1,
      "patterns": ["//packages/envoy/..."],
      "runs": [{"workflow": "ci-job-envoy-go.yaml", "job": "legs", "runs_on": "ubuntu-24.04-arm", "setup_bazel": true, "restore_cache": true, "steps": [{"command": "test", "flags": []}]}]
    },
    "natslive": {
      "legs": 1,
      "patterns": ["//packages/envoy/live/..."],
      "runs": [{"workflow": "ci-job-envoy-go.yaml", "job": "natslive", "runs_on": "ubuntu-24.04-arm", "setup_bazel": true, "restore_cache": true, "steps": [{"command": "test", "flags": ["--config=natslive"]}]}]
    }
  },
  "lint": {
    "go-notices": {
      "legs": 1,
      "patterns": ["//packages/daemon/..."],
      "runs": [{"workflow": "ci-job-lint.yaml", "job": "lint", "runs_on": "ubuntu-24.04-arm", "setup_bazel": true, "restore_cache": true, "steps": []}]
    }
  },
  "tool-fallback": {
    "tool-fallback": {
      "legs": 1,
      "patterns": ["//tools/..."],
      "runs": [{"workflow": "ci-job-tool-fallback.yaml", "job": "tf", "runs_on": "ubuntu-24.04", "setup_bazel": true, "restore_cache": false, "steps": []}]
    }
  }
}'

echo "case: platforms emits strictly one entry per (os, arch) across all jobs and changes"
root=$(make_fixture platforms-case "$FIXTURE_UNITS")
plats=$(cd "$root" && bazel/cache-fill.sh platforms)
check "emits 2 platforms despite 2 X64 runner labels and 5 jobs" "$(is "$(jq 'length' <<<"$plats")" 2)"
check "platforms are Linux/ARM64 and Linux/X64" \
  "$(is "$(jq -c '[.[] | [.os,.arch]]' <<<"$plats")" '[["Linux","ARM64"],["Linux","X64"]]')"
check "picks one sorted runner per platform" \
  "$(is "$(jq -c '.[] | select(.arch == "X64") | .runner' <<<"$plats")" '"ubuntu-22.04"')"
check "marks repo_contents only where a job restores the repo contents cache (the X64 race unit)" \
  "$(is "$(jq -c '[.[] | [.arch, .repo_contents]]' <<<"$plats")" '[["ARM64",false],["X64",true]]')"
unmarked=$(make_fixture platforms-unmarked "$(jq -c 'del(.. | .repo_contents?)' <<<"$FIXTURE_UNITS")")
check "marks no platform when no job asks for it" \
  "$(is "$(cd "$unmarked" && bazel/cache-fill.sh platforms | jq -c '[.[] | .repo_contents]')" '[false,false]')"

echo "case: repository fills one shared repository cache per platform across all its jobs and configs"
repo_cache="$work/repo-cache-x64"
contents_cache="$work/repo-contents-x64"
mkdir -p "$repo_cache/content_addressable/sha256/stale111" "$repo_cache/content_addressable/sha256/fresh222" \
  "$contents_cache/restored/repo"
touch -t 202001010000 "$repo_cache/content_addressable/sha256/stale111/file"
touch -t 202001010000 "$repo_cache/content_addressable/sha256/fresh222/file"
log="$work/repo-x64.log"
: > "$log"
summary_file="$work/repo-summary.txt"
: > "$summary_file"
out=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" \
  STUB_TOUCH_REPO="$repo_cache/content_addressable/sha256/fresh222/file" \
  REPOSITORY_CACHE="$repo_cache" REPO_CONTENTS_CACHE="$contents_cache" GITHUB_STEP_SUMMARY="$summary_file" \
  bazel/cache-fill.sh repository Linux X64)
calls=$(cat "$log")
check "analyses //... with --nobuild" "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild //\.\.\.$')"
check "fetches no module graph on X64, where no job runs bazel-diff" "$(is "$(contains "$calls" '^ARGS: mod graph')" false)"
check "analyses default X64 unit patterns with --nobuild" \
  "$(contains "$calls" '^PATTERNS: //packages/daemon/\.\.\. -//packages/daemon/slow/\.\.\.$')"
check "analyses --config=race on X64 with --nobuild" \
  "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --config=race --target_pattern_file=')"
check "includes units from second X64 runner label (--config=smoke)" \
  "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --config=smoke --target_pattern_file=')"
check "does not include ARM64-only --config=natslive on X64" \
  "$(is "$(contains "$calls" '--config=natslive')" false)"
check "prunes stale repository cache entry" "$(is "$(test -e "$repo_cache/content_addressable/sha256/stale111" && echo yes || echo no)" no)"
check "keeps repository cache entry touched by the fill" "$(is "$(test -e "$repo_cache/content_addressable/sha256/fresh222/file" && echo yes || echo no)" yes)"
check "empties the restored repo contents cache before its first Bazel command" \
  "$(is "$(contains "$calls" '^CONTENTS: restored entry present$')" false)"
check "keeps what the fill's Bazel wrote to the repo contents cache, which the prune leaves" \
  "$(is "$(test -e "$contents_cache/fetched/repo" && echo yes || echo no)" yes)"
check "writes step summary" "$(contains "$(cat "$summary_file")" 'cache-fill: repository on Linux/X64:')"

echo "case: repository on ARM64, where changes runs, also fetches the module graph bazel-diff reads"
log="$work/repo-arm.log"
: > "$log"
(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" REPOSITORY_CACHE="$work/repo-cache-arm" REPO_CONTENTS_CACHE="$work/repo-contents-arm" \
  bazel/cache-fill.sh repository Linux ARM64 > /dev/null)
calls=$(cat "$log")
check "analyses //... with --nobuild" "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild //\.\.\.$')"
check "fetches the module graph bazel-diff reads" "$(contains "$calls" '^ARGS: mod graph --output=json$')"

echo "case: repository fails on a platform with no jobs or when bazel fails"
status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" REPOSITORY_CACHE="$work/empty-repo" REPO_CONTENTS_CACHE="$work/empty-contents" \
  bazel/cache-fill.sh repository Darwin ARM64 2>&1) || status=$?
check "unknown platform exits 1" "$(is "$status" 1)"
check "names the platform" "$(contains "$err" 'no job restores Bazel caches on Darwin/ARM64')"

status=0
(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" STUB_FAIL=1 REPOSITORY_CACHE="$work/fail-repo" REPO_CONTENTS_CACHE="$work/fail-contents" \
  bazel/cache-fill.sh repository Linux X64 >/dev/null 2>&1) || status=$?
check "failing bazel exits 1" "$(is "$status" 1)"

status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" STUB_MOD_FAIL=1 REPOSITORY_CACHE="$work/mod-fail-repo" REPO_CONTENTS_CACHE="$work/mod-fail-contents" \
  bazel/cache-fill.sh repository Linux ARM64 2>&1) || status=$?
check "failing module graph exits 1" "$(is "$status" 1)"
check "names the module graph" "$(contains "$err" 'module graph: bazel mod graph --output=json failed')"

echo "case: unknown runner label is refused by platforms"
bad_root=$(make_fixture bad-runner '{"x":{"u":{"legs":1,"patterns":["//a/..."],"runs":[{"workflow":"w","job":"j","runs_on":"macos-15","setup_bazel":true,"restore_cache":true,"steps":[]}]}}}')
status=0
err=$(cd "$bad_root" && bazel/cache-fill.sh platforms 2>&1) || status=$?
check "platforms rejects macos-15" "$(is "$([ "$status" -ne 0 ] && echo yes || echo no)" yes)"
check "platforms names the runner" "$(contains "$err" 'macos-15')"

summary "bazel/cache-fill.sh"
