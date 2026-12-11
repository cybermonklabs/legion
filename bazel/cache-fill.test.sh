#!/usr/bin/env bash
# Harness for bazel/cache-fill.sh: matrix, platforms, repository and build verbs over fixture
# units and a stand-in Bazel. Verifies that the fill emits one shared repository cache per OS and
# architecture (no job in the platform list) and per-job disk caches (excluding changes and jobs
# with restore-cache: false), and, over workflows the real bazel/bazel-select.sh reads, that a
# unit a job starts beside its other steps and collects later is built once, as its start runs it.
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
  cat > "$root/bazel/bazel-select.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = units ] || { echo "stub bazel-select: unexpected $*" >&2; exit 2; }
cat "$(dirname "${BASH_SOURCE[0]}")/units.json"
SH
  chmod +x "$root/bazel/bazel-select.sh"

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
if [ -n "${STUB_TOUCH_DISK:-}" ]; then
  mkdir -p "$(dirname "$STUB_TOUCH_DISK")"
  touch "$STUB_TOUCH_DISK"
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
      "runs": [{"workflow": "ci-job-daemon-go.yaml", "job": "race", "runs_on": "ubuntu-24.04", "setup_bazel": true, "restore_cache": true, "steps": [{"command": "test", "flags": ["--config=race"]}]}]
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

echo "case: matrix lists per-job disk legs (no changes, no restore-cache: false)"
root=$(make_fixture matrix-case "$FIXTURE_UNITS")
mat=$(cd "$root" && bazel/cache-fill.sh matrix)
check "has 4 per-job legs" "$(is "$(jq 'length' <<<"$mat")" 4)"
check "excludes changes" "$(is "$(jq '[.[] | select(.job == "changes")] | length' <<<"$mat")" 0)"
check "excludes restore-cache: false jobs" "$(is "$(jq '[.[] | select(.job == "tool-fallback")] | length' <<<"$mat")" 0)"
check "maps ubuntu-24.04 to Linux/X64" \
  "$(is "$(jq -c '.[] | select(.job == "daemon-go") | [.os,.arch,.runner]' <<<"$mat")" '["Linux","X64","ubuntu-24.04"]')"
check "maps ubuntu-24.04-arm to Linux/ARM64" \
  "$(is "$(jq -c '.[] | select(.job == "envoy-go") | [.os,.arch,.runner]' <<<"$mat")" '["Linux","ARM64","ubuntu-24.04-arm"]')"

echo "case: platforms emits strictly one entry per (os, arch) across all jobs and changes"
plats=$(cd "$root" && bazel/cache-fill.sh platforms)
check "emits 2 platforms despite 2 X64 runner labels and 5 jobs" "$(is "$(jq 'length' <<<"$plats")" 2)"
check "platforms are Linux/ARM64 and Linux/X64" \
  "$(is "$(jq -c '[.[] | [.os,.arch]]' <<<"$plats")" '[["Linux","ARM64"],["Linux","X64"]]')"
check "picks one sorted runner per platform" \
  "$(is "$(jq -c '.[] | select(.arch == "X64") | .runner' <<<"$plats")" '"ubuntu-22.04"')"

echo "case: repository fills one shared repository cache per platform across all its jobs and configs"
repo_cache="$work/repo-cache-x64"
mkdir -p "$repo_cache/content_addressable/sha256/stale111" "$repo_cache/content_addressable/sha256/fresh222"
touch -t 202001010000 "$repo_cache/content_addressable/sha256/stale111/file"
touch -t 202001010000 "$repo_cache/content_addressable/sha256/fresh222/file"
log="$work/repo-x64.log"
: > "$log"
summary_file="$work/repo-summary.txt"
: > "$summary_file"
out=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" \
  STUB_TOUCH_REPO="$repo_cache/content_addressable/sha256/fresh222/file" \
  REPOSITORY_CACHE="$repo_cache" GITHUB_STEP_SUMMARY="$summary_file" \
  bazel/cache-fill.sh repository Linux X64)
calls=$(cat "$log")
check "analyses //... with --nobuild" "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild //\.\.\.$')"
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
check "writes step summary" "$(contains "$(cat "$summary_file")" 'cache-fill: repository on Linux/X64:')"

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

echo "case: build fills only the job's disk cache (does not require or prune REPOSITORY_CACHE)"
disk_cache="$work/disk-daemon"
mkdir -p "$disk_cache/cas/aa" "$disk_cache/cas/bb"
touch -t 202001010000 "$disk_cache/cas/aa/stale" "$disk_cache/cas/bb/fresh"
log="$work/build-daemon.log"
: > "$log"
out=$(cd "$root" && env -u REPOSITORY_CACHE BAZEL="$root/stub-bazel" STUB_LOG="$log" \
  STUB_TOUCH_DISK="$disk_cache/cas/bb/fresh" DISK_CACHE="$disk_cache" \
  bazel/cache-fill.sh build daemon-go ubuntu-24.04)
calls=$(cat "$log")
check "builds default batch without --nobuild" \
  "$(contains "$calls" '^ARGS: build --config=ci --keep_going --target_pattern_file=')"
check "builds --config=race batch" \
  "$(contains "$calls" '^ARGS: build --config=ci --keep_going --config=race --target_pattern_file=')"
check "prunes stale disk cache file" "$(is "$(test -e "$disk_cache/cas/aa/stale" && echo yes || echo no)" no)"
check "keeps disk cache file touched by the build" "$(is "$(test -e "$disk_cache/cas/bb/fresh" && echo yes || echo no)" yes)"

