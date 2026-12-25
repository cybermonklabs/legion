# shellcheck shell=bash

go_tests_passed() {
  if [ "$#" -lt 2 ]; then
    echo "go_tests_passed: name at least one test" >&2
    return 2
  fi
  local log=$1 name missing=''
  shift
  for name in "$@"; do
    if [ -z "$name" ]; then
      echo "go_tests_passed: a test name is empty" >&2
      return 2
    fi
  done
  for name in "$@"; do
    GO_TESTS_PASSED_LINE="--- PASS: $name (" awk '
      { if (substr($0, 1, 1) == "\026") $0 = substr($0, 2) }
      index($0, ENVIRON["GO_TESTS_PASSED_LINE"]) == 1 { found = 1; exit }
      END { exit !found }
    ' <"$log" || missing+="${missing:+ }$name"
  done
  [ -n "$missing" ] || return 0
  printf '%s\n' "$missing"
  return 1
}
