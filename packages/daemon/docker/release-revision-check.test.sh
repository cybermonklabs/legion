#!/usr/bin/env bash
# release-revision-check.sh beside it, over a stand-in `legion` first on PATH that prints the
# `legion version` each case gives:
#   - with `true`, the value a release passes, a legion that reports the 40 zeros of CI's stamp is
#     refused with the line :release_marker_refusal_test expects, naming what it read;
#   - with `true` or with nothing, a legion that reports no commit, or the unresolved
#     {STABLE_IMAGE_REVISION} an unstamped link leaves, is refused, naming what it read and the
#     stamp flags that link it;
#   - a 40-hex commit passes with `true`, alone or with the plugins line a release's legion
#     prints, and the 40 zeros pass with nothing, as on CI's image;
#   - a legion version that fails is refused, and so is a call with no argument or two.
#
# CI runs it as //packages/daemon:release_revision_check_test.
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
. "$here/../../../.github/scripts/test-lib.sh"
check_script=$here/release-revision-check.sh
work=${TEST_TMPDIR:?Bazel gives a test its TEST_TMPDIR}/release-revision-check
rm -rf "$work"
mkdir -p "$work/bin"
cat > "$work/bin/legion" << 'EOF'
#!/bin/sh
[ "$*" = version ] || { echo "stand-in legion: no command $*" >&2; exit 2; }
cat "$LEGION_STANDIN_VERSION"
exit "${LEGION_STANDIN_STATUS:-0}"
EOF
chmod +x "$work/bin/legion"

zeros=0000000000000000000000000000000000000000
commit=5f0e2e1a1e5c4a8cf399ab586b7657cf7a992680
fixed_line="release-revision-check: a release build carries the CI build's fixed revision"
stamp_flags="--stamp --workspace_status_command=packages/daemon/image/status/status-ci.sh"

# run <legion version's output> [<status>] -- <argument>...: the check, its stdout and stderr
# together in $output and its exit status in $status.
run() {
  printf '%s\n' "$1" > "$work/version"
  local standin_status=0
  [ "$2" = -- ] || {
    standin_status=$2
    shift
  }
  shift 2
  status=0
  output=$(PATH="$work/bin:$PATH" LEGION_STANDIN_VERSION="$work/version" LEGION_STANDIN_STATUS="$standin_status" \
    sh "$check_script" "$@" 2>&1) || status=$?
  printf '%s\n' "$output" | sed 's/^/    /'
}

# expect <case> <exit> <text>...: the last run's exit is <exit> and its output holds each <text>.
expect() {
  local name=$1 want=$2 text
  shift 2
  if [ "$status" != "$want" ]; then
    check "$name (exit $status, want $want)" false
    return
  fi
  for text in "$@"; do
    if [[ $output != *"$text"* ]]; then
      check "$name (no '$text' in the output)" false
      return
    fi
  done
  check "$name" true
}

run "legion (devel) commit $zeros" -- true
expect "with true, the 40 zeros are refused with the fixed line, naming what it read" 1 \
  "legion version printed: legion (devel) commit $zeros" "$fixed_line"
check "and the fixed line is a whole line of its own" "$(grep -qxF -- "$fixed_line" <<< "$output" && echo true || echo false)"

run "legion (devel)" -- true
expect "with true, no commit is refused, naming what it read and the stamp flags" 1 \
  "legion version reports no commit: legion (devel)" "$stamp_flags"

run "legion (devel) commit {STABLE_IMAGE_REVISION}" -- true
expect "with true, the unresolved {STABLE_IMAGE_REVISION} is refused, naming it and the stamp flags" 1 \
  "legion version reports the commit {STABLE_IMAGE_REVISION}, which is no commit id: legion (devel) commit {STABLE_IMAGE_REVISION}" \
  "$stamp_flags"

run "legion (devel) commit $commit" -- true
expect "with true, a 40-hex commit passes" 0 "legion version reports the commit $commit"

run "$(printf 'legion (devel) commit %s\nplugins @sjawhar/pi-legion 9.9.1 @sjawhar/pi-envoy 9.9.2' "$commit")" -- true
expect "with true, a 40-hex commit passes with the plugins line a release's legion prints" 0 \
  "legion version reports the commit $commit"

run "legion (devel) commit $zeros" -- ''
expect "with nothing, the 40 zeros pass, as on CI's image" 0 "legion version reports the commit $zeros"

run "legion (devel)" -- ''
expect "with nothing, no commit is refused too" 1 "legion version reports no commit: legion (devel)" "$stamp_flags"

run "legion (devel) commit {STABLE_IMAGE_REVISION}" -- ''
expect "with nothing, the unresolved {STABLE_IMAGE_REVISION} is refused too" 1 \
  "legion version reports the commit {STABLE_IMAGE_REVISION}, which is no commit id" "$stamp_flags"

run "legion (devel) commit $commit" 3 -- true
expect "a legion version that fails is refused" 1 "legion version exited 3"

run "legion (devel) commit $commit" --
expect "no argument is refused" 2 "usage: release-revision-check.sh <LEGION_RELEASE_BUILD's value>"

run "legion (devel) commit $commit" -- true true
expect "two arguments are refused" 2 "usage: release-revision-check.sh <LEGION_RELEASE_BUILD's value>"

summary "release-revision-check.sh"
