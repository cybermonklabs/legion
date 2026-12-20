#!/usr/bin/env bash
# Harness for bazel/sh/test-path.sh, the program .bazelrc's --run_under runs every test under. Each
# case runs it, through its own shebang and from the directory the test sits in, over a bash
# command that stands for a test, with a PATH this harness builds:
#   shims          a directory of links to a stand-in mise under jq's and python3's names, a link
#                  to that directory and the directory again with a trailing slash leave PATH; jq is
#                  then the real one, and every other entry stays, in order, relative and missing
#                  ones included. The stand-in refuses as mise does where it trusts no config it
#                  reads, and the control runs it;
#   kept           a directory of links to real programs whose paths hold `mise` (an install
#                  directory `mise activate` puts on PATH), a link to it, two directories that each
#                  hold a link to mise beside a real program, one that holds mise under its own
#                  name, and an empty one all stay;
#   untouched      a PATH with no shims, empty entries and a trailing colon included, reaches the
#                  test byte for byte;
#   pass-through   the test gets its arguments as given, its path from the working directory as an
#                  absolute one, and its status is the wrapper's;
#   usage          no test to run is refused.
#
# Run from anywhere: bash bazel/sh/test-path.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/test-path.sh
bash_bin=$(command -v bash)

# The reporter of .github/scripts/test-lib.sh, which only the harnesses of //bazel may hold.
PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -q -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

program() {
  mkdir -p "$(dirname "$1")"
  printf '#!/bin/sh\n%s\n' "$2" > "$1"
  chmod +x "$1"
}

stand=$work/mise
program "$stand" "echo 'mise ERROR Config files in /home/u/.config/mise/config.toml are not trusted.' >&2; exit 1"
mkdir "$work/shims"
ln -s "$stand" "$work/shims/jq"
ln -s "$stand" "$work/shims/python3"
ln -s "$work/shims" "$work/linked"
program "$work/.mise/installs/jq/1.8.2/jq" "echo real jq"
mkdir "$work/bins"
ln -s "$work/.mise/installs/jq/1.8.2/jq" "$work/bins/jq"
ln -s "$work/bins" "$work/linked-bins"
mkdir "$work/link-first" "$work/link-last" "$work/cli" "$work/empty"
ln -s "$stand" "$work/link-first/a"
program "$work/link-first/b" "true"
program "$work/link-last/a" "true"
ln -s "$stand" "$work/link-last/b"
ln -s "$stand" "$work/cli/mise"
kept="$work/bins:$work/linked-bins:$work/link-first:$work/link-last:$work/cli:$work/empty"

# run <name> <PATH> <test argument>...: runs the wrapper from $work with only that PATH, its stdout
# in $work/<name>.out, its stderr in $work/<name>.err and its status in $work/<name>.status.
run() {
  local name=$1 path=$2 status=0
  shift 2
  (cd "$work" && env -i PATH="$path" "$wrapper" "$@") > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}

echo "case: a directory of mise shims and a link to it leave PATH"
control=$("$work/shims/jq" 2>&1) && status=0 || status=$?
check "the control: the stand-in shim refuses" "$(is "$status/$control" "1/mise ERROR Config files in /home/u/.config/mise/config.toml are not trusted.")"
given="$work/shims:.:$work/linked:$kept:$work/missing:rel/bin:$work/shims/:/usr/bin:/bin"
# shellcheck disable=SC2016 # the test's own bash expands $PATH, the one the wrapper gave it
run shims "$given" "$bash_bin" -c 'jq; printf "%s\n" "$PATH"'
check "exits 0" "$(is "$(cat "$work/shims.status")" 0)"
check "prints nothing on stderr" "$(is "$(cat "$work/shims.err")" "")"
check "jq is the real one" "$(is "$(sed -n 1p "$work/shims.out")" "real jq")"
check "every other entry stays, in order" "$(is "$(sed -n 2p "$work/shims.out")" ".:$kept:$work/missing:rel/bin:/usr/bin:/bin")"

echo "case: a PATH with no shims reaches the test byte for byte"
given="$kept::/usr/bin:/bin:"
# shellcheck disable=SC2016 # the test's own bash expands $PATH, the one the wrapper gave it
run untouched "$given" "$bash_bin" -c 'printf "%s" "$PATH"'
check "exits 0" "$(is "$(cat "$work/untouched.status")" 0)"
check "the PATH is the one given" "$(is "$(cat "$work/untouched.out")" "$given")"

echo "case: the test gets its arguments as given, its path as an absolute one, and its status is the wrapper's"
# A binary, not a script: the kernel hands a script's interpreter the path the shell resolved, but
# a binary's argv[0] is the word it was run by, which /proc/<pid>/cmdline shows.
ln -s "$bash_bin" "$work/a-test"
# shellcheck disable=SC2016 # the test's own bash expands $$ and $@, its process and arguments
run through "$work/shims:/usr/bin:/bin" ./a-test -c 'tr "\0" "\n" < "/proc/$$/cmdline" | sed -n 1p; printf "<%s>" "$@"; exit 7' test 'two words' '' '*'
check "exits with the test's status" "$(is "$(cat "$work/through.status")" 7)"
check "the test runs by its absolute path" "$(is "$(sed -n 1p "$work/through.out")" "$work/a-test")"
check "the test gets its arguments as given" "$(is "$(sed -n 2p "$work/through.out")" "<two words><><*>")"

echo "case: no test to run is refused"
run usage "/usr/bin:/bin"
check "exits 2" "$(is "$(cat "$work/usage.status")" 2)"
check "says why" "$(contains "$(cat "$work/usage.err")" "no test to run")"

summary "test-path.sh"
