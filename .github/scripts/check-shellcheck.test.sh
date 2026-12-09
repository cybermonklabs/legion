#!/usr/bin/env bash
# Tests for `check-shellcheck.sh`: with a base, it reads the shell-class files the change adds or
# edits and fails on a finding; with the no-base fact of a local plan (CI_COMPARISON_KIND=none)
# and no base, it reads no file, fetches nothing, prints an INCOMPLETE line and no pass, and exits
# 0, while a class census that fails still fails; the fact beside a base, or of another value, is
# refused, and so is a run that names neither. Given Bazel's
# TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR, the no-base run alone writes its incomplete marker
# there, the INCOMPLETE line in a *.part file, and a failing census or a run with a base writes
# none.
#
# Each case builds a miniature repository whose .gitattributes classes *.sh as shell, with the
# real script linked in, untracked, and an origin that does not exist, so any fetch would fail the
# case; git's trace counts the fetches. A stand-in ShellCheck, first on PATH, logs each file it
# reads and finds an error in a file that holds the word FINDING.
#
# Run from anywhere: .github/scripts/check-shellcheck.test.sh
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults, and each case sets the base inputs it means.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
# The harness's own annotations directory, where Bazel runs it, is no case's: each case that means
# one gives its own.
unset CI_COMPARISON_KIND CI_BASE_SHA BAZEL_PINS TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=shellcheck-test GIT_AUTHOR_EMAIL=shellcheck-test@example.invalid
export GIT_COMMITTER_NAME=shellcheck-test GIT_COMMITTER_EMAIL=shellcheck-test@example.invalid

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-shellcheck.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CEILING_DIRECTORIES=$work

mkdir "$work/bin"
cat > "$work/bin/shellcheck" <<'SH'
#!/usr/bin/env bash
if [ "$1" = --version ]; then
  echo 'version: 0.0.0-stand-in'
  exit 0
