#!/usr/bin/env bash
# Drives bazel/image/status-release.sh, a release build's workspace status command, as Bazel runs
# one: from the root of a checkout that holds a copy of it at its repository path, here a scratch
# repository of this test's own. With no environment but PATH, no release's or worker image's
# variable among them, it exits 0 and prints the one line STABLE_LEGION_COMMIT <git rev-parse HEAD>,
# and it prints the same line run from another directory. Where HEAD is no commit of 40 hex digits,
# in a repository of SHA-256 object names and in one with no commit, it exits nonzero, naming what
# git gave, and prints no line of the key, so Bazel fails the build rather than stamp that value.
set -euo pipefail
shopt -s inherit_errexit

script=$PWD/bazel/image/status-release.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/status-release.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
failures=0

# git reads no configuration of the machine or the user while this test builds its fixtures, and
# looks for no repository above the scratch directory.
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CEILING_DIRECTORIES=$work
export GIT_AUTHOR_NAME='Status test' GIT_AUTHOR_EMAIL=status-test@example.invalid
export GIT_COMMITTER_NAME='Status test' GIT_COMMITTER_EMAIL=status-test@example.invalid

# fixture <name> [<git init argument>...]: a repository holding a copy of the script at its path.
fixture() {
  local root=$work/$1
  shift
  git init -q -b main "$@" "$root"
  mkdir -p "$root/bazel/image"
  cp "$script" "$root/bazel/image/status-release.sh"
  printf '%s\n' "$root"
}

# run <directory> <script>: the script with no environment but PATH, from <directory>.
run() {
  status=0
  out=$(cd "$1" && env -i PATH="$PATH" bash "$2" 2>"$work/stderr") || status=$?
  err=$(cat "$work/stderr")
}

pass() { echo "ok: $1"; }
fail() {
  echo "FAIL: $1: exit $status; stdout: $out; stderr: $err"
  failures=$((failures + 1))
}

root=$(fixture commit)
git -C "$root" add bazel/image/status-release.sh
git -C "$root" commit -q -m one
head=$(git -C "$root" rev-parse HEAD)

run "$root" bazel/image/status-release.sh
name="with no worker environment, it exits 0 and prints the key with HEAD"
if [ "$status" = 0 ] && [ "$out" = "STABLE_LEGION_COMMIT $head" ]; then pass "$name"; else fail "$name"; fi

run / "$root/bazel/image/status-release.sh"
name="run from another directory, it prints the same line"
if [ "$status" = 0 ] && [ "$out" = "STABLE_LEGION_COMMIT $head" ]; then pass "$name"; else fail "$name"; fi

root=$(fixture sha256 --object-format=sha256)
git -C "$root" add bazel/image/status-release.sh
git -C "$root" commit -q -m one
long=$(git -C "$root" rev-parse HEAD)
run "$root" bazel/image/status-release.sh
name="a HEAD of 64 hex digits is refused, naming it"
if [ "$status" != 0 ] && [[ $out != *STABLE_LEGION_COMMIT* ]] && [[ $err == *"$long"*"40 hex digits"* ]]; then
  pass "$name"
else
  fail "$name"
fi

root=$(fixture empty)
run "$root" bazel/image/status-release.sh
name="a checkout with no commit fails and prints no key"
if [ "$status" != 0 ] && [[ $out != *STABLE_LEGION_COMMIT* ]]; then pass "$name"; else fail "$name"; fi

[ "$failures" = 0 ] || { echo "status-release.test.sh: $failures case(s) failed"; exit 1; }
echo "status-release.test.sh: every case passed"
