#!/usr/bin/env bash

PASS=0
FAIL=0

check() {
  local desc="$1" result="$2"
  if [ "$result" = "true" ]; then
    echo "  PASS: $desc"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $desc"
    FAIL=$((FAIL + 1))
  fi
  # A harness can opt in to a named case report without changing the assertion result.
  if declare -F record_shell_test_case >/dev/null; then
    record_shell_test_case "$desc" "$result"
  fi
}

is() { [ "$1" = "$2" ] && echo true || echo false; }

contains() { grep -q -- "$2" <<<"$1" && echo true || echo false; }

summary() {
  echo
  echo "---"
  echo "Results: $PASS passed, $FAIL failed"
  if [ "$FAIL" -gt 0 ]; then
    exit 1
  fi
  echo "PASS: $1"
}