echo "case: build lint builds //:gazelle and skips redundant --nobuild //..."
disk_lint="$work/disk-lint"
log="$work/build-lint.log"
: > "$log"
(cd "$root" && env -u REPOSITORY_CACHE BAZEL="$root/stub-bazel" STUB_LOG="$log" \
  DISK_CACHE="$disk_lint" bazel/cache-fill.sh build lint ubuntu-24.04-arm >/dev/null)
calls=$(cat "$log")
check "builds //:gazelle" "$(contains "$calls" '^ARGS: build --config=ci --keep_going //:gazelle$')"
check "does not run --nobuild //..." "$(is "$(contains "$calls" '--nobuild')" false)"

echo "case: build rejects changes (no disk cache)"
status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" DISK_CACHE="$work/disk-changes" \
  bazel/cache-fill.sh build changes ubuntu-24.04-arm 2>&1) || status=$?
check "build changes exits 1" "$(is "$status" 1)"
check "points to repository verb" "$(contains "$err" 'changes restores no disk cache')"

echo "case: unknown runner label is refused by both matrix and platforms"
bad_root=$(make_fixture bad-runner '{"x":{"u":{"legs":1,"patterns":["//a/..."],"runs":[{"workflow":"w","job":"j","runs_on":"macos-15","setup_bazel":true,"restore_cache":true,"steps":[]}]}}}')
status=0
err=$(cd "$bad_root" && bazel/cache-fill.sh matrix 2>&1) || status=$?
check "matrix rejects macos-15" "$(is "$([ "$status" -ne 0 ] && echo yes || echo no)" yes)"
check "matrix names the runner" "$(contains "$err" 'macos-15')"
status=0
err=$(cd "$bad_root" && bazel/cache-fill.sh platforms 2>&1) || status=$?
check "platforms rejects macos-15" "$(is "$([ "$status" -ne 0 ] && echo yes || echo no)" yes)"
check "platforms names the runner" "$(contains "$err" 'macos-15')"

echo "case: background-unit-warms: a started and collected unit is built under its own configuration, once"
# A unit the job runs beside its other steps: a start step that carries the unit's flags and
# queues its run in the job's harness pool, the pool's wait, and a collect step that keeps that
# run's evidence and runs nothing. The fill reads the units through the real bazel/bazel-select.sh
# over the fixture's workflows, as ci-caches.yaml's fill does, in place of make_fixture's stand-in.
bg=$(make_fixture background-unit-warms '{}')
cat >> "$bg/.github/workflows/ci.yaml" <<'YAML'
  envoy-go-build:
    needs: changes
    uses: ./.github/workflows/ci-job-envoy-go-build.yaml
YAML
cat > "$bg/.github/workflows/ci-job-envoy-go-build.yaml" <<'YAML'
on: workflow_call
jobs:
  envoy-go-build:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: envoy-go-build/envoy-go-build
      BAZEL_TARGETS: //packages/envoy/cmd/spec-check:spec-check_test
      BAZEL_UNIT_2: envoy-go-build/vet-darwin
      BAZEL_TARGETS_2: //packages/envoy:go_vet_darwin
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          job: envoy-go-build
      - uses: ./.github/actions/bazel-test
        with:
          workflow: ${{ job.workflow_file_path }}
          job: envoy-go-build
          unit: vet-darwin
          mode: start
          flags: --config=race --test_timeout=1800
          startup-flags: --batch --output_base=${{ runner.temp }}/vet-darwin-base
      - uses: ./.github/actions/bazel-test
        with:
          workflow: ${{ job.workflow_file_path }}
          job: envoy-go-build
          unit: envoy-go-build
          flags: --test_timeout=600
      - run: .github/scripts/harness-pool.sh wait
      - uses: ./.github/actions/bazel-test
        with:
          workflow: ${{ job.workflow_file_path }}
          job: envoy-go-build
          unit: vet-darwin
          mode: collect
YAML
printf '#!/usr/bin/env bash\nexec %q "$@"\n' "$script_dir/bazel-select.sh" > "$bg/bazel/bazel-select.sh"
log="$work/build-background.log"
: > "$log"
status=0
out=$(cd "$bg" && env -u REPOSITORY_CACHE BAZEL="$bg/stub-bazel" STUB_LOG="$log" DISK_CACHE="$work/disk-background" \
  bazel/cache-fill.sh build envoy-go-build ubuntu-24.04 2>&1) || status=$?
# Each build's arguments and its targets, one build a line, the two apart by a tab.
builds=$(paste - - < "$log")
tab=$'\t'
check "build exits 0" "$(is "$status" 0)"
check "the started unit is built under its start's --config=race, on its own target" \
  "$(contains "$builds" "^ARGS: build --config=ci --keep_going --config=race --target_pattern_file=[^ ]*${tab}PATTERNS: //packages/envoy:go_vet_darwin$")"
check "  and analysed by no --nobuild entry, as a unit no step runs would be" "$(is "$(contains "$builds" '--nobuild')" false)"
check "the collect step adds no entry: one build holds the started unit's target" \
  "$(is "$(grep -c 'go_vet_darwin' <<<"$builds")" 1)"
check "the foreground unit is built under the default configuration, on its own target alone" \
  "$(contains "$builds" "^ARGS: build --config=ci --keep_going --target_pattern_file=[^ ]*${tab}PATTERNS: //packages/envoy/cmd/spec-check:spec-check_test$")"
check "two builds in all" "$(is "$(wc -l <<<"$builds")" 2)"

summary "bazel/cache-fill.sh"