fi
file=${!#}
printf '%s\n' "$file" >> "$SHELLCHECK_LOG"
if grep -q FINDING "$file"; then
  echo "$file:1:1: error: a planted finding [SC0000]"
  exit 1
fi
SH
chmod +x "$work/bin/shellcheck"
export PATH="$work/bin:$PATH"

# repository <name> [<attributes>]: a repository whose base commit, tagged base, holds one clean
# shell file and a .gitattributes whose one line is <attributes>, or `*.sh quality-class=shell`
# where none is given, with the real script linked in under .github/scripts, untracked, and an
# origin that does not exist. Echoes its root.
repository() {
  local root="$work/$1"
  git init -q -b main "$root"
  mkdir -p "$root/.github/scripts"
  ln -s "$check_script" "$root/.github/scripts/check-shellcheck.sh"
  printf '.github/\n' >> "$root/.git/info/exclude"
  printf '%s\n' "${2:-*.sh quality-class=shell}" > "$root/.gitattributes"
  printf '#!/bin/sh\necho clean\n' > "$root/clean.sh"
  git -C "$root" add -A
  git -C "$root" commit -q -m base
  git -C "$root" tag base
  git -C "$root" remote add origin "file://$work/gone"
  echo "$root"
}

# change <root> <file> <text>: commits a shell file holding <text> on the base.
change() {
  printf '#!/bin/sh\necho %s\n' "$3" > "$1/$2"
  git -C "$1" add -A
  git -C "$1" commit -q -m change
}

# run_check <root> [<variable>=<value>...] [-- <argument>...]: runs the check in <root> with the
# variables and arguments given; sets out (stdout and stderr), status, read (the files the
# stand-in read, one a line) and fetches (how many fetches git started).
run_check() {
  local root=$1
  shift
  local variables=()
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  [ $# -eq 0 ] || shift
  : > "$work/shellcheck.log"
  rm -f "$work/trace.json"
  set +e
  out=$(env SHELLCHECK_LOG="$work/shellcheck.log" GIT_TRACE2_EVENT="$work/trace.json" "${variables[@]}" \
    "$root/.github/scripts/check-shellcheck.sh" "$@" 2>&1)
  status=$?
  set -e
  read=$(cat "$work/shellcheck.log")
  if [ -f "$work/trace.json" ]; then
    fetches=$(jq -s '[.[] | select(.event == "start" and any(.argv[]; . == "fetch"))] | length' "$work/trace.json")
  else
    fetches=0
  fi
}

# annotations <name>: an empty directory for a case's TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR, as
# Bazel makes one for each test. Echoes its path.
annotations() {
  mkdir "$work/annotations-$1"
  echo "$work/annotations-$1"
}

echo "case: with a base, a change that adds a shell file with a finding fails"
root=$(repository finding)
change "$root" planted.sh FINDING
run_check "$root" -- base
check "it does not exit 0" "$(is "$(is "$status" 0)" false)"
check "the stand-in read the changed file alone" "$(is "$read" planted.sh)"

echo "case: with a base, a clean change passes"
root=$(repository clean)
change "$root" added.sh fine
run_check "$root" -- base
check "it exits 0" "$(is "$status" 0)"
check "the stand-in read the changed file alone" "$(is "$read" added.sh)"
check "it reports no incomplete result" "$(is "$(contains "$out" '^INCOMPLETE:')" false)"

echo "case: no base, the same change with a finding: INCOMPLETE, no file read, no fetch, no pass"
root=$(repository no-base)
change "$root" planted.sh FINDING
run_check "$root" CI_COMPARISON_KIND=none
check "it exits 0: Bazel's test result has only pass and fail" "$(is "$status" 0)"
check "it reports an incomplete result" "$(contains "$out" '^INCOMPLETE: ')"
check "the incomplete result names the no-base fact" "$(contains "$out" '^INCOMPLETE: .*CI_COMPARISON_KIND=none')"
check "the stand-in read no file" "$(is "$read" '')"
check "it started no fetch" "$(is "$fetches" 0)"
check "it raises no error" "$(is "$(contains "$out" '::error')" false)"

echo "case: no base, a class census that fails still fails, with no incomplete result"
root=$(repository no-base-census '*.bash quality-class=shell')
run_check "$root" CI_COMPARISON_KIND=none
check "it exits 1" "$(is "$status" 1)"
check "it names .gitattributes" "$(contains "$out" '^::error file=.gitattributes::')"
check "it reports no incomplete result" "$(is "$(contains "$out" '^INCOMPLETE:')" false)"

echo "case: no base, under Bazel: the incomplete marker in the test's annotations names the missing base"
root=$(repository no-base-marker)
change "$root" planted.sh FINDING
dir=$(annotations no-base)
run_check "$root" CI_COMPARISON_KIND=none "TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR=$dir"
marker=$(find "$dir" -type f -name '*.part' -exec cat {} +)
check "it exits 0" "$(is "$status" 0)"
check "it writes a marker that starts INCOMPLETE:" "$(contains "$marker" '^INCOMPLETE: ')"
check "the marker names the no-base fact" "$(contains "$marker" '^INCOMPLETE: .*CI_COMPARISON_KIND=none')"
check "the marker is the incomplete line it prints" "$(is "$marker" "$(grep '^INCOMPLETE:' <<<"$out")")"
check "it writes nothing there but *.part files" "$(is "$(find "$dir" -mindepth 1 ! -name '*.part')" '')"
check "the stand-in read no file" "$(is "$read" '')"

echo "case: no base, under Bazel, a class census that fails still fails and writes no marker"
root=$(repository no-base-census-marker '*.bash quality-class=shell')
dir=$(annotations no-base-census)
run_check "$root" CI_COMPARISON_KIND=none "TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR=$dir"
check "it exits 1" "$(is "$status" 1)"
check "it writes no marker" "$(is "$(find "$dir" -mindepth 1)" '')"

echo "case: with a base, under Bazel, a passing and a failing change write no marker"
for text in fine FINDING; do
  root=$(repository "base-marker-$text")
  change "$root" changed.sh "$text"
  dir=$(annotations "base-$text")
  run_check "$root" "TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR=$dir" -- base
  if [ "$text" = fine ]; then
    check "fine: it exits 0" "$(is "$status" 0)"
  else
    check "FINDING: it does not exit 0" "$(is "$(is "$status" 0)" false)"
  fi
  check "$text: the stand-in read the changed file" "$(is "$read" changed.sh)"
  check "$text: it writes no marker" "$(is "$(find "$dir" -mindepth 1)" '')"
done

echo "case: the no-base fact beside a base, and the fact of another value, exit 2 and read nothing"
root=$(repository refusals)
change "$root" planted.sh FINDING
run_check "$root" CI_COMPARISON_KIND=none -- base
check "the fact beside a base: exits 2" "$(is "$status" 2)"
check "the fact beside a base: reads no file" "$(is "$read" '')"
for kind in commit '' NONE; do
  run_check "$root" "CI_COMPARISON_KIND=$kind" -- base
  check "CI_COMPARISON_KIND='$kind': exits 2" "$(is "$status" 2)"
  check "CI_COMPARISON_KIND='$kind': reads no file" "$(is "$read" '')"
done

echo "case: neither a base nor the no-base fact is refused"
run_check "$root"
check "it does not exit 0" "$(is "$(is "$status" 0)" false)"
check "it reads no file" "$(is "$read" '')"
check "it reports no incomplete result" "$(is "$(contains "$out" '^INCOMPLETE:')" false)"

summary "check-shellcheck.sh with and without a base"
