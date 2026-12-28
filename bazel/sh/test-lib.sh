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
}

is() { [ "$1" = "$2" ] && echo true || echo false; }

contains() { grep -q -- "$2" <<<"$1" && echo true || echo false; }

load_function() {
  local file=$1 name=$2 body
  body=$(sed -n "/^$name() {\$/,/^}\$/p" "$file")
  if [ -z "$body" ]; then
    echo "FAIL: could not extract $name from $file" >&2
    exit 1
  fi
  eval "$body"
}

summary() {
  echo
  echo "---"
  echo "Results: $PASS passed, $FAIL failed"
  if [ "$FAIL" -gt 0 ]; then
    exit 1
  fi
  echo "PASS: $1"
}
