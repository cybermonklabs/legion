#!/usr/bin/env bash

scenario_junit_suite=${0##*/}
scenario_junit_passed=()

scenario_junit_escape() {
  local text=$1
  text=${text//'&'/'&amp;'}
  text=${text//'<'/'&lt;'}
  text=${text//'>'/'&gt;'}
  text=${text//'"'/'&quot;'}
  printf '%s' "$text"
}

scenario_junit_write() {
  [ -n "${XML_OUTPUT_FILE:-}" ] || return 0
  local suite name tests=${#scenario_junit_passed[@]} failures=0
  [ "$#" -eq 0 ] || tests=$((tests + 1)) failures=1
  suite=$(scenario_junit_escape "$scenario_junit_suite")
  {
    printf '<?xml version="1.0" encoding="UTF-8"?>\n<testsuites>\n'
    printf '  <testsuite name="%s" tests="%s" failures="%s">\n' "$suite" "$tests" "$failures"
    for name in "${scenario_junit_passed[@]}"; do
      printf '    <testcase name="%s" classname="%s"/>\n' "$(scenario_junit_escape "$name")" "$suite"
    done
    if [ "$#" -gt 0 ]; then
      printf '    <testcase name="%s" classname="%s"><failure>%s\n%s</failure></testcase>\n' "$(scenario_junit_escape "$1")" \
        "$suite" "$(scenario_junit_escape "Expected: $2")" "$(scenario_junit_escape "Received: $3")"
    fi
    printf '  </testsuite>\n</testsuites>\n'
  } > "$XML_OUTPUT_FILE"
}

scenario_junit_pass() {
  scenario_junit_passed+=("$1")
  scenario_junit_write
}

scenario_junit_fail() {
  scenario_junit_write "$1" "$2" "$3"
}
