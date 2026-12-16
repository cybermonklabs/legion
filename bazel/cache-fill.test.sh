#!/usr/bin/env bash
# Harness for bazel/cache-fill.sh: the platforms and repository verbs over a fixture ci.yaml (with
# a called workflow) and a stand-in Bazel, which logs each call, answers the class query from
# the classes its expression names, and answers `info output_base` with a scratch output base (its
# external/ holding one ordinary repository, or the case's). Verifies that the fill emits one shared
# repository cache per OS and architecture, read from the jobs that restore it through setup-bazel,
# that each platform's fill analyses //... and then its own class population, one case per class,
# each analysis leaving out the targets tagged image-inputs, and that an output base holding a
# context repository of the worker image fails the fill (bazel/image-contexts-unfetched.sh, the
# real script), which then keeps nothing.
#
# Run from anywhere: bash bazel/cache-fill.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The class parts of the population query, as cache-fill.sh writes them.
ARM64_PART='($t except attr(tags, "\bx86_64\b", $t) except attr(tags, "\bbrowser\b", $t))'
X86_PART='(attr(tags, "\bx86_64\b", $t) except attr(tags, "\bbrowser\b", $t))'
BROWSER_PART='attr(tags, "\bbrowser\b", $t)'

# make_fixture <name> <ci.yaml jobs>: a checkout holding cache-fill.sh, a ci.yaml whose jobs are
# the text given, a called workflow with one retained legs job, and the stand-in Bazel.
make_fixture() {
  local name=$1 jobs=$2
  local root="$work/$name"
  mkdir -p "$root/.github/workflows" "$root/bazel"
  printf 'name: CI\non: [pull_request]\njobs:\n%s\n' "$jobs" > "$root/.github/workflows/ci.yaml"
  cat > "$root/.github/workflows/ci-job-legs.yaml" <<'YAML'
name: legs
on: [workflow_call]
jobs:
  envoy-go-legs:
    runs-on: ubuntu-22.04
    steps:
      - uses: ./.github/actions/setup-bazel
YAML
  cp "$script_dir/cache-fill.sh" "$script_dir/image-contexts-unfetched.sh" "$root/bazel/"
  chmod +x "$root/bazel/cache-fill.sh" "$root/bazel/image-contexts-unfetched.sh"
  mkdir -p "$root/output-base/external/rules_go+"
  cat > "$root/stub-bazel" <<SH
#!/usr/bin/env bash
set -euo pipefail
{
  printf 'ARGS:'
  printf ' %s' "\$@"
  printf '\n'
  for arg in "\$@"; do
    case "\$arg" in
      --target_pattern_file=*)
        f=\${arg#--target_pattern_file=}
        printf 'PATTERNS: %s\n' "\$(tr '\n' ' ' < "\$f" | sed 's/ \$//')"
        ;;
    esac
  done
} >> "\$STUB_LOG"
if [ "\$1" = mod ]; then
  [ "\${STUB_MOD_FAIL:-0}" = 1 ] && exit 37
  exit 0
fi
if [ "\$1" = info ]; then
  printf '%s\n' "\${STUB_OUTPUT_BASE:-$root/output-base}"
  exit 0
fi
if [ "\$1" = query ]; then
  [ "\${STUB_QUERY_FAIL:-0}" = 1 ] && exit 7
  expression=\${!#}
  # The stand-in class query: one test per class the expression's union names.
  if [[ \$expression == *'$ARM64_PART'* ]]; then echo //a:arm_test; fi
  if [[ \$expression == *' in $BROWSER_PART'* || \$expression == *' + $BROWSER_PART'* ]]; then echo //b:e2e_test; fi
  if [[ \$expression == *'$X86_PART'* ]]; then echo //x:x86_test; fi
  exit 0
fi
if [ -n "\${STUB_TOUCH_REPO:-}" ]; then
  mkdir -p "\$(dirname "\$STUB_TOUCH_REPO")"
  touch "\$STUB_TOUCH_REPO"
fi
if [ "\${STUB_FAIL:-0}" = 1 ]; then
  exit 1
fi
SH
  chmod +x "$root/stub-bazel"
  printf '%s' "$root"
}

FIXTURE_JOBS='  targets:
    runs-on: ubuntu-24.04-arm
    steps:
      - uses: ./.github/actions/setup-bazel
  pr-title:
    runs-on: macos-15
    steps:
      - run: echo no Bazel here
  test-arm64:
    runs-on: ubuntu-24.04-arm
    steps:
      - uses: ./.github/actions/setup-bazel
  test-x86_64:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/setup-bazel
  test-browser:
    runs-on: ubuntu-24.04
    container:
      image: ghcr.io/example/browser@sha256:0000000000000000000000000000000000000000000000000000000000000000
    steps:
      - uses: ./.github/actions/setup-bazel
  proof:
    runs-on: macos-15
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          restore-cache: "false"
  envoy-go-legs:
    uses: ./.github/workflows/ci-job-legs.yaml'

echo "case: platforms emits one entry per (os, arch) of the jobs that restore the repository cache"
root=$(make_fixture full "$FIXTURE_JOBS")
plats=$(cd "$root" && bazel/cache-fill.sh platforms)
check "emits 2 platforms across 5 restoring jobs and 3 runner labels" "$(is "$(jq 'length' <<<"$plats")" 2)"
check "platforms are Linux/ARM64 and Linux/X64" \
  "$(is "$(jq -c '[.[] | [.os,.arch]]' <<<"$plats")" '[["Linux","ARM64"],["Linux","X64"]]')"
check "follows ci.yaml's call into the called workflow (its ubuntu-22.04 sorts first on X64)" \
  "$(is "$(jq -c '.[] | select(.arch == "X64") | .runner' <<<"$plats")" '"ubuntu-22.04"')"
check "passes over jobs with no setup-bazel and with restore-cache false (macos-15 refused nowhere)" \
  "$(is "$(jq -c '[.[] | .runner] | map(select(startswith("macos"))) | length' <<<"$plats")" 0)"

# repository_case <name> <os> <arch>: one repository fill of the full fixture; sets calls and out.
repository_case() {
  local name=$1 os=$2 arch=$3
  repo_cache="$work/repo-cache-$name"
  mkdir -p "$repo_cache/content_addressable/sha256/stale111" "$repo_cache/content_addressable/sha256/fresh222"
  touch -t 202001010000 "$repo_cache/content_addressable/sha256/stale111/file"
  touch -t 202001010000 "$repo_cache/content_addressable/sha256/fresh222/file"
  log="$work/repo-$name.log"
  : > "$log"
  summary_file="$work/repo-summary-$name.txt"
  : > "$summary_file"
  out=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" \
    STUB_TOUCH_REPO="$repo_cache/content_addressable/sha256/fresh222/file" \
    REPOSITORY_CACHE="$repo_cache" GITHUB_STEP_SUMMARY="$summary_file" \
    bazel/cache-fill.sh repository "$os" "$arch")
  calls=$(cat "$log")
}

echo "case: repository on ARM64 analyses //... and the arm64 class population"
repository_case arm Linux ARM64
check "analyses //... with --nobuild, leaving out the image-inputs targets" "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --build_tag_filters=-image-inputs //\.\.\.$')"
check "fetches the module graph bazel-diff reads, since targets runs here" "$(contains "$calls" '^ARGS: mod graph --output=json$')"
check "queries tests(//...) less the ci-inner tests" \
  "$(contains "$calls" 'let t = tests(//\.\.\.) except attr(tags, "\\bci-inner\\b", //\.\.\.) in ')"
check "queries the arm64 class" "$(is "$(grep -cF "$ARM64_PART" <<<"$calls")" 1)"
check "queries no x86_64 class" "$(is "$(grep -cF "$X86_PART" <<<"$calls" || true)" 0)"
check "analyses the arm64 population with --nobuild" "$(contains "$calls" '^PATTERNS: //a:arm_test$')"
check "builds nothing" "$(is "$(grep '^ARGS: build' <<<"$calls" | grep -vc -- '--nobuild' || true)" 0)"
check "each analysis leaves out the targets tagged image-inputs" \
  "$(is "$(grep -c '^ARGS: build ' <<<"$calls") $(grep -c '^ARGS: build --config=ci --keep_going --nobuild --build_tag_filters=-image-inputs ' <<<"$calls")" "2 2")"
check "reads the output base after the analyses, before it prunes" \
  "$(is "$(grep '^ARGS:' <<<"$calls" | tail -n 1)" "ARGS: info output_base")"
check "says the output base holds no context repository" "$(contains "$out" '^image contexts unfetched: 1 repositories in ')"
check "prunes stale repository cache entry" "$(is "$(test -e "$repo_cache/content_addressable/sha256/stale111" && echo yes || echo no)" no)"
check "keeps repository cache entry touched by the fill" "$(is "$(test -e "$repo_cache/content_addressable/sha256/fresh222/file" && echo yes || echo no)" yes)"
check "writes step summary" "$(contains "$(cat "$summary_file")" 'cache-fill: repository on Linux/ARM64:')"

echo "case: repository on X64 analyses the x86_64 and the browser class populations"
repository_case x64 Linux X64
check "analyses //... with --nobuild, leaving out the image-inputs targets" "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --build_tag_filters=-image-inputs //\.\.\.$')"
check "fetches no module graph, since targets, which runs bazel-diff, does not run here" \
  "$(is "$(contains "$calls" '^ARGS: mod graph')" false)"
check "queries the browser class" "$(contains "$calls" " in attr(tags, \"\\\\bbrowser\\\\b\", \$t) + ")"
check "queries the x86_64 class" "$(is "$(grep -cF "$X86_PART" <<<"$calls")" 1)"
check "queries no arm64 class" "$(is "$(grep -cF "$ARM64_PART" <<<"$calls" || true)" 0)"
check "analyses the browser and x86_64 populations with --nobuild" \
  "$(contains "$calls" '^PATTERNS: //b:e2e_test //x:x86_test$')"
check "each analysis leaves out the targets tagged image-inputs" \
  "$(is "$(grep -c '^ARGS: build ' <<<"$calls") $(grep -c '^ARGS: build --config=ci --keep_going --nobuild --build_tag_filters=-image-inputs ' <<<"$calls")" "2 2")"
check "writes step summary" "$(contains "$(cat "$summary_file")" 'cache-fill: repository on Linux/X64:')"

echo "case: repository on a platform whose jobs run no test job fills //... alone"
root=$(make_fixture targets-only '  targets:
    runs-on: ubuntu-24.04-arm
    steps:
      - uses: ./.github/actions/setup-bazel')
repository_case targets-only Linux ARM64
check "analyses //... with --nobuild, leaving out the image-inputs targets" "$(contains "$calls" '^ARGS: build --config=ci --keep_going --nobuild --build_tag_filters=-image-inputs //\.\.\.$')"
check "runs no class query" "$(is "$(contains "$calls" '^ARGS: query')" false)"
check "makes three Bazel calls: the analysis, the module graph and the reading's bazel info" "$(is "$(grep -c '^ARGS:' <<<"$calls")" 3)"

echo "case: an output base that holds a context repository fails the fill, which keeps nothing"
root=$(make_fixture fetched "$FIXTURE_JOBS")
fetched_base="$work/fetched-output-base"
mkdir -p "$fetched_base/external/rules_go+" "$fetched_base/external/+_repo_rules+worker_fetch_mise"
repo_cache="$work/repo-cache-fetched"
mkdir -p "$repo_cache/content_addressable/sha256/stale111"
touch -t 202001010000 "$repo_cache/content_addressable/sha256/stale111/file"
summary_file="$work/repo-summary-fetched.txt"
: > "$summary_file"
status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$work/fetched.log" STUB_OUTPUT_BASE="$fetched_base" \
  REPOSITORY_CACHE="$repo_cache" GITHUB_STEP_SUMMARY="$summary_file" \
  bazel/cache-fill.sh repository Linux X64 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the context repository" \
  "$(contains "$err" "^::error::$fetched_base/external/+_repo_rules+worker_fetch_mise: a context repository was fetched in this output base")"
check "says the fill saves nothing" "$(contains "$err" 'bazel/image-contexts-unfetched.sh failed (above), so this fill saves nothing')"
check "prunes nothing" "$(is "$(test -e "$repo_cache/content_addressable/sha256/stale111/file" && echo kept || echo pruned)" kept)"
check "writes no summary line" "$(is "$(wc -c < "$summary_file" | tr -d ' ')" 0)"

echo "case: repository fails on a platform with no jobs, when Bazel fails, and when the query fails"
root=$(make_fixture failures "$FIXTURE_JOBS")
log="$work/failures.log"
: > "$log"
status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" REPOSITORY_CACHE="$work/empty-repo" \
  bazel/cache-fill.sh repository Darwin ARM64 2>&1) || status=$?
check "unknown platform exits 1" "$(is "$status" 1)"
check "names the platform" "$(contains "$err" 'no job restores Bazel caches on Darwin/ARM64')"
check "runs no Bazel for it" "$(is "$(wc -c < "$log" | tr -d ' ')" 0)"

status=0
(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" STUB_FAIL=1 REPOSITORY_CACHE="$work/fail-repo" \
  bazel/cache-fill.sh repository Linux X64 >/dev/null 2>&1) || status=$?
check "failing bazel build exits 1" "$(is "$status" 1)"

status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" STUB_QUERY_FAIL=1 REPOSITORY_CACHE="$work/query-fail-repo" \
  bazel/cache-fill.sh repository Linux X64 2>&1) || status=$?
check "failing class query exits 1" "$(is "$status" 1)"
check "names the query" "$(contains "$err" 'classes browser x86_64: bazel query .* failed')"

status=0
err=$(cd "$root" && BAZEL="$root/stub-bazel" STUB_LOG="$log" STUB_MOD_FAIL=1 REPOSITORY_CACHE="$work/mod-fail-repo" \
  bazel/cache-fill.sh repository Linux ARM64 2>&1) || status=$?
check "failing module graph exits 1" "$(is "$status" 1)"
check "names the module graph" "$(contains "$err" 'module graph: bazel mod graph --output=json failed')"

echo "case: a restoring job on a runner label of unknown shape is refused"
bad_root=$(make_fixture bad-runner '  test-arm64:
    runs-on: ${{ matrix.runner }}
    steps:
      - uses: ./.github/actions/setup-bazel')
status=0
err=$(cd "$bad_root" && bazel/cache-fill.sh platforms 2>&1) || status=$?
check "platforms refuses it" "$(is "$([ "$status" -ne 0 ] && echo yes || echo no)" yes)"
check "platforms names the job and the runner" "$(contains "$err" 'test-arm64 runs Bazel on \${{ matrix.runner }}')"
status=0
err=$(cd "$bad_root" && BAZEL="$bad_root/stub-bazel" STUB_LOG="$work/bad.log" REPOSITORY_CACHE="$work/bad-repo" \
  bazel/cache-fill.sh repository Linux ARM64 2>&1) || status=$?
check "repository refuses it" "$(is "$status" 1)"

echo "case: the verbs the disk cache used are gone"
status=0
err=$(cd "$root" && bazel/cache-fill.sh matrix 2>&1) || status=$?
check "matrix is a usage error" "$(is "$status" 2)"
check "the usage names the two verbs" "$(contains "$err" 'usage: bazel/cache-fill.sh platforms | repository <os> <arch>')"

summary "bazel/cache-fill.sh"
